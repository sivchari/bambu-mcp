package cli

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// readerFunc is a reader made of a function.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// The echo is off while the access code is typed and back afterwards, also when
// the command is interrupted.
func TestConsole_ReadSecret(t *testing.T) {
	t.Parallel()

	for name, interrupted := range map[string]bool{"typed": false, "interrupted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var events []string

			typed, end := strings.NewReader("typed\n"), t.Context().Done()
			c := console{
				in: readerFunc(func(p []byte) (int, error) {
					if len(events) == 1 {
						events = append(events, "read")
					}

					if interrupted {
						cancel()
						<-end

						return 0, io.EOF
					}

					return typed.Read(p)
				}),
				hide: func() (func() error, error) {
					events = append(events, "off")

					return func() error {
						events = append(events, "on")

						return nil
					}, nil
				},
			}

			got, err := c.ReadSecret(ctx)

			switch {
			case interrupted && !errors.Is(err, context.Canceled):
				t.Errorf("err = %v", err)
			case !interrupted && (err != nil || got != "typed"):
				t.Errorf("ReadSecret = %q, %v", got, err)
			}

			if want := []string{"off", "read", "on"}; !slices.Equal(events, want) {
				t.Errorf("events = %v, want %v", events, want)
			}
		})
	}
}
