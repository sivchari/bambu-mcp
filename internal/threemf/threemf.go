// Package threemf reads the 3MF files of Bambu Studio: unsliced projects and sliced .gcode.3mf files.
//
// Files are treated as untrusted: entry counts and sizes are bounded, and archives
// whose entry names leave the archive root are rejected.
package threemf

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"
)

// MaxFilaments is the highest filament number a file may name. Bambu Studio
// allows far fewer; a file with more is refused.
const MaxFilaments = 256

// Limits bounds what is read from a 3MF. A zero field means the default.
type Limits struct {
	MaxArchiveBytes int64 // size of the file itself
	MaxEntries      int   // number of files in the archive
	MaxTotalBytes   int64 // uncompressed size of all files
	MaxEntryBytes   int64 // uncompressed size of a metadata file or thumbnail
	MaxModelBytes   int64 // uncompressed size of 3D/3dmodel.model
	// MaxObjects is how many objects, and how many build items,
	// 3D/3dmodel.model may hold: these are kept, and they compress so well
	// that the size of a file says nothing about their number.
	MaxObjects int
}

// DefaultLimits returns the limits used unless WithLimits says otherwise.
func DefaultLimits() Limits {
	return Limits{
		MaxArchiveBytes: 2 << 30,
		MaxEntries:      10_000,
		MaxTotalBytes:   8 << 30,
		MaxEntryBytes:   32 << 20,
		MaxModelBytes:   512 << 20,
		// Far more than a real project has: the largest bed, about 350 by
		// 320 mm, filled with parts 2 mm apart holds under 30,000. At the
		// limit the lists take megabytes, not gigabytes.
		MaxObjects: 100_000,
	}
}

// Option configures how a 3MF is read.
type Option func(*Limits)

// WithLimits replaces the default limits with the non-zero fields of l.
func WithLimits(l Limits) Option {
	return func(cur *Limits) {
		if l.MaxArchiveBytes > 0 {
			cur.MaxArchiveBytes = l.MaxArchiveBytes
		}
		if l.MaxEntries > 0 {
			cur.MaxEntries = l.MaxEntries
		}
		if l.MaxTotalBytes > 0 {
			cur.MaxTotalBytes = l.MaxTotalBytes
		}
		if l.MaxEntryBytes > 0 {
			cur.MaxEntryBytes = l.MaxEntryBytes
		}
		if l.MaxModelBytes > 0 {
			cur.MaxModelBytes = l.MaxModelBytes
		}
		if l.MaxObjects > 0 {
			cur.MaxObjects = l.MaxObjects
		}
	}
}

// Project is the content of a 3MF.
type Project struct {
	Sliced          bool   // at least one plate holds G-code or a print time
	BambuProject    bool   // saved by Bambu Studio, so it has plates and a layout
	PrinterModel    string // e.g. "Bambu Lab P2S"
	PrinterPreset   string // e.g. "Bambu Lab P2S 0.4 nozzle"
	ProcessPreset   string
	NozzleDiameters []float64 // one per extruder, in mm
	BedType         string    // e.g. "Textured PEI Plate"
	Filaments       []Filament
	Plates          []Plate
	// ObjectSettings names the settings that single objects override.
	ObjectSettings []string
	// Settings are all of project_settings.config: values are strings or lists
	// of strings, keyed by Bambu Studio's setting names.
	Settings map[string]any
}

// Values returns the values of a project setting, one for a setting that holds a
// single value and none for one the project does not have.
func (p *Project) Values(key string) []string { return projectConfig(p.Settings).list(key) }

// Filament is one filament of the project.
type Filament struct {
	Index      int // 1-based
	Type       string
	Color      string // "#RRGGBB"
	FilamentID string // Bambu's filament id, e.g. "GFA00"
	PresetName string
}

