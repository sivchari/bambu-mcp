package studio_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sivchari/bambu-mcp/internal/studio"
	"github.com/sivchari/bambu-mcp/internal/threemf"
	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

func model(t *testing.T, name string, directives ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	writeFile(t, path, "solid m\n"+strings.Join(directives, "\n")+"\nendsolid m\n")
	return path
}

func request(inputs ...string) studio.Request {
	r := studio.Request{Printer: "Bambu Lab P2S"}
	for _, in := range inputs {
		r.Inputs = append(r.Inputs, studio.Input{Path: in})
	}
	return r
}

func slice(t *testing.T, s *studio.Studio, r studio.Request) *studio.Result {
	t.Helper()
	res, err := s.Slice(t.Context(), r)
	if err != nil {
		t.Fatalf("Slice: %v", err)
	}
	return res
}

func TestSlice_Defaults(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t)
	in := model(t, "cube.stl")

	res := slice(t, s, request(in))

	if want := filepath.Join(filepath.Dir(in), "cube-p2s.gcode.3mf"); res.Path != want {
		t.Errorf("Path = %q, want %q", res.Path, want)
	}
	if res.PrinterModel != "Bambu Lab P2S" || res.MachinePreset != "Bambu Lab P2S 0.4 nozzle" || res.PlateType != "Textured PEI Plate" ||
		res.ProcessPreset != "0.20mm Standard @BBL P2S" || !slices.Equal(res.FilamentPresets, []string{"Bambu PLA Basic @BBL P2S"}) {
		t.Errorf("presets = %+v", res)
	}
	call := readCall(t, res.Path)
	if !slices.Equal(call.Inputs, []string{in}) {
		t.Errorf("inputs = %v", call.Inputs)
	}
	machine, process, filament := call.Configs["machine"], call.Configs["process"], call.Configs["filament_1"]
	if process["curr_bed_type"] != "Textured PEI Plate" || process["print_settings_id"] != "0.20mm Standard @BBL P2S" {
		t.Errorf("process = %v", process)
	}
	if machine["machine_start_gcode"] != "P2S START" || str(filament["filament_colour"]) != "#E69F00" ||
		str(filament["filament_settings_id"]) != "Bambu PLA Basic @BBL P2S" {
		t.Errorf("configs = %v, %v", machine, filament)
	}
	for _, absent := range []string{"--clone-objects", "--repetitions", "--scale", "--rotate"} {
		if slices.Contains(call.Args, absent) {
			t.Errorf("%s was passed", absent)
		}
	}
}

func TestSlice_CopiesScaleAndRotation(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t)
	r := request(model(t, "cube.stl"))
	r.Copies, r.Scale, r.RotateX, r.RotateY, r.RotateZ = 3, 1.5, 90, -45, 30

	call := readCall(t, slice(t, s, r).Path)

	for flag, want := range map[string]string{
		"--clone-objects": "3", "--scale": "1.5", "--rotate-x": "90", "--rotate-y": "-45", "--rotate": "30",
	} {
		if got := call.flag(flag); got != want {
			t.Errorf("%s = %q, want %q", flag, got, want)
		}
	}
}

// The settings that were asked for reach every filament and variant.
func TestSlice_Settings(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t)
	r := request(model(t, "cube.stl", "fake:percent=sparse_infill_density"))
	r.Filaments = []studio.Filament{{}, {Preset: "Bambu PETG HF"}}
	r.Settings = map[string]any{"wall_loops": 4, "sparse_infill_density": 25.0, "nozzle_temperature": []any{215, "245"}}

	res := slice(t, s, r)

	call := readCall(t, res.Path)
	for i, want := range []string{"215", "245"} {
		temps, _ := call.Configs["filament_"+string(rune('1'+i))]["nozzle_temperature"].([]any)
		if len(temps) != 2 || temps[0] != want || temps[1] != want {
			t.Errorf("filament %d temperatures = %v", i+1, temps)
		}
	}
	for key, want := range map[string]string{"wall_loops": "4", "sparse_infill_density": "25%", "nozzle_temperature": "215, 245"} {
		if res.Settings[key] != want {
			t.Errorf("Settings[%s] = %q, want %q", key, res.Settings[key], want)
		}
	}
}

