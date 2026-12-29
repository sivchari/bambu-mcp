//go:build !unix && !windows

package config

import (
	"errors"
	"fmt"
)

var systemKeychain Keychain = noKeychain{}

// noKeychain is for systems that are not released for.
type noKeychain struct{}

var errNoKeychain = fmt.Errorf("keychain: %w", errors.ErrUnsupported)

func (noKeychain) Get(string) (string, bool, error) { return "", false, errNoKeychain }

func (noKeychain) Set(string, string) error { return errNoKeychain }

func (noKeychain) Delete(string) error { return errNoKeychain }
