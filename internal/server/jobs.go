package server

// Which print a confirmation was given for. Prints that are started on the local
// network all carry the job and task id "0", so two runs of one file look the
// same in a single status report; the server counts the runs it sees instead.

import (
	"sync"
	"time"

	"github.com/sivchari/bambu"
)

// jobSeen is what of a printer's job was last reported.
type jobSeen struct {
	run             int
	at              time.Time
	busy            bool
	job             bambu.Job
	jobID, taskID   string
	layer, progress int
	// oldLayer and oldProgress follow the numbers from before the run.
	oldLayer, oldProgress carried
	printing              bool
	// layerMoved and progressMoved are when the print was first seen to change
	// the number itself, zero until then.
	layerMoved, progressMoved time.Time
}

// carried is a layer or percentage reported while nothing printed, which the
// printer may still report when the next print runs, until it counts anew.
type carried struct {
	value int
	// gone is when a print first reported another value.
	gone time.Time
}

func (c *carried) note(value int, printing bool, at time.Time) {
	switch {
	case !printing:
		*c = carried{value: value}
	case c.gone.IsZero() && value != c.value:
		c.gone = at
	}
}

// covers reports whether value, reported at at, is the one from before.
func (c carried) covers(value int, at time.Time) bool {
	return value == c.value && (c.gone.IsZero() || at.Before(c.gone))
}

// jobTracker numbers the jobs of each printer.
type jobTracker struct {
	mu   sync.Mutex
	seen map[string]jobSeen
}

// observe takes note of a status and returns the number of the job it belongs
// to. A new one is counted when a job starts or ends, its name or ids change, or
// its layer or progress goes back.
func (t *jobTracker) observe(printer string, s bambu.Status) int {
	t.mu.Lock()
	defer t.mu.Unlock()

	last, known := t.seen[printer]
	// Reports are observed by two goroutines, so an older one may come late.
	if !s.Complete || (known && s.ReceivedAt.Before(last.at)) {
		return last.run
	}

	now := jobSeen{
		run: last.run, at: s.ReceivedAt, busy: s.State.MayBeBusy(), job: s.Job, jobID: s.JobID, taskID: s.SubtaskID,
		layer: s.Layer, progress: s.Progress,
	}

	if known && (now.busy != last.busy || now.job != last.job || now.jobID != last.jobID || now.taskID != last.taskID ||
		now.layer < last.layer || now.progress < last.progress) {
		now.run++
	}

	// Only a print that runs or is paused counts its layers and its progress.
	now.printing = s.State == bambu.StateRunning || s.State == bambu.StatePause
	switch {
	// Not a further report of the print that last is of.
	case !now.printing || !last.printing || s.Job != last.job || s.JobID != last.jobID || s.SubtaskID != last.taskID:
	case s.Progress < last.progress:
		// Another print of the same name, whose end was not seen. What the
		// first one moved says nothing about it, but a percentage below the
		// last one cannot be left over from that.
		now.progressMoved = s.ReceivedAt
	default:
		now.layerMoved, now.progressMoved = last.layerMoved, last.progressMoved

		if now.layerMoved.IsZero() && s.Layer != last.layer {
			now.layerMoved = s.ReceivedAt
		}

		if now.progressMoved.IsZero() && s.Progress != last.progress {
			now.progressMoved = s.ReceivedAt
		}
	}

	now.oldLayer, now.oldProgress = last.oldLayer, last.oldProgress
	now.oldLayer.note(s.Layer, now.printing, s.ReceivedAt)
	now.oldProgress.note(s.Progress, now.printing, s.ReceivedAt)

	if t.seen == nil {
		t.seen = map[string]jobSeen{}
	}

	t.seen[printer] = now

	return now.run
}

