package server

// Answers to print errors and calibration.

import (
	"maps"
	"slices"
	"testing"
)

// canceledError is 0300_400C, "The task was canceled.", for which Bambu Studio
// lists no buttons.
const canceledError = 0x0300400C

func paused(code int, extra j) fakeSpec {
	fields := j{"gcode_state": "PAUSE", "print_error": code, "subtask_name": "bracket"}
	maps.Copy(fields, extra)

	return p2s(fields)
}

func TestRecoverError_SendsAfterConfirmation(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, paused(objectsError, nil))

	c := h.confirm("recover_error", j{"action": "resume", "error_code": "0500_8072"}, nil)
	contains(t, c.Message, "0500_8072", "Foreign objects were found on the plate.", "resume", "bracket")
	h.printer.wantFields(t, j{"command": "resume", "err": "83918962", "param": "reserve", "job_id": "4711"})
}

func TestRecoverError_TokenIsForOneError(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, paused(objectsError, nil))
	stop := j{"action": "stop"}

	c := h.prepare("recover_error", stop)
	h.printer.set(j{"print_error": ignoreError})

	h.wantRefusal("recover_error", c.with(stop), "nothing was sent")
	h.printer.untouched(t)
}

func TestRecoverError_Refusals(t *testing.T) {
	t.Parallel()

	// A stopped print still reports its cancellation; while it waits the error
	// may need an answer.
	canceled := paused(canceledError, nil)
	// Without Bambu Studio's list for the series it is unknown whether an error
	// asks for something.
	unlisted := paused(canceledError, j{"gcode_state": "FAILED"})
	unlisted.serial = "00M00A000000001"

	tests := map[string]struct {
		spec fakeSpec
		args j
		want []string
	}{
		"not offered":           {paused(objectsError, nil), j{"action": "ignore"}, []string{"does not answer", "resume, stop"}},
		"another error":         {paused(objectsError, nil), j{"action": "resume", "error_code": "0500_C010"}, []string{"not 0500_C010"}},
		"unlisted error":        {paused(0x05001234, nil), j{}, []string{"not known", "printer's screen"}},
		"clear while paused":    {canceled, j{"action": "clear"}, []string{"not known"}},
		"no list of the series": {unlisted, j{"action": "clear"}, []string{"nothing was sent", "screen"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: control()}, tt.spec)
			h.wantRefusal("recover_error", tt.args, tt.want...)
			h.printer.untouched(t)
		})
	}
}

func TestControlPrint_ResumeAndTheCurrentError(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		spec    fakeSpec
		refused []string
	}{
		"ignore is offered":   {paused(ignoreError, nil), []string{"recover_error", "ignore, stop"}},
		"only at the printer": {p2s(j{"gcode_state": "PAUSE", "job_attr": 2 << 4}), []string{"on the printer itself"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: control()}, tt.spec)
			h.wantRefusal("control_print", j{"action": "resume"}, tt.refused...)
			h.printer.untouched(t)
		})
	}
}

func TestCalibrate(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, p2s(nil))

	var listed calibrateOutput
	h.ok("calibrate", j{}, &listed)
	h.printer.untouched(t)

	if listed.Accepted || !slices.Contains(listed.Items, "vibration") {
		t.Errorf("listed = %+v", listed)
	}

	c := h.confirm("calibrate", j{"items": []any{"vibration", "bed_leveling", "vibration"}}, nil)
	contains(t, c.Message, "plate must be empty", "moves and heats")
	h.printer.wantFields(t, j{"command": "calibration", "option": 6.0})
}
