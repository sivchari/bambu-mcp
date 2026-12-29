package studio_test

// These tests run the installed Bambu Studio and read its data folder, so they
// run only when asked for. They cover what a stand-in cannot show: how the real
// program treats what it is given.

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/studio"
	"github.com/sivchari/bambu-mcp/internal/threemf"
	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

func realStudio(t *testing.T) *studio.Studio {
	t.Helper()
	if os.Getenv("BAMBU_TEST_REAL_STUDIO") == "" {
		t.Skip("set BAMBU_TEST_REAL_STUDIO=1 to run the installed Bambu Studio")
	}
	s, err := studio.New()
	if errors.Is(err, studio.ErrNotFound) {
		t.Skip("Bambu Studio is not installed")
	}
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// box writes a binary STL of a box with the given edge lengths in mm.
func box(t *testing.T, name string, x, y, z float32) string {
	t.Helper()
	v := [8][3]float32{{0, 0, 0}, {x, 0, 0}, {x, y, 0}, {0, y, 0}, {0, 0, z}, {x, 0, z}, {x, y, z}, {0, y, z}}
	faces := [6][4]int{{0, 3, 2, 1}, {4, 5, 6, 7}, {0, 1, 5, 4}, {1, 2, 6, 5}, {2, 3, 7, 6}, {3, 0, 4, 7}}
	data := binary.LittleEndian.AppendUint32(make([]byte, 80), 12)
	for _, f := range faces {
		// A face is two triangles, each with an unset normal.
		for _, corners := range [][3]int{{f[0], f[1], f[2]}, {f[0], f[2], f[3]}} {
			data = append(data, make([]byte, 12)...)
			for _, c := range corners {
				for _, p := range v[c] {
					data = binary.LittleEndian.AppendUint32(data, math.Float32bits(p))
				}
			}
			data = append(data, 0, 0)
		}
	}
	path := filepath.Join(t.TempDir(), name)
	writeFile(t, path, string(data))
	return path
}

func realSlice(t *testing.T, s *studio.Studio, r studio.Request) *studio.Result {
	t.Helper()
	r.Output = filepath.Join(t.TempDir(), "out.gcode.3mf")
	res, err := s.Slice(t.Context(), r)
	if err != nil {
		t.Fatalf("Slice for %s: %v", r.Printer, err)
	}
	if res.PrintTime <= 0 || res.FilamentGrams <= 0 {
		t.Errorf("time %v, grams %v", res.PrintTime, res.FilamentGrams)
	}
	p, err := threemf.OpenContext(t.Context(), res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if p.PrinterModel != res.PrinterModel || !p.Sliced {
		t.Errorf("file is for %q (sliced %v)", p.PrinterModel, p.Sliced)
	}
	return res
}

func TestRealStudio_TwoNozzles(t *testing.T) {
	t.Parallel()
	s := realStudio(t)
	for _, model := range []string{"H2D", "X2D", "H2C"} {
		t.Run(model, func(t *testing.T) {
			t.Parallel()
			res := realSlice(t, s, studio.Request{
				Inputs: []studio.Input{
					{Path: box(t, "a.stl", 15, 15, 15), Filament: 1},
					{Path: box(t, "b.stl", 25, 25, 25), Filament: 2},
				},
				Printer:   model,
				Filaments: []studio.Filament{{Color: "FF0000"}, {Color: "0000FF"}},
				Copies:    2,
			})
			if len(res.Filaments) != 2 {
				t.Fatalf("filaments = %+v", res.Filaments)
			}
			var sides []string
			for _, f := range res.Filaments {
				sides = append(sides, f.Side)
				if f.Grams <= 0 || f.Extruder == 0 || f.NozzleID < 0 {
					t.Errorf("filament = %+v", f)
				}
			}
			slices.Sort(sides)
			if !slices.Equal(sides, []string{"left", "right"}) {
				t.Errorf("sides = %v", sides)
			}
		})
	}
}

func TestRealStudio_Project(t *testing.T) {
	t.Parallel()
	s := realStudio(t)
	// A project Bambu Studio itself wrote, made for one nozzle and two filaments.
	source := realSlice(t, s, studio.Request{
		Inputs: []studio.Input{
			{Path: box(t, "a.stl", 15, 15, 15), Filament: 1},
			{Path: box(t, "b.stl", 20, 20, 20), Filament: 2},
		},
		Printer: "P2S", Filaments: []studio.Filament{{Color: "FF0000"}, {Color: "0000FF"}},
	})
	for _, model := range []string{"A1 mini", "H2C"} {
		t.Run(model, func(t *testing.T) {
			t.Parallel()
			res := realSlice(t, s, studio.Request{Inputs: []studio.Input{{Path: source.Path}}, Printer: model})
			p, err := threemf.OpenContext(t.Context(), res.Path)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.FilamentPresets) != 2 || p.Filaments[0].Color != "#FF0000" || p.Filaments[1].Color != "#0000FF" {
				t.Errorf("presets %v, filaments %+v", res.FilamentPresets, p.Filaments)
			}
		})
	}
	// Studio's command line refuses such a project; the scripts are left out.
	t.Run("with a post-processing script", func(t *testing.T) {
		t.Parallel()
		project := rewrite(t, source.Path, "Metadata/project_settings.config",
			`"post_process": []`, `"post_process": ["/nonexistent/upload.sh"]`)
		res := realSlice(t, s, studio.Request{Inputs: []studio.Input{{Path: project}}, Printer: "P2S"})
		p, err := threemf.OpenContext(t.Context(), res.Path)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Values("post_process"); slices.ContainsFunc(got, func(s string) bool { return s != "" }) {
			t.Errorf("post_process = %q", got)
		}
		if !strings.Contains(strings.Join(res.Notes, " "), "scripts") {
			t.Errorf("notes = %q", res.Notes)
		}
	})
}

// rewrite copies the 3MF at src, replacing text in one entry.
func rewrite(t *testing.T, src, entry, old, replacement string) string {
	t.Helper()
	zr, err := zip.OpenReader(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := zr.Close(); err != nil {
			t.Error(err)
		}
	}()
	entries := map[string]string{}
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err := errors.Join(err, r.Close()); err != nil {
			t.Fatal(err)
		}
		entries[f.Name] = string(data)
	}
	if !strings.Contains(entries[entry], old) {
		t.Fatalf("%s holds no %s", entry, old)
	}
	entries[entry] = strings.Replace(entries[entry], old, replacement, 1)
	data, err := threemftest.Zip(entries)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rewritten.3mf")
	writeFile(t, path, string(data))
	return path
}

