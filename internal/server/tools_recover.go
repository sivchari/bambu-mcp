package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/studio"
)

// buttons maps the numbers of Bambu Studio's error dialog buttons to what they
// send. Buttons that only open a window of Bambu Studio are left out.
var buttons = map[int]bambu.Action{
	2: bambu.ActionResume, 3: bambu.ActionResume, 4: bambu.ActionResume, 12: bambu.ActionResume, 28: bambu.ActionResume,
	5:  bambu.ActionStop,
	7:  bambu.ActionDone,
	8:  bambu.ActionRetry,
	9:  bambu.ActionRetry,
	34: bambu.ActionRetry,
	11: bambu.ActionClear,
	23: bambu.ActionDontRemind,
	24: bambu.ActionRecheckNozzle,
	25: bambu.ActionIgnore,
	27: bambu.ActionIgnore,
	29: bambu.ActionStopBuzzer,
	35: bambu.ActionStopDrying,
	51: bambu.ActionAbort,
	54: bambu.ActionDisablePurification,
	75: bambu.ActionRetryWithoutReminder,
}

// actionMeanings say what each action does, in the order they are listed in.
var actionMeanings = []struct {
	action bambu.Action
	does   string
}{
	{bambu.ActionResume, "continue the print; the problem is solved or acceptable"},
	{bambu.ActionIgnore, "continue the print without solving the problem"},
	{bambu.ActionRetry, "have the AMS try the filament change again"},
	{bambu.ActionRetryWithoutReminder, "try again and do not remind next time"},
	{bambu.ActionDone, "tell the AMS that the filament came out of the nozzle"},
	{bambu.ActionAbort, "give up the filament change"},
	{bambu.ActionStop, "cancel the print; it cannot be resumed"},
	{bambu.ActionClear, "dismiss the message"},
	{bambu.ActionDontRemind, "do not raise this again while idle"},
	{bambu.ActionRecheckNozzle, "read the nozzle information again"},
	{bambu.ActionStopBuzzer, "silence the alarm"},
	{bambu.ActionStopDrying, "end the drying the printer started by itself"},
	{bambu.ActionDisablePurification, "switch the air filtration off"},
}

func meaningOf(a bambu.Action) string {
	for _, m := range actionMeanings {
		if m.action == a {
			return m.does
		}
	}

	return ""
}

