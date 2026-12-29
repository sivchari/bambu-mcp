package threemf

import (
	"cmp"
	"encoding/xml"
	"slices"
	"strings"
)

// customGcodeName is where Bambu Studio records what a user added at layers.
const customGcodeName = "Metadata/custom_gcode_per_layer.xml"

// maxLayerChanges bounds how many changes are kept of one plate.
const maxLayerChanges = 1000

// The kinds of a [LayerChange].
const (
	LayerPause       = "pause"
	LayerColorChange = "color change"
	LayerGcode       = "G-code"
)

// LayerChange is something the user of the slicer added at a height of a plate:
// a pause, a color change or G-code of their own, which the printer runs as it
// is written.
type LayerChange struct {
	Height float64 // in mm
	Kind   string  // LayerPause, LayerColorChange or LayerGcode
	Code   string  // the G-code of a LayerGcode, empty when the file omits it
}

type customLayers struct {
	Layers []struct {
		TopZ  string `xml:"top_z,attr"`
		Type  string `xml:"type,attr"`
		Extra string `xml:"extra,attr"`
		Gcode string `xml:"gcode,attr"`
	} `xml:"layer"`
}

type customGcode struct {
	XMLName xml.Name `xml:"custom_gcodes_per_layer"`
	Plates  []struct {
		Info struct {
			ID string `xml:"id,attr"`
		} `xml:"plate_info"`
		customLayers
	} `xml:"plate"`
	// A file without plates lists the layers of plate 1 at the top.
	customLayers
}

// layerChanges reads the changes of every plate, by its number.
func layerChanges(a *archive) (map[int][]LayerChange, error) {
	var file customGcode
	if err := unmarshalXML(a, customGcodeName, &file); err != nil {
		return nil, err
	}
	out := map[int][]LayerChange{}
	add := func(plate int, layers customLayers) {
		for _, l := range layers.Layers {
			if len(out[plate]) == maxLayerChanges {
				return
			}
			c := LayerChange{Height: number(l.TopZ)}
			code := strings.TrimSpace(cmp.Or(l.Extra, l.Gcode))
			// The numbers are those of Bambu Studio's CustomGCode::Type. Older
			// files have no type and name the G-code instead.
			switch cmp.Or(l.Type, l.Gcode) {
			case "0", "M600":
				c.Kind = LayerColorChange
			case "1", "M601":
				c.Kind = LayerPause
			case "2", "tool_change":
				continue // a change of filament the print needs anyway
			case "3":
				c.Kind, c.Code = LayerGcode, strings.TrimSpace(l.Gcode)
			default:
				c.Kind, c.Code = LayerGcode, code
			}
			out[plate] = append(out[plate], c)
		}
	}
	add(1, file.customLayers)
	for _, p := range file.Plates {
		add(integer(p.Info.ID, 1), p.customLayers)
	}
	for _, changes := range out {
		slices.SortStableFunc(changes, func(a, b LayerChange) int { return cmp.Compare(a.Height, b.Height) })
	}
	return out, nil
}
