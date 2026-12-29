package server

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/studio"
)

type slotInput struct {
	Printer  string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Action   string `json:"action" jsonschema:"set the slot's filament, reset it, or have the AMS read the spool's RFID tag again"`
	AMSID    int    `json:"ams_id" jsonschema:"as printer_status reports it; 255 is the external spool, 254 the left one"`
	SlotID   int    `json:"slot_id,omitempty" jsonschema:"slot within the unit, counted from 0"`
	Filament string `json:"filament,omitempty" jsonschema:"set only: a Bambu Studio filament preset, such as Bambu PETG HF or Generic PLA"`
	Color    string `json:"color,omitempty" jsonschema:"set only: #RRGGBB"`
	Token    string `json:"confirmation_token,omitempty" jsonschema:"set and reset: from the first call, only after the user agreed"`
}

func (c *core) addSlotTool() {
	addTool(c, toolSpec{
		name: "set_filament", title: "Set a slot's filament", effect: destroys,
		description: "Tell the printer which filament a slot holds, clear that, or read a spool's RFID tag again. " +
			"A spool with an RFID tag describes itself and cannot be set. set and reset need the user's confirmation; " +
			"read_rfid makes the AMS turn the spool. None of these loads filament into a nozzle; load_filament does.",
		enums: map[string][]string{"action": {"set", "reset", "read_rfid"}},
	}, c.setFilament)
}

type slotState struct {
	Job  jobState
	Tray bambu.Tray
	// Filament is what the slot is to be set to, as shown to the user.
	Filament bambu.SlotFilament
}

// slotChange is a change of what the printer knows about a slot.
type slotChange struct {
	// filament is what the slot is set to, zero when it is cleared.
	filament bambu.SlotFilament
	summary  string
	send     func(context.Context, *bambu.Client) error
	// shows reports whether the tray as reported has the change.
	shows func(bambu.Tray) bool
}

// settingSlot is the change of a slot to the filament that the arguments name.
func (c *core) settingSlot(
	t target, slot bambu.Slot, tray bambu.Tray, extruder *int, in slotInput,
) (slotChange, error) {
	where := fmt.Sprintf("%s of %s", slot, t.printer.Name)
	if tray.RFID {
		return slotChange{}, fmt.Errorf("the spool in %s has an RFID tag, which sets its filament", where)
	}

	wanted := strings.TrimSpace(in.Filament)
	if wanted == "" {
		return slotChange{}, errors.New("say the filament preset, such as Generic PLA; list_presets shows them")
	}

	// The printer takes a color as RRGGBBAA in upper case.
	color := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(in.Color), "#"))
	if len(color) == 6 {
		color += "FF"
	}

	if _, err := hex.DecodeString(color); err != nil || len(color) != 8 {
		return slotChange{}, fmt.Errorf("say the color as #RRGGBB, not %q", clean(in.Color))
	}

	library, machine, err := c.filamentPresets(t, extruder)
	if err != nil {
		return slotChange{}, err
	}

	name, err := library.Filament(machine, wanted)
	if err != nil {
		return slotChange{}, fmt.Errorf("choosing the filament preset: %w", err)
	}

	settings, err := library.FilamentSettings(name)
	if err != nil {
		return slotChange{}, fmt.Errorf("reading the preset: %w", err)
	}

	filament := bambu.SlotFilament{
		FilamentID: settings.FilamentID, SettingID: settings.SettingID, Type: settings.Type, Color: color,
		MinNozzleTemperature: settings.NozzleTempMin, MaxNozzleTemperature: settings.NozzleTempMax,
	}

	return slotChange{
		filament: filament,
		summary: fmt.Sprintf("Set %s to %s, color %s (now %s).", where, quoted(settings.Name), webColor(filament.Color),
			cmp.Or(strings.TrimSpace(materialText(tray.Type)+" "+colorText(tray.Color)), "nothing")),
		send: func(ctx context.Context, client *bambu.Client) error {
			return client.SetSlotFilament(ctx, slot, filament)
		},
		shows: func(tr bambu.Tray) bool {
			return tr.FilamentID == filament.FilamentID && strings.EqualFold(tr.Color, filament.Color)
		},
	}, nil
}

