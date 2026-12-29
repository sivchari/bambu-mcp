package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
)

const (
	defaultWaitMinutes = 10
	maxWaitMinutes     = 720
)

// What ends a wait.
const (
	eventFinished       = "finished"
	eventFailed         = "failed"
	eventEnded          = "ended"
	eventPaused         = "paused"
	eventError          = "error"
	eventWrongTray      = "wrong_tray"
	eventLayer          = "layer"
	eventPercent        = "percent"
	eventOtherJob       = "other_job"
	eventNotPrinting    = "not_printing"
	eventStillPrinting  = "still_printing"
	eventConnectionLost = "connection_lost"
)

type waitInput struct {
	Printer      string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	UntilLayer   int    `json:"until_layer,omitempty" jsonschema:"return too once the print is at this layer"`
	UntilPercent int    `json:"until_percent,omitempty" jsonschema:"return too once this much of the print is done, 1 to 100"`
	MaxMinutes   int    `json:"max_minutes,omitempty" jsonschema:"longest wait, 1 to 720 minutes (default 10)"`
}

type waitOutput struct {
	Printer       string      `json:"printer"`
	Event         string      `json:"event"`
	Message       string      `json:"message"`
	WaitedMinutes float64     `json:"waited_minutes"`
	Status        printerView `json:"status"`
}

func (c *core) addWaitTool() {
	addTool(c, toolSpec{
		name: "wait_for_print", title: "Wait for a print", effect: reads,
		description: "Return when the running print finishes, fails or pauses, shows a new error or gets to the layer or " +
			"percentage you name, and after max_minutes at the latest. Only reads. The event still_printing means that none " +
			"of this has come yet: another call waits on. wrong_tray means that a tray feeds that was not asked for; it ends " +
			"one wait, and stays in the warnings of the status.",
	}, c.waitForPrint)
}

// watch follows one print of one printer.
type watch struct {
	c        *core
	printer  config.Printer
	in       waitInput
	describe describeFunc
	client   *bambu.Client
	start    bambu.Status
	last     bambu.Status
	notify   func(bambu.Status)
	deadline <-chan time.Time
	// wrong is what is said about trays that were not asked for, and old the
	// part of it that was told before this wait and has held ever since. Only
	// what is not old ends the wait.
	wrong, old []string
}

func (c *core) waitForPrint(
	ctx context.Context, req *mcp.CallToolRequest, in waitInput,
) (*mcp.CallToolResult, waitOutput, error) {
	var out waitOutput

	if in.MaxMinutes == 0 {
		in.MaxMinutes = defaultWaitMinutes
	}

	switch {
	case in.MaxMinutes < 1 || in.MaxMinutes > maxWaitMinutes:
		return nil, out, fmt.Errorf("max_minutes must be between 1 and %d", maxWaitMinutes)
	case in.UntilPercent < 0 || in.UntilPercent > 100:
		return nil, out, errors.New("until_percent must be between 1 and 100")
	case in.UntilLayer < 0:
		return nil, out, errors.New("until_layer must be positive")
	}

	p, err := c.printerNamed(in.Printer)
	if err != nil {
		return nil, out, err
	}

	client, err := c.client(ctx, p)
	if err != nil {
		return nil, out, err
	}

	timer := time.NewTimer(time.Duration(in.MaxMinutes) * time.Minute)
	defer timer.Stop()

	began := time.Now()
	w := &watch{
		c: c, printer: p, in: in, client: client, deadline: timer.C,
		describe: c.describer(p), notify: c.progress(ctx, req, p),
	}

	event, err := w.run(ctx)
	if err != nil {
		return nil, out, err
	}

	last := c.jobs.current(p.Name, w.last)
	out = waitOutput{
		Printer: p.Name, Event: event,
		WaitedMinutes: float64(time.Since(began).Round(6*time.Second)) / float64(time.Minute),
		Status:        summarize(p, last, w.describe),
	}
	out.Status.Warnings = c.trays.observe(p.Name, last)
	out.Status.ErrorNote = c.missingTexts(p, out.Status.Errors)
	if event == eventWrongTray {
		// What ended the wait is named even if it has just passed.
		out.Status.Warnings = w.wrong
	}

	c.trays.tell(p.Name, out.Status.Warnings)

	out.Message = waitMessage(event, p.Name, out.Status)

	return nil, out, nil
}

