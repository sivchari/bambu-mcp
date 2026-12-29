package studio_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/studio"
)

type j = map[string]any

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(data))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	resources string
	data      string
}

// newEnv writes a small preset tree shaped like Bambu Studio's.
func newEnv(t *testing.T) env {
	t.Helper()
	e := env{resources: filepath.Join(t.TempDir(), "resources"), data: filepath.Join(t.TempDir(), "data")}
	system := filepath.Join(e.resources, "profiles", "BBL")
	preset := func(kind string, p j) { writeJSON(t, filepath.Join(system, kind, p["name"].(string)+".json"), p) }
	const p2s = "Bambu Lab P2S 0.4 nozzle"

	preset("machine", j{"type": "machine", "name": "fdm_common", "instantiation": "false", "printable_height": "100", "nozzle_diameter": []string{"0.4"}, "machine_start_gcode": "common"})
	preset("machine", j{"name": "p2s start template", "instantiation": "false", "machine_start_gcode": "P2S START"})
	preset("machine", j{"type": "machine_model", "name": "Bambu Lab P2S", "default_bed_type": "Textured PEI Plate", "not_support_bed_type": "Cool Plate;3D Effect Plate"})
	preset("machine", j{
		"type": "machine", "name": p2s, "inherits": "fdm_common", "instantiation": "true",
		"include": []string{"p2s start template"}, "printer_model": "Bambu Lab P2S", "printable_height": "256",
		"default_print_profile": "0.20mm Standard @BBL P2S", "default_filament_profile": []string{"Bambu PLA Basic @BBL P2S"},
	})
	preset("machine", j{
		"type": "machine", "name": "Bambu Lab P2S 0.6 nozzle", "inherits": p2s, "instantiation": "true",
		"nozzle_diameter": []string{"0.6"}, "default_print_profile": "missing", "default_filament_profile": []string{"missing"},
	})
	preset("process", j{
		"type": "process", "name": "0.20mm Standard @BBL P2S", "instantiation": "true", "compatible_printers": []string{p2s},
		"layer_height": "0.2", "wall_loops": "2", "sparse_infill_density": "15%",
	})

	preset("filament", j{"type": "filament", "name": "pla template", "instantiation": "false", "filament_start_gcode": "PLA START"})
	for _, f := range [][3]string{{"Bambu PLA Basic", "PLA", "GFA00"}, {"Bambu PETG HF", "PETG", "GFG02"}, {"Generic ABS", "ABS", "GFB99"}} {
		preset("filament", j{"type": "filament", "name": f[0] + " @base", "instantiation": "false", "filament_type": []string{f[1]}, "filament_id": f[2], "nozzle_temperature": []string{"220", "220"}})
	}
	for _, f := range [][3]string{
		{"Bambu PLA Basic @BBL P2S", "Bambu PLA Basic @base", p2s},
		{"Bambu PLA Basic @BBL H2D", "Bambu PLA Basic @base", "Bambu Lab H2D 0.4 nozzle"},
		{"Bambu PETG HF @BBL P2S", "Bambu PETG HF @base", p2s},
		{"Generic ABS @BBL P2S", "Generic ABS @base", p2s},
	} {
		preset("filament", j{"type": "filament", "name": f[0], "inherits": f[1], "instantiation": "true", "include": []string{"pla template"}, "compatible_printers": []string{f[2]}})
	}

	user := filepath.Join(e.data, "user", "1234567890", "filament")
	writeJSON(t, filepath.Join(user, "My PLA.json"), j{"from": "User", "name": "My PLA", "inherits": "Bambu PLA Basic @BBL P2S", "nozzle_temperature": []string{"231", "nil"}})
	writeFile(t, filepath.Join(user, "broken.json"), "{")
	return e
}

func (e env) studio(t *testing.T, opts ...studio.Option) *studio.Studio {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s, err := studio.New(append([]studio.Option{studio.WithPath(exe), studio.WithResourcesDir(e.resources), studio.WithDataDir(e.data)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e env) library(t *testing.T) *studio.Library {
	t.Helper()
	lib, err := e.studio(t).Library()
	if err != nil {
		t.Fatal(err)
	}
	return lib
}
