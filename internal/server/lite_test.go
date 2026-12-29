package server

// The AMS lite of an A2L, whose trays are numbered apart and on which nothing
// has been tried: what the printer says it feeds is compared with what was
// asked.

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// liteUnit is the id an A2L gives its AMS lite.
const liteUnit = 16

// liteTray is the snow and the entry of the mapping for a slot of the AMS lite.
func liteTray(slot int) int { return liteUnit<<8 | slot }

// fedFrom is the extruder of a single nozzle printer that snow says feeds it.
func fedFrom(snow int) j {
	return j{"state": 1, "info": []any{j{"id": 0, "temp": 22, "hnow": 0, "snow": snow}}}
}

// a2l is an idle A2L whose AMS lite holds a white PLA in its second slot.
func a2l() fakeSpec {
	white := tray("1", "PLA", "FFFFFFFF")
	white["tray_info_idx"] = "GFL99"

	status := bambutest.DefaultStatus()
	maps.Copy(status, bambutest.StorageFields(1))
	// An A2L takes the newer commands and stores flow dynamics profiles.
	maps.Copy(status, j{
		"cfg": "0", "stat": "0", "cali_version": 0,
		"device": j{
			"extruder": fedFrom(0xFFFF), // nothing feeds it
			"nozzle":   j{"info": []any{j{"id": 0, "diameter": 0.4, "type": "HA00"}}},
		},
		// Bits 12 and 25: the unit and its second tray.
		"ams": j{
			"ams_exist_bits": "1000", "tray_exist_bits": "2000000", "tray_now": "255",
			"ams": []any{j{"id": "16", "info": "30001005", "humidity": "5", "temp": "0.0", "tray": []any{j{"id": "0"}, white}}},
		},
		"vir_slot": []any{j{"id": "255", "tray_type": "PLA", "tray_color": "FFFFFFFF"}},
	})

	return fakeSpec{name: "desk", serial: "26A00A000000001", status: status}
}

func TestStartPrint_AMSLiteNeedsAllowUntried(t *testing.T) {
	t.Parallel()

	for name, args := range map[string]j{
		"picked by itself": {},
		"named":            {"filaments": []any{j{"filament": 1, "ams_id": liteUnit, "slot_id": 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The external spool holds nothing that would do.
			spec := a2l()
			spec.status["vir_slot"] = []any{j{"id": "255"}}

			h := newHarness(t, harnessConfig{options: printing()}, spec)
			h.printer.PutFile("/cube.gcode.3mf", []byte("old"))

			args["local_file"] = write3MF(t, "cube.gcode.3mf", plaSpec("A2L"))
			args["overwrite"] = true

			// Refused at the first call: nothing is asked and nothing uploaded.
			h.wantRefusal("start_print", args, "AMS lite slot 2", "printing from the AMS lite of an A2L is untried", "--allow-untried")
			h.printer.untouched(t)
		})
	}
}

// untriedA2L is a server for the printer of spec, which runs a print as
// soon as it is sent and then reports fields. It returns what the start said.
func untriedA2L(t *testing.T, spec fakeSpec, fields j) (*harness, confirmation) {
	t.Helper()

	h := newHarness(t, harnessConfig{options: untried()}, spec)
	h.printer.onCommand("project_file", func(status map[string]any) {
		maps.Copy(status, j{"gcode_state": "RUNNING", "subtask_name": "cube", "mc_percent": 0})
		maps.Copy(status, fields)
		h.printer.Publish(bambutest.Full(maps.Clone(status)))
	})

	var out confirmation

	c := h.confirm("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", plaSpec("A2L"))}, &out)
	contains(t, c.Message, "from AMS lite slot 2", "not tried on hardware", "25 for slot 2", "0 to 3")

	return h, out
}

func TestStartPrint_AMSLiteIsCompared(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		fields j
		want   string
	}{
		"the asked tray":   {j{"mapping": []any{liteTray(1)}}, "names the trays that were asked for"},
		"another tray":     {j{"mapping": []any{1}}, "feeds filament 1 of this print from AMS A slot 2, not from AMS lite slot 2"},
		"fed from another": {j{"device": j{"extruder": fedFrom(liteTray(0))}}, "fed from AMS lite slot 1, which was not asked for"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				h, out := untriedA2L(t, a2l(), tt.fields)
				contains(t, out.Message+strings.Join(out.Warnings, "\n"), tt.want)

				body := h.printer.onlySent(t)
				if !reflect.DeepEqual(body["ams_mapping"], []any{25.0}) ||
					!reflect.DeepEqual(body["ams_mapping2"], []any{j{"ams_id": 16.0, "slot_id": 1.0}}) {
					t.Errorf("project_file = %v", body)
				}
			})
		})
	}
}

