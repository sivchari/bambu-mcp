package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// maxLine bounds one line of input.
const maxLine = 4 << 10

// Terminal is stdin when a person is typing on it.
type Terminal interface {
	// ReadSecret reads one line without showing it. When ctx ends first, the
	// terminal is restored before ReadSecret returns.
	ReadSecret(ctx context.Context) (string, error)
}

// NewTerminal returns the terminal behind f, or nil when f is not a terminal.
func NewTerminal(f *os.File) Terminal {
	if !isTerminal(f) {
		return nil
	}

	return console{in: f, hide: func() (func() error, error) { return hideInput(f) }}
}

// console is a terminal of the operating system.
type console struct {
	in io.Reader
	// hide turns the echo off and returns what turns it on again.
	hide func() (show func() error, err error)
}

// ReadSecret reads one line with the echo off.
func (c console) ReadSecret(ctx context.Context) (string, error) {
	// The echo is off before anything is read, and on again as soon as ctx
	// ends, so that a second interrupt cannot leave it off.
	show, err := c.hide()
	if err != nil {
		return "", fmt.Errorf("hide the typed input: %w", err)
	}

	line, err := readLine(ctx, c.in)

	return line, errors.Join(err, show())
}

// readLine reads the next line of r without consuming anything after it, so
// that a hidden read of the same input does not lose what follows.
func readLine(ctx context.Context, r io.Reader) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("read input: %w", err)
	}

	type result struct {
		line string
		err  error
	}

	done := make(chan result, 1)

	go func() {
		var line strings.Builder

		buf := make([]byte, 1)

		for line.Len() < maxLine {
			n, err := r.Read(buf)
			if n == 1 {
				if buf[0] == '\n' {
					break
				}

				line.WriteByte(buf[0])
			}

			// A last line may lack its newline.
			if errors.Is(err, io.EOF) && line.Len() > 0 {
				break
			}

			if err != nil {
				done <- result{err: fmt.Errorf("read input: %w", err)}

				return
			}
		}

		if line.Len() >= maxLine {
			done <- result{err: errors.New("read input: line too long")}

			return
		}

		done <- result{line: strings.TrimSpace(line.String())}
	}()

	select {
	case res := <-done:
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("read input: %w", err)
		}

		return res.line, res.err
	case <-ctx.Done():
		return "", fmt.Errorf("read input: %w", ctx.Err())
	}
}