func (w *watch) run(ctx context.Context) (string, error) {
	// A print that was started a moment ago may not be reported yet.
	settle := time.NewTimer(settleTime)
	defer settle.Stop()

	for {
		changed := w.client.Changed()
		w.last = w.client.Status()
		w.c.jobs.observe(w.printer.Name, w.last)

		// An unknown state may be that of a print; no state at all is not yet
		// an answer.
		if w.last.State != "" && w.last.State.MayBeBusy() {
			break
		}

		select {
		case <-changed:
		case <-settle.C:
			return eventNotPrinting, nil
		case <-w.deadline:
			return eventNotPrinting, nil
		case <-w.client.Done():
			return eventConnectionLost, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}

	w.start = w.last
	now := w.c.jobs.current(w.printer.Name, w.start)
	w.old = w.c.trays.told(w.printer.Name, w.c.trays.observe(w.printer.Name, now))
	w.notify(now)

	if w.start.State == bambu.StatePause {
		return eventPaused, nil
	}

	for {
		changed := w.client.Changed()
		w.last = w.client.Status()
		w.c.jobs.observe(w.printer.Name, w.last)
		w.notify(w.c.jobs.current(w.printer.Name, w.last))

		if event := w.event(w.last); event != "" {
			return event, nil
		}

		select {
		case <-changed:
		case <-w.deadline:
			return eventStillPrinting, nil
		case <-ctx.Done():
			return "", ctx.Err()
		case <-w.client.Done():
			event, err := w.reconnect(ctx)
			if event != "" || err != nil {
				return event, err
			}
		}
	}
}

// reconnect replaces a lost connection. It gives up when the printer stays away.
func (w *watch) reconnect(ctx context.Context) (event string, err error) {
	gone := time.NewTimer(goneAfter)
	defer gone.Stop()

	for {
		attempt, cancel := context.WithTimeout(ctx, goneAfter)
		client, err := w.c.client(attempt, w.printer)

		cancel()

		if err == nil && client.Err() == nil {
			w.client = client

			return "", nil
		}

		select {
		case <-time.After(retryAfter):
		case <-gone.C:
			return eventConnectionLost, nil
		case <-w.deadline:
			return eventConnectionLost, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// event returns what happened since the start, or "".
func (w *watch) event(s bambu.Status) string {
	// Without the numbers of the print before; a print being prepared has none.
	now := w.c.jobs.current(w.printer.Name, s)
	counting := now.State == bambu.StateRunning || now.State == bambu.StatePause
	w.wrong = w.c.trays.observe(w.printer.Name, now)

	// A warning that went away is news when it comes back.
	if now.Complete {
		w.old = slices.DeleteFunc(w.old, func(warning string) bool { return !slices.Contains(w.wrong, warning) })
	}

	// A print error or HMS entry that was not there at the start is new. An HMS
	// code that Bambu Studio hides from its users does not count: it asks
	// nothing of anybody, so it must not end a wait.
	before := w.start.PrintError
	failed := s.PrintError != nil && (before == nil || before.Code != s.PrintError.Code) ||
		slices.ContainsFunc(s.HMS, func(h bambu.HMS) bool {
			if slices.ContainsFunc(w.start.HMS, func(b bambu.HMS) bool { return b.ID == h.ID }) {
				return false
			}

			_, internal := w.describe(h.ID)

			return !internal
		})

	switch {
	case slices.ContainsFunc(w.wrong, func(warning string) bool { return !slices.Contains(w.old, warning) }):
		return eventWrongTray
	case s.State == bambu.StateFinish:
		return eventFinished
	case s.State == bambu.StateFailed:
		return eventFailed
	case s.State == bambu.StateIdle:
		return eventEnded
	case s.Job.Name != w.start.Job.Name && s.Job.Name != "" && w.start.Job.Name != "":
		return eventOtherJob
	case s.State == bambu.StatePause:
		return eventPaused
	case failed:
		return eventError
	case w.in.UntilLayer > 0 && counting && now.Layer >= w.in.UntilLayer:
		return eventLayer
	case w.in.UntilPercent > 0 && counting && now.Progress >= w.in.UntilPercent:
		return eventPercent
	default:
		return ""
	}
}

// progress returns a function that tells the client how far the print is, if the
// client asked to be told.
func (c *core) progress(ctx context.Context, req *mcp.CallToolRequest, p config.Printer) func(bambu.Status) {
	token := req.Params.GetProgressToken()
	if token == nil {
		return func(bambu.Status) {}
	}

	var (
		sent     float64
		layer    = -1
		progress = -1
	)

	return func(s bambu.Status) {
		if s.Progress == progress && s.Layer == layer {
			return
		}

		progress, layer = s.Progress, s.Layer
		// The value has to grow with every notification, also when only the
		// layer changed.
		sent = max(float64(s.Progress), sent+0.001)

		err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token, Progress: sent, Total: 100,
			Message: c.secrets.scrub(fmt.Sprintf("%s: %d%%, layer %d of %d", p.Name, s.Progress, s.Layer, s.TotalLayers)),
		})
		if err != nil {
			c.log.Debug("progress notification", "error", err)
		}
	}
}

func waitMessage(event, name string, s printerView) string {
	job := "the print"
	if s.Job != "" {
		job = "job " + quoted(s.Job)
	}

	switch event {
	case eventFinished:
		return fmt.Sprintf("%s has finished %s.", name, job)
	case eventFailed:
		return fmt.Sprintf("%s did not get to the end of %s: the print failed, or somebody stopped it.", name, job)
	case eventEnded:
		return fmt.Sprintf("%s is idle again, so %s is over.", name, job)
	case eventPaused:
		return fmt.Sprintf("%s has paused %s, which goes on only once somebody has seen to it.", name, job)
	case eventError:
		return fmt.Sprintf("%s shows an error that it did not show before, while printing %s.", name, job)
	case eventWrongTray:
		return fmt.Sprintf("%s: %s is fed from another tray than asked. %s", name, job, strings.Join(s.Warnings, " "))
	case eventLayer:
		return fmt.Sprintf("%s is at layer %d of %s.", name, s.Layer, job)
	case eventPercent:
		return fmt.Sprintf("%s has got as far into %s as the percentage you named.", name, job)
	case eventOtherJob:
		return fmt.Sprintf("%s: another job started: %s.", name, job)
	case eventNotPrinting:
		return fmt.Sprintf("%s has no print running that could be waited for.", name)
	case eventStillPrinting:
		return fmt.Sprintf("%s is still at work on %s. Another wait_for_print picks it up from here.", name, job)
	default:
		return fmt.Sprintf("%s: the connection to the printer broke for good, so nobody knows how %s goes on.", name, job)
	}
}
