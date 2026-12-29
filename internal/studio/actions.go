package studio

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Bambu Studio ignores its data for these print errors, all of them a filament
// feed that can be tried again, and offers these two buttons instead.
var (
	retryCodes   = []uint32{0x07018004, 0x07018005, 0x07018007, 0x07018012, 0x07028012, 0x07038012, 0x07FF8012, 0x07FF8013}
	retryActions = []int{8, 11}
)

// ErrorActions returns the numbers of the buttons that Bambu Studio offers for a
// print error of the printer with the given serial number, in its order. Where
// several copies of the data have the error, the newest wins. Without any it
// returns ErrNoErrorActions.
func (e *ErrorData) ErrorActions(code uint32, serial string) ([]int, error) {
	series := Series(serial)
	if !seriesPattern.MatchString(series) {
		return nil, invalidf("serial number %q", serial)
	}

	if slices.Contains(retryCodes, code) {
		return slices.Clone(retryActions), nil
	}

	var (
		want    = fmt.Sprintf("%08X", code)
		best    = int64(-1)
		actions []int
		shipped bool
	)

	// A file that cannot be read is skipped so that another copy can answer.
	for _, dir := range e.dirs {
		path := filepath.Join(dir, "hms_action_"+series+".json")

		info, err := os.Stat(path)
		if err != nil {
			continue
		}

		shipped = true

		if info.Size() > maxHMSFile {
			continue
		}

		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		var file struct {
			Version int64 `json:"ver"`
			Data    []struct {
				Code    string `json:"ecode"`
				Device  string `json:"device"`
				Actions []int  `json:"actions"`
			} `json:"data"`
		}
		if json.Unmarshal(data, &file) != nil || file.Version <= best {
			continue
		}

		for _, item := range file.Data {
			if strings.EqualFold(item.Code, want) && (strings.EqualFold(item.Device, series) || item.Device == "default") {
				best, actions = file.Version, item.Actions

				break
			}
		}
	}

	if !shipped {
		return nil, fmt.Errorf("%w: %w: %s for series %s", ErrNoErrorActions, ErrNoSeries, want, series)
	}

	if len(actions) == 0 {
		return nil, fmt.Errorf("%w: %s for series %s", ErrNoErrorActions, want, series)
	}

	return actions, nil
}
