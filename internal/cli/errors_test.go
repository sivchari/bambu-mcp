package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/studio"
)

func TestUpdateErrors_AsksForTheSeriesOfThePrinters(t *testing.T) {
	h := newHarness(t)
	for _, p := range []config.Printer{
		{Name: "desk", Host: "192.0.2.1", Serial: "00M00A000000001"},
		{Name: "shelf", Host: "192.0.2.2", Serial: "039AJ0000000001"},
		{Name: "twin", Host: "192.0.2.3", Serial: "00M00A000000002"},
	} {
		h.addPrinter(p, "")
	}

	var asked []string

	h.app.errorDir = func() (string, error) { return "/cache/hms", nil }
	h.app.fetchErrors = func(_ context.Context, series, language, dir string) (studio.Fetched, error) {
		asked = append(asked, series+" "+language+" "+dir)

		return studio.Fetched{}, nil
	}

	if code := h.run("update-errors", "--language", "ja"); code != exitOK {
		t.Fatalf("exit = %d: %s", code, &h.stderr)
	}

	if want := []string{"00M ja /cache/hms", "039 ja /cache/hms"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}

	// The serial number itself is neither asked for nor printed.
	if out := h.stdout.String() + h.stderr.String(); strings.Contains(out, "00M00A000000001") {
		t.Errorf("output has a serial number:\n%s", out)
	}
}