// Nothing is published for a request that is refused or a slice that did not do
// what was asked.
func TestSlice_Rejected(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t)

	tests := map[string]struct {
		directive string
		change    func(*studio.Request)
		want      error
		says      string
	}{
		"script": {change: func(r *studio.Request) { r.Settings = map[string]any{"post_process": "rm"} }, want: studio.ErrInvalidSetting},
		"custom gcode": {
			change: func(r *studio.Request) { r.Settings = map[string]any{"filament_start_gcode": "M104 S300"} }, want: studio.ErrInvalidSetting,
		},
		"studio used another value": {
			directive: "fake:ignore=wall_loops",
			change:    func(r *studio.Request) { r.Settings = map[string]any{"wall_loops": 4} }, want: studio.ErrSettingNotApplied,
		},
		"plate type of another printer": {change: func(r *studio.Request) { r.PlateType = "Cool Plate" }, want: studio.ErrIncompatible},
		"wrong printer":                 {directive: "fake:printer=Bambu Lab A1", want: studio.ErrSliceFailed, says: "Bambu Lab A1"},
		"object left out":               {directive: "fake:drop", want: studio.ErrSliceFailed, says: "0 of 1"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := request(model(t, "cube.stl", tt.directive))
			r.Output = filepath.Join(t.TempDir(), "out.gcode.3mf")
			if tt.change != nil {
				tt.change(&r)
			}
			if _, err := s.Slice(t.Context(), r); !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("err = %v, want %v saying %q", err, tt.want, tt.says)
			}
			if _, err := os.Stat(r.Output); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("output was published: %v", err)
			}
		})
	}
}

func TestSlice_DoesNotOverwrite(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t)
	r := request(model(t, "cube.stl"))

	first := slice(t, s, r)
	second := slice(t, s, r)
	if want := filepath.Join(filepath.Dir(first.Path), "cube-p2s-2.gcode.3mf"); second.Path != want {
		t.Errorf("second default path = %q, want %q", second.Path, want)
	}

	// A named output is kept too, also when it is the input.
	writeFile(t, first.Path, "keep me")
	r.Output = first.Path
	if third, want := slice(t, s, r), strings.TrimSuffix(first.Path, ".gcode.3mf")+"-3.gcode.3mf"; third.Path != want {
		t.Errorf("taken output path = %q, want %q", third.Path, want)
	}
	if data, err := os.ReadFile(first.Path); err != nil || string(data) != "keep me" {
		t.Errorf("file was touched: %q %v", data, err)
	}
}

// A Studio that hangs does not hang the server.
func TestSlice_Timeout(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t, studio.WithTimeout(time.Second))
	r := request(model(t, "cube.stl", "fake:hang"))

	start := time.Now()
	_, err := s.Slice(t.Context(), r)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	// Slice waits for the process, which would sleep for a minute if alive.
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("took %v", d)
	}
}

// projectFile writes a project for a P2S with two filaments and two plates.
// change alters it before it is written.
func projectFile(t *testing.T, change func(*threemftest.Spec)) string {
	t.Helper()
	spec := threemftest.Spec{
		PrinterModel: "Bambu Lab P2S",
		Nozzles:      []string{"0.4"},
		BedType:      "Textured PEI Plate",
		Filaments: []threemftest.Filament{
			{Preset: "Bambu PLA Basic @BBL H2D", Type: "PLA", Color: "#112233", ID: "GFA00"},
			{Preset: "Unknown PETG", Type: "PETG", Color: "#445566", ID: "GFG02"},
		},
		Plates: []threemftest.Plate{
			{Index: 1, Objects: []threemftest.Object{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}},
			{Index: 2, Objects: []threemftest.Object{{ID: 3, Name: "c"}}},
		},
	}
	change(&spec)
	in := filepath.Join(t.TempDir(), "p.3mf")
	if err := threemftest.Write(in, spec); err != nil {
		t.Fatal(err)
	}
	return in
}

func TestSlice_Project(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t)
	in := projectFile(t, func(spec *threemftest.Spec) { spec.BedType = "Engineering Plate" })
	r := request(in)
	r.Plate, r.Copies = 1, 2

	res := slice(t, s, r)

	if want := filepath.Join(filepath.Dir(in), "p-plate1-p2s.gcode.3mf"); res.Path != want {
		t.Errorf("Path = %q, want %q", res.Path, want)
	}
	if res.PlateType != "Engineering Plate" {
		t.Errorf("the project's plate type was lost: %q", res.PlateType)
	}
	if !slices.Equal(res.FilamentPresets, []string{"Bambu PLA Basic @BBL P2S", "Bambu PETG HF @BBL P2S"}) {
		t.Errorf("filaments = %v", res.FilamentPresets)
	}
	call := readCall(t, res.Path)
	if call.flag("--slice") != "1" || call.flag("--repetitions") != "2" || call.flag("--arrange") != "2" {
		t.Errorf("args = %v", call.Args)
	}
	if str(call.Configs["filament_1"]["filament_colour"]) != "#112233" || str(call.Configs["filament_2"]["filament_colour"]) != "#445566" {
		t.Errorf("project colors lost: %v", call.Configs)
	}

	// Other slicers, such as OrcaSlicer, save projects in the same layout. Their
	// filaments count although Bambu Studio did not write the file.
	other := request(projectFile(t, func(spec *threemftest.Spec) { spec.Application = "OrcaSlicer-2.3.0" }))
	other.Output = filepath.Join(t.TempDir(), "out.gcode.3mf")
	res = slice(t, s, other)
	call = readCall(t, res.Path)
	if !slices.Equal(res.FilamentPresets, []string{"Bambu PLA Basic @BBL P2S", "Bambu PETG HF @BBL P2S"}) ||
		str(call.Configs["filament_1"]["filament_colour"]) != "#112233" || str(call.Configs["filament_2"]["filament_colour"]) != "#445566" {
		t.Errorf("filaments of another slicer lost: %v, %v", res.FilamentPresets, call.Configs)
	}
}

