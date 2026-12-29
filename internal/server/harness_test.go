package server

// The server runs against fake printers and a fake Bambu Studio, and a test
// talks to it as an MCP client does.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
	"github.com/sivchari/bambu/discovery"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/studio"
	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

const (
	p2sSerial = "22E8AJ000000001"
	h2dSerial = "09400A000000001"

	testCode = "s3cr3tZ9"
)

type j = map[string]any

func control() Options { return Options{Switches: Switches{AllowControl: true}} }

func printing() Options { return Options{Switches: Switches{AllowPrint: true}} }

// fake is a fake printer whose status a test can change.
type fake struct {
	*bambutest.Printer

	mu     sync.Mutex
	status map[string]any
	// onPushall may change the status before a full report is sent.
	onPushall func(status map[string]any)
	// reply decides the answer to other commands.
	reply bambutest.Script
	// partial has the printer answer as one that never sends its whole status.
	partial bool
}

func (f *fake) script(c bambutest.Command) ([]bambutest.Report, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if c.Name() == "pushall" {
		if f.onPushall != nil {
			f.onPushall(f.status)
		}

		if f.partial {
			return []bambutest.Report{bambutest.Push(maps.Clone(f.status))}, true
		}

		return []bambutest.Report{bambutest.Full(maps.Clone(f.status))}, true
	}

	if f.reply != nil {
		return f.reply(c)
	}

	return nil, false
}

// set changes status fields and reports the change.
func (f *fake) set(fields j) {
	f.mu.Lock()
	maps.Copy(f.status, fields)
	full := maps.Clone(f.status)
	f.mu.Unlock()

	f.Publish(bambutest.Full(full))
}

func (f *fake) setReply(s bambutest.Script) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reply = s
}

func (f *fake) setOnPushall(fn func(map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.onPushall = fn
}

// onCommand has the fake change its status when it receives a command.
func (f *fake) onCommand(name string, change func(status map[string]any)) {
	f.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
		if c.Name() == name {
			change(f.status)
		}

		return nil, false
	})
}

// sent returns the commands that act on the printer, leaving out the two that
// only read it.
func (f *fake) sent() []bambutest.Command {
	return slices.DeleteFunc(f.Commands(), func(c bambutest.Command) bool {
		return c.Name() == "pushall" || c.Name() == "get_version"
	})
}

func (f *fake) wantSent(t *testing.T, names ...string) {
	t.Helper()

	var got []string
	for _, c := range f.sent() {
		got = append(got, c.Name())
	}

	if !slices.Equal(got, names) {
		t.Errorf("commands = %v, want %v", got, names)
	}
}

// onlySent returns the body of the one command the printer received.
func (f *fake) onlySent(t *testing.T) map[string]any {
	t.Helper()

	sent := f.sent()
	if len(sent) != 1 {
		t.Fatalf("commands = %v", sent)
	}

	return sent[0].Body
}

