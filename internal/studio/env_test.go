package studio_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/studio"
)

// No run of Bambu Studio gets an access code.
func TestStudio_EnvironmentHasNoAccessCodes(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	e := newEnv(t)
	part := model(t, "part.stl")
	runs := map[string]func(s *studio.Studio) error{
		"slice": func(s *studio.Studio) error {
			_, err := s.Slice(t.Context(), request(part))

			return err
		},
		"version": func(s *studio.Studio) error {
			_, err := s.Version(t.Context())

			return err
		},
		"open": func(s *studio.Studio) error { return s.Open(t.Context(), part) },
	}

	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "environment")
			t.Setenv(fakeEnvLog, log)
			t.Setenv(config.AccessCodeEnv("desk"), "0therC0de")
			t.Setenv("BAMBU_UNRELATED", "kept")

			if err := run(e.studio(t, studio.WithPath(self))); err != nil {
				t.Fatal(err)
			}

			// Open does not wait for the window.
			var env []byte
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if env, err = os.ReadFile(log); err == nil && len(env) > 0 {
					break
				}

				if time.Now().After(deadline) {
					t.Fatalf("Studio did not run: %v", err)
				}
			}

			// The environment itself is not printed: it may hold secrets of the
			// machine that runs the test.
			kept, leaked := strings.Contains(string(env), "BAMBU_UNRELATED=kept"), strings.Contains(string(env), "0therC0de")
			if !kept || leaked {
				t.Errorf("unrelated variable kept = %v, access code passed on = %v", kept, leaked)
			}
		})
	}
}
