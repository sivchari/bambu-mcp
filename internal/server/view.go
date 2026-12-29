package server

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// printerView is the compact status of one printer.
type printerView struct {
	Name  string `json:"name"`
	Model string `json:"printer_model"`
	// Error says why nothing else is known.
	Error string `json:"error,omitempty"`

	State string `json:"state,omitempty"`
	Job   string `json:"job,omitempty"`
	Stage string `json:"stage,omitempty"`

	ProgressPercent  *int   `json:"progress_percent,omitempty"`
	Layer            int    `json:"layer,omitempty"`
	TotalLayers      int    `json:"total_layers,omitempty"`
	RemainingMinutes int    `json:"remaining_minutes,omitempty"`
	Speed            string `json:"speed,omitempty"`

	Nozzles []nozzleView     `json:"nozzles,omitempty"`
	Bed     *temperatureView `json:"bed,omitempty"`
	Chamber *temperatureView `json:"chamber,omitempty"`
	Fans    *fanView         `json:"fans_percent,omitempty"`
	Light   string           `json:"light,omitempty"`

	Filaments []trayView  `json:"filaments,omitempty"`
	Rack      *rackView   `json:"nozzle_rack,omitempty"`
	Errors    []errorView `json:"errors,omitempty"`
	// InternalCodes are the HMS codes that Bambu Studio hides from its users.
	InternalCodes []string `json:"internal_codes,omitempty" jsonschema:"HMS codes the printer reports that Bambu Studio marks as internal and does not show to users; they need no action by themselves"`

	// Mode is only there when the printer is set up for something other than 3D
	// printing.
	Mode   string `json:"mode,omitempty" jsonschema:"set up for laser or cutting work instead of 3D printing"`
	Module string `json:"module,omitempty" jsonschema:"laser or cutter module the printer reports as mounted"`

	FilamentSwitcher bool `json:"filament_switcher,omitempty" jsonschema:"a filament switcher is installed: the slots of units on its inputs feed either nozzle"`

	// DoorOpen is only there on a printer that has a door sensor.
	DoorOpen       *bool     `json:"door_open,omitempty"`
	AirDuctMode    string    `json:"air_duct_mode,omitempty"`
	FilamentBackup string    `json:"filament_backup,omitempty"`
	AMS            []amsView `json:"ams,omitempty"`
	// ResumeOnPrinter reports a print that can only be continued at the printer.
	ResumeOnPrinter bool `json:"resume_on_printer_only,omitempty"`
	// Warnings say where the printer does not do what was asked of it.
	Warnings []string `json:"warnings,omitempty"`
	// ErrorNote says why the errors have no text.
	ErrorNote string `json:"error_note,omitempty" jsonschema:"there are no texts for the errors of this printer's series, and how to get them"`

	DeveloperMode string `json:"developer_mode,omitempty"`
	// Storage is the state of the USB stick or SD card.
	Storage string `json:"storage,omitempty"`
	// Incomplete reports that the printer has not sent a full status, so fields
	// may be missing.
	Incomplete bool `json:"incomplete,omitempty"`
}

type fanView struct {
	Part      *int `json:"part,omitempty"`
	Aux       *int `json:"aux,omitempty"`
	Chamber   *int `json:"chamber,omitempty"`
	Heatbreak *int `json:"heatbreak,omitempty"`
}

type temperatureView struct {
	Current float64 `json:"current"`
	Target  float64 `json:"target"`
}

type nozzleView struct {
	// Nozzle is right or left on printers with two nozzles, auxiliary or main
	// on an X2D.
	Nozzle     string  `json:"nozzle,omitempty"`
	Current    float64 `json:"current"`
	Target     float64 `json:"target"`
	DiameterMM float64 `json:"nozzle_mm,omitempty"`
	Material   string  `json:"material,omitempty"`
	ActiveHead bool    `json:"active,omitempty"`
	LoadedSlot string  `json:"loaded_slot,omitempty"`
}

