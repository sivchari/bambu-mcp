package server

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// Pausing is always safe. Resuming sets the head and bed in motion, perhaps with
// somebody's hands in the printer.
func TestControlPrint_PauseIsFreeAndResumeNeedsConfirmation(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, busyP2S())

	h.ok("control_print", j{"action": "pause"}, nil)
	h.printer.set(j{"gcode_state": "PAUSE"})
	h.wantRefusal("control_print", j{"action": "pause"}, "paused")

	c := h.prepare("control_print", j{"action": "resume"})
	contains(t, c.Message, "hands", "bracket", "desk")
	h.printer.wantSent(t, "pause")

	h.ok("control_print", c.with(j{"action": "resume"}), nil)
	h.printer.wantSent(t, "pause", "resume")
}

// A confirmation to resume is for the reason the print paused, which a person
// may have accepted the risk of and no other.
func TestControlPrint_ResumeIsBoundToWhatPausedIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, paused(objectsError, j{"stg_cur": 6}))
	resume := j{"action": "resume"}

	c := h.prepare("control_print", resume)
	contains(t, c.Message, "head and bed move", "paused because the filament ran out", "0500_8072", "Foreign objects were found")

	h.printer.set(j{"stg_cur": 17})
	h.seen(func(s bambu.Status) bool { return s.Stage != nil && s.Stage.ID == 17 })
	h.wantRefusal("control_print", c.with(resume), "token")

	c = h.prepare("control_print", resume)
	h.printer.set(j{"print_error": 0})
	h.seen(func(s bambu.Status) bool { return s.PrintError == nil })
	h.wantRefusal("control_print", c.with(resume), "token")
	h.printer.untouched(t)
}

// Each action sends its command, after a confirmation when question says what is
// asked.
func TestControl_Commands(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		spec     fakeSpec
		tool     string
		args     j
		question string
		want     j
	}{
		"speed": {
			busyP2S(), "set_speed", j{"level": "sport"}, "",
			j{"command": "print_speed", "param": "3"},
		},
		"light": {
			idleP2S(), "set_light", j{"on": true}, "",
			j{"command": "ledctrl", "led_node": "chamber_light", "led_mode": "on"},
		},
		"reset a slot": {
			p2s(nil), "set_filament", j{"action": "reset", "ams_id": 0, "slot_id": 1}, "Clear",
			j{"command": "ams_filament_setting", "slot_id": 1.0, "tray_info_idx": "", "tray_type": ""},
		},
		"read an RFID tag": {
			p2s(nil), "set_filament", j{"action": "read_rfid", "ams_id": 0, "slot_id": 2}, "",
			j{"command": "ams_get_rfid", "ams_id": 0.0, "slot_id": 2.0},
		},
		"clear an error": {
			paused(canceledError, j{"gcode_state": "FAILED"}), "recover_error", j{"action": "clear"}, "0300_400C",
			j{"command": "uiop", "action": "close", "err": "0300400C"},
		},
		"stop drying": {
			p2s(j{"ams": dryer(j{"info": "23", "dry_time": 60}, petgSpool)}),
			"dry_filament", j{"action": "stop", "ams_id": 0}, "Stop",
			j{"command": "ams_filament_drying", "mode": 0.0},
		},
		"nozzle": {
			idleP2S(), "set_temperature", j{"heater": "nozzle", "celsius": 220}, "220",
			j{"param": "M104 S220\n"},
		},
		"bed": {
			idleP2S(), "set_temperature", j{"heater": "bed", "celsius": 60}, "60",
			j{"command": "set_bed_temp", "temp": 60.0},
		},
		"chamber": {
			h2d(modern(h2dStatus())), "set_temperature", j{"heater": "chamber", "celsius": 45}, "45",
			j{"command": "set_ctt", "ctt_val": 45.0},
		},
		"load a tray": {
			idleP2S(), "load_filament", j{"action": "load", "ams_id": 0, "slot_id": 2}, "PETG",
			j{"command": "ams_change_filament", "ams_id": 0.0, "slot_id": 2.0, "target": 2.0},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// A change that the fake never reports is waited for in vain.
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, harnessConfig{options: control()}, tt.spec)
				// An error is gone from the status once its dialog is closed.
				h.printer.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
					if c.Name() != "uiop" {
						return nil, false
					}

					h.printer.status["print_error"] = 0

					return []bambutest.Report{bambutest.Ack(c, "success", nil), bambutest.Full(h.printer.status)}, true
				})

				if tt.question == "" {
					h.ok(tt.tool, tt.args, nil)
				} else {
					contains(t, h.confirm(tt.tool, tt.args, nil).Message, tt.question)
				}

				h.printer.wantFields(t, tt.want)
			})
		})
	}
}

