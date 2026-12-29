package cli

import (
	"errors"
	"slices"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// remove takes away the entry and its access code, both or neither, and only
// when it is told to.
func TestRemove(t *testing.T) {
	shelf := config.Printer{Name: "shelf", Host: "127.0.0.1", Serial: serialA1}
	twin := config.Printer{Name: "twin", Host: "127.0.0.1", Serial: serialP2S}

	tests := map[string]struct {
		other   config.Printer
		args    []string
		prepare func(h *harness)
		code    int
		names   []string
		stored  string // the access code of "desk" afterwards
	}{
		"--yes after the name": {other: shelf, args: []string{"--yes"}, names: []string{"shelf"}},
		"answer nothing": {
			other: shelf, prepare: func(h *harness) { h.terminal("", "") },
			code: exitFailure, names: []string{"desk", "shelf"}, stored: accessCode,
		},
		"pipe without --yes": {other: shelf, code: exitFailure, names: []string{"desk", "shelf"}, stored: accessCode},
		"keychain item stays": {
			other: shelf, args: []string{"--yes"}, prepare: func(h *harness) { h.keys.DeleteErr = errors.New("keychain locked") },
			code: exitFailure, names: []string{"desk", "shelf"}, stored: accessCode,
		},
		"printers file cannot be written": {
			other: shelf, args: []string{"--yes"},
			prepare: func(h *harness) {
				h.app.saveFile = func(*config.File, string) error { return errors.New("disk full") }
			},
			code: exitFailure, names: []string{"desk", "shelf"}, stored: accessCode,
		},
		"serial shared with another entry": {other: twin, args: []string{"--yes"}, names: []string{"twin"}, stored: accessCode},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.addPrinter(deskPrinter, accessCode)
			h.addPrinter(tt.other, "")

			if tt.prepare != nil {
				tt.prepare(h)
			}

			if code := h.run(append([]string{"remove", "desk"}, tt.args...)...); code != tt.code {
				t.Errorf("exit = %d, want %d: %s", code, tt.code, &h.stderr)
			}

			if got := h.names(); !slices.Equal(got, tt.names) {
				t.Errorf("printers = %v, want %v", got, tt.names)
			}

			if got := h.storedCode(serialP2S); got != tt.stored {
				t.Errorf("stored code = %q, want %q", got, tt.stored)
			}

			h.wantNoSecret()
		})
	}
}