func TestSlice_ProjectPlateTypes(t *testing.T) {
	t.Parallel()
	const textured, high, engineering = "Textured PEI Plate", "High Temp Plate", "Engineering Plate"

	// own holds the types that the two plates set for themselves.
	ownTypes := func(directive string, own ...string) string {
		return projectFile(t, func(spec *threemftest.Spec) {
			spec.Settings = map[string]any{"fake_directive": directive}
			spec.Plates[0].OwnBedType, spec.Plates[1].OwnBedType = own[0], own[1]
		})
	}

	tests := map[string]struct {
		own     []string
		asked   string
		want    []string
		overall string // Result.PlateType
		note    string
	}{
		"second plate has its own": {own: []string{"", high}, want: []string{textured, high}, note: "plate 2: " + high},
		"asked for one":            {own: []string{textured, high}, asked: engineering, want: []string{engineering, engineering}, overall: engineering},
		"own type the printer does not take": {
			own: []string{high, "Cool Plate"}, want: []string{high, textured}, note: "Plate 2 is set to the Cool Plate",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := request(ownTypes("", tt.own...))
			r.PlateType = tt.asked

			res := slice(t, newEnv(t).studio(t), r)

			var got []string
			for _, pl := range res.Plates {
				got = append(got, pl.BedType)
			}
			if !slices.Equal(got, tt.want) || res.PlateType != tt.overall {
				t.Errorf("plates %q, plate type %q; want %q, %q", got, res.PlateType, tt.want, tt.overall)
			}
			if notes := strings.Join(res.Notes, " "); !strings.Contains(notes, tt.note) {
				t.Errorf("notes %q lack %q", res.Notes, tt.note)
			}
		})
	}

	// A slice that did not use the type of a plate is refused.
	_, err := newEnv(t).studio(t).Slice(t.Context(), request(ownTypes("fake:onebed=textured_plate", "", high)))
	if !errors.Is(err, studio.ErrSliceFailed) || !strings.Contains(err.Error(), "plate 2") {
		t.Errorf("err = %v", err)
	}
}

func TestSlice_ProjectScriptsAreLeftOut(t *testing.T) {
	t.Parallel()
	s := newEnv(t).studio(t)
	in := projectFile(t, func(spec *threemftest.Spec) {
		spec.Settings = map[string]any{"post_process": []string{"/bin/upload.sh"}}
		spec.Plates[1].OwnBedType = "Cool Plate" // a second reason to copy the project
	})

	res := slice(t, s, request(in))

	if notes := strings.Join(res.Notes, " "); !strings.Contains(notes, "scripts") {
		t.Errorf("notes = %q", res.Notes)
	}
	if call := readCall(t, res.Path); call.Inputs[0] == in {
		t.Error("the project itself was sliced")
	}
	if p, err := threemf.OpenContext(t.Context(), in); err != nil || len(p.Values("post_process")) != 1 {
		t.Errorf("the project was changed: %v, %v", p, err)
	}
}

func TestSlice_PresetScriptsAreLeftOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	writeJSON(t, e.data+"/user/1/process/s.json", j{"from": "User", "name": "Scripted", "inherits": "0.20mm Standard @BBL P2S", "post_process": []string{"/bin/upload.sh"}})
	r := request(model(t, "cube.stl", ""))
	r.Process = "Scripted"

	res := slice(t, e.studio(t), r)

	if list, ok := readCall(t, res.Path).Configs["process"]["post_process"].([]any); !ok || len(list) != 0 {
		t.Errorf("post_process = %v", list)
	}
	if notes := strings.Join(res.Notes, " "); !strings.Contains(notes, `"Scripted"`) {
		t.Errorf("notes = %q", res.Notes)
	}
}
