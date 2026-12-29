package threemf

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

type archive struct {
	zr     *zip.Reader
	files  map[string]*zip.File
	limits Limits
	// stopped returns why reading is to end, or nil.
	stopped func() error
}

// stoppable reads from r until reading is to end.
type stoppable struct {
	r       io.Reader
	stopped func() error
}

func (s stoppable) Read(p []byte) (int, error) {
	if err := s.stopped(); err != nil {
		return 0, err
	}
	return s.r.Read(p)
}

func newArchive(r io.ReaderAt, size int64, limits Limits) (*archive, error) {
	if size > limits.MaxArchiveBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, size)
	}
	zr, err := zip.NewReader(r, size)
	// An insecure name is reported below, with the name.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if len(zr.File) > limits.MaxEntries {
		return nil, fmt.Errorf("%w: %d entries", ErrTooLarge, len(zr.File))
	}
	a := &archive{zr: zr, files: make(map[string]*zip.File, len(zr.File)), limits: limits, stopped: func() error { return nil }}
	remaining := uint64(limits.MaxTotalBytes)
	for _, f := range zr.File {
		// No name may lead out of a folder the archive is unpacked into.
		if f.Name == "" || strings.ContainsAny(f.Name, "\\\x00") || strings.HasPrefix(f.Name, "/") ||
			(len(f.Name) > 1 && f.Name[1] == ':') || slices.Contains(strings.Split(f.Name, "/"), "..") {
			return nil, fmt.Errorf("%w: %q", ErrUnsafePath, f.Name)
		}
		if _, ok := a.files[f.Name]; ok {
			return nil, fmt.Errorf("%w: duplicate entry %q", ErrInvalid, f.Name)
		}
		if f.UncompressedSize64 > remaining {
			return nil, fmt.Errorf("%w: uncompressed content", ErrTooLarge)
		}
		remaining -= f.UncompressedSize64
		a.files[f.Name] = f
	}
	return a, nil
}

// read returns the content of a metadata entry, or nil when there is none.
func (a *archive) read(name string) ([]byte, error) {
	f, ok := a.files[name]
	if !ok {
		return nil, nil
	}
	var buf bytes.Buffer
	err := a.stream(f, a.limits.MaxEntryBytes, func(r io.Reader) error {
		_, err := buf.ReadFrom(r)
		return err
	})
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// stream hands the content of f to use and enforces limit on what is actually
// decompressed, whatever the entry header claims.
func (a *archive) stream(f *zip.File, limit int64, use func(io.Reader) error) (err error) {
	if f.UncompressedSize64 > uint64(limit) {
		return fmt.Errorf("%w: %q", ErrTooLarge, f.Name)
	}
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("%w: %q: %w", ErrInvalid, f.Name, err)
	}
	defer func() { err = errors.Join(err, rc.Close()) }()
	lr := &io.LimitedReader{R: stoppable{r: rc, stopped: a.stopped}, N: limit + 1}
	useErr := use(lr)
	if err := a.stopped(); err != nil {
		return fmt.Errorf("threemf: %q: %w", f.Name, err)
	}
	if lr.N <= 0 {
		return fmt.Errorf("%w: %q", ErrTooLarge, f.Name)
	}
	switch {
	case errors.Is(useErr, ErrTooLarge):
		return fmt.Errorf("%q: %w", f.Name, useErr)
	case useErr != nil:
		return fmt.Errorf("%w: %q: %w", ErrInvalid, f.Name, useErr)
	}
	return nil
}

// CopyWithPlateBedTypes writes a copy of the project at src to dst in which each
// plate named by bedTypes, by its number, uses that plate type instead of the
// one it sets for itself. Bambu Studio lets the value of a plate win over the
// settings it is given on the command line.
func CopyWithPlateBedTypes(src, dst string, bedTypes map[int]string, opts ...Option) error {
	return withFile(src, opts, func(a *archive) error {
		data, err := a.read(modelSettingsName)
		if err != nil {
			return err
		}
		return a.copyReplacing(dst, map[string][]byte{modelSettingsName: replaceBedTypes(data, bedTypes)})
	})
}

// scriptsKey is the setting that names programs to run on the sliced G-code.
const scriptsKey = "post_process"

