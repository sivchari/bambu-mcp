package server

// What a print or a filament change will heat, as far as the sliced file and the
// printer say, for the text a user confirms.

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf"
)

// nozzleHardness is the Rockwell hardness Bambu Studio assigns to each nozzle
// material, from resources/info/nozzle_info.json.
var nozzleHardness = map[string]int{"brass": 2, "stainless_steel": 20, "hardened_steel": 55, "tungsten_carbide": 85}

// filamentNumbers are the numbers a project setting holds for one filament. A
// setting has one value per filament, or one per filament and nozzle variant, of
// which the ones for the flow type volume are taken. It is empty when the file
// does not say.
func filamentNumbers(project *threemf.Project, key string, filament int, volume string) []int {
	values := project.Values(key)
	owners, variants := project.Values("filament_self_index"), project.Values("filament_extruder_variant")

	var picked []string

	switch {
	case len(owners) == len(values) && len(variants) == len(values):
		var all []string

		for i, owner := range owners {
			if owner != strconv.Itoa(filament) {
				continue
			}

			all = append(all, values[i])

			if _, flow, ok := strings.Cut(variants[i], "Drive "); ok && flow == volume {
				picked = append(picked, values[i])
			} else if flow, ok := strings.CutPrefix(variants[i], "Bowden "); ok && flow == volume {
				picked = append(picked, values[i])
			}
		}

		// Without the variant of this nozzle, any of them may be used.
		if len(picked) == 0 {
			picked = all
		}
	case len(values) == len(project.Filaments) && filament >= 1 && filament <= len(values):
		picked = values[filament-1 : filament]
	}

	var out []int

	for _, v := range picked {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 && n <= math.MaxInt16 {
			out = append(out, int(n))
		}
	}

	return out
}

func highest(values []int) int {
	if len(values) == 0 {
		return 0
	}

	return slices.Max(values)
}

// heating is what a plate asks of the heaters.
type heating struct {
	// nozzle describes the nozzle temperature of each filament, by its number.
	nozzle map[int]string
	// bedAndChamber is one line about the rest.
	bedAndChamber string
	// warnings are the temperatures a user has to look at.
	warnings []string
}

// heatingOf reads the temperatures of the filaments a plate uses, and compares
// them with what the printer can take and what the filaments usually need.
func heatingOf(m bambu.Model, s bambu.Status, plan printPlan) heating {
	out := heating{nozzle: map[int]string{}}

	var bed, chamber []int

	bedKnown, chamberKnown := true, true
	bedKey := threemf.PlateSetting(plan.plate.BedType)

	for _, a := range plan.assignments {
		numbers := func(key string) []int { return filamentNumbers(plan.project, key, a.Filament, a.sliced.VolumeType) }

		rest, first := highest(numbers("nozzle_temperature")), highest(numbers("nozzle_temperature_initial_layer"))
		hottest := max(rest, first)

		switch {
		case hottest == 0:
			out.nozzle[a.Filament] = "nozzle temperature NOT IN THE FILE"
			out.warnings = append(out.warnings, fmt.Sprintf("The file does not say how hot it prints filament %d.", a.Filament))
		case first != 0 && first != rest:
			out.nozzle[a.Filament] = fmt.Sprintf("nozzle %d C (first layer %d C)", rest, first)
		default:
			out.nozzle[a.Filament] = fmt.Sprintf("nozzle %d C", hottest)
		}

		if m.MaxNozzleTemperature > 0 && hottest > m.MaxNozzleTemperature {
			out.warnings = append(out.warnings, fmt.Sprintf("Filament %d: nozzle %d C is MORE than the %d C the %s can take.",
				a.Filament, hottest, m.MaxNozzleTemperature, m.Name))
		}

		// The nozzle temperatures, from coolest to hottest, against the range of
		// the spool that is printed from, and else that of the profile.
		if hottest != 0 {
			coolest := min(cmp.Or(first, hottest), cmp.Or(rest, hottest))
			fileMin := highest(numbers("nozzle_temperature_range_low"))
			fileMax := highest(numbers("nozzle_temperature_range_high"))
			tray, _, _ := printTray(s, a.Slot)

			outside := func(low, high int) bool { return low > 0 && high >= low && (coolest < low || hottest > high) }
			// past is the temperature that leaves a range which ends at end.
			past := func(end int) int {
				if hottest > end {
					return hottest
				}

				return coolest
			}

			switch {
			case outside(tray.MinNozzleTemperature, tray.MaxNozzleTemperature):
				out.warnings = append(out.warnings, fmt.Sprintf("Filament %d: nozzle %d C is OUTSIDE the %d-%d C of the spool in %s.",
					a.Filament, past(tray.MaxNozzleTemperature), tray.MinNozzleTemperature, tray.MaxNozzleTemperature, a.From))
			case outside(fileMin, fileMax):
				out.warnings = append(out.warnings, fmt.Sprintf("Filament %d: nozzle %d C is OUTSIDE the usual %d-%d C of its profile.",
					a.Filament, past(fileMax), fileMin, fileMax))
			}
		}

		values := append(numbers(bedKey), numbers(bedKey+"_initial_layer")...)
		bedKnown = bedKnown && bedKey != "" && len(values) > 0
		bed = append(bed, values...)

		values = numbers("chamber_temperatures")
		chamberKnown = chamberKnown && len(values) > 0
		chamber = append(chamber, values...)
	}

	out.bedAndChamber = bedLine(m, plan.plate.BedType, bed, bedKnown, &out.warnings) + "; " +
		chamberLine(m, highest(chamber), chamberKnown, &out.warnings) + "."

	return out
}

