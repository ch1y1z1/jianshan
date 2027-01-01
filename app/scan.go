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
	"os"
	"path/filepath"
	"strings"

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
	ext = strings.ToLower(ext)
	return previewExtensions[ext] || rawExtensions[ext]
}

func scanFolder(dir string) ([]photo, error) { return scanFolderContext(context.Background(), dir) }

// scanFolderContext enumerates supported image files in dir using directory
// entries only (without opening individual files). EXIF metadata is loaded
// lazily on demand so large camera cards over USB/FUSE open immediately.
func scanFolderContext(ctx context.Context, dir string) ([]photo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	photos := make([]photo, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if !supportedExtension(ext) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		photos = append(photos, photo{
			Path:     filepath.Join(dir, entry.Name()),
			Name:     entry.Name(),
			Ext:      ext,
			Size:     info.Size(),
			Modified: info.ModTime(),
		})
	}
	return photos, nil
}

func headerReadLimit(ext string) int64 {
	ext = strings.ToLower(ext)
	if ext == ".jpg" || ext == ".jpeg" {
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
	return io.ReadAll(io.LimitReader(f, headerReadLimit(filepath.Ext(path))))
}

func readPhotoMetadata(path, ext string) (metadata, error) {
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(path))
	}
	data, err := readHeader(path)
	if err != nil {
		return metadata{}, err
	}
	m := metadataFromBytes(data, ext)
	if m.Orientation == 0 {
		m = readSeekedMetadata(path, ext, data, m)
	}
	return m, nil
}

func metadataFromBytes(data []byte, ext string) metadata {
	m := metadata{}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		m.Width, m.Height = cfg.Width, cfg.Height
	}
	switch {
	case ext == ".jpg" || ext == ".jpeg":
		return parseJPEGMetadata(data, m)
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
// a TIFF/DNG with IFD0 at the tail, a Fuji RAF with a later JPEG offset, or a
// PNG/WebP with a trailing EXIF chunk) using tiny targeted seeks instead of
// reading the entire file.
func readSeekedMetadata(path, ext string, prefix []byte, m metadata) metadata {
	switch {
	case ext == ".jpg" || ext == ".jpeg":
		if int64(len(prefix)) < jpegHeaderReadLimit {
			return m
		}
		return seekJPEGMetadata(path, m)
	case ext == ".png":
		if int64(len(prefix)) < rawHeaderReadLimit {
			return m
		}
		return seekPNGMetadata(path, m)
	case ext == ".webp":
		if int64(len(prefix)) < rawHeaderReadLimit {
			return m
		}
		return seekWebPMetadata(path, m)
	case rawExtensions[ext] || ext == ".tif" || ext == ".tiff":
		if bytes.HasPrefix(prefix, []byte("FUJIFILMCCD-RAW ")) && len(prefix) >= 92 {
			off := int64(binary.BigEndian.Uint32(prefix[84:88]))
			if off >= int64(len(prefix)) {
				return seekRAFMetadata(path, off, m)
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
				return seekTIFFOrientation(path, little, int64(ifd0), m)
			}
		}
	}
	return m
}

func seekJPEGMetadata(path string, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:2]); err != nil || hdr[0] != 0xff || hdr[1] != 0xd8 {
		return m
	}
	width, height := m.Width, m.Height
	for range 128 {
		b := make([]byte, 1)
		if _, err := io.ReadFull(f, b); err != nil {
			break
		}
		if b[0] != 0xff {
			continue
		}
		for b[0] == 0xff {
			if _, err := io.ReadFull(f, b); err != nil {
				return m
			}
		}
		marker := b[0]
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
				m = parseTIFF(buf[:n], m)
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

func seekPNGMetadata(path string, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	var sig [8]byte
	if _, err := io.ReadFull(f, sig[:]); err != nil || string(sig[:]) != "\x89PNG\r\n\x1a\n" {
		return m
	}
	var hdr [8]byte
	for range 512 {
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			break
		}
		length := int64(binary.BigEndian.Uint32(hdr[:4]))
		chunkType := string(hdr[4:8])
		if chunkType == "eXIf" && length > 0 {
			buf := make([]byte, min(length, jpegHeaderReadLimit))
			n, _ := io.ReadFull(f, buf)
			return parseTIFF(buf[:n], m)
		}
		if chunkType == "IEND" {
			break
		}
		if _, err := f.Seek(length+4, io.SeekCurrent); err != nil {
			break
		}
	}
	return m
}

func seekWebPMetadata(path string, m metadata) metadata {
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	var riff [12]byte
	if _, err := io.ReadFull(f, riff[:]); err != nil || string(riff[:4]) != "RIFF" || string(riff[8:12]) != "WEBP" {
		return m
	}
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
			return parseTIFF(payload, m)
		}
		if _, err := f.Seek(size+(size&1), io.SeekCurrent); err != nil {
			break
		}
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

func seekTIFFOrientation(path string, little bool, ifdOff int64, m metadata) metadata {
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
	r := tiffReader{b: buf[:n], little: little}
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
