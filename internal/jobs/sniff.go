package jobs

import (
	"bytes"
	"encoding/binary"

	"github.com/benerages/pixsheaf/internal/format"
)

// FormatZip marks a ZIP archive (format.Zip).
const FormatZip = format.Zip

// SniffLen is the number of leading bytes Sniff needs. 64 bytes cover the
// ftyp box and compatible brands of ISO base media files (AVIF, HEIF).
const SniffLen = 64

// Sniff detects an allowed input format from the first bytes of a file
// (magic bytes, never the name or Content-Type). It is a cheap early
// check in the API; the worker decodes the header again in its sandbox
// and has the final word. It returns "" for anything else.
func Sniff(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return "jpeg"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "gif"
	case len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")):
		return "webp"
	case bytes.HasPrefix(b, []byte("II*\x00")), bytes.HasPrefix(b, []byte("MM\x00*")):
		return "tiff"
	case bytes.HasPrefix(b, []byte("BM")) && len(b) >= 18:
		return "bmp"
	case bytes.HasPrefix(b, []byte{0xFF, 0x0A}),
		bytes.HasPrefix(b, []byte("\x00\x00\x00\x0cJXL \r\n\x87\n")):
		return "jxl"
	case len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")):
		return isobmff(b)
	case bytes.HasPrefix(b, []byte("PK\x03\x04")), bytes.HasPrefix(b, []byte("PK\x05\x06")):
		return FormatZip
	}
	return ""
}

// isobmff maps the ftyp box of an ISO base media file to avif or heif.
// Generic container brands ("mif1", "msf1") are checked for a compatible
// "avif"/"avis" brand first, so AVIF files using major brand "mif1" are
// not misclassified as HEIF (relevant when HEIF is disabled).
func isobmff(b []byte) string {
	major := string(b[8:12])
	switch major {
	case "avif", "avis":
		return "avif"
	case "heic", "heix", "heim", "heis", "hevc", "hevx":
		return "heif"
	case "mif1", "msf1":
		end := len(b)
		if boxSize := int(binary.BigEndian.Uint32(b[:4])); boxSize >= 16 && boxSize < end {
			end = boxSize
		}
		for off := 16; off+4 <= end; off += 4 {
			switch string(b[off : off+4]) {
			case "avif", "avis":
				return "avif"
			}
		}
		return "heif"
	}
	return ""
}
