package server

// Filament sources that have not been tried on hardware: what was asked to be
// fed is kept and compared with what the printer says it feeds.

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sivchari/bambu"
)

// untriedSlot reports whether nothing about feeding from a slot has been tried
// on hardware.
func untriedSlot(s bambu.Slot) bool { return untriedNote(s) != "" }

// untriedNote is what a confirmation of a change to such a slot says.
func untriedNote(s bambu.Slot) string {
	switch s.Kind() {
	case bambu.SlotAMSLite:
		return "\nThe AMS lite of an A2L is addressed as Bambu Studio does it, which has not been tried on hardware."
	case bambu.SlotRackUnit, bambu.SlotHolder:
		return "\nThis slot of a direct rack (H3C, P3C) is addressed as Bambu Studio does it, which has not been tried " +
			"on hardware."
	default:
		return ""
	}
}

// switcherNote is what a confirmation says of feeding through a filament
// switcher, which holds for loading and printing alike.
func switcherNote(s bambu.Status) string {
	if !s.FilamentSwitcher {
		return ""
	}

	return "\nThe filament switcher is driven as Bambu Studio does it, which has not been tried on a real printer."
}

// askedTrays is what a command asked a printer to feed.
type askedTrays struct {
	// sentPrint is the print that asked; a load has no name and ends otherwise.
	sentPrint
	// slots holds the source of every filament of the print, or the one slot of
	// a load.
	slots []bambu.Slot
	// before is what fed the nozzles when the command was sent, which may stay
	// there for a while.
	before []bambu.Slot
	// beforeJob is what the printer then named for the filaments of its last
	// job, which it may still name right after the next one starts.
	beforeJob []bambu.Slot
	// wasBusy and running are whether a job ran then, and its name.
	wasBusy bool
	running string
	// told are the warnings that a result of a tool has carried.
	told []string
}

// over takes note of s and reports whether what was asked is no longer of
// concern: the print is over, a job followed the load, or nothing of it showed
// in time.
func (a *askedTrays) over(s bambu.Status) bool {
	if a.name != "" {
		return a.sentPrint.over(s)
	}

	a.seen = s.ReceivedAt

	return s.ReceivedAt.Sub(a.at) > awaitPrint || (s.State.MayBeBusy() && (!a.wasBusy || s.Job.Name != a.running))
}

// trayWatch holds what was asked of each printer until it is over: a print until
// its job ends, a load until the slot is seen to feed.
type trayWatch struct {
	mu    sync.Mutex
	asked map[string]*askedTrays
}

// fedSlots are the sources that feed the nozzles now.
func fedSlots(s bambu.Status) []bambu.Slot {
	var out []bambu.Slot

	for _, n := range s.Nozzles {
		if n.Slot != nil && *n.Slot != bambu.UnusedSlot {
			out = append(out, *n.Slot)
		}
	}

	return out
}

// expect records what the next command asks of a printer, in the place of what
// was asked before. Nothing is kept unless a slot is untried.
func (t *trayWatch) expect(printer string, s bambu.Status, job string, slots ...bambu.Slot) {
	t.mu.Lock()
	defer t.mu.Unlock()

	delete(t.asked, printer)

	if !slices.ContainsFunc(slots, untriedSlot) {
		return
	}

	if t.asked == nil {
		t.asked = map[string]*askedTrays{}
	}

	t.asked[printer] = &askedTrays{
		sentPrint: sentPrint{name: job, at: s.ReceivedAt}, slots: slots, before: fedSlots(s), beforeJob: s.JobSlots,
		wasBusy: s.State.MayBeBusy(), running: s.Job.Name,
	}
}

// tell notes that a result of a tool has carried the warnings.
func (t *trayWatch) tell(printer string, warnings []string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if a := t.asked[printer]; a != nil {
		for _, w := range warnings {
			if !slices.Contains(a.told, w) {
				a.told = append(a.told, w)
			}
		}
	}
}

// told returns those of warnings that a result of a tool has carried before.
func (t *trayWatch) told(printer string, warnings []string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	a := t.asked[printer]
	if a == nil {
		return nil
	}

	return slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return !slices.Contains(a.told, w) })
}

// mayBeOld reports whether the printer may still say what it said before the
// command: what was there may stay until the first layer is under way. s must be
// without the layer of the previous print, as jobTracker.current returns it.
func (a *askedTrays) mayBeOld(s bambu.Status) bool {
	return a.name == "" || s.State != bambu.StateRunning || s.Layer < 1
}

// mapped compares what the printer says about the filaments of the job with what
// was asked.
func (a *askedTrays) mapped(s bambu.Status) []string {
	if a.mayBeOld(s) && slices.Equal(s.JobSlots, a.beforeJob) {
		return nil
	}

	var out []string

	for i, want := range a.slots {
		if want == bambu.UnusedSlot || i >= len(s.JobSlots) {
			continue
		}

		// How an external spool or holder is named in this list is not known.
		got := s.JobSlots[i]
		if got == bambu.UnusedSlot || got == want || outside(want) {
			continue
		}

		out = append(out, fmt.Sprintf("WRONG TRAY: the printer says that it feeds filament %d of this print from %s, "+
			"not from %s as asked. Stop the print unless you know why.", i+1, got, want))
	}

	return out
}

// fed compares what is in the nozzles with what was asked.
func (a *askedTrays) fed(s bambu.Status) []string {
	mayBeOld := a.mayBeOld(s)

	// The sources that were asked for, by name.
	var names []string

	for _, slot := range a.slots {
		if slot != bambu.UnusedSlot && !slices.Contains(names, slot.String()) {
			names = append(names, slot.String())
		}
	}

	var out []string

	for _, slot := range fedSlots(s) {
		if slices.Contains(a.slots, slot) || (mayBeOld && slices.Contains(a.before, slot)) {
			continue
		}

		warning := fmt.Sprintf("WRONG TRAY: a nozzle is fed from %s, which was not asked for (%s was). "+
			"Check it before the wrong material is printed.", slot, strings.Join(names, " and "))
		if a.name != "" {
			warning += " A backup spool that the printer switched to would also show this."
		}

		out = append(out, warning)
	}

	return out
}

// observe returns what a status of a printer says against what was asked of it,
// and drops what is over. A status older than one already observed changes
// nothing.
func (t *trayWatch) observe(printer string, s bambu.Status) []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	a := t.asked[printer]
	if a == nil || !s.Complete {
		return nil
	}

	late := s.ReceivedAt.Before(a.seen)
	if !late && a.over(s) {
		delete(t.asked, printer)

		return nil
	}

	if a.name == "" {
		out := a.fed(s)
		if !late && slices.Contains(fedSlots(s), a.slots[0]) {
			delete(t.asked, printer)
		}

		return out
	}

	if !a.runs(s) {
		return nil
	}

	return append(a.mapped(s), a.fed(s)...)
}
