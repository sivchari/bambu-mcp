package studio

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Kind is the kind of a preset.
type Kind string

// Preset kinds.
const (
	KindMachine  Kind = "machine"
	KindProcess  Kind = "process"
	KindFilament Kind = "filament"
)

var kinds = []Kind{KindMachine, KindProcess, KindFilament}

const defaultNozzle = 0.4

// Preset describes a preset that can be chosen.
type Preset struct {
	Name         string
	Kind         Kind
	User         bool // saved by the user, not shipped with Bambu Studio
	Nozzle       float64
	FilamentType string
	FilamentID   string // Bambu's filament id, which the printer reports for a spool
	LayerHeight  float64
}

// Query selects presets. Zero fields do not filter.
type Query struct {
	Kind    Kind
	Printer string // model ("Bambu Lab P2S", "P2S") or machine preset name
	Nozzle  float64
}

type entry struct {
	name string
	kind Kind
	user bool
	data map[string]any
}

// Library holds Bambu Studio's presets as they were when it was loaded. User
// presets take precedence over shipped ones of the same name.
type Library struct {
	system map[Kind]map[string]*entry
	user   map[Kind]map[string]*entry
	models map[string]map[string]any // printer model descriptions
}

// Library loads the presets.
func (s *Studio) Library() (*Library, error) {
	l := &Library{system: map[Kind]map[string]*entry{}, user: map[Kind]map[string]*entry{}, models: map[string]map[string]any{}}
	for _, k := range kinds {
		l.system[k], l.user[k] = map[string]*entry{}, map[string]*entry{}
	}
	root := s.systemPresets()
	for _, k := range kinds {
		if err := l.load(filepath.Join(root, string(k)), k, false); err != nil {
			return nil, err
		}
	}
	if len(l.system[KindMachine]) == 0 {
		return nil, fmt.Errorf("%w: no presets in %q", ErrPresetNotFound, root)
	}
	if s.install.DataDir == "" {
		return l, nil
	}
	accounts, err := os.ReadDir(filepath.Join(s.install.DataDir, "user"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("studio: user presets: %w", err)
	}
	for _, account := range accounts {
		dir := filepath.Join(s.install.DataDir, "user", account.Name())
		for _, k := range kinds {
			if err := l.load(filepath.Join(dir, string(k)), k, true); err != nil {
				return nil, err
			}
		}
	}
	return l, nil
}

// systemPresets returns the newer of the preset sets in the data folder, which
// Bambu Studio updates on its own, and the one shipped with the program.
func (s *Studio) systemPresets() string {
	downloaded := filepath.Join(s.install.DataDir, "system")
	shipped := filepath.Join(s.install.Resources, "profiles")
	isDir := func(p string) bool {
		info, err := os.Stat(filepath.Join(p, "BBL", "machine"))
		return err == nil && info.IsDir()
	}
	switch {
	case s.install.DataDir == "" || !isDir(downloaded):
		return filepath.Join(shipped, "BBL")
	case s.install.Resources == "" || !isDir(shipped):
		return filepath.Join(downloaded, "BBL")
	case presetVersion(shipped) > presetVersion(downloaded):
		return filepath.Join(shipped, "BBL")
	}
	return filepath.Join(downloaded, "BBL")
}

// presetVersion returns the version of a preset set; its parts are zero-padded,
// so versions compare as strings.
func presetVersion(dir string) string {
	var v struct {
		Version string `json:"version"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "BBL.json"))
	if err != nil || json.Unmarshal(data, &v) != nil {
		return ""
	}
	return v.Version
}

// load reads the presets in dir and its subfolders: Studio ships some of them
// that way, such as filament/P1P. Of two presets with one name the one nearer
// to the top wins. Nothing outside dir is read, even through a symbolic link,
// and links to folders are not followed; dir itself may be a link.
func (l *Library) load(dir string, kind Kind, user bool) (err error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("studio: presets: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	files, err := presetFiles(root)
	if err != nil {
		return fmt.Errorf("studio: presets: %w", err)
	}
	for _, file := range files {
		data, err := root.ReadFile(file)
		if err != nil {
			return fmt.Errorf("studio: preset: %w", err)
		}
		var m map[string]any
		// A damaged file must not take every other preset with it.
		if json.Unmarshal(data, &m) != nil || m == nil {
			continue
		}
		name, _ := m["name"].(string)
		if name == "" {
			// Studio's own folders also hold lists that are not presets.
			if !user {
				continue
			}
			name = strings.TrimSuffix(filepath.Base(file), ".json")
			m["name"] = name
		}
		if m["type"] == "machine_model" {
			l.models[name] = m
			continue
		}
		set := l.system
		if user {
			set = l.user
		}
		if _, ok := set[kind][name]; !ok {
			set[kind][name] = &entry{name: name, kind: kind, user: user, data: m}
		}
	}
	return nil
}

// presetFiles returns the JSON files below root, those nearer to the top first.
func presetFiles(root *os.Root) ([]string, error) {
	var out []string
	err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && path != ".":
			// Like a damaged file, one unreadable folder costs only its own.
			return fs.SkipDir
		case err != nil:
			return err
		case d.IsDir() || filepath.Ext(path) != ".json":
			return nil
		}
		// A link counts by what it leads to; one that dangles or leads out of
		// root cannot be followed.
		if d.Type()&fs.ModeSymlink != 0 {
			if info, err := root.Stat(path); err != nil || !info.Mode().IsRegular() {
				return nil
			}
		} else if !d.Type().IsRegular() {
			return nil
		}
		out = append(out, path)
		return nil
	})
	slices.SortStableFunc(out, func(a, b string) int {
		return cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/"))
	})
	return out, err
}

func (l *Library) get(kind Kind, name string) (*entry, error) {
	if e, ok := l.user[kind][name]; ok {
		return e, nil
	}
	if e, ok := l.system[kind][name]; ok {
		return e, nil
	}
	return nil, fmt.Errorf("%w: %s preset %q", ErrPresetNotFound, kind, name)
}

// ref resolves a name that the preset from inherits or includes.
func (l *Library) ref(from *entry, name string) (*entry, error) {
	// A user preset may be named like the shipped preset it is based on.
	if from.user && name == from.name {
		if e, ok := l.system[from.kind][name]; ok {
			return e, nil
		}
	}
	return l.get(from.kind, name)
}

// chain returns the presets whose values make up e, weakest first.
func (l *Library) chain(e *entry, seen []*entry) ([]*entry, error) {
	if slices.Contains(seen, e) {
		return nil, fmt.Errorf("%w: %q inherits from itself", ErrInvalidPreset, e.name)
	}
	seen = append(seen, e)
	var out []*entry
	if parent, _ := e.data["inherits"].(string); parent != "" {
		p, err := l.ref(e, parent)
		if err != nil {
			return nil, err
		}
		if out, err = l.chain(p, seen); err != nil {
			return nil, err
		}
	}
	for _, name := range stringList(e.data["include"]) {
		inc, err := l.ref(e, name)
		if err != nil {
			return nil, err
		}
		included, err := l.chain(inc, seen)
		if err != nil {
			return nil, err
		}
		out = append(out, included...)
	}
	return append(out, e), nil
}

// identityKeys name a preset; an included template does not pass them on.
var identityKeys = []string{"name", "type", "from", "setting_id", "instantiation", "inherits", "include"}

// Flatten returns the preset with what it inherits and includes written into
// it. Bambu Studio's command line follows neither kind of reference.
func (l *Library) Flatten(kind Kind, name string) (map[string]any, error) {
	e, err := l.get(kind, name)
	if err != nil {
		return nil, err
	}
	return l.flatten(e)
}

func (l *Library) flatten(e *entry) (map[string]any, error) {
	chain, err := l.chain(e, nil)
	if err != nil {
		return nil, err
	}
	// Includes are not part of the line of parents, so identity comes from it.
	parents, err := l.parents(e)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, part := range chain {
		template := !slices.Contains(parents, part)
		for k, v := range part.data {
			if template && slices.Contains(identityKeys, k) {
				continue
			}
			// "nil" in a list keeps the value beneath it, which is how saved user
			// presets say that they did not change an entry.
			if list, ok := v.([]any); ok {
				list = slices.Clone(list)
				below, _ := out[k].([]any)
				for i := range list {
					if list[i] == "nil" && i < len(below) {
						list[i] = below[i]
					}
				}
				v = list
			}
			out[k] = v
		}
	}
	delete(out, "inherits")
	delete(out, "include")
	return out, nil
}

// parents returns e and the presets it inherits from, nearest first.
func (l *Library) parents(e *entry) ([]*entry, error) {
	out := []*entry{e}
	for {
		name, _ := e.data["inherits"].(string)
		if name == "" {
			return out, nil
		}
		p, err := l.ref(e, name)
		if err != nil {
			return nil, err
		}
		if slices.Contains(out, p) {
			return nil, fmt.Errorf("%w: %q inherits from itself", ErrInvalidPreset, e.name)
		}
		out = append(out, p)
		e = p
	}
}

// base returns the shipped preset at the root of a user preset, or e itself.
func (l *Library) base(e *entry) (*entry, error) {
	parents, err := l.parents(e)
	if err != nil {
		return nil, err
	}
	for _, p := range parents {
		if !p.user {
			return p, nil
		}
	}
	return e, nil
}

// value returns the value of key that e ends up with, without flattening it.
func (l *Library) value(e *entry, key string) any {
	chain, err := l.chain(e, nil)
	if err != nil {
		return nil
	}
	for _, part := range slices.Backward(chain) {
		if v, ok := part.data[key]; ok {
			return v
		}
	}
	return nil
}

func (l *Library) text(e *entry, key string) string {
	if list := stringList(l.value(e, key)); len(list) > 0 {
		return list[0]
	}
	return ""
}

func (l *Library) number(e *entry, key string) float64 {
	n, err := strconv.ParseFloat(l.text(e, key), 64)
	if err != nil {
		return 0
	}
	return n
}

func stringList(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func choosable(e *entry) bool {
	return e.user || e.data["instantiation"] != "false"
}

// all returns the choosable presets of a kind, by name.
func (l *Library) all(kind Kind) []*entry {
	set := maps.Clone(l.system[kind])
	maps.Copy(set, l.user[kind])
	var out []*entry
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if choosable(set[name]) {
			out = append(out, set[name])
		}
	}
	return out
}

// compatible reports whether a process or filament preset can be used with machine.
func (l *Library) compatible(e, machine *entry) bool {
	list := stringList(l.value(e, "compatible_printers"))
	if len(list) == 0 {
		return true
	}
	base, err := l.base(machine)
	if err != nil {
		return false
	}
	return slices.Contains(list, machine.name) || slices.Contains(list, base.name)
}

func (l *Library) describe(e *entry) (Preset, error) {
	// A preset whose parents are missing is not described.
	if _, err := l.base(e); err != nil {
		return Preset{}, err
	}
	p := Preset{Name: e.name, Kind: e.kind, User: e.user}
	switch e.kind {
	case KindMachine:
		p.Nozzle = l.number(e, "nozzle_diameter")
	case KindProcess:
		p.LayerHeight = l.number(e, "layer_height")
	case KindFilament:
		p.FilamentType = l.text(e, "filament_type")
		p.FilamentID = l.text(e, "filament_id")
	}
	return p, nil
}

// Presets lists the presets that match q, ordered by kind and name. Presets
// whose parents are missing are left out.
func (l *Library) Presets(q Query) ([]Preset, error) {
	var machines []*entry
	if q.Printer != "" {
		if m, err := l.get(KindMachine, q.Printer); err == nil {
			machines = []*entry{m}
		} else {
			for _, m := range l.all(KindMachine) {
				// The model may be named with or without the maker.
				model := l.text(m, "printer_model")
				if (strings.EqualFold(model, q.Printer) || strings.EqualFold(model, "Bambu Lab "+q.Printer)) &&
					(q.Nozzle == 0 || l.number(m, "nozzle_diameter") == q.Nozzle) {
					machines = append(machines, m)
				}
			}
		}
		// A process or filament is chosen for one nozzle.
		if q.Kind != KindMachine && q.Nozzle == 0 && len(machines) > 1 {
			m, err := l.machine(q.Printer, 0)
			if err != nil {
				return nil, err
			}
			machines = []*entry{m}
		}
		if len(machines) == 0 {
			return nil, fmt.Errorf("%w: no printer %q with a %g mm nozzle", ErrPresetNotFound, q.Printer, q.Nozzle)
		}
	}
	var out []Preset
	for _, k := range kinds {
		if q.Kind != "" && q.Kind != k {
			continue
		}
		for _, e := range l.all(k) {
			switch {
			case k == KindMachine && q.Printer != "" && !slices.Contains(machines, e):
				continue
			case k == KindMachine && q.Nozzle != 0 && l.number(e, "nozzle_diameter") != q.Nozzle:
				continue
			case k != KindMachine && q.Printer != "" && !slices.ContainsFunc(machines, func(m *entry) bool { return l.compatible(e, m) }):
				continue
			}
			p, err := l.describe(e)
			if err != nil {
				continue
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// Printers lists the printer models that have presets, as Bambu Studio names them.
func (l *Library) Printers() []string {
	var out []string
	for _, e := range l.all(KindMachine) {
		if m := l.text(e, "printer_model"); m != "" && !e.user {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Machine returns the machine preset for a printer: a preset name, or a model
// name together with a nozzle diameter (0.4 mm when zero).
func (l *Library) Machine(printer string, nozzle float64) (Preset, error) {
	e, err := l.machine(printer, nozzle)
	if err != nil {
		return Preset{}, err
	}
	return l.describe(e)
}

func (l *Library) machine(printer string, nozzle float64) (*entry, error) {
	if e, err := l.get(KindMachine, printer); err == nil && choosable(e) {
		if nozzle != 0 && l.number(e, "nozzle_diameter") != nozzle {
			return nil, fmt.Errorf("%w: %q does not have a %g mm nozzle", ErrPresetNotFound, printer, nozzle)
		}
		return e, nil
	}
	want := cmp.Or(nozzle, defaultNozzle)
	var found *entry
	var nozzles []float64
	for _, e := range l.all(KindMachine) {
		model := l.text(e, "printer_model")
		if printer == "" || e.user || (!strings.EqualFold(model, printer) && !strings.EqualFold(model, "Bambu Lab "+printer)) {
			continue
		}
		d := l.number(e, "nozzle_diameter")
		nozzles = append(nozzles, d)
		canonical := e.name == fmt.Sprintf("%s %s nozzle", model, strconv.FormatFloat(d, 'f', 1, 64))
		if d == want && (found == nil || canonical) {
			found = e
		}
	}
	if found != nil {
		return found, nil
	}
	if len(nozzles) > 0 {
		slices.Sort(nozzles)
		return nil, fmt.Errorf("%w: %q has no %g mm nozzle, only %v", ErrPresetNotFound, printer, want, slices.Compact(nozzles))
	}
	return nil, fmt.Errorf("%w: no printer %q; known are %s", ErrPresetNotFound, printer, strings.Join(l.Printers(), ", "))
}

// pick returns the preset with that name, or an error that tells an unknown
// preset from one for another printer. ok is false when no preset has the name.
func (l *Library) pick(kind Kind, machine *entry, name string) (string, bool, error) {
	e, err := l.get(kind, name)
	if err != nil || !choosable(e) {
		return "", false, nil
	}
	if !l.compatible(e, machine) {
		return "", true, fmt.Errorf("%w: %s preset %q does not fit %q", ErrIncompatible, kind, name, machine.name)
	}
	return e.name, true, nil
}

// best returns the compatible preset that matches, preferring shipped ones and
// then shorter names, or "".
func (l *Library) best(kind Kind, machine *entry, match func(*entry) bool) string {
	var found *entry
	better := func(a, b *entry) bool {
		if a.user != b.user {
			return b.user
		}
		return len(a.name) < len(b.name)
	}
	for _, e := range l.all(kind) {
		if match(e) && l.compatible(e, machine) && (found == nil || better(e, found)) {
			found = e
		}
	}
	if found == nil {
		return ""
	}
	return found.name
}

// Process returns the process preset for a machine preset. wanted is a preset
// name, a layer height such as "0.16", or empty for the printer's default.
func (l *Library) Process(machine, wanted string) (string, error) {
	m, err := l.get(KindMachine, machine)
	if err != nil {
		return "", err
	}
	if wanted == "" {
		if name, ok, err := l.pick(KindProcess, m, l.text(m, "default_print_profile")); ok && err == nil {
			return name, nil
		}
		for _, prefix := range []string{"0.20mm Standard", ""} {
			if name := l.best(KindProcess, m, func(e *entry) bool { return strings.HasPrefix(e.name, prefix) }); name != "" {
				return name, nil
			}
		}
		return "", fmt.Errorf("%w: no process preset for %q", ErrPresetNotFound, machine)
	}
	if name, ok, err := l.pick(KindProcess, m, wanted); ok {
		return name, err
	}
	if h, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(wanted, "mm")), 64); err == nil && h > 0 {
		prefix := strconv.FormatFloat(h, 'f', 2, 64) + "mm "
		for _, word := range []string{"Standard", ""} {
			name := l.best(KindProcess, m, func(e *entry) bool {
				return !e.user && strings.HasPrefix(e.name, prefix) && strings.Contains(e.name, word)
			})
			if name != "" {
				return name, nil
			}
		}
	}
	return "", fmt.Errorf("%w: process preset %q for %q", ErrPresetNotFound, wanted, machine)
}

// Filament returns the filament preset for a machine preset. wanted may be a
// preset name, what such a name has before its " @" ("Bambu PETG HF"), a
// material ("PETG"), a Bambu filament id ("GFA00"), or empty for what the
// printer starts with.
func (l *Library) Filament(machine, wanted string) (string, error) {
	m, err := l.get(KindMachine, machine)
	if err != nil {
		return "", err
	}
	family := func(name string) string {
		return l.best(KindFilament, m, func(e *entry) bool {
			return e.name == name || strings.HasPrefix(e.name, name+" @")
		})
	}
	if wanted == "" {
		if name, ok, err := l.pick(KindFilament, m, l.text(m, "default_filament_profile")); ok && err == nil {
			return name, nil
		}
		for _, f := range []string{"Bambu PLA Basic", "Generic PLA"} {
			if name := family(f); name != "" {
				return name, nil
			}
		}
		// A printer with neither of the usual ones gets the first PLA of the
		// materials its model lists, else any.
		isPLA := func(e *entry) bool { return l.text(e, "filament_type") == "PLA" }
		listed, _ := l.models[l.text(m, "printer_model")]["default_materials"].(string)
		for name := range strings.SplitSeq(listed, ";") {
			e, err := l.get(KindFilament, strings.TrimSpace(name))
			if err == nil && choosable(e) && isPLA(e) && l.compatible(e, m) {
				return e.name, nil
			}
		}
		if name := l.best(KindFilament, m, isPLA); name != "" {
			return name, nil
		}
		return "", fmt.Errorf("%w: no default filament for %q", ErrPresetNotFound, machine)
	}
	if name, ok, err := l.pick(KindFilament, m, wanted); ok {
		// Some shipped names without the printer part are also presets of their
		// own, for older printers. A user preset is meant as it is named.
		if e, _ := l.get(KindFilament, wanted); err != nil && !e.user {
			if fits := family(wanted); fits != "" {
				return fits, nil
			}
		}
		return name, err
	}
	for _, f := range []string{wanted, "Generic " + wanted, "Bambu " + wanted} {
		if name := family(f); name != "" {
			return name, nil
		}
	}
	if name := l.best(KindFilament, m, func(e *entry) bool { return l.text(e, "filament_id") == wanted }); name != "" {
		return name, nil
	}
	return "", fmt.Errorf("%w: filament %q for %q", ErrPresetNotFound, wanted, machine)
}

// keys returns every setting name that any preset of the kind sets.
func (l *Library) keys(kind Kind) map[string]bool {
	out := map[string]bool{}
	for _, set := range []map[string]*entry{l.system[kind], l.user[kind]} {
		for _, e := range set {
			for k := range e.data {
				out[k] = true
			}
		}
	}
	return out
}
