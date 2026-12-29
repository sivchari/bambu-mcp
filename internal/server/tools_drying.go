package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/studio"
)

// unknownFilament is the filament Bambu Studio assumes for a spool it does not
// know: Bambu PLA Basic, which softens first.
const unknownFilament = "GFA00"

// supportTypes are the filaments whose drying Bambu Studio names by their
// purpose instead of their material.
var supportTypes = map[string]string{
	"GFS02": "Support for PLA",
	"GFS03": "Support for PA/PET",
	"GFS05": "Support for PLA/PETG",
	"GFS06": "Support for ABS",
}

type dryingInput struct {
	Printer     string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Action      string `json:"action" jsonschema:"start or stop drying"`
	AMSID       int    `json:"ams_id" jsonschema:"the AMS unit, as printer_status reports it"`
	Filament    string `json:"filament,omitempty" jsonschema:"material such as PETG or a Bambu Studio filament preset; omit when the spools in the unit are all of one material"`
	Celsius     int    `json:"celsius,omitempty" jsonschema:"omit for the filament preset's"`
	Hours       int    `json:"hours,omitempty" jsonschema:"1 to 72; omit for the filament preset's"`
	RotateSpool bool   `json:"rotate_spool,omitempty" jsonschema:"turn the spool while drying; its filament must be unloaded"`
	Token       string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

func (c *core) addDryingTool() {
	addTool(c, toolSpec{
		name: "dry_filament", title: "Dry filament in the AMS", effect: destroys,
		description: "Start or stop drying the spools in an AMS unit that has a dryer (AMS 2 Pro, AMS HT). " +
			"The temperature is kept below what the loaded filaments take. Needs the user's confirmation.",
		enums: map[string][]string{"action": {"start", "stop"}},
	}, c.dryFilament)
}

// dryingPlan is a drying that has passed every check.
type dryingPlan struct {
	request bambu.DryingRequest
	// spools describes what is in the unit.
	spools   []string
	warnings []string
}

type dryingState struct {
	Job    jobState
	Unit   int
	State  bambu.DryingState
	Spools []string
	// Request is what was worked out from the presets and shown to the user.
	Request bambu.DryingRequest
}

func (c *core) dryFilament(
	ctx context.Context, req *mcp.CallToolRequest, in dryingInput,
) (*mcp.CallToolResult, outcome, error) {
	var out outcome

	t, err := c.commandTarget(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	unit, ok := t.status.Unit(in.AMSID)

	switch {
	case !ok:
		return nil, out, fmt.Errorf("%s reports no AMS unit with ams_id %d", t.printer.Name, in.AMSID)
	case !unit.CanDry():
		return nil, out, fmt.Errorf("%s of %s (%s) cannot be told to dry: it has no dryer, or the printer or its firmware "+
			"does not offer it", unitName(in.AMSID), t.printer.Name, unit.Type)
	}

	var (
		plan    dryingPlan
		summary string
		command func(context.Context) error
	)

	name := fmt.Sprintf("%s of %s (%s)", unitName(unit.ID), t.printer.Name, unit.Type)

	switch in.Action {
	case "stop":
		if !unit.Drying.Running() && (unit.Drying.MinutesLeft == nil || *unit.Drying.MinutesLeft == 0) {
			return nil, out, fmt.Errorf("%s is not drying", name)
		}

		summary = fmt.Sprintf("Stop drying in %s.", name)
		command = func(ctx context.Context) error { return t.client.StopDrying(ctx, unit.ID) }
	case "start":
		if plan, err = c.planDrying(ctx, t, unit, in); err != nil {
			return nil, out, err
		}

		// Before asking, so that no confirmation is wasted.
		if err := t.client.DryRun().StartDrying(ctx, unit.ID, plan.request); err != nil {
			return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
		}

		summary = plan.summary(name, t.status)
		command = func(ctx context.Context) error { return t.client.StartDrying(ctx, unit.ID, plan.request) }
	default:
		return nil, out, fmt.Errorf("action must be start or stop, not %q", clean(in.Action))
	}

	token := in.Token
	in.Printer, in.Token = t.printer.Name, ""

	waiting, err := c.approve(req, approvalRequest{
		tool: "dry_filament", printer: t.printer.Name, args: in, summary: summary, token: token,
		state: dryingState{
			Job: c.jobOf(t.printer.Name, t.status), Unit: unit.ID, State: unit.Drying.State,
			Spools: plan.spools, Request: plan.request,
		},
	})
	if err != nil {
		return nil, out, err
	}

	if waiting != nil {
		out = waiting.output
		out.Warnings = plan.warnings

		return waiting.result, out, nil
	}

	out, err = c.send(ctx, t, in.Action+" drying", command)
	out.Warnings = plan.warnings

	return nil, out, err
}

// summary says what starting the drying of the unit called name does.
func (p dryingPlan) summary(name string, s bambu.Status) string {
	r := p.request
	out := fmt.Sprintf("Dry %s at %d degrees Celsius for %d hours with the settings for %s. The dryer heats; %s.",
		name, r.Temperature, r.Hours, materialText(r.Filament), describeJob(s))

	if len(p.spools) > 0 {
		out += " In the unit: " + strings.Join(p.spools, ", ") + "."
	}

	if r.RotateSpool {
		out += " The spool is turned while drying."
	}

	if len(p.warnings) > 0 {
		out += " Warning: " + strings.Join(p.warnings, "; ") + "."
	}

	return out
}

// dryers are the columns of the filament presets for the kinds of AMS.
var dryers = map[bambu.AMSType]studio.Dryer{
	bambu.AMS2Pro:  studio.DryerAMS2Pro,
	bambu.AMSHT:    studio.DryerAMSHT,
	bambu.AMSRackA: studio.DryerRackA,
	bambu.AMSRackB: studio.DryerRackB,
}

// planDrying checks that the unit can start and works out the settings, never
// above what a filament in the unit takes.
func (c *core) planDrying(
	ctx context.Context, t target, unit bambu.AMS, in dryingInput,
) (dryingPlan, error) {
	var plan dryingPlan

	d := unit.Drying
	name := unitName(unit.ID)

	switch {
	case len(d.CannotDry) > 0:
		reasons := make([]string, len(d.CannotDry))
		for i, r := range d.CannotDry {
			reasons[i] = r.String()
		}

		return plan, fmt.Errorf("%s says it cannot start drying %s now: %s", t.printer.Name, name, strings.Join(reasons, "; "))
	case d.Running():
		return plan, fmt.Errorf("%s of %s is already drying; stop it first", name, t.printer.Name)
	}

	// Drying heats, which needs the printer to say what it is doing. That is
	// refused before what the request lacks, so the request is not filled in yet.
	if err := t.client.DryRun().StartDrying(ctx, unit.ID, bambu.DryingRequest{}); errors.Is(err, bambu.ErrState) {
		return plan, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	loaded := slices.DeleteFunc(slices.Clone(unit.Trays), func(tr bambu.Tray) bool { return !tr.Loaded && !tr.Present })

	for _, tr := range loaded {
		plan.spools = append(plan.spools, tr.Slot.String()+" "+cmp.Or(materialText(tr.Type), "unknown material"))

		if in.RotateSpool && tr.InUse {
			return plan, fmt.Errorf("the filament of %s is loaded in a nozzle; unload it before turning the spool", tr.Slot)
		}
	}

	choice, err := c.dryingFilament(t, unit, loaded, in)
	if err != nil {
		return plan, err
	}

	plan.warnings = choice.warnings
	plan.request = bambu.DryingRequest{
		Filament: choice.material, Temperature: in.Celsius, Hours: in.Hours,
		CoolingTemperature: choice.preset.Softening, RotateSpool: in.RotateSpool,
	}

	if err := plan.settle(t, choice, d); err != nil {
		return plan, err
	}

	return plan, nil
}

// heatLimit is the highest temperature a filament in the unit takes.
type heatLimit struct {
	celsius int
	// of says whose limit it is.
	of string
}

func (l *heatLimit) lower(celsius int, of string) {
	if celsius > 0 && (l.celsius == 0 || celsius < l.celsius) {
		l.celsius, l.of = celsius, of
	}
}

// dryingChoice is the filament a drying is set up for and what limits it.
type dryingChoice struct {
	material string
	preset   studio.DryingPreset
	limit    heatLimit
	warnings []string
}

// dryingFilament chooses the filament to dry for and finds the lowest heat
// limit of what is in the unit.
func (c *core) dryingFilament(t target, unit bambu.AMS, loaded []bambu.Tray, in dryingInput) (dryingChoice, error) {
	var choice dryingChoice

	wanted := strings.TrimSpace(in.Filament)
	if wanted == "" {
		// Without one, the spools say it when they are all of one material.
		var types []string

		for _, tr := range loaded {
			if tr.Type != "" && !slices.Contains(types, tr.Type) {
				types = append(types, tr.Type)
			}
		}

		switch len(types) {
		case 0:
			return choice, errors.New("say the filament: no spool in the unit tells the printer what it is")
		case 1:
			wanted = types[0]
		default:
			for i, t := range types {
				types[i] = materialText(t)
			}

			return choice, fmt.Errorf("the unit holds %s; say with filament which one to dry for",
				strings.Join(types, " and "))
		}
	}

	// The spool of that material, when the unit holds one.
	id := ""

	for _, tr := range loaded {
		if strings.EqualFold(tr.Type, wanted) {
			choice.material, id = tr.Type, tr.FilamentID

			break
		}
	}

	library, machine, err := c.filamentPresets(t, unit.Extruder)
	if err != nil {
		if choice.material == "" {
			choice.material = wanted
		}

		choice.warnings = append(choice.warnings, "without Bambu Studio's presets the heat limit of the filament is not "+
			"checked, and a spool deforms above it")
		c.log.Debug("drying without presets", "error", err)

		return choice, nil
	}

	if id == "" {
		preset, err := library.Filament(machine, wanted)
		if err != nil {
			return choice, fmt.Errorf("no filament %s among Bambu Studio's presets (list_presets shows them)", quoted(wanted))
		}

		settings, err := library.FilamentSettings(preset)
		if err != nil {
			return choice, fmt.Errorf("reading the preset: %w", err)
		}

		id = settings.FilamentID
		if choice.material == "" {
			choice.material = settings.Type
		}
	}

	for prefix, support := range supportTypes {
		if strings.HasPrefix(id, prefix) {
			choice.material = support
		}
	}

	dryer, busy := dryers[unit.Type], t.status.State.MayBeBusy()

	// limitOf applies what one filament takes; while the printer prints it may
	// be fed from the unit, so the softening point counts too.
	limitOf := func(p studio.DryingPreset, of string) {
		choice.limit.lower(p.HeatDistortion, of)

		if busy {
			choice.limit.lower(p.Softening, of+" while printing")
			choice.limit.lower(p.PrintingTemperature, of+" while printing")
		}
	}

	var known bool

	if choice.preset, known = library.Drying(id, dryer); known {
		limitOf(choice.preset, materialText(choice.material))
	} else {
		choice.warnings = append(choice.warnings, "Bambu Studio has no drying values for "+materialText(choice.material))
	}

	for _, tr := range loaded {
		slot := tr.Slot.String()
		spool, ok := library.Drying(tr.FilamentID, dryer)

		of := materialText(tr.Type) + " in " + slot
		if !ok {
			spool, ok = library.Drying(unknownFilament, dryer)
			of = "the unknown filament in " + slot + ", taken for PLA"
		}

		if ok {
			limitOf(spool, of)
		}
	}

	return choice, nil
}

// settle fills in the temperature and hours the call left out and refuses those
// that are out of bounds.
func (p *dryingPlan) settle(t target, choice dryingChoice, d *bambu.Drying) error {
	r := &p.request
	preset, limit := choice.preset, choice.limit

	temperature, hours := preset.Temperature, preset.Hours
	if t.status.State.MayBeBusy() {
		temperature, hours = preset.PrintingTemperature, preset.PrintingHours
	}

	if limit.celsius > 0 && limit.celsius < d.MinTemperature {
		return fmt.Errorf("this unit dries at %d degrees at least, but %s takes only %d: take that spool out first",
			d.MinTemperature, limit.of, limit.celsius)
	}

	if r.Hours == 0 {
		r.Hours = hours
	}

	if r.Temperature == 0 && temperature > 0 {
		r.Temperature = min(temperature, d.MaxTemperature)

		if temperature < d.MinTemperature {
			// Going above a preset is only safe when it is known what the
			// filament takes.
			if limit.celsius == 0 {
				return fmt.Errorf("the preset dries at %d degrees and this unit at %d at least; say celsius "+
					"if the filament takes it", temperature, d.MinTemperature)
			}

			r.Temperature = d.MinTemperature
			p.warnings = append(p.warnings, fmt.Sprintf("the temperature is raised from the preset's %d to %d degrees, "+
				"the lowest of this unit", temperature, d.MinTemperature))
		}

		if limit.celsius > 0 && r.Temperature > limit.celsius {
			r.Temperature = limit.celsius
			p.warnings = append(p.warnings, fmt.Sprintf("the temperature is lowered to %d degrees because of %s", limit.celsius, limit.of))
		}
	}

	switch {
	case r.Temperature == 0 || r.Hours == 0:
		return errors.New("say celsius and hours: there are no preset values for this filament")
	case r.Temperature < d.MinTemperature || r.Temperature > d.MaxTemperature:
		return fmt.Errorf("this unit dries at %d to %d degrees", d.MinTemperature, d.MaxTemperature)
	case limit.celsius > 0 && r.Temperature > limit.celsius:
		return fmt.Errorf("%d degrees is too hot for %s, which takes %d", r.Temperature, limit.of, limit.celsius)
	case r.Hours < bambu.MinDryingHours || r.Hours > bambu.MaxDryingHours:
		return fmt.Errorf("hours go from %d to %d", bambu.MinDryingHours, bambu.MaxDryingHours)
	}

	return nil
}
