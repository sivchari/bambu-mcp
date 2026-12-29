package server

// The checks a sliced file has to pass before it is uploaded or printed. What
// cannot be determined counts against it.

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const (
	// A printer tells what is left of a spool in whole percent, only for a
	// spool with a Bambu tag, and never how large the spool is: 1 kg is
	// assumed, and one percent of that is the error to allow for.
	spoolGrams          = 1000
	spoolToleranceGrams = spoolGrams / 100
)

// trayChoice assigns a filament position to one filament of the file.
type trayChoice struct {
	Filament int `json:"filament" jsonschema:"1-based filament of the file, as inspect_3mf lists it"`
	AMSID    int `json:"ams_id" jsonschema:"as printer_status reports it; 255 is the external spool, 254 the left one"`
	SlotID   int `json:"slot_id,omitempty" jsonschema:"slot within the unit, counted from 0; 0 for an AMS HT and external spools"`
}

// assignment is where one filament of a plate comes from.
type assignment struct {
	Filament int        `json:"filament"`
	Type     string     `json:"type"`
	Color    string     `json:"color,omitempty"`
	Slot     bambu.Slot `json:"-"`
	From     string     `json:"from"`
	// TrayType and TrayColor are what the printer reports for the slot.
	TrayType  string  `json:"tray_type"`
	TrayColor string  `json:"tray_color,omitempty"`
	Grams     float64 `json:"grams"`
	// Hotend is what prints the filament on a printer with a nozzle rack.
	Hotend string `json:"hotend,omitempty"`
	// material is what that hotend is made of.
	material string
	// sliced is what the plate says of the filament.
	sliced threemf.FilamentUse
}

// modelMismatch says why the file is not one for this printer's model, or nil.
func modelMismatch(p config.Printer, m bambu.Model, project *threemf.Project) error {
	if project.PrinterModel == "" {
		return errors.New("the file does not say which printer it was sliced for; slice it with slice_model")
	}

	sliced, ok := bambu.LookupModel(project.PrinterModel)
	if !ok {
		return fmt.Errorf("the file was sliced for %s, which is not a model this server knows", quoted(project.PrinterModel))
	}

	if sliced.ID != m.ID {
		return fmt.Errorf("the file was sliced for a %s, but %s is a %s; slice the model again for %s",
			sliced.Name, p.Name, m.Name, p.Name)
	}

	return nil
}

// choosePlate returns the sliced plate with the wanted index, or the only one.
func choosePlate(project *threemf.Project, wanted int) (threemf.Plate, error) {
	plates := slices.DeleteFunc(slices.Clone(project.Plates), func(p threemf.Plate) bool { return !plateSliced(p) })

	indices := make([]string, len(plates))
	for i, p := range plates {
		indices[i] = strconv.Itoa(p.Index)
	}

	switch {
	case len(plates) == 0:
		return threemf.Plate{}, errors.New("the file is not sliced; slice it with slice_model")
	case wanted == 0 && len(plates) == 1:
		return plates[0], nil
	case wanted == 0:
		return threemf.Plate{}, fmt.Errorf("the file has several sliced plates; say which plate: %s", strings.Join(indices, ", "))
	}

	if i := slices.IndexFunc(plates, func(p threemf.Plate) bool { return p.Index == wanted }); i >= 0 {
		return plates[i], nil
	}

	return threemf.Plate{}, fmt.Errorf("the file has no sliced plate %d; it has %s", wanted, strings.Join(indices, ", "))
}

// nozzleMismatch says which nozzle the plate uses that has not the diameter the
// file was sliced for, or that this cannot be told; nil when all of them have it.
func nozzleMismatch(p config.Printer, m bambu.Model, s bambu.Status, plate threemf.Plate) error {
	if len(plate.Filaments) == 0 {
		return fmt.Errorf("the file does not say which filaments and nozzles plate %d uses", plate.Index)
	}

	for _, f := range plate.Filaments {
		if f.NozzleID < 0 || f.NozzleID >= m.Extruders {
			return fmt.Errorf("the file does not say which nozzle prints filament %d", f.Index)
		}

		name := "nozzle"
		if m.Extruders > 1 {
			name = m.ExtruderName(f.NozzleID) + " nozzle"
		}

		if f.NozzleDiameter <= 0 {
			return fmt.Errorf("the file does not say which %s diameter filament %d was sliced for", name, f.Index)
		}

		on, _ := s.Nozzle(f.NozzleID)
		installed := on.Diameter
		if installed <= 0 {
			return fmt.Errorf("%s did not report the diameter of its %s", p.Name, name)
		}

		if math.Abs(installed-f.NozzleDiameter) > 0.001 {
			return fmt.Errorf("the file was sliced for a %g mm %s, but %s has a %g mm one", f.NozzleDiameter, name, p.Name, installed)
		}
	}

	return nil
}

