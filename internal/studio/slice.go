package studio

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const (
	maxCopies    = 200
	maxFilaments = 16
)

// Input is one model file.
type Input struct {
	Path     string
	Filament int // 1-based index into Request.Filaments; 0 means the first. Not for 3MF.
}

// Filament is one filament of a print.
type Filament struct {
	Preset string // anything Library.Filament accepts; empty for the default
	Color  string // "RRGGBB", with or without "#" or an alpha value
}

// Request describes what to slice and how.
type Request struct {
	// Inputs are STL, STEP or OBJ models, or exactly one 3MF.
	Inputs  []Input
	Printer string  // model ("Bambu Lab P2S") or machine preset name
	Nozzle  float64 // mm; 0 means 0.4
	Process string  // preset name or layer height; empty for the default
	// Filaments in project order. For a 3MF project give none, to keep its
	// materials and colors, or one for each of its filaments.
	Filaments []Filament
	// PlateType, such as "Textured PEI Plate", applies to every plate. Empty
	// keeps what a project sets, plate by plate, else the printer's default.
	PlateType string
	Settings  map[string]any // process and filament settings to change
	Copies    int            // how often everything is printed; 0 means once
	Scale     float64        // 0 means unchanged
	RotateX   float64        // degrees
	RotateY   float64
	RotateZ   float64
	// Arrange places the objects anew (true) or keeps them (false). Nil lets
	// Studio keep the layout of a project and arrange everything else.
	Arrange *bool
	Orient  bool // let Studio choose which side faces down
	Plate   int  // the plate of a project to slice; 0 means all
	// Output is the .gcode.3mf to write. Empty names it after the first input,
	// next to it. A name that is taken gets a number: nothing is replaced.
	Output string
	// Allow, when set, is asked about the file that is to be written before
	// anything is sliced.
	Allow func(output string) error
}

// Result is a sliced file.
type Result struct {
	Path            string
	PrinterModel    string
	MachinePreset   string
	ProcessPreset   string
	FilamentPresets []string
	PlateType       string        // empty when the plates differ; Plates and Notes say how
	PrintTime       time.Duration // all sliced plates
	FilamentGrams   float64
	Filaments       []threemf.FilamentUse // per filament, summed over the plates
	Plates          []threemf.Plate
	Settings        map[string]string // the changed settings as Studio used them
	Warnings        []string
	Notes           []string
}

// job is a validated request with everything resolved.
type job struct {
	req       Request
	inputs    []string
	project   *threemf.Project // of a 3MF input
	copies    int
	plate     int
	output    string
	machine   *entry
	model     string
	process   string
	filaments []string
	plateType string // of the plates that are not in ownPlateTypes
	// ownPlateTypes are the plates of a project, by number, that keep a type of
	// their own.
	ownPlateTypes map[int]string
	configs       []config // machine, process, filaments
	expected      []expectation
	notes         []string
}

// Slice slices the request into a .gcode.3mf. Nothing is written to the output
// unless Studio succeeded and the result shows what was asked for.
func (s *Studio) Slice(ctx context.Context, req Request) (res *Result, err error) {
	j, err := s.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if req.Allow != nil {
		if err := req.Allow(j.output); err != nil {
			return nil, err
		}
	}
	work, err := os.MkdirTemp("", "bambu-slice-*")
	if err != nil {
		return nil, fmt.Errorf("studio: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	sliced, err := s.run(ctx, j, work)
	if err != nil {
		return nil, err
	}
	res, err = j.result(ctx, sliced)
	if err != nil {
		return nil, err
	}
	// Orienting damages the file (see threemf.CopyRepaired). Studio gives every
	// object the process configuration it was loaded with, which is
	// j.configs[1].
	var dumped []string
	if j.req.Orient {
		for key := range j.configs[1].data {
			if key != "name" && key != "extruder" {
				dumped = append(dumped, key)
			}
		}
	}
	fixed := filepath.Join(filepath.Dir(sliced), "repaired.gcode.3mf")
	repaired, err := threemf.CopyRepaired(sliced, fixed, dumped)
	if err != nil {
		return nil, fmt.Errorf("studio: %w", err)
	}
	if repaired {
		sliced = fixed
	}
	if res.Path, err = place(sliced, j.output); err != nil {
		return nil, err
	}
	return res, nil
}

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidRequest}, args...)...)
}

