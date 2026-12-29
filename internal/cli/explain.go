package cli

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
)

const developerModeOffText = "Developer Mode is off. Status and camera work without it; it is needed only for control " +
	"(pause, temperatures, starting prints). It is switched on at the printer, under LAN Only mode, and doing so " +
	"disconnects the printer from the Bambu cloud and Bambu Handy."

// explain says what a failed connection means and what to do about it.
func explain(err error) string {
	var advice string

	switch {
	case errors.Is(err, bambu.ErrUnreachable):
		advice = "The printer cannot be reached. Check that it is switched on and awake, on the same network as " +
			"this computer, and that the address is right."
	case errors.Is(err, bambu.ErrAccessCode):
		advice = "The printer refused the access code. The code is shown on the printer's screen with the LAN Only " +
			"mode settings, and it changes when LAN Only mode is switched on or off."
	case errors.Is(err, bambu.ErrCertificate):
		advice = "The certificate does not match: either the serial number was typed wrong or the device at this " +
			"address is not that printer. The access code was not sent."
		if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
			advice = "The certificate names this serial number, but no trusted authority could be shown to have " +
				"issued it: the device at this address may not be a genuine printer, or its authority is one this " +
				"program does not know. The access code was not sent."
		}
	case errors.Is(err, bambu.ErrNoReply):
		advice = "The printer accepted the login but sent no status. Restart the printer and try again."
	default:
		return err.Error()
	}

	return fmt.Sprintf("%s (%v)", advice, err)
}

// readStatus connects, reads the status and disconnects. It sends nothing that
// changes the printer.
func (a *app) readStatus(ctx context.Context, p config.Printer, code bambu.AccessCode) (bambu.Model, bambu.Status, error) {
	device := p.Bambu(code)
	a.printer(device)

	c, err := bambu.Dial(ctx, device)
	if err != nil {
		return bambu.Model{}, bambu.Status{}, fmt.Errorf("connect: %w", err)
	}

	m, status := c.Model(), c.Status()

	if err := c.Close(); err != nil {
		return m, status, fmt.Errorf("disconnect: %w", err)
	}

	return m, status, nil
}
