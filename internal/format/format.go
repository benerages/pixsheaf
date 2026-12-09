// Package format is the one list of image formats: which can be uploaded
// and produced, their file name extensions, and their media types. The
// names are the API's InputFormat and OutputFormat values
// (api/openapi.yaml); a test keeps the two in sync.
package format

import (
	"slices"
	"strings"
)

// Zip is the upload format of a ZIP archive, which is unpacked in the
// worker sandbox (ADR 0022). It is an input format, but not an image.
const Zip = "zip"

// Format describes one format.
type Format struct {
	Name string
	// Input and Output tell whether it can be uploaded and produced.
	Input, Output bool
	// Extensions are the upload name extensions accepted for it, lower
	// case (ADR 0023); the first is the one given to outputs.
	Extensions []string
	// ContentType is the media type of an output.
	ContentType string
}

// All lists the formats in the order of the API's InputFormat enum,
// followed by output-only formats.
var All = []Format{
	{Name: "jpeg", Input: true, Output: true, Extensions: []string{"jpg", "jpeg", "jpe", "jfif"}, ContentType: "image/jpeg"},
	{Name: "png", Input: true, Output: true, Extensions: []string{"png"}, ContentType: "image/png"},
	{Name: "webp", Input: true, Output: true, Extensions: []string{"webp"}, ContentType: "image/webp"},
	{Name: "gif", Input: true, Output: true, Extensions: []string{"gif"}, ContentType: "image/gif"},
	{Name: "tiff", Input: true, Output: true, Extensions: []string{"tif", "tiff"}, ContentType: "image/tiff"},
	{Name: "bmp", Input: true, Output: true, Extensions: []string{"bmp"}, ContentType: "image/bmp"},
	{Name: "avif", Input: true, Output: true, Extensions: []string{"avif"}, ContentType: "image/avif"},
	{Name: "heif", Input: true, Extensions: []string{"heic", "heif", "hif"}},
	{Name: "jxl", Input: true, Output: true, Extensions: []string{"jxl"}, ContentType: "image/jxl"},
	{Name: Zip, Input: true, Extensions: []string{"zip"}},
	{Name: "pdf", Output: true, Extensions: []string{"pdf"}, ContentType: "application/pdf"},
}

// Inputs returns the upload formats, including Zip, in the API's order.
func Inputs() []string { return names(func(f Format) bool { return f.Input }) }

// Outputs returns the formats that can be produced, in the API's order.
func Outputs() []string { return names(func(f Format) bool { return f.Output }) }

func names(keep func(Format) bool) []string {
	var out []string
	for _, f := range All {
		if keep(f) {
			out = append(out, f.Name)
		}
	}
	return out
}

func lookup(name string) (Format, bool) {
	i := slices.IndexFunc(All, func(f Format) bool { return f.Name == name })
	if i < 0 {
		return Format{}, false
	}
	return All[i], true
}

// IsInput reports whether name is an upload format (Zip included).
func IsInput(name string) bool {
	f, ok := lookup(name)
	return ok && f.Input
}

// IsImageInput reports whether name is an image upload format.
func IsImageInput(name string) bool { return name != Zip && IsInput(name) }

// IsOutput reports whether name is a format that can be produced.
func IsOutput(name string) bool {
	f, ok := lookup(name)
	return ok && f.Output
}

// OutputExtension returns the file name extension for an output format,
// or "" for an unknown one.
func OutputExtension(name string) string {
	if f, ok := lookup(name); ok && f.Output {
		return f.Extensions[0]
	}
	return ""
}

// ContentType returns the media type of an output format, or
// application/octet-stream for an unknown one.
func ContentType(name string) string {
	if f, ok := lookup(name); ok && f.Output {
		return f.ContentType
	}
	return "application/octet-stream"
}

// UploadExtension reports whether ext (without the dot, any case) is an
// accepted upload extension.
func UploadExtension(ext string) bool {
	ext = strings.ToLower(ext)
	return slices.ContainsFunc(All, func(f Format) bool {
		return f.Input && slices.Contains(f.Extensions, ext)
	})
}