// A plate type that a project sets for one plate stays with that plate when all
// plates are sliced.
func TestRealStudio_ProjectPlateTypes(t *testing.T) {
	t.Parallel()
	s := realStudio(t)
	arrange := true
	// Two boxes that do not fit on one plate.
	source := realSlice(t, s, studio.Request{
		Inputs:  []studio.Input{{Path: box(t, "a.stl", 170, 170, 2)}, {Path: box(t, "b.stl", 160, 160, 3)}},
		Printer: "P2S", Arrange: &arrange,
	})
	if len(source.Plates) != 2 {
		t.Fatalf("plates = %d", len(source.Plates))
	}
	const second = `<metadata key="plater_id" value="2"/>`
	project := rewrite(t, source.Path, "Metadata/model_settings.config",
		second, second+`<metadata key="bed_type" value="Supertack Plate"/>`)

	res := realSlice(t, s, studio.Request{Inputs: []studio.Input{{Path: project}}, Printer: "P2S"})

	var got []string
	for _, pl := range res.Plates {
		got = append(got, pl.BedType)
	}
	if want := []string{"Textured PEI Plate", "Supertack Plate"}; !slices.Equal(got, want) {
		t.Errorf("plate types = %q, want %q", got, want)
	}
}

// The values that decide how hot an AMS dries and what a slot is told come from
// keys of the shipped presets.
func TestRealStudio_PrinterData(t *testing.T) {
	t.Parallel()
	// An empty data folder: only what the program ships is read.
	s, err := studio.New(studio.WithDataDir(t.TempDir()), studio.WithPath(realStudio(t).Install().Executable))
	if err != nil {
		t.Fatal(err)
	}
	actions, err := s.ErrorActions(0x05008072, "22E8AJ000000001")
	if err != nil || len(actions) == 0 {
		t.Errorf("actions: %v, %v", actions, err)
	}
	lib, err := s.Library()
	if err != nil {
		t.Fatal(err)
	}
	machine, err := lib.Machine("P2S", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Bambu PLA Basic", "Bambu PETG HF"} {
		preset, err := lib.Filament(machine.Name, name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := lib.FilamentSettings(preset)
		if err != nil || f.FilamentID == "" || f.SettingID == "" || f.Type == "" || f.NozzleTempMin <= 0 || f.NozzleTempMax < f.NozzleTempMin {
			t.Errorf("%s: %+v, %v", name, f, err)
		}
		d, ok := lib.Drying(f.FilamentID, studio.DryerAMS2Pro)
		if !ok || d.Temperature <= 0 || d.Hours <= 0 || d.HeatDistortion <= 0 || d.Softening <= 0 {
			t.Errorf("%s drying: %+v, %t", name, d, ok)
		}
	}
}