// wantFields compares the named fields of the one command the printer received.
func (f *fake) wantFields(t *testing.T, want j) {
	t.Helper()

	body, got := f.onlySent(t), j{}
	for k := range want {
		got[k] = body[k]
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
}

// writes returns the FTP commands that change the printer's storage.
func (f *fake) writes() []string {
	return slices.DeleteFunc(f.FTPCommands(), func(c string) bool {
		return !strings.HasPrefix(c, "STOR ") && !strings.HasPrefix(c, "DELE ")
	})
}

func (f *fake) untouched(t *testing.T) {
	t.Helper()

	f.wantSent(t)

	if got := f.writes(); len(got) != 0 {
		t.Errorf("the storage was written: %v", got)
	}
}

type fakeSpec struct {
	name   string
	serial string
	status map[string]any
	opts   []func(*bambutest.Printer)
}

// desk is the printer most tests talk to, a P2S unless serial says otherwise.
func desk(status map[string]any) fakeSpec {
	return fakeSpec{name: "desk", serial: p2sSerial, status: status}
}

func idleP2S() fakeSpec { return desk(p2sStatus()) }

func busyP2S() fakeSpec { return desk(running(p2sStatus())) }

func h2d(status map[string]any) fakeSpec {
	return fakeSpec{name: "desk", serial: h2dSerial, status: status}
}

// p2s is a P2S that reports everything a printer can, with the fields replaced.
func p2s(fields j) fakeSpec {
	status := bambutest.EveryFeature()
	maps.Copy(status, fields)

	return desk(status)
}

func newFake(t *testing.T, spec fakeSpec) *fake {
	t.Helper()

	if spec.status == nil {
		spec.status = bambutest.DefaultStatus()
	}

	f := &fake{Printer: bambutest.NewUnstartedPrinter(), status: spec.status}
	f.Serial, f.AccessCode, f.Status = spec.serial, testCode, spec.status

	for _, o := range spec.opts {
		o(f.Printer)
	}

	f.Script(f.script)
	f.Start()
	t.Cleanup(f.Close)

	return f
}

func tray(id, material, color string) j {
	return j{"id": id, "tray_type": material, "tray_color": color, "remain": 90, "nozzle_temp_min": "190", "nozzle_temp_max": "240"}
}

// p2sStatus is [bambutest.P2SStatus] with other spools: PLA white, PLA red,
// PETG black, an empty fourth tray and TPU on the external spool.
func p2sStatus() map[string]any {
	s := bambutest.P2SStatus()
	s["ams"] = j{"ams_exist_bits": "1", "tray_exist_bits": "f", "tray_now": "255", "ams": []any{
		j{"id": "0", "info": "10001003", "humidity": "4", "tray": []any{
			tray("0", "PLA", "FFFFFFFF"), tray("1", "PLA", "FF0000FF"), tray("2", "PETG", "000000FF"), j{"id": "3"},
		}},
	}}
	s["vir_slot"] = []any{j{"id": "255", "tray_type": "TPU", "tray_color": "0000FFFF"}}

	return s
}

// h2dStatus is an idle H2D whose first AMS feeds the right nozzle and whose
// second feeds the left one.
func h2dStatus() map[string]any {
	s := bambutest.DefaultStatus()
	s["device"] = j{
		"extruder": j{"state": 0, "info": []any{j{"id": 0, "temp": 25, "hnow": 0}, j{"id": 1, "temp": 25, "hnow": 1}}},
		"nozzle": j{"info": []any{
			j{"id": 0, "diameter": 0.4, "type": "HS01"}, j{"id": 1, "diameter": 0.4, "type": "HS01"},
		}},
	}
	s["ams"] = j{"ams_exist_bits": "3", "tray_exist_bits": "33", "tray_now": "255", "ams": []any{
		j{"id": "0", "info": "0", "tray": []any{tray("0", "PLA", "FFFFFFFF"), tray("1", "PETG", "000000FF")}},
		j{"id": "1", "info": "100", "tray": []any{tray("0", "PLA", "FF0000FF"), tray("1", "PLA", "FFFFFFFF")}},
	}}
	s["vir_slot"] = []any{
		j{"id": "255", "tray_type": "ABS", "tray_color": "00FF00FF"},
		j{"id": "254", "tray_type": "TPU", "tray_color": "0000FFFF"},
	}

	return s
}

// modern gives a status the fields of current firmware.
func modern(s map[string]any) map[string]any {
	s["cfg"], s["aux"], s["stat"], s["home_flag"] = "0", bambutest.Bits(12), "0", 0
	delete(s, "chamber_temper")

	return s
}

// running makes the status that of a print of "bracket".
func running(status map[string]any) map[string]any {
	maps.Copy(status, j{
		"gcode_state": "RUNNING", "subtask_name": "bracket", "gcode_file": "/data/Metadata/plate_1.gcode",
		"mc_percent": 40, "layer_num": 10, "total_layer_num": 100,
	})

	return status
}

// partFan makes the air duct of the status report the part cooling fan at
// percent, which is where a P2S says it.
func partFan(status map[string]any, percent int) map[string]any {
	status["device"] = bambutest.WithFan(status["device"].(j), int(bambu.FanPart), percent)

	return status
}

// setNozzleDiameter gives the nozzle of a status another diameter, in both places
// a P2S reports it.
func setNozzleDiameter(status map[string]any, diameter float64) {
	status["nozzle_diameter"] = diameter
	status["device"].(j)["nozzle"].(j)["info"].([]any)[0].(j)["diameter"] = diameter
}

// p2sSpec is a plate sliced for a P2S that uses a white PLA and a black PETG.
func p2sSpec() threemftest.Spec {
	return threemftest.Spec{
		PrinterModel: "Bambu Lab P2S",
		Nozzles:      []string{"0.4"},
		BedType:      "Textured PEI Plate",
		Filaments: []threemftest.Filament{
			{Preset: "Bambu PLA Basic @BBL P2S", Type: "PLA", Color: "#FFFFFF", ID: "GFA00"},
			{Preset: "Bambu PLA Basic @BBL P2S", Type: "PLA", Color: "#00FF00", ID: "GFA00"},
			{Preset: "Bambu PETG HF @BBL P2S", Type: "PETG", Color: "#000000", ID: "GFG02"},
		},
		Plates: []threemftest.Plate{{
			Index: 1, Seconds: 3720, Weight: 20.5, BedType: "textured_plate",
			Uses:    []threemftest.Use{{Filament: 1, Grams: 15.5}, {Filament: 3, Grams: 5}},
			Objects: []threemftest.Object{{ID: 10, Name: "cube"}},
		}},
	}
}

func twoObjects() threemftest.Spec {
	spec := p2sSpec()
	spec.Plates[0].Objects = []threemftest.Object{{ID: 10, Name: "cube"}, {ID: 11, Name: "ring"}, {ID: 12, Name: "vase"}}

	return spec
}

// h2dSpec is a plate sliced for an H2D: filament 1 for the left nozzle and
// filament 2 for the right one.
func h2dSpec() threemftest.Spec {
	return threemftest.Spec{
		PrinterModel: "Bambu Lab H2D",
		Nozzles:      []string{"0.4", "0.4"},
		PhysicalMap:  []string{"1", "0"},
		Filaments: []threemftest.Filament{
			{Type: "PLA", Color: "#FF0000", ID: "GFA00"},
			{Type: "PETG", Color: "#000000", ID: "GFG02"},
		},
		Plates: []threemftest.Plate{{
			Index: 1, Seconds: 600, Weight: 8,
			Uses:    []threemftest.Use{{Filament: 1, Grams: 4, Group: 0}, {Filament: 2, Grams: 4, Group: 1}},
			Nozzles: []threemftest.Nozzle{{ID: 0, Extruder: 1, Diameter: "0.4"}, {ID: 1, Extruder: 2, Diameter: "0.4"}},
		}},
	}
}

// plaSpec is a plate for a model with one nozzle that uses one white PLA.
func plaSpec(model string) threemftest.Spec {
	return threemftest.Spec{
		PrinterModel: "Bambu Lab " + model,
		Nozzles:      []string{"0.4"},
		Filaments:    []threemftest.Filament{{Type: "PLA", Color: "#FFFFFF", ID: "GFA00"}},
		Plates: []threemftest.Plate{{
			Index: 1, Seconds: 600, Weight: 4,
			Uses:    []threemftest.Use{{Filament: 1, Grams: 4}},
			Objects: []threemftest.Object{{ID: 10, Name: "cube"}},
		}},
	}
}

func write3MF(t *testing.T, name string, spec threemftest.Spec) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	writeFile(t, path, string(read3MF(t, spec)))

	return path
}

