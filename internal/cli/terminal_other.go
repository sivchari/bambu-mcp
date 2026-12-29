//go:build !darwin && !linux && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package cli

import (
	"errors"
	"fmt"
	"os"
)

// These systems are not released for, and the echo is not turned off on them. A
// character device still counts as a terminal, so that an access code is never
// read from one while it shows what is typed.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()

	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func hideInput(*os.File) (func() error, error) {
	return nil, fmt.Errorf("on this system: %w", errors.ErrUnsupported)
}