type trayView struct {
	// Slot is the name people use; ams_id and slot_id address it in tools.
	Slot   string `json:"slot"`
	AMSID  int    `json:"ams_id"`
	SlotID int    `json:"slot_id"`
	// Feeds is the nozzle the slot feeds, on printers with two.
	Feeds         string `json:"feeds,omitempty"`
	Empty         bool   `json:"empty,omitempty"`
	Type          string `json:"type,omitempty"`
	Name          string `json:"name,omitempty"`
	Color         string `json:"color,omitempty"`
	RemainPercent *int   `json:"remain_percent,omitempty"`
	HumidityLevel *int   `json:"ams_humidity_level,omitempty"`
}

// amsView is an AMS unit; its slots are listed with the filaments.
type amsView struct {
	Name        string      `json:"name"`
	AMSID       int         `json:"ams_id"`
	Type        string      `json:"type,omitempty"`
	SwitchInput string      `json:"switch_input,omitempty" jsonschema:"input of the filament switcher the unit is on"`
	CanDry      bool        `json:"can_dry,omitempty" jsonschema:"dry_filament can dry the spools of this unit"`
	Drying      *dryingView `json:"drying,omitempty"`
}

// dryingView is a drying under way.
type dryingView struct {
	MinutesLeft *int   `json:"minutes_left,omitempty"`
	Temperature int    `json:"temperature,omitempty"`
	Filament    string `json:"filament,omitempty"`
}

// unitName is the name people use for an AMS unit.
func unitName(id int) string {
	name, _, _ := strings.Cut(bambu.NewSlot(id, 0).String(), " slot ")

	return name
}

// units lists the AMS units that say what they are, are drying or are on a
// filament switcher.
func units(s bambu.Status) []amsView {
	var out []amsView

	for _, unit := range s.AMS {
		v := amsView{Name: unitName(unit.ID), AMSID: unit.ID, SwitchInput: strings.ToUpper(unit.SwitchInput)}
		if unit.Type != bambu.AMSUnknown {
			v.Type = unit.Type.String()
		}

		if d := unit.Drying; d != nil {
			v.CanDry = unit.CanDry()

			if d.Running() || (d.MinutesLeft != nil && *d.MinutesLeft > 0) {
				v.Drying = &dryingView{MinutesLeft: d.MinutesLeft, Temperature: d.Temperature, Filament: clean(d.Filament)}
			}
		}

		if v.Type != "" || v.Drying != nil || v.SwitchInput != "" {
			out = append(out, v)
		}
	}

	return out
}

type errorView struct {
	Code     string `json:"code"`
	Kind     string `json:"kind"`
	Severity string `json:"severity,omitempty"`
	Text     string `json:"text,omitempty"`
	// Internal is only set on a print error. It stays listed, because it can be
	// why a print is paused or failed.
	Internal bool `json:"internal,omitempty" jsonschema:"Bambu Studio marks this print error as internal and shows no message for it; a paused or failed print is still paused or failed"`
}

// describeFunc returns Bambu's text for an error code, or nothing. internal
// reports a code that Bambu Studio hides from its users.
type describeFunc func(code string) (text string, internal bool)

// speedNames are the speed profiles the tools take and report, each at its
// level.
var speedNames = []string{
	"", bambu.SpeedSilent.String(), bambu.SpeedStandard.String(), bambu.SpeedSport.String(), bambu.SpeedLudicrous.String(),
}

// trays lists every filament position of the printer.
func trays(s bambu.Status, m bambu.Model) []trayView {
	var out []trayView

	view := func(slot bambu.Slot, t bambu.Tray, feeds *int, humidity *int) trayView {
		v := trayView{
			Slot: slot.String(), AMSID: slot.Unit(), SlotID: slot.Tray(),
			Empty: !t.Loaded && !t.Present, Type: clean(t.Type), Name: clean(t.SubBrand), Color: webColor(t.Color),
			RemainPercent: t.Remain, HumidityLevel: humidity,
		}
		if m.Extruders > 1 && feeds != nil {
			v.Feeds = m.ExtruderName(*feeds)
		}

		return v
	}

	for _, unit := range s.AMS {
		for _, t := range unit.Trays {
			tray := view(t.Slot, t, unit.Extruder, unit.HumidityLevel)
			if unit.SwitchInput != "" {
				tray.Feeds = "either"
			}

			out = append(out, tray)
		}
	}

	for _, t := range s.ExternalSpools {
		feeds := bambu.ExternalSpool.Unit() - t.Slot.Unit()
		v := view(t.Slot, t, &feeds, nil)
		// Nothing detects a spool outside the AMS.
		v.Empty = false
		if directRack(s) {
			v.Slot = holderName(t.Slot)
		}

		out = append(out, v)
	}

	return out
}

