//go:build !darwin && !linux && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package config

import "os"

// tryLock does not lock: these systems are not released for.
func tryLock(*os.File) (bool, error) { return true, nil }
