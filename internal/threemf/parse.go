package threemf

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	modelName           = "3D/3dmodel.model"
	projectSettingsName = "Metadata/project_settings.config"
	modelSettingsName   = "Metadata/model_settings.config"
	sliceInfoName       = "Metadata/slice_info.config"

	maxPlates = 1000
)

type keyValue struct {
	Key   string `xml:"key,attr"`
	Value string `xml:"value,attr"`
}

type metadata []keyValue

func (m metadata) get(key string) string {
	for _, kv := range m {
		if kv.Key == key {
			return kv.Value
		}
	}
	return ""
}

type sliceInfo struct {
	Plates []slicePlate `xml:"plate"`
}

type slicePlate struct {
	Metadata  metadata        `xml:"metadata"`
	Objects   []sliceObject   `xml:"object"`
	Filaments []sliceFilament `xml:"filament"`
	Warnings  []sliceWarning  `xml:"warning"`
	Nozzles   []sliceNozzle   `xml:"nozzle"`
}

type sliceObject struct {
	ID      string `xml:"identify_id,attr"`
	Name    string `xml:"name,attr"`
	Skipped string `xml:"skipped,attr"`
}

type sliceFilament struct {
	ID    string `xml:"id,attr"`
	Code  string `xml:"tray_info_idx,attr"`
	Type  string `xml:"type,attr"`
	Color string `xml:"color,attr"`
	Metre string `xml:"used_m,attr"`
	Grams string `xml:"used_g,attr"`
	Group string `xml:"group_id,attr"`
}

type sliceWarning struct {
	Message string `xml:"msg,attr"`
}

type sliceNozzle struct {
	ID       string `xml:"id,attr"`
	Extruder string `xml:"extruder_id,attr"`
	Diameter string `xml:"nozzle_diameter,attr"`
	Volume   string `xml:"volume_type,attr"`
}

type modelSettings struct {
	Objects []struct {
		ID       string   `xml:"id,attr"`
		Metadata metadata `xml:"metadata"`
	} `xml:"object"`
	Plates []struct {
		Metadata  metadata `xml:"metadata"`
		Instances []struct {
			Metadata metadata `xml:"metadata"`
		} `xml:"model_instance"`
	} `xml:"plate"`
}

type buildItem struct {
	object    string
	printable bool
}

type modelInfo struct {
	application string
	names       map[string]string // object id -> name
	items       []buildItem
}