// summarize builds the compact view of a status.
func summarize(p config.Printer, s bambu.Status, describe describeFunc) printerView {
	m := p.BambuModel()
	v := printerView{
		Name: p.Name, Model: m.Name,
		State: clean(string(s.State)), Job: clean(s.Job.Name),
		ProgressPercent: &s.Progress, Layer: s.Layer, TotalLayers: s.TotalLayers,
		RemainingMinutes: int(s.Remaining / time.Minute),
		Bed:              &temperatureView{Current: s.Bed.Current, Target: s.Bed.Target},
		DeveloperMode:    s.DeveloperMode.String(), Storage: s.Storage.String(), Incomplete: !s.Complete,
		Filaments: trays(s, m), Rack: rackOf(s), Module: string(s.Module), FilamentSwitcher: s.FilamentSwitcher,
	}

	if s.Speed >= 0 && int(s.Speed) < len(speedNames) {
		v.Speed = speedNames[s.Speed]
	}

	if s.Mode != bambu.ModeFDM {
		v.Mode = string(s.Mode)
	}

	if v.Job == "" {
		v.Job = clean(s.Job.File)
	}

	if s.Stage != nil && s.State.Busy() {
		v.Stage = s.Stage.Name
		if v.Stage == "" {
			v.Stage = fmt.Sprintf("stage %d", s.Stage.ID)
		}
	}

	if s.Chamber != nil {
		v.Chamber = &temperatureView{Current: s.Chamber.Current, Target: s.Chamber.Target}
	}

	// A printer reports the older fan fields of fans it does not have.
	fans := s.Fans
	if m.Known() && !m.Fans.Aux {
		fans.Aux = nil
	}

	if m.Known() && !m.Fans.Chamber {
		fans.Chamber = nil
	}

	if fans != (bambu.FanSpeeds{}) {
		v.Fans = &fanView{Part: fans.Part, Aux: fans.Aux, Chamber: fans.Chamber, Heatbreak: fans.Heatbreak}
	}

	if s.Light != nil {
		v.Light = map[bool]string{true: "on", false: "off"}[*s.Light]
	}

	for _, n := range s.Nozzles {
		nozzle := nozzleView{
			Current: n.Temperature.Current, Target: n.Temperature.Target,
			DiameterMM: n.Diameter, Material: clean(n.Material),
		}

		if len(s.Nozzles) > 1 {
			nozzle.Nozzle, nozzle.ActiveHead = m.ExtruderName(n.Extruder), n.Active
		}

		if n.Slot != nil && *n.Slot != bambu.UnusedSlot {
			nozzle.LoadedSlot = n.Slot.String()
		}

		v.Nozzles = append(v.Nozzles, nozzle)
	}

	v.DoorOpen, v.AMS = s.DoorOpen, units(s)
	v.AirDuctMode = s.Settings[bambu.SettingAirDuct].Value
	v.FilamentBackup = s.Settings[bambu.SettingFilamentBackup].Value
	v.ResumeOnPrinter = s.ResumeOnPrinter && s.State == bambu.StatePause

	v.Errors, v.InternalCodes = errorsOf(s, describe)

	return v
}

// errorsOf lists the errors of a status, and apart from them the HMS codes that
// describe reports as internal.
func errorsOf(s bambu.Status, describe describeFunc) (out []errorView, internal []string) {
	if s.PrintError != nil {
		text, hidden := describe(s.PrintError.ID)
		out = append(out, errorView{Code: s.PrintError.ID, Kind: "print_error", Text: clean(text), Internal: hidden})
	}

	for _, h := range s.HMS {
		if slices.Contains(internal, h.ID) || slices.ContainsFunc(out, func(e errorView) bool { return e.Code == h.ID }) {
			continue
		}

		text, hidden := describe(h.ID)
		if hidden {
			internal = append(internal, h.ID)

			continue
		}

		out = append(out, errorView{Code: h.ID, Kind: "hms", Severity: h.Severity, Text: cleanTo(text, maxMessage)})
	}

	return out, internal
}
