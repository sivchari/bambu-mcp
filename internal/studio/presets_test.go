package studio_test

import (
	"errors"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/studio"
)

// The values of a user preset, temperatures among them, come from the preset
// and, where it says "nil" or nothing, from its parents. Presets that name each
// other do not end the resolution in a loop.
func TestLibraryFlatten(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	dir := e.resources + "/profiles/BBL/process"
	writeJSON(t, dir+"/loop-a.json", j{"name": "loop a", "inherits": "loop b"})
	writeJSON(t, dir+"/loop-b.json", j{"name": "loop b", "inherits": "loop a"})
	lib := e.library(t)

	got, err := lib.Flatten(studio.KindFilament, "My PLA")
	if err != nil {
		t.Fatal(err)
	}
	temps, _ := got["nozzle_temperature"].([]any)
	if len(temps) != 2 || temps[0] != "231" || temps[1] != "220" {
		t.Errorf("nozzle_temperature = %v", got["nozzle_temperature"])
	}
	if got["filament_id"] != "GFA00" || got["filament_start_gcode"] != "PLA START" {
		t.Errorf("inherited values missing: %v", got)
	}

	if _, err := lib.Flatten(studio.KindProcess, "loop a"); !errors.Is(err, studio.ErrInvalidPreset) {
		t.Errorf("err = %v", err)
	}
}

// A preset is picked only when it is made for the nozzle and printer asked for.
func TestLibrary_Compatibility(t *testing.T) {
	t.Parallel()
	const p2s = "Bambu Lab P2S 0.4 nozzle"
	lib := newEnv(t).library(t)

	if got, err := lib.Machine("p2s", 0.6); err != nil || got.Name != "Bambu Lab P2S 0.6 nozzle" {
		t.Errorf("machine = %q, %v", got.Name, err)
	}
	if _, err := lib.Machine(p2s, 0.6); !errors.Is(err, studio.ErrPresetNotFound) {
		t.Errorf("preset with another nozzle: %v", err)
	}

	tests := []struct {
		wanted, want string
		wantErr      error
	}{
		{wanted: "ABS", want: "Generic ABS @BBL P2S"},
		{wanted: "GFA00", want: "Bambu PLA Basic @BBL P2S"},
		{wanted: "Bambu PLA Basic @BBL H2D", wantErr: studio.ErrIncompatible},
	}
	for _, tt := range tests {
		if got, err := lib.Filament(p2s, tt.wanted); !errors.Is(err, tt.wantErr) || got != tt.want {
			t.Errorf("filament %q = %q, %v", tt.wanted, got, err)
		}
	}
}
