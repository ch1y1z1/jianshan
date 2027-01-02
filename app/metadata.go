package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"
)

var cr3CanonUUID = []byte{0x85, 0xc0, 0xb6, 0x87, 0x82, 0x0f, 0x11, 0xe0, 0x81, 0x11, 0xf4, 0xce, 0x46, 0x2b, 0x6a, 0x48}

// parseJPEGMetadata reads common EXIF fields without executing external code.
// Missing or malformed fields remain unknown.
func parseJPEGMetadata(data []byte, m metadata) metadata {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return m
	}
	width, height := m.Width, m.Height
	for i := 2; i+4 <= len(data); {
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
		if marker == 0xda || marker == 0xd9 { // image data / end
			break
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 {
			continue
		}
		if i+2 > len(data) {
			break
		}
		length := int(binary.BigEndian.Uint16(data[i : i+2]))
		if length < 2 {
			break
		}
		rem := len(data) - i
		end := i + min(rem, length)
		segment := data[i+2 : end]
		if marker == 0xe1 && len(segment) >= 6 && string(segment[:6]) == "Exif\x00\x00" {
			// Parse even when a bounded header read truncated the tail of APP1:
			// IFD0 (orientation, camera, date) sits at the beginning of the TIFF block.
			// Do not follow next->IFD1, which describes only the EXIF thumbnail.
			m = parseTIFFPrimary(segment[6:], m)
			break
		}
		if length > rem {
			break
		}
		i += length
	}
	// A resized JPEG may retain the original EXIF pixel dimensions. Its
	// decoded header remains authoritative for the actual file dimensions.
	if width > 0 && height > 0 {
		m.Width, m.Height = width, height
	}
	return m
}

func parsePNGMetadata(data []byte, m metadata) metadata {
	const pngSig = "\x89PNG\r\n\x1a\n"
	if len(data) < len(pngSig) || string(data[:len(pngSig)]) != pngSig {
		return m
	}
	width, height := m.Width, m.Height
	for i := len(pngSig); i+8 <= len(data); {
		length := uint64(binary.BigEndian.Uint32(data[i : i+4]))
		chunkType := string(data[i+4 : i+8])
		i += 8
		rem := uint64(len(data) - i)
		if length > rem {
			if chunkType == "eXIf" && length > 0 && rem > 0 {
				m = parseTIFFPrimary(data[i:], m)
			}
			break
		}
		if chunkType == "eXIf" {
			m = parseTIFFPrimary(data[i:i+int(length)], m)
			break
		}
		if chunkType == "IEND" {
			break
		}
		if length+4 > rem {
			break
		}
		i += int(length) + 4 // payload + CRC
	}
	if width > 0 && height > 0 {
		m.Width, m.Height = width, height
	}
	return m
}

func parseWebPMetadata(data []byte, m metadata) metadata {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return m
	}
	width, height := m.Width, m.Height
	for i := 12; i+8 <= len(data); {
		fourCC := string(data[i : i+4])
		size := uint64(binary.LittleEndian.Uint32(data[i+4 : i+8]))
		i += 8
		rem := uint64(len(data) - i)
		if size > rem {
			if fourCC == "EXIF" && size > 0 && rem > 0 {
				payload := data[i:]
				if bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
					payload = payload[6:]
				}
				m = parseTIFFPrimary(payload, m)
			}
			break
		}
		if fourCC == "EXIF" {
			payload := data[i : i+int(size)]
			if bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				payload = payload[6:]
			}
			m = parseTIFFPrimary(payload, m)
			break
		}
		step := size + (size & 1)
		if step > rem {
			break
		}
		i += int(step)
	}
	if width > 0 && height > 0 {
		m.Width, m.Height = width, height
	}
	return m
}

func parseRAFMetadata(data []byte, m metadata) metadata {
	const rafMagic = "FUJIFILMCCD-RAW "
	if len(data) < 92 || string(data[:len(rafMagic)]) != rafMagic {
		return m
	}
	off := uint64(binary.BigEndian.Uint32(data[84:88]))
	length := uint64(binary.BigEndian.Uint32(data[88:92]))
	if off < 92 || off >= uint64(len(data)) {
		return m
	}
	rem := uint64(len(data)) - off
	end := len(data)
	if length > 0 && length < rem {
		end = int(off + length)
	}
	return parseJPEGMetadata(data[int(off):end], m)
}

