package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
)

const maxSkipObjects = 256

type controlInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Action  string `json:"action" jsonschema:"what to do with the print"`
	Token   string `json:"confirmation_token,omitempty" jsonschema:"stop and resume: from the first call, only after the user agreed"`
}

type speedInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Level   string `json:"level" jsonschema:"speed profile"`
}

type fanInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Fan     string `json:"fan" jsonschema:"part cooling, auxiliary or chamber fan"`
	Percent int    `json:"percent" jsonschema:"0 to 100"`
	Token   string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

type temperatureInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Heater  string `json:"heater" jsonschema:"what to heat"`
	Celsius int    `json:"celsius" jsonschema:"target in degrees Celsius; 0 turns the heater off"`
	Nozzle  string `json:"nozzle,omitempty" jsonschema:"heater nozzle only: which one; needed on two-nozzle printers"`
	Token   string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

// extruderNames are the names [bambu.Model.ExtruderName] gives.
var extruderNames = []string{"right", "left", "main", "auxiliary"}

type lightInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	On      bool   `json:"on" jsonschema:"true switches the chamber light on"`
}

type filamentInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Action  string `json:"action" jsonschema:"load a slot into the nozzle, or unload"`
	AMSID   *int   `json:"ams_id,omitempty" jsonschema:"load only: as printer_status reports it; 255 is the external spool, 254 the left one"`
	SlotID  int    `json:"slot_id,omitempty" jsonschema:"load only: slot within the unit, counted from 0"`
	// Nozzle is needed where the slot does not decide it.
	Nozzle string `json:"nozzle,omitempty" jsonschema:"load only: with a filament switcher, the nozzle to load"`
	Token  string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

type skipInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	IDs     []int  `json:"ids" jsonschema:"object ids as inspect_3mf lists them for the printing file"`
	Token   string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

func (c *core) addControlTools() {
	addTool(c, toolSpec{
		name: "control_print", title: "Pause, resume or stop", effect: destroys,
		description: "Pause, resume or stop the running print. resume moves the head and bed at once and stop cannot be undone: " +
			"both need the user's confirmation, pause does not. When a print error paused it, recover_error lists the " +
			"answers that fit the error.",
		enums: map[string][]string{"action": {"pause", "resume", "stop"}},
	}, c.controlPrint)

	addTool(c, toolSpec{
		name: "set_speed", title: "Print speed", effect: sets,
		description: "Choose the speed profile of the running print.",
		enums:       map[string][]string{"level": speedNames[1:]},
	}, c.setSpeed)

	addTool(c, toolSpec{
		name: "set_fan", title: "Fan speed", effect: destroysOnce,
		description: "Set a fan's speed. The print may set it again later. Turning the part cooling fan down during a print " +
			"needs the user's confirmation. Not every printer lets every fan be set; the error says so.",
		enums: map[string][]string{"fan": {bambu.FanPart.String(), bambu.FanAux.String(), bambu.FanChamber.String()}},
	}, c.setFan)

	addTool(c, toolSpec{
		name: "set_temperature", title: "Temperature", effect: destroysOnce,
		description: "Set the target temperature of a nozzle, the bed or a heated chamber. " +
			"Heating, and any change while printing, needs the user's confirmation. Nothing is heated while the printer does " +
			"not report its state.",
		enums: map[string][]string{"heater": {"nozzle", "bed", "chamber"}, "nozzle": extruderNames},
	}, c.setTemperature)

	addTool(c, toolSpec{
		name: "set_light", title: "Chamber light", effect: sets,
		description: "Switch the chamber light.",
	}, c.setLight)

	addTool(c, toolSpec{
		name: "load_filament", title: "Load or unload filament", effect: destroys,
		description: "Load a filament slot into the nozzle or unload it. Possible while the printer is idle or done with a job; " +
			"while a job is paused, only for an external spool. The printer heats and moves. Needs the user's confirmation.",
		enums: map[string][]string{"nozzle": extruderNames, "action": {"load", "unload"}},
	}, c.loadFilament)

	addTool(c, toolSpec{
		name: "skip_objects", title: "Skip objects", effect: destroysOnce,
		description: "Stop printing some objects of the running print. Cannot be undone; needs the user's confirmation.",
	}, c.skipObjects)
}

