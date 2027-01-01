package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"sync"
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
// parent JPEG's EXIF metadata (including IFD0 Orientation) from the same
// bounded prefix read so portrait thumbnails orient correctly without extra I/O.
func readJPEGThumbnailWithMeta(ctx context.Context, path string) (jpegThumbnail, error) {
	if err := ctx.Err(); err != nil {
		return jpegThumbnail{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return jpegThumbnail{}, err
	}
	defer f.Close()
	// Keep this a small prefix read: JPEG APP1 EXIF segments are capped at
	// 64 KiB by the JPEG spec, so 256 KiB covers EXIF thumbnails and leading
	// APP headers without pulling megabytes over USB OTG.
	bufPtr := headerBufPool256K.Get().(*[]byte)
	defer headerBufPool256K.Put(bufPtr)
	buf := *bufPtr
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return jpegThumbnail{}, err
	}
	return jpegThumbnailWithMetaFromData(buf[:n])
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
		if length < 2 || i+length > len(data) {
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

func exifJPEGThumbnailInfo(tiff []byte) ([]byte, int, bool) {
	if len(tiff) < 8 || (string(tiff[:2]) != "II" && string(tiff[:2]) != "MM") {
		return nil, 0, false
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
		return nil, 0, false
	}
	ifd := int(u32(4))
	if ifd < 0 || ifd+2 > len(tiff) {
		return nil, 0, false
	}
	count := int(u16(ifd))
	nextAt := ifd + 2 + count*12
	if nextAt+4 > len(tiff) {
		return nil, 0, false
	}
	ifd = int(u32(nextAt)) // IFD1 contains the JPEG thumbnail pointers.
	if ifd <= 0 || ifd+2 > len(tiff) {
		return nil, 0, false
	}
	count = int(u16(ifd))
	var offset, length uint32
	ifd1Ori := 0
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
			offset = val
		case 0x0202:
			length = val
		}
	}
	if offset == 0 || length < 16 || uint64(offset)+uint64(length) > uint64(len(tiff)) {
		return nil, 0, false
	}
	thumb := tiff[offset : offset+length]
	if _, _, ok := jpegDimensions(thumb); !ok {
		return nil, 0, false
	}
	return bytes.Clone(thumb), ifd1Ori, true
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
	off    int64
	length int64
	w, h   int
}

