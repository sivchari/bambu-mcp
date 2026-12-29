package server

// Printers with a nozzle rack. The library decides whether a print may be sent;
// this file turns a sliced plate into its question, shows the user the answer
// and describes the rack.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const (
	// untriedHelp names the switch for untried print paths.
	untriedHelp = "--allow-untried"

	// firstTrayOfLite is the number Bambu Studio gives the first tray of the
	// AMS lite of an A2L.
	firstTrayOfLite = 24

	rackWarning = "Starting a print on a printer with a nozzle rack from here is untried: it is not confirmed " +
		"on hardware. Watch the start and stop the print at once if the nozzle does not touch the plate."
)

// outside reports a spool that feeds from outside of every unit.
func outside(s bambu.Slot) bool {
	return s.Kind() == bambu.SlotExternal || s.Kind() == bambu.SlotHolder
}

// holderName names a spool outside of a direct rack as one of its holders, which
// the two external spools are too.
func holderName(s bambu.Slot) string {
	return fmt.Sprintf("external holder %d", bambu.ExternalSpool.Unit()-s.Unit()+1)
}

func directRack(s bambu.Status) bool { return s.Rack != nil && s.Rack.Kind == bambu.RackDirect }

// printTray returns the tray of a slot, when the printer has the slot, and the
// extruder it feeds when that is known.
func printTray(s bambu.Status, slot bambu.Slot) (tray bambu.Tray, extruder *int, ok bool) {
	tray, ok = s.Tray(slot)

	switch {
	case !ok:
	case slot.Kind() == bambu.SlotExternal:
		extruder = new(bambu.ExternalSpool.Unit() - slot.Unit())
	default:
		// A holder outside of the rack is in no unit, and has no extruder.
		unit, _ := s.Unit(slot.Unit())
		extruder = unit.Extruder
	}

	return tray, extruder, ok
}

// errLiteSlot is why a slot of the AMS lite of an A2L is not printed from
// without --allow-untried.
var errLiteSlot = errors.New("printing from the AMS lite of an A2L is untried, because sources disagree on how " +
	"its trays are numbered and another spool could feed; print from another source, or, only if the user wants to try " +
	"it, restart the server with " + untriedHelp)

// leadsToHotend reports whether a slot can print f as far as hotends go: on a
// direct rack the slot's hotend has to be the one the plate was sliced for.
func leadsToHotend(s bambu.Status, slot bambu.Slot, f threemf.FilamentUse) bool {
	if !directRack(s) {
		return true
	}

	return slices.ContainsFunc(s.Rack.Hotends, func(h bambu.Hotend) bool {
		return h.Installed && len(h.Problems) == 0 && slices.Contains(h.FedBy, slot) &&
			math.Abs(h.Diameter-f.NozzleDiameter) <= 0.001 && string(h.Flow) == f.VolumeType
	})
}

// rackSlicing is what a plate asks of the hotends.
func rackSlicing(plate threemf.Plate) (bambu.RackSlicing, error) {
	out := bambu.RackSlicing{
		Changes: plate.FilamentChanges, DynamicNozzleMap: plate.DynamicNozzleMap, MixedDiameters: plate.MixedDiameterMode,
	}

	if len(plate.Filaments) == 0 {
		return out, fmt.Errorf("the file does not say which filaments and nozzles plate %d uses", plate.Index)
	}

	for _, f := range plate.Filaments {
		if f.SeveralNozzles {
			return out, fmt.Errorf("the file prints filament %d on more than one nozzle, which is not supported on a "+
				"nozzle rack; use open_in_bambu_studio", f.Index)
		}

		out.Filaments = append(out.Filaments, bambu.SlicedFilament{
			Number: f.Index, Extruder: f.NozzleID, Nozzle: f.NozzleGroup,
			Diameter: f.NozzleDiameter, Flow: bambu.Flow(f.VolumeType),
		})
	}

	return out, nil
}

