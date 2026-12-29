package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	appconfig "github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const (
	slicedName = "sliced.gcode.3mf"
	// waitDelay bounds the wait for the output of a killed program's children.
	waitDelay = 5 * time.Second
	logTail   = 64 << 10
	// maxDetail is how many of the lines Studio prints go with a failure.
	maxDetail = 6
)

// tail keeps the end of a program's output.
type tail struct{ data []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if len(t.data) > 2*logTail {
		t.data = append(t.data[:0], t.data[len(t.data)-logTail:]...)
	}
	return len(p), nil
}

// models returns the files to hand to Studio.
func (s *Studio) models(j *job, work string) ([]string, error) {
	out := append([]string(nil), j.inputs...)
	if j.project != nil {
		// Studio gets a copy without the scripts that a project names: none may
		// run here, and the settings given on the side do not override them, so
		// Studio would refuse the project.
		copied := filepath.Join(work, "unscripted.3mf")
		removed, err := threemf.CopyWithoutScripts(out[0], copied)
		if err != nil {
			return nil, err
		}
		if removed {
			out[0] = copied
			j.notes = append(j.notes, "No script runs from here: the post-processing scripts that the project names were removed from the sliced copy.")
		}
		// A plate type that the project sets for a plate wins over the settings,
		// so only the plates that must not keep theirs are rewritten.
		replaced := map[int]string{}
		for _, pl := range j.project.Plates {
			if pl.OwnBedType != "" && pl.OwnBedType != j.bedType(pl.Index) {
				replaced[pl.Index] = j.bedType(pl.Index)
			}
		}
		if len(replaced) > 0 {
			copied := filepath.Join(work, "project.3mf")
			if err := threemf.CopyWithPlateBedTypes(out[0], copied, replaced); err != nil {
				return nil, err
			}
			out[0] = copied
		}
	}
	return out, nil
}

// arguments builds the command line, without the program.
func (j *job) arguments(work string, configs, models []string) []string {
	arrange := "2"
	switch {
	case j.req.Arrange != nil && *j.req.Arrange:
		arrange = "1"
	case j.req.Arrange != nil:
		arrange = "0"
	case j.bambuProject() && j.project.PrinterModel != "" && j.project.PrinterModel != j.model:
		// Where the project has its objects is meant for another bed.
		arrange = "1"
		j.notes = append(j.notes, fmt.Sprintf("This project was set up on a %s, so the places of its objects were not kept: they were laid out afresh for the %s.",
			quoteWords(j.project.PrinterModel), j.model))
	}
	orient := "0"
	if j.req.Orient {
		orient = "1"
	}
	args := []string{
		"--datadir", filepath.Join(work, "data"),
		"--load-settings", configs[0] + ";" + configs[1],
		"--load-filaments", strings.Join(configs[2:], ";"),
		"--arrange", arrange,
		"--orient", orient,
		"--ensure-on-bed",
	}
	if arrange == "1" {
		args = append(args, "--avoid-extrusion-cali-region")
		if j.plate == 0 {
			for _, own := range j.ownPlateTypes {
				if own != j.plateType {
					j.notes = append(j.notes, "Objects are laid out afresh, while a plate type that the project sets stays with the plate's number, not with its objects: check which object is on which plate type.")
					break
				}
			}
		}
	}
	var ids []string
	assigned := false
	for _, in := range j.req.Inputs {
		n := max(in.Filament, 1)
		assigned = assigned || n > 1
		ids = append(ids, strconv.Itoa(n))
	}
	if assigned {
		args = append(args, "--load-filament-ids", strings.Join(ids, ","))
	}
	number := func(flag string, v, unchanged float64) {
		if v != unchanged {
			args = append(args, flag, strconv.FormatFloat(v, 'f', -1, 64))
		}
	}
	number("--rotate-x", j.req.RotateX, 0)
	number("--rotate-y", j.req.RotateY, 0)
	number("--rotate", j.req.RotateZ, 0)
	if j.req.Scale != 0 {
		number("--scale", j.req.Scale, 1)
	}
	// Studio copies differently by the kind of input and refuses the others.
	if j.copies > 1 {
		switch {
		case j.bambuProject():
			args = append(args, "--repetitions", strconv.Itoa(j.copies))
		case j.project != nil:
			for range j.copies - 1 {
				models = append(models, models[0])
			}
		default:
			counts := make([]string, len(models))
			for i := range counts {
				counts[i] = strconv.Itoa(j.copies)
			}
			args = append(args, "--clone-objects", strings.Join(counts, ","))
		}
	}
	args = append(args, "--slice", strconv.Itoa(j.plate), "--outputdir", work, "--export-3mf", slicedName)
	return append(args, models...)
}

// run slices in work and returns the path of the sliced file there.
func (s *Studio) run(ctx context.Context, j *job, work string) (string, error) {
	configs := make([]string, len(j.configs))
	for i, c := range j.configs {
		data, err := json.MarshalIndent(c.data, "", " ")
		if err != nil {
			return "", fmt.Errorf("studio: %w", err)
		}
		configs[i] = filepath.Join(work, c.name)
		if err := os.WriteFile(configs[i], data, 0o600); err != nil {
			return "", fmt.Errorf("studio: %w", err)
		}
	}
	models, err := s.models(j, work)
	if err != nil {
		return "", err
	}
	var output tail
	cmd := exec.CommandContext(ctx, s.install.Executable, j.arguments(work, configs, models)...)
	cmd.Dir = work
	cmd.Env = appconfig.EnvironWithoutCodes()
	cmd.Stdout, cmd.Stderr = &output, &output
	cmd.WaitDelay = waitDelay
	runErr := cmd.Run()
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("studio: slicing was interrupted: %w", err)
	}

	var result struct {
		ReturnCode  int    `json:"return_code"`
		ErrorString string `json:"error_string"`
	}
	data, err := os.ReadFile(filepath.Join(work, "result.json"))
	reported := err == nil && json.Unmarshal(data, &result) == nil

	sliced := filepath.Join(work, slicedName)
	_, statErr := os.Stat(sliced)
	if runErr == nil && result.ReturnCode == 0 && statErr == nil {
		return sliced, nil
	}
	// Between its log records, which start with "[", Studio prints lines for
	// people. The one that only names the function that gave up says nothing.
	var said []string
	for line := range strings.Lines(string(output.data)) {
		if line = strings.TrimSpace(line); line != "" && line[0] != '[' && !strings.Contains(line, " found error, ") {
			said = append(said, line)
		}
	}
	failure := &SliceError{Code: result.ReturnCode, Message: result.ErrorString, Detail: said[max(0, len(said)-maxDetail):]}
	var exit *exec.ExitError
	switch {
	case runErr != nil && !errors.As(runErr, &exit):
		return "", fmt.Errorf("studio: start Bambu Studio: %w", runErr)
	case exit != nil && crashed(exit.ExitCode()) && !reported:
		failure.Reason = "Bambu Studio crashed (" + exit.String() + ")"
	case exit != nil && !reported:
		if code, ok := codeOfExit(exit.ExitCode()); ok {
			failure.Code = code
		}
	}
	if failure.Reason == "" {
		failure.Reason = exitReasons[failure.Code]
	}
	if failure.Reason == "" {
		if failure.Code == 0 && runErr == nil {
			failure.Reason = "Bambu Studio wrote no sliced file"
			failure.Message = ""
		} else {
			failure.Reason = "Bambu Studio failed"
		}
	}
	if failure.Code == -6 && slices.ContainsFunc(j.inputs, isSTEP) {
		return "", fmt.Errorf("%w: %w", ErrSTEPUnsupported, failure)
	}
	return "", failure
}
