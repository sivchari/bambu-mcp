package threemf

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// What a printer with a nozzle rack needs to know about a sliced plate.

const filamentSequenceName = "Metadata/filament_sequence.json"

// plateSequence is one plate of filament_sequence.json. A plate sliced with a
// dynamic nozzle map stores its order under another key.
type plateSequence struct {
	Static  []int           `json:"sequence"`
	Dynamic json.RawMessage `json:"filament_sequence"`
}

// addFilamentSequences records the order in which each plate changes filaments.
// A file that does not tell it in the expected shape is left without one, so
// that reading it does not fail for printers that have no use for the order.
func addFilamentSequences(a *archive, plates map[int]*Plate) error {
	data, err := a.read(filamentSequenceName)
	if err != nil || data == nil {
		return err
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	for index, pl := range plates {
		var seq plateSequence
		if json.Unmarshal(raw[fmt.Sprintf("plate_%d", index)], &seq) != nil {
			continue
		}
		if seq.Dynamic != nil {
			pl.DynamicNozzleMap = true
			continue
		}
		pl.FilamentChanges = seq.Static
	}
	return nil
}

func truthy(s string) bool { return s == "1" || strings.EqualFold(s, "true") }

// filamentNozzle reads the group_id of a filament, which lists every nozzle
// that prints it. flow is empty unless the list is one number that exactly one
// nozzle element of the plate has.
func filamentNozzle(list string, nozzles []sliceNozzle) (group int, flow string, several bool) {
	fields := strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' })
	slices.Sort(fields)
	fields = slices.Compact(fields)
	if len(fields) != 1 {
		return 0, "", len(fields) > 1
	}
	group, err := strconv.Atoi(fields[0])
	if err != nil || group < 0 {
		return 0, "", false
	}
	found := 0
	for _, n := range nozzles {
		if n.ID == fields[0] {
			flow = n.Volume
			found++
		}
	}
	if found != 1 {
		return 0, "", false
	}
	return group, flow, false
}
