package config

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// The access codes are generic credentials of the Credential Manager, with the
// names and the form that github.com/zalando/go-keyring v0.2.8 gives them, with
// which earlier versions stored them.

const (
	// credTypeGeneric and credPersistLocalMachine are CRED_TYPE_GENERIC and
	// CRED_PERSIST_LOCAL_MACHINE of wincred.h.
	credTypeGeneric         = 1
	credPersistLocalMachine = 2
)

// advapi32 is a library that Windows loads from its own folder only.
var (
	advapi32   = syscall.NewLazyDLL("advapi32.dll")
	credRead   = advapi32.NewProc("CredReadW")
	credWrite  = advapi32.NewProc("CredWriteW")
	credDelete = advapi32.NewProc("CredDeleteW")
	credFree   = advapi32.NewProc("CredFree")
)

// credential is CREDENTIALW of wincred.h.
type credential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        syscall.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

var systemKeychain Keychain = credentialManager{}

type credentialManager struct{}

// target returns the name of the credential of account.
func target(account string) (*uint16, error) {
	name, err := syscall.UTF16PtrFromString(KeychainService + ":" + account)
	if err != nil {
		return nil, fmt.Errorf("name of the credential: %w", err)
	}

	return name, nil
}

func (credentialManager) Get(account string) (string, bool, error) {
	name, err := target(account)
	if err != nil {
		return "", false, err
	}

	var c *credential

	ok, _, err := credRead.Call(uintptr(unsafe.Pointer(name)), credTypeGeneric, 0, uintptr(unsafe.Pointer(&c)))
	if ok == 0 {
		if errors.Is(err, syscall.ERROR_NOT_FOUND) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("CredRead: %w", err)
	}

	// The string is a copy, so the credential can be freed.
	secret := string(unsafe.Slice(c.CredentialBlob, c.CredentialBlobSize))
	_, _, _ = credFree.Call(uintptr(unsafe.Pointer(c)))

	return secret, true, nil
}

func (credentialManager) Set(account, secret string) error {
	name, err := target(account)
	if err != nil {
		return err
	}

	user, err := syscall.UTF16PtrFromString(account)
	if err != nil {
		return fmt.Errorf("user of the credential: %w", err)
	}

	blob := []byte(secret)
	c := credential{
		Type:               credTypeGeneric,
		TargetName:         name,
		CredentialBlobSize: uint32(len(blob)),
		CredentialBlob:     unsafe.SliceData(blob),
		Persist:            credPersistLocalMachine,
		UserName:           user,
	}

	if ok, _, err := credWrite.Call(uintptr(unsafe.Pointer(&c)), 0); ok == 0 {
		return fmt.Errorf("CredWrite: %w", err)
	}

	return nil
}

func (credentialManager) Delete(account string) error {
	name, err := target(account)
	if err != nil {
		return err
	}

	ok, _, err := credDelete.Call(uintptr(unsafe.Pointer(name)), credTypeGeneric, 0)
	if ok == 0 && !errors.Is(err, syscall.ERROR_NOT_FOUND) {
		return fmt.Errorf("CredDelete: %w", err)
	}

	return nil
}
