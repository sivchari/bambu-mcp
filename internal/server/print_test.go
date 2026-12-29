package server

// Uploading and starting prints: what is sent, what is refused before anything
// is sent or written, and what a confirmation is bound to.

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu/bambutest"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

const (
	x1cSerial = "00M00A000000001"
	a1Serial  = "03900A000000001"
)

type printOutput struct {
	Accepted    bool   `json:"accepted"`
	PrinterFile string `json:"printer_file"`
	Storage     string `json:"storage"`
	Plate       int    `json:"plate"`
}

// source is the AMS unit and slot that ams_mapping2 of a print command names for
// the filament of the file with that index.
func source(body map[string]any, filament int) [2]any {
	m := body["ams_mapping2"].([]any)[filament].(map[string]any)

	return [2]any{m["ams_id"], m["slot_id"]}
}

func TestStartPrint_SendsTheTraysOfOneNozzle(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	local := write3MF(t, "cube.gcode.3mf", p2sSpec())

	var out printOutput
	c := h.confirm("start_print", j{"local_file": local}, &out)
	contains(t, c.Message, "desk", "cube.gcode.3mf", "plate 1", "1h2m", "20.5", "AMS A slot 1", "AMS A slot 3", "PETG", "plate clear")

	if !out.Accepted || out.PrinterFile != "/cube.gcode.3mf" || out.Plate != 1 {
		t.Errorf("output = %+v", out)
	}

	want, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}

	if stored, ok := h.printer.File("/cube.gcode.3mf"); !ok || !slices.Equal(stored, want) {
		t.Errorf("uploaded %d bytes, want %d", len(stored), len(want))
	}

	h.printer.wantFields(t, j{
		"command": "project_file", "param": "Metadata/plate_1.gcode", "url": "ftp:///cube.gcode.3mf", "subtask_name": "cube",
		"use_ams": true, "bed_leveling": true, "timelapse": false, "ams_mapping": []any{0.0, -1.0, 2.0},
	})

	// The second filament of the file is not used by the plate.
	body := h.printer.onlySent(t)
	if unused, third := source(body, 1), source(body, 2); unused != [2]any{255.0, 255.0} || third != [2]any{0.0, 2.0} {
		t.Errorf("unused filament = %v, third = %v", unused, third)
	}
}

// The plate that was asked for is the one that is described and started.
func TestStartPrint_SecondPlate(t *testing.T) {
	t.Parallel()

	spec := p2sSpec()
	second := spec.Plates[0]
	second.Index, second.Seconds, second.Weight = 2, 600, 7
	second.Uses = []threemftest.Use{{Filament: 1, Grams: 7}}
	spec.Plates = append(spec.Plates, second)

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())

	var out printOutput
	c := h.confirm("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", spec), "plate": 2}, &out)
	contains(t, c.Message, "Plate 2: about 10m, 7.0 g.")

	if out.Plate != 2 {
		t.Errorf("plate = %d", out.Plate)
	}

	h.printer.wantFields(t, j{"param": "Metadata/plate_2.gcode"})
}

func TestStartPrint_SendsTheTraysOfTwoNozzles(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, h2d(h2dStatus()))
	c := h.confirm("start_print", j{"local_file": write3MF(t, "duo.gcode.3mf", h2dSpec())}, nil)
	contains(t, c.Message, "tried on a P2S only, not on the H2D")

	// The red PLA must come from the AMS of the left nozzle and the PETG from
	// the one of the right nozzle.
	body := h.printer.onlySent(t)
	if got := body["ams_mapping"]; !reflect.DeepEqual(got, []any{4.0, 1.0}) {
		t.Errorf("ams_mapping = %v", got)
	}

	if _, ok := body["nozzle_mapping"]; ok {
		t.Error("nozzle_mapping sent")
	}
}

func TestStartPrint_ExternalSpoolOfTheNozzle(t *testing.T) {
	t.Parallel()

	// No AMS tray holds TPU; only the external spool of the left nozzle does.
	soft := h2dSpec()
	soft.Filaments[0].Type = "TPU"
	soft.Plates[0].Uses = []threemftest.Use{{Filament: 1, Grams: 4}}

	h := newHarness(t, harnessConfig{options: printing()}, h2d(h2dStatus()))
	h.confirm("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", soft)}, nil)

	if got := source(h.printer.onlySent(t), 0); got != [2]any{254.0, 0.0} {
		t.Errorf("source = %v, want the spool 254", got)
	}
}