func parseCR3Metadata(data []byte, m metadata) metadata {
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return m
	}
	walkISOBMFF(data, 0, func(boxType string, payload []byte) {
		switch boxType {
		case "moov":
			walkISOBMFF(payload, 1, func(childType string, childPayload []byte) {
				if childType == "uuid" && len(childPayload) > 16 && bytes.Equal(childPayload[:16], cr3CanonUUID) {
					walkISOBMFF(childPayload[16:], 2, func(metaType string, metaPayload []byte) {
						if metaType == "CMT1" || metaType == "CMT2" {
							m = parseTIFFPrimary(metaPayload, m)
						}
					})
				}
			})
		}
	})
	return m
}

func walkISOBMFF(data []byte, depth int, fn func(boxType string, payload []byte)) {
	if depth > 4 {
		return
	}
	for i := 0; i+8 <= len(data); {
		size := uint64(binary.BigEndian.Uint32(data[i : i+4]))
		boxType := string(data[i+4 : i+8])
		header := uint64(8)
		rem := uint64(len(data) - i)
		if size == 1 {
			if rem < 16 {
				break
			}
			size = binary.BigEndian.Uint64(data[i+8 : i+16])
			header = 16
		} else if size == 0 {
			size = rem
		}
		if size < header {
			break
		}
		if size > rem {
			// Allow descending into truncated container/EXIF boxes when reading
			// a bounded header prefix, without uint64 addition wraparound.
			if boxType == "moov" || boxType == "uuid" || boxType == "CMT1" || boxType == "CMT2" {
				fn(boxType, data[i+int(header):])
			}
			break
		}
		end := i + int(size)
		fn(boxType, data[i+int(header):end])
		i = end
	}
}

// Prefix inspection helpers decide in memory whether a bounded header read was
// truncated before metadata could appear, avoiding unnecessary second os.Open
// calls on files that have no EXIF (crucial for Android USB card readers).
func jpegPrefixNeedsSeek(data []byte) (int64, bool) {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 0, false
	}
	for i := 2; i < len(data); {
		if data[i] != 0xff {
			i++
			continue
		}
		markerStart := i
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			return int64(markerStart), true
		}
		marker := data[i]
		i++
		if marker == 0xda || marker == 0xd9 {
			return 0, false
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 {
			continue
		}
		if i+2 > len(data) {
			return int64(markerStart), true
		}
		length := int(binary.BigEndian.Uint16(data[i : i+2]))
		if length < 2 {
			return 0, false
		}
		rem := len(data) - i
		if marker == 0xe1 && rem >= 8 && string(data[i+2:i+8]) == "Exif\x00\x00" {
			// If APP1 Exif started right at the tail of the 64 KiB prefix,
			// seek to read the full segment; otherwise IFD0 was already parsed.
			if length > rem && rem-8 < 512 {
				return int64(markerStart), true
			}
			return 0, false
		}
		if length > rem {
			if marker == 0xe1 && rem < 8 {
				return int64(markerStart), true
			}
			return int64(i) + int64(length), true
		}
		i += length
	}
	return int64(len(data)), true
}

// jpegThumbPrefixNeedsMore reports whether a 64 KiB prefix may still contain
// an EXIF IFD1 thumbnail past the boundary (unlike jpegPrefixNeedsSeek, an APP1
// segment whose IFD0 fits inside 64 KiB still needs more bytes when its tail —
// where IFD1 thumbnail bytes sit — spans past 64 KiB).
func jpegThumbPrefixNeedsMore(data []byte) bool {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return false
	}
	for i := 2; i < len(data); {
		if data[i] != 0xff {
			i++
			continue
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			return true
		}
		marker := data[i]
		i++
		if marker == 0xda || marker == 0xd9 {
			return false
		}
		if marker >= 0xd0 && marker <= 0xd7 || marker == 0x01 {
			continue
		}
		if i+2 > len(data) {
			return true
		}
		length := int(binary.BigEndian.Uint16(data[i : i+2]))
		if length < 2 {
			return false
		}
		if length > len(data)-i {
			return true
		}
		i += length
	}
	return true
}

func pngPrefixNeedsSeek(data []byte) (int64, bool) {
	const pngSig = "\x89PNG\r\n\x1a\n"
	if len(data) < len(pngSig) || string(data[:len(pngSig)]) != pngSig {
		return 0, false
	}
	i := len(pngSig)
	for i+8 <= len(data) {
		length := uint64(binary.BigEndian.Uint32(data[i : i+4]))
		chunkType := string(data[i+4 : i+8])
		if chunkType == "IEND" {
			return 0, false
		}
		step := 8 + length + 4
		if step > uint64(len(data)-i) {
			if chunkType == "eXIf" {
				return int64(i), true
			}
			if step > uint64(math.MaxInt64-i) {
				return 0, false
			}
			return int64(i) + int64(step), true
		}
		if chunkType == "eXIf" {
			return 0, false
		}
		i += int(step)
	}
	return int64(i), true
}

