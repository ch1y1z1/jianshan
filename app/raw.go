package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxRawPreviewBytes  = 64 << 20
	maxRawFallbackScan  = 128 << 20
	maxRawSeekReads     = 160
	rawIndexCacheLimit  = 4096
	rawFilePageSize     = 4096
	rawFilePageSlots    = 4
	rawMaxProbeSegments = 96
	rawExifThumbMaxRead = 128 << 10
)

var (
	cr3PreviewUUID = []byte{0xea, 0xf4, 0x2b, 0x5e, 0x1c, 0x98, 0x4b, 0x88, 0xb9, 0xfb, 0xb7, 0xdc, 0x40, 0x6e, 0x4d, 0x16}

	headerBufPool64K = sync.Pool{
		New: func() any {
			b := make([]byte, jpegHeaderReadLimit)
			return &b
		},
	}
	headerBufPool256K = sync.Pool{
		New: func() any {
			b := make([]byte, rawHeaderReadLimit)
			return &b
		},
	}

	globalRawIndex = newRawIndexCache(rawIndexCacheLimit)
)

// jpegDimensions parses the 8-bit baseline/extended/progressive SOF frame
// dimensions directly from a JPEG byte slice without copying or allocating.
// It rejects 12/14-bit lossless JPEG (SOF3) streams such as Bayer RAW strips.
func jpegDimensions(data []byte) (w, h int, ok bool) {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 0, 0, false
	}
	for i := 2; i+1 < len(data); {
		if data[i] != 0xff {
			i++
			continue
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			break
		}
		marker := data[i]
		i++
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 || marker == 0x00 {
			continue
		}
		if i+2 > len(data) {
			break
		}
		length := int(data[i])<<8 | int(data[i+1])
		if length < 2 || length > len(data)-i {
			break
		}
		if marker == 0xc0 || marker == 0xc1 || marker == 0xc2 {
			if length < 8 || data[i+2] != 8 {
				return 0, 0, false
			}
			h = int(data[i+3])<<8 | int(data[i+4])
			w = int(data[i+5])<<8 | int(data[i+6])
			return w, h, w > 0 && h > 0
		}
		i += length
	}
	return 0, 0, false
}

type jpegThumbnail struct {
	data            []byte
	ifd1Orientation int
	parentMeta      metadata
	parentSOFWidth  int
	parentSOFHeight int
}

// readJPEGThumbnail reads the JPEG thumbnail stored in an EXIF IFD1. It only
// reads an early prefix because EXIF metadata and its thumbnail precede the
// main image scan in normal camera JPEGs.
func readJPEGThumbnail(ctx context.Context, path string) ([]byte, error) {
	thumb, err := readJPEGThumbnailWithMeta(ctx, path)
	if err != nil {
		return nil, err
	}
	return thumb.data, nil
}

// readJPEGThumbnailWithMeta reads the EXIF IFD1 thumbnail together with the
// parent JPEG's EXIF metadata (including IFD0 Orientation). It reads 64 KiB
// first (4x less I/O on camera cards) and only expands to 256 KiB when leading
// APP/ICC headers push APP1/SOF past 64 KiB.
func readJPEGThumbnailWithMeta(ctx context.Context, path string) (jpegThumbnail, error) {
	if err := ctx.Err(); err != nil {
		return jpegThumbnail{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return jpegThumbnail{}, err
	}
	defer f.Close()
	bufPtr := headerBufPool256K.Get().(*[]byte)
	defer headerBufPool256K.Put(bufPtr)
	buf := *bufPtr
	n, err := io.ReadFull(f, buf[:jpegHeaderReadLimit])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return jpegThumbnail{}, err
	}
	if thumb, terr := jpegThumbnailWithMetaFromData(buf[:n]); terr == nil {
		return thumb, nil
	}
	if n < jpegHeaderReadLimit {
		return jpegThumbnail{}, errors.New("未找到内嵌 JPEG 缩略图")
	}
	if _, needsMore := jpegPrefixNeedsSeek(buf[:n]); !needsMore {
		return jpegThumbnail{}, errors.New("未找到内嵌 JPEG 缩略图")
	}
	n2, err2 := io.ReadFull(f, buf[n:])
	if err2 != nil && !errors.Is(err2, io.EOF) && !errors.Is(err2, io.ErrUnexpectedEOF) {
		return jpegThumbnail{}, err2
	}
	return jpegThumbnailWithMetaFromData(buf[:n+n2])
}

// readJPEGThumbnailOrFull opens path once, tries to extract an EXIF thumbnail
// from the first 64 KiB (expanding to 256 KiB only when headers span past 64 KiB),
// and when no thumbnail exists continues reading the remainder of the file from
// the same handle without closing and re-opening path.
func readJPEGThumbnailOrFull(ctx context.Context, path string, maxBytes int64) (thumb jpegThumbnail, fullData []byte, usedThumb bool, stSize int64, stMod time.Time, hasStat bool, err error) {
	if err = ctx.Err(); err != nil {
		return jpegThumbnail{}, nil, false, 0, time.Time{}, false, err
	}
	f, openErr := os.Open(path)
	if openErr != nil {
		return jpegThumbnail{}, nil, false, 0, time.Time{}, false, openErr
	}
	defer f.Close()
	st, statErr := f.Stat()
	if statErr != nil {
		return jpegThumbnail{}, nil, false, 0, time.Time{}, false, statErr
	}
	if st.Size() > maxBytes {
		return jpegThumbnail{}, nil, false, 0, time.Time{}, false, fmt.Errorf("文件超过 %.0f MB", float64(maxBytes)/(1<<20))
	}
	if st.Mode().IsRegular() {
		stSize, stMod, hasStat = st.Size(), st.ModTime(), true
	}

	bufPtr := headerBufPool256K.Get().(*[]byte)
	defer headerBufPool256K.Put(bufPtr)
	buf := *bufPtr

	n, readErr := io.ReadFull(f, buf[:jpegHeaderReadLimit])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return jpegThumbnail{}, nil, false, stSize, stMod, hasStat, readErr
	}
	if t, terr := jpegThumbnailWithMetaFromData(buf[:n]); terr == nil {
		return t, nil, true, stSize, stMod, hasStat, nil
	}
	if n == jpegHeaderReadLimit {
		if _, needsMore := jpegPrefixNeedsSeek(buf[:n]); needsMore {
			n2, err2 := io.ReadFull(f, buf[n:])
			if err2 != nil && !errors.Is(err2, io.EOF) && !errors.Is(err2, io.ErrUnexpectedEOF) {
				return jpegThumbnail{}, nil, false, stSize, stMod, hasStat, err2
			}
			n += n2
			if t, terr := jpegThumbnailWithMetaFromData(buf[:n]); terr == nil {
				return t, nil, true, stSize, stMod, hasStat, nil
			}
		}
	}
	// No EXIF thumbnail: reuse the already-read bytes and finish reading on the same fd.
	if hasStat && stSize <= int64(n) {
		return jpegThumbnail{}, bytes.Clone(buf[:n]), false, stSize, stMod, hasStat, nil
	}
	if hasStat && stSize > 0 {
		out := make([]byte, stSize)
		copy(out, buf[:n])
		remN, remErr := io.ReadFull(f, out[n:])
		if remErr != nil && !errors.Is(remErr, io.EOF) && !errors.Is(remErr, io.ErrUnexpectedEOF) {
			return jpegThumbnail{}, nil, false, stSize, stMod, hasStat, remErr
		}
		return jpegThumbnail{}, out[:n+remN], false, stSize, stMod, hasStat, nil
	}
	rem, remErr := readLimited(f, maxBytes-int64(n))
	if remErr != nil {
		return jpegThumbnail{}, nil, false, stSize, stMod, hasStat, remErr
	}
	out := make([]byte, n+len(rem))
	copy(out, buf[:n])
	copy(out[n:], rem)
	return jpegThumbnail{}, out, false, stSize, stMod, hasStat, nil
}

func jpegThumbnailFromData(data []byte) ([]byte, error) {
	thumb, err := jpegThumbnailWithMetaFromData(data)
	if err != nil {
		return nil, err
	}
	return thumb.data, nil
}

func jpegThumbnailWithMetaFromData(data []byte) (jpegThumbnail, error) {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return jpegThumbnail{}, errors.New("不是 JPEG 文件")
	}
	for i := 2; i+1 < len(data); {
		if data[i] != 0xff {
			i++
			continue
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			break
		}
		marker := data[i]
		i++
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 {
			continue
		}
		if i+2 > len(data) {
			break
		}
		length := int(data[i])<<8 | int(data[i+1])
		if length < 2 || length > len(data)-i {
			break
		}
		segment := data[i+2 : i+length]
		if marker == 0xe1 && len(segment) >= 14 && bytes.Equal(segment[:6], []byte("Exif\x00\x00")) {
			if thumb, ifd1Ori, ok := exifJPEGThumbnailInfo(segment[6:]); ok {
				sofW, sofH, _ := jpegDimensions(data)
				parentMeta := parseJPEGMetadata(data, metadata{Width: sofW, Height: sofH})
				return jpegThumbnail{
					data:            thumb,
					ifd1Orientation: ifd1Ori,
					parentMeta:      parentMeta,
					parentSOFWidth:  sofW,
					parentSOFHeight: sofH,
				}, nil
			}
		}
		i += length
	}
	return jpegThumbnail{}, errors.New("未找到内嵌 JPEG 缩略图")
}

