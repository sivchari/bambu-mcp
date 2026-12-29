package cli

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/config"
)

func setupArgs(extra ...string) []string {
	return append([]string{"setup", "--name", "desk", "--host", "127.0.0.1", "--serial", serialP2S, "--stdin-code"}, extra...)
}

func TestSetup_PipedCode(t *testing.T) {
	h := newHarness(t)
	fake := h.fake(serialP2S)
	h.pipe(accessCode + "\r\n")

	if code := h.run(setupArgs()...); code != exitOK {
		t.Fatalf("exit = %d: %s%s", code, &h.stdout, &h.stderr)
	}

	h.wantSaved(deskPrinter, accessCode)
	h.wantNoSecret()
	wantReadOnly(t, fake)
}

func TestSetup_WithoutAKeychain(t *testing.T) {
	h := newHarness(t)
	h.fake(serialP2S)
	h.pipe(accessCode)
	h.keys.Err = errors.ErrUnsupported

	if code := h.run(setupArgs()...); code != exitOK {
		t.Fatalf("exit = %d: %s%s", code, &h.stdout, &h.stderr)
	}

	h.wantContains(h.stdout.String(), "not its access code", "BAMBU_MCP_ACCESS_CODE_DESK")
	h.wantNoSecret()

	if f := h.load(); len(f.Printers) != 1 || f.Printers[0] != deskPrinter {
		t.Errorf("printers = %+v", f.Printers)
	}
}

// The access code comes from the hidden prompt or a pipe, never from an
// argument, which other users of the computer can see, or from an echoing
// terminal.
func TestSetup_RefusesAVisibleCode(t *testing.T) {
	tests := map[string]struct {
		extra    []string
		terminal bool
	}{
		"as the value of a flag": {extra: []string{"--listen=" + accessCode}},
		"as an argument":         {extra: []string{accessCode}},
		"--stdin-code typed":     {terminal: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.pipe(accessCode)

			if tt.terminal {
				h.terminal(accessCode)
			}

			if code := h.run(setupArgs(tt.extra...)...); code != exitUsage {
				t.Errorf("exit = %d, want %d", code, exitUsage)
			}

			if len(h.load().Printers) != 0 || h.storedCode(serialP2S) != "" {
				t.Error("something was saved")
			}

			h.wantNoSecret()
		})
	}
}

// A configured printer is replaced only when the user agrees and the new values
// work, and keeps the settings that setup does not ask for.
func TestSetup_ConfiguredPrinter(t *testing.T) {
	old := config.Printer{Name: "old", Host: "127.0.0.2", Serial: serialP2S}
	interactive := []string{"setup", "--name", "desk", "--host", "127.0.0.1", "--serial", serialP2S}
	piped := func(h *harness) { h.pipe(accessCode) }

	tests := map[string]struct {
		args  []string
		input func(h *harness)
		// printerCode is what the printer expects.
		printerCode string
		code        int
		says        []string
	}{
		"--yes": {args: setupArgs("--yes"), input: piped, printerCode: accessCode},
		"a pipe without --yes": {
			args: setupArgs(), input: piped, printerCode: accessCode, code: exitFailure, says: []string{"add --yes to replace it"},
		},
		"a mistyped code": {
			args: setupArgs("--yes"), input: piped, printerCode: "99999999", code: exitFailure,
			says: []string{"nothing was saved", "connection test failed", "refused the access code"},
		},
		"terminal answer no to a failed test": {
			args: interactive, input: func(h *harness) { h.terminal(accessCode, "y", "n") },
			printerCode: "99999999", code: exitFailure, says: []string{"nothing was saved"},
		},
		"terminal answer no to replacing": {
			args: interactive, input: func(h *harness) { h.terminal(accessCode, "n") }, printerCode: accessCode, code: exitFailure,
		},
		"the printers file cannot be written": {
			args: setupArgs("--yes"),
			input: func(h *harness) {
				h.pipe(accessCode)
				h.app.saveFile = func(*config.File, string) error { return errors.New("disk full") }
			},
			printerCode: accessCode, code: exitFailure, says: []string{"disk full", "nothing was saved"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.fake(serialP2S, withAccessCode(tt.printerCode))
			h.addPrinter(old, "00000000")
			tt.input(h)

			before, err := os.ReadFile(h.path)
			if err != nil {
				t.Fatal(err)
			}

			if code := h.run(tt.args...); code != tt.code {
				t.Errorf("exit = %d, want %d: %s", code, tt.code, &h.stderr)
			}

			h.wantContains(h.stderr.String(), tt.says...)
			h.wantNoSecret()

			if tt.code == exitOK {
				h.wantSaved(config.Printer{Name: "desk", Host: "127.0.0.1", Serial: serialP2S}, accessCode)

				return
			}

			after, err := os.ReadFile(h.path)
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(before, after) {
				t.Errorf("printers file changed:\n%s", after)
			}

			if got := h.storedCode(serialP2S); got != "00000000" {
				t.Errorf("stored code = %q, want the previous one", got)
			}
		})
	}
}

func TestSetup_NameOfAnotherPrinter(t *testing.T) {
	h := newHarness(t)
	other := config.Printer{Name: "Desk", Host: "127.0.0.1", Serial: serialA1}
	h.addPrinter(other, "00000000")
	h.pipe(accessCode)

	if code := h.run(setupArgs("--yes")...); code != exitFailure {
		t.Errorf("exit = %d", code)
	}

	h.wantContains(h.stderr.String(), "already used", "bambu-mcp remove")

	if f := h.load(); len(f.Printers) != 1 || f.Printers[0] != other || h.storedCode(serialP2S) != "" {
		t.Errorf("printers = %+v", f.Printers)
	}
}
