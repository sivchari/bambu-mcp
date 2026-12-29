// Package configtest provides a keychain in memory, so that no test reaches the
// keychain of the machine it runs on.
package configtest

import "sync"

// Keychain is a config.Keychain in memory, safe for concurrent use. The zero
// value is empty; set an error field before use to make it fail.
type Keychain struct {
	// Err fails every call, SetErr and DeleteErr only theirs.
	Err, SetErr, DeleteErr error

	mu      sync.Mutex
	secrets map[string]string
}

// Get returns the secret of account.
func (k *Keychain) Get(account string) (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	if k.Err != nil {
		return "", false, k.Err
	}

	secret, found := k.secrets[account]

	return secret, found, nil
}

// Set stores the secret of account.
func (k *Keychain) Set(account, secret string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	for _, err := range []error{k.Err, k.SetErr} {
		if err != nil {
			return err
		}
	}

	if k.secrets == nil {
		k.secrets = map[string]string{}
	}

	k.secrets[account] = secret

	return nil
}

// Delete removes the secret of account.
func (k *Keychain) Delete(account string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	for _, err := range []error{k.Err, k.DeleteErr} {
		if err != nil {
			return err
		}
	}

	delete(k.secrets, account)

	return nil
}