func read3MF(t *testing.T, spec threemftest.Spec) []byte {
	t.Helper()

	data, err := threemftest.Bytes(spec)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

type harnessConfig struct {
	options  Options
	protocol string
	// elicit answers confirmation dialogs; nil makes a client without them.
	elicit func(*mcp.ElicitParams) (*mcp.ElicitResult, error)
	hooks  func(*hooks)
	// entries are extra printers in the printers file without a fake.
	entries []config.Printer
}

type harness struct {
	t *testing.T
	// printer is the fake of the first spec.
	printer *fake
	fakes   map[string]*fake
	cfgPath string
	core    *core
	session *mcp.ClientSession

	mu       sync.Mutex
	logs     strings.Builder
	dialogs  []*mcp.ElicitParams
	progress []*mcp.ProgressNotificationParams
}

// Write takes the server's log.
func (h *harness) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.logs.Write(p)
}

func newHarness(t *testing.T, hc harnessConfig, specs ...fakeSpec) *harness {
	t.Helper()

	h := &harness{t: t, fakes: map[string]*fake{}, cfgPath: filepath.Join(t.TempDir(), "printers.json")}
	file := &config.File{Printers: hc.entries}
	bySerial := map[string]*fake{}

	for i, spec := range specs {
		f := newFake(t, spec)
		if i == 0 {
			h.printer = f
		}

		h.fakes[spec.name] = f
		bySerial[spec.serial] = f
		file.Printers = append(file.Printers, config.Printer{Name: spec.name, Host: "127.0.0.1", Serial: spec.serial})
	}

	if err := file.Save(h.cfgPath); err != nil {
		t.Fatal(err)
	}

	o := hc.options
	o.ConfigPath = h.cfgPath
	o.Logger = slog.New(slog.NewTextHandler(io.Writer(h), &slog.HandlerOptions{Level: slog.LevelDebug}))
	// The hooks point the server at the fake printers, and keep it away from the
	// keychain, the network and every window.
	o.hooks = hooks{
		accessCode: func(config.Printer) (bambu.AccessCode, error) { return bambu.NewAccessCode(testCode), nil },
		printer: func(p *bambu.Printer) {
			if f := bySerial[p.Serial]; f != nil {
				p.DialContext, p.RootCAs = f.DialContext, f.RootCAs()

				return
			}

			// Nothing listens on port 1.
			p.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:1")
			}
		},
		discover:      func(context.Context) ([]discovery.Announcement, error) { return nil, nil },
		openFile:      func(context.Context, *studio.Studio, string) error { return errors.New("no window in tests") },
		studioOptions: bambuStudio(t),
		// Never the zone of the computer that runs the tests.
		zone: time.UTC,
	}

	if hc.hooks != nil {
		hc.hooks(&o.hooks)
	}

	c, err := newCore(o)
	if err != nil {
		t.Fatal(err)
	}

	h.core = c
	t.Cleanup(c.close)

	serverTransport, clientTransport := mcp.NewInMemoryTransports()

	ss, err := c.server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}

	options := &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.progress = append(h.progress, r.Params)
		},
	}

	if hc.elicit != nil {
		options.ElicitationHandler = func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			h.mu.Lock()
			h.dialogs = append(h.dialogs, r.Params)
			h.mu.Unlock()

			return hc.elicit(r.Params)
		}
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, options)

	h.session, err = client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: hc.protocol})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := errors.Join(h.session.Close(), ss.Wait()); err != nil {
			t.Log(err)
		}
	})

	return h
}

