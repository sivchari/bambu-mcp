package studio_test

// The test binary doubles as the Bambu Studio command line: with fakeEnv set it
// behaves like the real program as far as Slice depends on it. A "fake:" line in
// the first input model (or the fake_directive setting of an input project)
// makes it misbehave.

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sivchari/bambu-mcp/internal/threemf"
	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

const (
	fakeEnv = "BAMBU_FAKE_STUDIO"
	// fakeEnvLog names a file that the fake writes its environment to.
	fakeEnvLog = "BAMBU_FAKE_ENVIRONMENT"
)

func TestMain(m *testing.M) {
	if os.Getenv(fakeEnv) == "1" {
		if err := fakeStudio(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "fake studio:", err)
			os.Exit(99)
		}
		os.Exit(0)
	}
	// Children inherit the variable and become the fake.
	if err := os.Setenv(fakeEnv, "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

type fakeCall struct {
	Args    []string                  `json:"args"`
	Inputs  []string                  `json:"inputs"`
	Configs map[string]map[string]any `json:"configs"` // "machine", "process", "filament_1", …
}

func (c *fakeCall) flag(name string) string {
	if i := slices.Index(c.Args, name); i >= 0 && i+1 < len(c.Args) {
		return c.Args[i+1]
	}
	return ""
}

func fakeStudio(args []string) error {
	if log := os.Getenv(fakeEnvLog); log != "" {
		if err := os.WriteFile(log, []byte(strings.Join(os.Environ(), "\n")), 0o600); err != nil {
			return err
		}
	}
	if slices.Contains(args, "--help") {
		fmt.Println("BambuStudio-09.08.07.06:")
		return nil
	}
	// The inputs follow the name of the output.
	call := &fakeCall{Args: args, Inputs: args[slices.Index(args, "--export-3mf")+2:], Configs: map[string]map[string]any{}}
	d, err := directives(call.Inputs[0])
	if err != nil {
		return err
	}
	if _, ok := d["hang"]; ok {
		time.Sleep(time.Minute)
		return nil
	}
	settings := strings.Split(call.flag("--load-settings"), ";")
	names := []string{"machine", "process"}
	for i, path := range strings.Split(call.flag("--load-filaments"), ";") {
		names, settings = append(names, fmt.Sprintf("filament_%d", i+1)), append(settings, path)
	}
	for i, path := range settings {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		call.Configs[names[i]] = m
	}
	// Like Studio, which refuses scripts rather than running them.
	scripted, _ := call.Configs["process"]["post_process"].([]any)
	if strings.HasSuffix(call.Inputs[0], ".3mf") {
		p, err := threemf.OpenContext(context.Background(), call.Inputs[0])
		if err != nil {
			return err
		}
		for _, s := range p.Values("post_process") {
			if s != "" {
				scripted = append(scripted, s)
			}
		}
	}
	if len(scripted) > 0 {
		return writeResult(-19, "post_process is not supported under CLI.")
	}
	if err := call.export(d); err != nil {
		return err
	}
	return writeResult(0, "Success.")
}

func writeResult(code int, message string) error {
	data, err := json.Marshal(j{"return_code": code, "error_string": message})
	if err != nil {
		return err
	}
	return os.WriteFile("result.json", data, 0o600)
}

func directives(input string) (map[string]string, error) {
	var text string
	if strings.HasSuffix(input, ".3mf") {
		p, err := threemf.OpenContext(context.Background(), input)
		if err != nil {
			return nil, err
		}
		text, _ = p.Settings["fake_directive"].(string)
	} else {
		data, err := os.ReadFile(input)
		if err != nil {
			return nil, err
		}
		text = string(data)
	}
	out := map[string]string{}
	for line := range strings.Lines(text) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "fake:"); ok {
			k, v, _ := strings.Cut(rest, "=")
			out[k] = v
		}
	}
	return out, nil
}

