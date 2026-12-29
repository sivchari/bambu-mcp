package server

// Printer settings, AMS drying and slots, and what the printer's mode rules out.

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"

	"github.com/sivchari/bambu-mcp/internal/studio"
)

// dryer is the AMS section of a unit 0 with the given trays.
func dryer(unit j, trays ...j) j {
	list := make([]any, len(trays))
	for i, tr := range trays {
		list[i] = tr
	}

	base := j{"id": "0", "info": "3", "dry_time": 0, "dry_sf_reason": []any{}, "tray": list}
	maps.Copy(base, unit)

	return j{"ams_exist_bits": "1", "tray_exist_bits": "f", "tray_now": "255", "ams": []any{base}}
}

var (
	petgSpool = bambutest.SlotStatus(0, "PETG", "GFG99", "000000FF", "")
	plaSpool  = bambutest.SlotStatus(1, "PLA", "GFA00", "FFFFFFFF", "")
)

func TestWeakens(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		setting    bambu.Setting
		value, now string
		want       bool
	}{
		{"spaghetti_detection", "medium", "high", true},
		{"spaghetti_detection", "high", "low", false},
		{"spaghetti_detection", "medium", "", true},
		{"filament_backup", "off", "on", false},
	} {
		if got := weakens(tt.setting, tt.value, tt.now); got != tt.want {
			t.Errorf("weakens(%s, %s, now %q) = %v", tt.setting, tt.value, tt.now, got)
		}
	}
}

func TestConfigurePrinter_WeakeningAProtectionNeedsConfirmation(t *testing.T) {
	t.Parallel()

	// The fake never reports the change, which is waited for in vain.
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, harnessConfig{options: control()}, p2s(nil))

		c := h.confirm("configure_printer", j{"setting": "door_check", "value": "off"}, nil)
		contains(t, c.Message, "door_check", "protection")
		h.printer.wantFields(t, j{"command": "set_door_stat"})
	})
}

func TestAMSDrying_TemperatureFollowsTheFilaments(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		status   j
		args     j
		temp     float64
		filament string
		warning  string
	}{
		"a PLA spool beside PETG lowers it": {
			status: j{"ams": dryer(nil, petgSpool, plaSpool)}, args: j{"filament": "PETG"},
			temp: 45, filament: "PETG", warning: "lowered to 45 degrees because of PLA in AMS A slot 2",
		},
		"an unknown spool is taken for PLA": {
			status: j{"ams": dryer(nil, petgSpool, j{"id": "1", "tray_type": ""})},
			temp:   45, filament: "PETG", warning: "taken for PLA",
		},
		"while printing the print values apply": {
			status: j{"ams": dryer(nil, petgSpool), "gcode_state": "RUNNING"}, temp: 55, filament: "PETG",
		},
		"a preset above the dryer is clamped": {status: j{"ams": dryer(nil)}, args: j{"filament": "PC"}, temp: 65, filament: "PC"},
		"a support filament is named by its use": {
			status: j{"ams": dryer(nil, bambutest.SlotStatus(0, "PLA", "GFS05", "FFFFFFFF", ""))},
			temp:   45, filament: "Support for PLA/PETG",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: control()}, p2s(tt.status))

			args := j{"action": "start", "ams_id": 0}
			maps.Copy(args, tt.args)

			c := h.confirm("dry_filament", args, nil)
			if got := strings.Join(c.Warnings, "; "); (tt.warning == "") != (got == "") || !strings.Contains(got, tt.warning) {
				t.Errorf("warnings = %q, want %q", got, tt.warning)
			}

			h.printer.wantFields(t, j{"temp": tt.temp, "filament": tt.filament})
		})
	}
}

func TestAMSDrying_Refusals(t *testing.T) {
	t.Parallel()

	loaded := dryer(nil, petgSpool)
	loaded["tray_now"] = "0"

	tests := map[string]struct {
		status j
		args   j
		want   []string
	}{
		"too hot for a spool": {
			j{"ams": dryer(nil, petgSpool, plaSpool)}, j{"filament": "PETG", "celsius": 55},
			[]string{"too hot", "PLA in AMS A slot 2", "45"},
		},
		"too hot while printing": {
			j{"ams": dryer(nil, petgSpool), "gcode_state": "RUNNING"}, j{"celsius": 65}, []string{"too hot", "while printing"},
		},
		"above the dryer":             {j{"ams": dryer(nil, petgSpool)}, j{"celsius": 70}, []string{"45 to 65"}},
		"two materials":               {j{"ams": dryer(nil, petgSpool, plaSpool)}, j{}, []string{"PETG and PLA", "say with filament"}},
		"a preset without heat limit": {j{"ams": dryer(nil)}, j{"filament": "Generic TPU"}, []string{"say celsius"}},
		"rotating a loaded spool":     {j{"ams": loaded}, j{"rotate_spool": true}, []string{"unload"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: control()}, p2s(tt.status))

			args := j{"action": "start", "ams_id": 0}
			maps.Copy(args, tt.args)

			h.wantRefusal("dry_filament", args, tt.want...)
			h.printer.untouched(t)
		})
	}
}