func (h *harness) try(name string, args j) (*mcp.CallToolResult, error) {
	h.t.Helper()

	params := &mcp.CallToolParams{Name: name, Arguments: args}
	params.SetProgressToken("progress-" + name)

	res, err := h.session.CallTool(context.Background(), params)
	if err == nil && !res.IsError && res.StructuredContent != nil {
		h.wantStructuredText(name, res)
	}

	return res, err
}

// wantStructuredText fails when a client that reads only the text content would
// miss the structured result.
func (h *harness) wantStructuredText(name string, res *mcp.CallToolResult) {
	h.t.Helper()

	// Both sides are decoded the same way, whatever the client made of numbers.
	var want, got any

	data, err := json.Marshal(res.StructuredContent)
	if err != nil || json.Unmarshal(data, &want) != nil {
		h.t.Fatalf("%s: unreadable result %s: %v", name, data, err)
	}

	for _, c := range res.Content {
		t, ok := c.(*mcp.TextContent)
		if ok && json.Unmarshal([]byte(t.Text), &got) == nil && reflect.DeepEqual(got, want) {
			return
		}
	}

	h.t.Errorf("%s: no text content holds the structured result: %s", name, text(res))
}

// ok calls a tool that must succeed and decodes its structured output into out.
func (h *harness) ok(name string, args j, out any) *mcp.CallToolResult {
	h.t.Helper()

	res, err := h.try(name, args)
	if err != nil {
		h.t.Fatalf("%s: %v", name, err)
	}

	if res.IsError {
		h.t.Fatalf("%s: %s", name, text(res))
	}

	if out != nil {
		data, err := json.Marshal(res.StructuredContent)
		if err != nil {
			h.t.Fatal(err)
		}

		// Nothing of an earlier answer may survive in the target.
		reflect.ValueOf(out).Elem().SetZero()

		if err := json.Unmarshal(data, out); err != nil {
			h.t.Fatalf("%s: %v: %s", name, err, data)
		}
	}

	return res
}

