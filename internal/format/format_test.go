package format

import (
	"bufio"
	"os"
	"slices"
	"strings"
	"testing"
)

// specEnum returns the inline enum of schema name in api/openapi.yaml
// ("enum: [a, b, c]" on one line).
func specEnum(t *testing.T, name string) []string {
	t.Helper()
	f, err := os.Open("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "    "+name+":":
			in = true
		case in && strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "     "):
			in = false // the next schema
		case in && strings.HasPrefix(strings.TrimSpace(line), "enum: ["):
			list := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "enum: ["), "]")
			values := strings.Split(list, ",")
			for i := range values {
				values[i] = strings.TrimSpace(values[i])
			}
			return values
		}
	}
	t.Fatalf("enum of %s not found in api/openapi.yaml", name)
	return nil
}

func TestFormatsMatchSpecification(t *testing.T) {
	if got, want := Inputs(), specEnum(t, "InputFormat"); !slices.Equal(got, want) {
		t.Errorf("Inputs() = %v, specification %v", got, want)
	}
	if got, want := Outputs(), specEnum(t, "OutputFormat"); !slices.Equal(got, want) {
		t.Errorf("Outputs() = %v, specification %v", got, want)
	}
}

func TestFormatTable(t *testing.T) {
	for _, f := range All {
		if len(f.Extensions) == 0 {
			t.Errorf("%s has no extension", f.Name)
		}
		if f.Output && f.ContentType == "" {
			t.Errorf("output format %s has no media type", f.Name)
		}
	}
	if OutputExtension("jpeg") != "jpg" || OutputExtension("heif") != "" || ContentType("heif") != "application/octet-stream" {
		t.Error("heif must not be an output, and jpeg outputs must end in .jpg")
	}
	if !UploadExtension("HEIC") || !UploadExtension("zip") || UploadExtension("pdf") || UploadExtension("") {
		t.Error("upload extensions: HEIC and zip allowed, pdf and empty refused")
	}
	if !IsInput(Zip) || IsImageInput(Zip) || !IsImageInput("heif") || IsInput("pdf") {
		t.Error("input classification")
	}
}
