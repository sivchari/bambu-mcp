package server

// Nozzle racks and filament switchers: which hotend or nozzle a filament really
// goes to.

import (
	"maps"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sivchari/bambu/bambutest"

	"github.com/sivchari/bambu-mcp/internal/threemf/threemftest"
)

func untried() Options {
	return Options{Switches: Switches{AllowPrint: true, AllowUntried: true}}
}

func h2c() fakeSpec {
	return fakeSpec{name: "desk", serial: bambutest.H2CSerial, status: bambutest.H2CStatus()}
}

func h3c() fakeSpec {
	return fakeSpec{name: "desk", serial: bambutest.H3CSerial, status: bambutest.H3CStatus()}
}

// h2cSpec is a plate sliced for an H2C: red PLA on the left nozzle and white
// PLA on the right one.
func h2cSpec() threemftest.Spec {
	spec := h2dSpec()
	spec.PrinterModel = "Bambu Lab H2C"
	spec.Filaments = []threemftest.Filament{
		{Type: "PLA", Color: "#FF0000", ID: "GFA01"},
		{Type: "PLA", Color: "#FFFFFF", ID: "GFA00"},
	}
	spec.Plates[0].Sequence = []int{2, 1, 2}

	return spec
}

// directSpec is a one-filament plate for an H3C, which has a direct rack.
func directSpec(diameter string) threemftest.Spec {
	spec := plaSpec("H3C")
	spec.Nozzles = []string{diameter}
	spec.Plates[0].Sequence = []int{1}
	spec.Plates[0].Nozzles = []threemftest.Nozzle{{ID: 0, Extruder: 1, Diameter: diameter, Volume: "Standard"}}

	return spec
}

func TestStartPrint_RackNeedsAllowUntried(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, h3c())

	h.wantRefusal("start_print", j{"local_file": write3MF(t, "a.gcode.3mf", directSpec("0.4"))},
		"--allow-untried", "open_in_bambu_studio", "not confirmed")
	h.printer.untouched(t)
}

func TestStartPrint_H2C(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: untried()}, h2c())
	h.printer.SetNozzleMapping(1, 19)

	start := j{"local_file": write3MF(t, "duo.gcode.3mf", h2cSpec())}
	c := h.prepare("start_print", start)
	contains(t, c.Message,
		"from AMS B slot 1", "printed by the fixed left hotend (0.4 mm Standard, hardened_steel)",
		"from AMS A slot 1", "printed by rack position 4 (0.4 mm Standard, hardened_steel)", "untried", "plate clear")

	// Nothing but the question has been sent before the user agrees.
	h.printer.wantSent(t, "get_auto_nozzle_mapping")

	if got := h.printer.writes(); len(got) != 0 {
		t.Errorf("writes = %v", got)
	}

	h.ok("start_print", c.with(start), nil)
	h.printer.wantSent(t, "get_auto_nozzle_mapping", "get_auto_nozzle_mapping", "get_auto_nozzle_mapping", "project_file")

	body := h.printer.sent()[3].Body
	if !reflect.DeepEqual(body["nozzle_mapping"], []any{1.0, 19.0}) || !reflect.DeepEqual(body["ams_mapping"], []any{4.0, 0.0}) {
		t.Errorf("project_file = %v", body)
	}
}

// The question which hotends the printer would use changes nothing.
func TestStartPrint_H2CUnansweredQuestion(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, harnessConfig{options: untried()}, h2c())
		h.printer.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
			return nil, c.Name() == "get_auto_nozzle_mapping"
		})

		message := h.wantRefusal("start_print", j{"local_file": write3MF(t, "duo.gcode.3mf", h2cSpec())},
			"did not answer the get_auto_nozzle_mapping query", "nothing was changed")
		if strings.Contains(message, "do not retry") {
			t.Errorf("message = %q", message)
		}

		h.printer.wantSent(t, "get_auto_nozzle_mapping")
	})
}

func TestStartPrint_H2CChangedAfterConfirmation(t *testing.T) {
	t.Parallel()

	// call is the query of the confirmed request that sees another answer.
	for call, want := range map[int]string{2: "token", 3: "changed after the confirmation"} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: untried()}, h2c())
			calls := 0
			h.printer.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
				if c.Name() != "get_auto_nozzle_mapping" {
					return nil, false
				}

				mapping := []int{1, 19}
				if calls++; calls >= call {
					mapping = []int{1, 17}
				}

				return []bambutest.Report{bambutest.MappingReply(c, mapping...)}, true
			})

			start := j{"local_file": write3MF(t, "duo.gcode.3mf", h2cSpec())}
			c := h.prepare("start_print", start)
			h.wantRefusal("start_print", c.with(start), want)

			for _, c := range h.printer.sent() {
				if c.Name() == "project_file" {
					t.Error("the print was sent")
				}
			}

			// Only the change seen before sending comes after the upload.
			if uploaded := len(h.printer.writes()) != 0; uploaded != (call == 3) {
				t.Errorf("writes = %v", h.printer.writes())
			}
		})
	}
}