// After a load another tray in the nozzle is reported, the one that was there
// before is not.
func TestChangeFilament_LoadIsCompared(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, a2l())
	h.confirm("load_filament", j{"action": "load", "ams_id": liteUnit, "slot_id": 1}, nil)

	// feed has the printer report that slot of the AMS lite is in the nozzle.
	feed := func(slot int) string {
		h.printer.set(j{"device": j{"extruder": fedFrom(liteTray(slot))}})
		h.seen(func(s bambu.Status) bool { return s.Nozzles[0].Slot != nil && s.Nozzles[0].Slot.Tray() == slot })

		return strings.Join(h.printers()[0].Warnings, "\n")
	}

	if got := h.printers()[0].Warnings; len(got) != 0 {
		t.Errorf("warnings while nothing is fed = %q", got)
	}

	contains(t, feed(0), "AMS lite slot 1, which was not asked for")

	// Once the asked tray has been seen, the load is done with: what the user
	// changes on the printer later is not its concern.
	feed(1)

	if got := feed(0); got != "" {
		t.Errorf("warnings after the load was seen = %q", got)
	}
}

// A warning ends one wait. The next one goes on, with the warning still in the
// status, until something else is wrong.
func TestWaitForPrint_AWrongTrayEndsOneWait(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, _ := untriedA2L(t, a2l(), j{"mapping": []any{liteTray(1)}, "device": j{"extruder": fedFrom(liteTray(1))}})
		fed := func(slot int) j { return j{"device": j{"extruder": fedFrom(liteTray(slot))}} }

		waitWith := func(args j, then ...j) waitOutput {
			h.onceWaiting(func() {
				for _, report := range then {
					synctest.Wait()
					h.printer.set(report)
				}
			})

			return h.wait(args)
		}

		out := waitWith(j{}, j{"layer_num": 1, "mc_percent": 10}, fed(2))
		if out.Event != eventWrongTray {
			t.Fatalf("first wait: %q: %s", out.Event, out.Message)
		}

		out = waitWith(j{"until_layer": 10}, j{"layer_num": 10})
		if out.Event != eventLayer || !strings.Contains(strings.Join(out.Status.Warnings, "\n"), "AMS lite slot 3") {
			t.Errorf("second wait: %q with %q", out.Event, out.Status.Warnings)
		}

		out = waitWith(j{"until_layer": 30}, fed(3))
		if out.Event != eventWrongTray || !strings.Contains(out.Message, "AMS lite slot 4") {
			t.Errorf("another tray: %q: %s", out.Event, out.Message)
		}

		// Right again, and then wrong as before: that is news to the wait that
		// began in between.
		h.printer.set(fed(1))
		h.seen(func(s bambu.Status) bool { return s.Nozzles[0].Slot != nil && s.Nozzles[0].Slot.Tray() == 1 })

		if out := waitWith(j{"until_layer": 30}, fed(3)); out.Event != eventWrongTray {
			t.Errorf("the same tray again: %q: %s", out.Event, out.Message)
		}
	})
}

// Right after a start the printer may still name the trays, the layer and the
// fed slot of the job before. None of it is a wrong tray until the new print is
// under way.
func TestTrays_LeftoversOfThePreviousJobRightAfterTheStart(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// The previous job was printed from the second slot of AMS A.
		spec := a2l()
		maps.Copy(spec.status, j{
			"gcode_state": "FINISH", "subtask_name": "cube", "mc_percent": 100, "stg_cur": noStage,
			"layer_num": 15, "total_layer_num": 15, "mapping": []any{1}, "device": j{"extruder": fedFrom(1)},
		})
		wrongTray := func(warning string) bool { return strings.Contains(warning, "WRONG TRAY") }

		h, started := untriedA2L(t, spec, nil)

		for _, warnings := range [][]string{started.Warnings, h.printers()[0].Warnings} {
			if slices.ContainsFunc(warnings, wrongTray) {
				t.Errorf("right after the start: %q", warnings)
			}
		}

		h.onceWaiting(func() {
			for _, report := range []j{
				{"layer_num": 0}, {"mapping": []any{liteTray(1)}, "device": j{"extruder": fedFrom(liteTray(1))}},
				{"layer_num": 1}, {"gcode_state": "FINISH"},
			} {
				synctest.Wait()
				h.printer.set(report)
			}
		})

		if out := h.wait(nil); out.Event != eventFinished || slices.ContainsFunc(out.Status.Warnings, wrongTray) {
			t.Errorf("event = %q: %s %q", out.Event, out.Message, out.Status.Warnings)
		}
	})
}
