package config

import "errors"

// Errors returned by this package.
var (
	ErrPrinterNotFound = errors.New("config: printer not found")
	ErrDuplicateName   = errors.New("config: printer name already used")
	ErrInvalidPrinter  = errors.New("config: invalid printer")
	ErrNoAccessCode    = errors.New("config: no access code")
)

// ErrLocked reports that another process kept the printers file to itself.
var ErrLocked = errors.New("config: the printers file is being changed by another bambu-mcp")
