package cli

import "syscall"

// The ioctl requests that read and write the settings of a terminal.
const (
	getTermios = syscall.TCGETS
	setTermios = syscall.TCSETS
)