func describeJob(s bambu.Status) string {
	name := s.Job.Name
	if name == "" {
		name = s.Job.File
	}

	if !s.State.MayBeBusy() {
		return "no print is running"
	}

	state := stateText(s.State)
	if !s.State.Busy() {
		state += " which is not a known one, so it may be printing"
	}

	text := fmt.Sprintf("job %s, state %s, %d%% done", quoted(name), state, s.Progress)
	// A layer at 0 percent may still be the previous print's.
	if s.Progress == 0 && s.Layer > 0 {
		return text
	}

	return fmt.Sprintf("%s, layer %d of %d", text, s.Layer, s.TotalLayers)
}

// target is a printer a tool acts on, with its status just read.
type target struct {
	printer config.Printer
	model   bambu.Model
	client  *bambu.Client
	status  bambu.Status
}

// target returns the named printer and a status it was just asked for.
func (c *core) target(ctx context.Context, name string) (target, error) {
	p, err := c.printerNamed(name)
	if err != nil {
		return target{}, err
	}

	client, status, err := c.fresh(ctx, p)
	if err != nil {
		return target{}, err
	}

	return target{printer: p, model: client.Model(), client: client, status: status}, nil
}

// readOnly is why a printer of an unknown model is sent no command, nil for
// others.
func (t target) readOnly() error {
	if t.model.Known() {
		return nil
	}

	return fmt.Errorf("%s is of an unknown model, so it can only be read. Set \"model\" in the printers file",
		t.printer.Name)
}

// commandTarget is target for a tool that sends a command.
func (c *core) commandTarget(ctx context.Context, name string) (target, error) {
	t, err := c.target(ctx, name)
	if err != nil {
		return target{}, err
	}

	return t, t.readOnly()
}