// Plate is one build plate.
type Plate struct {
	Index       int // 1-based
	Name        string
	GcodePath   string // entry with the plate's G-code; empty when not sliced
	PrintTime   time.Duration
	WeightGrams float64
	BedType     string
	OwnBedType  string // plate type the project sets for this plate only
	Filaments   []FilamentUse
	Objects     []Object
	Warnings    []Warning
	Outside     bool // an object reaches beyond the plate
	// LayerChanges are what was added at heights of the plate, lowest first.
	LayerChanges []LayerChange
	// DynamicNozzleMap reports that the plate lets the printer move filaments
	// between nozzles while it prints.
	DynamicNozzleMap bool
	// MixedDiameterMode reports that the plate was sliced for nozzles of
	// different diameters.
	MixedDiameterMode bool
	// ForSwitcher reports that the plate was sliced for a filament switcher.
	ForSwitcher bool
	// FilamentChanges is the order in which the plate loads filaments, as
	// 1-based project filaments; nil when the file does not say.
	FilamentChanges []int
}

// FilamentUse is what a sliced plate consumes of one filament.
type FilamentUse struct {
	Index      int // 1-based project filament
	Type       string
	Color      string
	Grams      float64
	Metres     float64
	FilamentID string
	// Extruder is the 1-based extruder Bambu Studio sliced the filament for, 0
	// when the file does not say. On two-nozzle printers 1 is left and 2 is right.
	Extruder int
	// NozzleID is the extruder as the printer numbers it: 0 is the main (right
	// or only) one, 1 the left one, -1 unknown.
	NozzleID       int
	Side           string // "left" or "right" on two-nozzle printers, otherwise empty
	NozzleDiameter float64
	// NozzleGroup is the slicer's id of the nozzle of the plate that prints the
	// filament, and VolumeType that nozzle's flow type, such as "Standard" or
	// "High Flow". VolumeType is empty, and NozzleGroup means nothing, unless
	// the plate describes exactly one such nozzle.
	NozzleGroup int
	VolumeType  string
	// SeveralNozzles reports that more than one nozzle prints the filament.
	SeveralNozzles bool
}

// Object is one object instance on a plate.
type Object struct {
	ID      int // identify_id, which the printer's skip-objects command takes
	Name    string
	Skipped bool // skipped or marked as not printable
}

// Warning is a warning Bambu Studio stored with a sliced plate.
type Warning struct {
	Message string // a key such as "smooth_timelapse_without_prime_tower", or text
}

// PlateTypes are the build plates of Bambu Studio, in its order: the name it
// shows, the key that a file may write instead and the filament setting with the
// bed temperature on that plate.
var PlateTypes = []struct{ Name, Key, Setting string }{
	{"Cool Plate", "cool_plate", "cool_plate_temp"},
	{"Engineering Plate", "eng_plate", "eng_plate_temp"},
	{"High Temp Plate", "hot_plate", "hot_plate_temp"},
	{"Textured PEI Plate", "textured_plate", "textured_plate_temp"},
	{"Supertack Plate", "supertack_plate", "supertack_plate_temp"},
	{"3D Effect Plate", "3d_effect_plate", "effect_plate_temp"},
}

// PlateName returns the name of the plate type with the key s, or s itself.
func PlateName(s string) string {
	for _, t := range PlateTypes {
		if t.Key == s {
			return t.Name
		}
	}
	return s
}

// PlateSetting returns the bed temperature setting of the plate type called
// name, or "" when there is no such type.
func PlateSetting(name string) string {
	for _, t := range PlateTypes {
		if t.Name == name {
			return t.Setting
		}
	}
	return ""
}

// Plate returns the plate with the given 1-based index.
func (p *Project) Plate(index int) (Plate, bool) {
	i := slices.IndexFunc(p.Plates, func(pl Plate) bool { return pl.Index == index })
	if i < 0 {
		return Plate{}, false
	}
	return p.Plates[i], true
}

// OpenContext reads the 3MF at path, and gives up with the error of ctx once
// ctx is done: a model can take long to read however small its file is.
func OpenContext(ctx context.Context, path string, opts ...Option) (*Project, error) {
	var p *Project
	err := withFile(path, opts, func(a *archive) error {
		a.stopped = ctx.Err
		var err error
		p, err = parseProject(a)
		return err
	})
	return p, err
}

func withFile(path string, opts []Option, use func(*archive) error) (err error) {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("threemf: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("threemf: %w", err)
	}
	limits := DefaultLimits()
	for _, o := range opts {
		o(&limits)
	}
	a, err := newArchive(f, info.Size(), limits)
	if err != nil {
		return err
	}
	return use(a)
}
