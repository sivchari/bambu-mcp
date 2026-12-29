package cli

import (
	"fmt"
	"os"
	"syscall"
)

// Modes of a console's input, of wincon.h.
const (
	enableProcessedInput = 0x1
	enableLineInput      = 0x2
	enableEchoInput      = 0x4
)

// kernel32 is a library that Windows loads from its own folder only.
var setConsoleMode = syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")

func isTerminal(f *os.File) bool {
	var mode uint32

	return syscall.GetConsoleMode(syscall.Handle(f.Fd()), &mode) == nil
}

// hideInput turns the echo of the console off and returns what puts the console
// back as it was. Lines are still edited, and Ctrl-C still interrupts.
func hideInput(f *os.File) (show func() error, err error) {
	var old uint32
	if err := syscall.GetConsoleMode(syscall.Handle(f.Fd()), &old); err != nil {
		return nil, fmt.Errorf("read the console mode: %w", err)
	}

	set := func(mode uint32) error {
		if ok, _, err := setConsoleMode.Call(f.Fd(), uintptr(mode)); ok == 0 {
			return fmt.Errorf("set the console mode: %w", err)
		}

		return nil
	}

	if err := set(old&^enableEchoInput | enableLineInput | enableProcessedInput); err != nil {
		return nil, err
	}

	return func() error { return set(old) }, nil
}
