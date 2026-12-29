package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"
)

var calibrationNames = []string{
	string(bambu.CalibrationBedLeveling), string(bambu.CalibrationVibration), string(bambu.CalibrationMotorNoise),
	string(bambu.CalibrationNozzleOffset), string(bambu.CalibrationHighTemperatureBed),
	string(bambu.CalibrationNozzleClumpPosition), string(bambu.CalibrationMicroLidar),
}

type calibrateInput struct {
	Printer string   `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Items   []string `json:"items,omitempty" jsonschema:"what to calibrate; omit to list what this printer can"`
	Token   string   `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

type profilesInput struct {
	Printer  string  `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Action   string  `json:"action,omitempty" jsonschema:"list (default) the stored profiles or select one for a slot"`
	AMSID    *int    `json:"ams_id,omitempty" jsonschema:"the slot's unit; needed to select, narrows a list to the slot's filament"`
	SlotID   int     `json:"slot_id,omitempty" jsonschema:"slot within the unit, counted from 0"`
	Profile  *int    `json:"profile,omitempty" jsonschema:"select only: index of a listed profile; -1 is the filament's default"`
	NozzleMM float64 `json:"nozzle_mm,omitempty" jsonschema:"list only: nozzle diameter; omit for the fitted one"`
	Position *int    `json:"nozzle_position,omitempty" jsonschema:"select only: tells apart profiles of the hotends of a nozzle rack"`
}

// profileView is a stored flow dynamics profile.
type profileView struct {
	// Index selects the profile; -1 stands for the filament's default.
	Index      int     `json:"index"`
	Name       string  `json:"name,omitempty"`
	FilamentID string  `json:"filament_id,omitempty"`
	K          float64 `json:"k"`
	N          float64 `json:"n,omitempty"`
	// NozzleMM and NozzleID are of the nozzle it was measured with.
	NozzleMM float64 `json:"nozzle_mm,omitempty"`
	NozzleID string  `json:"nozzle_id,omitempty"`
	Nozzle   string  `json:"nozzle,omitempty"`
	// NozzlePosition and NozzleSerial name one hotend of a nozzle rack.
	NozzlePosition *int   `json:"nozzle_position,omitempty"`
	NozzleSerial   string `json:"nozzle_serial,omitempty"`
}

type calibrateOutput struct {
	outcome

	Items []string `json:"items,omitempty" jsonschema:"without items: what this printer can calibrate"`
}

type profilesOutput struct {
	outcome
	Profiles []profileView `json:"profiles,omitempty"`
}

func (c *core) addCalibrationTools() {
	addTool(c, toolSpec{
		name: "calibrate", title: "Calibrate", effect: destroys,
		description: "Run the printer's own calibrations while it is idle. The printer moves and heats and the build plate " +
			"must be empty. Without items it lists what this printer can calibrate. Running one needs the user's confirmation.",
		enums: map[string][]string{"items": calibrationNames},
	}, c.calibrate)

	addTool(c, toolSpec{
		name: "flow_profiles", title: "Flow dynamics profiles", effect: sets,
		description: "List the flow dynamics (pressure advance) calibrations stored on the printer, or choose the one a " +
			"filament slot prints with. It measures nothing; calibrate runs the printer's other calibrations.",
		enums: map[string][]string{"action": {"list", "select"}},
	}, c.flowProfiles)
}

func (c *core) calibrate(
	ctx context.Context, req *mcp.CallToolRequest, in calibrateInput,
) (*mcp.CallToolResult, calibrateOutput, error) {
	var out calibrateOutput

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	supported := t.status.Calibrations
	if len(supported) == 0 {
		return nil, out, fmt.Errorf("%s offers no calibration to start from here", t.printer.Name)
	}

	slices.Sort(in.Items)
	in.Items = slices.Compact(in.Items)

	items := make([]bambu.Calibration, len(in.Items))

	for i, name := range in.Items {
		items[i] = bambu.Calibration(name)
		if !slices.Contains(supported, items[i]) {
			return nil, out, fmt.Errorf("%s has no calibration %s; it has %s", t.printer.Name, clean(name), joined(supported))
		}
	}

	if len(items) == 0 {
		for _, item := range supported {
			out.Items = append(out.Items, string(item))
		}

		out.Printer = t.printer.Name
		out.Message = fmt.Sprintf("%s can calibrate %s. Nothing was started.", t.printer.Name, joined(supported))

		return nil, out, nil
	}

	if err := t.client.DryRun().Calibrate(ctx, items...); err != nil {
		return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	summary := fmt.Sprintf("Calibrate %s on %s. The build plate must be empty: the printer moves and heats.",
		joined(items), t.printer.Name)
	if warning := modeWarning(t.printer, t.status); warning != "" {
		summary += " " + warning
	}

	token := in.Token
	in.Printer, in.Token = t.printer.Name, ""

	waiting, err := c.approve(req, approvalRequest{
		tool: "calibrate", printer: t.printer.Name, args: in, token: token, state: c.jobOf(t.printer.Name, t.status),
		summary: summary,
	})
	if err != nil {
		return nil, out, err
	}

	if waiting != nil {
		out.outcome = waiting.output

		return waiting.result, out, nil
	}

	out.outcome, err = c.send(ctx, t, "calibration of "+joined(items),
		func(ctx context.Context) error { return t.client.Calibrate(ctx, items...) })

	return nil, out, err
}

func profileViews(m bambu.Model, profiles []bambu.FlowProfile) []profileView {
	out := make([]profileView, len(profiles))

	for i, p := range profiles {
		out[i] = profileView{
			Index: p.Index, Name: clean(p.Name), FilamentID: clean(p.FilamentID), K: p.K, N: p.N,
			NozzleMM: p.Diameter, NozzleID: clean(p.NozzleID),
			NozzlePosition: p.NozzlePosition, NozzleSerial: clean(p.NozzleSerial),
		}
		if m.Extruders > 1 {
			out[i].Nozzle = m.ExtruderName(p.Extruder)
		}
	}

	return out
}

func (c *core) flowProfiles(
	ctx context.Context, _ *mcp.CallToolRequest, in profilesInput,
) (*mcp.CallToolResult, profilesOutput, error) {
	var out profilesOutput

	t, err := c.target(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	switch in.Action {
	case "", "list":
		return nil, out, c.listProfiles(ctx, t, in, &out)
	case "select":
		return nil, out, c.selectProfile(ctx, t, in, &out)
	default:
		return nil, out, fmt.Errorf("action must be list or select, not %q", clean(in.Action))
	}
}

func (c *core) listProfiles(ctx context.Context, t target, in profilesInput, out *profilesOutput) error {
	diameter, filament := in.NozzleMM, ""

	if in.AMSID != nil {
		slot := bambu.NewSlot(*in.AMSID, in.SlotID)

		tray, extruder, ok := printTray(t.status, slot)
		if !ok {
			return fmt.Errorf("%s reports no AMS slot or spool with ams_id %d and slot_id %d",
				t.printer.Name, *in.AMSID, in.SlotID)
		}

		if tray.FilamentID == "" {
			return fmt.Errorf("%s of %s has no filament set", slot, t.printer.Name)
		}

		filament = tray.FilamentID

		if diameter == 0 {
			diameter = slotDiameter(t.status, slot, extruder)
		}
	}

	profiles, err := t.client.FlowProfiles(ctx, diameter)
	if err != nil {
		return c.explain(t.printer, err)
	}

	if filament != "" {
		profiles = slices.DeleteFunc(profiles, func(p bambu.FlowProfile) bool { return p.FilamentID != filament })
	}

	out.Printer, out.Profiles = t.printer.Name, profileViews(t.model, profiles)
	out.Message = fmt.Sprintf("%s: %d stored profiles.", t.printer.Name, len(out.Profiles))

	return nil
}

// slotDiameter is the diameter of the nozzle a slot feeds, or else of the one
// on its extruder, the first one where that is unknown; zero when neither is
// known. On a direct rack the one on the head says nothing about another slot.
func slotDiameter(s bambu.Status, slot bambu.Slot, extruder *int) float64 {
	if d := s.NozzleDiameter(slot); d > 0 || directRack(s) {
		return d
	}

	feeds := 0
	if extruder != nil {
		feeds = *extruder
	}

	on, _ := s.Nozzle(feeds)

	return on.Diameter
}

func (c *core) selectProfile(ctx context.Context, t target, in profilesInput, out *profilesOutput) error {
	if err := t.readOnly(); err != nil {
		return err
	}

	if in.AMSID == nil || in.Profile == nil {
		return errors.New("say the slot (ams_id, slot_id) and the profile's index")
	}

	slot := bambu.NewSlot(*in.AMSID, in.SlotID)

	tray, extruder, ok := printTray(t.status, slot)
	if !ok {
		return fmt.Errorf("%s reports no AMS slot or spool with ams_id %d and slot_id %d",
			t.printer.Name, *in.AMSID, in.SlotID)
	}

	if !slot.Addressable() {
		return fmt.Errorf("%s is in a unit of a kind this server does not address; use the printer or Bambu Studio",
			slot)
	}

	chosen := bambu.FlowProfile{Index: *in.Profile}

	if *in.Profile >= 0 {
		diameter := slotDiameter(t.status, slot, extruder)

		profiles, err := t.client.FlowProfiles(ctx, diameter)
		if err != nil {
			return c.explain(t.printer, err)
		}

		profiles = slices.DeleteFunc(profiles, func(p bambu.FlowProfile) bool {
			return p.Index != *in.Profile || p.FilamentID != tray.FilamentID || p.Diameter != diameter ||
				(in.Position != nil && (p.NozzlePosition == nil || *p.NozzlePosition != *in.Position))
		})

		switch {
		case len(profiles) == 0:
			return fmt.Errorf("no profile %d for the filament and nozzle of %s; list the profiles with its ams_id",
				*in.Profile, slot)
		case len(profiles) > 1:
			return errors.New("several hotends have this profile; say which with nozzle_position")
		}

		chosen = profiles[0]
	}

	var err error
	out.outcome, err = c.send(ctx, t, fmt.Sprintf("flow profile %d for %s", chosen.Index, slot),
		func(ctx context.Context) error { return t.client.SelectFlowProfile(ctx, slot, chosen) })
	if err != nil {
		return err
	}

	out.Profiles = profileViews(t.model, []bambu.FlowProfile{chosen})
	if note := untriedNote(slot); note != "" {
		out.Warnings = append(out.Warnings, strings.TrimSpace(note))
	}

	if !c.awaitStatus(ctx, t.client, readBack, func(s bambu.Status) bool {
		after, _, ok := printTray(s, slot)

		return ok && after.FlowProfile != nil && *after.FlowProfile == chosen.Index
	}) {
		out.Warnings = append(out.Warnings, "the printer accepted the command but does not report the profile for the slot")
	}

	return nil
}