// current observes s and returns it without the numbers that are left over from
// the print before: a layer or percentage of 0 takes their place.
//
// A printer may run a new print while it still reports where the previous one
// ended (a P2S did for about nine seconds: 0 percent, layer 15 of 15). One
// number at odds with the other, a layer at 0 percent or a percentage without a
// layer, is therefore believed only once the print has been seen to change it.
// A server that connects within the first percent of a print thus learns the
// layer with the next one.
func (t *jobTracker) current(printer string, s bambu.Status) bambu.Status {
	t.observe(printer, s)

	t.mu.Lock()
	seen := t.seen[printer]
	t.mu.Unlock()

	var oldLayer, oldProgress bool

	switch {
	case s.State == bambu.StateRunning || s.State == bambu.StatePause:
		// A report from before the change is still of the leftover.
		unmoved := func(moved time.Time) bool { return moved.IsZero() || s.ReceivedAt.Before(moved) }
		oldLayer = seen.oldLayer.covers(s.Layer, s.ReceivedAt) || (s.Progress == 0 && unmoved(seen.layerMoved))
		oldProgress = seen.oldProgress.covers(s.Progress, s.ReceivedAt) ||
			(s.Layer == 0 && s.TotalLayers > 0 && unmoved(seen.progressMoved))
	case s.State == bambu.StatePrepare:
		// Nothing is printed yet.
		oldLayer, oldProgress = true, s.Progress == 100
	}

	if oldLayer && s.Layer > 0 {
		s.Layer, s.TotalLayers = 0, 0
	}

	if oldProgress {
		s.Progress = 0
	}

	return s
}

// gap is told that reports of a printer may have been missed, as before a new
// connection: what was seen of the last print says nothing about the next
// report. The numbering of the jobs goes on.
func (t *jobTracker) gap(printer string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	seen, known := t.seen[printer]
	if !known {
		return
	}

	seen.oldLayer, seen.oldProgress, seen.printing = carried{}, carried{}, false
	t.seen[printer] = seen
}

// awaitPrint bounds how long what was asked of a printer is kept while nothing
// shows that it began: the start of a print or a load takes minutes at most.
const awaitPrint = 10 * time.Minute

// sentPrint is a print that this server sent, watched until a status shows that
// it is over.
type sentPrint struct {
	// name is that of the job or of its file.
	name string
	// at is when the print was sent, and seen the time of the latest status
	// taken note of.
	at, seen time.Time
	// ran reports that the print was seen, and progress how far.
	ran      bool
	progress int
}

// runs reports whether s is of this print.
func (p *sentPrint) runs(s bambu.Status) bool {
	return s.State.MayBeBusy() && jobBase(s.Job.Name) == jobBase(p.name)
}

// over takes note of s, which is not older than what was seen, and reports
// whether it shows the print to be over: it was seen and is no longer the job,
// its progress went back, which makes it another print of the same name, or it
// did not show in time.
func (p *sentPrint) over(s bambu.Status) bool {
	p.seen = s.ReceivedAt
	done := printedSoFar(s)

	switch {
	case !p.ran && s.ReceivedAt.Sub(p.at) > awaitPrint:
		return true
	case p.ran && (!p.runs(s) || (done > 0 && done < p.progress)):
		return true
	case p.runs(s):
		p.ran, p.progress = true, max(p.progress, done)
	}

	return false
}

// printedSoFar returns the percentage of a job that s says is printed, or 0 when
// no layers are being laid down: while a job is prepared the percentage of the
// one before may still be reported.
func printedSoFar(s bambu.Status) int {
	if s.State != bambu.StateRunning && s.State != bambu.StatePause {
		return 0
	}

	return s.Progress
}

// follow takes note of every report of a connection, so that a print or a load
// that ends between two calls is noticed, and what was kept for it is dropped.
func (c *core) follow(printer string, client *bambu.Client) {
	for {
		changed := client.Changed()
		now := c.jobs.current(printer, client.Status())
		c.trays.observe(printer, now)
		c.started.note(printer, now)

		select {
		case <-changed:
		case <-client.Done():
			return
		}
	}
}

// jobState is what of a printer's job a confirmation is bound to.
type jobState struct {
	Busy      bool
	Job       bambu.Job
	JobID     string
	SubtaskID string
	Run       int
}

func (c *core) jobOf(printer string, s bambu.Status) jobState {
	return jobState{
		Busy: s.State.MayBeBusy(), Job: s.Job, JobID: s.JobID, SubtaskID: s.SubtaskID, Run: c.jobs.observe(printer, s),
	}
}
