package threemf_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/threemf"
	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

// dualSpec is a plate sliced for two nozzles: filament 1 for the right one and
// filament 2 for the left one. Its physical_extruder_map is the reverse of what
// is assumed without one, so that reading it shows.
func dualSpec() threemftest.Spec {
	return threemftest.Spec{
		PrinterModel: "Bambu Lab H2D",
		Nozzles:      []string{"0.4", "0.4"},
		PhysicalMap:  []string{"0", "1"},
		Filaments: []threemftest.Filament{
			{Preset: "Bambu PLA Basic @BBL H2D", Type: "PLA", Color: "#FF0000", ID: "GFA00"},
			{Preset: "Bambu PETG HF @BBL H2D", Type: "PETG", Color: "#0000FF", ID: "GFG02"},
		},
		Plates: []threemftest.Plate{{
			Index: 1, Name: "cubes", Seconds: 2534, Weight: 12.76, BedType: "textured_plate", FilamentMaps: "2 1",
			Uses: []threemftest.Use{
				{Filament: 1, Grams: 4.63, Metres: 1.53, Group: 1},
				{Filament: 2, Grams: 8.12, Metres: 2.68, Group: 0},
			},
			Nozzles: []threemftest.Nozzle{{ID: 0, Extruder: 1, Diameter: "0.4"}, {ID: 1, Extruder: 2, Diameter: "0.4"}},
			Objects: []threemftest.Object{{ID: 47, Name: "a & b.stl"}, {ID: 58, Name: "b.stl", Skipped: true}},
		}},
	}
}

// writeZip writes a 3MF with these entries.
func writeZip(t *testing.T, entries map[string]string) string {
	t.Helper()
	data, err := threemftest.Zip(entries)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "in.gcode.3mf")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func open(t *testing.T, spec threemftest.Spec) *threemf.Project {
	t.Helper()
	path := filepath.Join(t.TempDir(), "in.gcode.3mf")
	if err := threemftest.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	p, err := threemf.OpenContext(t.Context(), path)
	if err != nil {
		t.Fatalf("OpenContext: %v", err)
	}
	return p
}

// Which nozzle each filament goes to, and which objects a plate holds.
func TestOpen_SlicedDualNozzle(t *testing.T) {
	t.Parallel()
	p := open(t, dualSpec())

	plate, ok := p.Plate(1)
	if !ok || !p.Sliced || p.PrinterModel != "Bambu Lab H2D" || !slices.Equal(p.NozzleDiameters, []float64{0.4, 0.4}) {
		t.Fatalf("project = %+v", p)
	}
	if plate.GcodePath != "Metadata/plate_1.gcode" || plate.BedType != "Textured PEI Plate" {
		t.Errorf("gcode = %q, bed = %q", plate.GcodePath, plate.BedType)
	}
	want := []threemf.FilamentUse{
		{Index: 1, Type: "PLA", Color: "#FF0000", Grams: 4.63, Metres: 1.53, FilamentID: "GFA00", Extruder: 2, NozzleID: 1, Side: "right", NozzleDiameter: 0.4, NozzleGroup: 1, VolumeType: "Standard"},
		{Index: 2, Type: "PETG", Color: "#0000FF", Grams: 8.12, Metres: 2.68, FilamentID: "GFG02", Extruder: 1, NozzleID: 0, Side: "left", NozzleDiameter: 0.4, NozzleGroup: 0, VolumeType: "Standard"},
	}
	if !slices.Equal(plate.Filaments, want) {
		t.Errorf("filaments = %+v\nwant %+v", plate.Filaments, want)
	}
	if want := []threemf.Object{{ID: 47, Name: "a & b.stl"}, {ID: 58, Name: "b.stl", Skipped: true}}; !slices.Equal(plate.Objects, want) {
		t.Errorf("objects = %+v", plate.Objects)
	}

	// Without the nozzle elements the filament maps say the same.
	spec := dualSpec()
	spec.Plates[0].Nozzles, spec.PhysicalMap = nil, nil
	plate, _ = open(t, spec).Plate(1)
	first, second := plate.Filaments[0], plate.Filaments[1]
	if first.Side != "right" || first.NozzleID != 0 || second.Side != "left" || second.NozzleID != 1 {
		t.Errorf("filaments = %+v", plate.Filaments)
	}
}

