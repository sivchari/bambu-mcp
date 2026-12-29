//go:build unix

package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fake writes a shell script that stands in for a keychain program. It notes its
// arguments and what it is given on stdin, then does what body says. No test
// here runs in parallel: Linux cannot run a script while it is being written.
func fake(t *testing.T, body string) program {
	t.Helper()

	path := filepath.Join(t.TempDir(), "program")
	script := "#!/bin/sh\necho \"$*\" >\"$0.args\"\ncat >\"$0.stdin\"\n" + body + "\n"

	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	return program{path: path, timeout: 30 * time.Second}
}

// wantRun fails unless the program was last run with args and given stdin.
func wantRun(t *testing.T, p program, args, stdin string) {
	t.Helper()

	gotArgs, argsErr := os.ReadFile(p.path + ".args")
	gotStdin, stdinErr := os.ReadFile(p.path + ".stdin")

	if err := errors.Join(argsErr, stdinErr); err != nil || string(gotArgs) != args+"\n" || string(gotStdin) != stdin {
		t.Errorf("args = %q, stdin = %q, %v; want %q, %q", gotArgs, gotStdin, err, args, stdin)
	}
}

// What is stored keeps the form of go-keyring, which wrote the entries of
// earlier versions, and the secret is on stdin, never an argument.
func TestKeychain_StoredFormOfGoKeyring(t *testing.T) {
	const secret, inBase64 = "12345678", "go-keyring-base64:MTIzNDU2Nzg="

	reading := fake(t, "echo '"+inBase64+"'")
	if got, found, err := (security{reading}).Get("SERIAL1"); err != nil || !found || got != secret {
		t.Errorf("Get = %q, %v, %v", got, found, err)
	}

	wantRun(t, reading, "find-generic-password -s bambu-mcp -wa SERIAL1", "")

	writing := fake(t, "")
	if err := (security{writing}).Set("SERIAL1", secret); err != nil {
		t.Fatal(err)
	}

	wantRun(t, writing, "-i", "add-generic-password -U -s bambu-mcp -a SERIAL1 -w "+inBase64+"\n")

	tool := fake(t, "")
	if err := (secretTool{tool}).Set("SERIAL1", secret); err != nil {
		t.Fatal(err)
	}

	wantRun(t, tool, "store --label=Password for 'SERIAL1' on 'bambu-mcp' username SERIAL1 service bambu-mcp", secret)
}

// No entry and a keychain that could not be asked are different things.
func TestKeychain_MissingOrFailed(t *testing.T) {
	securityOf := func(p program) Keychain { return security{p} }
	secretToolOf := func(p program) Keychain { return secretTool{p} }

	tests := map[string]struct {
		keychain func(program) Keychain
		body     string
		// says is part of the error; empty when there is just no entry.
		says string
	}{
		"security without the entry":    {securityOf, "echo 'could not be found in the keychain.' >&2; exit 44", ""},
		"security refused":              {securityOf, "echo 'User interaction is not allowed.' >&2; exit 36", "not allowed"},
		"secret-tool without the entry": {secretToolOf, "exit 1", ""},
		"secret-tool without a service": {secretToolOf, "echo 'Cannot autolaunch D-Bus' >&2; exit 1", "Cannot autolaunch D-Bus"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			k := tt.keychain(fake(t, tt.body))

			secret, found, getErr := k.Get("SERIAL1")
			if found || secret != "" {
				t.Errorf("Get = %q, %v", secret, found)
			}

			for op, err := range map[string]error{"Get": getErr, "Delete": k.Delete("SERIAL1")} {
				if (err == nil) != (tt.says == "") || (err != nil && !strings.Contains(err.Error(), tt.says)) {
					t.Errorf("%s: error = %v, want one saying %q", op, err, tt.says)
				}
			}
		})
	}
}

func TestKeychain_ErrorsDoNotRepeatTheSecret(t *testing.T) {
	echoing := "cat \"$0.stdin\" >&2; cat \"$0.stdin\"; exit 1"

	for name, k := range map[string]Keychain{
		"security": security{fake(t, echoing)}, "secret-tool": secretTool{fake(t, echoing)},
	} {
		err := k.Set("SERIAL1", "Zq7secret")
		if err == nil || strings.Contains(err.Error(), "Zq7secret") || strings.Contains(err.Error(), "WnE3c2VjcmV0") {
			t.Errorf("%s: error = %v", name, err)
		}
	}

	// A stored value that cannot be decoded is not quoted either.
	_, _, err := security{fake(t, "echo go-keyring-encoded:5aZ")}.Get("SERIAL1")
	if err == nil || strings.Contains(err.Error(), "'Z'") {
		t.Errorf("damaged entry: error = %v", err)
	}
}

// security reads commands, so a name that it would take apart is not written.
func TestSecurity_Set_RefusesNamesThatWouldBreakTheCommand(t *testing.T) {
	for _, account := range []string{"", "a b", "a\ndelete-keychain", "a'b"} {
		p := fake(t, "")

		if err := (security{p}).Set(account, "secret"); err == nil {
			t.Errorf("%q was accepted", account)
		}

		if _, err := os.Stat(p.path + ".args"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q: security was run", account)
		}
	}
}

func TestKeychain_ProgramDoesNotAnswer(t *testing.T) {
	p := fake(t, "exec sleep 60")
	p.timeout = 100 * time.Millisecond

	start := time.Now()
	_, _, err := secretTool{p}.Get("SERIAL1")

	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 30*time.Second {
		t.Errorf("error = %v after %v", err, time.Since(start))
	}
}
