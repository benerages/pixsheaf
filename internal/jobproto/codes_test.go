package jobproto

import (
	"bufio"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestCodesMatchSpecification keeps Codes equal to the FileError code enum
// in api/openapi.yaml, so that a code added on one side cannot be missing
// on the other (the jobs package validates and counts codes with Codes).
func TestCodesMatchSpecification(t *testing.T) {
	f, err := os.Open("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var spec []string
	state := 0 // 0: before FileError, 1: in FileError, 2: in its code enum
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case state == 0 && sc.Text() == "    FileError:":
			state = 1
		case state == 1 && line == "enum:":
			state = 2
		case state == 2 && strings.HasPrefix(line, "- "):
			spec = append(spec, strings.TrimPrefix(line, "- "))
		case state == 2:
			state = 3
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(spec) == 0 {
		t.Fatal("FileError code enum not found in api/openapi.yaml")
	}
	if !slices.Equal(spec, Codes) {
		t.Errorf("Codes = %v\nspecification = %v", Codes, spec)
	}
	for _, c := range SkipCodes {
		if !slices.Contains(Codes, c) {
			t.Errorf("skip code %q is not a FileError code", c)
		}
	}
}
