package config

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// The flags of LockFileEx and its answer for a lock that is held, of the
// Windows headers.
const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2
	errLockViolation        = syscall.Errno(33)
)

// kernel32 is a library that Windows loads from its own folder only.
var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

// tryLock takes the exclusive lock of f unless another holder has it.
func tryLock(f *os.File) (bool, error) {
	ok, _, err := lockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0,
		uintptr(unsafe.Pointer(&syscall.Overlapped{})))

	switch {
	case ok != 0:
		return true, nil
	case errors.Is(err, errLockViolation) || errors.Is(err, syscall.ERROR_IO_PENDING):
		return false, nil
	default:
		return false, err
	}
}