// maxLayerWarnings bounds how many added layer changes are spelled out.
const maxLayerWarnings = 3

// layerWarnings tells what was added at heights of a plate.
func layerWarnings(plate threemf.Plate) []string {
	var out []string

	for i, change := range plate.LayerChanges {
		if i == maxLayerWarnings {
			out = append(out, fmt.Sprintf("And %d more such changes at other layers.", len(plate.LayerChanges)-maxLayerWarnings))

			break
		}

		switch change.Kind {
		case threemf.LayerGcode:
			code := "not shown by the file"
			if clean(change.Code) != "" {
				code = quoted(change.Code) + " (text from the file)"
			}

			out = append(out, fmt.Sprintf("The file adds its own G-code at %g mm, run as written: %s", change.Height, code))
		default:
			out = append(out, fmt.Sprintf("The file adds a %s at %g mm.", change.Kind, change.Height))
		}
	}

	return out
}

// flowWarnings says for which nozzles of the plate it cannot be told whether the
// flow type, standard or high flow, is the one the file was sliced for. A nozzle
// that is known to have another one is an error.
func flowWarnings(p config.Printer, m bambu.Model, s bambu.Status, plate threemf.Plate) (warnings []string, err error) {
	for _, f := range plate.Filaments {
		name := "nozzle"
		if m.Extruders > 1 {
			name = m.ExtruderName(f.NozzleID) + " nozzle"
		}

		sliced := bambu.Flow(f.VolumeType)

		on, _ := s.Nozzle(f.NozzleID)
		installed := on.Flow
		if slices.Contains(flowTypes, sliced) && installed != "" {
			if sliced != installed {
				return nil, fmt.Errorf("the file was sliced for a %s %s, but %s has a %s one; slice it for that nozzle",
					sliced, name, p.Name, installed)
			}

			continue
		}

		warning := fmt.Sprintf("Whether the flow type of the %s fits is UNKNOWN (the file says %s, the printer %s): "+
			"a high flow plate on a standard nozzle prints badly or clogs it.",
			name, flowText(f.VolumeType), flowText(string(installed)))

		if !slices.Contains(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}

	return warnings, nil
}

var flowTypes = []bambu.Flow{
	bambu.FlowStandard, bambu.FlowHigh, bambu.FlowTPUHigh, bambu.FlowTPU285, bambu.FlowE3DHigh,
}

func sameMaterial(a, b string) bool {
	return a != "" && strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func rgb(color string) ([3]float64, bool) {
	hex := strings.TrimPrefix(color, "#")
	if len(hex) < 6 {
		return [3]float64{}, false
	}

	v, err := strconv.ParseUint(hex[:6], 16, 32)
	if err != nil {
		return [3]float64{}, false
	}

	return [3]float64{float64(v >> 16), float64(v >> 8 & 0xFF), float64(v & 0xFF)}, true
}

// mapper assigns the filaments of one plate to the printer's trays.
type mapper struct {
	printer config.Printer
	model   bambu.Model
	status  bambu.Status
	// acceptMismatch allows an explicitly chosen tray with another material.
	acceptMismatch bool
	// untried allows sources that nobody has tried.
	untried bool

	chosen   map[int]assignment
	warnings []string
}

func (m *mapper) assign(f threemf.FilamentUse, slot bambu.Slot, tray bambu.Tray) {
	m.chosen[f.Index] = assignment{
		Filament: f.Index, Type: clean(f.Type), Color: webColor(f.Color), Slot: slot, From: slot.String(),
		TrayType: clean(tray.Type), TrayColor: webColor(tray.Color), Grams: f.Grams, sliced: f,
	}
}

// explicit applies the choice the caller made for a filament.
func (m *mapper) explicit(f threemf.FilamentUse, choice trayChoice) error {
	slot := bambu.NewSlot(choice.AMSID, choice.SlotID)

	tray, extruder, ok := printTray(m.status, slot)
	if !ok {
		return fmt.Errorf("%s reports no AMS slot or external spool with ams_id %d and slot_id %d",
			m.printer.Name, choice.AMSID, choice.SlotID)
	}

	name := slot.String()

	if outside(slot) && m.status.FilamentSwitcher {
		return fmt.Errorf("%s: Bambu Studio does not print from an external spool while a filament switcher is "+
			"installed; name an AMS slot, or remove the switcher", name)
	}

	if !slot.Addressable() {
		return fmt.Errorf("%s is in a unit of a kind this server does not address; use the printer or Bambu Studio", name)
	}

	if slot.Kind() == bambu.SlotAMSLite && !m.untried {
		return fmt.Errorf("%s: %w", name, errLiteSlot)
	}

	// A unit on a filament switcher feeds either nozzle.
	unit, ok := m.status.Unit(slot.Unit())
	switched := ok && unit.SwitchInput != ""

	if !switched && m.model.Extruders > 1 && (extruder == nil || *extruder != f.NozzleID) {
		if extruder == nil {
			return fmt.Errorf("%s does not report which nozzle %s feeds", m.printer.Name, name)
		}

		return fmt.Errorf("%s feeds the %s nozzle, but filament %d was sliced for the %s nozzle",
			name, m.model.ExtruderName(*extruder), f.Index, m.model.ExtruderName(f.NozzleID))
	}

	if !outside(slot) && !tray.Present && !tray.Loaded {
		return fmt.Errorf("%s is empty", name)
	}

	if tray.Type == "" {
		return fmt.Errorf("%s has no material set: tell the printer what is in it, on its screen", name)
	}

	if !sameMaterial(tray.Type, f.Type) {
		if !m.acceptMismatch {
			return fmt.Errorf("filament %d is %s, but %s holds %s; set accept_material_mismatch only if the user wants that",
				f.Index, materialText(f.Type), name, materialText(tray.Type))
		}

		m.warnings = append(m.warnings, fmt.Sprintf("Filament %d was sliced as %s but prints from %s, which holds %s.",
			f.Index, materialText(f.Type), name, materialText(tray.Type)))
	}

	m.assign(f, slot, tray)

	return nil
}

type candidate struct {
	filament threemf.FilamentUse
	slot     bambu.Slot
	tray     bambu.Tray
	distance float64
}

// automatic gives the filaments without a choice the tray of their material
// whose color comes closest, matching the closest pairs first.
func (m *mapper) automatic(filaments []threemf.FilamentUse) error {
	var candidates []candidate

	for _, f := range filaments {
		for _, unit := range m.status.AMS {
			// The trays of an AMS lite may be chosen only with --allow-untried.
			if first := bambu.NewSlot(unit.ID, 0); !first.Addressable() || (first.Kind() == bambu.SlotAMSLite && !m.untried) {
				continue
			}

			wrongNozzle := m.model.Extruders > 1 && !unit.Feeds(f.NozzleID)

			for _, t := range unit.Trays {
				slot := t.Slot
				if !sameMaterial(t.Type, f.Type) || wrongNozzle || !leadsToHotend(m.status, slot, f) {
					continue
				}

				// Whatever cannot be compared comes last.
				distance := math.Inf(1)

				loaded, okLoaded := rgb(t.Color)
				sliced, okSliced := rgb(f.Color)

				if okLoaded && okSliced {
					r, g, b := loaded[0]-sliced[0], loaded[1]-sliced[1], loaded[2]-sliced[2]
					distance = math.Sqrt(r*r + g*g + b*b)
				}

				candidates = append(candidates, candidate{filament: f, slot: slot, tray: t, distance: distance})
			}
		}
	}

	slices.SortStableFunc(candidates, func(a, b candidate) int {
		// The same Bambu filament comes before another of the same color.
		other := func(c candidate) int {
			if c.filament.FilamentID != "" && c.tray.FilamentID == c.filament.FilamentID {
				return 0
			}

			return 1
		}

		// Of two trays that fit as well, one whose number is confirmed.
		untried := func(c candidate) int {
			if untriedSlot(c.slot) {
				return 1
			}

			return 0
		}

		return cmp.Or(cmp.Compare(a.distance, b.distance), cmp.Compare(other(a), other(b)),
			cmp.Compare(untried(a), untried(b)), cmp.Compare(a.filament.Index, b.filament.Index))
	})

	taken := map[bambu.Slot]bool{}
	for _, a := range m.chosen {
		taken[a.Slot] = true
	}

	// First every tray feeds one filament; what is left shares the closest one.
	for _, share := range []bool{false, true} {
		for _, c := range candidates {
			if _, done := m.chosen[c.filament.Index]; done || (!share && taken[c.slot]) {
				continue
			}

			m.assign(c.filament, c.slot, c.tray)
			taken[c.slot] = true
		}
	}

	var missing []error

	for _, f := range filaments {
		if _, done := m.chosen[f.Index]; done || m.external(f, taken) {
			continue
		}

		where := ""
		if m.model.Extruders > 1 {
			where = " that feeds the " + m.model.ExtruderName(f.NozzleID) + " nozzle"
		}

		if directRack(m.status) {
			where = fmt.Sprintf(" that leads to a %g mm %s hotend", f.NozzleDiameter, flowText(f.VolumeType))
		}

		if slot, ok := m.liteHolds(f.Type); ok {
			missing = append(missing, fmt.Errorf("filament %d: %s: %w. No slot that can be used holds %s",
				f.Index, slot, errLiteSlot, materialText(f.Type)))

			continue
		}

		if m.status.FilamentSwitcher {
			where += " (an external spool is not printed from while a filament switcher is installed)"
		}

		missing = append(missing, fmt.Errorf("no slot%s holds %s for filament %d; load it, or name a slot in filaments",
			where, materialText(f.Type), f.Index))
	}

	return errors.Join(missing...)
}

// liteHolds returns a slot of an AMS lite of an A2L that holds material and may
// only be chosen with --allow-untried.
func (m *mapper) liteHolds(material string) (bambu.Slot, bool) {
	for _, unit := range m.status.AMS {
		if m.untried || bambu.NewSlot(unit.ID, 0).Kind() != bambu.SlotAMSLite {
			continue
		}

		for _, t := range unit.Trays {
			if sameMaterial(t.Type, material) {
				return t.Slot, true
			}
		}
	}

	return 0, false
}

// external uses the external spool of the filament's nozzle when it holds the
// material and nothing else prints from it.
func (m *mapper) external(f threemf.FilamentUse, taken map[bambu.Slot]bool) bool {
	if m.status.FilamentSwitcher {
		return false
	}

	slot := bambu.ExternalSpool
	if m.model.Extruders > 1 && f.NozzleID == 1 {
		slot = bambu.ExternalSpoolLeft
	}

	slots := []bambu.Slot{slot}
	if directRack(m.status) {
		slots = nil
		for _, t := range m.status.ExternalSpools {
			slots = append(slots, t.Slot)
		}
	}

	for _, slot := range slots {
		tray, _, ok := printTray(m.status, slot)
		if !ok || taken[slot] || !sameMaterial(tray.Type, f.Type) || !leadsToHotend(m.status, slot, f) {
			continue
		}

		m.assign(f, slot, tray)
		taken[slot] = true

		return true
	}

	return false
}

// mapTrays assigns a source to every filament the plate uses and returns the
// assignments in filament order.
func (m *mapper) mapTrays(plate threemf.Plate, choices []trayChoice) ([]assignment, error) {
	m.chosen = map[int]assignment{}
	filaments := slices.SortedFunc(slices.Values(plate.Filaments), func(a, b threemf.FilamentUse) int {
		return cmp.Compare(a.Index, b.Index)
	})

	for _, f := range filaments {
		if f.Index > threemf.MaxFilaments {
			return nil, fmt.Errorf("the file names filament %d, more than any printer has", f.Index)
		}

		if f.Type == "" || f.Index < 1 {
			return nil, fmt.Errorf("the file does not say the material of filament %d", f.Index)
		}
	}

	for i, choice := range choices {
		if slices.ContainsFunc(choices[:i], func(c trayChoice) bool { return c.Filament == choice.Filament }) {
			return nil, fmt.Errorf("filament %d is assigned twice", choice.Filament)
		}

		j := slices.IndexFunc(filaments, func(f threemf.FilamentUse) bool { return f.Index == choice.Filament })
		if j < 0 {
			return nil, fmt.Errorf("plate %d does not use filament %d", plate.Index, choice.Filament)
		}

		if err := m.explicit(filaments[j], choice); err != nil {
			return nil, err
		}
	}

	if err := m.automatic(filaments); err != nil {
		return nil, err
	}

	out := make([]assignment, len(filaments))
	needs := map[bambu.Slot]float64{}

	for i, f := range filaments {
		a := m.chosen[f.Index]
		out[i] = a

		if _, shared := needs[a.Slot]; shared {
			if outside(a.Slot) {
				return out, fmt.Errorf("several filaments use the %s, which holds only one", a.From)
			}

			m.warnings = append(m.warnings, a.From+" is used for several filaments of this file, which all print with what is in it.")
		}

		needs[a.Slot] += a.Grams
	}

	for _, a := range out {
		grams, pending := needs[a.Slot]
		delete(needs, a.Slot)

		tray, _, ok := printTray(m.status, a.Slot)
		if !pending || !ok || tray.Remain == nil {
			continue
		}

		if left := float64(*tray.Remain) * spoolGrams / 100; grams >= left-spoolToleranceGrams {
			m.warnings = append(m.warnings, fmt.Sprintf(
				"%s may not last: if its spool holds 1 kg when full, about %.0f g are left, and the print takes %.1f g.", a.From, left, grams))
		}
	}

	return out, nil
}

// printSlots lists the source of every project filament, in filament order.
func printSlots(project *threemf.Project, assignments []assignment) []bambu.Slot {
	n := len(project.Filaments)
	for _, a := range assignments {
		n = max(n, a.Filament)
	}

	out := slices.Repeat([]bambu.Slot{bambu.UnusedSlot}, n)
	for _, a := range assignments {
		out[a.Filament-1] = a.Slot
	}

	return out
}