func webpPrefixNeedsSeek(data []byte) (int64, bool) {
	if len(data) < 30 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, false
	}
	// Extended WebP files carrying an EXIF chunk must begin with VP8X with
	// bit 3 (0x08) set in the feature flags byte at offset 20.
	if string(data[12:16]) != "VP8X" || binary.LittleEndian.Uint32(data[16:20]) < 10 || data[20]&0x08 == 0 {
		return 0, false
	}
	i := 12
	for i+8 <= len(data) {
		fourCC := string(data[i : i+4])
		size := uint64(binary.LittleEndian.Uint32(data[i+4 : i+8]))
		step := 8 + size + (size & 1)
		if step > uint64(len(data)-i) {
			if fourCC == "EXIF" {
				return int64(i), true
			}
			if step > uint64(math.MaxInt64-i) {
				return 0, false
			}
			return int64(i) + int64(step), true
		}
		if fourCC == "EXIF" {
			return 0, false
		}
		i += int(step)
	}
	return int64(i), true
}

func cr3PrefixNeedsSeek(data []byte) (int64, bool) {
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return 0, false
	}
	i := 0
	for i+8 <= len(data) {
		size := uint64(binary.BigEndian.Uint32(data[i : i+4]))
		boxType := string(data[i+4 : i+8])
		header := uint64(8)
		rem := uint64(len(data) - i)
		if size == 1 {
			if rem < 16 {
				return int64(i), true
			}
			size = binary.BigEndian.Uint64(data[i+8 : i+16])
			header = 16
		} else if size == 0 {
			if boxType == "moov" {
				return int64(i), true
			}
			return 0, false
		}
		if size < header || size > uint64(math.MaxInt64-i) {
			return 0, false
		}
		if size > rem {
			if boxType == "moov" {
				return int64(i), true
			}
			return int64(i) + int64(size), true
		}
		if boxType == "moov" {
			// Full moov was already parsed from prefix.
			return 0, false
		}
		i += int(size)
	}
	return int64(i), true
}

type tiffReader struct {
	b          []byte
	little     bool
	followNext bool
	isRW2      bool
	visited    map[int]bool
}

func parseTIFF(data []byte, m metadata) metadata {
	return parseTIFFWithOptions(data, m, true)
}

func parseTIFFPrimary(data []byte, m metadata) metadata {
	return parseTIFFWithOptions(data, m, false)
}

func parseTIFFWithOptions(data []byte, m metadata, followNext bool) metadata {
	if len(data) < 8 || (string(data[:2]) != "II" && string(data[:2]) != "MM") {
		return m
	}
	r := tiffReader{b: data, little: string(data[:2]) == "II", followNext: followNext, visited: make(map[int]bool, 8)}
	magic := r.u16(2)
	// Standard TIFF (42), Panasonic RW2 (85), Olympus ORF ("RO"/"RS").
	if magic != 42 && magic != 85 && magic != 0x4f52 && magic != 0x5352 {
		return m
	}
	r.isRW2 = magic == 85
	ifd := int(r.u32(4))
	return r.readIFD(ifd, m, 0)
}

func (r tiffReader) u16(off int) uint16 {
	if off < 0 || off+2 > len(r.b) {
		return 0
	}
	if r.little {
		return binary.LittleEndian.Uint16(r.b[off : off+2])
	}
	return binary.BigEndian.Uint16(r.b[off : off+2])
}

func (r tiffReader) u32(off int) uint32 {
	if off < 0 || off+4 > len(r.b) {
		return 0
	}
	if r.little {
		return binary.LittleEndian.Uint32(r.b[off : off+4])
	}
	return binary.BigEndian.Uint32(r.b[off : off+4])
}