// What a rack printer is told about the nozzles comes from these.
func TestOpen_NozzlePlan(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		modify  func(*threemftest.Spec)
		changes []int
		dynamic bool
		mixed   bool
	}{
		"static order": {
			modify:  func(s *threemftest.Spec) { s.Plates[0].Sequence = []int{2, 1, 2} },
			changes: []int{2, 1, 2},
		},
		"order of a dynamic map": {
			modify:  func(s *threemftest.Spec) { s.Plates[0].Sequence, s.Plates[0].DynamicSequence = []int{1, 2}, true },
			dynamic: true,
		},
		"project says dynamic": {
			modify:  func(s *threemftest.Spec) { s.Settings = map[string]any{"enable_filament_dynamic_map": "1"} },
			dynamic: true,
		},
		"mixed diameters": {
			modify: func(s *threemftest.Spec) { s.Plates[0].Metadata = map[string]string{"multi_nozzle_diameter_mode": "1"} },
			mixed:  true,
		},
	}

	for name, tt := range tests {
		spec := dualSpec()
		tt.modify(&spec)
		plate, _ := open(t, spec).Plate(1)
		if !slices.Equal(plate.FilamentChanges, tt.changes) || plate.DynamicNozzleMap != tt.dynamic || plate.MixedDiameterMode != tt.mixed {
			t.Errorf("%s: changes %v, dynamic %v, mixed %v", name, plate.FilamentChanges, plate.DynamicNozzleMap, plate.MixedDiameterMode)
		}
	}
}

// A hostile file is refused.
func TestOpen_Errors(t *testing.T) {
	t.Parallel()
	const model = "3D/3dmodel.model"
	big := strings.Repeat("0", 4096)
	items := func(objects, items int) map[string]string {
		return map[string]string{model: "<model><resources>" + strings.Repeat(`<object id="1"/>`, objects) +
			"</resources><build>" + strings.Repeat(`<item objectid="1"/>`, items) + "</build></model>"}
	}

	tests := map[string]struct {
		entries map[string]string
		limits  threemf.Limits
		want    error
	}{
		"parent path":         {entries: map[string]string{"Metadata/../../evil": "x"}, want: threemf.ErrUnsafePath},
		"absolute path":       {entries: map[string]string{"/etc/passwd": "x"}, want: threemf.ErrUnsafePath},
		"backslash":           {entries: map[string]string{`Metadata\evil`: "x"}, want: threemf.ErrUnsafePath},
		"drive letter":        {entries: map[string]string{"C:/evil": "x"}, want: threemf.ErrUnsafePath},
		"too many entries":    {entries: map[string]string{"a": "1", "b": "2", "c": "3"}, limits: threemf.Limits{MaxEntries: 2}, want: threemf.ErrTooLarge},
		"total size":          {entries: map[string]string{"a": big}, limits: threemf.Limits{MaxTotalBytes: 1024}, want: threemf.ErrTooLarge},
		"metadata entry size": {entries: map[string]string{"Metadata/project_settings.config": `{"a":"` + big + `"}`}, limits: threemf.Limits{MaxEntryBytes: 1024}, want: threemf.ErrTooLarge},
		"model size":          {entries: map[string]string{model: "<model/>" + strings.Repeat(" ", 4096)}, limits: threemf.Limits{MaxModelBytes: 1024}, want: threemf.ErrTooLarge},
		"huge filament number": {
			entries: map[string]string{"Metadata/slice_info.config": `<config><plate><filament id="1152921504606846976"/></plate></config>`}, want: threemf.ErrTooLarge,
		},
		// The default limit, which a small file must not exceed cheaply.
		"objects above the default": {entries: items(100_001, 0), want: threemf.ErrTooLarge},
		"items above the default":   {entries: items(0, 100_001), want: threemf.ErrTooLarge},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := threemf.OpenContext(t.Context(), writeZip(t, tt.entries), threemf.WithLimits(tt.limits))
			// A file that is too large is not a broken one.
			if !errors.Is(err, tt.want) || (errors.Is(tt.want, threemf.ErrTooLarge) && errors.Is(err, threemf.ErrInvalid)) {
				t.Errorf("err = %v, want %v alone", err, tt.want)
			}
		})
	}

	// Two entries of one name, of which a reader may see either.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, first := zw.Create(model)
	_, second := zw.Create(model)
	if err := errors.Join(first, second, zw.Close()); err != nil {
		t.Fatal(err)
	}
	twice := filepath.Join(t.TempDir(), "twice.3mf")
	if err := os.WriteFile(twice, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := threemf.OpenContext(t.Context(), twice); !errors.Is(err, threemf.ErrInvalid) {
		t.Errorf("duplicate entry: %v", err)
	}
}

