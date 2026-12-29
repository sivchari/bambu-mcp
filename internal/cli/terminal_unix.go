//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package cli

import (
	"os"
	"syscall"
	"unsafe"
)

// termios reads or writes, as request says, the settings of the terminal behind f.
func termios(f *os.File, request uintptr, settings *syscall.Termios) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(unsafe.Pointer(settings)))
	if errno != 0 {
		return os.NewSyscallError("ioctl", errno)
	}

	return nil
}

func isTerminal(f *os.File) bool { return termios(f, getTermios, &syscall.Termios{}) == nil }

// hideInput turns the echo of the terminal off and returns what puts the
// terminal back as it was. Lines are still edited, and Ctrl-C still interrupts.
func hideInput(f *os.File) (show func() error, err error) {
	var old syscall.Termios
	if err := termios(f, getTermios, &old); err != nil {
		return nil, err
	}

	hidden := old
	hidden.Lflag &^= syscall.ECHO
	hidden.Lflag |= syscall.ICANON | syscall.ISIG
	hidden.Iflag |= syscall.ICRNL

	if err := termios(f, setTermios, &hidden); err != nil {
		return nil, err
	}

	return func() error { return termios(f, setTermios, &old) }, nil
}
