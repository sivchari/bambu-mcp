package studio

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	appconfig "github.com/sivchari/bambu-mcp/internal/config"
)

var openable = []string{".3mf", ".stl", ".step", ".stp", ".obj", ".amf"}

// Command is a program run that opens a file in the Bambu Studio window.
type Command struct {
	Path string
	Args []string
	Wait bool // the program hands the file over and exits
}

// OpenCommand returns how Open would show file.
func (s *Studio) OpenCommand(file string) (Command, error) {
	path, err := filepath.Abs(file)
	if err != nil {
		return Command{}, fmt.Errorf("studio: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return Command{}, fmt.Errorf("studio: %w", err)
	}
	if info.IsDir() || !slices.Contains(openable, strings.ToLower(filepath.Ext(path))) {
		return Command{}, invalidf("Bambu Studio opens %s files", strings.Join(openable, ", "))
	}
	// macOS hands the file to a running Bambu Studio instead of starting another.
	if runtime.GOOS == "darwin" && s.install.AppBundle != "" {
		return Command{Path: "open", Args: []string{"-a", s.install.AppBundle, path}, Wait: true}, nil
	}
	return Command{Path: s.install.Executable, Args: []string{path}}, nil
}

// Open shows file in the Bambu Studio window. Canceling ctx does not close the
// window.
func (s *Studio) Open(ctx context.Context, file string) error {
	c, err := s.OpenCommand(file)
	if err != nil {
		return err
	}
	if c.Wait {
		cmd := exec.CommandContext(ctx, c.Path, c.Args...)
		cmd.Env = appconfig.EnvironWithoutCodes()
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("studio: open %s: %w: %s", file, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("studio: open: %w", err)
	}
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Env = appconfig.EnvironWithoutCodes()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("studio: open %s: %w", file, err)
	}
	// The window outlives this call; Wait only reaps the process when it ends.
	go func() { _ = cmd.Wait() }()
	return nil
}
