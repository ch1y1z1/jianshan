package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	jpegHeaderReadLimit = 64 << 10
	rawHeaderReadLimit  = 256 << 10
)

var previewExtensions = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".bmp": true, ".tif": true, ".tiff": true}
var rawExtensions = map[string]bool{".cr2": true, ".cr3": true, ".nef": true, ".nrw": true, ".arw": true, ".orf": true, ".rw2": true, ".raf": true, ".dng": true, ".pef": true, ".srw": true}

func supportedExtension(ext string) bool {
	_, ok := canonicalSupportedExt(ext)
	return ok
}

// canonicalSupportedExt returns the interned lowercase extension without
// allocating on uppercase camera filenames like ".JPG" or ".NEF".
func canonicalSupportedExt(ext string) (string, bool) {
	if len(ext) < 4 || len(ext) > 5 || ext[0] != '.' {
		return "", false
	}
	var low [5]byte
	low[0] = '.'
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		low[i] = c
	}
	switch string(low[:len(ext)]) {
	case ".jpg":
		return ".jpg", true
	case ".jpeg":
		return ".jpeg", true
	case ".png":
		return ".png", true
	case ".gif":
		return ".gif", true
	case ".webp":
		return ".webp", true
	case ".bmp":
		return ".bmp", true
	case ".tif":
		return ".tif", true
	case ".tiff":
		return ".tiff", true
	case ".cr2":
		return ".cr2", true
	case ".cr3":
		return ".cr3", true
	case ".nef":
		return ".nef", true
	case ".nrw":
		return ".nrw", true
	case ".arw":
		return ".arw", true
	case ".orf":
		return ".orf", true
	case ".rw2":
		return ".rw2", true
	case ".raf":
		return ".raf", true
	case ".dng":
		return ".dng", true
	case ".pef":
		return ".pef", true
	case ".srw":
		return ".srw", true
	}
	return "", false
}

func scanFolder(dir string) ([]photo, error) { return scanFolderContext(context.Background(), dir) }

// scanFolderContext enumerates supported image files in dir using directory
// entries only (without opening individual files). EXIF metadata is loaded
// lazily on demand so large camera cards over USB/FUSE open immediately.
func scanFolderContext(ctx context.Context, dir string) ([]photo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	cleanDir := filepath.Clean(dir)
	prefix := cleanDir
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	photos := make([]photo, 0, len(entries))
	for i, entry := range entries {
		if i&0xff == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if len(name) == 0 || name[0] == '.' {
			continue
		}
		ext, ok := canonicalSupportedExt(filepath.Ext(name))
		if !ok {
			continue
		}
		// Go's os.ReadDir already resolves DT_UNKNOWN on Unix and encodes
		// regular files as fs.FileMode(0) (IsRegular() == true). Skip symlinks,
		// sockets, FIFOs, and non-regular entries without calling entry.Info().
		if !entry.Type().IsRegular() {
			continue
		}
		var size int64
		var mod time.Time
		statPending := true
		// On Windows, FindNextFile already cached FileInfo inside the DirEntry
		// with zero extra syscalls; on Unix/macOS/Android, defer lstat until
		// info panel, decode, or size/modified sorting needs it.
		if runtime.GOOS == "windows" {
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			size = info.Size()
			mod = info.ModTime()
			statPending = false
		}
		photos = append(photos, photo{
			Path:        prefix + name,
			Name:        name,
			Ext:         ext,
			Size:        size,
			Modified:    mod,
			StatPending: statPending,
		})
	}
	return photos, nil
}

func headerReadLimit(ext string) int64 {
	if ext == ".jpg" || ext == ".jpeg" || strings.EqualFold(ext, ".jpg") || strings.EqualFold(ext, ".jpeg") {
		return jpegHeaderReadLimit
	}
	return rawHeaderReadLimit
}

func readHeader(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	limit := headerReadLimit(filepath.Ext(path))
	buf := make([]byte, limit)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	return buf[:n], nil
}

func readPhotoMetadata(path, ext string) (metadata, error) {
	m, _, _, _, err := readPhotoMetadataWithStat(path, ext)
	return m, err
}

