// Package threemftest builds synthetic 3MF files shaped like the ones Bambu Studio writes, for tests.
package threemftest

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
)

// PNG is the content of every generated thumbnail: a PNG signature without image data.
const PNG = "\x89PNG\r\n\x1a\n"

// Filament is one filament of the project.
type Filament struct {
	Preset string
	Type   string
	Color  string
	ID     string
}

// Use is what one plate consumes of a project filament.
type Use struct {
	Filament int // 1-based index into Spec.Filaments
	Grams    float64
	Metres   float64
	Group    int // index of the nozzle that prints it
	// Groups is written as group_id in place of Group, for a filament that
	// several nozzles print, such as "0,1".
	Groups string
}

// Nozzle is a nozzle element of slice_info.config.
type Nozzle struct {
	ID       int
	Extruder int
	Diameter string
	Volume   string // volume_type, default "Standard"
}

// Object is one object instance on a plate.
type Object struct {
	ID          int // identify_id
	Name        string
	Skipped     bool
	Unprintable bool
	Settings    map[string]string // process settings of this object alone
}

// Plate is one build plate.
type Plate struct {
	Index        int
	Name         string
	Seconds      int // 0 means the plate is not sliced
	Weight       float64
	BedType      string // e.g. "textured_plate"
	OwnBedType   string // bed_type that model_settings.config names for the plate
	FilamentMaps string
	Uses         []Use
	Nozzles      []Nozzle
	Objects      []Object
	Warnings     []string
	// Metadata is further metadata of the plate in slice_info.config.
	Metadata map[string]string
	// Sequence is the order of filament changes that filament_sequence.json
	// records, under the key of a dynamic nozzle map when DynamicSequence.
	Sequence        []int
	DynamicSequence bool
}

// Spec describes a 3MF to generate.
type Spec struct {
	Application     string // defaults to a Bambu Studio version
	PrinterModel    string
	PrinterPreset   string
	ProcessPreset   string
	Nozzles         []string
	PhysicalMap     []string
	BedType         string // curr_bed_type
	Filaments       []Filament
	Settings        map[string]any // further project settings
	Plates          []Plate
	NoProjectConfig bool
}

// Bytes returns the archive that spec describes.
func Bytes(spec Spec) ([]byte, error) {
	entries, err := Entries(spec)
	if err != nil {
		return nil, err
	}
	return Zip(entries)
}

// Write stores the archive that spec describes at path.
func Write(path string, spec Spec) error {
	data, err := Bytes(spec)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write 3mf: %w", err)
	}
	return nil
}

// Zip archives entries in the order of their names.
func Zip(entries map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		w, err := zw.Create(name)
		if err != nil {
			return nil, fmt.Errorf("create %s: %w", name, err)
		}
		if _, err := io.WriteString(w, entries[name]); err != nil {
			return nil, fmt.Errorf("write %s: %w", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close zip: %w", err)
	}
	return buf.Bytes(), nil
}

// Entries returns the files of the archive that spec describes, keyed by name.
func Entries(spec Spec) (map[string]string, error) {
	app := spec.Application
	if app == "" {
		app = "BambuStudio-02.09.02.65"
	}
	out := map[string]string{}
	var objects, items, settingsObjects, settingsPlates, sliced strings.Builder
	sliceable := false
	objectID := 0
	for _, p := range spec.Plates {
		var instances strings.Builder
		for _, o := range p.Objects {
			objectID++
			printable := "1"
			if o.Unprintable {
				printable = "0"
			}
			fmt.Fprintf(&objects, `<object id="%d" type="model"/>`, objectID)
			fmt.Fprintf(&items, `<item objectid="%d" printable="%s"/>`, objectID, printable)
			fmt.Fprintf(&settingsObjects, `<object id="%d"><metadata key="name" value="%s"/><metadata key="extruder" value="1"/>`, objectID, escape(o.Name))
			for _, key := range slices.Sorted(maps.Keys(o.Settings)) {
				fmt.Fprintf(&settingsObjects, `<metadata key="%s" value="%s"/>`, escape(key), escape(o.Settings[key]))
			}
			settingsObjects.WriteString(`</object>`)
			fmt.Fprintf(&instances, `<model_instance><metadata key="object_id" value="%d"/><metadata key="instance_id" value="0"/><metadata key="identify_id" value="%d"/></model_instance>`, objectID, o.ID)
		}
		fmt.Fprintf(&settingsPlates, `<plate><metadata key="plater_id" value="%d"/><metadata key="plater_name" value="%s"/>`, p.Index, escape(p.Name))
		if p.OwnBedType != "" {
			fmt.Fprintf(&settingsPlates, `<metadata key="bed_type" value="%s"/>`, escape(p.OwnBedType))
		}
		fmt.Fprintf(&settingsPlates, `%s</plate>`, instances.String())
		out[fmt.Sprintf("Metadata/plate_%d.png", p.Index)] = PNG
		if p.Seconds == 0 {
			continue
		}
		sliceable = true
		writeSlicedPlate(&sliced, spec, p)
		out[fmt.Sprintf("Metadata/plate_%d.gcode", p.Index)] = "; HEADER_BLOCK_START\nG28\n"
		plateJSON, err := json.Marshal(map[string]any{"bed_type": p.BedType, "version": 2})
		if err != nil {
			return nil, fmt.Errorf("plate json: %w", err)
		}
		out[fmt.Sprintf("Metadata/plate_%d.json", p.Index)] = string(plateJSON)
	}
	if err := addSequences(out, spec.Plates); err != nil {
		return nil, err
	}
	out["3D/3dmodel.model"] = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><model unit="millimeter" xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02"><metadata name="Application">%s</metadata><resources>%s</resources><build>%s</build></model>`, escape(app), objects.String(), items.String())
	out["Metadata/model_settings.config"] = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><config>%s%s</config>`, settingsObjects.String(), settingsPlates.String())
	if sliceable {
		out["Metadata/slice_info.config"] = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><config><header><header_item key="X-BBL-Client-Type" value="slicer"/><header_item key="X-BBL-Client-Version" value="02.09.02.65"/></header>%s</config>`, sliced.String())
	}
	if !spec.NoProjectConfig {
		project, err := projectSettings(spec)
		if err != nil {
			return nil, err
		}
		out["Metadata/project_settings.config"] = project
	}
	return out, nil
}

