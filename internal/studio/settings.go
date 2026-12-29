package studio

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// expectation is a value that the sliced file must hold for an override.
type expectation struct {
	key      string
	filament int // 1-based; 0 for a process setting
	want     string
}

// reservedKeys are set by Slice itself or identify a preset.
var reservedKeys = map[string]string{
	"name": "", "type": "", "from": "", "inherits": "", "include": "", "instantiation": "",
	"setting_id": "", "version": "", "inherits_group": "", "different_settings_to_system": "",
	"curr_bed_type":   "use the plate type of the request",
	"filament_colour": "use the filament color of the request",
	"filament_map":    "Bambu Studio assigns the nozzles", "filament_map_mode": "Bambu Studio assigns the nozzles",
}

// unlistedFilamentKeys are filament settings that no shipped preset sets.
var unlistedFilamentKeys = []string{"enable_pressure_advance", "pressure_advance"}

func settingText(v any) (string, error) {
	switch t := v.(type) {
	case string:
		return t, nil
	case bool:
		if t {
			return "1", nil
		}
		return "0", nil
	case int:
		return strconv.Itoa(t), nil
	case int64:
		return strconv.FormatInt(t, 10), nil
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			break
		}
		return strconv.FormatFloat(t, 'f', -1, 64), nil
	case json.Number:
		return t.String(), nil
	}
	return "", fmt.Errorf("unsupported value %v", v)
}

// applyOverrides writes the settings into the process and filament configs and
// returns what the sliced file has to show for them.
func applyOverrides(lib *Library, settings map[string]any, process map[string]any, filaments []map[string]any) ([]expectation, error) {
	processKeys, filamentKeys, machineKeys := lib.keys(KindProcess), lib.keys(KindFilament), lib.keys(KindMachine)
	var expected []expectation
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		value := settings[key]
		reason, refused := reservedKeys[key]
		switch {
		case refused:
		case strings.HasSuffix(key, "_settings_id"), strings.HasPrefix(key, "compatible_"):
			reason, refused = "it belongs to the preset", true
		case key == "post_process", strings.Contains(key, "gcode"):
			// These run on this computer or drive the printer directly.
			reason, refused = "scripts and custom G-code are not accepted", true
		}
		if refused && reason == "" {
			return nil, fmt.Errorf("%w: %q", ErrInvalidSetting, key)
		}
		if refused {
			return nil, fmt.Errorf("%w: %q: %s", ErrInvalidSetting, key, reason)
		}
		isFilament := !processKeys[key] &&
			(filamentKeys[key] || strings.HasPrefix(key, "filament_") || slices.Contains(unlistedFilamentKeys, key))
		if !processKeys[key] && !isFilament && machineKeys[key] {
			return nil, fmt.Errorf("%w: %q is a printer setting", ErrInvalidSetting, key)
		}
		values, isList := value.([]any)
		if list, ok := value.([]string); ok {
			isList = true
			for _, v := range list {
				values = append(values, v)
			}
		}
		if !isList {
			values = []any{value}
		}
		texts := make([]string, len(values))
		for i, v := range values {
			text, err := settingText(v)
			if err != nil {
				return nil, fmt.Errorf("%w: %q: %w", ErrInvalidSetting, key, err)
			}
			texts[i] = text
		}
		if isFilament {
			if isList && len(texts) != len(filaments) {
				return nil, fmt.Errorf("%w: %q is set for each filament: give one value for all, or a list of %d",
					ErrInvalidSetting, key, len(filaments))
			}
			for i, f := range filaments {
				text := texts[0]
				if isList {
					text = texts[i]
				}
				// Studio keeps these as lists, one entry for each extruder variant.
				current, _ := f[key].([]any)
				f[key] = slices.Repeat([]any{text}, max(len(current), 1))
				expected = append(expected, expectation{key: key, filament: i + 1, want: text})
			}
			continue
		}
		if isList {
			current, ok := process[key].([]any)
			if !ok || len(current) != len(texts) {
				return nil, fmt.Errorf("%w: %q cannot be set to a list of %d values", ErrInvalidSetting, key, len(texts))
			}
			list := make([]any, len(texts))
			for i, t := range texts {
				list[i] = t
				expected = append(expected, expectation{key: key, want: t})
			}
			process[key] = list
			continue
		}
		// A single value takes the form of the setting it replaces: some are lists
		// with one entry for each extruder variant.
		if current, ok := process[key].([]any); ok {
			process[key] = slices.Repeat([]any{texts[0]}, max(len(current), 1))
		} else {
			process[key] = texts[0]
		}
		expected = append(expected, expectation{key: key, want: texts[0]})
	}
	return expected, nil
}

