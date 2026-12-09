package jobs

import (
	"strings"

	"github.com/benerages/pixsheaf/internal/format"
)

// AllowedExtension reports whether the last segment of an uploaded name
// ends in an allowed extension (format.UploadExtension; ASVS 5.0 5.2.2,
// ADR 0023), compared case-insensitively. The content still decides the
// format: it is sniffed from the magic bytes and always re-encoded, so a
// mismatch between extension and content is accepted.
func AllowedExtension(name string) bool {
	base := name[strings.LastIndexAny(name, `/\`)+1:]
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 || dot == len(base)-1 {
		return false
	}
	return format.UploadExtension(base[dot+1:])
}
