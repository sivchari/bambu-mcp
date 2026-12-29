package studio

import "errors"

// Errors returned by this package.
var (
	ErrNotFound          = errors.New("studio: Bambu Studio not found")
	ErrPresetNotFound    = errors.New("studio: preset not found")
	ErrInvalidPreset     = errors.New("studio: invalid preset")
	ErrIncompatible      = errors.New("studio: not compatible with the printer")
	ErrInvalidRequest    = errors.New("studio: invalid request")
	ErrInvalidSetting    = errors.New("studio: setting cannot be changed")
	ErrUnknownSetting    = errors.New("studio: unknown setting")
	ErrSettingNotApplied = errors.New("studio: Bambu Studio did not use the setting")
	ErrOutputExists      = errors.New("studio: output file exists")
	ErrSliceFailed       = errors.New("studio: slicing failed")
	ErrSTEPUnsupported   = errors.New("studio: Bambu Studio's command line cannot read STEP files; export the model as STL or 3MF, or open it in the Bambu Studio window")
	ErrNoErrorText       = errors.New("studio: no text for this error code")
	ErrNoSeries          = errors.New("studio: no error texts for this printer series")
	ErrInternalCode      = errors.New("studio: Bambu Studio marks this error code as internal")
)

// ErrNoErrorActions means that Bambu Studio lists no buttons for an error.
var ErrNoErrorActions = errors.New("studio: no actions listed for the error")

// ErrDownload means that Bambu's error service gave no usable data.
var ErrDownload = errors.New("studio: download of error data failed")
