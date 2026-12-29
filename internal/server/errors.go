package server

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/camera"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/studio"
)

const developerModeHelp = "Developer Mode is off. To let this server control the printer, the user has to turn on LAN Only mode " +
	"and then Developer Mode in the printer's network settings. Turning it on disconnects the printer from the Bambu cloud " +
	"and from Bambu Handy. Without it, hand files over with open_in_bambu_studio"

// unknownOutcome ends the message about a change that got no answer.
const unknownOutcome = ". It may or may not have been carried out. Ask the user to look at the printer and " +
	"do not retry automatically"

// explained is an error with a message a model can act on; the cause stays
// testable with errors.Is.
type explained struct {
	message string
	cause   error
}

func (e *explained) Error() string { return e.message }

func (e *explained) Unwrap() error { return e.cause }

// explain rewrites an error of the lower packages into what to do about it. p is
// the printer concerned, or zero.
func (c *core) explain(p config.Printer, err error) error {
	var (
		command *bambu.CommandError
		file    *fs.PathError
		known   *explained
	)

	if err == nil || errors.As(err, &known) {
		return err
	}

	name := p.Name
	if name == "" {
		name = "the printer"
	}

	message := ""

	switch {
	// The two commands of the library that only ask, by their exact names:
	// every other name counts as a change.
	case errors.Is(err, bambu.ErrNoReply) && errors.As(err, &command) &&
		(command.Command == "extrusion_cali_get" || command.Command == "get_auto_nozzle_mapping"):
		message = fmt.Sprintf("%s did not answer the %s query. It only asks, so nothing was changed and it can be "+
			"tried again (details: %v)", name, command.Command, err)
	case errors.Is(err, bambu.ErrNoReply) && errors.As(err, &command):
		// Why no answer came, such as a lost connection or Developer Mode being
		// off, is in the library's words only.
		message = fmt.Sprintf("outcome unknown: %s did not answer the %s command%s (details: %v)",
			name, command.Command, unknownOutcome, err)
	// Of the file operations only the changes fail with ErrNoReply.
	case errors.Is(err, bambu.ErrNoReply) && errors.As(err, &file):
		message = fmt.Sprintf("outcome unknown: %s did not say what came of the request to %s %s%s",
			name, file.Op, quotedPath(file.Path), unknownOutcome)
	// What gets no reply, such as closing an error dialog. It comes before the
	// case of an unreachable printer, which says that nothing was done.
	case errors.Is(err, bambu.ErrNoReply) && errors.Is(err, bambu.ErrUnreachable):
		message = fmt.Sprintf("outcome unknown: the connection to %s was lost while a request was sent to it%s (details: %v)",
			name, unknownOutcome, err)
	case errors.Is(err, bambu.ErrDeveloperModeOff):
		message = name + " refused the command because " + developerModeHelp
	case errors.Is(err, bambu.ErrRejected):
		message = fmt.Sprintf("%s refused the command: %v", name, err)
	case errors.Is(err, bambu.ErrAccessCode):
		message = fmt.Sprintf("wrong access code for %s: ask the user to run \"bambu-mcp setup\" in a terminal with the LAN "+
			"access code that the printer's screen shows; it changes when LAN Only mode is switched", name)
	case errors.Is(err, config.ErrNoAccessCode):
		message = fmt.Sprintf("%v. Ask the user to run \"bambu-mcp setup\" in a terminal", err)
	case errors.Is(err, bambu.ErrCertificate):
		message = certificateProblem(p, err)
	case errors.Is(err, bambu.ErrUnreachable):
		message = fmt.Sprintf("%s is unreachable at %s. Check that it is switched on and on this network, and that the host "+
			"is current (list_printers with discover finds it): %v", name, p.Host, err)
	case errors.Is(err, bambu.ErrNoReply):
		message = fmt.Sprintf("%s connected but sent no status in time; try again in a moment", name)
	case errors.Is(err, camera.ErrFFmpegMissing):
		message = "the camera of this printer needs ffmpeg, which was not found. The user has to install ffmpeg or name it with --ffmpeg"
	case errors.Is(err, camera.ErrRefused):
		message = fmt.Sprintf("the camera of %s hung up: the access code is wrong or the camera is disabled on the printer", name)
	case errors.Is(err, camera.ErrNoPicture):
		message = fmt.Sprintf("%s sent no usable picture. On H2 and P2 printers check that LAN Mode Liveview is enabled: %v", name, err)
	case errors.Is(err, studio.ErrNotFound):
		message = "Bambu Studio was not found. The user has to install it or name it with --studio"
	default:
		return err
	}

	return &explained{message: message, cause: err}
}

// certificateProblem says why the certificate of the device at p's address was
// not accepted. It repeats nothing of err, whose names come from that device.
func certificateProblem(p config.Printer, err error) string {
	var (
		unknown x509.UnknownAuthorityError
		invalid x509.CertificateInvalidError
	)

	switch {
	case errors.As(err, &unknown):
		return fmt.Sprintf("certificate not verified: the certificate of the device at %s names serial %s, but it could not "+
			"be traced to a trusted authority, so nothing was sent to it. Some ports need the printer's MQTT port (8883) "+
			"for that, which may have been unreachable or busy: try again in a moment. If it keeps failing, tell the user",
			p.Host, p.Serial)
	case errors.As(err, &invalid):
		return fmt.Sprintf("certificate not valid: the certificate of the device at %s names serial %s, but it is expired "+
			"or otherwise unusable, so nothing was sent to it. The user should check the date and time of this computer",
			p.Host, p.Serial)
	default:
		return fmt.Sprintf("certificate mismatch: the device at %s did not prove to be the printer with serial %s, "+
			"so nothing was sent to it. Check the host and serial in the printers file", p.Host, p.Serial)
	}
}