// wantRefusal calls a tool that must fail and returns what it said, which must
// contain want.
func (h *harness) wantRefusal(name string, args j, want ...string) string {
	h.t.Helper()

	var message string

	switch res, err := h.try(name, args); {
	case err != nil:
		message = err.Error()
	case !res.IsError:
		h.t.Fatalf("%s succeeded, want a refusal: %s", name, text(res))
	default:
		message = text(res)
	}

	contains(h.t, message, want...)

	return message
}

// confirmation is what the first call of a tool that needs a human returns when
// the client has no dialogs.
type confirmation struct {
	Accepted             bool     `json:"accepted"`
	ConfirmationRequired bool     `json:"confirmation_required"`
	ConfirmationToken    string   `json:"confirmation_token"`
	Message              string   `json:"message"`
	Warnings             []string `json:"warnings"`
}

// prepare makes the first call of a confirmed tool and returns its token.
func (h *harness) prepare(name string, args j) confirmation {
	h.t.Helper()

	var c confirmation
	h.ok(name, args, &c)

	if !c.ConfirmationRequired || c.ConfirmationToken == "" || c.Accepted {
		h.t.Fatalf("%s: no confirmation requested: %+v", name, c)
	}

	return c
}

// with returns the arguments of the second call of a confirmed tool.
func (c confirmation) with(args j) j {
	second := maps.Clone(args)
	second["confirmation_token"] = c.ConfirmationToken

	return second
}

// confirm runs both calls of the token route, decodes the second answer into
// out and returns the first.
func (h *harness) confirm(name string, args j, out any) confirmation {
	h.t.Helper()

	c := h.prepare(name, args)
	h.ok(name, c.with(args), out)

	return c
}

// printers asks for the status of every printer.
func (h *harness) printers() []printerView {
	h.t.Helper()

	var out statusOutput
	h.ok("printer_status", j{}, &out)

	return out.Printers
}

// seen waits until the server has received a status of "desk" that cond accepts.
// Reports arrive in order, so none from before it can follow.
func (h *harness) seen(cond func(bambu.Status) bool) {
	h.t.Helper()

	p, err := h.core.printerNamed("desk")
	if err != nil {
		h.t.Fatal(err)
	}

	client, err := h.core.client(h.t.Context(), p)
	if err != nil {
		h.t.Fatal(err)
	}

	eventually(h.t, "the change of status", func() bool { return cond(client.Status()) })
}

// eventually waits for something that the server or a fake does on its own.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	for deadline := time.Now().Add(30 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not seen: " + what)
		}
	}
}

func contains(t *testing.T, text string, want ...string) {
	t.Helper()

	for _, w := range want {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(w)) {
			t.Errorf("text lacks %q:\n%s", w, text)
		}
	}
}

func text(res *mcp.CallToolResult) string {
	var b strings.Builder

	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}

	return b.String()
}

func accept(*mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: j{}}, nil
}

func decline(*mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "decline"}, nil
}