func exifJPEGThumbnailSpan(tiff []byte) (offset, length, ifd1Ori, w, h int, ok bool) {
	if len(tiff) < 8 || (string(tiff[:2]) != "II" && string(tiff[:2]) != "MM") {
		return 0, 0, 0, 0, 0, false
	}
	little := string(tiff[:2]) == "II"
	u16 := func(off int) uint16 {
		if off < 0 || off+2 > len(tiff) {
			return 0
		}
		if little {
			return uint16(tiff[off]) | uint16(tiff[off+1])<<8
		}
		return uint16(tiff[off])<<8 | uint16(tiff[off+1])
	}
	u32 := func(off int) uint32 {
		if off < 0 || off+4 > len(tiff) {
			return 0
		}
		if little {
			return uint32(tiff[off]) | uint32(tiff[off+1])<<8 | uint32(tiff[off+2])<<16 | uint32(tiff[off+3])<<24
		}
		return uint32(tiff[off])<<24 | uint32(tiff[off+1])<<16 | uint32(tiff[off+2])<<8 | uint32(tiff[off+3])
	}
	if u16(2) != 42 {
		return 0, 0, 0, 0, 0, false
	}
	ifd := int(u32(4))
	if ifd < 0 || ifd+2 > len(tiff) {
		return 0, 0, 0, 0, 0, false
	}
	count := int(u16(ifd))
	nextAt := ifd + 2 + count*12
	if nextAt+4 > len(tiff) {
		return 0, 0, 0, 0, 0, false
	}
	ifd = int(u32(nextAt)) // IFD1 contains the JPEG thumbnail pointers.
	if ifd <= 0 || ifd+2 > len(tiff) {
		return 0, 0, 0, 0, 0, false
	}
	count = int(u16(ifd))
	var offU, lenU uint32
	for n := 0; n < count; n++ {
		entry := ifd + 2 + n*12
		if entry+12 > len(tiff) {
			break
		}
		tag, typ := u16(entry), u16(entry+2)
		if u32(entry+4) != 1 || (typ != 3 && typ != 4) {
			continue
		}
		val := u32(entry + 8)
		if typ == 3 {
			val = uint32(u16(entry + 8))
		}
		switch tag {
		case 0x0112:
			ifd1Ori = int(val)
		case 0x0201:
			offU = val
		case 0x0202:
			lenU = val
		}
	}
	if offU == 0 || lenU < 16 || uint64(offU)+uint64(lenU) > uint64(len(tiff)) {
		return 0, 0, 0, 0, 0, false
	}
	thumb := tiff[offU : offU+lenU]
	tw, th, dok := jpegDimensions(thumb)
	if !dok || tw < 16 || th < 16 {
		return 0, 0, 0, 0, 0, false
	}
	return int(offU), int(lenU), ifd1Ori, tw, th, true
}

func exifJPEGThumbnailInfo(tiff []byte) ([]byte, int, bool) {
	off, length, ifd1Ori, _, _, ok := exifJPEGThumbnailSpan(tiff)
	if !ok {
		return nil, 0, false
	}
	return bytes.Clone(tiff[off : off+length]), ifd1Ori, true
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("图像数据超出读取范围")
	}
	return b, nil
}

type rawPreviewCandidate struct {
	off             int64
	length          int64
	w, h            int
	ifd1Orientation int
	fromExifThumb   bool
}

type rawIndexKey struct {
	path    string
	size    int64
	modNano int64
}

type rawFileIndex struct {
	meta            metadata
	hasMeta         bool
	previews        []rawPreviewCandidate
	maxPreviewEdge  int
	noFastPath      bool
	isRAF           bool
	scannedFallback bool
}

type rawIndexCall struct {
	done chan struct{}
	idx  *rawFileIndex
	ok   bool
}

// rawIndexCache caches parsed RAW preview tables and EXIF metadata per
// (path, size, mtime) so switching from grid -> single -> zoom -> revisit
// jumps directly to the exact embedded JPEG offset with one ReadAt syscall.
type rawIndexCache struct {
	mu       sync.Mutex
	limit    int
	entries  map[rawIndexKey]*rawIndexNode
	byPath   map[string]*rawIndexNode
	head     *rawIndexNode
	tail     *rawIndexNode
	inflight map[rawIndexKey]*rawIndexCall
}

type rawIndexNode struct {
	key  rawIndexKey
	idx  *rawFileIndex
	prev *rawIndexNode
	next *rawIndexNode
}

func newRawIndexCache(limit int) *rawIndexCache {
	return &rawIndexCache{
		limit:    max(16, limit),
		entries:  make(map[rawIndexKey]*rawIndexNode, 256),
		byPath:   make(map[string]*rawIndexNode, 256),
		inflight: make(map[rawIndexKey]*rawIndexCall),
	}
}

func (c *rawIndexCache) clear() {
	c.mu.Lock()
	c.entries = make(map[rawIndexKey]*rawIndexNode, 256)
	c.byPath = make(map[string]*rawIndexNode, 256)
	c.head, c.tail = nil, nil
	c.mu.Unlock()
}

func (c *rawIndexCache) get(key rawIndexKey) (*rawFileIndex, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	c.moveFrontLocked(n)
	return n.idx, true
}

func (c *rawIndexCache) getByPath(path string) (*rawFileIndex, bool) {
	if path == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.byPath[path]
	if !ok {
		return nil, false
	}
	c.moveFrontLocked(n)
	return n.idx, true
}

func (c *rawIndexCache) put(key rawIndexKey, idx *rawFileIndex) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.entries[key]; ok {
		old.idx = idx
		c.moveFrontLocked(old)
		c.byPath[key.path] = old
		return
	}
	if prevByPath, ok := c.byPath[key.path]; ok && prevByPath.key != key {
		c.removeLocked(prevByPath)
	}
	n := &rawIndexNode{key: key, idx: idx}
	c.entries[key] = n
	c.byPath[key.path] = n
	c.pushFrontLocked(n)
	for len(c.entries) > c.limit && c.tail != nil {
		c.removeLocked(c.tail)
	}
}

func (c *rawIndexCache) pushFrontLocked(n *rawIndexNode) {
	n.prev = nil
	n.next = c.head
	if c.head != nil {
		c.head.prev = n
	} else {
		c.tail = n
	}
	c.head = n
}

func (c *rawIndexCache) moveFrontLocked(n *rawIndexNode) {
	if c.head == n {
		return
	}
	if n.prev != nil {
		n.prev.next = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		c.tail = n.prev
	}
	c.pushFrontLocked(n)
}

func (c *rawIndexCache) removeLocked(n *rawIndexNode) {
	delete(c.entries, n.key)
	if cur := c.byPath[n.key.path]; cur == n {
		delete(c.byPath, n.key.path)
	}
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		c.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		c.tail = n.prev
	}
	n.prev, n.next = nil, nil
}

func (c *rawIndexCache) getOrBuild(ctx context.Context, key rawIndexKey, build func() (*rawFileIndex, bool)) (*rawFileIndex, bool) {
	c.mu.Lock()
	if n, ok := c.entries[key]; ok {
		c.moveFrontLocked(n)
		idx := n.idx
		c.mu.Unlock()
		return idx, true
	}
	if call, waiting := c.inflight[key]; waiting {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.idx, call.ok
		case <-ctx.Done():
			return nil, false
		}
	}
	call := &rawIndexCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	var idx *rawFileIndex
	var ok bool
	defer func() {
		c.mu.Lock()
		delete(c.inflight, key)
		if ok && idx != nil {
			if old, exists := c.entries[key]; exists {
				old.idx = idx
				c.moveFrontLocked(old)
				c.byPath[key.path] = old
			} else {
				if prevByPath, exists := c.byPath[key.path]; exists && prevByPath.key != key {
					c.removeLocked(prevByPath)
				}
				n := &rawIndexNode{key: key, idx: idx}
				c.entries[key] = n
				c.byPath[key.path] = n
				c.pushFrontLocked(n)
				for len(c.entries) > c.limit && c.tail != nil {
					c.removeLocked(c.tail)
				}
			}
		}
		call.idx, call.ok = idx, ok
		close(call.done)
		c.mu.Unlock()
	}()

	idx, ok = build()
	return idx, ok
}

func rawIndexMaxPreviewEdge(path string) int {
	idx, ok := globalRawIndex.getByPath(path)
	if !ok || idx == nil {
		return 0
	}
	return idx.maxPreviewEdge
}

func rawIndexIsNoFastPath(path string) bool {
	idx, ok := globalRawIndex.getByPath(path)
	return ok && idx != nil && idx.noFastPath
}

func cachedRawMetadata(path string, size int64, modNano int64) (metadata, bool) {
	idx, ok := globalRawIndex.get(rawIndexKey{path: path, size: size, modNano: modNano})
	if !ok || idx == nil || !idx.hasMeta {
		return metadata{}, false
	}
	return idx.meta, true
}

// rawFileReader provides bounded random-access reads over an open RAW file,
// serving bytes inside the initial 256 KiB prefix from RAM with zero syscalls
// and caching up to four 4 KiB pages for distant SubIFDs / MakerNotes / CR3 boxes.
type rawFileReader struct {
	f        *os.File
	fileSize int64
	prefix   []byte
	reads    int
	nextSlot int
	pages    [rawFilePageSlots]rawFilePage
}