func parseProject(a *archive) (*Project, error) {
	if a.files[modelName] == nil && a.files[sliceInfoName] == nil && a.files[projectSettingsName] == nil {
		return nil, fmt.Errorf("%w: no model, slice information or project settings", ErrInvalid)
	}
	model, err := parseModel(a)
	if err != nil {
		return nil, err
	}
	var settings modelSettings
	if err := unmarshalXML(a, modelSettingsName, &settings); err != nil {
		return nil, err
	}
	var info sliceInfo
	if err := unmarshalXML(a, sliceInfoName, &info); err != nil {
		return nil, err
	}
	var config projectConfig
	data, err := a.read(projectSettingsName)
	if err != nil {
		return nil, err
	}
	if data != nil {
		if err := json.Unmarshal(data, &config); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, projectSettingsName, err)
		}
	}

	p := &Project{
		BambuProject:  strings.HasPrefix(model.application, "BambuStudio-"),
		PrinterModel:  config.first("printer_model"),
		PrinterPreset: config.first("printer_settings_id"),
		ProcessPreset: config.first("print_settings_id"),
		BedType:       config.first("curr_bed_type"),
		Settings:      config,
	}
	presets, types := config.list("filament_settings_id"), config.list("filament_type")
	colors, ids := config.list("filament_colour"), config.list("filament_ids")
	at := func(l []string, i int) string {
		if i < len(l) {
			return l[i]
		}
		return ""
	}
	for i := range max(len(presets), len(types)) {
		p.Filaments = append(p.Filaments, Filament{Index: i + 1, Type: at(types, i), Color: at(colors, i), FilamentID: at(ids, i), PresetName: at(presets, i)})
	}
	// The settings that objects carry besides their name and filament.
	for _, o := range settings.Objects {
		for _, kv := range o.Metadata {
			if kv.Key != "" && kv.Key != "name" && kv.Key != "extruder" {
				p.ObjectSettings = append(p.ObjectSettings, kv.Key)
			}
		}
	}
	slices.Sort(p.ObjectSettings)
	p.ObjectSettings = slices.Compact(p.ObjectSettings)
	for _, d := range config.list("nozzle_diameter") {
		p.NozzleDiameters = append(p.NozzleDiameters, number(d))
	}
	if err := p.addPlates(a, model, settings, info, config); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Project) addPlates(a *archive, model modelInfo, settings modelSettings, info sliceInfo, config projectConfig) error {
	plates := map[int]*Plate{}
	plate := func(index int) *Plate {
		if plates[index] == nil {
			plates[index] = &Plate{Index: index, BedType: p.BedType}
		}
		return plates[index]
	}
	if len(settings.Plates) > maxPlates || len(info.Plates) > maxPlates {
		return fmt.Errorf("%w: too many plates", ErrTooLarge)
	}
	// Both indexes are built once: a file may have many plates and many objects.
	names := maps.Clone(model.names)
	for _, o := range settings.Objects {
		if name := o.Metadata.get("name"); name != "" {
			names[o.ID] = name
		}
	}
	// The n-th build item of an object is its instance n.
	printable := map[string][]bool{}
	for _, item := range model.items {
		printable[item.object] = append(printable[item.object], item.printable)
	}
	for i, s := range settings.Plates {
		index := integer(s.Metadata.get("plater_id"), i+1)
		pl := plate(index)
		pl.Name = s.Metadata.get("plater_name")
		if own := s.Metadata.get("bed_type"); own != "" {
			pl.OwnBedType, pl.BedType = own, PlateName(own)
		}
		var objects []Object
		for _, in := range s.Instances {
			object := in.Metadata.get("object_id")
			n := integer(in.Metadata.get("instance_id"), 0)
			skipped := n >= 0 && n < len(printable[object]) && !printable[object][n]
			objects = append(objects, Object{ID: integer(in.Metadata.get("identify_id"), 0), Name: names[object], Skipped: skipped})
		}
		pl.Objects = objects
	}
	if len(p.Filaments) > MaxFilaments {
		return fmt.Errorf("%w: more than %d filaments", ErrTooLarge, MaxFilaments)
	}
	for i, s := range info.Plates {
		// The filament numbers of a plate size slices.
		if len(s.Filaments) > MaxFilaments {
			return fmt.Errorf("%w: a plate lists more than %d filaments", ErrTooLarge, MaxFilaments)
		}
		for _, f := range s.Filaments {
			if n := integer(f.ID, 0); n > MaxFilaments {
				return fmt.Errorf("%w: filament number %d is above %d", ErrTooLarge, n, MaxFilaments)
			}
		}
		addSlicedPlate(plate(integer(s.Metadata.get("index"), i+1)), s, p, config)
	}
	if len(plates) == 0 && len(model.items) > 0 {
		pl := plate(1)
		for i, item := range model.items {
			pl.Objects = append(pl.Objects, Object{ID: i + 1, Name: model.names[item.object], Skipped: !item.printable})
		}
	}
	if err := addFilamentSequences(a, plates); err != nil {
		return err
	}
	changes, err := layerChanges(a)
	if err != nil {
		return err
	}
	for _, index := range slices.Sorted(maps.Keys(plates)) {
		pl := plates[index]
		pl.LayerChanges = changes[index]
		if gcode := fmt.Sprintf("Metadata/plate_%d.gcode", index); a.files[gcode] != nil {
			pl.GcodePath = gcode
		}
		// The plate type in the plate's own JSON wins.
		name := fmt.Sprintf("Metadata/plate_%d.json", index)
		data, err := a.read(name)
		if err != nil {
			return err
		}
		if data != nil {
			var v struct {
				BedType string `json:"bed_type"`
			}
			if err := json.Unmarshal(data, &v); err != nil {
				return fmt.Errorf("%w: %s: %w", ErrInvalid, name, err)
			}
			if v.BedType != "" {
				pl.BedType = PlateName(v.BedType)
			}
		}
		p.Sliced = p.Sliced || pl.GcodePath != "" || pl.PrintTime > 0
		p.Plates = append(p.Plates, *pl)
	}
	return nil
}

