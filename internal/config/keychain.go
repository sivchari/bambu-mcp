package config

import (
	"fmt"

	"github.com/sivchari/bambu"
)

// KeychainService is the service under which the keychain holds the access
// codes; the account is the serial number of the printer.
const KeychainService = "bambu-mcp"

// Keychain keeps one secret for each account.
type Keychain interface {
	// Get returns the secret of account. found is false when there is none,
	// and err says why the keychain could not be asked.
	Get(account string) (secret string, found bool, err error)
	Set(account, secret string) error
	// Delete removes the secret of account. That there is none is no error.
	Delete(account string) error
}

// Keys holds the access codes: the keychain of the operating system, unless a
// test replaced it.
var Keys = systemKeychain

// StoredAccessCode returns the access code that the keychain holds for the
// serial number, without the fallback of AccessCode; found is false when there
// is none.
func StoredAccessCode(serial string) (code bambu.AccessCode, found bool, err error) {
	secret, found, err := Keys.Get(serial)
	if err != nil {
		return bambu.AccessCode{}, false, fmt.Errorf("config: read the keychain: %w", err)
	}

	return bambu.NewAccessCode(secret), found, nil
}

// SetAccessCode stores the access code of the printer with this serial number in
// the OS keychain.
func SetAccessCode(serial string, code bambu.AccessCode) error {
	if code.IsZero() {
		return fmt.Errorf("%w: empty", ErrNoAccessCode)
	}

	if err := Keys.Set(serial, code.Reveal()); err != nil {
		return fmt.Errorf("config: store access code: %w", err)
	}

	return nil
}

// DeleteAccessCode removes the stored access code. A missing entry is not an error.
func DeleteAccessCode(serial string) error {
	if err := Keys.Delete(serial); err != nil {
		return fmt.Errorf("config: delete access code: %w", err)
	}

	return nil
}