type recoverInput struct {
	Printer   string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Action    string `json:"action,omitempty" jsonschema:"omit to list the actions that fit the current error"`
	ErrorCode string `json:"error_code,omitempty" jsonschema:"the print error the action answers, as the list reports it"`
	Token     string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

type actionView struct {
	Action string `json:"action"`
	Does   string `json:"does"`
}

type recoverOutput struct {
	outcome
	Error   *errorView   `json:"error,omitempty"`
	Actions []actionView `json:"actions,omitempty"`
}

func (c *core) addRecoverTool() {
	names := make([]string, len(actionMeanings))
	for i, m := range actionMeanings {
		names[i] = string(m.action)
	}

	addTool(c, toolSpec{
		name: "recover_error", title: "Answer a printer error", effect: destroys,
		description: "After a pause or failure with a print error: list the answers Bambu Studio offers for that error, " +
			"or send one of them. Call without action first. Sending an action always needs the user's confirmation; " +
			"check with them that the problem at the printer is dealt with. An error with nothing to choose, such as " +
			"one left after a stopped print, is offered as clear while no job runs or is paused.",
		enums: map[string][]string{"action": names},
	}, c.recoverError)
}

// errorActions returns the answers that fit a print error of a printer, in the
// order of actionMeanings.
func (c *core) errorActions(p config.Printer, code uint32) ([]bambu.Action, error) {
	data, _ := c.errorData()

	numbers, err := data.ErrorActions(code, p.Serial)
	if err != nil {
		return nil, fmt.Errorf("reading the list of answers: %w", err)
	}

	var out []bambu.Action

	for _, m := range actionMeanings {
		if slices.ContainsFunc(numbers, func(n int) bool { return buttons[n] == m.action }) {
			out = append(out, m.action)
		}
	}

	return out, nil
}

// unjudgedResume is told when it cannot be checked whether resume answers the
// current error.
const unjudgedResume = "Whether resume is a right answer to this error is unknown: Bambu Studio's list of answers " +
	"is not available. Check the printer's screen."

// resumeNote says what could not be checked before a plain resume. It returns an
// error while the current error asks for another answer.
func (c *core) resumeNote(t target) (note string, err error) {
	if t.status.PrintError == nil {
		return "", nil
	}

	actions, actionsErr := c.errorActions(t.printer, t.status.PrintError.Code)

	switch {
	case actionsErr != nil || len(actions) == 0:
		// Without the list, resume stays possible, and the user is told.
		c.log.Debug("no answers known for a print error", "error", actionsErr)

		return unjudgedResume, nil
	case slices.Contains(actions, bambu.ActionResume):
		return "", nil
	}

	text, _ := c.describer(t.printer)(t.status.PrintError.ID)

	return "", fmt.Errorf("a plain resume does not fit the error %s of %s (%s). Use recover_error, which offers: %s",
		t.status.PrintError.ID, t.printer.Name, clean(text), joined(actions))
}

type recoverState struct {
	Job   jobState
	State bambu.State
	Code  uint32
}

func (c *core) recoverError(
	ctx context.Context, req *mcp.CallToolRequest, in recoverInput,
) (*mcp.CallToolResult, recoverOutput, error) {
	var out recoverOutput

	t, err := c.target(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	current := t.status.PrintError
	if current == nil {
		if in.Action != "" {
			return nil, out, fmt.Errorf("%s reports no print error, so nothing was sent", t.printer.Name)
		}

		out.Printer = t.printer.Name
		out.Message = fmt.Sprintf("%s reports no print error.", t.printer.Name)

		return nil, out, nil
	}

	answers, err := c.answersTo(t, *current)
	if err != nil {
		return nil, out, err
	}

	view := &errorView{Code: current.ID, Kind: "print_error", Text: clean(answers.text)}

	if in.ErrorCode != "" && !strings.EqualFold(in.ErrorCode, current.ID) {
		return nil, out, fmt.Errorf("the current error of %s is %s, not %s; nothing was sent",
			t.printer.Name, current.ID, clean(in.ErrorCode))
	}

	if in.Action == "" {
		out.Printer, out.Error, out.Warnings = t.printer.Name, view, answers.warnings
		out.Message = fmt.Sprintf("%s: nothing was sent.", t.printer.Name)

		for _, a := range answers.actions {
			out.Actions = append(out.Actions, actionView{Action: string(a), Does: meaningOf(a)})
		}

		return nil, out, nil
	}

	if err := t.readOnly(); err != nil {
		return nil, out, err
	}

	action := bambu.Action(in.Action)
	if !slices.Contains(answers.actions, action) {
		if len(answers.actions) == 0 {
			return nil, out, errors.New("no action can be sent for this error; use the printer's screen")
		}

		return nil, out, fmt.Errorf("%s does not answer error %s; it takes %s", in.Action, current.ID, joined(answers.actions))
	}

	// Before asking, so that no confirmation is wasted.
	if answers.closeOnly {
		err = t.client.DryRun().CloseErrorDialog(ctx, current.Code)
	} else {
		err = t.client.DryRun().RecoverError(ctx, current.Code, action)
	}

	if err != nil {
		return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	token := in.Token
	in.Printer, in.Token, in.ErrorCode = t.printer.Name, "", current.ID

	summary := fmt.Sprintf("Answer error %s of %s with %s: %s. The error says: %s (%s).",
		current.ID, t.printer.Name, action, meaningOf(action), clean(answers.text), describeJob(t.status))
	if answers.closeOnly {
		summary += "\n" + closeNote
	}

	waiting, err := c.approve(req, approvalRequest{
		tool: "recover_error", printer: t.printer.Name, args: in, token: token,
		state:   recoverState{Job: c.jobOf(t.printer.Name, t.status), State: t.status.State, Code: current.Code},
		summary: summary,
	})
	if err != nil {
		return nil, out, err
	}

	if waiting != nil {
		out.outcome, out.Error = waiting.output, view

		return waiting.result, out, nil
	}

	if answers.closeOnly {
		out.outcome, err = c.closeError(ctx, t, *current)

		return nil, out, err
	}

	out.outcome, err = c.send(ctx, t, string(action)+" for error "+current.ID,
		func(ctx context.Context) error { return t.client.RecoverError(ctx, current.Code, action) })

	return nil, out, err
}

// errorAnswers is what can be done about the print error a printer reports.
type errorAnswers struct {
	// text says what the error is.
	text    string
	actions []bambu.Action
	// closeOnly reports an error that has nothing to choose but closing it.
	closeOnly bool
	warnings  []string
}

// answersTo returns the answers to the current print error of a printer, and
// fails when they are not known.
func (c *core) answersTo(t target, current bambu.PrintError) (errorAnswers, error) {
	var out errorAnswers

	actions, err := c.errorActions(t.printer, current.Code)

	// Bambu Studio shows an error it lists no buttons for with nothing but the
	// way to close it. During a job that dialog is left to the user.
	out.closeOnly = errors.Is(err, studio.ErrNoErrorActions) && !errors.Is(err, studio.ErrNoSeries) &&
		!t.status.State.MayBeBusy()

	switch {
	case out.closeOnly:
		actions = []bambu.Action{bambu.ActionClear}
	case errors.Is(err, studio.ErrNoSeries):
		return out, fmt.Errorf("%s, so the answers to error %s of %s are not known and nothing was sent; "+
			"read it and answer it on the printer's screen", c.noSeriesTexts(t.printer.Serial), current.ID, t.printer.Name)
	case err != nil:
		return out, fmt.Errorf("the actions that fit error %s of %s are not known, so nothing was sent; "+
			"the printer's screen offers them: %w", current.ID, t.printer.Name, err)
	}

	out.text, _ = c.describer(t.printer)(current.ID)
	if out.text == "" {
		data, source := c.errorData()
		out.text = source + " has no text for this error."

		if _, err := data.ErrorText(current.ID, t.printer.Serial, ""); errors.Is(err, studio.ErrNoSeries) {
			out.text = c.noSeriesTexts(t.printer.Serial) + "."
		}
	}

	if t.status.ResumeOnPrinter {
		// The answers that carry on with the job are not sent from here then.
		actions = slices.DeleteFunc(actions, func(a bambu.Action) bool {
			return slices.Contains([]bambu.Action{
				bambu.ActionResume, bambu.ActionIgnore, bambu.ActionDontRemind,
				bambu.ActionRetry, bambu.ActionRetryWithoutReminder,
			}, a)
		})
		out.warnings = append(out.warnings, "this print can only be continued on the printer itself")
	}

	out.actions = actions

	return out, nil
}

// closeNote tells the user what dismissing an error with nothing to choose does.
const closeNote = "Bambu Studio offers nothing to choose for this error, so its dialog is closed, as Bambu Studio " +
	"does. A printer that still reports the error afterwards is also told to clear it."

// closeError dismisses an error that asks for nothing, and reports what the
// printer shows afterwards.
func (c *core) closeError(ctx context.Context, t target, current bambu.PrintError) (outcome, error) {
	gone := func(s bambu.Status) bool { return s.PrintError == nil || s.PrintError.Code != current.Code }
	done := func(how string) outcome {
		return outcome{Printer: t.printer.Name, Accepted: true, Message: fmt.Sprintf(
			"%s no longer reports error %s%s.", t.printer.Name, current.ID, how)}
	}

	if _, err := c.send(ctx, t, "close the dialog of error "+current.ID, func(ctx context.Context) error {
		return t.client.CloseErrorDialog(ctx, current.Code)
	}); err != nil {
		return outcome{}, err
	}

	if c.awaitStatus(ctx, t.client, readBack, gone) {
		return done(""), nil
	}

	_, err := c.send(ctx, t, "clear error "+current.ID, func(ctx context.Context) error {
		return t.client.RecoverError(ctx, current.Code, bambu.ActionClear)
	})

	// The library sends nothing for an error that is no longer reported.
	if errors.Is(err, bambu.ErrState) && gone(t.client.Status()) {
		return done(""), nil
	}

	// The status tells what happened, whatever became of the reply.
	if c.awaitStatus(ctx, t.client, readBack, gone) {
		return done(" after clean_print_error; closing its dialog alone did not do that"), nil
	}

	still := fmt.Errorf("%s still reports error %s after its dialog was closed and it was told to clear it; "+
		"close it on the printer's screen", t.printer.Name, current.ID)
	if err != nil {
		return outcome{}, fmt.Errorf("%w: %w", still, err)
	}

	return outcome{}, still
}
