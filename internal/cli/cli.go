// Package cli is the command line of bambu-mcp: it starts the MCP server and
// manages the configured printers.
package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/discovery"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/server"
	"github.com/sivchari/bambu-mcp/internal/studio"
)

const (
	exitOK          = 0
	exitFailure     = 1
	exitUsage       = 2
	exitInterrupted = 130
)

// downloadTimeout bounds the download of one series' error data.
const downloadTimeout = 2 * time.Minute

const configEnv = "BAMBU_MCP_CONFIG"

// ServeFunc runs the MCP server on stdin and stdout until the client leaves or
// ctx ends.
type ServeFunc func(context.Context, server.Options) error

// Params is what the process hands to Run.
type Params struct {
	// Args is the command line without the program name.
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// Terminal is nil when stdin is not a terminal.
	Terminal Terminal
	Version  string
	Serve    ServeFunc
}

// Run executes one command line and returns the exit code of the process.
func Run(ctx context.Context, p Params) int { return newApp(p).run(ctx) }

// app is a command line run with everything it touches outside the process.
type app struct {
	Params

	saveFile func(*config.File, string) error
	discover func(context.Context) ([]discovery.Announcement, []error, error)
	// printer adjusts how a printer is reached.
	printer       func(*bambu.Printer)
	studioVersion func(ctx context.Context, path string) (executable, version string, err error)
	lookPath      func(string) (string, error)
	// errorDir is where downloaded error data goes, and fetchErrors downloads it.
	errorDir    func() (string, error)
	fetchErrors func(ctx context.Context, series, language, dir string) (studio.Fetched, error)
}

func newApp(p Params) *app {
	return &app{
		Params:        p,
		saveFile:      (*config.File).Save,
		discover:      listen,
		printer:       func(*bambu.Printer) {},
		studioVersion: studioVersion,
		lookPath:      exec.LookPath,
		errorDir:      studio.DefaultErrorDir,
		fetchErrors: func(ctx context.Context, series, language, dir string) (studio.Fetched, error) {
			ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
			defer cancel()

			return studio.FetchErrors(ctx, http.DefaultClient, series, language, dir)
		},
	}
}

// listen collects the announcements on the LAN until ctx's deadline. The second
// result is why some ports could not be opened.
func listen(ctx context.Context) ([]discovery.Announcement, []error, error) {
	l, err := discovery.Listen(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listen: %w", err)
	}

	found, err := l.Collect(ctx)

	return found, l.Unavailable(), errors.Join(err, l.Close())
}

func studioVersion(ctx context.Context, path string) (string, string, error) {
	s, err := studio.New(studio.WithPath(path))
	if err != nil {
		return "", "", fmt.Errorf("find Bambu Studio: %w", err)
	}

	version, err := s.Version(ctx)
	if err != nil {
		return s.Install().Executable, "", fmt.Errorf("ask Bambu Studio for its version: %w", err)
	}

	return s.Install().Executable, version, nil
}

// errReported is the failure of a command that already said what went wrong.
var errReported = errors.New("cli: failed")

// usageError is a command line that cannot be understood.
type usageError string

func (e usageError) Error() string { return string(e) }

func usagef(format string, args ...any) error { return usageError(fmt.Sprintf(format, args...)) }

// errUnknownCommand names the commands there are and not what was typed, which
// may be an access code pasted in the wrong place.
const errUnknownCommand usageError = "unknown command; the commands are serve, setup, printers, remove, check, update-errors, version, help"

func (a *app) run(ctx context.Context) int {
	name, args := "serve", a.Args

	if len(args) > 0 {
		switch first := args[0]; {
		case first == "-h" || first == "-help" || first == "--help":
			name, args = "help", args[1:]
		case first == "-version" || first == "--version":
			name, args = "version", args[1:]
		case !strings.HasPrefix(first, "-"):
			name, args = first, args[1:]
		}
	}

	commands := map[string]func(context.Context, []string) error{
		"serve":         a.serve,
		"setup":         a.setup,
		"printers":      a.printers,
		"remove":        a.remove,
		"check":         a.diagnose,
		"update-errors": a.updateErrors,
		"version":       a.version,
		"help":          a.help,
	}

	command, ok := commands[name]
	if !ok {
		return a.exit(ctx, errUnknownCommand)
	}

	return a.exit(ctx, command(ctx, args))
}

// exit reports err and returns the exit code that belongs to it.
func (a *app) exit(ctx context.Context, err error) int {
	var usage usageError

	switch {
	case err == nil || errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.Is(err, errReported):
		return exitFailure
	case ctx.Err() != nil && errors.Is(err, context.Canceled):
		a.warnf("\nbambu-mcp: interrupted\n")

		return exitInterrupted
	case errors.As(err, &usage):
		a.warnf("bambu-mcp: %v\nRun \"bambu-mcp help\" for usage.\n", err)

		return exitUsage
	default:
		a.warnf("bambu-mcp: %v\n", err)

		return exitFailure
	}
}