// readPhotoMetadataWithStat extracts EXIF metadata and also returns file size
// and mtime from the same open handle. For RAW files, it warms globalRawIndex
// in the same pass so later grid/single preview loads jump directly via ReadAt.
func readPhotoMetadataWithStat(path, ext string) (metadata, int64, time.Time, bool, error) {
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(path))
	}
	if rawExtensions[ext] {
		if idx, sz, mod, hasStat, err := getOrBuildRawFileIndex(context.Background(), path, ext); err == nil && idx != nil && idx.hasMeta {
			return idx.meta, sz, mod, hasStat, nil
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return metadata{}, 0, time.Time{}, false, err
	}
	var stSize int64
	var stMod time.Time
	hasStat := false
	if st, statErr := f.Stat(); statErr == nil && st.Mode().IsRegular() {
		stSize, stMod, hasStat = st.Size(), st.ModTime(), true
	}
	limit := headerReadLimit(ext)
	var pool *sync.Pool
	if limit <= jpegHeaderReadLimit {
		pool = &headerBufPool64K
	} else {
		pool = &headerBufPool256K
	}
	bufPtr := pool.Get().(*[]byte)
	defer pool.Put(bufPtr)
	buf := (*bufPtr)[:limit]
	n, readErr := io.ReadFull(f, buf)
	f.Close()
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return metadata{}, stSize, stMod, hasStat, readErr
	}
	prefix := buf[:n]
	m := metadataFromBytes(prefix, ext)
	if m.Orientation == 0 || m.ISO == "" {
		m = readSeekedMetadata(path, ext, prefix, m)
	}
	return m, stSize, stMod, hasStat, nil
}

func metadataFromBytes(data []byte, ext string) metadata {
	m := metadata{}
	if ext == ".jpg" || ext == ".jpeg" {
		if w, h, ok := jpegDimensions(data); ok {
			m.Width, m.Height = w, h
		}
		return parseJPEGMetadata(data, m)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		m.Width, m.Height = cfg.Width, cfg.Height
	}
	switch {
	case ext == ".png":
		return parsePNGMetadata(data, m)
	case ext == ".webp":
		return parseWebPMetadata(data, m)
	case rawExtensions[ext] || ext == ".tif" || ext == ".tiff":
		if bytes.HasPrefix(data, []byte("FUJIFILMCCD-RAW ")) {
			return parseRAFMetadata(data, m)
		}
		if len(data) >= 12 && string(data[4:8]) == "ftyp" {
			return parseCR3Metadata(data, m)
		}
		return parseTIFF(data, m)
	}
	return m
}