func (s *Studio) prepare(ctx context.Context, req Request) (*job, error) {
	for _, v := range []float64{req.Nozzle, req.Scale, req.RotateX, req.RotateY, req.RotateZ} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, invalidf("numbers must be finite")
		}
	}
	switch {
	case req.Copies < 0 || req.Copies > maxCopies:
		return nil, invalidf("copies must be between 1 and %d", maxCopies)
	case req.Scale < 0:
		return nil, invalidf("scale must be positive")
	case req.Plate < 0:
		return nil, invalidf("plate numbers start at 1")
	case len(req.Filaments) > maxFilaments:
		return nil, invalidf("at most %d filaments", maxFilaments)
	}

	j := &job{req: req, copies: max(req.Copies, 1), plate: req.Plate}
	if err := j.openInputs(ctx); err != nil {
		return nil, err
	}
	if err := j.chooseOutput(); err != nil {
		return nil, err
	}
	lib, err := s.Library()
	if err != nil {
		return nil, err
	}
	if j.machine, err = lib.machine(req.Printer, req.Nozzle); err != nil {
		return nil, err
	}
	j.model = lib.text(j.machine, "printer_model")
	// The default name is that of the first input, next to it, with the printer.
	if j.output == "" {
		base := filepath.Base(j.inputs[0])
		base = strings.TrimSuffix(strings.TrimSuffix(base, filepath.Ext(base)), ".gcode")
		if req.Plate > 0 {
			base += "-plate" + strconv.Itoa(req.Plate)
		}
		printer := strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(j.model, "Bambu Lab ")), " ", "-")
		j.output = filepath.Join(filepath.Dir(j.inputs[0]), base+"-"+printer+".gcode.3mf")
	}
	if j.process, err = lib.Process(j.machine.name, req.Process); err != nil {
		return nil, err
	}
	if err := j.chooseFilaments(lib); err != nil {
		return nil, err
	}
	if err := j.choosePlateType(lib); err != nil {
		return nil, err
	}
	if err := j.buildConfigs(lib); err != nil {
		return nil, err
	}
	return j, nil
}

func isSTEP(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".step" || ext == ".stp"
}

// openInputs reads the input files and settles which plates are sliced.
func (j *job) openInputs(ctx context.Context) error {
	if len(j.req.Inputs) == 0 {
		return invalidf("no input files")
	}
	for _, in := range j.req.Inputs {
		// The command line changes its working directory.
		path, err := filepath.Abs(in.Path)
		if err != nil {
			return fmt.Errorf("studio: %w", err)
		}
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("studio: input: %w", err)
		}
		ext := strings.ToLower(filepath.Ext(path))
		if info.IsDir() || !slices.Contains([]string{".stl", ".3mf", ".step", ".stp", ".obj"}, ext) {
			return invalidf("%q is not an STL, 3MF, STEP or OBJ file", path)
		}
		if ext == ".3mf" {
			if len(j.req.Inputs) > 1 {
				return invalidf("a 3MF cannot be sliced together with other files, as it has a layout of its own")
			}
			if in.Filament != 0 {
				return invalidf("the objects of a 3MF already have their filaments, so none can be set for the file")
			}
			if j.project, err = threemf.OpenContext(ctx, path); err != nil {
				return err
			}
			if j.req.Orient && len(j.project.ObjectSettings) > 0 {
				names := make([]string, len(j.project.ObjectSettings))
				for i, name := range j.project.ObjectSettings {
					names[i] = quoteWords(name)
				}
				return invalidf("Studio replaces every object's settings when it orients, and this project's objects have their own (%s); slice without Orient",
					strings.Join(names, ", "))
			}
		}
		if in.Filament < 0 || in.Filament > max(len(j.req.Filaments), 1) {
			return invalidf("%q is to be printed with filament %d, but that many filaments were not given", path, in.Filament)
		}
		j.inputs = append(j.inputs, path)
	}

	if !j.bambuProject() {
		if j.plate > 1 {
			return invalidf("only Bambu Studio projects have several plates")
		}
		j.plate = 0
		return nil
	}
	plates := len(j.project.Plates)
	if j.plate > 0 {
		if _, ok := j.project.Plate(j.plate); !ok {
			return invalidf("the project has no plate %d", j.plate)
		}
	}
	if j.copies > 1 && j.plate == 0 {
		if plates > 1 {
			return invalidf("copies are made of one plate at a time: say which of the %d plates", plates)
		}
		j.plate = 1
	}
	return nil
}

