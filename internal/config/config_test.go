package config_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/config/configtest"
)

func TestMain(m *testing.M) {
	// No test may reach the real keychain.
	config.Keys = &configtest.Keychain{}
	os.Exit(m.Run())
}

// No command reaches a printer that was not named unambiguously, and a damaged
// file is not taken for a missing one, which would be written over.
func TestFile_UnclearPrinters(t *testing.T) {
	t.Parallel()

	f := &config.File{}
	if err := f.Add(config.Printer{Name: "my-p2s", Host: "h", Serial: "S1"}); err != nil {
		t.Fatal(err)
	}

	// Both would read BAMBU_MCP_ACCESS_CODE_MY_P2S.
	if err := f.Add(config.Printer{Name: "MY_P2S", Host: "h", Serial: "S2"}); !errors.Is(err, config.ErrDuplicateName) {
		t.Errorf("duplicate: %v", err)
	}

	two := &config.File{Printers: []config.Printer{{Name: "a"}, {Name: "b"}}}
	if _, err := two.Get(""); !errors.Is(err, config.ErrPrinterNotFound) {
		t.Errorf("ambiguous: %v", err)
	}

	path := filepath.Join(t.TempDir(), "printers.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := config.Load(path); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("damaged: %v", err)
	}

	if err := os.WriteFile(path, []byte(`{"printers":[{"name":"a","acess_code":"1"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), `"acess_code"`) {
		t.Errorf("unknown key: %v", err)
	}
}

func TestAccessCode_EnvironmentThenKeychain(t *testing.T) {
	config.Keys = &configtest.Keychain{}

	p := config.Printer{Name: "my p2s", Serial: "SERIAL1"}

	if _, err := config.AccessCode(p); !errors.Is(err, config.ErrNoAccessCode) {
		t.Fatalf("err = %v, want ErrNoAccessCode", err)
	}

	if err := config.SetAccessCode(p.Serial, bambu.NewAccessCode("87654321")); err != nil {
		t.Fatal(err)
	}

	got, err := config.AccessCode(p)
	if err != nil || got.Reveal() != "87654321" {
		t.Fatalf("keychain: %q, %v", got.Reveal(), err)
	}

	t.Setenv("BAMBU_MCP_ACCESS_CODE_MY_P2S", "11112222")

	if got, err = config.AccessCode(p); err != nil || got.Reveal() != "11112222" {
		t.Fatalf("the variable must win: %q, %v", got.Reveal(), err)
	}
}

func TestLock_GivesUpAndCanBeTakenAgain(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "printers.json")

	unlock, err := config.Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	if _, err := config.Lock(ctx, path); !errors.Is(err, config.ErrLocked) {
		t.Errorf("a held lock: %v", err)
	}

	if err := unlock(); err != nil {
		t.Fatal(err)
	}

	again, err := config.Lock(t.Context(), path)
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}

	if err := again(); err != nil {
		t.Fatal(err)
	}
}