func TestStartPrint_FileOnThePrinter(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	h.printer.PutFile("/models/cube.gcode.3mf", read3MF(t, p2sSpec()))

	h.confirm("start_print", j{"printer_file": "/models/cube.gcode.3mf", "timelapse": true, "bed_leveling": "off"}, nil)
	h.printer.wantFields(t, j{"url": "ftp:///models/cube.gcode.3mf", "timelapse": true, "bed_leveling": false})

	if got := h.printer.writes(); len(got) != 0 {
		t.Errorf("a file that is on the printer was written again: %v", got)
	}

	// The confirmation is of what the file held.
	start := j{"printer_file": "/models/cube.gcode.3mf"}
	c := h.prepare("start_print", start)

	other := p2sSpec()
	other.Plates[0].Seconds = 90000
	h.printer.PutFile("/models/cube.gcode.3mf", read3MF(t, other))

	h.wantRefusal("start_print", c.with(start), "token")
	h.printer.wantSent(t, "project_file")
}

func TestStartPrint_Refusals(t *testing.T) {
	t.Parallel()

	type scenario struct {
		status  func(map[string]any)
		partial bool
		file    func(*threemftest.Spec)
		args    j
		want    []string
	}

	set := func(key string, value any) func(map[string]any) {
		return func(s map[string]any) { s[key] = value }
	}
	mapped := func(mismatch bool, m ...j) j { return j{"filaments": m, "accept_material_mismatch": mismatch} }

	tests := map[string]scenario{
		"printing":                {status: set("gcode_state", "RUNNING"), want: []string{"RUNNING"}},
		"state unknown":           {status: set("gcode_state", "OFFLINE"), want: []string{"OFFLINE"}},
		"only part of the status": {partial: true, want: []string{"cannot be checked against it"}},
		"nozzle differs":          {status: func(s map[string]any) { setNozzleDiameter(s, 0.6) }, want: []string{"0.6", "0.4"}},
		"nozzle unknown": {
			status: func(s map[string]any) {
				delete(s, "nozzle_diameter")
				delete(s["device"].(j)["nozzle"].(j)["info"].([]any)[0].(j), "diameter")
			},
			want: []string{"nozzle", "not report"},
		},
		"other model":     {file: func(s *threemftest.Spec) { s.PrinterModel = "Bambu Lab P1S" }, want: []string{"P1S", "P2S"}},
		"model not given": {file: func(s *threemftest.Spec) { s.PrinterModel = "" }, want: []string{"which printer"}},
		"plate unclear": {
			file: func(s *threemftest.Spec) {
				second := s.Plates[0]
				second.Index = 2
				s.Plates = append(s.Plates, second)
			},
			want: []string{"plate", "1, 2"},
		},
		"material not loaded": {file: func(s *threemftest.Spec) { s.Filaments[2].Type = "ABS" }, want: []string{"ABS"}},
		"mapped to another material": {
			args: mapped(false, j{"filament": 1, "ams_id": 0, "slot_id": 2}), want: []string{"PETG", "PLA", "accept_material_mismatch"},
		},
		"mapped to an empty tray":    {args: mapped(true, j{"filament": 1, "ams_id": 0, "slot_id": 3}), want: []string{"empty"}},
		"mapped to a missing unit":   {args: mapped(false, j{"filament": 1, "ams_id": 2, "slot_id": 0}), want: []string{"AMS"}},
		"two filaments on one spool": {args: mapped(true, j{"filament": 1, "ams_id": 255}, j{"filament": 3, "ams_id": 255}), want: []string{"external"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// A part of a status is waited on for as long as the library waits.
			synctest.Test(t, func(t *testing.T) {
				spec := idleP2S()
				if tt.status != nil {
					tt.status(spec.status)
				}

				file := p2sSpec()
				if tt.file != nil {
					tt.file(&file)
				}

				h := newHarness(t, harnessConfig{options: printing(), elicit: accept}, spec)
				h.printer.partial = tt.partial

				args := j{"local_file": write3MF(t, "cube.gcode.3mf", file)}
				maps.Copy(args, tt.args)

				h.wantRefusal("start_print", args, tt.want...)
				h.printer.untouched(t)

				if len(h.dialogs) != 0 {
					t.Error("the user was asked about a print that is refused")
				}
			})
		})
	}
}

