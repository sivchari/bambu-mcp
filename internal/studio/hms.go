package studio

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Error code kinds.
const (
	KindHMS        = "hms"         // 16 hex digits, from the printer's health management system
	KindPrintError = "print_error" // 8 hex digits
)

const maxHMSFile = 32 << 20

// ErrorText is what Bambu says an error code means.
type ErrorText struct {
	Kind     string // KindHMS or KindPrintError
	Language string
	Text     string
}

// Series returns the series of a serial number, by which Bambu files its error
// texts: its first three characters, in upper case.
func Series(serial string) string { return strings.ToUpper(serial[:min(len(serial), 3)]) }

// ErrorData is what Bambu says about printer errors, read from folders of its
// files. It is safe for concurrent use.
type ErrorData struct {
	// dirs are read in this order; of copies of the same version the first wins.
	dirs []string

	mu  sync.Mutex
	hms map[string]hmsCache
}

// NewErrorData returns the error data that [FetchErrors] saved in dir, for a
// machine without Bambu Studio, whose copies [Studio] reads as well. With an
// empty dir, or nothing in it, every lookup fails with [ErrNoSeries].
func NewErrorData(dir string) *ErrorData {
	if dir == "" {
		return &ErrorData{}
	}

	return &ErrorData{dirs: []string{dir}}
}

type hmsTexts struct {
	version int64
	texts   map[string]map[string]string // kind -> code -> text
}

type hmsCache struct {
	modified time.Time
	parsed   hmsTexts
}

var (
	seriesPattern   = regexp.MustCompile(`^[0-9A-Z]{3}$`)
	languagePattern = regexp.MustCompile(`^[a-z]{2}(-[A-Za-z]{2})?$`)
	nonHex          = regexp.MustCompile(`[^0-9A-F]`)
)

// ErrorText looks up code, such as "0300_0100_0001_0007" or "05004003", for the
// printer with the given serial number. language defaults to "en", which is also
// the fallback. Only the texts of the printer series that Bambu Studio ships or
// that were downloaded are there; without them it returns ErrNoErrorText, which
// is also ErrNoSeries when there is none at all for the series.
//
// A code that is listed with a blank text, and has a text in no copy, returns
// ErrInternalCode: Bambu Studio hides such a code from its users.
func (e *ErrorData) ErrorText(code, serial, language string) (ErrorText, error) {
	out := ErrorText{}
	digits := strings.ToUpper(strings.TrimSpace(code))
	digits = nonHex.ReplaceAllString(strings.TrimPrefix(digits, "0X"), "")
	switch len(digits) {
	case 16:
		out.Kind = KindHMS
	case 8:
		out.Kind = KindPrintError
	default:
		return ErrorText{}, invalidf("%q is neither an HMS code (16 hex digits) nor a print error (8)", code)
	}
	series := Series(serial)
	if !seriesPattern.MatchString(series) {
		return ErrorText{}, invalidf("serial number %q", serial)
	}
	if language == "" {
		language = "en"
	}
	if !languagePattern.MatchString(language) {
		return ErrorText{}, invalidf("language %q", language)
	}
	languages := []string{language}
	if language != "en" {
		languages = append(languages, "en")
	}
	listed, readable := false, false
	for _, lang := range languages {
		// Several copies exist, none of them complete: the newest one that
		// has a text for the code wins.
		best := int64(-1)
		for _, dir := range e.dirs {
			parsed, ok := e.readHMS(filepath.Join(dir, "hms_"+lang+"_"+series+".json"), lang)
			text, found := parsed.texts[out.Kind][digits]
			listed, readable = listed || found, readable || ok
			if ok && text != "" && parsed.version > best {
				best, out.Text, out.Language = parsed.version, text, lang
			}
		}
		if best >= 0 {
			return out, nil
		}
	}
	if !readable {
		return ErrorText{}, fmt.Errorf("%w: %w: %s for series %s", ErrNoErrorText, ErrNoSeries, digits, series)
	}
	reason := ErrNoErrorText
	if listed {
		reason = ErrInternalCode
	}
	return ErrorText{}, fmt.Errorf("%w: %s for series %s", reason, digits, series)
}

// readHMS parses one text file, once per modification; a missing or damaged file
// is skipped so that another copy can answer.
func (e *ErrorData) readHMS(path, language string) (hmsTexts, bool) {
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxHMSFile {
		return hmsTexts{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.hms[path]; ok && c.modified.Equal(info.ModTime()) {
		return c.parsed, true
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return hmsTexts{}, false
	}
	parsed, ok := parseHMS(data, language)
	if !ok {
		return hmsTexts{}, false
	}
	if e.hms == nil {
		e.hms = map[string]hmsCache{}
	}
	e.hms[path] = hmsCache{modified: info.ModTime(), parsed: parsed}
	return parsed, true
}

func parseHMS(data []byte, language string) (hmsTexts, bool) {
	var file struct {
		Version int64                                 `json:"ver"`
		Data    map[string]map[string]json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &file) != nil {
		return hmsTexts{}, false
	}
	out := hmsTexts{version: file.Version, texts: map[string]map[string]string{}}
	for section, kind := range map[string]string{"device_hms": KindHMS, "device_error": KindPrintError} {
		var list []struct {
			Code  string  `json:"ecode"`
			Intro *string `json:"intro"`
		}
		if raw, ok := file.Data[section][language]; !ok || json.Unmarshal(raw, &list) != nil {
			continue
		}
		out.texts[kind] = map[string]string{}
		for _, e := range list {
			// Only an entry that has a text field, even a blank one, says
			// anything about its code.
			if e.Intro != nil {
				out.texts[kind][strings.ToUpper(e.Code)] = strings.Join(strings.Fields(*e.Intro), " ")
			}
		}
	}
	return out, true
}
