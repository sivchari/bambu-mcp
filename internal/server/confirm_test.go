package server

// What a tool may do without a person, how a confirmation is bound and spent,
// and what never leaves the server.

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu/bambutest"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// A ticket is good on the printer and the route it was given for, and in time.
func TestConfirmer_TicketIsSpentOnce(t *testing.T) {
	t.Parallel()

	now := time.Now()
	c := &confirmer{now: func() time.Time { return now }, ttl: time.Minute, pending: map[string]pendingEntry{}}
	a, other := pendingAction{tool: "t", printer: "p"}, pendingAction{tool: "t", printer: "q"}

	ticket := c.issue(byToken, a)
	if c.consume(ticket, byToken, other) {
		t.Error("accepted for another printer")
	}

	if c.consume(ticket, byToken, a) {
		t.Error("a ticket that had failed accepted")
	}

	if c.consume(c.issue(byDialog, a), byToken, a) {
		t.Error("the ticket of a dialog accepted as a token")
	}

	ticket = c.issue(byToken, a)
	now = now.Add(2 * time.Minute)

	if c.consume(ticket, byToken, a) {
		t.Error("an expired ticket accepted")
	}
}

func TestNewCore_ToolsThatActNeedTheirFlag(t *testing.T) {
	t.Parallel()

	controlTools := []string{
		"control_print", "set_speed", "set_fan", "set_temperature", "set_light", "load_filament",
		"skip_objects", "delete_file",
		"configure_printer", "dry_filament", "set_filament", "recover_error", "calibrate", "flow_profiles",
	}
	printTools := []string{"upload_file", "start_print"}

	for name, tt := range map[string]struct {
		options        Options
		control, print bool
	}{
		"untried alone": {options: Options{Switches: Switches{AllowUntried: true}}},
		"control":       {options: control(), control: true},
		"print":         {options: printing(), control: true, print: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: tt.options}, idleP2S())

			listed, err := h.session.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}

			tools := map[string]*mcp.Tool{}
			for _, tool := range listed.Tools {
				tools[tool.Name] = tool

				// Not every client can read an argument of two types.
				if schema, err := json.Marshal(tool.InputSchema); err != nil || bytes.Contains(schema, []byte(`"null"`)) {
					t.Errorf("%s takes null: %s, %v", tool.Name, schema, err)
				}
			}

			for _, group := range []struct {
				allowed bool
				names   []string
			}{{tt.control, controlTools}, {tt.print, printTools}} {
				for _, n := range group.names {
					switch tool := tools[n]; {
					case !group.allowed:
						h.wantRefusal(n, j{}, "unknown tool")
					case tool == nil:
						t.Errorf("%s is missing", n)
					case tool.Annotations.ReadOnlyHint:
						t.Errorf("%s says it only reads", n)
					}
				}
			}

			h.printer.untouched(t)
		})
	}
}

func TestApprove_Dialog(t *testing.T) {
	t.Parallel()

	answers := map[string]struct {
		answer func(*mcp.ElicitParams) (*mcp.ElicitResult, error)
		sent   []string
	}{
		"accept":  {accept, []string{"stop"}},
		"decline": {decline, nil},
	}

	// Elicitation works differently in the two generations of the protocol.
	for version, protocol := range map[string]string{"legacy": "2025-11-25", "current": ""} {
		for name, tt := range answers {
			t.Run(version+"/"+name, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t, harnessConfig{options: control(), protocol: protocol, elicit: tt.answer}, busyP2S())

				// A client that can ask the user is asked, whatever is passed as a token.
				res, err := h.try("control_print", j{"action": "stop", "confirmation_token": "MADEUPTOKEN"})
				if succeeded := err == nil && !res.IsError; succeeded != (tt.sent != nil) {
					t.Errorf("succeeded = %v: %v %v", succeeded, err, res)
				}

				h.printer.wantSent(t, tt.sent...)

				if len(h.dialogs) != 1 || !strings.Contains(h.dialogs[0].Message, "bracket") {
					t.Errorf("dialogs = %+v", h.dialogs)
				}
			})
		}

		t.Run(version+"/another job while asking", func(t *testing.T) {
			t.Parallel()

			var h *harness
			h = newHarness(t, harnessConfig{
				options: control(), protocol: protocol,
				elicit: func(p *mcp.ElicitParams) (*mcp.ElicitResult, error) {
					h.printer.set(j{"subtask_name": "vase"})

					return accept(p)
				},
			}, busyP2S())

			h.wantRefusal("control_print", j{"action": "stop"}, "changed")
			h.printer.untouched(t)
		})
	}
}

func TestApprove_RequireDialogRefusesTheTokenRoute(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: Options{Switches: Switches{AllowControl: true, RequireDialog: true}}}, busyP2S())

	h.wantRefusal("control_print", j{"action": "stop"}, "dialog")
	h.wantRefusal("control_print", j{"action": "stop", "confirmation_token": "x"}, "dialog")
	h.printer.untouched(t)
}