func TestStartPrint_RefusalsOfTwoNozzles(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		status func(map[string]any)
		args   j
		want   []string
	}{
		"a tray of the other nozzle": {
			args: j{"filaments": []j{{"filament": 1, "ams_id": 0, "slot_id": 0}}}, want: []string{"left", "right"},
		},
		"a unit that feeds an unknown nozzle": {
			status: func(s map[string]any) {
				for _, u := range s["ams"].(j)["ams"].([]any) {
					delete(u.(j), "info")
				}
			},
			args: j{"filaments": []j{{"filament": 1, "ams_id": 1, "slot_id": 0}}}, want: []string{"nozzle"},
		},
		"the left nozzle differs": {
			status: func(s map[string]any) {
				s["device"].(j)["nozzle"].(j)["info"].([]any)[1].(j)["diameter"] = 0.6
			},
			want: []string{"left", "0.6"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status := h2dStatus()
			if tt.status != nil {
				tt.status(status)
			}

			h := newHarness(t, harnessConfig{options: printing()}, h2d(status))

			args := j{"local_file": write3MF(t, "duo.gcode.3mf", h2dSpec())}
			maps.Copy(args, tt.args)

			h.wantRefusal("start_print", args, tt.want...)
			h.printer.untouched(t)
		})
	}
}

func TestStartPrint_ConfiguredModelDisagreesWithSerial(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())

	file, err := config.Load(h.cfgPath)
	if err == nil {
		file.Printers[0].Model = "H2S"
		err = file.Save(h.cfgPath)
	}

	if err != nil {
		t.Fatal(err)
	}

	h.wantRefusal("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}, "serial")
	h.printer.untouched(t)
}

// The printer's state is read again after the upload.
func TestStartPrint_BusyByTheTimeItWouldStart(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	h.printer.setOnPushall(func(status map[string]any) {
		if _, uploaded := h.printer.File("/cube.gcode.3mf"); uploaded {
			status["gcode_state"] = "RUNNING"
		}
	})

	start := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}
	c := h.prepare("start_print", start)
	h.wantRefusal("start_print", c.with(start), "RUNNING", "not started")
	h.printer.wantSent(t)
}

// What refuses no print still has to be what the user agreed to.
func TestStartPrint_ChangedByTheTimeItWouldStart(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	h.printer.setOnPushall(func(status map[string]any) {
		if _, uploaded := h.printer.File("/cube.gcode.3mf"); uploaded {
			status["print_error"] = 0x0300800A
		}
	})

	start := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}
	c := h.prepare("start_print", start)
	h.wantRefusal("start_print", c.with(start), "changed after the confirmation")
	h.printer.wantSent(t)
}

// A file of the user is replaced only when overwrite says so, and then only the
// file that the confirmation showed.
func TestPrintTools_ReplacingNeedsConfirmation(t *testing.T) {
	t.Parallel()

	zone := time.FixedZone("east", 9*60*60)

	for _, tool := range []string{"upload_file", "start_print"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: printing(), hooks: func(hk *hooks) { hk.zone = zone }}, idleP2S())
			h.printer.PutFile("/cube.gcode.3mf", []byte("the user's own file"))
			h.printer.SetListDate("/cube.gcode.3mf", "Dec 20 18:27")

			local := write3MF(t, "cube.gcode.3mf", p2sSpec())
			h.wantRefusal(tool, j{"local_file": local}, "overwrite")

			args := j{"local_file": local, "overwrite": true}
			c := h.prepare(tool, args)
			// The time is that of the computer, not of the printer's listing.
			contains(t, c.Message, `"/cube.gcode.3mf"`, "19 bytes", "replace", "-12-21 03:27)")
			h.printer.untouched(t)

			h.printer.PutFile("/cube.gcode.3mf", []byte("somebody else's work"))
			h.wantRefusal(tool, c.with(args), "changed")
			h.printer.untouched(t)

			h.confirm(tool, args, nil)

			if got := h.printer.writes(); !slices.Equal(got, []string{"STOR /cube.gcode.3mf"}) {
				t.Errorf("writes = %v", got)
			}
		})
	}
}

