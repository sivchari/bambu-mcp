package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"text/tabwriter"

	"github.com/sivchari/bambu-mcp/internal/config"
)

func (a *app) printers(_ context.Context, args []string) error {
	var configFlag string

	fs := a.flagSet("printers")
	fs.StringVar(&configFlag, "config", "", "")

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

	if len(file.Printers) == 0 {
		a.printf("No printers are configured in %s. Run \"bambu-mcp setup\".\n", path)

		return nil
	}

	w := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tMODEL\tHOST\tSERIAL")

	for _, p := range file.Printers {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
			printable(p.Name), p.BambuModel().Name, printable(p.Host), printable(p.Serial))
	}

	if err := w.Flush(); err != nil {
		return fmt.Errorf("write the list: %w", err)
	}

	return nil
}

func (a *app) remove(ctx context.Context, args []string) error {
	var (
		configFlag string
		assumeYes  bool
	)

	fs := a.flagSet("remove")
	fs.StringVar(&configFlag, "config", "", "")
	fs.BoolVar(&assumeYes, "yes", false, "")

	names, err := a.parse(fs, args)
	if err != nil {
		return err
	}

	if len(names) != 1 {
		return usagef("remove: give the name of one printer; \"bambu-mcp printers\" lists them")
	}

	path, err := a.configPath(configFlag)
	if err != nil {
		return err
	}

	// An unknown name is refused before anything is asked. The file is not
	// locked while a person is answering.
	p, _, err := lookup(path, names[0])
	if err != nil {
		return err
	}

	if !assumeYes {
		if a.Terminal == nil {
			return errors.New("stdin is not a terminal; add --yes to remove without asking")
		}

		ok, err := a.confirm(ctx, fmt.Sprintf("Remove %q (serial %s) and its access code?", p.Name, p.Serial))
		if err != nil {
			return err
		}

		if !ok {
			return errors.New("nothing was removed")
		}
	}

	return locked(ctx, path, func() error { return a.erase(path, names[0]) })
}

func lookup(path, name string) (config.Printer, *config.File, error) {
	file, err := config.Load(path)
	if err != nil {
		return config.Printer{}, nil, fmt.Errorf("%w; fix or move that file", err)
	}

	// Get picks the only printer for an empty name, which must not remove it.
	i := slices.IndexFunc(file.Printers, func(p config.Printer) bool { return p.Name == name })
	if i < 0 {
		return config.Printer{}, nil, fmt.Errorf("%w: %q; \"bambu-mcp printers\" lists them", config.ErrPrinterNotFound, name)
	}

	return file.Printers[i], file, nil
}

// erase removes the printer, then its access code. When the second removal
// fails, the first is undone.
func (a *app) erase(path, name string) error {
	p, file, err := lookup(path, name)
	if err != nil {
		return err
	}

	original := &config.File{Printers: slices.Clone(file.Printers)}

	if err := file.Remove(name); err != nil {
		return fmt.Errorf("remove printer: %w", err)
	}

	// Another entry for the same printer still needs the code.
	shared := slices.ContainsFunc(file.Printers, func(q config.Printer) bool { return q.Serial == p.Serial })

	var (
		found      bool
		unreadable error
	)

	if !shared {
		_, found, unreadable = config.StoredAccessCode(p.Serial)
	}

	if err := a.saveFile(file, path); err != nil {
		return fmt.Errorf("nothing was removed: %w", err)
	}

	if found {
		if err := config.DeleteAccessCode(p.Serial); err != nil {
			if undo := a.saveFile(original, path); undo != nil {
				return fmt.Errorf("%q was removed from %s but its access code was not: %w; restoring the entry failed: %w",
					name, path, err, undo)
			}

			return fmt.Errorf("nothing was removed: %w", err)
		}
	}

	a.printf("Removed %q.\n", name)

	// Without a keychain there is normally no code in it, so this is no failure.
	if unreadable != nil {
		a.warnf("Warning: %v. If it holds an access code for serial %s, delete it by hand (service %q).\n",
			unreadable, p.Serial, config.KeychainService)
	}

	return nil
}