// CopyWithoutScripts writes a copy of src to dst without the post-processing
// scripts that its project settings and the process presets embedded in it
// name, and reports whether there were any. Nothing is written when there are
// none. Settings that cannot be read are an error: they may name a script.
func CopyWithoutScripts(src, dst string, opts ...Option) (removed bool, err error) {
	err = withFile(src, opts, func(a *archive) error {
		replaced := map[string][]byte{}
		for _, f := range a.zr.File {
			// Bambu Studio ignores the case of these names.
			name := strings.ToLower(f.Name)
			if name != strings.ToLower(projectSettingsName) &&
				(!strings.HasPrefix(name, "metadata/process_settings_") || !strings.HasSuffix(name, ".config")) {
				continue
			}
			data, err := a.read(f.Name)
			if err != nil {
				return err
			}
			var settings map[string]json.RawMessage
			if err := json.Unmarshal(data, &settings); err != nil {
				return fmt.Errorf("%w: %s: %w", ErrInvalid, f.Name, err)
			}
			// Only nothing and empty strings name no script; a value of another
			// shape counts as one.
			value := settings[scriptsKey]
			switch string(bytes.TrimSpace(value)) {
			case "", "null", `""`:
				continue
			}
			var list []string
			if json.Unmarshal(value, &list) == nil && !slices.ContainsFunc(list, func(s string) bool { return s != "" }) {
				continue
			}
			settings[scriptsKey] = json.RawMessage("[]")
			if replaced[f.Name], err = json.Marshal(settings); err != nil {
				return fmt.Errorf("threemf: %s: %w", f.Name, err)
			}
		}
		if len(replaced) == 0 {
			return nil
		}
		removed = true
		return a.copyReplacing(dst, replaced)
	})
	return removed, err
}

// CopyRepaired writes a copy of src to dst without the damage Bambu Studio's
// command line does when it orients objects, and reports whether there was any
// to repair. Studio writes unescaped quotes into the settings, which its window
// cannot read, and copies the process configuration onto every object, where it
// overrides later changes; dropObjectSettings names the settings to remove from
// the objects. Nothing is written when there is nothing to repair.
func CopyRepaired(src, dst string, dropObjectSettings []string, opts ...Option) (repaired bool, err error) {
	err = withFile(src, opts, func(a *archive) error {
		data, err := a.read(modelSettingsName)
		if err != nil || data == nil {
			return err
		}
		fixed := data
		if !wellFormed(fixed) {
			fixed = escapeAttributes(fixed)
		}
		if fixed, err = withoutObjectSettings(fixed, dropObjectSettings); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrInvalid, modelSettingsName, err)
		}
		if bytes.Equal(fixed, data) {
			return nil
		}
		repaired = true
		return a.copyReplacing(dst, map[string][]byte{modelSettingsName: fixed})
	})
	return repaired, err
}

// withoutObjectSettings cuts the metadata elements named by keys that are
// direct children of an object; parts and plates keep theirs.
func withoutObjectSettings(data []byte, keys []string) ([]byte, error) {
	drop := make(map[string]bool, len(keys))
	for _, k := range keys {
		drop[k] = true
	}
	var (
		out      []byte
		open     []string // names of the enclosing elements
		kept     int64    // data up to here is already in out
		cutStart int64    = -1
		cutDepth int
	)
	d := xml.NewDecoder(bytes.NewReader(data))
	for {
		start := d.InputOffset()
		token, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return append(out, data[kept:]...), nil
		}
		if err != nil {
			return nil, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			if cutStart < 0 && t.Name.Local == "metadata" && len(open) > 0 && open[len(open)-1] == "object" &&
				drop[attr(t, "key")] {
				cutStart, cutDepth = start, len(open)
			}
			open = append(open, t.Name.Local)
		case xml.EndElement:
			if len(open) == 0 {
				return nil, errors.New("unbalanced elements")
			}
			open = open[:len(open)-1]
			if cutStart >= 0 && len(open) == cutDepth {
				out = append(out, data[kept:cutStart]...)
				kept, cutStart = d.InputOffset(), -1
			}
		}
	}
}

// copyReplacing writes the archive to the new file dst, with the content of
// the entries that replaced names taken from there.
func (a *archive) copyReplacing(dst string, replaced map[string][]byte) (err error) {
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("threemf: %w", err)
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	zw := zip.NewWriter(out)
	for _, f := range a.zr.File {
		data, ok := replaced[f.Name]
		if !ok {
			if err := zw.Copy(f); err != nil {
				return fmt.Errorf("threemf: copy %q: %w", f.Name, err)
			}
			continue
		}
		w, err := zw.Create(f.Name)
		if err != nil {
			return fmt.Errorf("threemf: %w", err)
		}
		if _, err := w.Write(data); err != nil {
			return fmt.Errorf("threemf: %w", err)
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("threemf: %w", err)
	}
	return nil
}
