package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"
)

// protections are the settings that keep a print or the printer from harm, so
// weakening one needs the user's confirmation.
var protections = []bambu.Setting{
	bambu.SettingAIMonitoring, bambu.SettingSpaghettiDetection, bambu.SettingPurgePileupDetection,
	bambu.SettingNozzleClumpDetection, bambu.SettingAirPrintingDetection, bambu.SettingExtruderAirPrintingDetection,
	bambu.SettingAMSAirPrintingDetection, bambu.SettingFilamentTangleDetection, bambu.SettingNozzleBlobDetection,
	bambu.SettingFirstLayerInspection, bambu.SettingBuildPlateDetection, bambu.SettingBuildPlateAlignment,
	bambu.SettingForeignObjectDetection, bambu.SettingDisplacementDetection, bambu.SettingIdleHeatingProtection,
	bambu.SettingDoorCheck, bambu.SettingAutoRecovery,
}

// settingNames are the settings configure_printer takes.
var settingNames = append(slices.Clip(protections),
	bambu.SettingFilamentBackup, bambu.SettingPromptSound,
	bambu.SettingCameraRecording, bambu.SettingCameraResolution,
	bambu.SettingAirDuct, bambu.SettingAirDuctFilter, bambu.SettingPurifyAir,
)

// The values a protection takes, weakest first.
var (
	doorStrength  = []string{"off", "notify", "slow_down", "pause"}
	blobStrength  = []string{"off", "auto", "on"}
	levelStrength = []string{"off", "never_halt", "low", "medium", "high"}
)

// weakens reports whether setting a protection from now to value switches it
// off, leaves it only warning or makes it less sensitive, or may do so: now is
// empty when the printer does not report it.
func weakens(s bambu.Setting, value, now string) bool {
	if !slices.Contains(protections, s) {
		return false
	}

	if value == "off" || value == "never_halt" || value == "notify" {
		return true
	}

	order := levelStrength

	switch {
	case s == bambu.SettingDoorCheck:
		order = doorStrength
	case value == "on" || value == "auto":
		order = blobStrength
	}

	before := slices.Index(order, now)
	if before < 0 {
		// Only the strongest value cannot weaken what is not known.
		return value != order[len(order)-1]
	}

	return slices.Index(order, value) < before
}

type configureInput struct {
	Printer string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	Setting string `json:"setting,omitempty" jsonschema:"what to change; omit to list the settings of this printer and the values they take"`
	Value   string `json:"value,omitempty" jsonschema:"one of the values the list shows for the setting"`
	Token   string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

type settingView struct {
	Setting string   `json:"setting"`
	Value   string   `json:"value,omitempty"`
	Choices []string `json:"choices,omitempty" jsonschema:"the values it can be set to; none while it cannot be changed"`
}

type configureOutput struct {
	outcome
	Settings []settingView `json:"settings,omitempty"`
}

func (c *core) addConfigureTool() {
	names := make([]string, len(settingNames))
	for i, s := range settingNames {
		names[i] = string(s)
	}

	addTool(c, toolSpec{
		name: "configure_printer", title: "Printer settings", effect: destroysOnce,
		description: "List or change printer settings, such as failure detectors, recovery and recording. Without setting " +
			"it shows what this printer supports and the current values. Switching a detector or protection off, or " +
			"making it less strict, needs the user's confirmation. Speed, fans, temperatures and the light have their " +
			"own tools.",
		enums: map[string][]string{"setting": names},
	}, c.configure)
}

type settingConfirmation struct {
	Job   jobState
	Value string
}

func (c *core) configure(
	ctx context.Context, req *mcp.CallToolRequest, in configureInput,
) (*mcp.CallToolResult, configureOutput, error) {
	var out configureOutput

	t, err := c.target(ctx, in.Printer)
	if err != nil {
		return nil, out, err
	}

	if in.Setting == "" {
		if in.Value != "" {
			return nil, out, errors.New("say which setting the value is for")
		}

		out.Printer, out.Settings = t.printer.Name, []settingView{}

		for _, name := range slices.Sorted(maps.Keys(t.status.Settings)) {
			state := t.status.Settings[name]
			out.Settings = append(out.Settings, settingView{Setting: string(name), Value: state.Value, Choices: state.Choices})
		}

		out.Message = fmt.Sprintf("%s: nothing was changed.", t.printer.Name)

		return nil, out, nil
	}

	if err := t.readOnly(); err != nil {
		return nil, out, err
	}

	setting, value := bambu.Setting(in.Setting), in.Value

	// Before asking, so that no confirmation is wasted.
	if err := t.client.DryRun().SetSetting(ctx, setting, value); err != nil {
		return nil, out, fmt.Errorf("nothing was sent to %s: %w", t.printer.Name, err)
	}

	state := t.status.Settings[setting]

	if weakens(setting, value, state.Value) || answering(req, in.Token) {
		token := in.Token
		in.Printer, in.Token = t.printer.Name, ""

		waiting, err := c.approve(req, approvalRequest{
			tool: "configure_printer", printer: t.printer.Name, args: in, token: token,
			state: settingConfirmation{Job: c.jobOf(t.printer.Name, t.status), Value: state.Value},
			summary: fmt.Sprintf("Set %s of %s to %s (now %s; %s). This weakens a protection: the printer may go on "+
				"when something is wrong.", setting, t.printer.Name, value, cmp.Or(state.Value, "not reported"),
				describeJob(t.status)),
		})
		if err != nil {
			return nil, out, err
		}

		if waiting != nil {
			out.outcome = waiting.output

			return waiting.result, out, nil
		}
	}

	out.outcome, err = c.send(ctx, t, fmt.Sprintf("set %s to %s", setting, value),
		func(ctx context.Context) error { return t.client.SetSetting(ctx, setting, value) })
	if err != nil {
		return nil, out, err
	}

	// Without a value reported before, there is nothing to compare against.
	if state.Value == "" {
		out.Warnings = append(out.Warnings, fmt.Sprintf("%s does not report %s, so the change could not be checked",
			t.printer.Name, setting))

		return nil, out, nil
	}

	var now string

	shown := c.awaitStatus(ctx, t.client, readBack, func(s bambu.Status) bool {
		now = s.Settings[setting].Value

		return now == value
	})
	if !shown {
		out.Warnings = append(out.Warnings, fmt.Sprintf("%s accepted the command but still reports %s as %s: "+
			"the change is not visible yet. A report can be late, so look again before repeating it.",
			t.printer.Name, setting, quoted(now)))
	}

	out.Settings = []settingView{{Setting: string(setting), Value: now}}

	return nil, out, nil
}