// readSeekedMetadata handles valid files whose EXIF / IFD0 sits beyond the
// initial bounded header read (e.g. a JPEG with large leading ICC/XMP segments,
// a Canon CR3 with trailing moov, a TIFF/DNG with IFD0 at the tail, a Fuji RAF
// with a later JPEG offset, or a PNG/WebP with a trailing EXIF chunk) using tiny
// targeted seeks instead of reading the entire file. It first checks the prefix
// in memory so files without EXIF never incur a second os.Open.
func readSeekedMetadata(path, ext string, prefix []byte, m metadata) metadata {
	switch {
	case ext == ".jpg" || ext == ".jpeg":
		if int64(len(prefix)) < jpegHeaderReadLimit {
			return m
		}
		if resumeOff, ok := jpegPrefixNeedsSeek(prefix); ok {
			return seekJPEGMetadata(path, resumeOff, m)
		}
	case ext == ".png":
		if int64(len(prefix)) < rawHeaderReadLimit {
			return m
		}
		if resumeOff, ok := pngPrefixNeedsSeek(prefix); ok {
			return seekPNGMetadata(path, resumeOff, m)
		}
	case ext == ".webp":
		if int64(len(prefix)) < rawHeaderReadLimit {
			return m
		}
		if resumeOff, ok := webpPrefixNeedsSeek(prefix); ok {
			return seekWebPMetadata(path, resumeOff, m)
		}
	case rawExtensions[ext] || ext == ".tif" || ext == ".tiff":
		if bytes.HasPrefix(prefix, []byte("FUJIFILMCCD-RAW ")) && len(prefix) >= 92 {
			if int64(len(prefix)) < rawHeaderReadLimit {
				return m
			}
			off := int64(binary.BigEndian.Uint32(prefix[84:88]))
			// Seek whenever the embedded JPEG either begins past the prefix or
			// begins so close to the end that its APP1 header may be truncated.
			if off >= 92 && int64(len(prefix))-off < jpegHeaderReadLimit {
				return seekRAFMetadata(path, off, m)
			}
			return m
		}
		if len(prefix) >= 12 && string(prefix[4:8]) == "ftyp" {
			if int64(len(prefix)) < rawHeaderReadLimit {
				return m
			}
			if resumeOff, ok := cr3PrefixNeedsSeek(prefix); ok {
				return seekCR3Metadata(path, resumeOff, m)
			}
			return m
		}
		if len(prefix) >= 8 && (string(prefix[:2]) == "II" || string(prefix[:2]) == "MM") {
			little := string(prefix[:2]) == "II"
			var magic uint16
			var ifd0 uint32
			if little {
				magic = binary.LittleEndian.Uint16(prefix[2:4])
				ifd0 = binary.LittleEndian.Uint32(prefix[4:8])
			} else {
				magic = binary.BigEndian.Uint16(prefix[2:4])
				ifd0 = binary.BigEndian.Uint32(prefix[4:8])
			}
			if (magic == 42 || magic == 85 || magic == 0x4f52 || magic == 0x5352) && int64(ifd0) >= int64(len(prefix)) {
				return seekTIFFOrientation(path, little, magic == 85, int64(ifd0), m)
			}
		}
	}
	return m
}

func seekJPEGMetadata(path string, startOff int64, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	if startOff < 2 {
		startOff = 2
	}
	if _, err := f.Seek(startOff, io.SeekStart); err != nil {
		return m
	}
	width, height := m.Width, m.Height
	var hdr [4]byte
	for range 128 {
		if _, err := io.ReadFull(f, hdr[:1]); err != nil {
			break
		}
		if hdr[0] != 0xff {
			break
		}
		fill := 0
		for hdr[0] == 0xff {
			fill++
			if fill > 64 {
				return m
			}
			if _, err := io.ReadFull(f, hdr[:1]); err != nil {
				return m
			}
		}
		marker := hdr[0]
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 {
			continue
		}
		if _, err := io.ReadFull(f, hdr[:2]); err != nil {
			break
		}
		length := int(binary.BigEndian.Uint16(hdr[:2]))
		if length < 2 {
			break
		}
		payloadLen := length - 2
		if marker == 0xe1 && payloadLen >= 6 {
			var sig [6]byte
			if _, err := io.ReadFull(f, sig[:]); err != nil {
				break
			}
			if string(sig[:]) == "Exif\x00\x00" {
				rem := min(payloadLen-6, jpegHeaderReadLimit)
				buf := make([]byte, rem)
				n, _ := io.ReadFull(f, buf)
				m = parseTIFFPrimary(buf[:n], m)
				break
			}
			if _, err := f.Seek(int64(payloadLen-6), io.SeekCurrent); err != nil {
				break
			}
			continue
		}
		if _, err := f.Seek(int64(payloadLen), io.SeekCurrent); err != nil {
			break
		}
	}
	if width > 0 && height > 0 {
		m.Width, m.Height = width, height
	}
	return m
}

func seekPNGMetadata(path string, startOff int64, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	if startOff < 8 {
		startOff = 8
	}
	if _, err := f.Seek(startOff, io.SeekStart); err != nil {
		return m
	}
	width, height := m.Width, m.Height
	var hdr [8]byte
	for range 4096 {
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			break
		}
		length := int64(binary.BigEndian.Uint32(hdr[:4]))
		chunkType := string(hdr[4:8])
		if chunkType == "eXIf" && length > 0 {
			buf := make([]byte, min(length, jpegHeaderReadLimit))
			n, _ := io.ReadFull(f, buf)
			m = parseTIFFPrimary(buf[:n], m)
			break
		}
		if chunkType == "IEND" {
			break
		}
		if _, err := f.Seek(length+4, io.SeekCurrent); err != nil {
			break
		}
	}
	if width > 0 && height > 0 {
		m.Width, m.Height = width, height
	}
	return m
}