// x2d is an idle X2D with the AMS units of h2dStatus.
func x2d(status map[string]any) fakeSpec {
	return fakeSpec{name: "desk", serial: "20P00A000000001", status: status}
}

// x2dSwitched is an idle X2D whose two AMS units are on inputs of its filament
// switcher, so that they feed either nozzle.
func x2dSwitched() fakeSpec {
	status := modern(h2dStatus())
	status["aux"] = bambutest.Bits(12, 29)

	units := status["ams"].(j)["ams"].([]any)
	units[0].(j)["info"], units[1].(j)["info"] = "01000e00", "00000e00"

	return x2d(status)
}

// x2dSpec is h2dSpec sliced for an X2D.
func x2dSpec(settings map[string]any) threemftest.Spec {
	spec := h2dSpec()
	spec.PrinterModel, spec.Settings = "Bambu Lab X2D", settings

	return spec
}

func TestRackAndSwitcher_Refusals(t *testing.T) {
	t.Parallel()

	dynamic := h2cSpec()
	dynamic.Plates[0].Metadata = map[string]string{"enable_filament_dynamic_map": "true"}
	twoNozzles := h2cSpec()
	twoNozzles.Plates[0].Uses[1].Groups = "0,1"
	rack := h2dStatus()
	rack["device"].(j)["holder"] = j{"info": 1, "stat": 0}
	// ABS is only on the right external spool.
	onSpool := x2dSpec(map[string]any{"has_filament_switcher": "1"})
	onSpool.Filaments[1].Type = "ABS"

	load := j{"action": "load", "ams_id": 0, "slot_id": 1}

	tests := map[string]struct {
		spec fakeSpec
		// file is printed with args; without one, args load a filament.
		file *threemftest.Spec
		args j
		want []string
	}{
		"a dynamic map":                 {h2c(), &dynamic, nil, []string{"dynamic", "open_in_bambu_studio"}},
		"a filament on two nozzles":     {h2c(), &twoNozzles, nil, []string{"more than one nozzle"}},
		"a rack on an unexpected model": {h2d(rack), new(h2dSpec()), nil, []string{"does not have", "open_in_bambu_studio"}},
		"no hotend of that size":        {h3c(), new(directSpec("0.6")), nil, []string{"no slot that leads to a 0.6 mm Standard hotend"}},
		"a slot with another hotend": {
			h3c(), new(directSpec("0.4")), j{"filaments": []j{{"filament": 1, "ams_id": 32, "slot_id": 2}}}, []string{"flow type"},
		},
		"filaments that move between the nozzles": {
			x2dSwitched(), new(x2dSpec(map[string]any{"enable_filament_dynamic_map": "1"})),
			j{"filaments": []j{{"filament": 1, "ams_id": 0, "slot_id": 0}, {"filament": 2, "ams_id": 0, "slot_id": 1}}},
			[]string{"between its nozzles", `"Enable smart filament assign"`},
		},
		"an external spool beside a switcher": {x2dSwitched(), &onSpool, nil, []string{"external spool", "filament switcher"}},
		"a load without saying the nozzle":    {x2dSwitched(), nil, load, []string{"say which with nozzle", "auxiliary"}},
		"a load into the other nozzle": {
			x2d(modern(h2dStatus())), nil, j{"action": "load", "ams_id": 0, "slot_id": 1, "nozzle": "main"},
			[]string{"feeds the auxiliary nozzle"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			options := untried()
			options.AllowControl = true
			h := newHarness(t, harnessConfig{options: options}, tt.spec)

			tool, args := "load_filament", maps.Clone(tt.args)
			if tt.file != nil {
				if tool, args = "start_print", (j{"local_file": write3MF(t, "a.gcode.3mf", *tt.file)}); tt.args != nil {
					maps.Copy(args, tt.args)
				}
			}

			h.wantRefusal(tool, args, tt.want...)
			h.printer.untouched(t)
		})
	}
}