// Without Bambu Studio no heat limit is known: the caller has to say the values,
// and the confirmation says that they are unchecked.
func TestAMSDrying_WithoutStudioTheCallerSaysTheValues(t *testing.T) {
	t.Parallel()

	noStudio := func(hk *hooks) {
		hk.studioOptions = []studio.Option{studio.WithPath(filepath.Join("testdata", "no-studio"))}
	}
	h := newHarness(t, harnessConfig{options: control(), hooks: noStudio}, p2s(j{"ams": dryer(nil, petgSpool)}))

	h.wantRefusal("dry_filament", j{"action": "start", "ams_id": 0}, "say celsius and hours")

	c := h.confirm("dry_filament", j{"action": "start", "ams_id": 0, "celsius": 55, "hours": 4}, nil)
	contains(t, c.Message, "not checked")
	h.printer.wantFields(t, j{"temp": 55.0, "duration": 4.0, "filament": "PETG"})
}

// A confirmation is for one unit, however alike the two are.
func TestAMSDrying_ConfirmationIsForOneUnit(t *testing.T) {
	t.Parallel()

	ams := dryer(j{"dry_time": 60})
	ams["ams"] = append(ams["ams"].([]any), dryer(j{"id": "1", "dry_time": 60})["ams"].([]any)...)
	ams["ams_exist_bits"] = "3"

	h := newHarness(t, harnessConfig{options: control()}, p2s(j{"ams": ams}))
	c := h.prepare("dry_filament", j{"action": "stop", "ams_id": 0})

	h.wantRefusal("dry_filament", c.with(j{"action": "stop", "ams_id": 1}), "token is unknown")
	h.printer.wantSent(t)
}

// What a slot is told decides how hot later prints run, so it needs a person,
// and the slot that feeds the running print is not changed.
func TestAMSSlot_SetNeedsConfirmation(t *testing.T) {
	t.Parallel()

	// The fake never reports the change, which is waited for in vain.
	synctest.Test(t, func(t *testing.T) {
		set := j{"action": "set", "ams_id": 0, "slot_id": 1, "filament": "Generic PLA", "color": "#ff0000"}
		h := newHarness(t, harnessConfig{options: control()}, p2s(nil))

		contains(t, h.confirm("set_filament", set, nil).Message, "AMS A slot 2", "Generic PLA", "#FF0000", "PETG")
		h.printer.wantFields(t, j{
			"command": "ams_filament_setting", "ams_id": 0.0, "slot_id": 1.0, "tray_info_idx": "GFL99", "setting_id": "SGFL99",
			"tray_color": "FF0000FF", "tray_type": "PLA", "nozzle_temp_min": 190.0, "nozzle_temp_max": 240.0,
		})

		ams := maps.Clone(bambutest.EveryFeature()["ams"].(j))
		ams["tray_now"] = "1"
		busy := newHarness(t, harnessConfig{options: control()}, p2s(j{"gcode_state": "RUNNING", "ams": ams}))

		busy.wantRefusal("set_filament", set, "the print is using")
		busy.printer.untouched(t)
	})
}

// A flow dynamics profile is only given to a slot when it was calibrated for the
// slot's filament.
func TestFlowProfiles_SelectIsForTheFilamentOfTheSlot(t *testing.T) {
	t.Parallel()

	// The fake never reports the change, which is waited for in vain.
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, harnessConfig{options: control()}, p2s(nil))
		h.printer.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
			if c.Name() != "extrusion_cali_get" {
				return nil, false
			}

			return []bambutest.Report{{"print": j{
				"command": "extrusion_cali_get", "sequence_id": c.SequenceID(), "nozzle_diameter": "0.4",
				"filaments": []any{
					j{"cali_idx": 3, "filament_id": "GFG99", "k_value": "0.035"},
					j{"cali_idx": 4, "filament_id": "GFA00", "k_value": "0.02"},
				},
			}}}, true
		})

		// Slot 2 holds the PETG.
		h.wantRefusal("flow_profiles", j{"action": "select", "ams_id": 0, "slot_id": 1, "profile": 4}, "no profile 4")
		h.ok("flow_profiles", j{"action": "select", "ams_id": 0, "slot_id": 1, "profile": 3}, nil)

		sent := h.printer.sent()
		if last := sent[len(sent)-1]; last.Name() != "extrusion_cali_sel" || last.Body["cali_idx"] != 3.0 || last.Body["tray_id"] != 1.0 {
			t.Errorf("commands = %v", sent)
		}
	})
}

// h2dIn is an idle H2D whose report says what it is set up for and which tool is
// mounted.
func h2dIn(mode int, extTool j) fakeSpec {
	status := modern(h2dStatus())
	device := status["device"].(j)
	device["type"], device["ext_tool"] = mode, extTool

	return h2d(status)
}

// An H2 printer set up for laser work prints, calibrates, heats and loads
// nothing.
func TestMode_NothingOutside3DPrinting(t *testing.T) {
	t.Parallel()

	const says = "laser mode"

	h := newHarness(t, harnessConfig{options: printing()}, h2dIn(0x010, nil))

	h.wantRefusal("calibrate", j{"items": []string{"bed_leveling"}}, says)
	h.wantRefusal("set_temperature", j{"heater": "nozzle", "celsius": 200, "nozzle": "left"}, says)
	h.wantRefusal("load_filament", j{"action": "load", "ams_id": 0, "slot_id": 0}, says)
	h.wantRefusal("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", h2dSpec())}, says)
	h.printer.untouched(t)
}

func TestMode_ConfirmationSaysALaserModuleIsMounted(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, h2dIn(1, j{"mount": 1, "type": "LB00"}))

	c := h.prepare("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", h2dSpec())})
	contains(t, c.Message, "laser module is mounted")
}