// entriesOf picks out of a list of the sliced file the entries of one filament,
// numbered from 1, of filaments. Such a list has an entry for every filament
// and extruder variant.
func entriesOf(settings map[string]any, list []string, filament, filaments int) []string {
	// filament_self_index names the filament of every position.
	owners := stringList(settings["filament_self_index"])
	if len(owners) != len(list) {
		if filaments == 0 || len(list)%filaments != 0 {
			return list[:1]
		}
		// Without it the filaments have runs of equal length, in order.
		owners = make([]string, len(list))
		for i := range owners {
			owners[i] = strconv.Itoa(i*filaments/len(list) + 1)
		}
	}
	var own []string
	for i, owner := range owners {
		if owner == strconv.Itoa(filament) {
			own = append(own, list[i])
		}
	}
	return own
}

// sameValue reports whether got, as the sliced file spells a value, stands for
// asked: Studio may add a percent sign or drop trailing zeros.
func sameValue(got, asked string) bool {
	gotNumber, gotPercent := strings.CutSuffix(got, "%")
	askedNumber, askedPercent := strings.CutSuffix(asked, "%")
	switch {
	case askedPercent && !gotPercent:
		return false
	case gotNumber == askedNumber:
		return true
	}
	a, errA := strconv.ParseFloat(gotNumber, 64)
	b, errB := strconv.ParseFloat(askedNumber, 64)
	return errA == nil && errB == nil && a == b
}

// appliedSettings returns, by key, the values Studio used for the overridden
// settings. It fails when the sliced file does not show one as asked for.
func appliedSettings(expected []expectation, used map[string]any, filaments int) (map[string]string, error) {
	perKey := map[string][]string{}
	for _, e := range expected {
		raw, ok := used[e.key]
		if !ok {
			return nil, fmt.Errorf("%w: %q%s", ErrUnknownSetting, e.key, nearNames(e.key, used))
		}
		values := stringList(raw)
		if e.filament > 0 && len(values) > 0 {
			values = entriesOf(used, values, e.filament, filaments)
		}
		if len(values) == 0 {
			return nil, fmt.Errorf("%w: %q has no value in the sliced file", ErrSettingNotApplied, e.key)
		}
		for _, v := range values {
			if !sameValue(v, e.want) {
				return nil, fmt.Errorf("%w: asked for %s = %q, it used %q", ErrSettingNotApplied, e.key, e.want, v)
			}
		}
		perKey[e.key] = append(perKey[e.key], values[0])
	}
	out := map[string]string{}
	for k, v := range perKey {
		if len(slices.Compact(slices.Clone(v))) == 1 {
			v = v[:1]
		}
		out[k] = strings.Join(v, ", ")
	}
	return out, nil
}

// nearNames names, for an error message, settings whose key is close to an
// unknown one, or returns "".
func nearNames(key string, settings map[string]any) string {
	var out []string
	words := strings.Split(key, "_")
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		parts := strings.Split(k, "_")
		common := 0
		for _, w := range words {
			if slices.Contains(parts, w) {
				common++
			}
		}
		if strings.Contains(k, key) || strings.Contains(key, k) || (len(words) > 1 && common >= len(words)-1) {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "; the sliced file does have " + strings.Join(out[:min(len(out), 8)], ", ")
}
