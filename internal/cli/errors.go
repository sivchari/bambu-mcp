package cli

import (
	"context"
	"fmt"
	"slices"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/studio"
)

// updateErrors downloads Bambu's error data for the series of the configured
// printers. Nothing else does, so nothing is sent to Bambu unasked.
func (a *app) updateErrors(ctx context.Context, args []string) error {
	var configFlag, language string

	fs := a.flagSet("update-errors")
	fs.StringVar(&configFlag, "config", "", "")
	fs.StringVar(&language, "language", "en", "")

	if err := a.parseFlags(fs, args); err != nil {
		return err
	}

	path, err := a.configPath(configFlag)
	if err != nil {
		return err
	}

	file, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("%w; fix or move that file", err)
	}

	// The series is the first three characters of a serial number.
	var series []string

	for _, p := range file.Printers {
		if s := studio.Series(p.Serial); !slices.Contains(series, s) {
			series = append(series, s)
		}
	}

	if len(series) == 0 {
		return fmt.Errorf("no printers are configured in %s, so it is not known what to download; run \"bambu-mcp setup\"", path)
	}

	dir, err := a.errorDir()
	if err != nil {
		return fmt.Errorf("find the cache folder: %w", err)
	}

	a.printf("Asking e.bambulab.com for error data. Only the series and the language are sent.\n")

	failed := false

	for _, s := range series {
		got, err := a.fetchErrors(ctx, s, language, dir)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("download: %w", err)
			}

			a.warnf("Series %s: %v\n", printable(s), err)

			failed = true

			continue
		}

		a.printf("Series %s: %d texts, recovery actions for %d errors.\n", printable(s), got.Texts, got.Actions)
	}

	if failed {
		return errReported
	}

	a.printf("Saved in %s. A running server reads them without a restart.\n", dir)

	return nil
}
