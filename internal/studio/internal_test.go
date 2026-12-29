package studio

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCopyNew(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src, taken := filepath.Join(dir, "src"), filepath.Join(dir, "taken")
	if err := errors.Join(os.WriteFile(src, []byte("new"), 0o600), os.WriteFile(taken, []byte("old"), 0o600)); err != nil {
		t.Fatal(err)
	}

	if err := copyNew(src, taken); !errors.Is(err, os.ErrExist) {
		t.Errorf("copy over a file: %v", err)
	}
	if got, err := os.ReadFile(taken); err != nil || string(got) != "old" {
		t.Errorf("the file was changed: %q, %v", got, err)
	}
	free := filepath.Join(dir, "free")
	if err := copyNew(src, free); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(free); err != nil || string(got) != "new" {
		t.Errorf("copy = %q, %v", got, err)
	}
	// A directory cannot be read, so the copy fails half way.
	half := filepath.Join(dir, "half")
	if err := copyNew(dir, half); err == nil {
		t.Error("copying a directory succeeded")
	}
	if _, err := os.Stat(half); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a partial file was left: %v", err)
	}
}

// A crash of Studio is told from a return code of its own, whose exit status is
// cut to a byte on Unix and kept whole on Windows.
func TestExitStatus(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		status  int64
		crashed bool
		code    int // Studio's return code, 0 when the status is none
	}{
		"return code on Unix":         {status: 239, code: -17},
		"return code on Windows":      {status: 0xFFFFFFEF, code: -17},
		"signal on Unix":              {status: -1, crashed: true},
		"access violation on Windows": {status: 0xC0000005, crashed: true},
	} {
		if got := crashed(int(tt.status)); got != tt.crashed {
			t.Errorf("%s: crashed(%#x) = %v", name, tt.status, got)
		}

		if code, ok := codeOfExit(int(tt.status)); tt.code != 0 && (!ok || code != tt.code) {
			t.Errorf("%s: codeOfExit(%#x) = %d, %v", name, tt.status, code, ok)
		}
	}
}

// The settings that were asked for, temperatures among them, are compared with
// the values of the right filament in the sliced file.
func TestEntriesOf(t *testing.T) {
	t.Parallel()
	settings := map[string]any{"filament_self_index": []any{"1", "1", "2", "2", "2"}}

	perVariant := entriesOf(settings, []string{"a", "b", "c", "d", "e"}, 2, 2)
	equalStrides := entriesOf(settings, []string{"a", "b", "c", "d"}, 2, 2)
	if !slices.Equal(perVariant, []string{"c", "d", "e"}) || !slices.Equal(equalStrides, []string{"c", "d"}) {
		t.Errorf("got %v and %v", perVariant, equalStrides)
	}
}
