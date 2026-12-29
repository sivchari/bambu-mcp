package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	// lockTimeout is how long Lock waits for another process.
	lockTimeout = 30 * time.Second
	// lockRetry is the pause between two attempts.
	lockRetry = 20 * time.Millisecond
)

// Lock reserves the printers file at path for one load, change and save, so that
// two processes do not lose each other's changes. It waits until ctx ends, at
// most 30 seconds, and then fails with ErrLocked. unlock gives the file back.
//
// The lock is one of the operating system on the file path + ".lock", which
// stays there. The system releases it when its holder ends, so a process that
// died leaves nothing to clean up. Readers need no lock: Save replaces the file
// in one step.
func Lock(ctx context.Context, path string) (unlock func() error, err error) {
	ctx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("config: create directory: %w", err)
	}

	f, err := os.OpenFile(filepath.Clean(path+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("config: open the lock file: %w", err)
	}

	for {
		locked, err := tryLock(f)

		switch {
		case err != nil:
			return nil, errors.Join(fmt.Errorf("config: lock the printers file: %w", err), f.Close())
		case locked:
			// Closing the file releases the lock.
			return f.Close, nil
		}

		select {
		case <-ctx.Done():
			return nil, errors.Join(fmt.Errorf("%w: %w", ErrLocked, ctx.Err()), f.Close())
		case <-time.After(lockRetry):
		}
	}
}