func seekWebPMetadata(path string, startOff int64, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	if startOff < 12 {
		startOff = 12
	}
	if _, err := f.Seek(startOff, io.SeekStart); err != nil {
		return m
	}
	width, height := m.Width, m.Height
	var hdr [8]byte
	for range 128 {
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			break
		}
		fourCC := string(hdr[:4])
		size := int64(binary.LittleEndian.Uint32(hdr[4:8]))
		if fourCC == "EXIF" && size > 0 {
			buf := make([]byte, min(size, jpegHeaderReadLimit))
			n, _ := io.ReadFull(f, buf)
			payload := buf[:n]
			if bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				payload = payload[6:]
			}
			m = parseTIFFPrimary(payload, m)
			break
		}
		if _, err := f.Seek(size+(size&1), io.SeekCurrent); err != nil {
			break
		}
	}
	if width > 0 && height > 0 {
		m.Width, m.Height = width, height
	}
	return m
}

func seekCR3Metadata(path string, startOff int64, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return m
	}
	fileSize := st.Size()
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

	pos := max(int64(0), startOff)
	for range 64 {
		boxType, payloadStart, boxEnd, ok := readBoxHeader(pos, fileSize)
		if !ok {
			break
		}
		if boxType == "moov" {
			childPos := payloadStart
			for range 64 {
				cType, cStart, cEnd, cok := readBoxHeader(childPos, boxEnd)
				if !cok {
					break
				}
				if cType == "uuid" && cEnd-cStart > 16 {
					var u [16]byte
					if _, err := io.ReadFull(f, u[:]); err == nil && bytes.Equal(u[:], cr3CanonUUID) {
						metaPos := cStart + 16
						for range 32 {
							mType, mStart, mEnd, mok := readBoxHeader(metaPos, cEnd)
							if !mok {
								break
							}
							if mType == "CMT1" || mType == "CMT2" {
								n := min(mEnd-mStart, jpegHeaderReadLimit)
								if n > 0 {
									buf := make([]byte, n)
									if got, _ := io.ReadFull(f, buf); got > 0 {
										m = parseTIFFPrimary(buf[:got], m)
									}
								}
							}
							metaPos = mEnd
						}
					}
				}
				childPos = cEnd
			}
			break
		}
		pos = boxEnd
	}
	return m
}

func seekRAFMetadata(path string, off int64, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return m
	}
	buf := make([]byte, jpegHeaderReadLimit)
	n, _ := io.ReadFull(f, buf)
	if n < 4 {
		return m
	}
	return parseJPEGMetadata(buf[:n], m)
}

func seekTIFFOrientation(path string, little, isRW2 bool, ifdOff int64, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	if _, err := f.Seek(ifdOff, io.SeekStart); err != nil {
		return m
	}
	buf := make([]byte, 16<<10)
	n, _ := io.ReadFull(f, buf)
	if n < 2 {
		return m
	}
	r := tiffReader{b: buf[:n], little: little, isRW2: isRW2}
	count := int(r.u16(0))
	for i := 0; i < count; i++ {
		entry := 2 + i*12
		if entry+12 > len(r.b) {
			break
		}
		tag := r.u16(entry)
		typ := r.u16(entry + 2)
		cnt := r.u32(entry + 4)
		if cnt != 1 || (typ != 3 && typ != 4) {
			continue
		}
		val := r.integer(entry+8, typ)
		switch tag {
		case 0x0002:
			if isRW2 {
				m.Width = max(m.Width, val)
			}
		case 0x0003:
			if isRW2 {
				m.Height = max(m.Height, val)
			}
		case 0x0112:
			if m.Orientation == 0 {
				m.Orientation = val
			}
		case 0x0100:
			m.Width = max(m.Width, val)
		case 0x0101:
			m.Height = max(m.Height, val)
		}
	}
	return m
}
