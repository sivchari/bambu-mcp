package server

// The test binary doubles as the Bambu Studio command line: with fakeStudioEnv
// set it writes a sliced file for the printer of the presets it was given.
// Nothing here opens a window.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sivchari/bambu-mcp/internal/studio"
	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

const (
	fakeStudioEnv = "BAMBU_FAKE_STUDIO"
	// fakeFFmpegEnv names the file in which the test binary, standing in for
	// ffmpeg, records the environment it got. It then fails.
	fakeFFmpegEnv = "BAMBU_FAKE_FFMPEG_ENVIRONMENT"
)

// Print errors of bambuStudio, as numbers and as they are written.
const (
	objectsError = 0x05008072 // resume, stop and a button that only opens a window
	ignoreError  = 0x0500C010 // ignore, stop
)

func TestMain(m *testing.M) {
	if log := os.Getenv(fakeFFmpegEnv); log != "" && slices.Contains(os.Args, "-rtsp_transport") {
		if err := os.WriteFile(log, []byte(strings.Join(os.Environ(), "\n")), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "fake ffmpeg:", err)
		}

		os.Exit(1)
	}

	if os.Getenv(fakeStudioEnv) == "1" {
		if err := fakeStudio(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "fake studio:", err)
			os.Exit(99)
		}

		os.Exit(0)
	}

	// Children inherit the variable and become the fake.
	if err := os.Setenv(fakeStudioEnv, "1"); err != nil {
		panic(err)
	}

	os.Exit(m.Run())
}

func fakeStudio(args []string) error {
	flag := func(name string) string { return args[slices.Index(args, name)+1] }
	settings := map[string]any{}

	for path := range strings.SplitSeq(flag("--load-settings"), ";") {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		if err := json.Unmarshal(data, &settings); err != nil {
			return err
		}
	}

	spec := plaSpec("")
	spec.PrinterModel, _ = settings["printer_model"].(string)
	spec.Plates[0].BedType, spec.Nozzles = "textured_plate", nil

	diameters, _ := settings["nozzle_diameter"].([]any)
	for _, d := range diameters {
		spec.Nozzles = append(spec.Nozzles, fmt.Sprint(d))
	}

	data, err := threemftest.Bytes(spec)
	if err != nil {
		return err
	}

	if err := os.WriteFile(filepath.Join(flag("--outputdir"), flag("--export-3mf")), data, 0o600); err != nil {
		return err
	}

	return os.WriteFile("result.json", []byte(`{"return_code":0,"error_string":"Success."}`), 0o600)
}

// writeJSON writes v to path, making its directory.
func writeJSON(t *testing.T, path string, v any) {
	t.Helper()

	content, err := json.Marshal(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o750)
	}

	if err == nil {
		err = os.WriteFile(path, content, 0o600)
	}

	if err != nil {
		t.Fatal(err)
	}
}

// bambuStudio writes a small tree shaped like Bambu Studio's, with what of it
// the server reads, and returns the options that make the server use it: no test
// reads an installed one.
func bambuStudio(t *testing.T) []studio.Option {
	t.Helper()

	resources, data := filepath.Join(t.TempDir(), "resources"), filepath.Join(t.TempDir(), "data")
	preset := func(kind, name string, p j) {
		p["type"], p["name"], p["instantiation"] = kind, name, "true"
		writeJSON(t, filepath.Join(resources, "profiles", "BBL", kind, name+".json"), p)
	}

	for _, diameter := range []string{"0.4", "0.6"} {
		name := "Bambu Lab P2S " + diameter + " nozzle"
		preset("machine", name, j{
			"printer_model": "Bambu Lab P2S", "nozzle_diameter": []string{diameter},
			"default_print_profile": "Standard " + diameter, "default_filament_profile": []string{"PLA " + diameter},
		})
		preset("process", "Standard "+diameter, j{"compatible_printers": []string{name}})
		preset("filament", "PLA "+diameter, j{"filament_type": []string{"PLA"}, "compatible_printers": []string{name}})
	}

	// Name, id, material, the drying temperatures when idle and while printing,
	// heat distortion and softening.
	for _, f := range [][]string{
		{"Bambu PLA Basic", "GFA00", "PLA", "45", "45", "45", "50"},
		{"Generic PLA", "GFL99", "PLA", "45", "45", "45", "50"},
		{"Generic PETG", "GFG99", "PETG", "65", "55", "75", "60"},
		{"Generic PC", "GFC99", "PC", "90", "80", "110", "100"},
		{"Support W", "GFS05", "PLA", "45", "45", "45", "50"},
		{"Generic TPU", "GFU99", "TPU", "40", "40", "0", "0"},
	} {
		preset("filament", f[0]+" @BBL P2S", j{
			"compatible_printers": []string{"Bambu Lab P2S 0.4 nozzle"},
			"filament_id":         f[1], "setting_id": "S" + f[1], "filament_type": []string{f[2]},
			"nozzle_temperature_range_low": []string{"190"}, "nozzle_temperature_range_high": []string{"240"},
			// The values are listed per kind of dryer.
			"filament_dev_ams_drying_temperature":                 []string{f[3], f[3], f[4], f[4], f[3], f[4], f[3], f[4]},
			"filament_dev_ams_drying_time":                        []string{"12", "8", "12", "8", "12", "12", "12", "12"},
			"filament_dev_ams_drying_heat_distortion_temperature": []string{f[5]},
			"filament_dev_drying_softening_temperature":           []string{f[6]},
		})
	}

	// Error texts and dialog buttons as Bambu Studio downloads them. A blank
	// text marks a code as internal.
	action := func(code string, buttons ...int) j { return j{"ecode": code, "device": "22E", "actions": buttons} }
	writeJSON(t, filepath.Join(data, "hms", "hms_action_22E.json"), j{"ver": 1, "data": []j{
		action("05008072", 28, 5, 6),
		action("0500C010", 27, 5),
	}})
	writeJSON(t, filepath.Join(data, "hms", "hms_en_22E.json"), j{"ver": 1, "data": j{
		"device_hms": j{"en": []j{
			{"ecode": "0300010000010007", "intro": "The heatbed\ttemperature is abnormal."},
			{"ecode": "0500060000020070", "intro": ""},
		}},
		"device_error": j{"en": []j{{"ecode": "05008072", "intro": "Foreign objects were found on the plate."}}},
	}})

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	return []studio.Option{studio.WithPath(exe), studio.WithResourcesDir(resources), studio.WithDataDir(data)}
}