// What was sent must not be sent again, whatever the outcome.
func TestStartPrint_NoReply(t *testing.T) {
	t.Parallel()

	for name, lost := range map[string]bool{"silent": false, "connection lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
				h.printer.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
					if c.Name() != "project_file" {
						return nil, false
					}

					if lost {
						h.printer.DropMQTT()
					}

					return nil, true
				})

				start := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}
				c := h.prepare("start_print", start)
				h.wantRefusal("start_print", c.with(start),
					"outcome unknown", "did not answer the project_file command", "look at the printer", "do not retry")
				h.printer.wantSent(t, "project_file")
			})
		})
	}
}

func TestStartPrint_AfterASendOtherTokensAreVoid(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	h.printer.PutFile("/a.gcode.3mf", read3MF(t, p2sSpec()))

	start := j{"printer_file": "/a.gcode.3mf"}
	first := h.prepare("start_print", start)
	second := h.prepare("start_print", start)

	h.ok("start_print", first.with(start), nil)
	h.wantRefusal("start_print", second.with(start), "token")
	// The printer still says that it is idle.
	contains(t, h.prepare("start_print", start).Message, "already sent")
	h.printer.wantSent(t, "project_file")
}

// A print that was refused cannot still start, so only one that was accepted
// before it is warned about.
func TestStartPrint_ARefusedPrintIsNotWaitedFor(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	h.printer.PutFile("/a.gcode.3mf", read3MF(t, p2sSpec()))

	refuse := func(c bambutest.Command) ([]bambutest.Report, bool) {
		return []bambutest.Report{bambutest.Ack(c, "fail", nil)}, true
	}
	start := j{"printer_file": "/a.gcode.3mf"}
	refused := func() {
		t.Helper()

		c := h.prepare("start_print", start)
		h.wantRefusal("start_print", c.with(start), "refused the command")
	}

	h.printer.setReply(refuse)
	refused()

	next := h.prepare("start_print", start)
	if strings.Contains(next.Message, "already sent") {
		t.Errorf("after a refused print:\n%s", next.Message)
	}

	h.printer.setReply(nil)
	h.ok("start_print", next.with(start), nil)
	h.printer.setReply(refuse)
	refused()
	contains(t, h.prepare("start_print", start).Message, "already sent")
}

// Only a sliced file is written to the printer, and only under the name of one.
func TestUploadFile_Refusals(t *testing.T) {
	t.Parallel()

	other := p2sSpec()
	other.PrinterModel = "Bambu Lab A1"
	wide := p2sSpec()
	wide.Nozzles = []string{"0.6"}

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())

	h.wantRefusal("upload_file", j{"local_file": write3MF(t, "a.gcode.3mf", other)}, "A1")
	h.wantRefusal("upload_file", j{"local_file": write3MF(t, "b.gcode.3mf", wide)}, "0.6")
	h.wantRefusal("upload_file", j{"local_file": write3MF(t, "d.3mf", p2sSpec())}, ".gcode.3mf")
	h.wantRefusal("upload_file", j{"local_file": write3MF(t, "e.gcode.3mf", p2sSpec()), "printer_file": "/x.txt"}, ".gcode.3mf")
	h.printer.untouched(t)
}

// A file can stop the print or run G-code of its own between two layers, so the
// confirmation says so.
func TestStartPrint_ConfirmationSaysTheLayerChanges(t *testing.T) {
	t.Parallel()

	entries, err := threemftest.Entries(p2sSpec())
	if err != nil {
		t.Fatal(err)
	}

	entries["Metadata/custom_gcode_per_layer.xml"] = `<?xml version="1.0" encoding="utf-8"?><custom_gcodes_per_layer>` +
		`<plate><plate_info id="1"/>` +
		`<layer top_z="4.2" type="4" extruder="1" color="" extra="M104 S300&#10;G4 S60" gcode="M104 S300&#10;G4 S60"/>` +
		`<layer top_z="2" type="1" extruder="1" color="" extra="" gcode="M400 U1"/></plate></custom_gcodes_per_layer>`

	data, err := threemftest.Zip(entries)
	if err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(t.TempDir(), "layers.gcode.3mf")
	writeFile(t, file, string(data))

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())

	c := h.prepare("start_print", j{"local_file": file})
	contains(t, c.Message, "a pause at 2 mm", `own G-code at 4.2 mm, run as written: "M104 S300 G4 S60"`)

	if strings.Contains(c.Message, "\nG4") {
		t.Errorf("the G-code breaks the line: %s", c.Message)
	}
}
