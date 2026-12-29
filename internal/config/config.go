// Package config keeps the list of configured printers and looks up their
// access codes. Access codes live in the OS keychain or the environment, never
// in the printers file.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/sivchari/bambu"
)

const envPrefix = "BAMBU_MCP_ACCESS_CODE_"

// Printer is one configured printer.
type Printer struct {
	Name   string `json:"name"`
	Host   string `json:"host"`
	Serial string `json:"serial"`
	// Model is a model id or name; empty derives the model from the serial.
	Model string `json:"model,omitempty"`
	// Insecure disables certificate verification for this printer.
	Insecure bool `json:"insecure,omitempty"`
}

// Bambu returns the printer as package bambu connects to it.
func (p Printer) Bambu(code bambu.AccessCode) *bambu.Printer {
	return &bambu.Printer{
		Host:               p.Host,
		Serial:             p.Serial,
		AccessCode:         code,
		Model:              p.Model,
		InsecureSkipVerify: p.Insecure,
	}
}

// BambuModel returns the model the entry names or, when it names none, that of
// its serial number.
func (p Printer) BambuModel() bambu.Model {
	return bambu.ModelOf(p.Bambu(bambu.AccessCode{}))
}

// Validate checks that the entry can be used to build addresses and MQTT topics.
func (p Printer) Validate() error {
	switch {
	case p.Name == "" || strings.ContainsFunc(p.Name, unicode.IsControl):
		return fmt.Errorf("%w: name %q", ErrInvalidPrinter, p.Name)
	case p.Host == "" || strings.ContainsAny(p.Host, "/@?# \t\r\n") || strings.Count(p.Host, ":") == 1:
		return fmt.Errorf("%w: host %q must be an address or host name without a port", ErrInvalidPrinter, p.Host)
	case p.Serial == "" || len(p.Serial) > 32 || strings.ContainsFunc(p.Serial, func(r rune) bool {
		return r >= unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r))
	}):
		return fmt.Errorf("%w: serial %q must be letters and digits", ErrInvalidPrinter, p.Serial)
	default:
		return nil
	}
}

// File is the content of the printers file.
type File struct {
	Printers []Printer `json:"printers"`
}

// DefaultPath returns the printers file: $XDG_CONFIG_HOME or ~/.config on Unix,
// and the user configuration directory on Windows.
func DefaultPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")

	switch {
	case dir != "":
	case runtime.GOOS == "windows":
		var err error
		if dir, err = os.UserConfigDir(); err != nil {
			return "", fmt.Errorf("config: find configuration directory: user config dir: %w", err)
		}
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("config: find configuration directory: user home dir: %w", err)
		}

		dir = filepath.Join(home, ".config")
	}

	return filepath.Join(dir, "bambu-mcp", "printers.json"), nil
}

// Load reads the printers file. A missing file is an empty list, and a key that
// it does not know is an error, so that a misspelt one is not ignored.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(filepath.Clean(path))
	if errors.Is(err, fs.ErrNotExist) {
		return &File{}, nil
	}

	if err != nil {
		return nil, fmt.Errorf("config: read printers file: %w", err)
	}

	f := &File{}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()

	if err := dec.Decode(f); err != nil {
		return nil, fmt.Errorf("config: parse %s: %w", path, err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("config: parse %s: more follows the JSON value", path)
	}

	return f, nil
}

// Save writes the file atomically, readable by the owner only. Windows has no
// such mode: there the file gets the permissions of its directory.
func (f *File) Save(path string) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode printers file: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create directory: %w", err)
	}

	// CreateTemp creates the file with mode 0600.
	tmp, err := os.CreateTemp(dir, ".printers-*.json")
	if err != nil {
		return fmt.Errorf("config: create temporary file: %w", err)
	}

	_, werr := tmp.Write(append(b, '\n'))
	if err := errors.Join(werr, tmp.Sync(), tmp.Close()); err != nil {
		return errors.Join(fmt.Errorf("config: write printers file: %w", err), os.Remove(tmp.Name()))
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return errors.Join(fmt.Errorf("config: replace printers file: %w", err), os.Remove(tmp.Name()))
	}

	return nil
}

// Add appends a printer. Names must differ even after conversion to the
// environment variable that holds the access code.
func (f *File) Add(p Printer) error {
	if err := p.Validate(); err != nil {
		return err
	}

	if slices.ContainsFunc(f.Printers, func(q Printer) bool { return AccessCodeEnv(q.Name) == AccessCodeEnv(p.Name) }) {
		return fmt.Errorf("%w: %q", ErrDuplicateName, p.Name)
	}

	f.Printers = append(f.Printers, p)

	return nil
}

// Remove deletes the printer with the given name.
func (f *File) Remove(name string) error {
	i := slices.IndexFunc(f.Printers, func(p Printer) bool { return p.Name == name })
	if i < 0 {
		return fmt.Errorf("%w: %q", ErrPrinterNotFound, name)
	}

	f.Printers = slices.Delete(f.Printers, i, i+1)

	return nil
}

// Get returns the printer with the given name. An empty name selects the only
// configured printer.
func (f *File) Get(name string) (Printer, error) {
	if name == "" && len(f.Printers) == 1 {
		return f.Printers[0], nil
	}

	i := slices.IndexFunc(f.Printers, func(p Printer) bool { return p.Name == name })
	if i < 0 {
		return Printer{}, fmt.Errorf("%w: %q", ErrPrinterNotFound, name)
	}

	return f.Printers[i], nil
}

// AccessCodeEnv returns the environment variable that can hold the access code
// of the named printer.
func AccessCodeEnv(name string) string {
	return envPrefix + strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return unicode.ToUpper(r)
		}

		return '_'
	}, name)
}

// EnvironWithoutCodes returns the environment of this process without the
// variables that hold access codes, for programs that have no use for them.
func EnvironWithoutCodes() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		// Windows ignores the case of variable names.
		return len(kv) >= len(envPrefix) && strings.EqualFold(kv[:len(envPrefix)], envPrefix)
	})
}

// AccessCode returns the printer's access code from the environment variable of
// AccessCodeEnv or, when that is unset, from the OS keychain. The keychain is
// allowed to be unavailable, as on a server without a secret service.
func AccessCode(p Printer) (bambu.AccessCode, error) {
	env := AccessCodeEnv(p.Name)
	if v := os.Getenv(env); v != "" {
		return bambu.NewAccessCode(v), nil
	}

	code, found, err := Keys.Get(p.Serial)

	switch {
	case found && code != "":
		return bambu.NewAccessCode(code), nil
	case err != nil:
		return bambu.AccessCode{}, fmt.Errorf("%w: set %s; keychain: %w", ErrNoAccessCode, env, err)
	default:
		return bambu.AccessCode{}, fmt.Errorf("%w for %q: store it in the keychain or set %s", ErrNoAccessCode, p.Name, env)
	}
}
