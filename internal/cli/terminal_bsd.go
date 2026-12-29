//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package cli

import "syscall"

// The ioctl requests that read and write the settings of a terminal.
const (
	getTermios = syscall.TIOCGETA
	setTermios = syscall.TIOCSETA
)
