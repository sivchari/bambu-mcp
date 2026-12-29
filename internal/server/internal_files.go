package server

// Reading the storage built into a printer, which needs no USB stick.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/files"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// The values of the storage argument.
const (
	storageExternal = "external"
	storageInternal = "internal"
)

var storageChoices = []string{storageExternal, storageInternal}

// emmc runs use with a session to the internal storage of the printer. use must
// be safe to repeat.
func (c *core) emmc(
	ctx context.Context, p config.Printer, storage bambu.InternalStorage, use func(*files.InternalClient) error,
) error {
	// Sessions are kept for a while, because some printers restart their network
	// service after several of them within a minute.
	err := c.internal.do(ctx, served{entry: p, storage: storage}, func(ctx context.Context) (*files.InternalClient, error) {
		code, err := c.accessCode(p)
		if err != nil {
			return nil, err
		}

		c.log.Debug("connecting to the internal storage", "printer", p.Name)

		return files.DialInternal(ctx, c.device(p, code), storage)
	}, use)

	// The failures particular to the internal storage have words of their own.
	switch {
	case errors.Is(err, files.ErrStorageUnavailable):
		err = &explained{message: fmt.Sprintf("%s says that its internal storage is unavailable: %v",
			p.Name, cause(err)), cause: err}
	case errors.Is(err, bambu.ErrUnsupported):
		err = &explained{message: fmt.Sprintf("%s does not let this be read from its internal storage: %v",
			p.Name, cause(err)), cause: err}
	case errors.Is(err, bambu.ErrRejected):
		err = &explained{message: fmt.Sprintf("%s refused the request for its internal storage: %v",
			p.Name, cause(err)), cause: err}
	case errors.Is(err, files.ErrProtocol):
		err = &explained{message: fmt.Sprintf("%s answered the request for its internal storage in a way this "+
			"server cannot read: %v", p.Name, cause(err)), cause: err}
	}

	return c.explain(p, err)
}

// internalStorageOf returns what the printer offers of its internal storage, or
// why nothing of it can be read.
func (c *core) internalStorageOf(ctx context.Context, p config.Printer) (bambu.InternalStorage, error) {
	none := bambu.InternalStorage{}

	if model := p.BambuModel(); model.Camera == bambu.CameraJPEG {
		return none, fmt.Errorf("%s is %s, whose internal storage cannot be read over the network. "+
			"Only the storage %q, its SD card, can be read", p.Name, model.Name, storageExternal)
	}

	_, status, err := c.fresh(ctx, p)
	if err != nil {
		return none, err
	}

	if len(status.InternalStorage.Kinds()) > 0 {
		return status.InternalStorage, nil
	}

	if !status.Complete {
		return none, fmt.Errorf("%s has not sent its whole status yet, so it is not known whether its internal storage "+
			"can be read: try again shortly", p.Name)
	}

	return none, fmt.Errorf("%s does not offer its internal storage over the network. "+
		"Only the storage %q, the USB stick or SD card, can be read", p.Name, storageExternal)
}

// listInternal fills out with the files of the internal storage, newest first.
func (c *core) listInternal(
	ctx context.Context, p config.Printer, in listFilesInput, limit int, out *listFilesOutput,
) error {
	if in.Directory != "" {
		return errors.New("the internal storage has no directories: leave printer_directory out, and use kind to choose what to list")
	}

	storage, err := c.internalStorageOf(ctx, p)
	if err != nil {
		return err
	}

	kinds := storage.Kinds()

	if in.Kind != "" {
		kind := bambu.FileKind(in.Kind)
		if !slices.Contains(kinds, kind) {
			return fmt.Errorf("%s does not offer the %s files of its internal storage", p.Name, clean(in.Kind))
		}

		kinds = []bambu.FileKind{kind}
	}

	var all []files.Info

	err = c.emmc(ctx, p, storage, func(client *files.InternalClient) error {
		all = all[:0]

		for _, kind := range kinds {
			listed, err := client.List(ctx, kind)
			if err != nil {
				return fmt.Errorf("listing the internal %s files: %w", kind, err)
			}

			all = append(all, listed...)
		}

		return nil
	})
	if err != nil {
		return err
	}

	slices.SortStableFunc(all, func(a, b files.Info) int {
		return cmp.Or(b.ModTime.Compare(a.ModTime), cmp.Compare(a.Path, b.Path))
	})

	for _, kind := range kinds {
		out.Kinds = append(out.Kinds, string(kind))
	}

	out.Truncated = len(all) > limit

	for _, f := range all[:min(len(all), limit)] {
		entry := fileEntry{Path: clean(f.Path), Size: f.Size, IsDir: f.IsDir}
		// This is an instant on every model, unlike a time listed over FTPS
		// (see shownModTime), and its UTC clock would show it off by the zone
		// of the user.
		if modified := f.ModTime; !modified.IsZero() {
			entry.Modified = modified.In(c.hooks.zone).Format(timeLayout)
		}

		out.Entries = append(out.Entries, entry)
	}

	return nil
}

// downloadInternal writes a file of the internal storage to target.
func (c *core) downloadInternal(
	ctx context.Context, p config.Printer, remote, target string,
) (string, int64, error) {
	storage, err := c.internalStorageOf(ctx, p)
	if err != nil {
		return "", 0, err
	}

	return save(target, func(tmp *os.File) (size int64, err error) {
		err = c.emmc(ctx, p, storage, func(client *files.InternalClient) error {
			// A repeated attempt starts over.
			if err := tmp.Truncate(0); err != nil {
				return fmt.Errorf("writing %s: %w", quotedPath(target), err)
			}

			if _, err := tmp.Seek(0, 0); err != nil {
				return fmt.Errorf("writing %s: %w", quotedPath(target), err)
			}

			size, _, err = fetch(ctx, client, remote, tmp)

			return err
		})

		return size, err
	})
}
