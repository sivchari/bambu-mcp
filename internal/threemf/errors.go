package threemf

import "errors"

// Errors returned by this package.
var (
	ErrInvalid     = errors.New("threemf: not a valid 3MF file")
	ErrUnsafePath  = errors.New("threemf: unsafe path in archive")
	ErrTooLarge    = errors.New("threemf: file exceeds size limits")
	ErrNoThumbnail = errors.New("threemf: plate has no thumbnail")
)
