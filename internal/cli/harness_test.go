package cli

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
	"github.com/sivchari/bambu/discovery"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/config/configtest"
	"github.com/sivchari/bambu-mcp/internal/server"
)

// accessCode is distinctive so that a leak can be searched for.
const accessCode = "zq7Kp2Xw"

// Serial prefixes decide the model: 22E is a P2S, 039 an A1.
const (
	serialP2S = "22E8AJ000000001"
	serialA1  = "039AJ0000000001"
)

var deskPrinter = config.Printer{Name: "desk", Host: "127.0.0.1", Serial: serialP2S}

func TestMain(m *testing.M) {
	// No test may reach the real keychain.
	config.Keys = &configtest.Keychain{}
	os.Exit(m.Run())
}

// harness runs one command with everything outside the process replaced. Tests
// that use it must not run in parallel: they replace config.Keys.
type harness struct {
	t      *testing.T
	path   string
	env    map[string]string
	stdout bytes.Buffer
	stderr bytes.Buffer
	app    *app
	keys   *configtest.Keychain
	fakes  map[string]*bambutest.Printer
	served []server.Options
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	keys := &configtest.Keychain{}
	config.Keys = keys

	h := &harness{t: t, keys: keys, path: filepath.Join(t.TempDir(), "printers.json"), fakes: map[string]*bambutest.Printer{}}
	h.env = map[string]string{"BAMBU_MCP_CONFIG": h.path}

	h.app = newApp(Params{
		Stdin:   strings.NewReader(""),
		Stdout:  &h.stdout,
		Stderr:  &h.stderr,
		Getenv:  func(key string) string { return h.env[key] },
		Version: "v1.2.3",
		Serve: func(_ context.Context, o server.Options) error {
			h.served = append(h.served, o)

			return nil
		},
	})
	h.app.discover = func(context.Context) ([]discovery.Announcement, []error, error) {
		t.Error("the LAN was searched")

		return nil, nil, errors.New("no discovery in tests")
	}
	h.app.studioVersion = func(context.Context, string) (string, string, error) {
		return "/opt/studio/bambu-studio", "02.09.02.65", nil
	}
	h.app.lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	h.app.printer = func(p *bambu.Printer) {
		if fake, ok := h.fakes[p.Serial]; ok {
			p.DialContext, p.RootCAs = fake.DialContext, fake.RootCAs()

			return
		}

		// Nothing listens on port 1.
		p.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:1")
		}
	}

	return h
}

// fake starts a printer that the commands reach under its serial number.
func (h *harness) fake(serial string, opts ...func(*bambutest.Printer)) *bambutest.Printer {
	h.t.Helper()

	p := bambutest.NewUnstartedPrinter()
	p.Serial, p.AccessCode = serial, accessCode

	for _, o := range opts {
		o(p)
	}

	p.Start()
	h.t.Cleanup(p.Close)
	h.fakes[serial] = p

	return p
}

func withAccessCode(code string) func(*bambutest.Printer) {
	return func(p *bambutest.Printer) { p.AccessCode = code }
}

func (h *harness) run(args ...string) int {
	h.t.Helper()

	h.app.Args = args

	return h.app.run(h.t.Context())
}

// terminal makes the input a terminal on which lines are typed and secret is
// entered at the hidden prompt.
func (h *harness) terminal(secret string, lines ...string) *fakeTerminal {
	term := &fakeTerminal{secret: secret}
	h.app.Terminal = term
	h.app.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")

	return term
}

func (h *harness) pipe(input string) { h.app.Stdin = strings.NewReader(input) }

// addPrinter configures a printer and stores its access code.
func (h *harness) addPrinter(p config.Printer, code string) {
	h.t.Helper()

	f := h.load()

	err := errors.Join(f.Add(p), f.Save(h.path))
	if err == nil && code != "" {
		err = config.SetAccessCode(p.Serial, bambu.NewAccessCode(code))
	}

	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) load() *config.File {
	h.t.Helper()

	f, err := config.Load(h.path)
	if err != nil {
		h.t.Fatal(err)
	}

	return f
}

func (h *harness) names() []string {
	h.t.Helper()

	var names []string
	for _, p := range h.load().Printers {
		names = append(names, p.Name)
	}

	return names
}

// wantSaved fails unless the one configured printer is want and the keychain
// holds code for it.
func (h *harness) wantSaved(want config.Printer, code string) {
	h.t.Helper()

	if f := h.load(); !slices.Equal(f.Printers, []config.Printer{want}) {
		h.t.Errorf("printers = %+v, want %+v", f.Printers, want)
	}

	if got := h.storedCode(want.Serial); got != code {
		h.t.Errorf("stored code = %q, want %q", got, code)
	}
}

// storedCode returns the access code in the keychain, empty when there is none.
func (h *harness) storedCode(serial string) string {
	h.t.Helper()

	code, _, err := h.keys.Get(serial)
	if err != nil {
		h.t.Fatal(err)
	}

	return code
}

// wantNoSecret fails when the access code shows up in any output or file.
func (h *harness) wantNoSecret() {
	h.t.Helper()

	texts := map[string]string{"stdout": h.stdout.String(), "stderr": h.stderr.String()}

	entries, err := os.ReadDir(filepath.Dir(h.path))
	if err != nil {
		h.t.Fatal(err)
	}

	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(h.path), e.Name()))
		if err != nil {
			h.t.Fatal(err)
		}

		texts[e.Name()] = string(b)
	}

	for name, text := range texts {
		if strings.Contains(text, accessCode) {
			h.t.Errorf("%s contains the access code:\n%s", name, text)
		}
	}
}

func (h *harness) wantContains(text string, want ...string) {
	h.t.Helper()

	for _, w := range want {
		if !strings.Contains(text, w) {
			h.t.Errorf("output lacks %q:\n%s", w, text)
		}
	}
}

type fakeTerminal struct {
	secret string
	reads  int
}

func (f *fakeTerminal) ReadSecret(ctx context.Context) (string, error) {
	f.reads++

	return f.secret, ctx.Err()
}

// wantReadOnly fails when the printer received anything but status requests.
func wantReadOnly(t *testing.T, p *bambutest.Printer) {
	t.Helper()

	for _, c := range p.Commands() {
		if name := c.Name(); name != "pushall" && name != "get_version" {
			t.Errorf("command %q was sent", name)
		}
	}
}