// planRack has the library check the job against the rack and writes the hotend
// of every filament into the plan.
func (c *core) planRack(
	ctx context.Context, client *bambu.Client, p config.Printer, s bambu.Status, job bambu.PrintJob, plan *printPlan,
) (*bambu.RackPlan, error) {
	rack, err := client.PlanRackPrint(ctx, job, *plan.slicing)
	switch {
	// A question that got no reply is worded by explain.
	case errors.Is(err, bambu.ErrRackCheck) && !errors.Is(err, bambu.ErrNoReply):
		return nil, fmt.Errorf("%w. Resolve it, or use open_in_bambu_studio", err)
	case err != nil:
		return nil, c.explain(p, err)
	}

	hotends := rack.Assignments()

	for i := range plan.assignments {
		a := &plan.assignments[i]

		j := slices.IndexFunc(hotends, func(h bambu.RackAssignment) bool { return h.Filament == a.Filament })
		if j < 0 {
			return nil, fmt.Errorf("no hotend is known for filament %d", a.Filament)
		}

		h := hotends[j]
		a.material = h.Material
		a.Hotend = fmt.Sprintf("%s (%g mm %s, %s)", hotendPlace(h.Hotend, h.RackPosition), h.Diameter,
			flowText(string(h.Flow)), nozzleMaterialText(h.Material))

		if directRack(s) && outside(a.Slot) {
			a.From = holderName(a.Slot)
		}
	}

	return rack, nil
}

// hotendPlace says where a hotend is.
func hotendPlace(id, rackPosition int) string {
	position := fmt.Sprintf("rack position %d", rackPosition)

	switch {
	case id == bambu.HotendIDFixed && rackPosition == 0:
		return "the fixed left hotend"
	case id == bambu.HotendIDHead && rackPosition == 0:
		return "the hotend on the print head"
	case id == bambu.HotendIDHead:
		return "the hotend of " + position + ", now on the print head"
	default:
		return position
	}
}

// rackView is the compact state of a nozzle rack.
type rackView struct {
	Kind string `json:"kind" jsonschema:"swapping: the printer puts a rack hotend on the right side; direct: each slot leads to one hotend"`
	// State is 0 when the rack is at rest.
	State   *int         `json:"state,omitempty"`
	Reading bool         `json:"reading_hotends,omitempty"`
	Hotends []hotendView `json:"hotends"`
}

type hotendView struct {
	Place      string  `json:"place"`
	NozzleID   int     `json:"nozzle_id"`
	Empty      bool    `json:"empty,omitempty"`
	DiameterMM float64 `json:"nozzle_mm,omitempty"`
	Flow       string  `json:"flow,omitempty"`
	Material   string  `json:"material,omitempty"`
	Wear       float64 `json:"wear"`
	// Filament is the Bambu filament id last used in the hotend.
	Filament string   `json:"last_filament_id,omitempty"`
	Color    string   `json:"last_filament_color,omitempty"`
	FedBy    []string `json:"fed_by,omitempty"`
	Problems []string `json:"problems,omitempty" jsonschema:"why nothing may rely on this hotend"`
}

// rackOf builds the compact view of the rack, nil without one.
func rackOf(s bambu.Status) *rackView {
	if s.Rack == nil {
		return nil
	}

	v := &rackView{Kind: s.Rack.Kind.String(), State: s.Rack.State, Reading: s.Rack.Reading, Hotends: []hotendView{}}

	for _, h := range s.Rack.Hotends {
		hotend := hotendView{
			Place:    hotendPlace(h.ID, h.RackPosition),
			NozzleID: h.ID, Empty: !h.Installed, DiameterMM: h.Diameter, Flow: clean(string(h.Flow)),
			Material: clean(h.Material), Wear: h.Wear, Filament: clean(h.FilamentID), Color: clean(h.Color),
		}

		for _, problem := range h.Problems {
			hotend.Problems = append(hotend.Problems, problem.String())
		}

		for _, slot := range h.FedBy {
			name := slot.String()
			if outside(slot) {
				name = holderName(slot)
			}

			hotend.FedBy = append(hotend.FedBy, name)
		}

		v.Hotends = append(v.Hotends, hotend)
	}

	return v
}
