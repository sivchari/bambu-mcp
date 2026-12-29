package studio_test

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/studio"
)

// The buttons of an error decide which answers a paused printer is sent.
func TestErrorActions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	list := func(dir string, ver int, entries ...j) {
		writeJSON(t, filepath.Join(dir, "hms", "hms_action_22E.json"), j{"ver": ver, "data": entries})
	}
	entry := func(code, device string, actions ...int) j {
		return j{"ecode": code, "device": device, "actions": actions}
	}
	list(e.resources, 1, entry("05008072", "22E", 1))
	list(e.data, 2,
		entry("05008072", "094", 99), entry("05008072", "22E", 28, 27),
		entry("05008075", "094", 11), entry("07018004", "22E", 2))
	s := e.studio(t)

	tests := map[string]struct {
		code    uint32
		want    []int
		wantErr error
	}{
		"the newest copy wins":                             {code: 0x05008072, want: []int{28, 27}},
		"another series only":                              {code: 0x05008075, wantErr: studio.ErrNoErrorActions},
		"a feed error offers retry whatever the data says": {code: 0x07018004, want: []int{8, 11}},
	}
	for name, tt := range tests {
		got, err := s.ErrorActions(tt.code, "22E8AJ000000001")
		if !errors.Is(err, tt.wantErr) || !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v, %v; want %v, %v", name, got, err, tt.want, tt.wantErr)
		}
	}
}

// How hot a spool is dried comes from the shipped preset of its id, for the kind
// of dryer and whether the printer prints.
func TestDrying(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	filament := filepath.Join(e.resources, "profiles", "BBL", "filament")
	writeJSON(t, filepath.Join(filament, "dry template.json"), j{
		"type": "filament", "name": "dry template", "instantiation": "false",
		"filament_dev_ams_drying_temperature": []string{"45", "46", "47", "48", "55", "56", "57", "58"},
		"filament_dev_ams_drying_time":        []string{"12", "8", "13", "9", "1", "2", "3", "4"},
	})
	writeJSON(t, filepath.Join(filament, "Dry PLA @base.json"), j{
		"type": "filament", "name": "Dry PLA @base", "inherits": "dry template", "instantiation": "false", "filament_id": "GFA09",
		"filament_dev_drying_softening_temperature":           []string{"50", "51", "65", "66"},
		"filament_dev_ams_drying_heat_distortion_temperature": []string{"60"},
	})
	// A user preset with the id of a system filament does not heat its spool.
	writeJSON(t, filepath.Join(e.data, "user", "1234567890", "filament", "base", "Own PLA.json"), j{
		"from": "User", "name": "Own PLA", "filament_id": "GFA09",
		"filament_dev_ams_drying_temperature": []string{"99"}, "filament_dev_ams_drying_time": []string{"99"},
	})
	lib := e.library(t)

	for dryer, want := range map[studio.Dryer]studio.DryingPreset{
		studio.DryerAMS2Pro: {Temperature: 45, Hours: 12, PrintingTemperature: 47, PrintingHours: 13, Softening: 50, HeatDistortion: 60},
		studio.DryerAMSHT:   {Temperature: 46, Hours: 8, PrintingTemperature: 48, PrintingHours: 9, Softening: 51, HeatDistortion: 60},
		studio.DryerRackB:   {Temperature: 57, Hours: 3, PrintingTemperature: 58, PrintingHours: 4, Softening: 66, HeatDistortion: 60},
	} {
		if got, ok := lib.Drying("GFA09", dryer); !ok || got != want {
			t.Errorf("dryer %v: got %+v, %t; want %+v", dryer, got, ok, want)
		}
	}
}
