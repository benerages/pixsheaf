//go:build vips

package imaging

import (
	"testing"

	"github.com/benerages/pixsheaf/internal/format"
)

// Every output format of the format table needs a saver.
func TestSaveFormatsCoverOutputs(t *testing.T) {
	for _, f := range format.Outputs() {
		if _, ok := saveFormats[f]; !ok {
			t.Errorf("output format %q has no saver", f)
		}
	}
	if len(saveFormats) != len(format.Outputs()) {
		t.Errorf("%d savers for %d output formats", len(saveFormats), len(format.Outputs()))
	}
}