// Nobody is asked to confirm what the library would not send.
func TestControl_IncompleteStatusRefusedBeforeAsking(t *testing.T) {
	t.Parallel()

	for tool, tt := range map[string]struct {
		spec fakeSpec
		args j
	}{
		"control_print":     {paused(objectsError, nil), j{"action": "resume"}},
		"skip_objects":      {busyP2S(), j{"ids": []int{10}}},
		"recover_error":     {paused(objectsError, nil), j{"action": "resume"}},
		"configure_printer": {p2s(nil), j{"setting": "door_check", "value": "off"}},
		"set_filament":      {p2s(nil), j{"action": "reset", "ams_id": 0, "slot_id": 1}},
	} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, harnessConfig{options: control()}, tt.spec)
				h.printer.partial = true

				h.wantRefusal(tool, tt.args, "nothing was sent", "only part of its status")
				h.printer.untouched(t)
			})
		})
	}
}

// Nothing heats past its limit, no empty or absent slot is fed from, and only a
// paused print is resumed.
func TestControl_Refusals(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, idleP2S())

	h.wantRefusal("control_print", j{"action": "resume"}, "not paused")
	h.wantRefusal("set_temperature", j{"heater": "nozzle", "celsius": 999}, "300")
	h.wantRefusal("load_filament", j{"action": "load", "ams_id": 0, "slot_id": 3}, "empty")
	h.wantRefusal("load_filament", j{"action": "load", "ams_id": 2, "slot_id": 0}, "AMS")
	h.printer.untouched(t)
}

func TestSetTemperature_OffWhilePrintingNeedsConfirmation(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, busyP2S())

	h.prepare("set_temperature", j{"heater": "nozzle", "celsius": 0})
	h.printer.untouched(t)
}

func TestSetFan_LessPartCoolingNeedsConfirmation(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, desk(partFan(running(p2sStatus()), 100)))

	c := h.confirm("set_fan", j{"fan": "part", "percent": 30}, nil)
	contains(t, c.Message, "30%", "100%", "ruin")
}

// A dialog that was declined sends nothing, even when the reason to ask is gone
// by the time the answer arrives.
func TestSetFan_DeclinedAfterTheFanDropped(t *testing.T) {
	t.Parallel()

	status := partFan(running(p2sStatus()), 100)
	stopped := bambutest.WithFan(status["device"].(j), int(bambu.FanPart), 0)

	var h *harness
	h = newHarness(t, harnessConfig{options: control(), elicit: func(p *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		h.printer.set(j{"device": stopped})

		return decline(p)
	}}, desk(status))

	h.wantRefusal("set_fan", j{"fan": "part", "percent": 50}, "nothing was sent")
	h.printer.untouched(t)
}

func TestSkipObjects_NamesWhatIsSkippedAndLeft(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, busyP2S())
	h.printer.PutFile("/bracket.gcode.3mf", read3MF(t, twoObjects()))

	skip := j{"ids": []int{10, 11}}
	c := h.prepare("skip_objects", skip)
	contains(t, c.Message, "bracket", `"cube" (id 10)`, `"ring" (id 11)`, `Still printed afterwards, 1: "vase" (id 12)`)

	// The token belongs to these ids only.
	h.wantRefusal("skip_objects", c.with(j{"ids": []int{12}}), "token")
	h.wantRefusal("skip_objects", j{"ids": []int{10, 11, 12}}, "every object", "stop")
	contains(t, h.prepare("skip_objects", j{"ids": []int{99}}).Message, "unknown", "99")
	h.printer.untouched(t)

	h.confirm("skip_objects", skip, nil)
	h.printer.wantFields(t, j{"command": "skip_objects", "obj_list": []any{10.0, 11.0}})
}

// The schema refuses a word that it does not list, and so does each handler that
// acts on one, without it.
func TestHandlers_RefuseUnlistedWords(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, p2s(j{"ams": dryer(nil, petgSpool)}))
	ctx, req := t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}

	_, _, control := h.core.controlPrint(ctx, req, controlInput{Action: "other"})
	_, _, temperature := h.core.setTemperature(ctx, req, temperatureInput{Heater: "other", Celsius: 40})
	_, _, filament := h.core.loadFilament(ctx, req, filamentInput{Action: "other"})
	_, _, slot := h.core.setFilament(ctx, req, slotInput{Action: "other"})
	_, _, drying := h.core.dryFilament(ctx, req, dryingInput{Action: "other"})
	_, _, profiles := h.core.flowProfiles(ctx, req, profilesInput{Action: "other"})
	_, _, list := h.core.listFiles(ctx, req, listFilesInput{Storage: "other"})
	_, _, download := h.core.downloadFile(ctx, req, downloadInput{Storage: "other", PrinterFile: "/a.mp4"})

	for tool, err := range map[string]error{
		"control_print": control, "set_temperature": temperature, "load_filament": filament, "set_filament": slot,
		"dry_filament": drying, "flow_profiles": profiles, "list_files": list, "download_file": download,
	} {
		if err == nil || !strings.Contains(err.Error(), `"other"`) {
			t.Errorf("%s: %v", tool, err)
		}
	}

	h.printer.untouched(t)
}