// export writes the sliced project the way Studio would for these arguments.
func (c *fakeCall) export(d map[string]string) error {
	settings := map[string]any{}
	maps.Copy(settings, c.Configs["machine"])
	maps.Copy(settings, c.Configs["process"])
	merged := map[string][]any{}
	var filaments []threemftest.Filament
	for i := 1; c.Configs[fmt.Sprintf("filament_%d", i)] != nil; i++ {
		f := c.Configs[fmt.Sprintf("filament_%d", i)]
		for k, v := range f {
			if list, ok := v.([]any); ok {
				merged[k] = append(merged[k], list...)
			}
		}
		filaments = append(filaments, threemftest.Filament{
			Preset: str(f["filament_settings_id"]), Type: str(f["filament_type"]),
			Color: str(f["filament_colour"]), ID: str(f["filament_id"]),
		})
	}
	for k, v := range merged {
		settings[k] = v
	}
	if key, ok := d["ignore"]; ok {
		settings[key] = "studio-default"
	}
	if key, ok := d["percent"]; ok {
		settings[key] = str(settings[key]) + "%"
	}
	plates, err := c.plates(str(settings["curr_bed_type"]))
	if err != nil {
		return err
	}
	if _, ok := d["drop"]; ok {
		plates[0].Objects = plates[0].Objects[1:]
	}
	for n := range plates {
		for i := range filaments {
			plates[n].Uses = append(plates[n].Uses, threemftest.Use{Filament: i + 1, Grams: 4.5, Metres: 1.5})
		}
		if bed, ok := d["onebed"]; ok {
			plates[n].BedType = bed
		}
	}
	spec := threemftest.Spec{PrinterModel: str(c.Configs["machine"]["printer_model"]), Filaments: filaments, Plates: plates}
	if v, ok := d["printer"]; ok {
		spec.PrinterModel = v
	}
	nozzles, _ := c.Configs["machine"]["nozzle_diameter"].([]any)
	for _, x := range nozzles {
		spec.Nozzles = append(spec.Nozzles, str(x))
	}
	spec.Settings = maps.Clone(settings)
	spec.Settings["printer_model"] = spec.PrinterModel
	// The generator writes these from its own fields.
	for _, key := range []string{"filament_settings_id", "filament_type", "filament_colour", "nozzle_diameter"} {
		delete(spec.Settings, key)
	}
	entries, err := threemftest.Entries(spec)
	if err != nil {
		return err
	}
	// The generator writes the filament lists from its own fields; keep what
	// was merged.
	var project map[string]any
	if err := json.Unmarshal([]byte(entries["Metadata/project_settings.config"]), &project); err != nil {
		return err
	}
	for k, v := range merged {
		project[k] = v
	}
	data, err := json.Marshal(project)
	if err != nil {
		return err
	}
	entries["Metadata/project_settings.config"] = string(data)
	recorded, err := json.Marshal(c)
	if err != nil {
		return err
	}
	entries["Metadata/fake_call.json"] = string(recorded)
	archive, err := threemftest.Zip(entries)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.flag("--outputdir"), c.flag("--export-3mf")), archive, 0o600)
}

// plates lays the objects out like Studio does for what the tests need: a
// project keeps its plates when all of them are sliced, and the plate type that
// a plate sets for itself wins over bedType.
func (c *fakeCall) plates(bedType string) ([]threemftest.Plate, error) {
	number, err := strconv.Atoi(c.flag("--slice"))
	if err != nil {
		return nil, err
	}
	var own []threemf.Plate
	if strings.HasSuffix(c.Inputs[0], ".3mf") {
		p, err := threemf.OpenContext(context.Background(), c.Inputs[0])
		if err != nil {
			return nil, err
		}
		own = p.Plates
	} else {
		var p threemf.Plate
		for i, input := range c.Inputs {
			p.Objects = append(p.Objects, threemf.Object{ID: i + 1, Name: filepath.Base(input)})
		}
		own = []threemf.Plate{p}
	}
	// A project is repeated, the objects of model files are cloned.
	cloned, _, _ := strings.Cut(c.flag("--clone-objects"), ",")
	copies, err := strconv.Atoi(cmp.Or(c.flag("--repetitions"), cloned, "1"))
	if err != nil {
		return nil, err
	}
	ids := map[string]string{"Textured PEI Plate": "textured_plate", "Cool Plate": "cool_plate", "Engineering Plate": "eng_plate", "High Temp Plate": "hot_plate"}
	var out []threemftest.Plate
	for i, pl := range own {
		if number != 0 && i+1 != number {
			continue
		}
		bed := bedType
		if pl.OwnBedType != "" {
			bed = pl.OwnBedType
		}
		plate := threemftest.Plate{Index: i + 1, Seconds: 600, Weight: 4.5, BedType: ids[bed]}
		for range copies {
			for _, o := range pl.Objects {
				plate.Objects = append(plate.Objects, threemftest.Object{ID: len(plate.Objects) + 1, Name: o.Name})
			}
		}
		out = append(out, plate)
	}
	return out, nil
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		if len(t) > 0 {
			return str(t[0])
		}
	}
	return ""
}

// readCall returns what the fake studio recorded in a sliced file.
func readCall(t *testing.T, path string) fakeCall {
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
	f, err := zr.Open("Metadata/fake_call.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	var call fakeCall
	if err := json.Unmarshal(data, &call); err != nil {
		t.Fatal(err)
	}
	return call
}