// clearingSlot is the removal of what the printer knows about a slot.
func clearingSlot(t target, slot bambu.Slot, tray bambu.Tray) slotChange {
	return slotChange{
		summary: fmt.Sprintf("Clear what %s knows about %s (now %s).", t.printer.Name, slot,
			cmp.Or(strings.TrimSpace(materialText(tray.Type)+" "+colorText(tray.Color)), "nothing")),
		send:  func(ctx context.Context, client *bambu.Client) error { return client.ResetSlot(ctx, slot) },
		shows: func(tr bambu.Tray) bool { return tr.Type == "" },
	}
}

func (c *core) setFilament(
	ctx context.Context, req *mcp.CallToolRequest, in slotInput,
) (*mcp.CallToolResult, outcome, error) {
	var out outcome

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	slot := bambu.NewSlot(in.AMSID, in.SlotID)

	tray, extruder, ok := printTray(t.status, slot)
	if !ok {
		return nil, out, fmt.Errorf("%s reports no AMS slot or spool with ams_id %d and slot_id %d",
			t.printer.Name, in.AMSID, in.SlotID)
	}

	if in.Action == "read_rfid" {
		out, err = c.send(ctx, t, "read the RFID tag of "+slot.String(),
			func(ctx context.Context) error { return t.client.ReadRFID(ctx, slot) })
		if note := untriedNote(slot); err == nil && note != "" {
			out.Warnings = append(out.Warnings, strings.TrimSpace(note))
		}

		return nil, out, err
	}

	// What would be refused is refused before the user is asked.
	if !slot.Addressable() {
		return nil, out, fmt.Errorf("%s is in a unit of a kind this server does not address; use the printer or Bambu Studio",
			slot)
	}

	switch busy := t.status.State.MayBeBusy(); {
	case busy && !t.status.SlotsEditableWhilePrinting:
		return nil, out, fmt.Errorf("%s does not change slots during a print", t.printer.Name)
	case busy && tray.InUse:
		return nil, out, fmt.Errorf("the print is using %s of %s", slot, t.printer.Name)
	}

	var change slotChange

	switch in.Action {
	case "set":
		change, err = c.settingSlot(t, slot, tray, extruder, in)
	case "reset":
		change = clearingSlot(t, slot, tray)
	default:
		err = fmt.Errorf("action must be set, reset or read_rfid, not %q", clean(in.Action))
	}

	if err != nil {
		return nil, out, err
	}

	// Remaining filament changes without anything else changing, and so does
	// what the nozzles hold, which the job stands for.
	tray.Remain, tray.InUse = nil, false

	token := in.Token
	in.Printer, in.Token = t.printer.Name, ""

	// Before asking, so that no confirmation is wasted.
	if err := change.send(ctx, t.client.DryRun()); err != nil {
		return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	waiting, err := c.approve(req, approvalRequest{
		tool: "set_filament", printer: t.printer.Name, args: in, summary: change.summary + untriedNote(slot), token: token,
		state: slotState{Job: c.jobOf(t.printer.Name, t.status), Tray: tray, Filament: change.filament},
	})
	if err != nil {
		return nil, out, err
	}

	if waiting != nil {
		return waiting.result, waiting.output, nil
	}

	send := func(ctx context.Context) error { return change.send(ctx, t.client) }
	if out, err = c.send(ctx, t, in.Action+" "+slot.String(), send); err != nil {
		return nil, out, err
	}

	if !c.awaitStatus(ctx, t.client, readBack, func(s bambu.Status) bool {
		after, _, ok := printTray(s, slot)

		return ok && change.shows(after)
	}) {
		out.Warnings = append(out.Warnings, "the printer accepted the command but does not report the change yet; "+
			"check printer_status")
	}

	return nil, out, nil
}

// filamentPresets returns Bambu Studio's presets and the name of the one for
// the nozzle of the printer that the extruder feeds.
func (c *core) filamentPresets(t target, extruder *int) (*studio.Library, string, error) {
	app, err := c.studioApp()
	if err != nil {
		return nil, "", c.explain(t.printer, err)
	}

	library, err := app.Library()
	if err != nil {
		return nil, "", fmt.Errorf("reading Bambu Studio's presets: %w", err)
	}

	// A slot that feeds no known nozzle takes the presets of the first one.
	feeds := 0
	if extruder != nil {
		feeds = *extruder
	}

	on, _ := t.status.Nozzle(feeds)

	// Bambu Studio names its printer presets after the full product name.
	machine, err := library.Machine("Bambu Lab "+t.model.Name, on.Diameter)
	if err != nil {
		return nil, "", fmt.Errorf("finding the presets of %s: %w", t.printer.Name, err)
	}

	return library, machine.Name, nil
}