func (j *job) bambuProject() bool { return j.project != nil && j.project.BambuProject }

func (j *job) chooseOutput() error {
	if j.req.Output == "" {
		return nil
	}
	out, err := filepath.Abs(j.req.Output)
	if err != nil {
		return fmt.Errorf("studio: %w", err)
	}
	if !strings.HasSuffix(strings.ToLower(out), ".gcode.3mf") {
		return invalidf(`give the output a name that ends in ".gcode.3mf"`)
	}
	j.output = out
	return nil
}

func (j *job) chooseFilaments(lib *Library) error {
	// Whoever saved the project, Studio's command line keeps which object uses
	// which of its filaments only when it is given that many; with fewer, it
	// prints the rest with the first without saying so.
	var own []threemf.Filament
	if j.project != nil {
		own = j.project.Filaments
	}
	if len(own) > 0 && len(j.req.Filaments) > 0 && len(j.req.Filaments) != len(own) {
		return invalidf("the project has %d filaments; give %d or none", len(own), len(own))
	}
	if len(own) > 0 && len(j.req.Filaments) == 0 {
		for _, f := range own {
			name, err := similarFilament(lib, j.machine.name, f)
			if err != nil {
				return err
			}
			j.filaments = append(j.filaments, name)
		}
		return nil
	}
	wanted := j.req.Filaments
	if len(wanted) == 0 {
		wanted = []Filament{{}}
	}
	for _, f := range wanted {
		name, err := lib.Filament(j.machine.name, f.Preset)
		if err != nil {
			return err
		}
		j.filaments = append(j.filaments, name)
	}
	return nil
}

// similarFilament returns the preset of machine that stands closest to a
// filament of a project.
func similarFilament(lib *Library, machine string, f threemf.Filament) (string, error) {
	family, _, _ := strings.Cut(f.PresetName, " @")
	var wanted []string
	for _, w := range []string{f.PresetName, family, f.FilamentID, "Generic " + f.Type, f.Type} {
		if strings.TrimSpace(w) != "" && w != "Generic " {
			wanted = append(wanted, w)
		}
	}
	for _, w := range wanted {
		name, err := lib.Filament(machine, w)
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, ErrPresetNotFound) && !errors.Is(err, ErrIncompatible) {
			return "", err
		}
	}
	return "", fmt.Errorf("%w: no filament like %q for %q", ErrPresetNotFound, f.PresetName, machine)
}

func (j *job) choosePlateType(lib *Library) error {
	description := lib.models[j.model]
	var unsupported []string
	if v, ok := description["not_support_bed_type"].(string); ok {
		for name := range strings.SplitSeq(v, ";") {
			unsupported = append(unsupported, strings.TrimSpace(name))
		}
	}
	fits := func(name string) bool {
		return threemf.PlateSetting(name) != "" && !slices.Contains(unsupported, name)
	}
	if want := j.req.PlateType; want != "" {
		var names []string
		found := ""
		for _, t := range threemf.PlateTypes {
			names = append(names, t.Name)
			if strings.EqualFold(t.Name, want) || t.Key == want {
				found = t.Name
			}
		}
		// An unknown name would silently be sliced for the Cool Plate.
		if found == "" {
			return invalidf("unknown plate type %q; the types are %s", want, strings.Join(names, ", "))
		}
		want = found
		if !fits(want) {
			return fmt.Errorf("%w: the %s cannot be used with the %s", ErrIncompatible, want, j.model)
		}
		j.plateType = want
		return nil
	}
	fallback, _ := description["default_bed_type"].(string)
	if !fits(fallback) {
		fallback = "Textured PEI Plate"
	}
	j.plateType = fallback
	if j.project == nil {
		return nil
	}
	// A project may give a plate type by its key.
	if own := threemf.PlateName(j.project.BedType); fits(own) {
		j.plateType = own
	}
	j.ownPlateTypes = map[int]string{}
	for _, pl := range j.project.Plates {
		own := threemf.PlateName(pl.OwnBedType)
		switch {
		case own == "":
		case fits(own):
			j.ownPlateTypes[pl.Index] = own
		case j.plate == 0 || j.plate == pl.Index:
			// Only the names Studio knows are written as words of this package.
			named := own
			if threemf.PlateSetting(own) == "" {
				named = quoteWords(own)
			}
			j.notes = append(j.notes, fmt.Sprintf("Plate %d is set to the %s, but the %s cannot use that one, so the %s was assumed.",
				pl.Index, named, j.model, j.plateType))
		}
	}
	return nil
}

