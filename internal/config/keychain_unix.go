//go:build unix

package config

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode"
)

// The keychain is reached through the program of the system for it: security on
// macOS, and secret-tool of libsecret, which asks the Secret Service,
// elsewhere. Entries have the names and the form that
// github.com/zalando/go-keyring v0.2.8 gives them, with which earlier versions
// stored them. A secret goes to a program over its stdin only, and nothing that
// such a run wrote is repeated in an error.

// programTimeout bounds one run of a keychain program, which may be waiting for
// the user to unlock the keychain.
const programTimeout = time.Minute

var systemKeychain = func() Keychain {
	if runtime.GOOS == "darwin" {
		return security{program{path: "/usr/bin/security", timeout: programTimeout}}
	}

	return secretTool{program{path: "secret-tool", timeout: programTimeout}}
}()

// program is an external program that holds secrets.
type program struct {
	path    string
	timeout time.Duration
}

// run runs the program with input on its stdin. complaint is what it wrote to
// stderr; err repeats it only when there was no input.
func (p program) run(input string, args ...string) (stdout []byte, complaint string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()

	var out, errOut bytes.Buffer

	cmd := exec.CommandContext(ctx, p.path, args...)
	cmd.Env = EnvironWithoutCodes()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), &out, &errOut
	// A process that the program started may keep the pipes open.
	cmd.WaitDelay = time.Second

	err = cmd.Run()
	complaint = strings.TrimSpace(errOut.String())

	switch {
	case err == nil:
	case ctx.Err() != nil:
		err = fmt.Errorf("%s did not answer within %s: %w", p.path, p.timeout, ctx.Err())
	case input == "" && complaint != "":
		err = fmt.Errorf("%s: %w: %s", p.path, err, complaint)
	default:
		err = fmt.Errorf("%s: %w", p.path, err)
	}

	return out.Bytes(), complaint, err
}

// security is the macOS keychain.
type security struct{ program }

const (
	// The prefixes of a stored secret that say how it is encoded.
	base64Prefix = "go-keyring-base64:"
	hexPrefix    = "go-keyring-encoded:"

	// missingItem is part of what security says when there is no entry.
	missingItem = "could not be found"
	// maxCommand is the longest line security reads; it would take the rest
	// of a longer one for another command.
	maxCommand = 4096
)

func (s security) Get(account string) (string, bool, error) {
	out, complaint, err := s.run("", "find-generic-password", "-s", KeychainService, "-wa", account)
	if err != nil {
		if strings.Contains(complaint, missingItem) {
			return "", false, nil
		}

		return "", false, err
	}

	stored := strings.TrimSpace(string(out))
	decode := func(s string) ([]byte, error) { return []byte(s), nil }

	if rest, ok := strings.CutPrefix(stored, base64Prefix); ok {
		stored, decode = rest, base64.StdEncoding.DecodeString
	} else if rest, ok := strings.CutPrefix(stored, hexPrefix); ok {
		stored, decode = rest, hex.DecodeString
	}

	secret, err := decode(stored)
	if err != nil {
		// The error of the decoder can quote the secret.
		return "", false, errors.New("the keychain entry is damaged")
	}

	return string(secret), true, nil
}

func (s security) Set(account, secret string) error {
	// The command goes over stdin, so that the secret is never an argument.
	// security splits the line as a shell does, so a name it would take apart
	// is refused.
	if account == "" || strings.ContainsFunc(account, func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
	}) {
		return fmt.Errorf("%q cannot name a keychain entry", account)
	}

	command := fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s%s\n",
		KeychainService, account, base64Prefix, base64.StdEncoding.EncodeToString([]byte(secret)))
	if len(command) > maxCommand {
		return errors.New("the secret is too long for the keychain")
	}

	_, _, err := s.run(command, "-i")

	return err
}

func (s security) Delete(account string) error {
	_, complaint, err := s.run("", "delete-generic-password", "-s", KeychainService, "-a", account)
	if err != nil && !strings.Contains(complaint, missingItem) {
		return err
	}

	return nil
}

// secretTool is the Secret Service of Linux and the BSDs.
type secretTool struct{ program }

func (s secretTool) run(input string, args ...string) (stdout []byte, complaint string, err error) {
	stdout, complaint, err = s.program.run(input, args...)
	if errors.Is(err, exec.ErrNotFound) {
		err = fmt.Errorf("%w; install the secret-tool command of libsecret "+
			"(package libsecret-tools on Debian and Ubuntu, libsecret elsewhere)", err)
	}

	return stdout, complaint, err
}

func (s secretTool) Get(account string) (string, bool, error) {
	out, complaint, err := s.run("", "lookup", "username", account, "service", KeychainService)
	// Without an entry, secret-tool exits with 1 and says nothing.
	exit, exited := errors.AsType[*exec.ExitError](err)

	switch {
	case err == nil:
		return strings.TrimSuffix(string(out), "\n"), true, nil
	case exited && exit.ExitCode() == 1 && complaint == "":
		return "", false, nil
	default:
		return "", false, err
	}
}

func (s secretTool) Set(account, secret string) error {
	_, _, err := s.run(secret, "store", fmt.Sprintf("--label=Password for '%s' on '%s'", account, KeychainService),
		"username", account, "service", KeychainService)

	return err
}

func (s secretTool) Delete(account string) error {
	_, complaint, err := s.run("", "clear", "username", account, "service", KeychainService)
	// As in Get, a silent exit with 1 means that there is no entry.
	exit, exited := errors.AsType[*exec.ExitError](err)
	if err != nil && (!exited || exit.ExitCode() != 1 || complaint != "") {
		return err
	}

	return nil
}
