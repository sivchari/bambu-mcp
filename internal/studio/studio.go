// Package studio drives an installed Bambu Studio: it finds the program, reads
// its presets and error texts, slices models with its command line and opens
// files in its window.
//
// The error texts and recovery actions that [FetchErrors] downloads can be read
// without the program, see [NewErrorData].
//
// Bambu Studio's data folder, which holds the user's presets and login, is only
// ever read: the command line runs with a temporary data folder of its own.
package studio

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	appconfig "github.com/sivchari/bambu-mcp/internal/config"
)

const defaultTimeout = 15 * time.Minute

type options struct {
	path      string
	dataDir   string
	resources string
	errorDir  string
	timeout   time.Duration
}

// Option configures New.
type Option func(*options)

// WithPath sets where Bambu Studio is: its executable, its folder or, on macOS,
// the application bundle. Without it, the usual places are searched.
func WithPath(path string) Option { return func(o *options) { o.path = path } }

// WithDataDir sets Bambu Studio's data folder, which holds user presets and
// downloaded error texts.
func WithDataDir(dir string) Option { return func(o *options) { o.dataDir = dir } }

// WithResourcesDir sets the folder that holds the presets shipped with Bambu Studio.
func WithResourcesDir(dir string) Option { return func(o *options) { o.resources = dir } }

// WithErrorDir adds a folder of downloaded error data, as [FetchErrors] fills
// it, to the copies that Bambu Studio has. The newest text for a code wins.
func WithErrorDir(dir string) Option { return func(o *options) { o.errorDir = dir } }

// WithTimeout limits how long one slice may take.
func WithTimeout(d time.Duration) Option { return func(o *options) { o.timeout = d } }

// Studio is an installed Bambu Studio. It is safe for concurrent use.
type Studio struct {
	// ErrorData reads the copies of the error data that Bambu Studio has, and
	// the downloaded one of [WithErrorDir].
	*ErrorData

	install Install
	timeout time.Duration
}

// New finds Bambu Studio and returns it, or ErrNotFound.
func New(opts ...Option) (*Studio, error) {
	o := options{timeout: defaultTimeout}
	for _, opt := range opts {
		opt(&o)
	}
	install, err := locate(o.path)
	if err != nil {
		return nil, err
	}
	if o.dataDir != "" {
		install.DataDir = o.dataDir
	}
	if o.resources != "" {
		install.Resources = o.resources
	}
	if o.timeout <= 0 {
		o.timeout = defaultTimeout
	}
	// The folders in which Bambu Studio keeps error data, then the downloads.
	var errorDirs []string
	if d := install.DataDir; d != "" {
		errorDirs = append(errorDirs, filepath.Join(d, "hms", "cloud"), filepath.Join(d, "hms"), filepath.Join(d, "hms", "local"))
	}
	if d := install.Resources; d != "" {
		errorDirs = append(errorDirs, filepath.Join(d, "hms"))
	}
	if o.errorDir != "" {
		errorDirs = append(errorDirs, o.errorDir)
	}
	return &Studio{
		ErrorData: &ErrorData{dirs: errorDirs},
		install:   install, timeout: o.timeout,
	}, nil
}

// Install returns where Bambu Studio and its files are.
func (s *Studio) Install() Install { return s.install }

var versionPattern = regexp.MustCompile(`BambuStudio-(\d+(?:\.\d+)+)`)

// Version returns the version Bambu Studio's command line reports, such as
// "02.09.02.65".
func (s *Studio) Version(ctx context.Context) (version string, err error) {
	// Even --help leaves a result.json behind, so it gets a directory to itself.
	dir, err := os.MkdirTemp("", "bambu-version-*")
	if err != nil {
		return "", fmt.Errorf("studio: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.install.Executable, "--datadir", dir, "--help")
	cmd.Dir = dir
	// Studio has no use for the access codes of the printers.
	cmd.Env = appconfig.EnvironWithoutCodes()
	cmd.WaitDelay = waitDelay
	out, runErr := cmd.CombinedOutput()
	if m := versionPattern.FindSubmatch(out); m != nil {
		return string(m[1]), nil
	}
	return "", fmt.Errorf("studio: no version in the output of %s: %w", s.install.Executable, errors.Join(runErr, ctx.Err(), ErrNotFound))
}