type rawFilePage struct {
	off int64
	n   int
	buf [rawFilePageSize]byte
}

func newRawFileReader(f *os.File, fileSize int64, prefix []byte) *rawFileReader {
	return &rawFileReader{f: f, fileSize: fileSize, prefix: prefix}
}

func (r *rawFileReader) readSlice(off int64, n int) ([]byte, bool) {
	if off < 0 || n <= 0 || n > rawExifThumbMaxRead || off > r.fileSize || int64(n) > r.fileSize-off {
		return nil, false
	}
	if off+int64(n) <= int64(len(r.prefix)) {
		return r.prefix[off : off+int64(n)], true
	}
	for i := range r.pages {
		p := &r.pages[i]
		if p.n > 0 && off >= p.off && off+int64(n) <= p.off+int64(p.n) {
			start := off - p.off
			return p.buf[start : start+int64(n)], true
		}
	}
	if r.reads >= maxRawSeekReads {
		return nil, false
	}
	r.reads++
	if n <= rawFilePageSize {
		slot := &r.pages[r.nextSlot]
		r.nextSlot = (r.nextSlot + 1) % rawFilePageSlots
		readLen := int(min(int64(rawFilePageSize), r.fileSize-off))
		got, err := r.f.ReadAt(slot.buf[:readLen], off)
		if got < n || (err != nil && !errors.Is(err, io.EOF)) {
			slot.n = 0
			return nil, false
		}
		slot.off = off
		slot.n = got
		return slot.buf[:n], true
	}
	buf := make([]byte, n)
	got, err := r.f.ReadAt(buf, off)
	if got < n || (err != nil && !errors.Is(err, io.EOF)) {
		return nil, false
	}
	return buf, true
}

// readStable copies slices that originate from the rolling page cache so nested
// reads can never alias an earlier IFD table buffer.
func (r *rawFileReader) readStable(off int64, n int) ([]byte, bool) {
	s, ok := r.readSlice(off, n)
	if !ok {
		return nil, false
	}
	if off+int64(n) <= int64(len(r.prefix)) {
		return s, true
	}
	return bytes.Clone(s), true
}

func (r *rawFileReader) startsWithSOI(off int64) bool {
	b, ok := r.readSlice(off, 2)
	return ok && b[0] == 0xff && b[1] == 0xd8
}

func (r *rawFileReader) u16At(off int64, little bool) (uint16, bool) {
	b, ok := r.readSlice(off, 2)
	if !ok {
		return 0, false
	}
	if little {
		return binary.LittleEndian.Uint16(b), true
	}
	return binary.BigEndian.Uint16(b), true
}

func (r *rawFileReader) u32At(off int64, little bool) (uint32, bool) {
	b, ok := r.readSlice(off, 4)
	if !ok {
		return 0, false
	}
	if little {
		return binary.LittleEndian.Uint32(b), true
	}
	return binary.BigEndian.Uint32(b), true
}

func (r *rawFileReader) asciiAt(off int64, n int) string {
	if n <= 0 {
		return ""
	}
	b, ok := r.readSlice(off, min(n, 256))
	if !ok {
		return ""
	}
	return strings.TrimRight(string(b), "\x00")
}

func (r *rawFileReader) rationalAt(off int64, little bool) (float64, float64, bool) {
	b, ok := r.readSlice(off, 8)
	if !ok {
		return 0, 0, false
	}
	var num, den uint32
	if little {
		num, den = binary.LittleEndian.Uint32(b[0:4]), binary.LittleEndian.Uint32(b[4:8])
	} else {
		num, den = binary.BigEndian.Uint32(b[0:4]), binary.BigEndian.Uint32(b[4:8])
	}
	return float64(num), float64(den), den != 0
}

// getOrBuildRawFileIndex fetches or builds the cached RAW preview & EXIF index
// for path in a single open/stat/read pass, letting EXIF scans warm preview
// offsets for free.
func getOrBuildRawFileIndex(ctx context.Context, path, ext string) (*rawFileIndex, int64, time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, time.Time{}, false, err
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < 16 {
		return nil, 0, time.Time{}, false, err
	}
	fileSize, modTime := st.Size(), st.ModTime()
	key := rawIndexKey{path: path, size: fileSize, modNano: modTime.UnixNano()}
	if cached, ok := globalRawIndex.get(key); ok {
		return cached, fileSize, modTime, true, nil
	}
	idx, ok := globalRawIndex.getOrBuild(ctx, key, func() (*rawFileIndex, bool) {
		f, openErr := os.Open(path)
		if openErr != nil {
			return nil, false
		}
		defer f.Close()
		return buildRawFileIndex(f, fileSize, ext)
	})
	if !ok {
		return nil, fileSize, modTime, true, errors.New("无法解析 RAW 索引")
	}
	return idx, fileSize, modTime, true, nil
}

type fastRawResult struct {
	data            []byte
	meta            metadata
	hasMeta         bool
	ifd1Orientation int
	knownW, knownH  int
	statSize        int64
	statMod         time.Time
	hasStat         bool
	ok              bool
}

// fastRawPreview locates an embedded JPEG preview directly from the RAW
// container's header directory (TIFF IFDs/SubIFDs, Nikon & Olympus MakerNotes,
// Fuji RAF header, or Canon CR3 THMB/PRVW/trak boxes) and seeks straight to the
// chosen JPEG without reading the tens of megabytes of Bayer sensor data.
func fastRawPreview(ctx context.Context, path, ext string, edge int) ([]byte, metadata, bool, bool) {
	res := fastRawPreviewResult(ctx, path, ext, edge)
	return res.data, res.meta, res.hasMeta, res.ok
}

func fastRawPreviewWithInfo(ctx context.Context, path, ext string, edge int) ([]byte, metadata, bool, int, bool) {
	res := fastRawPreviewResult(ctx, path, ext, edge)
	return res.data, res.meta, res.hasMeta, res.ifd1Orientation, res.ok
}