func bedLine(m bambu.Model, plate string, temps []int, known bool, warnings *[]string) string {
	on := ""
	if plate != "" {
		on = " on the " + plateText(plate)
	}

	if !known {
		return "Bed temperature" + on + " NOT IN THE FILE"
	}

	low, high := slices.Min(temps), slices.Max(temps)

	if m.MaxBedTemperature > 0 && high > m.MaxBedTemperature {
		*warnings = append(*warnings, fmt.Sprintf("Bed %d C is MORE than the %d C the %s can take.", high, m.MaxBedTemperature, m.Name))
	}

	if low == 0 {
		*warnings = append(*warnings, "A filament's profile gives no bed temperature for this plate type: it may not suit it.")
	}

	if low != high {
		return fmt.Sprintf("Bed %d to %d C%s", low, high, on)
	}

	return fmt.Sprintf("Bed %d C%s", high, on)
}

func chamberLine(m bambu.Model, temp int, known bool, warnings *[]string) string {
	switch {
	case !known:
		return "chamber temperature not in the file"
	case temp == 0:
		return "chamber not heated"
	case m.ChamberHeater.Max == 0:
		*warnings = append(*warnings, fmt.Sprintf("The file asks for a chamber of %d C; the %s has no chamber heater.", temp, m.Name))
	case temp > m.ChamberHeater.Max:
		*warnings = append(*warnings, fmt.Sprintf("Chamber %d C is MORE than the %d C the %s can take.",
			temp, m.ChamberHeater.Max, m.Name))
	}

	return fmt.Sprintf("chamber %d C", temp)
}

// abrasionWarnings tells which filaments wear the nozzle that prints them:
// those whose profile asks for a harder nozzle than the one installed.
func abrasionWarnings(p config.Printer, s bambu.Status, plan printPlan) []string {
	var out []string

	for _, a := range plan.assignments {
		needed := highest(filamentNumbers(plan.project, "required_nozzle_HRC", a.Filament, a.sliced.VolumeType))

		material := a.material
		if a.Hotend == "" {
			on, _ := s.Nozzle(a.sliced.NozzleID)
			material = on.Material
		}

		hardness, known := nozzleHardness[strings.TrimPrefix(material, "high_flow_")]

		switch {
		case known && needed > hardness:
			out = append(out, fmt.Sprintf("Filament %d (%s) is ABRASIVE and a %s nozzle is too soft for it: its profile asks for hardened steel "+
				"(HRC %d, the installed one has about %d).", a.Filament, materialText(a.Type),
				strings.ReplaceAll(nozzleMaterialText(material), "_", " "), needed, hardness))
		case !known && needed > nozzleHardness["stainless_steel"]:
			out = append(out, fmt.Sprintf("Filament %d (%s) is abrasive and the material of the nozzle of %s is unknown: "+
				"it needs hardened steel.", a.Filament, materialText(a.Type), p.Name))
		}
	}

	return out
}

// loadedSlot is the slot whose filament is in the nozzle of an extruder. known
// is false when the printer does not say what, if anything, is in it.
func loadedSlot(s bambu.Status, extruder int) (slot bambu.Slot, loaded, known bool) {
	if n, _ := s.Nozzle(extruder); n.Slot != nil {
		return *n.Slot, *n.Slot != bambu.UnusedSlot, true
	}

	// What the printer calls loaded does not say which of two extruders holds it.
	if len(s.Nozzles) > 1 {
		return 0, false, false
	}

	if s.Active != nil && *s.Active == bambu.UnusedSlot {
		return 0, false, true
	}

	var trays []bambu.Tray
	for _, unit := range s.AMS {
		trays = append(trays, unit.Trays...)
	}

	trays = append(trays, s.ExternalSpools...)

	if i := slices.IndexFunc(trays, func(t bambu.Tray) bool { return t.InUse }); i >= 0 {
		return trays[i].Slot, true, true
	}

	return 0, false, false
}

// activeExtruder is the extruder the printer works with.
func activeExtruder(s bambu.Status) int {
	for _, n := range s.Nozzles {
		if n.Active {
			return n.Extruder
		}
	}

	return 0
}

// fallbackTemp is what the printer is told when a filament is not known.
const fallbackTemp = 210

// oldTemperature returns the temperature the filament in a nozzle is pulled out
// at, zero when unknown, and says in a sentence what that is.
func oldTemperature(s bambu.Status, extruder int) (int, string) {
	slot, loaded, known := loadedSlot(s, extruder)

	if known && !loaded {
		return 0, "The nozzle holds no filament now."
	}

	if known {
		tray, _ := s.Tray(slot)
		if t := changeTemperature(tray); t > 0 {
			return t, fmt.Sprintf("The %s in the nozzle now (%s) is pulled out at %d C.",
				cmp.Or(materialText(tray.Type), "unknown material"), slot, t)
		}
	}

	return 0, fmt.Sprintf("WHAT IS IN THE NOZZLE NOW IS UNKNOWN: the printer is told %d C to pull it out, "+
		"which may be wrong for it.", fallbackTemp)
}