func addSlicedPlate(pl *Plate, s slicePlate, p *Project, config projectConfig) {
	pl.PrintTime = time.Duration(number(s.Metadata.get("prediction")) * float64(time.Second))
	pl.WeightGrams = number(s.Metadata.get("weight"))
	pl.Outside = s.Metadata.get("outside") == "true"
	// How the nozzles of the plate were planned.
	pl.DynamicNozzleMap = pl.DynamicNozzleMap || truthy(s.Metadata.get("enable_filament_dynamic_map")) ||
		truthy(config.first("enable_filament_dynamic_map"))
	pl.MixedDiameterMode = truthy(s.Metadata.get("multi_nozzle_diameter_mode"))
	pl.ForSwitcher = truthy(s.Metadata.get("has_filament_switcher")) || truthy(config.first("has_filament_switcher"))
	for _, w := range s.Warnings {
		pl.Warnings = append(pl.Warnings, Warning{Message: w.Message})
	}
	if len(s.Objects) > 0 {
		pl.Objects = nil
		for _, o := range s.Objects {
			pl.Objects = append(pl.Objects, Object{ID: integer(o.ID, 0), Name: o.Name, Skipped: o.Skipped == "true"})
		}
	}
	var diameters []float64
	for _, f := range strings.FieldsFunc(s.Metadata.get("nozzle_diameters"), func(r rune) bool { return r == ',' || r == ' ' }) {
		diameters = append(diameters, number(f))
	}
	if len(p.NozzleDiameters) == 0 {
		p.NozzleDiameters = diameters
	}
	extruders := max(len(p.NozzleDiameters), len(diameters))
	maps := strings.Fields(s.Metadata.get("filament_maps"))
	for _, f := range s.Filaments {
		use := FilamentUse{
			Index:      integer(f.ID, 0),
			Type:       f.Type,
			Color:      f.Color,
			Grams:      number(f.Grams),
			Metres:     number(f.Metre),
			FilamentID: f.Code,
			NozzleID:   -1,
		}
		use.NozzleGroup, use.VolumeType, use.SeveralNozzles = filamentNozzle(f.Group, s.Nozzles)
		i := use.Index - 1
		for _, n := range s.Nozzles {
			if f.Group != "" && n.ID == f.Group {
				use.Extruder, use.NozzleDiameter = integer(n.Extruder, 0), number(n.Diameter)
			}
		}
		if use.Extruder == 0 && i >= 0 && i < len(maps) {
			use.Extruder = integer(maps[i], 0)
		}
		// Name the extruder as the printer numbers it.
		if extruders <= 1 {
			use.Extruder, use.NozzleID = 1, 0
		}
		if e := use.Extruder - 1; e >= 0 {
			if use.NozzleDiameter == 0 && e < len(diameters) {
				use.NozzleDiameter = diameters[e]
			}
			if extruders == 2 && e <= 1 {
				use.Side = []string{"left", "right"}[e]
				use.NozzleID = 1 - e
				if physical := config.list("physical_extruder_map"); e < len(physical) {
					use.NozzleID = integer(physical[e], use.NozzleID)
				}
			}
		}
		pl.Filaments = append(pl.Filaments, use)
	}
}

func unmarshalXML(a *archive, name string, v any) error {
	data, err := a.read(name)
	if err != nil || data == nil {
		return err
	}
	// See CopyRepaired.
	if name == modelSettingsName && !wellFormed(data) {
		data = escapeAttributes(data)
	}
	if err := xml.NewDecoder(bytes.NewReader(data)).Decode(v); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalid, name, err)
	}
	return nil
}

func wellFormed(data []byte) bool {
	d := xml.NewDecoder(bytes.NewReader(data))
	for {
		if _, err := d.RawToken(); err != nil {
			return errors.Is(err, io.EOF)
		}
	}
}