func fastRawPreviewResult(ctx context.Context, path, ext string, edge int) fastRawResult {
	if ctx.Err() != nil {
		return fastRawResult{}
	}
	f, err := os.Open(path)
	if err != nil {
		return fastRawResult{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() < 16 {
		return fastRawResult{}
	}
	fileSize, modTime := st.Size(), st.ModTime()
	key := rawIndexKey{path: path, size: fileSize, modNano: modTime.UnixNano()}

	idx, ok := globalRawIndex.getOrBuild(ctx, key, func() (*rawFileIndex, bool) {
		return buildRawFileIndex(f, fileSize, ext)
	})
	if !ok || idx == nil || idx.noFastPath || len(idx.previews) == 0 {
		if idx != nil {
			return fastRawResult{meta: idx.meta, hasMeta: idx.hasMeta, statSize: fileSize, statMod: modTime, hasStat: true}
		}
		return fastRawResult{statSize: fileSize, statMod: modTime, hasStat: true}
	}
	// If single-view requests a high-resolution preview on a multi-megabyte RAW
	// whose directory only yielded a tiny EXIF thumbnail (<= 256px), fall back
	// once to embeddedJPEG so an unrecognized MakerNote preview can be found
	// and cached instead of degrading single-view to a blurry 160x120 mosaic.
	if edge > thumbnailEdge && !idx.isRAF && !idx.scannedFallback && fileSize > 1<<20 && idx.maxPreviewEdge > 0 && idx.maxPreviewEdge <= 256 {
		return fastRawResult{meta: idx.meta, hasMeta: idx.hasMeta, statSize: fileSize, statMod: modTime, hasStat: true}
	}

	ordered := orderRawPreviews(idx.previews, edge)
	for _, c := range ordered {
		if ctx.Err() != nil {
			return fastRawResult{}
		}
		if c.off < 0 || c.length < 16 || c.length > maxRawPreviewBytes || c.off > fileSize-c.length {
			continue
		}
		out := make([]byte, c.length)
		got, readErr := f.ReadAt(out, c.off)
		if got < len(out) || (readErr != nil && !errors.Is(readErr, io.EOF)) {
			continue
		}
		// Candidates in globalRawIndex already passed SOF dimension probing;
		// check SOI bytes directly and fall back to jpegDimensions only if unprobed.
		w, h := c.w, c.h
		if len(out) >= 4 && out[0] == 0xff && out[1] == 0xd8 && w >= 16 && h >= 16 && int64(w)*int64(h) <= 120_000_000 {
			return fastRawResult{
				data:            out,
				meta:            idx.meta,
				hasMeta:         idx.hasMeta,
				ifd1Orientation: c.ifd1Orientation,
				knownW:          w,
				knownH:          h,
				statSize:        fileSize,
				statMod:         modTime,
				hasStat:         true,
				ok:              true,
			}
		}
		if dw, dh, dok := jpegDimensions(out); dok && dw >= 16 && dh >= 16 && int64(dw)*int64(dh) <= 120_000_000 {
			return fastRawResult{
				data:            out,
				meta:            idx.meta,
				hasMeta:         idx.hasMeta,
				ifd1Orientation: c.ifd1Orientation,
				knownW:          dw,
				knownH:          dh,
				statSize:        fileSize,
				statMod:         modTime,
				hasStat:         true,
				ok:              true,
			}
		}
	}
	return fastRawResult{meta: idx.meta, hasMeta: idx.hasMeta, statSize: fileSize, statMod: modTime, hasStat: true}
}

func buildRawFileIndex(f *os.File, fileSize int64, ext string) (*rawFileIndex, bool) {
	bufPtr := headerBufPool256K.Get().(*[]byte)
	defer headerBufPool256K.Put(bufPtr)
	hdrBuf := *bufPtr
	readN := int(min(fileSize, int64(len(hdrBuf))))
	n, err := f.ReadAt(hdrBuf[:readN], 0)
	if n < 16 || (err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)) {
		return nil, false
	}
	header := hdrBuf[:n]
	rr := newRawFileReader(f, fileSize, header)

	var rawMeta metadata
	var cands []rawPreviewCandidate
	isRAF := false

	switch {
	case bytes.HasPrefix(header, []byte("FUJIFILMCCD-RAW ")) && len(header) >= 92:
		isRAF = true
		rawMeta = parseRAFMetadata(header, metadata{})
		off := int64(binary.BigEndian.Uint32(header[84:88]))
		length := int64(binary.BigEndian.Uint32(header[88:92]))
		if off >= 92 && length >= 16 && length <= maxRawPreviewBytes && off <= fileSize-length {
			cands = append(cands, rawPreviewCandidate{off: off, length: length})
			hdrNeed := min(length, int64(jpegHeaderReadLimit))
			if off+hdrNeed > int64(len(header)) || rawMeta.Orientation == 0 || rawMeta.Camera == "" || rawMeta.ISO == "" {
				if sample, ok := rr.readSlice(off, int(hdrNeed)); ok {
					rawMeta = parseJPEGMetadata(sample, rawMeta)
				}
			}
		}
	case len(header) >= 12 && string(header[4:8]) == "ftyp":
		rawMeta = parseCR3Metadata(header, metadata{})
		cands, rawMeta = collectCR3PreviewsFromReader(rr, rawMeta)
	case len(header) >= 8 && (string(header[:2]) == "II" || string(header[:2]) == "MM"):
		// Single-pass full-file TIFF traversal harvests both EXIF metadata and
		// all SubIFD/MakerNote previews without double-parsing IFD0.
		cands, rawMeta = collectTIFFPreviewsFromReader(rr, metadata{})
	default:
		rawMeta = metadataFromBytes(header, ext)
	}

	if len(cands) == 0 {
		return &rawFileIndex{meta: rawMeta, hasMeta: hasUsefulMetadata(rawMeta), noFastPath: true, isRAF: isRAF}, true
	}

	// Probe exact SOF dimensions (rejecting 12/14-bit lossless Bayer SOF3 strips).
	valid := make([]rawPreviewCandidate, 0, len(cands))
	seenSpan := make(map[int64]bool, len(cands))
	for _, c := range cands {
		if c.off <= 0 || c.length < 16 || c.length > maxRawPreviewBytes || c.off > fileSize-c.length {
			continue
		}
		if seenSpan[c.off] {
			continue
		}
		if probed, ok := probeRawCandidate(rr, c); ok {
			seenSpan[probed.off] = true
			valid = append(valid, probed)
		}
	}

	if len(valid) == 0 {
		return &rawFileIndex{meta: rawMeta, hasMeta: hasUsefulMetadata(rawMeta), noFastPath: true, isRAF: isRAF}, true
	}

	// Single-big-preview formats (Fuji RAF, Panasonic RW2, single-preview DNG):
	// extract the 15-30 KiB EXIF IFD1 thumbnail embedded inside the large preview
	// JPEG so grid thumbnails avoid reading megabytes per cell.
	hasSmall := false
	smallestLargeIdx := -1
	for i, c := range valid {
		if max(c.w, c.h) <= 2048 && c.length <= 512<<10 {
			hasSmall = true
			break
		}
		if smallestLargeIdx < 0 || c.length < valid[smallestLargeIdx].length {
			smallestLargeIdx = i
		}
	}
	if !hasSmall && smallestLargeIdx >= 0 && valid[smallestLargeIdx].length > 256<<10 {
		big := valid[smallestLargeIdx]
		if thumb, embMeta, ok := findEmbeddedExifThumb(rr, big.off, big.length); ok && !seenSpan[thumb.off] {
			seenSpan[thumb.off] = true
			valid = append(valid, thumb)
			if rawMeta.Orientation == 0 {
				rawMeta.Orientation = embMeta.Orientation
			}
			if rawMeta.Camera == "" {
				rawMeta.Camera = embMeta.Camera
			}
			if rawMeta.Lens == "" {
				rawMeta.Lens = embMeta.Lens
			}
			if rawMeta.ISO == "" {
				rawMeta.ISO = embMeta.ISO
			}
			if rawMeta.Shutter == "" {
				rawMeta.Shutter = embMeta.Shutter
			}
			if rawMeta.Aperture == "" {
				rawMeta.Aperture = embMeta.Aperture
			}
			if rawMeta.FocalLength == "" {
				rawMeta.FocalLength = embMeta.FocalLength
			}
			if rawMeta.Captured.IsZero() {
				rawMeta.Captured = embMeta.Captured
			}
		}
	}

	maxEdge := 0
	for _, c := range valid {
		if e := max(c.w, c.h); e > maxEdge {
			maxEdge = e
		}
	}
	if rawMeta.Width == 0 && rawMeta.Height == 0 && len(valid) > 0 {
		// Preserve the largest preview dimensions only when sensor dimensions were absent.
		best := valid[0]
		for _, c := range valid[1:] {
			if int64(c.w)*int64(c.h) > int64(best.w)*int64(best.h) {
				best = c
			}
		}
		if best.w > 0 && best.h > 0 && rawMeta.Orientation == 0 {
			rawMeta.Width, rawMeta.Height = best.w, best.h
		}
	}

	return &rawFileIndex{
		meta:           rawMeta,
		hasMeta:        true,
		previews:       valid,
		maxPreviewEdge: maxEdge,
		isRAF:          isRAF,
	}, true
}

func hasUsefulMetadata(m metadata) bool {
	return m.Orientation != 0 || m.Width > 0 || m.Height > 0 || m.Camera != "" || m.ISO != "" || !m.Captured.IsZero()
}

// probeRawCandidate walks JPEG segment headers directly across the open file
// without loading multi-kilobyte APP1/ICC/XMP payloads into memory. It finds
// SOF0/1/2 dimensions past arbitrarily large headers and explicitly rejects
// 12/14-bit lossless Bayer streams (SOF3) so 24 MB sensor strips are never read.
func probeRawCandidate(rr *rawFileReader, c rawPreviewCandidate) (rawPreviewCandidate, bool) {
	w, h, rejected, ok := probeJPEGDimensionsFromReader(rr, c.off, c.length)
	if rejected {
		return rawPreviewCandidate{}, false
	}
	if ok && w >= 16 && h >= 16 && int64(w)*int64(h) <= 120_000_000 {
		c.w, c.h = w, h
		return c, true
	}
	return rawPreviewCandidate{}, false
}

func probeJPEGDimensionsFromReader(rr *rawFileReader, off, length int64) (w, h int, rejected bool, ok bool) {
	if off < 0 || length < 16 || off > rr.fileSize-length {
		return 0, 0, true, false
	}
	end := off + length
	soi, sok := rr.readSlice(off, 2)
	if !sok || soi[0] != 0xff || soi[1] != 0xd8 {
		return 0, 0, true, false
	}
	pos := off + 2
	for range rawMaxProbeSegments {
		if pos+2 > end {
			return 0, 0, true, false
		}
		// Read a small chunk to skip marker padding bytes without per-byte calls.
		peekN := int(min(int64(32), end-pos))
		chunk, cok := rr.readSlice(pos, peekN)
		if !cok {
			return 0, 0, false, false
		}
		i := 0
		for i < len(chunk) && chunk[i] != 0xff {
			i++
		}
		if i == len(chunk) {
			return 0, 0, true, false
		}
		for i < len(chunk) && chunk[i] == 0xff {
			i++
		}
		if i >= len(chunk) {
			// Keep the final 0xff so the next iteration reads 0xff + marker.
			if i > 1 {
				pos += int64(i - 1)
				continue
			}
			return 0, 0, true, false
		}
		marker := chunk[i]
		pos += int64(i + 1)
		if marker == 0xda || marker == 0xd9 {
			return 0, 0, true, false
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 || marker == 0x00 {
			continue
		}
		if pos+2 > end {
			return 0, 0, true, false
		}
		lenBytes, lok := rr.readSlice(pos, 2)
		if !lok {
			return 0, 0, false, false
		}
		segLen := int(binary.BigEndian.Uint16(lenBytes))
		if segLen < 2 || int64(segLen) > end-pos {
			return 0, 0, true, false
		}
		switch marker {
		case 0xc0, 0xc1, 0xc2:
			if segLen < 8 {
				return 0, 0, true, false
			}
			sof, fok := rr.readSlice(pos+2, 5)
			if !fok {
				return 0, 0, false, false
			}
			if sof[0] != 8 {
				return 0, 0, true, false
			}
			h = int(binary.BigEndian.Uint16(sof[1:3]))
			w = int(binary.BigEndian.Uint16(sof[3:5]))
			if w <= 0 || h <= 0 {
				return 0, 0, true, false
			}
			return w, h, false, true
		case 0xc3, 0xc5, 0xc6, 0xc7, 0xc9, 0xca, 0xcb, 0xcd, 0xce, 0xcf:
			// Lossless (e.g. 12/14-bit Bayer SOF3), differential, or arithmetic SOF.
			return 0, 0, true, false
		}
		pos += int64(segLen)
	}
	return 0, 0, false, false
}

// findEmbeddedExifThumb locates an EXIF IFD1 JPEG thumbnail inside a larger
// embedded JPEG preview (e.g. Fuji RAF or Panasonic RW2) and returns its
// absolute file span.
func findEmbeddedExifThumb(rr *rawFileReader, jpgOff, jpgLen int64) (rawPreviewCandidate, metadata, bool) {
	readN := int(min(jpgLen, int64(rawExifThumbMaxRead)))
	sample, ok := rr.readSlice(jpgOff, readN)
	if !ok || len(sample) < 20 || sample[0] != 0xff || sample[1] != 0xd8 {
		return rawPreviewCandidate{}, metadata{}, false
	}
	for i := 2; i+1 < len(sample); {
		if sample[i] != 0xff {
			i++
			continue
		}
		for i < len(sample) && sample[i] == 0xff {
			i++
		}
		if i >= len(sample) {
			break
		}
		marker := sample[i]
		i++
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 {
			continue
		}
		if i+2 > len(sample) {
			break
		}
		length := int(sample[i])<<8 | int(sample[i+1])
		if length < 2 || length > len(sample)-i {
			break
		}
		segStart := i + 2
		segEnd := i + length
		if marker == 0xe1 && segEnd-segStart >= 14 && bytes.Equal(sample[segStart:segStart+6], []byte("Exif\x00\x00")) {
			tiffRel := segStart + 6
			off, tlen, ifd1Ori, tw, th, tok := exifJPEGThumbnailSpan(sample[tiffRel:segEnd])
			if tok {
				absOff := jpgOff + int64(tiffRel) + int64(off)
				if absOff > jpgOff && int64(tlen) >= 16 && absOff+int64(tlen) <= jpgOff+jpgLen {
					embMeta := parseJPEGMetadata(sample, metadata{})
					return rawPreviewCandidate{
						off:             absOff,
						length:          int64(tlen),
						w:               tw,
						h:               th,
						ifd1Orientation: ifd1Ori,
						fromExifThumb:   true,
					}, embMeta, true
				}
			}
		}
		i += length
	}
	return rawPreviewCandidate{}, metadata{}, false
}

// orderRawPreviews orders verified candidates for the requested target edge:
//   - Grid thumbnails (edge <= thumbnailEdge):
//     1. On Android (USB OTG I/O sensitive): smallest preview >= 160px first so
//     grid scrolling pulls 15-50 KiB instead of megabytes.
//     2. On Desktop: prefer crisp mid-size previews in [320, 2048] (e.g. Nikon
//     640px MakerNote, 1620px SubIFD/PRVW/ARW), picking the smallest >= edge;
//     otherwise prefer a 160px+ lightweight thumbnail (<= 256 KiB, matching
//     regular camera JPEGs) over decoding a multi-megabyte 24-60 MP full JPEG;
//     otherwise fall back to the smallest available preview.
//   - Single-view & zoom (edge > thumbnailEdge):
//     Pick the smallest preview with max(w,h) >= edge (avoiding decoding an
//     8256px full preview when a 2560px mid preview fits the viewport), or the
//     largest available preview when none covers edge.
func orderRawPreviews(previews []rawPreviewCandidate, edge int) []rawPreviewCandidate {
	out := slices.Clone(previews)
	if edge <= thumbnailEdge {
		if isAndroid {
			slices.SortFunc(out, func(a, b rawPreviewCandidate) int {
				aUsable := max(a.w, a.h) >= 160
				bUsable := max(b.w, b.h) >= 160
				if aUsable != bUsable {
					if aUsable {
						return -1
					}
					return 1
				}
				if aUsable {
					if n := compareInt64(a.length, b.length); n != 0 {
						return n
					}
					return compareInt64(int64(a.w)*int64(a.h), int64(b.w)*int64(b.h))
				}
				return compareInt64(int64(b.w)*int64(b.h), int64(a.w)*int64(a.h))
			})
			return out
		}
		thumbTier := func(c rawPreviewCandidate) int {
			d := max(c.w, c.h)
			if d >= 320 && d <= 2048 && c.length <= 1<<20 {
				if d >= edge {
					return 0 // Crisp, lightweight preview covering edge (e.g. Nikon 640px, 1620px)
				}
				return 1 // Crisp preview slightly below edge (e.g. 320-400px)
			}
			if d >= 160 && c.length <= 256<<10 {
				return 2 // Fast EXIF/IFD1/THMB thumbnail (same tier as regular camera JPEGs)
			}
			if d >= edge {
				return 3 // Full-size preview covering edge (decoded with jpegn 1/8 IDCT)
			}
			return 4
		}
		slices.SortFunc(out, func(a, b rawPreviewCandidate) int {
			ta, tb := thumbTier(a), thumbTier(b)
			if ta != tb {
				if ta < tb {
					return -1
				}
				return 1
			}
			switch ta {
			case 0, 3:
				// Both cover edge: pick the smaller one to minimize I/O & decode.
				if n := compareInt64(int64(a.w)*int64(a.h), int64(b.w)*int64(b.h)); n != 0 {
					return n
				}
				return compareInt64(a.length, b.length)
			default:
				// Prefer higher resolution within the same lightweight tier.
				if n := compareInt64(int64(b.w)*int64(b.h), int64(a.w)*int64(a.h)); n != 0 {
					return n
				}
				return compareInt64(a.length, b.length)
			}
		})
		return out
	}

	// Single-view / zoom: smallest candidate covering edge (with a small 6%
	// tolerance matching decodeJPEGAtSize), else largest available candidate.
	minCover := max(1, (edge*15)/16)
	slices.SortFunc(out, func(a, b rawPreviewCandidate) int {
		aCovers := max(a.w, a.h) >= minCover
		bCovers := max(b.w, b.h) >= minCover
		if aCovers != bCovers {
			if aCovers {
				return -1
			}
			return 1
		}
		if aCovers {
			if n := compareInt64(int64(a.w)*int64(a.h), int64(b.w)*int64(b.h)); n != 0 {
				return n
			}
			return compareInt64(a.length, b.length)
		}
		if n := compareInt64(int64(b.w)*int64(b.h), int64(a.w)*int64(a.h)); n != 0 {
			return n
		}
		return compareInt64(b.length, a.length)
	})
	return out
}

func compareInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func readU16Slice(b []byte, off int, little bool) uint16 {
	if off < 0 || off+2 > len(b) {
		return 0
	}
	if little {
		return binary.LittleEndian.Uint16(b[off : off+2])
	}
	return binary.BigEndian.Uint16(b[off : off+2])
}

func readU32Slice(b []byte, off int, little bool) uint32 {
	if off < 0 || off+4 > len(b) {
		return 0
	}
	if little {
		return binary.LittleEndian.Uint32(b[off : off+4])
	}
	return binary.BigEndian.Uint32(b[off : off+4])
}

func readTIFFInt(b []byte, off int, typ uint16, little bool) int {
	switch typ {
	case 3:
		return int(readU16Slice(b, off, little))
	case 4, 13:
		return int(readU32Slice(b, off, little))
	default:
		return 0
	}
}

// collectTIFFPreviewsFromReader traverses IFD0, SubIFDs (0x014a), ExifIFD
// (0x8769), next IFDs, Nikon MakerNote PreviewIFD (0x927c -> 0x0011), and
// Olympus MakerNote CameraSettings previews (0x927c -> 0x2020 -> 0x0101/0x0102)
// across the ENTIRE file using bounded ReadAt page caching.
func collectTIFFPreviewsFromReader(rr *rawFileReader, m metadata) ([]rawPreviewCandidate, metadata) {
	hdr, ok := rr.readSlice(0, 8)
	if !ok || (string(hdr[:2]) != "II" && string(hdr[:2]) != "MM") {
		return nil, m
	}
	little := string(hdr[:2]) == "II"
	magic := readU16Slice(hdr, 2, little)
	if magic != 42 && magic != 85 && magic != 0x4f52 && magic != 0x5352 {
		return nil, m
	}
	isRW2 := magic == 85
	ifd0Off := int64(readU32Slice(hdr, 4, little))

	var out []rawPreviewCandidate
	seen := make(map[int64]bool, 8)
	visitedIFD := make(map[int64]bool, 16)
	ifdCount := 0

	add := func(off, length int64, w, h int) {
		if off <= 0 || length < 16 || length > maxRawPreviewBytes || off > rr.fileSize-length {
			return
		}
		if seen[off] {
			return
		}
		seen[off] = true
		out = append(out, rawPreviewCandidate{off: off, length: length, w: w, h: h})
	}

	var walk func(off int64, depth int, isPrimaryBranch bool)
	walk = func(off int64, depth int, isPrimaryBranch bool) {
		if depth > 6 || ifdCount >= 48 || off < 0 || off+2 > rr.fileSize || visitedIFD[off] {
			return
		}
		visitedIFD[off] = true
		ifdCount++
		cntU, ok := rr.u16At(off, little)
		if !ok {
			return
		}
		count := min(int(cntU), 512)
		tableBytes := count*12 + 4
		if off+2+int64(tableBytes) > rr.fileSize {
			avail := int(rr.fileSize - (off + 2))
			if avail < 12 {
				return
			}
			count = avail / 12
			tableBytes = count * 12
		}
		table, ok := rr.readStable(off+2, tableBytes)
		if !ok {
			return
		}

		var jpgOff, jpgLen int64
		var stripOff, stripLen int64
		var compression, w, h int
		var subIFDs []int64
		var exifIFDs []int64
		var makerOff, makerLen int64

		for i := 0; i < count; i++ {
			entry := i * 12
			if entry+12 > len(table) {
				break
			}
			tag := readU16Slice(table, entry, little)
			typ := readU16Slice(table, entry+2, little)
			n := readU32Slice(table, entry+4, little)
			unit := tiffTypeSize(typ)
			if unit == 0 || n == 0 {
				continue
			}
			total := uint64(n) * uint64(unit)
			inline := total <= 4
			valField := entry + 8

			switch tag {
			case 0x0002: // Panasonic RW2 SensorWidth
				if isRW2 && isPrimaryBranch && n == 1 && (typ == 3 || typ == 4) {
					m.Width = max(m.Width, readTIFFInt(table, valField, typ, little))
				}
			case 0x0003: // Panasonic RW2 SensorHeight
				if isRW2 && isPrimaryBranch && n == 1 && (typ == 3 || typ == 4) {
					m.Height = max(m.Height, readTIFFInt(table, valField, typ, little))
				}
			case 0x002e: // Panasonic RW2 JpgFromRaw
				if isRW2 && !inline && total <= maxRawPreviewBytes {
					add(int64(readU32Slice(table, valField, little)), int64(total), 0, 0)
				}
			case 0x0100:
				if n == 1 && (typ == 3 || typ == 4) {
					w = readTIFFInt(table, valField, typ, little)
					if isPrimaryBranch {
						m.Width = max(m.Width, w)
					}
				}
			case 0x0101:
				if n == 1 && (typ == 3 || typ == 4) {
					h = readTIFFInt(table, valField, typ, little)
					if isPrimaryBranch {
						m.Height = max(m.Height, h)
					}
				}
			case 0x0103:
				if n == 1 && (typ == 3 || typ == 4) {
					compression = readTIFFInt(table, valField, typ, little)
				}
			case 0x010f, 0x0110:
				if isPrimaryBranch && total <= 256 && (m.Camera == "" || tag == 0x0110) {
					var rawStr string
					if inline {
						rawStr = strings.TrimRight(string(table[valField:valField+int(total)]), "\x00")
					} else {
						rawStr = rr.asciiAt(int64(readU32Slice(table, valField, little)), int(total))
					}
					v := strings.TrimSpace(rawStr)
					if v != "" {
						if tag == 0x010f && m.Camera == "" {
							m.Camera = v
						} else if tag == 0x0110 {
							if m.Camera == "" {
								m.Camera = v
							} else if !strings.Contains(m.Camera, v) {
								m.Camera += " " + v
							}
						}
					}
				}
			case 0x0112:
				// Only trust primary IFD0 orientation so IFD1 thumbnail orientation never pollutes primary metadata.
				if depth == 0 && isPrimaryBranch && n == 1 && (typ == 3 || typ == 4) && m.Orientation == 0 {
					m.Orientation = readTIFFInt(table, valField, typ, little)
				}
			case 0x0201:
				if n == 1 && (typ == 3 || typ == 4) {
					jpgOff = int64(uint32(readTIFFInt(table, valField, typ, little)))
				}
			case 0x0202:
				if n == 1 && (typ == 3 || typ == 4) {
					jpgLen = int64(uint32(readTIFFInt(table, valField, typ, little)))
				}
			case 0x0111:
				if n == 1 && (typ == 3 || typ == 4) {
					stripOff = int64(uint32(readTIFFInt(table, valField, typ, little)))
				}
			case 0x0117:
				if n == 1 && (typ == 3 || typ == 4) {
					stripLen = int64(uint32(readTIFFInt(table, valField, typ, little)))
				}
			case 0x0132, 0x9003:
				if isPrimaryBranch && !inline && total <= 64 && (m.Captured.IsZero() || tag == 0x9003) {
					if t, tok := parseEXIFTime(strings.TrimSpace(rr.asciiAt(int64(readU32Slice(table, valField, little)), int(total)))); tok {
						m.Captured = t
					}
				}
			case 0x8827:
				if isPrimaryBranch && m.ISO == "" && (typ == 3 || typ == 4) {
					var iso int
					if inline {
						iso = readTIFFInt(table, valField, typ, little)
					} else {
						valOff := int64(readU32Slice(table, valField, little))
						if typ == 3 {
							if v, vok := rr.u16At(valOff, little); vok {
								iso = int(v)
							}
						} else if v, vok := rr.u32At(valOff, little); vok {
							iso = int(v)
						}
					}
					if iso > 0 {
						m.ISO = fmt.Sprintf("ISO %d", iso)
					}
				}
			case 0x829a:
				if isPrimaryBranch && m.Shutter == "" && typ == 5 && n == 1 {
					if num, den, rok := rr.rationalAt(int64(readU32Slice(table, valField, little)), little); rok && num > 0 {
						m.Shutter = formatExposure(num, den)
					}
				}
			case 0x829d:
				if isPrimaryBranch && m.Aperture == "" && typ == 5 && n == 1 {
					if num, den, rok := rr.rationalAt(int64(readU32Slice(table, valField, little)), little); rok && num > 0 {
						m.Aperture = fmt.Sprintf("f/%s", formatNumber(num, den))
					}
				}
			case 0x920a:
				if isPrimaryBranch && m.FocalLength == "" && typ == 5 && n == 1 {
					if num, den, rok := rr.rationalAt(int64(readU32Slice(table, valField, little)), little); rok && num > 0 {
						m.FocalLength = formatNumber(num, den) + " mm"
					}
				}
			case 0xa002:
				if isPrimaryBranch && n == 1 && (typ == 3 || typ == 4) {
					m.Width = max(m.Width, readTIFFInt(table, valField, typ, little))
				}
			case 0xa003:
				if isPrimaryBranch && n == 1 && (typ == 3 || typ == 4) {
					m.Height = max(m.Height, readTIFFInt(table, valField, typ, little))
				}
			case 0xa434:
				if isPrimaryBranch && m.Lens == "" && total <= 256 {
					if inline {
						m.Lens = strings.TrimSpace(strings.TrimRight(string(table[valField:valField+int(total)]), "\x00"))
					} else {
						m.Lens = strings.TrimSpace(rr.asciiAt(int64(readU32Slice(table, valField, little)), int(total)))
					}
				}
			case 0x927c: // MakerNote (Nikon PreviewIFD 0x0011, Olympus CameraSettings 0x2020)
				if !inline && total >= 16 && total <= 64<<20 {
					makerOff = int64(readU32Slice(table, valField, little))
					makerLen = int64(total)
				}
			case 0x014a, 0x8769:
				if typ == 4 || typ == 13 {
					cnt := min(int(n), 16)
					if inline {
						target := int64(readU32Slice(table, valField, little))
						if tag == 0x8769 {
							exifIFDs = append(exifIFDs, target)
						} else {
							subIFDs = append(subIFDs, target)
						}
					} else {
						arrOff := int64(readU32Slice(table, valField, little))
						if arr, aok := rr.readStable(arrOff, cnt*4); aok {
							for k := 0; k < cnt; k++ {
								target := int64(readU32Slice(arr, k*4, little))
								if tag == 0x8769 {
									exifIFDs = append(exifIFDs, target)
								} else {
									subIFDs = append(subIFDs, target)
								}
							}
						}
					}
				}
			}
		}

		if jpgOff > 0 && jpgLen >= 16 {
			add(jpgOff, jpgLen, w, h)
		}
		if stripOff > 0 && stripLen >= 16 && stripLen <= 32<<20 && (compression == 6 || compression == 7) {
			add(stripOff, stripLen, w, h)
		}
		if makerOff > 0 && makerLen >= 16 {
			collectMakerNotePreviews(rr, makerOff, makerLen, little, add)
		}
		for _, sub := range subIFDs {
			walk(sub, depth+1, isPrimaryBranch)
		}
		for _, ex := range exifIFDs {
			walk(ex, depth+1, isPrimaryBranch)
		}
		if len(table) >= count*12+4 {
			if next := int64(readU32Slice(table, count*12, little)); next > 0 {
				walk(next, depth+1, false)
			}
		}
	}

	walk(ifd0Off, 0, true)
	return out, m
}

// collectMakerNotePreviews extracts vendor-specific embedded JPEG previews
// stored inside EXIF MakerNote blocks without scanning sensor data:
//   - Nikon Type-3 MakerNote ("Nikon\x00..." + inner TIFF) -> tag 0x0011 (PreviewIFD)
//   - Olympus / OM System MakerNote ("OLYMPUS\x00II/MM" / "OLYMP\x00") ->
//     tag 0x2020 (CameraSettings) -> 0x0101/0x0102 (PreviewImageStart/Length)
func collectMakerNotePreviews(rr *rawFileReader, makerOff, makerLen int64, parentLittle bool, add func(off, length int64, w, h int)) {
	if makerOff <= 0 || makerOff+18 > rr.fileSize {
		return
	}
	hdr, ok := rr.readStable(makerOff, int(min(makerLen, 24)))
	if !ok || len(hdr) < 12 {
		return
	}

	// 1. Nikon Type-3 MakerNote ("Nikon\x00" + 4 version bytes + embedded TIFF header).
	if len(hdr) >= 18 && bytes.Equal(hdr[:6], []byte("Nikon\x00")) && (string(hdr[10:12]) == "II" || string(hdr[10:12]) == "MM") {
		base := makerOff + 10
		innerLittle := string(hdr[10:12]) == "II"
		if readU16Slice(hdr, 12, innerLittle) != 42 {
			return
		}
		ifdRel := int64(readU32Slice(hdr, 14, innerLittle))
		parseNikonMakerIFD(rr, base, base+ifdRel, innerLittle, add)
		return
	}

	// 2. Olympus / OM System MakerNote v2 ("OLYMPUS\x00II" / "OLYMPUS\x00MM" + 2 bytes, IFD at +12).
	if len(hdr) >= 14 && bytes.Equal(hdr[:8], []byte("OLYMPUS\x00")) && (string(hdr[8:10]) == "II" || string(hdr[8:10]) == "MM") {
		innerLittle := string(hdr[8:10]) == "II"
		parseOlympusMakerIFD(rr, makerOff, makerOff+12, innerLittle, add)
		return
	}

	// 3. Older Olympus MakerNote ("OLYMP\x00" + 2 bytes, IFD at +8, file-absolute offsets).
	if len(hdr) >= 10 && bytes.Equal(hdr[:6], []byte("OLYMP\x00")) {
		parseOlympusMakerIFD(rr, 0, makerOff+8, parentLittle, add)
		return
	}
}

func parseNikonMakerIFD(rr *rawFileReader, base, ifdOff int64, little bool, add func(off, length int64, w, h int)) {
	cntU, ok := rr.u16At(ifdOff, little)
	if !ok {
		return
	}
	count := min(int(cntU), 256)
	if count == 0 {
		return
	}
	table, ok := rr.readStable(ifdOff+2, count*12)
	if !ok {
		return
	}
	for i := 0; i < count; i++ {
		entry := i * 12
		tag := readU16Slice(table, entry, little)
		if tag != 0x0011 { // NikonPreviewIFD
			continue
		}
		typ := readU16Slice(table, entry+2, little)
		n := readU32Slice(table, entry+4, little)
		if n != 1 || (typ != 4 && typ != 13) {
			continue
		}
		prevRel := int64(readU32Slice(table, entry+8, little))
		parseNikonPreviewIFD(rr, base, base+prevRel, little, add)
		return
	}
}

func parseNikonPreviewIFD(rr *rawFileReader, base, ifdOff int64, little bool, add func(off, length int64, w, h int)) {
	cntU, ok := rr.u16At(ifdOff, little)
	if !ok {
		return
	}
	count := min(int(cntU), 64)
	if count == 0 {
		return
	}
	table, ok := rr.readStable(ifdOff+2, count*12)
	if !ok {
		return
	}
	var start, length int64
	var w, h int
	for i := 0; i < count; i++ {
		entry := i * 12
		tag := readU16Slice(table, entry, little)
		typ := readU16Slice(table, entry+2, little)
		n := readU32Slice(table, entry+4, little)
		if n != 1 || (typ != 3 && typ != 4) {
			continue
		}
		val := int64(uint32(readTIFFInt(table, entry+8, typ, little)))
		switch tag {
		case 0x0100:
			w = int(val)
		case 0x0101:
			h = int(val)
		case 0x0201:
			start = val
		case 0x0202:
			length = val
		}
	}
	if start <= 0 || length < 16 || length > maxRawPreviewBytes {
		return
	}
	relAbs := base + start
	if rr.startsWithSOI(relAbs) {
		add(relAbs, length, w, h)
	} else if rr.startsWithSOI(start) {
		add(start, length, w, h)
	}
}

func parseOlympusMakerIFD(rr *rawFileReader, base, ifdOff int64, little bool, add func(off, length int64, w, h int)) {
	cntU, ok := rr.u16At(ifdOff, little)
	if !ok {
		return
	}
	count := min(int(cntU), 256)
	if count == 0 {
		return
	}
	table, ok := rr.readStable(ifdOff+2, count*12)
	if !ok {
		return
	}
	var directStart, directLen int64
	var csRel int64
	for i := 0; i < count; i++ {
		entry := i * 12
		tag := readU16Slice(table, entry, little)
		typ := readU16Slice(table, entry+2, little)
		n := readU32Slice(table, entry+4, little)
		switch tag {
		case 0x0101: // PreviewImageStart
			if n == 1 && (typ == 3 || typ == 4) {
				directStart = int64(uint32(readTIFFInt(table, entry+8, typ, little)))
			}
		case 0x0102: // PreviewImageLength
			if n == 1 && (typ == 3 || typ == 4) {
				directLen = int64(uint32(readTIFFInt(table, entry+8, typ, little)))
			}
		case 0x0280: // Inline PreviewImage blob (older Olympus bodies)
			if typ == 7 && n >= 16 && uint64(n) <= maxRawPreviewBytes {
				off := int64(readU32Slice(table, entry+8, little))
				if base > 0 && rr.startsWithSOI(base+off) {
					add(base+off, int64(n), 0, 0)
				} else if rr.startsWithSOI(off) {
					add(off, int64(n), 0, 0)
				}
			}
		case 0x2020: // CameraSettings sub-IFD
			if n == 1 && (typ == 4 || typ == 13) {
				csRel = int64(readU32Slice(table, entry+8, little))
			}
		}
	}
	tryAddOlympus := func(start, length int64) {
		if start <= 0 || length < 16 || length > maxRawPreviewBytes {
			return
		}
		if base > 0 && rr.startsWithSOI(base+start) {
			add(base+start, length, 0, 0)
		} else if rr.startsWithSOI(start) {
			add(start, length, 0, 0)
		}
	}
	tryAddOlympus(directStart, directLen)
	if csRel > 0 {
		csOff := csRel
		if base > 0 && base+csRel+2 <= rr.fileSize {
			csOff = base + csRel
		}
		csCntU, ok := rr.u16At(csOff, little)
		if !ok {
			return
		}
		csCount := min(int(csCntU), 256)
		csTable, ok := rr.readStable(csOff+2, csCount*12)
		if !ok {
			return
		}
		var start, length int64
		for i := 0; i < csCount; i++ {
			entry := i * 12
			tag := readU16Slice(csTable, entry, little)
			typ := readU16Slice(csTable, entry+2, little)
			n := readU32Slice(csTable, entry+4, little)
			if n != 1 || (typ != 3 && typ != 4) {
				continue
			}
			val := int64(uint32(readTIFFInt(csTable, entry+8, typ, little)))
			switch tag {
			case 0x0101:
				start = val
			case 0x0102:
				length = val
			}
		}
		tryAddOlympus(start, length)
	}
}

// collectCR3PreviewsFromReader extracts all preview tiers from a Canon CR3
// container: THMB (160px), PRVW (1620px), and full-resolution JPEG tracks in
// moov/trak (via stco/co64 + stsz) without scanning mdat. It also harvests
// CMT1/CMT2 EXIF metadata when moov sits past the initial 256 KiB prefix.
func collectCR3PreviewsFromReader(rr *rawFileReader, m metadata) ([]rawPreviewCandidate, metadata) {
	readBoxHeader := func(pos, limit int64) (boxType string, payloadStart, boxEnd int64, ok bool) {
		if pos < 0 || pos+8 > limit {
			return "", 0, 0, false
		}
		hdr, hok := rr.readSlice(pos, 8)
		if !hok {
			return "", 0, 0, false
		}
		size := uint64(binary.BigEndian.Uint32(hdr[:4]))
		boxType = string(hdr[4:8])
		header := uint64(8)
		if size == 1 {
			extHdr, eok := rr.readSlice(pos+8, 8)
			if !eok {
				return "", 0, 0, false
			}
			size = binary.BigEndian.Uint64(extHdr)
			header = 16
		} else if size == 0 {
			size = uint64(limit - pos)
		}
		if size < header || size > uint64(limit-pos) || size > uint64(math.MaxInt64) {
			return "", 0, 0, false
		}
		return boxType, pos + int64(header), pos + int64(size), true
	}

	findBoxJPEG := func(start, end int64) (rawPreviewCandidate, bool) {
		if end-start < 20 || end-start > maxRawPreviewBytes {
			return rawPreviewCandidate{}, false
		}
		head, ok := rr.readSlice(start, int(min(int64(64), end-start)))
		if !ok {
			return rawPreviewCandidate{}, false
		}
		idx := bytes.Index(head, []byte{0xff, 0xd8, 0xff})
		if idx < 0 {
			return rawPreviewCandidate{}, false
		}
		off := start + int64(idx)
		return rawPreviewCandidate{off: off, length: end - off}, true
	}

	parseTrackPreview := func(trakStart, trakEnd int64) (rawPreviewCandidate, bool) {
		var chunkOff, sampleSize int64
		var walkBox func(start, end int64, depth int)
		walkBox = func(start, end int64, depth int) {
			if depth > 4 {
				return
			}
			pos := start
			for range 32 {
				bType, pStart, bEnd, ok := readBoxHeader(pos, end)
				if !ok {
					break
				}
				switch bType {
				case "mdia", "minf", "stbl":
					walkBox(pStart, bEnd, depth+1)
				case "stco":
					if bEnd-pStart >= 12 {
						if b, bok := rr.readSlice(pStart, 12); bok && binary.BigEndian.Uint32(b[4:8]) >= 1 {
							chunkOff = int64(binary.BigEndian.Uint32(b[8:12]))
						}
					}
				case "co64":
					if bEnd-pStart >= 16 {
						if b, bok := rr.readSlice(pStart, 16); bok && binary.BigEndian.Uint32(b[4:8]) >= 1 {
							offU := binary.BigEndian.Uint64(b[8:16])
							if offU <= uint64(math.MaxInt64) {
								chunkOff = int64(offU)
							}
						}
					}
				case "stsz":
					if bEnd-pStart >= 12 {
						if b, bok := rr.readSlice(pStart, int(min(bEnd-pStart, 16))); bok {
							fixed := binary.BigEndian.Uint32(b[4:8])
							cnt := binary.BigEndian.Uint32(b[8:12])
							if fixed > 0 {
								sampleSize = int64(fixed)
							} else if cnt >= 1 && len(b) >= 16 {
								sampleSize = int64(binary.BigEndian.Uint32(b[12:16]))
							}
						}
					}
				}
				pos = bEnd
			}
		}
		walkBox(trakStart, trakEnd, 0)
		if chunkOff > 0 && sampleSize >= 16 && sampleSize <= maxRawPreviewBytes && chunkOff <= rr.fileSize-sampleSize {
			return rawPreviewCandidate{off: chunkOff, length: sampleSize}, true
		}
		return rawPreviewCandidate{}, false
	}

	var out []rawPreviewCandidate
	var pos int64
	for range 64 {
		boxType, payloadStart, boxEnd, ok := readBoxHeader(pos, rr.fileSize)
		if !ok {
			break
		}
		switch boxType {
		case "moov":
			cPos := payloadStart
			for range 64 {
				cType, cStart, cEnd, cok := readBoxHeader(cPos, boxEnd)
				if !cok {
					break
				}
				switch cType {
				case "uuid":
					if cEnd-cStart > 16 {
						if u, uok := rr.readSlice(cStart, 16); uok && bytes.Equal(u, cr3CanonUUID) {
							mPos := cStart + 16
							for range 32 {
								mType, mStart, mEnd, mok := readBoxHeader(mPos, cEnd)
								if !mok {
									break
								}
								switch mType {
								case "THMB", "PRVW":
									if cand, ok := findBoxJPEG(mStart, mEnd); ok {
										out = append(out, cand)
									}
								case "CMT1":
									if m.Orientation == 0 || m.Camera == "" || mEnd > int64(len(rr.prefix)) {
										n := int(min(mEnd-mStart, int64(jpegHeaderReadLimit)))
										if buf, bok := rr.readSlice(mStart, n); bok {
											m = parseTIFFPrimary(buf, m)
										}
									}
								case "CMT2":
									if m.ISO == "" || m.Shutter == "" || m.Aperture == "" || m.FocalLength == "" || m.Lens == "" || m.Captured.IsZero() || mEnd > int64(len(rr.prefix)) {
										n := int(min(mEnd-mStart, int64(jpegHeaderReadLimit)))
										if buf, bok := rr.readSlice(mStart, n); bok {
											m = parseTIFFPrimary(buf, m)
										}
									}
								}
								mPos = mEnd
							}
						}
					}
				case "trak":
					if cand, ok := parseTrackPreview(cStart, cEnd); ok {
						out = append(out, cand)
					}
				}
				cPos = cEnd
			}
		case "uuid":
			if boxEnd-payloadStart > 16 {
				if u, uok := rr.readSlice(payloadStart, 16); uok && bytes.Equal(u, cr3PreviewUUID) {
					mPos := payloadStart + 16
					for range 16 {
						mType, mStart, mEnd, mok := readBoxHeader(mPos, boxEnd)
						if !mok {
							break
						}
						if mType == "PRVW" || mType == "THMB" {
							if cand, ok := findBoxJPEG(mStart, mEnd); ok {
								out = append(out, cand)
							}
						}
						mPos = mEnd
					}
				}
			}
		}
		pos = boxEnd
	}
	return out, m
}

// Many camera RAW files carry a normal JPEG made by the camera. Choose the
// largest complete embedded JPEG, not the first EXIF thumbnail. Discovered
// preview spans are cached in globalRawIndex so even non-standard RAW layouts
// only scan once and serve subsequent requests via direct ReadAt.
func embeddedJPEG(ctx context.Context, path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var data []byte
	var fileSize, modNano int64
	isRegular := false
	if st, statErr := f.Stat(); statErr == nil && st.Mode().IsRegular() {
		isRegular = true
		fileSize = st.Size()
		modNano = st.ModTime().UnixNano()
		key := rawIndexKey{path: path, size: fileSize, modNano: modNano}
		if old, ok := globalRawIndex.get(key); ok && old != nil && old.noFastPath && old.scannedFallback && len(old.previews) == 0 {
			return nil, errors.New("未找到可用的内嵌预览")
		}
		size := min(fileSize, int64(maxRawFallbackScan))
		data = make([]byte, size)
		n, readErr := io.ReadFull(f, data)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil, readErr
		}
		data = data[:n]
	} else {
		data, err = io.ReadAll(io.LimitReader(f, maxRawFallbackScan))
		if err != nil {
			return nil, err
		}
	}
	var best []byte
	var area int64
	var discovered []rawPreviewCandidate
	for at := 0; at < len(data)-2; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		offset := bytes.Index(data[at:], []byte{0xff, 0xd8})
		if offset < 0 {
			break
		}
		at += offset
		n := jpegLength(data[at:])
		if n > 0 {
			candidate := data[at : at+n]
			if w, h, ok := jpegDimensions(candidate); ok && w >= 16 && h >= 16 {
				pixels := int64(w) * int64(h)
				if pixels <= 120_000_000 {
					discovered = append(discovered, rawPreviewCandidate{
						off:    int64(at),
						length: int64(n),
						w:      w,
						h:      h,
					})
					if pixels > area {
						best, area = candidate, pixels
					}
				}
			}
			at += n
		} else {
			at += 2
		}
	}
	if len(best) == 0 {
		if isRegular {
			key := rawIndexKey{path: path, size: fileSize, modNano: modNano}
			if old, ok := globalRawIndex.get(key); ok && old != nil {
				if !old.scannedFallback {
					cp := *old
					cp.scannedFallback = true
					globalRawIndex.put(key, &cp)
				}
			} else {
				globalRawIndex.put(key, &rawFileIndex{noFastPath: true, scannedFallback: true})
			}
		}
		return nil, errors.New("未找到可用的内嵌预览")
	}
	if isRegular && len(discovered) > 0 {
		maxEdge := 0
		for _, c := range discovered {
			if e := max(c.w, c.h); e > maxEdge {
				maxEdge = e
			}
		}
		key := rawIndexKey{path: path, size: fileSize, modNano: modNano}
		prevMeta := metadata{}
		hasMeta := false
		if old, ok := globalRawIndex.get(key); ok && old != nil {
			prevMeta, hasMeta = old.meta, old.hasMeta
		}
		globalRawIndex.put(key, &rawFileIndex{
			meta:            prevMeta,
			hasMeta:         hasMeta,
			previews:        discovered,
			maxPreviewEdge:  maxEdge,
			scannedFallback: true,
		})
	}
	return bytes.Clone(best), nil
}