// awaitStatus asks for the status and reports whether it comes to show what
// shows looks for within the given time.
func (c *core) awaitStatus(
	ctx context.Context, client *bambu.Client, within time.Duration, shows func(bambu.Status) bool,
) bool {
	if _, err := client.Refresh(ctx); err != nil {
		c.log.Debug("reading a setting back", "error", err)

		return false
	}

	deadline := time.After(within)

	for {
		changed := client.Changed()

		if shows(client.Status()) {
			return true
		}

		select {
		case <-changed:
		case <-deadline:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// modeWarning is what a person has to check before a printer prints, calibrates,
// heats or moves filament, where its report does not settle that it is set up for
// 3D printing. It is empty where there is nothing to ask. A printer that reports
// another mode is refused before.
func modeWarning(p config.Printer, s bambu.Status) string {
	switch {
	case s.Module == bambu.ModuleLaser:
		return "The printer reports that a laser module is mounted: check that it is set up for 3D printing."
	case s.Module == bambu.ModuleCutter:
		return "The printer reports that a cutting module is mounted: check that it is set up for 3D printing."
	case s.Mode == "" && p.BambuModel().HasOtherModes:
		return "The printer does not say whether it is set up for 3D printing: check that no laser or cutting work " +
			"is set up on it."
	default:
		return ""
	}
}

// send carries out a command and describes how it went.
func (c *core) send(ctx context.Context, t target, what string, command func(context.Context) error) (outcome, error) {
	c.log.Info("sending a command", "printer", t.printer.Name, "command", what)

	if err := command(ctx); err != nil {
		return outcome{}, c.explain(t.printer, err)
	}

	return outcome{Printer: t.printer.Name, Accepted: true, Message: fmt.Sprintf(
		"%s accepted the command (%s). Accepted is not finished: check printer_status for the result.",
		t.printer.Name, what)}, nil
}

func (c *core) controlPrint(
	ctx context.Context, req *mcp.CallToolRequest, in controlInput,
) (*mcp.CallToolResult, outcome, error) {
	var out outcome

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	state := t.status.State

	var (
		command func(context.Context) error
		// summary and bound are set for the actions that need confirmation.
		summary string
		bound   any
	)

	switch in.Action {
	case "pause":
		if state == bambu.StatePause {
			return nil, out, fmt.Errorf("%s has paused its print already", t.printer.Name)
		}

		command = t.client.Pause
	case "resume":
		if state != bambu.StatePause {
			return nil, out, fmt.Errorf("there is nothing to resume: %s is not paused, its state is %s",
				t.printer.Name, stateText(state))
		}

		// Before asking, so that no confirmation is wasted.
		if err := t.client.DryRun().Resume(ctx); err != nil {
			return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
		}

		note, err := c.resumeNote(t)
		if err != nil {
			return nil, out, err
		}

		paused := pausedState{Job: c.jobOf(t.printer.Name, t.status), Stage: -1}
		if t.status.Stage != nil {
			paused.Stage = t.status.Stage.ID
		}

		if t.status.PrintError != nil {
			paused.Error = t.status.PrintError.Code
		}

		command = t.client.Resume
		summary, bound = c.resumeSummary(t, note), paused
	case "stop":
		command = t.client.Stop
		summary = fmt.Sprintf("Stop the print on %s (%s). The print is lost and cannot be resumed.",
			t.printer.Name, describeJob(t.status))
		bound = c.jobOf(t.printer.Name, t.status)
	default:
		return nil, out, fmt.Errorf("action must be pause, resume or stop, not %q", clean(in.Action))
	}

	// Pausing and stopping are offered in an unknown state too: a print that
	// may be running has to be stoppable.
	if !state.MayBeBusy() {
		return nil, out, fmt.Errorf("there is no print to pause or stop on %s, whose state is %s", t.printer.Name, stateText(state))
	}

	if in.Action != "pause" {
		token := in.Token
		in.Printer, in.Token = t.printer.Name, ""

		waiting, err := c.approve(req, approvalRequest{
			tool: "control_print", printer: t.printer.Name, args: in, state: bound, token: token, summary: summary,
		})
		if err != nil {
			return nil, out, err
		}

		if waiting != nil {
			return waiting.result, waiting.output, nil
		}
	}

	out, err = c.send(ctx, t, in.Action, command)
	if err == nil && in.Action == "stop" {
		out.Message += " The printer may report the stop as a print error some seconds later; " +
			"recover_error with action clear removes it."
	}

	return nil, out, err
}

// pausedState is what of a paused print a confirmation to resume it is bound to.
type pausedState struct {
	Job   jobState
	Stage int
	Error uint32
}

// resumeSummary says what paused the print and what resuming sets in motion.
func (c *core) resumeSummary(t target, note string) string {
	lines := []string{
		fmt.Sprintf("Resume the print on %s (%s).", t.printer.Name, describeJob(t.status)),
		"The head and bed move at once: nobody may have their hands in the printer.",
	}

	if s := t.status.Stage; s != nil && s.Name != "" {
		lines = append(lines, "The printer's stage: "+s.Name+".")
	} else {
		lines = append(lines, "The printer does not say why it paused.")
	}

	lines = append(lines, c.alerts(t.printer, t.status)...)

	if note != "" {
		lines = append(lines, note)
	}

	return strings.Join(lines, "\n")
}

// maxAlerts bounds how many of a printer's errors a confirmation lists.
const maxAlerts = 3

// alerts are what is wrong with a printer now: an open door and its errors.
func (c *core) alerts(p config.Printer, s bambu.Status) []string {
	var out []string
	if s.DoorOpen != nil && *s.DoorOpen {
		out = append(out, "The door is open.")
	}

	errs, _ := errorsOf(s, c.describer(p))
	for i, e := range errs {
		if i == maxAlerts {
			out = append(out, fmt.Sprintf("And %d more errors: see printer_status.", len(errs)-maxAlerts))

			break
		}

		text := e.Text
		if text == "" {
			text = "no text is known for it"
		}

		out = append(out, fmt.Sprintf("Printer error %s: %s", e.Code, clean(text)))
	}

	return out
}

func (c *core) setSpeed(ctx context.Context, _ *mcp.CallToolRequest, in speedInput) (*mcp.CallToolResult, outcome, error) {
	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, outcome{}, err
	}

	if !t.status.State.Busy() {
		return nil, outcome{}, fmt.Errorf("there is no running print on %s whose speed could be set", t.printer.Name)
	}

	level := bambu.SpeedLevel(slices.Index(speedNames, in.Level))
	out, err := c.send(ctx, t, "speed "+in.Level, func(ctx context.Context) error { return t.client.SetSpeed(ctx, level) })

	return nil, out, err
}

func (c *core) setFan(ctx context.Context, req *mcp.CallToolRequest, in fanInput) (*mcp.CallToolResult, outcome, error) {
	var out outcome

	fans := map[string]bambu.FanKind{}
	for _, fan := range []bambu.FanKind{bambu.FanPart, bambu.FanAux, bambu.FanChamber} {
		fans[fan.String()] = fan
	}

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	if in.Percent < 0 || in.Percent > 100 {
		return nil, out, fmt.Errorf("a fan can be set from 0 to 100 percent, not %d", in.Percent)
	}

	has := map[bambu.FanKind]bool{
		bambu.FanPart: t.model.Fans.Part, bambu.FanAux: t.model.Fans.Aux, bambu.FanChamber: t.model.Fans.Chamber,
	}
	if !has[fans[in.Fan]] {
		return nil, out, fmt.Errorf("%s has no %s fan", t.printer.Name, clean(in.Fan))
	}

	// Before asking, so that no confirmation is wasted.
	if err := t.client.DryRun().SetFan(ctx, fans[in.Fan], in.Percent); err != nil {
		return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	// The part cooling fan turned down, or maybe so, while a print is running.
	current := t.status.Fans.Part
	coolsLess := in.Fan == "part" && t.status.State.MayBeBusy() &&
		((current == nil && in.Percent < 100) || (current != nil && in.Percent < *current))

	if coolsLess || answering(req, in.Token) {
		now := "not reported"
		if t.status.Fans.Part != nil {
			now = fmt.Sprintf("%d%%", *t.status.Fans.Part)
		}

		token := in.Token
		in.Printer, in.Token = t.printer.Name, ""

		waiting, err := c.approve(req, approvalRequest{
			tool: "set_fan", printer: t.printer.Name, args: in, state: c.jobOf(t.printer.Name, t.status), token: token,
			summary: fmt.Sprintf("Set the %s fan of %s to %d%% (now %s; %s). Less cooling can ruin the running print.",
				in.Fan, t.printer.Name, in.Percent, now, describeJob(t.status)),
		})
		if err != nil {
			return nil, out, err
		}

		if waiting != nil {
			return waiting.result, waiting.output, nil
		}
	}

	out, err = c.send(ctx, t, fmt.Sprintf("%s fan to %d%%", in.Fan, in.Percent), func(ctx context.Context) error {
		return t.client.SetFan(ctx, fans[in.Fan], in.Percent)
	})

	return nil, out, err
}

// heater is one thing set_temperature can set.
type heater struct {
	name    string
	current float64
	target  float64
	max     int
	set     func(context.Context, int) error
	// dryRun is what set would refuse with.
	dryRun func(context.Context, int) error
}

func heaterOf(t target, in temperatureInput) (heater, error) {
	switch in.Heater {
	case "nozzle":
		// No nozzle is the obvious one of two: the first is the auxiliary nozzle
		// of an X2D.
		if in.Nozzle == "" && t.model.Extruders > 1 {
			return heater{}, fmt.Errorf("%s has two nozzles: say which to set with nozzle, %s or %s",
				t.printer.Name, t.model.ExtruderName(0), t.model.ExtruderName(1))
		}

		extruder, err := chosenExtruder(t, in.Nozzle)
		if err != nil {
			return heater{}, err
		}

		on, _ := t.status.Nozzle(extruder)
		temperature := on.Temperature
		h := heater{
			name: "nozzle", max: t.model.MaxNozzleTemperature, current: temperature.Current, target: temperature.Target,
			set: func(ctx context.Context, v int) error { return t.client.SetNozzleTemperature(ctx, extruder, v) },
			dryRun: func(ctx context.Context, v int) error {
				return t.client.DryRun().SetNozzleTemperature(ctx, extruder, v)
			},
		}
		if t.model.Extruders > 1 {
			h.name = t.model.ExtruderName(extruder) + " nozzle"
		}

		return h, nil
	case "bed":
		return heater{
			name: "bed", current: t.status.Bed.Current, target: t.status.Bed.Target,
			max: t.model.MaxBedTemperature, set: t.client.SetBedTemperature, dryRun: t.client.DryRun().SetBedTemperature,
		}, nil
	case "chamber":
		if t.model.ChamberHeater.Max == 0 {
			return heater{}, fmt.Errorf("%s has no chamber heater", t.printer.Name)
		}

		h := heater{
			name: "chamber", max: t.model.ChamberHeater.Max,
			set: t.client.SetChamberTemperature, dryRun: t.client.DryRun().SetChamberTemperature,
		}
		if t.status.Chamber != nil {
			h.current, h.target = t.status.Chamber.Current, t.status.Chamber.Target
		}

		return h, nil
	default:
		return heater{}, fmt.Errorf("heater must be nozzle, bed or chamber, not %q", clean(in.Heater))
	}
}

// chosenExtruder is the extruder that a nozzle name stands for, the only one
// when none is given.
func chosenExtruder(t target, nozzle string) (int, error) {
	if nozzle == "" {
		return 0, nil
	}

	for i := range t.model.Extruders {
		if t.model.Extruders > 1 && t.model.ExtruderName(i) == nozzle {
			return i, nil
		}
	}

	return 0, fmt.Errorf("%s has no %s nozzle", t.printer.Name, clean(nozzle))
}

type temperatureState struct {
	Job    jobState
	Target float64
}

func (c *core) setTemperature(
	ctx context.Context, req *mcp.CallToolRequest, in temperatureInput,
) (*mcp.CallToolResult, outcome, error) {
	var out outcome

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	h, err := heaterOf(t, in)
	if err != nil {
		return nil, out, err
	}

	if in.Celsius < 0 || in.Celsius > h.max {
		return nil, out, fmt.Errorf("the %s of %s can be set from 0 to %d degrees", h.name, t.printer.Name, h.max)
	}

	// What the library would not send is refused before the user is asked.
	if err := h.dryRun(ctx, in.Celsius); err != nil {
		return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	// Turning a heater off is harmless only while nothing is being printed.
	if in.Celsius > 0 || t.status.State.MayBeBusy() || answering(req, in.Token) {
		token := in.Token
		in.Printer, in.Token = t.printer.Name, ""

		summary := fmt.Sprintf("Set the %s of %s to %d degrees Celsius (now %.0f, target %.0f; %s).",
			h.name, t.printer.Name, in.Celsius, h.current, h.target, describeJob(t.status))
		if warning := modeWarning(t.printer, t.status); in.Celsius > 0 && warning != "" {
			summary += " " + warning
		}

		waiting, err := c.approve(req, approvalRequest{
			tool: "set_temperature", printer: t.printer.Name, args: in, token: token,
			state:   temperatureState{Job: c.jobOf(t.printer.Name, t.status), Target: h.target},
			summary: summary,
		})
		if err != nil {
			return nil, out, err
		}

		if waiting != nil {
			return waiting.result, waiting.output, nil
		}
	}

	out, err = c.send(ctx, t, fmt.Sprintf("%s to %d degrees", h.name, in.Celsius),
		func(ctx context.Context) error { return h.set(ctx, in.Celsius) })

	return nil, out, err
}

func (c *core) setLight(ctx context.Context, _ *mcp.CallToolRequest, in lightInput) (*mcp.CallToolResult, outcome, error) {
	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, outcome{}, err
	}

	what := "light off"
	if in.On {
		what = "light on"
	}

	out, err := c.send(ctx, t, what, func(ctx context.Context) error { return t.client.SetLight(ctx, in.On) })

	return nil, out, err
}

// changeTemperature is the middle of a filament's range, or zero when unknown.
func changeTemperature(t bambu.Tray) int {
	if t.MinNozzleTemperature <= 0 || t.MaxNozzleTemperature < t.MinNozzleTemperature {
		return 0
	}

	return (t.MinNozzleTemperature + t.MaxNozzleTemperature) / 2
}

// filamentChange is a load or an unload that nothing refuses.
type filamentChange struct {
	summary string
	temps   bambu.FilamentTemperatures
	// tray is what a load feeds from and slots its slot, both zero for an unload.
	tray  bambu.Tray
	slots []bambu.Slot
	send  func(context.Context) error
}

// unloading is the unload of the filament in the active nozzle.
func unloading(ctx context.Context, t target) (filamentChange, error) {
	extruder := activeExtruder(t.status)
	current, old := oldTemperature(t.status, extruder)
	temps := bambu.FilamentTemperatures{Current: current}

	if err := t.client.DryRun().UnloadFilament(ctx, temps); err != nil {
		return filamentChange{}, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	nozzle := "nozzle"
	if t.model.Extruders > 1 {
		nozzle = t.model.ExtruderName(extruder) + " nozzle"
	}

	note := switcherNote(t.status)
	// Any unload of a direct rack is untried, whatever feeds it.
	if directRack(t.status) || slices.ContainsFunc(fedSlots(t.status), untriedSlot) {
		note = "\nUnloading this is done as Bambu Studio does it, which has not been tried on hardware." + note
	}

	return filamentChange{
		summary: fmt.Sprintf("Unload the filament from the %s of %s. The printer heats and moves.\n%s%s",
			nozzle, t.printer.Name, old, note),
		temps: temps,
		send:  func(ctx context.Context) error { return t.client.UnloadFilament(ctx, temps) },
	}, nil
}

// loading is the load of the slot that the arguments name.
func loading(ctx context.Context, t target, in filamentInput) (filamentChange, error) {
	var none filamentChange

	if in.AMSID == nil {
		return none, errors.New("say which slot to load: ams_id and slot_id as printer_status reports them")
	}

	slot := bambu.NewSlot(*in.AMSID, in.SlotID)

	tray, feeds, ok := printTray(t.status, slot)
	if !ok {
		return none, fmt.Errorf("%s reports no AMS slot or spool with ams_id %d and slot_id %d",
			t.printer.Name, *in.AMSID, in.SlotID)
	}

	if !slot.Addressable() {
		return none, fmt.Errorf("%s is in a unit of a kind this server does not address; use the printer or Bambu Studio",
			slot)
	}

	if !outside(slot) && !tray.Present && !tray.Loaded {
		return none, fmt.Errorf("%s of %s is empty", slot, t.printer.Name)
	}

	// A nozzle is named with a filament switcher, and elsewhere only accepted
	// when it is the one the slot feeds anyway: the command names no nozzle
	// without a switcher, so none can be chosen for a slot that does not say
	// which it feeds.
	var asked *int

	if in.Nozzle != "" {
		extruder, err := chosenExtruder(t, in.Nozzle)
		if err != nil {
			return none, err
		}

		asked = &extruder
	}

	switch switcher := t.status.FilamentSwitcher; {
	case switcher && asked == nil:
		return none, fmt.Errorf("the filament switcher can bring %s to either nozzle: say which with nozzle, %s or %s",
			slot, t.model.ExtruderName(0), t.model.ExtruderName(1))
	case !switcher && t.model.Extruders > 1 && asked != nil && feeds == nil:
		return none, fmt.Errorf("%s does not say which nozzle it feeds, and without a filament switcher the command "+
			"cannot name one: ask without nozzle, or check the AMS on the printer", slot)
	case !switcher && asked != nil && feeds != nil && *asked != *feeds:
		return none, fmt.Errorf("%s feeds the %s nozzle", slot, t.model.ExtruderName(*feeds))
	}

	extruder, nozzle := activeExtruder(t.status), "nozzle"

	switch {
	case t.model.Extruders <= 1:
		extruder = 0
	case asked != nil:
		extruder = *asked
		nozzle = t.model.ExtruderName(extruder) + " nozzle"
	case feeds != nil:
		extruder = *feeds
		nozzle = t.model.ExtruderName(extruder) + " nozzle"
	default:
		nozzle = "nozzle (which of the two this slot feeds is unknown)"
	}

	current, old := oldTemperature(t.status, extruder)
	temps := bambu.FilamentTemperatures{Current: current, Target: changeTemperature(tray)}

	heat := fmt.Sprintf("The new filament is fed at %d C.", temps.Target)
	if temps.Target == 0 {
		heat = fmt.Sprintf("THE MATERIAL OF THE NEW SPOOL IS UNKNOWN: the printer is told %d C to feed it, which may "+
			"be wrong for it. Setting the material first (set_filament) avoids this.", fallbackTemp)
	}

	send := func(ctx context.Context) error { return t.client.LoadFilament(ctx, slot, temps) }
	dryRun := func() error { return t.client.DryRun().LoadFilament(ctx, slot, temps) }

	if t.status.FilamentSwitcher {
		send = func(ctx context.Context) error { return t.client.LoadFilamentInto(ctx, slot, extruder, temps) }
		dryRun = func() error { return t.client.DryRun().LoadFilamentInto(ctx, slot, extruder, temps) }
	}

	if err := dryRun(); err != nil {
		return none, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	return filamentChange{
		summary: fmt.Sprintf("Load %s (%s %s) into the %s of %s. The printer heats and moves.\n%s\n%s%s",
			slot, cmp.Or(materialText(tray.Type), "unknown material"), colorText(tray.Color), nozzle,
			t.printer.Name, heat, old, untriedNote(slot)+switcherNote(t.status)),
		temps: temps, tray: tray, slots: []bambu.Slot{slot}, send: send,
	}, nil
}

type filamentState struct {
	// Temps are the temperatures the user was told.
	Temps  bambu.FilamentTemperatures
	Job    jobState
	State  bambu.State
	Active *bambu.Slot
	Tray   bambu.Tray
}

func (c *core) loadFilament(
	ctx context.Context, req *mcp.CallToolRequest, in filamentInput,
) (*mcp.CallToolResult, outcome, error) {
	var out outcome

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	switch t.status.State {
	case bambu.StateRunning, bambu.StatePrepare, bambu.StateSlicing:
		return nil, out, fmt.Errorf("%s is printing; filament can be changed when it is idle or paused", t.printer.Name)
	case bambu.StateIdle, bambu.StatePause, bambu.StateFinish, bambu.StateFailed:
	default:
		return nil, out, fmt.Errorf("%s reports the state %s, so filament is not changed", t.printer.Name, stateText(t.status.State))
	}

	state := filamentState{Job: c.jobOf(t.printer.Name, t.status), State: t.status.State, Active: t.status.Active}

	var change filamentChange

	switch in.Action {
	case "unload":
		change, err = unloading(ctx, t)
	case "load":
		change, err = loading(ctx, t, in)
	default:
		err = fmt.Errorf("action must be load or unload, not %q", clean(in.Action))
	}

	if err != nil {
		return nil, out, err
	}

	state.Temps, state.Tray = change.temps, change.tray
	// Remaining filament changes without anything else changing, and what the
	// nozzles hold is bound by Active.
	state.Tray.Remain, state.Tray.InUse = nil, false

	summary := change.summary
	if warning := modeWarning(t.printer, t.status); warning != "" {
		summary += " " + warning
	}

	token := in.Token
	in.Printer, in.Token = t.printer.Name, ""

	waiting, err := c.approve(req, approvalRequest{
		tool: "load_filament", printer: t.printer.Name, args: in, state: state, summary: summary, token: token,
	})
	if err != nil {
		return nil, out, err
	}

	if waiting != nil {
		return waiting.result, waiting.output, nil
	}

	// Recorded before sending: a command whose outcome is unknown may have
	// run. It takes the place of what was asked before.
	c.trays.expect(t.printer.Name, t.status, "", change.slots...)

	out, err = c.send(ctx, t, in.Action+" filament", change.send)
	if err == nil && slices.ContainsFunc(change.slots, untriedSlot) {
		out.Warnings = append(out.Warnings, "Loading from this slot has not been tried: once it is loaded, "+
			"printer_status names it as loaded_slot of the nozzle, and warns when another tray is fed instead.")
	}

	return nil, out, err
}

type skipState struct {
	Job     jobState
	Skipped []int
	// Objects is what the user was told about the objects.
	Objects string
}

func (c *core) skipObjects(
	ctx context.Context, req *mcp.CallToolRequest, in skipInput,
) (*mcp.CallToolResult, outcome, error) {
	var out outcome

	if len(in.IDs) == 0 || len(in.IDs) > maxSkipObjects || slices.ContainsFunc(in.IDs, func(id int) bool { return id < 0 }) {
		return nil, out, fmt.Errorf("give 1 to %d object ids, none negative", maxSkipObjects)
	}

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	if !t.status.State.Busy() {
		return nil, out, fmt.Errorf("there is no running print on %s to take objects out of: its state is %s",
			t.printer.Name, stateText(t.status.State))
	}

	// Before asking, so that no confirmation is wasted.
	if err := t.client.DryRun().SkipObjects(ctx, in.IDs); err != nil {
		return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	description, err := c.describeSkip(ctx, t, in.IDs)
	if err != nil {
		return nil, out, err
	}

	summary := fmt.Sprintf("Skip objects on %s (%s). This cannot be undone.\n%s",
		t.printer.Name, describeJob(t.status), description)
	if t.status.CanSkipObjects == nil {
		summary += "\nWhether this printer can skip objects is not known: its report does not say."
	}

	token := in.Token
	in.Printer, in.Token = t.printer.Name, ""

	waiting, err := c.approve(req, approvalRequest{
		tool: "skip_objects", printer: t.printer.Name, args: in, token: token, summary: summary,
		state: skipState{
			Job: c.jobOf(t.printer.Name, t.status), Skipped: t.status.SkippedObjects, Objects: description,
		},
	})
	if err != nil {
		return nil, out, err
	}

	if waiting != nil {
		return waiting.result, waiting.output, nil
	}

	out, err = c.send(ctx, t, "skip objects", func(ctx context.Context) error { return t.client.SkipObjects(ctx, in.IDs) })

	return nil, out, err
}