// addSequences writes filament_sequence.json when a plate records one.
func addSequences(out map[string]string, plates []Plate) error {
	sequences := map[string]any{}
	for _, p := range plates {
		if p.Sequence == nil {
			continue
		}
		key := "sequence"
		if p.DynamicSequence {
			key = "filament_sequence"
		}
		sequences[fmt.Sprintf("plate_%d", p.Index)] = map[string]any{key: p.Sequence, "nozzle_sequence": []int{}}
	}
	if len(sequences) == 0 {
		return nil
	}
	data, err := json.Marshal(sequences)
	if err != nil {
		return fmt.Errorf("filament sequence: %w", err)
	}
	out["Metadata/filament_sequence.json"] = string(data)
	return nil
}

func writeSlicedPlate(b *strings.Builder, spec Spec, p Plate) {
	b.WriteString("<plate>")
	meta := func(key, value string) {
		fmt.Fprintf(b, `<metadata key="%s" value="%s"/>`, key, escape(value))
	}
	meta("index", fmt.Sprint(p.Index))
	meta("printer_model_id", "")
	meta("nozzle_diameters", strings.Join(spec.Nozzles, ","))
	meta("prediction", fmt.Sprint(p.Seconds))
	meta("weight", fmt.Sprintf("%.2f", p.Weight))
	meta("outside", "false")
	meta("support_used", "false")
	meta("filament_maps", p.FilamentMaps)
	for _, key := range slices.Sorted(maps.Keys(p.Metadata)) {
		meta(key, p.Metadata[key])
	}
	for _, o := range p.Objects {
		fmt.Fprintf(b, `<object identify_id="%d" name="%s" skipped="%t" />`, o.ID, escape(o.Name), o.Skipped)
	}
	for _, u := range p.Uses {
		f := spec.Filaments[u.Filament-1]
		group := u.Groups
		if group == "" {
			group = fmt.Sprint(u.Group)
		}
		fmt.Fprintf(b, `<filament id="%d" tray_info_idx="%s" type="%s" color="%s" used_m="%.2f" used_g="%.2f" group_id="%s" nozzle_diameter="0.40"/>`,
			u.Filament, escape(f.ID), escape(f.Type), escape(f.Color), u.Metres, u.Grams, escape(group))
	}
	for _, w := range p.Warnings {
		fmt.Fprintf(b, `<warning msg="%s" level="2" error_code ="10018003"  />`, escape(w))
	}
	for _, n := range p.Nozzles {
		volume := n.Volume
		if volume == "" {
			volume = "Standard"
		}
		fmt.Fprintf(b, `<nozzle id="%d" extruder_id="%d" nozzle_diameter="%s" volume_type="%s"/>`, n.ID, n.Extruder, n.Diameter, escape(volume))
	}
	b.WriteString("</plate>")
}

func projectSettings(spec Spec) (string, error) {
	var presets, types, colors, ids []string
	for _, f := range spec.Filaments {
		presets = append(presets, f.Preset)
		types = append(types, f.Type)
		colors = append(colors, f.Color)
		ids = append(ids, f.ID)
	}
	m := map[string]any{
		"printer_model":        spec.PrinterModel,
		"printer_settings_id":  spec.PrinterPreset,
		"print_settings_id":    spec.ProcessPreset,
		"filament_settings_id": presets,
		"filament_type":        types,
		"filament_colour":      colors,
		"filament_ids":         ids,
		"nozzle_diameter":      spec.Nozzles,
		"curr_bed_type":        spec.BedType,
	}
	if spec.PhysicalMap != nil {
		m["physical_extruder_map"] = spec.PhysicalMap
	}
	maps.Copy(m, spec.Settings)
	data, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("project settings: %w", err)
	}
	return string(data), nil
}

func escape(s string) string {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return ""
	}
	return b.String()
}
