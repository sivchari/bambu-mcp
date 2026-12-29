package cli

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/server"
)

// What the server may do to a printer comes from these.
func TestServe_Switches(t *testing.T) {
	all := server.Options{
		Switches:   server.Switches{AllowControl: true, AllowPrint: true, RequireDialog: true, AllowUntried: true},
		StudioPath: "/s", FFmpegPath: "/f",
	}

	tests := map[string]struct {
		args []string
		want server.Options
	}{
		"all off by default": {},
		"flags": {
			args: []string{"--allow-control", "--allow-print", "--require-dialog", "--allow-untried", "--studio", "/s", "--ffmpeg", "/f"},
			want: all,
		},
		"one off": {args: []string{"serve", "--allow-control=false", "--studio=/flag"}, want: server.Options{StudioPath: "/flag"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)

			if code := h.run(tt.args...); code != exitOK || len(h.served) != 1 {
				t.Fatalf("exit = %d, served %d times, stderr: %s", code, len(h.served), &h.stderr)
			}

			got, want := h.served[0], tt.want
			want.ConfigPath, want.Version, want.Logger = h.path, "v1.2.3", got.Logger

			// stdout belongs to the protocol.
			if !reflect.DeepEqual(got, want) || h.stdout.Len() != 0 {
				t.Errorf("options = %+v, want %+v; stdout = %q", got, want, &h.stdout)
			}
		})
	}
}

// An argument that is not understood may be an access code pasted in the wrong
// place, so it is not shown.
func TestRun_RefusesUnclearInput(t *testing.T) {
	tests := map[string]struct {
		args []string
		want string
	}{
		// The flag package would read this as "allow-control on".
		"separated boolean": {args: []string{"--allow-control", "false"}, want: "unexpected argument"},
		"untried alone":     {args: []string{"--allow-control", "--allow-untried"}, want: "without --allow-print"},
		"dialog alone":      {args: []string{"--require-dialog"}, want: "without --allow-control"},
		"unknown command":   {args: []string{"Qx7SECRET"}},
		"unknown topic":     {args: []string{"help", "Qx7SECRET"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)

			if code := h.run(tt.args...); code != exitUsage || len(h.served) != 0 {
				t.Errorf("exit = %d, served %v", code, h.served)
			}

			h.wantContains(h.stderr.String(), tt.want)

			if strings.Contains(h.stdout.String()+h.stderr.String(), "Qx7SECRET") {
				t.Errorf("the argument is shown: %s%s", &h.stdout, &h.stderr)
			}
		})
	}
}
