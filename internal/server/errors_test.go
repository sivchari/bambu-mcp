package server

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// A change without an answer may have been made, so only a read is tried again.
func TestExplain_NoReply(t *testing.T) {
	t.Parallel()

	lost := fmt.Errorf("%w: %w", bambu.ErrNoReply, bambu.ErrUnreachable)

	tests := map[string]struct {
		err        error
		want, deny string
	}{
		"command": {&bambu.CommandError{Command: "pause", Err: bambu.ErrNoReply}, "do not retry", "try again"},
		"command, connection lost": {
			&bambu.CommandError{Command: "pause", Err: lost}, "(details: " + lost.Error() + " (pause))", "is unreachable",
		},
		"query": {
			&bambu.CommandError{Command: "extrusion_cali_get", Err: bambu.ErrNoReply}, "nothing was changed", "do not retry",
		},
		"command named like a query": {
			&bambu.CommandError{Command: "extrusion_cali_sel", Err: bambu.ErrNoReply}, "do not retry", "nothing was changed",
		},
		"unknown command": {
			&bambu.CommandError{Command: "a_later_one", Err: bambu.ErrNoReply}, "do not retry", "nothing was changed",
		},
		// What closes an error dialog gets no reply and is no CommandError.
		"dialog, connection lost": {lost, "do not retry", "is unreachable"},
		"file removal":            {&fs.PathError{Op: "remove", Path: "/a.3mf", Err: lost}, "do not retry", "try again"},
		"file upload":             {&fs.PathError{Op: "upload", Path: "/a.3mf", Err: lost}, "do not retry", "try again"},
		"status":                  {fmt.Errorf("%w: no status report", bambu.ErrNoReply), "try again", "outcome unknown"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := (&core{}).explain(config.Printer{Name: "desk"}, tt.err).Error()
			if !strings.Contains(got, tt.want) || strings.Contains(got, tt.deny) {
				t.Errorf("explain() = %q, want %q and not %q", got, tt.want, tt.deny)
			}
		})
	}
}

func TestLibraryText_PackagePrefixes(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"slicing: studio: invalid request: no input files": "slicing: invalid request: no input files",
		"bambu: server: printer unreachable":               "printer unreachable",
		"2 of the files: a, b":                             "2 of the files: a, b",
	} {
		if got := libraryText(in); got != want {
			t.Errorf("libraryText(%q) = %q, want %q", in, got, want)
		}
	}
}