// A token is for the arguments it was given for.
func TestApprove_Token(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, busyP2S())
	other := h.prepare("set_temperature", j{"heater": "bed", "celsius": 60})

	h.wantRefusal("set_temperature", other.with(j{"heater": "bed", "celsius": 100}), "token")
	h.printer.untouched(t)
}

// Prints started on the local network all carry the same ids, so a confirmation
// to stop one must not stop the next, even of the same file.
func TestApprove_StopTokenIsForOneRun(t *testing.T) {
	t.Parallel()

	stop := j{"action": "stop"}
	h := newHarness(t, harnessConfig{options: control()}, busyP2S())
	c := h.prepare("control_print", stop)

	// The new print may be past the old one's layer when the user answers; the
	// server sees it start in between.
	h.printer.set(j{"layer_num": 0, "mc_percent": 0})
	eventually(t, "the new print", func() bool {
		h.core.jobs.mu.Lock()
		defer h.core.jobs.mu.Unlock()

		return h.core.jobs.seen["desk"].layer == 0
	})
	h.printer.set(j{"layer_num": 50, "mc_percent": 60})

	h.wantRefusal("control_print", c.with(stop), "token")
	h.printer.untouched(t)
}

// TestAccessCodeNeverLeaves runs calls against printers that echo the access
// code wherever they can, and searches everything the client and the log
// received for it.
func TestAccessCodeNeverLeaves(t *testing.T) {
	t.Parallel()

	status := running(p2sStatus())
	status["subtask_name"] = "job " + testCode
	status["wifi_signal"] = testCode

	h := newHarness(t, harnessConfig{
		options: printing(),
		entries: []config.Printer{{Name: "gone", Host: "127.0.0.1", Serial: "01S00A000000001"}},
		elicit:  accept,
	},
		desk(status),
		fakeSpec{name: "locked", serial: h2dSerial, opts: []func(*bambutest.Printer){
			func(p *bambutest.Printer) { p.AccessCode = "other" },
		}},
	)
	f := h.printer
	f.PutFile("/"+testCode+".gcode.3mf", read3MF(t, p2sSpec()))
	f.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
		return []bambutest.Report{bambutest.Ack(c, "failed", j{"reason": "bad code " + testCode})}, true
	})

	local := write3MF(t, "cube.gcode.3mf", p2sSpec())

	var all strings.Builder

	for _, c := range []struct {
		name string
		args j
	}{
		{"printer_status", j{}},
		{"printer_status", j{"printer": "desk"}},
		{"wait_for_print", j{"printer": "desk", "until_percent": 1}},
		{"list_files", j{"printer": "desk"}},
		{"download_file", j{"printer": "desk", "printer_file": "/" + testCode + ".gcode.3mf", "save_to": t.TempDir()}},
		{"explain_error", j{"printer": "desk"}},
		{"control_print", j{"printer": "desk", "action": "stop"}},
		{"delete_file", j{"printer": "desk", "printer_file": "/" + testCode + ".gcode.3mf"}},
		{"upload_file", j{"printer": "desk", "local_file": local}},
		{"start_print", j{"printer": "desk", "local_file": local}},
		{"set_light", j{"printer": "locked", "on": true}},
	} {
		res, err := h.try(c.name, c.args)
		if err != nil {
			all.WriteString(err.Error())

			continue
		}

		data, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}

		all.Write(data)
	}

	// A file server that repeats the password in its refusal.
	f.SetFTPReply("PASS", "421 cannot log in with "+testCode)
	all.WriteString(h.wantRefusal("list_files", j{"printer": "desk"}, "421"))

	h.mu.Lock()
	defer h.mu.Unlock()

	all.WriteString(h.logs.String())

	for _, d := range h.dialogs {
		all.WriteString(d.Message)
	}

	for _, p := range h.progress {
		all.WriteString(p.Message)
	}

	got := all.String()
	if i := strings.Index(got, testCode); i >= 0 {
		t.Errorf("the access code appears: ...%s...", got[max(0, i-200):min(len(got), i+100)])
	}

	if !strings.Contains(got, redacted) {
		t.Error("nothing was redacted, so the test reaches no echo")
	}
}

func TestRedactingHandler_GroupsAndAttributes(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	secrets := &redactor{}
	secrets.add(testCode)

	log := slog.New(&redactingHandler{next: slog.NewTextHandler(&buf, nil), secrets: secrets}).
		With("with", testCode).WithGroup("group").With("inner", "x"+testCode)
	log.Info("message "+testCode, slog.Group("nested", slog.String("s", testCode)), slog.Any("any", []string{testCode}),
		slog.Int("n", 1))

	got := buf.String()
	if strings.Contains(got, testCode) || strings.Count(got, redacted) != 5 || !strings.Contains(got, "n=1") {
		t.Errorf("log = %s", got)
	}
}
