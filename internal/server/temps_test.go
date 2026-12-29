package server

// Temperatures and nozzles: what a confirmation says of them and what they rule
// out.

import (
	"maps"
	"strings"
	"testing"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

// hotSpec is p2sSpec with the temperature settings of a sliced file, sliced for
// a standard flow nozzle: filament 1 has a value for each of two variants.
func hotSpec(change map[string]any) threemftest.Spec {
	spec := p2sSpec()
	spec.Settings = map[string]any{
		"filament_self_index":               []string{"1", "1", "2", "3"},
		"filament_extruder_variant":         []string{"Direct Drive Standard", "Direct Drive High Flow", "Direct Drive Standard", "Direct Drive Standard"},
		"nozzle_temperature":                []string{"220", "230", "220", "255"},
		"nozzle_temperature_initial_layer":  []string{"225", "235", "220", "255"},
		"nozzle_temperature_range_low":      []string{"190", "190", "230"},
		"nozzle_temperature_range_high":     []string{"240", "240", "270"},
		"textured_plate_temp":               []string{"55", "55", "70"},
		"textured_plate_temp_initial_layer": []string{"55", "55", "70"},
		"chamber_temperatures":              []string{"0", "0", "0"},
	}
	spec.Plates[0].Nozzles = []threemftest.Nozzle{{ID: 0, Extruder: 1, Diameter: "0.4", Volume: "Standard"}}

	maps.Copy(spec.Settings, change)

	return spec
}

func TestStartPrint_ConfirmationOfTemperatures(t *testing.T) {
	t.Parallel()

	// Bit 23 of stat is the door.
	alerted := idleP2S()
	alerted.status["print_error"], alerted.status["stat"] = objectsError, "800000"

	dangerous := hotSpec(map[string]any{
		"nozzle_temperature":   []string{"320", "230", "220", "255"},
		"textured_plate_temp":  []string{"120", "55", "0"},
		"chamber_temperatures": []string{"45", "0", "0"},
	})

	tests := map[string]struct {
		spec fakeSpec
		file threemftest.Spec
		args j
		says []string
	}{
		"what the file holds": {
			spec: idleP2S(), file: hotSpec(nil),
			args: j{"filaments": []j{{"filament": 3, "ams_id": 0, "slot_id": 2}}},
			says: []string{
				"nozzle 220 C (first layer 225 C)", "nozzle 255 C", "Bed 55 to 70 C on the Textured PEI Plate", "chamber not heated",
				// The PETG spool says 190-240 C.
				"Filament 3: nozzle 255 C is OUTSIDE the 190-240 C of the spool in AMS A slot 3",
			},
		},
		"dangerous values": {
			spec: alerted, file: dangerous,
			says: []string{
				"Printer error 0500_8072", "The door is open.", "nozzle 320 C is MORE than the 300 C", "Bed 120 C is MORE than the 110 C",
				"no bed temperature for this plate type", "chamber of 45 C; the P2S has no chamber heater",
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: printing()}, tt.spec)

			args := j{"local_file": write3MF(t, "cube.gcode.3mf", tt.file)}
			maps.Copy(args, tt.args)

			c := h.prepare("start_print", args)
			contains(t, c.Message, tt.says...)

			// The warnings come before what is printed.
			if i := strings.Index(c.Message, "Warnings:"); i > strings.Index(c.Message, "Plate 1") {
				t.Errorf("warnings do not come first: %s", c.Message)
			}
		})
	}
}

func TestStartPrint_AnAlertThatAppearedVoidsTheToken(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	start := j{"local_file": write3MF(t, "cube.gcode.3mf", hotSpec(nil))}

	c := h.prepare("start_print", start)
	h.printer.set(j{"print_error": objectsError})
	h.seen(func(s bambu.Status) bool { return s.PrintError != nil })

	h.wantRefusal("start_print", c.with(start), "token")
	h.printer.untouched(t)
}

// A high flow file does not go to a standard flow nozzle.
func TestStartPrint_NozzleFlowType(t *testing.T) {
	t.Parallel()

	spec := hotSpec(nil)
	spec.Plates[0].Uses = []threemftest.Use{{Filament: 1, Grams: 15.5}}
	spec.Plates[0].Nozzles[0].Volume = "High Flow"

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	file := j{"local_file": write3MF(t, "cube.gcode.3mf", spec)}

	h.wantRefusal("start_print", file, "High Flow", "Standard", "slice it")
	h.wantRefusal("upload_file", file, "High Flow", "Standard")
	h.printer.untouched(t)

	// A file that does not say the flow type lists no nozzle, and is warned
	// about.
	spec.Plates[0].Nozzles = nil
	contains(t, h.prepare("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", spec)}).Message, "flow type")
}

// What is in the nozzle decides the temperature it is pulled out at. A P2S says
// what feeds its extruder in device; a printer that does not leaves tray_now to
// tell.
func TestChangeFilament_TemperatureOfWhatIsPulledOut(t *testing.T) {
	t.Parallel()

	// snow is the AMS id above the slot id.
	tests := map[string]struct {
		trayNow string
		snow    int
		current float64
		says    string
	}{
		"AMS slot":      {"2", 2, 215, "PETG in the nozzle now (AMS A slot 3) is pulled out at 215 C"},
		"unknown to us": {"9", 2<<8 | 1, 210, "IS UNKNOWN: the printer is told 210 C"},
	}

	for _, perExtruder := range []bool{true, false} {
		for name, tt := range tests {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				status := p2sStatus()
				status["ams"].(j)["tray_now"] = tt.trayNow

				if perExtruder {
					status["device"].(j)["extruder"].(j)["info"].([]any)[0].(j)["snow"] = tt.snow
				} else {
					delete(status, "device")
				}

				h := newHarness(t, harnessConfig{options: control()}, desk(status))

				c := h.confirm("load_filament", j{"action": "unload"}, nil)
				contains(t, c.Message, tt.says, "from the nozzle of desk")
				h.printer.wantFields(t, j{"curr_temp": tt.current})
			})
		}
	}
}

// The X2D numbers its nozzles as the H2 printers do and names them otherwise, so
// a name must reach the right one.
func TestSetTemperature_NozzleByName(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, x2d(h2dStatus()))

	heat := j{"heater": "nozzle", "celsius": 200, "nozzle": "main"}
	contains(t, h.confirm("set_temperature", heat, nil).Message, "main nozzle")
	h.printer.wantFields(t, j{"extruder_index": 1.0})

	h.wantRefusal("set_temperature", j{"heater": "nozzle", "celsius": 200, "nozzle": "left"}, "no left nozzle")
	h.wantRefusal("set_temperature", j{"heater": "nozzle", "celsius": 200}, "two nozzles", "auxiliary or main")
}
