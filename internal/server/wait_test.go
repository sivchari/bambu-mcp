package server

// Waiting for a print.

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
)

const noStage = 255

// onceWaiting runs act when the next progress notification shows that the wait
// has seen the running print.
func (h *harness) onceWaiting(act func()) {
	notifications := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()

		return len(h.progress)
	}
	before := notifications()
	done := make(chan struct{})
	finished := make(chan struct{})

	h.t.Cleanup(func() {
		close(done)
		<-finished
	})

	go func() {
		defer close(finished)

		for notifications() == before {
			select {
			case <-time.After(5 * time.Millisecond):
			case <-done:
				return
			}
		}

		act()
	}()
}

// wait calls wait_for_print on "desk".
func (h *harness) wait(args j) waitOutput {
	h.t.Helper()

	all := j{"max_minutes": 1}
	maps.Copy(all, args)

	var out waitOutput
	h.ok("wait_for_print", all, &out)

	return out
}

func TestWaitForPrint_Events(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		change j
		want   string
	}{
		"finished":  {j{"gcode_state": "FINISH", "mc_percent": 100}, eventFinished},
		"failed":    {j{"gcode_state": "FAILED"}, "failed"},
		"paused":    {j{"gcode_state": "PAUSE"}, "paused"},
		"new error": {j{"print_error": 0x05004003}, "error"},
		"new HMS":   {j{"hms": []any{j{"attr": 0x03000100, "code": 0x00010007}}}, "error"},
		"idle":      {j{"gcode_state": "IDLE"}, "ended"},
		"other job": {j{"subtask_name": "vase"}, "other_job"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, harnessConfig{}, busyP2S())
				h.onceWaiting(func() { h.printer.set(tt.change) })

				if out := h.wait(nil); out.Event != tt.want {
					t.Errorf("event = %q, want %q: %+v", out.Event, tt.want, out)
				}

				h.printer.untouched(t)
			})
		})
	}
}

// Printers raise codes that Bambu Studio hides while nothing is wrong, so one
// appearing must not end the wait.
func TestWaitForPrint_InternalCode(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, harnessConfig{}, busyP2S())
		h.onceWaiting(func() {
			h.onceWaiting(func() {
				// Once this is reported, the status with the code has been judged.
				h.onceWaiting(func() { h.printer.set(j{"gcode_state": "FINISH", "mc_percent": 100}) })
				h.printer.set(j{"layer_num": 12})
			})
			h.printer.set(j{"hms": []any{j{"attr": 0x05000600, "code": 0x00020070}}, "layer_num": 11})
		})

		out := h.wait(nil)
		if out.Event != eventFinished || len(out.Status.Errors) != 0 ||
			!slices.Equal(out.Status.InternalCodes, []string{"0500_0600_0002_0070"}) {
			t.Errorf("output = %+v", out)
		}
	})
}

// A P2S accepts a start and reports RUNNING with the new job and 0 percent at
// once, while the layer is still the one the previous job ended at.
func TestWaitForPrint_LayerOfThePreviousJobRightAfterTheStart(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		started := j{
			"gcode_state": "RUNNING", "subtask_name": "two", "mc_percent": 0, "stg_cur": noStage,
			"layer_num": 15, "total_layer_num": 15,
		}

		// The server is connected when the previous job ends.
		spec := idleP2S()
		maps.Copy(spec.status, started)
		maps.Copy(spec.status, j{"gcode_state": "FINISH", "subtask_name": "one", "mc_percent": 100})

		h := newHarness(t, harnessConfig{}, spec)
		h.printers()
		h.printer.set(started)
		h.seen(func(s bambu.Status) bool { return s.State == bambu.StateRunning })

		if v := h.printers()[0]; v.Layer != 0 || v.TotalLayers != 0 {
			t.Errorf("right after the start, printer_status shows layer %d of %d", v.Layer, v.TotalLayers)
		}

		// Homing (stage 13) and no layer yet, then the first layers.
		h.onceWaiting(func() {
			for _, report := range []j{{"stg_cur": 13, "layer_num": 0}, {"stg_cur": 0, "layer_num": 1}, {"layer_num": 5}} {
				synctest.Wait()
				h.printer.set(report)
			}
		})

		if out := h.wait(j{"until_layer": 5}); out.Event != eventLayer || out.Status.Layer != 5 {
			t.Errorf("event = %q at layer %d: %s", out.Event, out.Status.Layer, out.Message)
		}

		h.mu.Lock()
		defer h.mu.Unlock()

		for _, p := range h.progress {
			if strings.Contains(p.Message, "layer 15 ") {
				t.Errorf("progress %q tells the leftover layer", p.Message)
			}
		}
	})
}

// A wait must not report that nothing prints while the printer may be printing,
// as in a state this server does not know.
func TestWaitForPrint_EndsWithoutAnEvent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		unknown := busyP2S()
		unknown.status["gcode_state"] = "INIT"

		h := newHarness(t, harnessConfig{}, unknown)
		if out := h.wait(nil); out.Event != eventStillPrinting {
			t.Errorf("event = %q: %s", out.Event, out.Message)
		}

		h.wantRefusal("wait_for_print", j{"max_minutes": 100000}, "max_minutes")
	})
}

func TestWaitForPrint_Reconnects(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, harnessConfig{}, busyP2S())
		h.onceWaiting(func() {
			// The new connection asks for the status and learns that the print ended.
			h.printer.setOnPushall(func(status map[string]any) { status["gcode_state"] = "FINISH" })
			h.printer.DropMQTT()
		})

		if out := h.wait(nil); out.Event != eventFinished {
			t.Errorf("event = %q: %s", out.Event, out.Message)
		}
	})
}

func TestWaitForPrint_ConnectionLost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, harnessConfig{}, busyP2S())
		h.onceWaiting(h.printer.Close)

		// Longer than a printer may stay away.
		if out := h.wait(j{"max_minutes": 10}); out.Event != "connection_lost" {
			t.Errorf("event = %q", out.Event)
		}
	})
}