// bedType returns the plate type that the plate with this number is sliced for.
func (j *job) bedType(plate int) string { return cmp.Or(j.ownPlateTypes[plate], j.plateType) }

var colorPattern = regexp.MustCompile(`^#?([0-9A-Fa-f]{6})([0-9A-Fa-f]{2})?$`)

// palette colors the filaments that no color is known for. These are the
// Okabe-Ito colors, which color blind eyes tell apart too.
var palette = []string{"#E69F00", "#56B4E9", "#009E73", "#F0E442", "#0072B2", "#D55E00", "#CC79A7", "#000000"}

type config struct {
	name string // file name
	data map[string]any
}

// configFor returns a preset as a file for the command line needs it: complete
// in itself, and labelled as a system or a user preset.
func configFor(lib *Library, kind Kind, name string) (map[string]any, error) {
	e, err := lib.get(kind, name)
	if err != nil {
		return nil, err
	}
	out, err := lib.flatten(e)
	if err != nil {
		return nil, err
	}
	base, err := lib.base(e)
	if err != nil {
		return nil, err
	}
	out["type"] = string(kind)
	out["from"] = "system"
	if e.user && base != e {
		// "User" makes the command line judge compatibility by the parent.
		out["from"], out["inherits"] = "User", base.name
	}
	return out, nil
}

func (j *job) buildConfigs(lib *Library) error {
	machine, err := configFor(lib, KindMachine, j.machine.name)
	if err != nil {
		return err
	}
	base, err := lib.base(j.machine)
	if err != nil {
		return err
	}
	// compatible_printers of the other presets name the shipped machine preset.
	machine["name"], machine["printer_settings_id"] = base.name, base.name
	machine["from"] = "system"
	delete(machine, "inherits")
	// Without the nozzle count per extruder, a project made for a one-nozzle
	// printer fails on a two-nozzle one with "No valid nozzle found".
	if counts := stringList(machine["extruder_max_nozzle_count"]); len(counts) > 0 && machine["extruder_nozzle_stats"] == nil {
		stats := make([]any, len(counts))
		for i, n := range counts {
			stats[i] = "Standard#" + n
		}
		machine["extruder_nozzle_stats"] = stats
	}

	process, err := configFor(lib, KindProcess, j.process)
	if err != nil {
		return err
	}
	process["print_settings_id"] = j.process
	process["curr_bed_type"] = j.plateType
	// A user preset can name post-processing scripts. None are run, and Studio's
	// command line refuses settings that name one.
	if slices.ContainsFunc(stringList(process["post_process"]), func(s string) bool { return s != "" }) {
		j.notes = append(j.notes, fmt.Sprintf("No script runs from here: the post-processing scripts that the process preset %q names were removed.", j.process))
	}
	process["post_process"] = []any{}

	var filaments []map[string]any
	for i, name := range j.filaments {
		f, err := configFor(lib, KindFilament, name)
		if err != nil {
			return err
		}
		// Every filament needs a color: Studio works out from them how much
		// to flush at a change, and fails on several filaments that have none.
		color := palette[i%len(palette)]
		if i < len(j.req.Filaments) && j.req.Filaments[i].Color != "" {
			m := colorPattern.FindStringSubmatch(j.req.Filaments[i].Color)
			if m == nil {
				return invalidf("color %q is not #RRGGBB", j.req.Filaments[i].Color)
			}
			color = "#" + strings.ToUpper(m[1])
		} else if j.project != nil && i < len(j.project.Filaments) {
			if m := colorPattern.FindStringSubmatch(j.project.Filaments[i].Color); m != nil {
				color = "#" + strings.ToUpper(m[1])
			}
		}
		f["filament_settings_id"] = []any{name}
		f["filament_colour"] = []any{color}
		filaments = append(filaments, f)
	}
	if j.expected, err = applyOverrides(lib, j.req.Settings, process, filaments); err != nil {
		return err
	}
	j.configs = []config{{"machine.json", machine}, {"process.json", process}}
	for i, f := range filaments {
		j.configs = append(j.configs, config{fmt.Sprintf("filament_%d.json", i+1), f})
	}
	return nil
}