// fastRawPreview locates an embedded JPEG preview directly from the RAW
// container's header directory (TIFF IFDs/SubIFDs, Fuji RAF header, or Canon
// CR3 boxes) and seeks straight to the chosen JPEG without reading the tens of
// megabytes of compressed Bayer sensor data. It returns ok=false when the file
// uses an unrecognized layout so callers can fall back to embeddedJPEG.
func fastRawPreview(ctx context.Context, path, ext string, edge int) ([]byte, metadata, bool, bool) {
	if ctx.Err() != nil {
		return nil, metadata{}, false, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, metadata{}, false, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() < 16 {
		return nil, metadata{}, false, false
	}
	fileSize := st.Size()

	bufPtr := headerBufPool256K.Get().(*[]byte)
	defer headerBufPool256K.Put(bufPtr)
	hdrBuf := *bufPtr
	readN := int(min(fileSize, int64(len(hdrBuf))))
	n, err := io.ReadFull(f, hdrBuf[:readN])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, metadata{}, false, false
	}
	header := hdrBuf[:n]

	rawMeta := metadataFromBytes(header, ext)
	if rawMeta.Orientation == 0 {
		rawMeta = readSeekedMetadata(path, ext, header, rawMeta)
	}

	var cands []rawPreviewCandidate
	switch {
	case bytes.HasPrefix(header, []byte("FUJIFILMCCD-RAW ")) && len(header) >= 92:
		off := int64(binary.BigEndian.Uint32(header[84:88]))
		length := int64(binary.BigEndian.Uint32(header[88:92]))
		if off >= 92 && length >= 16 && length <= 64<<20 && off <= fileSize-length {
			cands = append(cands, rawPreviewCandidate{off: off, length: length})
		}
	case len(header) >= 12 && string(header[4:8]) == "ftyp":
		cands = collectCR3Previews(f, fileSize)
	case len(header) >= 8 && (string(header[:2]) == "II" || string(header[:2]) == "MM"):
		cands = collectTIFFPreviews(header, fileSize)
	}
	if len(cands) == 0 {
		return nil, rawMeta, false, false
	}

	// Probe exact SOF dimensions for any candidate lacking them (and reject
	// lossless Bayer SOF3 strips) with a tiny 4 KiB read before pulling bytes.
	var probe [4096]byte
	valid := cands[:0]
	for _, c := range cands {
		if ctx.Err() != nil {
			return nil, metadata{}, false, false
		}
		var sample []byte
		if c.off+min(c.length, int64(len(probe))) <= int64(len(header)) {
			sample = header[c.off : c.off+min(c.length, int64(len(probe)))]
		} else {
			if _, err := f.Seek(c.off, io.SeekStart); err != nil {
				continue
			}
			pn := int(min(c.length, int64(len(probe))))
			got, _ := io.ReadFull(f, probe[:pn])
			sample = probe[:got]
		}
		if len(sample) < 4 || sample[0] != 0xff || sample[1] != 0xd8 {
			continue
		}
		if w, h, ok := jpegDimensions(sample); ok && w >= 16 && h >= 16 && int64(w)*int64(h) <= 120_000_000 {
			c.w, c.h = w, h
			valid = append(valid, c)
		} else if c.w >= 16 && c.h >= 16 && int64(c.w)*int64(c.h) <= 120_000_000 {
			// SOF sat past the first 4 KiB (large APP1/ICC); keep and validate after read.
			valid = append(valid, c)
		}
	}
	if len(valid) == 0 {
		return nil, rawMeta, false, false
	}

	// Order candidates: for grid thumbnails pick the smallest preview that
	// covers edge (avoiding decoding a 24 MP full preview for a 420px cell);
	// for single-view previews pick the largest available preview.
	if edge <= thumbnailEdge {
		slices.SortFunc(valid, func(a, b rawPreviewCandidate) int {
			aCovers := max(a.w, a.h) >= edge
			bCovers := max(b.w, b.h) >= edge
			if aCovers != bCovers {
				if aCovers {
					return -1
				}
				return 1
			}
			if aCovers {
				// Both cover edge: pick the smaller one to minimize I/O & decode.
				if n := compareInt64(int64(a.w)*int64(a.h), int64(b.w)*int64(b.h)); n != 0 {
					return n
				}
				return compareInt64(a.length, b.length)
			}
			// Neither covers edge: pick the largest available thumbnail.
			if n := compareInt64(int64(b.w)*int64(b.h), int64(a.w)*int64(a.h)); n != 0 {
				return n
			}
			return compareInt64(b.length, a.length)
		})
	} else {
		slices.SortFunc(valid, func(a, b rawPreviewCandidate) int {
			if n := compareInt64(int64(b.w)*int64(b.h), int64(a.w)*int64(a.h)); n != 0 {
				return n
			}
			return compareInt64(b.length, a.length)
		})
	}

	for _, c := range valid {
		if ctx.Err() != nil {
			return nil, metadata{}, false, false
		}
		var out []byte
		if c.off+c.length <= int64(len(header)) {
			out = bytes.Clone(header[c.off : c.off+c.length])
		} else {
			if _, err := f.Seek(c.off, io.SeekStart); err != nil {
				continue
			}
			out = make([]byte, c.length)
			if _, err := io.ReadFull(f, out); err != nil {
				continue
			}
		}
		if w, h, ok := jpegDimensions(out); ok && w >= 16 && h >= 16 && int64(w)*int64(h) <= 120_000_000 {
			return out, rawMeta, true, true
		}
	}
	return nil, rawMeta, false, false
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

func collectTIFFPreviews(header []byte, fileSize int64) []rawPreviewCandidate {
	if len(header) < 8 || (string(header[:2]) != "II" && string(header[:2]) != "MM") {
		return nil
	}
	r := tiffReader{b: header, little: string(header[:2]) == "II"}
	magic := r.u16(2)
	if magic != 42 && magic != 85 && magic != 0x4f52 && magic != 0x5352 {
		return nil
	}
	isRW2 := magic == 85
	var out []rawPreviewCandidate
	seen := make(map[int64]bool, 8)
	visitedIFD := make(map[int]bool, 8)

	add := func(off, length int64, w, h int) {
		if off <= 0 || length < 16 || length > 64<<20 || off > fileSize-length {
			return
		}
		if seen[off] {
			return
		}
		seen[off] = true
		out = append(out, rawPreviewCandidate{off: off, length: length, w: w, h: h})
	}

	var walk func(off, depth int)
	walk = func(off, depth int) {
		if depth > 4 || off < 0 || off+2 > len(r.b) || visitedIFD[off] {
			return
		}
		visitedIFD[off] = true
		count := int(r.u16(off))
		base := off + 2
		var jpgOff, jpgLen int64
		var stripOff, stripLen int64
		var compression, w, h int
		var subIFDs []int
		for i := 0; i < count; i++ {
			entry := base + i*12
			if entry+12 > len(r.b) {
				break
			}
			tag := r.u16(entry)
			typ := r.u16(entry + 2)
			n := r.u32(entry + 4)
			unit := tiffTypeSize(typ)
			if unit == 0 || n == 0 {
				continue
			}
			value := entry + 8
			total := uint64(n) * uint64(unit)
			inline := total <= 4
			switch tag {
			case 0x002e: // Panasonic RW2 JpgFromRaw
				if isRW2 && total > 4 && total <= 64<<20 {
					add(int64(r.u32(value)), int64(total), 0, 0)
				}
			case 0x0100:
				if n == 1 && (typ == 3 || typ == 4) {
					w = r.integer(value, typ)
				}
			case 0x0101:
				if n == 1 && (typ == 3 || typ == 4) {
					h = r.integer(value, typ)
				}
			case 0x0103:
				if n == 1 && (typ == 3 || typ == 4) {
					compression = r.integer(value, typ)
				}
			case 0x0201:
				if n == 1 && (typ == 3 || typ == 4) {
					jpgOff = int64(uint32(r.integer(value, typ)))
				}
			case 0x0202:
				if n == 1 && (typ == 3 || typ == 4) {
					jpgLen = int64(uint32(r.integer(value, typ)))
				}
			case 0x0111:
				if n == 1 && (typ == 3 || typ == 4) {
					stripOff = int64(uint32(r.integer(value, typ)))
				}
			case 0x0117:
				if n == 1 && (typ == 3 || typ == 4) {
					stripLen = int64(uint32(r.integer(value, typ)))
				}
			case 0x014a, 0x8769:
				if typ == 4 || typ == 13 {
					ptr := value
					if !inline {
						ptr = int(r.u32(value))
					}
					if ptr >= 0 && uint64(ptr)+uint64(min(int(n), 16))*4 <= uint64(len(r.b)) {
						for k := 0; k < min(int(n), 16); k++ {
							subIFDs = append(subIFDs, int(r.u32(ptr+k*4)))
						}
					}
				}
			}
		}
		if jpgOff > 0 && jpgLen >= 16 {
			add(jpgOff, jpgLen, w, h)
		}
		if stripOff > 0 && stripLen >= 16 && stripLen <= 24<<20 && (compression == 6 || compression == 7) {
			add(stripOff, stripLen, w, h)
		}
		for _, sub := range subIFDs {
			walk(sub, depth+1)
		}
		if next := int(r.u32(base + count*12)); next > 0 {
			walk(next, depth+1)
		}
	}

	walk(int(r.u32(4)), 0)
	return out
}

func collectCR3Previews(f *os.File, fileSize int64) []rawPreviewCandidate {
	readBoxHeader := func(pos, limit int64) (boxType string, payloadStart, boxEnd int64, ok bool) {
		if pos < 0 || pos+8 > limit {
			return "", 0, 0, false
		}
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return "", 0, 0, false
		}
		var hdr [16]byte
		if _, err := io.ReadFull(f, hdr[:8]); err != nil {
			return "", 0, 0, false
		}
		size := uint64(binary.BigEndian.Uint32(hdr[:4]))
		boxType = string(hdr[4:8])
		header := uint64(8)
		if size == 1 {
			if pos+16 > limit {
				return "", 0, 0, false
			}
			if _, err := io.ReadFull(f, hdr[8:16]); err != nil {
				return "", 0, 0, false
			}
			size = binary.BigEndian.Uint64(hdr[8:16])
			header = 16
		} else if size == 0 {
			size = uint64(limit - pos)
		}
		if size < header || size > uint64(limit-pos) || size > uint64(math.MaxInt64) {
			return "", 0, 0, false
		}
		return boxType, pos + int64(header), pos + int64(size), true
	}

	// Find JPEG SOI within the first 64 bytes of a THMB/PRVW box.
	findBoxJPEG := func(start, end int64) (rawPreviewCandidate, bool) {
		if end-start < 20 || end-start > 32<<20 {
			return rawPreviewCandidate{}, false
		}
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return rawPreviewCandidate{}, false
		}
		var head [64]byte
		n, _ := io.ReadFull(f, head[:min(len(head), int(end-start))])
		idx := bytes.Index(head[:n], []byte{0xff, 0xd8})
		if idx < 0 {
			return rawPreviewCandidate{}, false
		}
		off := start + int64(idx)
		return rawPreviewCandidate{off: off, length: end - off}, true
	}

	var out []rawPreviewCandidate
	var pos int64
	for range 64 {
		boxType, payloadStart, boxEnd, ok := readBoxHeader(pos, fileSize)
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
				if cType == "uuid" && cEnd-cStart > 16 {
					var u [16]byte
					if _, err := io.ReadFull(f, u[:]); err == nil && bytes.Equal(u[:], cr3CanonUUID) {
						mPos := cStart + 16
						for range 32 {
							mType, mStart, mEnd, mok := readBoxHeader(mPos, cEnd)
							if !mok {
								break
							}
							if mType == "THMB" || mType == "PRVW" {
								if cand, ok := findBoxJPEG(mStart, mEnd); ok {
									out = append(out, cand)
								}
							}
							mPos = mEnd
						}
					}
				}
				cPos = cEnd
			}
		case "uuid":
			if boxEnd-payloadStart > 16 {
				var u [16]byte
				if _, err := io.ReadFull(f, u[:]); err == nil && bytes.Equal(u[:], cr3PreviewUUID) {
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
	return out
}

// Many camera RAW files carry a normal JPEG made by the camera. Choose the
// largest complete embedded JPEG, not the first EXIF thumbnail. This works
// without native libraries on every platform; files with no usable preview
// fall back to the platform decoder. No source file is modified.
func embeddedJPEG(ctx context.Context, path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const maxScan = 64 << 20
	var data []byte
	if st, statErr := f.Stat(); statErr == nil && st.Mode().IsRegular() {
		size := min(st.Size(), int64(maxScan))
		data = make([]byte, size)
		n, readErr := io.ReadFull(f, data)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil, readErr
		}
		data = data[:n]
	} else {
		data, err = io.ReadAll(io.LimitReader(f, maxScan))
		if err != nil {
			return nil, err
		}
	}
	var best []byte
	var area int64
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
				if pixels > area && pixels <= 120_000_000 {
					best, area = candidate, pixels
				}
			}
			at += n
		} else {
			at += 2
		}
	}
	if len(best) == 0 {
		return nil, errors.New("未找到可用的内嵌预览")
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