// entry returns the content of one file of the 3MF at path.
func entry(t *testing.T, path, name string) string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := zr.Close(); err != nil {
			t.Error(err)
		}
	}()
	f, err := zr.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCopyWithoutScripts(t *testing.T) {
	t.Parallel()
	const (
		project  = "Metadata/project_settings.config"
		embedded = "Metadata/process_settings_1.config"
	)
	tests := map[string]struct {
		entries map[string]string
		removed []string // entries that must have lost their scripts
		err     error
	}{
		"project settings": {entries: map[string]string{project: `{"post_process":["/bin/x"],"wall_loops":"3"}`}, removed: []string{project}},
		"a single value":   {entries: map[string]string{project: `{"post_process":"/bin/x","wall_loops":"3"}`}, removed: []string{project}},
		"embedded preset": {
			entries: map[string]string{project: `{"post_process":[],"wall_loops":"3"}`, embedded: `{"post_process":["/bin/x"],"wall_loops":"3"}`},
			removed: []string{embedded},
		},
		"none": {entries: map[string]string{project: `{"post_process":[""],"wall_loops":"3"}`, embedded: `{"wall_loops":"3"}`}},
		// What cannot be read might still name a script that Studio reads.
		"unreadable preset": {entries: map[string]string{embedded: "\uFEFF" + `{"post_process":["/bin/x"]}`}, err: threemf.ErrInvalid},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entries := map[string]string{"3D/3dmodel.model": "<model/>"}
			maps.Copy(entries, tt.entries)
			dst := filepath.Join(t.TempDir(), "dst.3mf")

			removed, err := threemf.CopyWithoutScripts(writeZip(t, entries), dst)

			if !errors.Is(err, tt.err) || removed != (len(tt.removed) > 0) {
				t.Fatalf("removed %t, err %v", removed, err)
			}
			if !removed {
				if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("a copy was written: %v", err)
				}
				return
			}
			for name := range entries {
				got := entry(t, dst, name)
				switch {
				case strings.Contains(got, "/bin/x"):
					t.Errorf("%s still names the script: %s", name, got)
				case slices.Contains(tt.removed, name) && !strings.Contains(got, `"wall_loops":"3"`):
					t.Errorf("%s lost other settings: %s", name, got)
				case !slices.Contains(tt.removed, name) && got != entries[name]:
					t.Errorf("%s was changed: %s", name, got)
				}
			}
		})
	}
}

// Bambu Studio 02.09 copies the process configuration onto every object when it
// is asked to orient, with quotes it does not escape. What is asked of a later
// slice must win over those copies.
func TestCopyRepaired(t *testing.T) {
	t.Parallel()
	spec := dualSpec()
	spec.Plates[0].Objects[0].Settings = map[string]string{"wall_loops": "2", "brim_width": "5"}
	entries, err := threemftest.Entries(spec)
	if err != nil {
		t.Fatal(err)
	}
	const name = "Metadata/model_settings.config"
	entries[name] = strings.Replace(entries[name], `</object>`, `<part id="1"><metadata key="wall_loops" value="9"/></part></object>`, 1)
	entries[name] = strings.Replace(entries[name], `<metadata key="extruder" value="1"/>`,
		`<metadata key="extruder" value="1"/>
<metadata key="compatible_printers" value=""A & B <x>""/>
`, 1)
	src := writeZip(t, entries)

	p, err := threemf.OpenContext(t.Context(), src)
	if err != nil || !slices.Contains(p.ObjectSettings, "wall_loops") {
		t.Fatalf("OpenContext = %+v, %v", p, err)
	}

	dir := t.TempDir()
	dst, again := filepath.Join(dir, "clean.gcode.3mf"), filepath.Join(dir, "again.3mf")
	if repaired, err := threemf.CopyRepaired(src, dst, []string{"wall_loops", "plater_name"}); err != nil || !repaired {
		t.Fatalf("CopyRepaired = %v, %v", repaired, err)
	}
	p, err = threemf.OpenContext(t.Context(), dst)
	if err != nil {
		t.Fatal(err)
	}
	plate, _ := p.Plate(1)
	if slices.Contains(p.ObjectSettings, "wall_loops") || !slices.Contains(p.ObjectSettings, "brim_width") || plate.Name != "cubes" {
		t.Errorf("ObjectSettings = %v, plate name %q", p.ObjectSettings, plate.Name)
	}
	got := entry(t, dst, name)
	if !strings.Contains(got, `value="&quot;A &amp; B &lt;x>&quot;"`) || !strings.Contains(got, `<metadata key="wall_loops" value="9"/>`) {
		t.Errorf("settings = %s", got)
	}
	if repaired, err := threemf.CopyRepaired(dst, again, nil); err != nil || repaired {
		t.Errorf("a sound file was repaired: %v, %v", repaired, err)
	}
}