// printf writes to stdout. A failed write has nowhere to be reported.
func (a *app) printf(format string, args ...any) { _, _ = fmt.Fprintf(a.Stdout, format, args...) }

// warnf writes to stderr.
func (a *app) warnf(format string, args ...any) { _, _ = fmt.Fprintf(a.Stderr, format, args...) }

func (a *app) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	return fs
}

// parse reads the flags of a command, which may stand before or after the other
// arguments, and returns those other arguments.
func (a *app) parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string

	for {
		err := fs.Parse(args)

		switch {
		case errors.Is(err, flag.ErrHelp):
			a.warnf("%s", usageText(fs.Name()))

			return nil, flag.ErrHelp
		case err != nil && fs.Name() == "setup":
			// The message would quote the argument, which may be an access code.
			return nil, usagef("setup: unknown or malformed flag; the access code is never given as a flag")
		case err != nil:
			return nil, usagef("%s: %v", fs.Name(), err)
		case fs.NArg() == 0:
			return positional, nil
		}

		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// parseFlags is parse for the commands that take flags only.
func (a *app) parseFlags(fs *flag.FlagSet, args []string) error {
	positional, err := a.parse(fs, args)
	if err != nil {
		return err
	}

	if len(positional) > 0 {
		// Not repeated, in case it is an access code.
		return usagef("%s: unexpected argument", fs.Name())
	}

	return nil
}

// configPath returns the printers file named by the flag, the environment or
// the default.
func (a *app) configPath(fromFlag string) (string, error) {
	if path := cmp.Or(fromFlag, a.Getenv(configEnv)); path != "" {
		return path, nil
	}

	path, err := config.DefaultPath()
	if err != nil {
		return "", fmt.Errorf("%w; name the printers file with --config", err)
	}

	return path, nil
}

// parseServer reads the flags that say where things are, together with those
// that the command has set on fs.
func (a *app) parseServer(fs *flag.FlagSet, args []string, o *server.Options) error {
	fs.StringVar(&o.ConfigPath, "config", "", "")
	fs.StringVar(&o.StudioPath, "studio", "", "")
	fs.StringVar(&o.FFmpegPath, "ffmpeg", "", "")

	if err := a.parseFlags(fs, args); err != nil {
		return err
	}

	path, err := a.configPath(o.ConfigPath)
	o.ConfigPath = path

	return err
}

func (a *app) serve(ctx context.Context, args []string) error {
	var o server.Options

	fs := a.flagSet("serve")
	fs.BoolVar(&o.AllowControl, "allow-control", false, "")
	fs.BoolVar(&o.AllowPrint, "allow-print", false, "")
	fs.BoolVar(&o.RequireDialog, "require-dialog", false, "")
	fs.BoolVar(&o.AllowUntried, "allow-untried", false, "")

	if err := a.parseServer(fs, args, &o); err != nil {
		return err
	}

	// A switch that changes nothing is a mistake that nothing else would show.
	switch {
	case o.AllowUntried && !o.AllowPrint:
		return usagef("serve: --allow-untried does nothing without --allow-print")
	case o.RequireDialog && !o.AllowControl && !o.AllowPrint:
		return usagef("serve: --require-dialog does nothing without --allow-control")
	}

	if len(a.Args) == 0 && a.Terminal != nil {
		a.warnf("bambu-mcp is an MCP server: an MCP client starts it and talks to it over stdin and stdout.\n" +
			"To add a printer run \"bambu-mcp setup\"; \"bambu-mcp help\" lists the commands. Ctrl-C stops.\n")
	}

	o.Version, o.Logger = a.Version, slog.New(slog.NewTextHandler(a.Stderr, nil))

	err := a.Serve(ctx, o)
	// Being told to stop is not a failure.
	if err == nil || (ctx.Err() != nil && errors.Is(err, context.Canceled)) {
		return nil
	}

	// Not wrapped with %w: a failure during shutdown is still a failure.
	a.warnf("bambu-mcp: server: %v\n", err)

	return errReported
}

func (a *app) version(_ context.Context, args []string) error {
	if err := a.parseFlags(a.flagSet("version"), args); err != nil {
		return err
	}

	a.printf("bambu-mcp %s\n", a.Version)

	return nil
}

func (a *app) help(_ context.Context, args []string) error {
	topic := ""

	switch len(args) {
	case 0:
	case 1:
		topic = args[0]
	default:
		return usagef("help: one command at a time")
	}

	text := usageText(topic)
	if text == "" {
		return errUnknownCommand
	}

	a.printf("%s", text)

	return nil
}
