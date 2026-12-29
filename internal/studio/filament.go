package studio

import (
	"maps"
	"slices"
	"strconv"
)

// FilamentSettings is what a printer is told about a filament preset when the
// preset is assigned to a slot.
type FilamentSettings struct {
	Name          string
	FilamentID    string
	SettingID     string
	Type          string
	NozzleTempMin int
	NozzleTempMax int
}

// FilamentSettings returns the slot values of a filament preset, as
// [Library.Filament] names it.
func (l *Library) FilamentSettings(name string) (FilamentSettings, error) {
	e, err := l.get(KindFilament, name)
	if err != nil {
		return FilamentSettings{}, err
	}

	return FilamentSettings{
		Name:          e.name,
		FilamentID:    l.text(e, "filament_id"),
		SettingID:     l.text(e, "setting_id"),
		Type:          l.text(e, "filament_type"),
		NozzleTempMin: int(l.number(e, "nozzle_temperature_range_low")),
		NozzleTempMax: int(l.number(e, "nozzle_temperature_range_high")),
	}, nil
}

// Dryer is a kind of AMS that can dry filament, as filament presets tell them
// apart.
type Dryer int

// The dryers, in the order of the per-dryer values of a preset.
const (
	DryerAMS2Pro Dryer = iota
	DryerAMSHT
	DryerRackA
	DryerRackB

	dryers
)

// DryingPreset is what a filament preset says about drying in one kind of AMS.
// Temperatures are °C; zero means that the preset does not say.
type DryingPreset struct {
	// Temperature and Hours apply while the printer is idle.
	Temperature int
	Hours       int
	// PrintingTemperature and PrintingHours apply while it prints.
	PrintingTemperature int
	PrintingHours       int
	// Bambu Studio does not dry above HeatDistortion with the filament loaded
	// in the unit, nor above Softening as well while the printer prints from it.
	Softening      int
	HeatDistortion int
}

// dryingColumns are the positions of a dryer's idle and printing values in a
// preset's lists of temperatures and hours.
var dryingColumns = [dryers]struct{ idle, printing int }{
	DryerAMS2Pro: {0, 2},
	DryerAMSHT:   {1, 3},
	DryerRackA:   {4, 5},
	DryerRackB:   {6, 7},
}

// Drying returns the drying values of the filament with Bambu's id, such as
// "GFA00", from the shipped preset for it, else from a user's. It reports false
// when no preset has usable values.
func (l *Library) Drying(filamentID string, dryer Dryer) (DryingPreset, bool) {
	if filamentID == "" || dryer < 0 || dryer >= dryers {
		return DryingPreset{}, false
	}

	for _, set := range []map[string]*entry{l.system[KindFilament], l.user[KindFilament]} {
		// A fixed order: presets of one filament for several printers may differ.
		for _, name := range slices.Sorted(maps.Keys(set)) {
			e := set[name]
			if l.text(e, "filament_id") != filamentID {
				continue
			}

			temps := stringList(l.value(e, "filament_dev_ams_drying_temperature"))
			hours := stringList(l.value(e, "filament_dev_ams_drying_time"))

			if numberAt(temps, 0) <= 0 || numberAt(hours, 0) <= 0 {
				continue
			}

			column := dryingColumns[dryer]
			perDryer := func(key string) int {
				list := stringList(l.value(e, key))
				// Presets with one value mean it for every dryer.
				if int(dryer) >= len(list) {
					return numberAt(list, 0)
				}

				return numberAt(list, int(dryer))
			}

			return DryingPreset{
				Temperature:         numberAt(temps, column.idle),
				Hours:               numberAt(hours, column.idle),
				PrintingTemperature: numberAt(temps, column.printing),
				PrintingHours:       numberAt(hours, column.printing),
				Softening:           perDryer("filament_dev_drying_softening_temperature"),
				HeatDistortion:      perDryer("filament_dev_ams_drying_heat_distortion_temperature"),
			}, true
		}
	}

	return DryingPreset{}, false
}

func numberAt(list []string, i int) int {
	if i >= len(list) {
		return 0
	}

	n, err := strconv.ParseFloat(list[i], 64)
	if err != nil {
		return 0
	}

	return int(n)
}