func (r tiffReader) readIFD(off int, m metadata, depth int) metadata {
	if depth > 4 || off < 0 || off+2 > len(r.b) || r.visited[off] {
		return m
	}
	if r.visited != nil {
		r.visited[off] = true
	}
	count := int(r.u16(off))
	base := off + 2
	for i := 0; i < count; i++ {
		entry := base + i*12
		if entry+12 > len(r.b) {
			break
		}
		tag := r.u16(entry)
		typ := r.u16(entry + 2)
		n := r.u32(entry + 4)
		value := entry + 8
		unit := tiffTypeSize(typ)
		if unit == 0 {
			continue
		}
		if n == 0 || uint64(n)*uint64(unit) > uint64(len(r.b)) {
			continue
		}
		total := int(n) * unit
		if total > 4 {
			value = int(r.u32(value))
		}
		if value < 0 || value+max(total, 1) > len(r.b) {
			continue
		}
		switch tag {
		case 0x0002: // Panasonic RW2 SensorWidth
			if r.isRW2 && (typ == 3 || typ == 4) && n == 1 {
				m.Width = max(m.Width, r.integer(value, typ))
			}
		case 0x0003: // Panasonic RW2 SensorHeight
			if r.isRW2 && (typ == 3 || typ == 4) && n == 1 {
				m.Height = max(m.Height, r.integer(value, typ))
			}
		case 0x010f, 0x0110: // Make, Model
			v := strings.TrimSpace(r.ascii(value, total))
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
		case 0x0112:
			if (typ == 3 || typ == 4) && n == 1 && m.Orientation == 0 {
				m.Orientation = r.integer(value, typ)
			}
		case 0x0100, 0xa002:
			m.Width = max(m.Width, r.integer(value, typ))
		case 0x0101, 0xa003:
			m.Height = max(m.Height, r.integer(value, typ))
		case 0x0132, 0x9003:
			if t, ok := parseEXIFTime(strings.TrimSpace(r.ascii(value, total))); ok && (m.Captured.IsZero() || tag == 0x9003) {
				m.Captured = t
			}
		case 0x8827:
			if n > 0 {
				iso := r.integer(value, typ)
				if iso > 0 {
					m.ISO = fmt.Sprintf("ISO %d", iso)
				}
			}
		case 0x829a:
			if num, den, ok := r.rational(value); typ == 5 && n == 1 && ok && num > 0 {
				m.Shutter = formatExposure(num, den)
			}
		case 0x829d:
			if num, den, ok := r.rational(value); typ == 5 && n == 1 && ok && num > 0 {
				m.Aperture = fmt.Sprintf("f/%s", formatNumber(num, den))
			}
		case 0x920a:
			if num, den, ok := r.rational(value); typ == 5 && n == 1 && ok && num > 0 {
				m.FocalLength = formatNumber(num, den) + " mm"
			}
		case 0xa434:
			m.Lens = strings.TrimSpace(r.ascii(value, total))
		case 0x8769, 0x014a: // EXIF and RAW image SubIFDs
			if typ == 4 || typ == 13 {
				for k := 0; k < min(int(n), 16); k++ {
					m = r.readIFD(int(r.u32(value+k*4)), m, depth+1)
				}
			}
		}
	}
	if r.followNext {
		if next := int(r.u32(base + count*12)); next > 0 {
			m = r.readIFD(next, m, depth+1)
		}
	}
	return m
}

func tiffTypeSize(typ uint16) int {
	switch typ {
	case 1, 2, 6, 7:
		return 1
	case 3, 8:
		return 2
	case 4, 9, 11, 13:
		return 4
	case 5, 10, 12:
		return 8
	default:
		return 0
	}
}

func (r tiffReader) ascii(off, n int) string {
	if off < 0 || off >= len(r.b) {
		return ""
	}
	end := min(len(r.b), off+n)
	return strings.TrimRight(string(r.b[off:end]), "\x00")
}

func (r tiffReader) integer(off int, typ uint16) int {
	switch typ {
	case 3:
		return int(r.u16(off))
	case 4:
		return int(r.u32(off))
	default:
		return 0
	}
}

func (r tiffReader) rational(off int) (float64, float64, bool) {
	if off < 0 || off+8 > len(r.b) {
		return 0, 0, false
	}
	var num, den uint32
	if r.little {
		num, den = binary.LittleEndian.Uint32(r.b[off:off+4]), binary.LittleEndian.Uint32(r.b[off+4:off+8])
	} else {
		num, den = binary.BigEndian.Uint32(r.b[off:off+4]), binary.BigEndian.Uint32(r.b[off+4:off+8])
	}
	return float64(num), float64(den), den != 0
}

func formatNumber(num, den float64) string {
	v := num / den
	if math.Abs(v-math.Round(v)) < 0.01 {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f", v)
}

func formatExposure(num, den float64) string {
	v := num / den
	if v >= 1 {
		return formatNumber(num, den) + " s"
	}
	return fmt.Sprintf("1/%d s", int(math.Round(1/v)))
}

func parseEXIFTime(s string) (time.Time, bool) {
	t, err := time.Parse("2006:01:02 15:04:05", s)
	return t, err == nil
}