// Walk JPEG segments, skipping APP payloads and stuffed entropy bytes. An
// EOI inside an EXIF thumbnail must not end its containing full-size JPEG.
func jpegLength(b []byte) int {
	if len(b) < 2 || b[0] != 0xff || b[1] != 0xd8 {
		return 0
	}
	for i := 2; i < len(b); {
		if b[i] != 0xff {
			return 0
		}
		for i < len(b) && b[i] == 0xff {
			i++
		}
		if i == len(b) {
			return 0
		}
		marker := b[i]
		i++
		if marker == 0xd9 {
			return i
		}
		if marker == 0xd8 || marker == 0x00 {
			return 0
		}
		if marker == 1 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		if i+2 > len(b) {
			return 0
		}
		length := int(b[i])<<8 | int(b[i+1])
		if length < 2 || length > len(b)-i {
			return 0
		}
		i += length
		if marker != 0xda {
			continue
		}
		for i < len(b) {
			p := bytes.IndexByte(b[i:], 0xff)
			if p < 0 {
				return 0
			}
			i += p
			j := i + 1
			for j < len(b) && b[j] == 0xff {
				j++
			}
			if j == len(b) {
				return 0
			}
			if b[j] == 0 || b[j] >= 0xd0 && b[j] <= 0xd7 {
				i = j + 1
				continue
			}
			break
		}
	}
	return 0
}