var (
	metadataLine = regexp.MustCompile(`(?m)^([ \t]*<metadata key="[^"<>]*" value=")(.*)("[ \t]*/>[ \t\r]*)$`)
	entity       = regexp.MustCompile(`^&(?:amp|lt|gt|quot|apos|#[0-9]+|#x[0-9a-fA-F]+);`)
)

// escapeAttributes escapes what is raw in the values of one-line metadata
// elements and leaves what already is an entity.
func escapeAttributes(data []byte) []byte {
	return metadataLine.ReplaceAllFunc(data, func(line []byte) []byte {
		m := metadataLine.FindSubmatch(line)
		value := m[2]
		out := slices.Clone(m[1])
		for i, c := range value {
			switch {
			case c == '"':
				out = append(out, "&quot;"...)
			case c == '<':
				out = append(out, "&lt;"...)
			case c == '&' && !entity.Match(value[i:]):
				out = append(out, "&amp;"...)
			default:
				out = append(out, c)
			}
		}
		return append(out, m[3]...)
	})
}

// parseModel streams 3D/3dmodel.model, which can hold large meshes, and keeps
// only the object names, the build items and the application that wrote it.
func parseModel(a *archive) (modelInfo, error) {
	info := modelInfo{names: map[string]string{}}
	f, ok := a.files[modelName]
	if !ok {
		return info, nil
	}
	err := a.stream(f, a.limits.MaxModelBytes, func(r io.Reader) error {
		d := xml.NewDecoder(r)
		root := false
		objects := 0
		for {
			tok, err := d.Token()
			if errors.Is(err, io.EOF) {
				if !root {
					return errors.New("no model element")
				}
				return nil
			}
			if err != nil {
				return err
			}
			start, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			switch start.Name.Local {
			case "model":
				root = true
			case "metadata":
				if attr(start, "name") != "Application" {
					continue
				}
				if err := d.DecodeElement(&info.application, &start); err != nil {
					return err
				}
			case "object":
				objects++
				info.names[attr(start, "id")] = attr(start, "name")
			case "item":
				info.items = append(info.items, buildItem{object: attr(start, "objectid"), printable: attr(start, "printable") != "0"})
			}
			if objects > a.limits.MaxObjects || len(info.items) > a.limits.MaxObjects {
				return fmt.Errorf("%w: more than %d objects or build items", ErrTooLarge, a.limits.MaxObjects)
			}
		}
	})
	return info, err
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

type projectConfig map[string]any

// list returns a setting as strings; Studio stores scalars and per-extruder or
// per-filament arrays.
func (c projectConfig) list(key string) []string {
	switch v := c[key].(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			s, _ := x.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

func (c projectConfig) first(key string) string {
	if l := c.list(key); len(l) > 0 {
		return l[0]
	}
	return ""
}

var (
	plateElement    = regexp.MustCompile(`(?s)<plate[\s>].*?</plate>`)
	plateIDMetadata = regexp.MustCompile(`<metadata\s+key="plater_id"\s+value="([^"]*)"`)
	bedTypeMetadata = regexp.MustCompile(`(<metadata\s+key="bed_type"\s+value=")[^"]*(")`)
)

// replaceBedTypes sets the plate type of the plates named by bedTypes that set
// one of their own, and leaves every other byte of the model settings alone.
func replaceBedTypes(data []byte, bedTypes map[int]string) []byte {
	position := 0
	return plateElement.ReplaceAllFunc(data, func(plate []byte) []byte {
		position++
		// Numbered as parseProject numbers them.
		index := position
		if m := plateIDMetadata.FindSubmatch(plate); m != nil {
			index = integer(string(m[1]), position)
		}
		bedType, ok := bedTypes[index]
		if !ok {
			return plate
		}
		return bedTypeMetadata.ReplaceAll(plate, []byte("${1}"+strings.ReplaceAll(html.EscapeString(bedType), "$", "$$")+"${2}"))
	})
}

func number(s string) float64 {
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || n < 0 || n > 1e12 {
		return 0
	}
	return n
}

func integer(s string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return fallback
	}
	return n
}
