package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const (
	// maxName caps text that names something: a job, an object, a file.
	maxName = 200
	// maxMessage caps error messages and warnings.
	maxMessage = 2000

	redacted = "[redacted]"
	// Shorter values would match ordinary text; access codes have eight characters.
	minSecret = 4
)

// clean makes text that came from a printer or a file safe to pass on: control
// and formatting characters are removed and the length is capped.
func clean(s string) string { return cleanTo(s, maxName) }

func cleanTo(s string, limit int) string {
	var b strings.Builder

	n := 0

	for _, r := range strings.ToValidUTF8(s, "") {
		switch {
		case r == '\n' || r == '\t':
			r = ' '
		// Formatting characters include the ones that reorder or hide text.
		// U+FFFD stands where a parser already dropped a character.
		case r == utf8.RuneError || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			continue
		}

		if n == limit {
			break
		}

		b.WriteRune(r)

		n++
	}

	return b.String()
}

// quoted returns text of a file or a printer in double quotes, so that it reads
// as data rather than as words of the server: cleaned, cut to maxName, and with
// nothing in it that ends the quotation or passes for its end.
//
// Every such text goes through quoted before it is put into a sentence, unless
// it is one of the words the server knows. Fields of structured output are only
// cleaned: their quotation and their names say what they are.
func quoted(s string) string { return quotedTo(s, maxName) }

// quotedPath is quoted for a path on this computer, which the user needs whole
// and as it would be typed: the backslashes of a Windows path are not doubled.
// Only a path with a double quote, or one that ends in a backslash, is escaped,
// as it could otherwise end the quotation or seem to leave it open.
func quotedPath(s string) string {
	plain := strings.Map(plainQuote, cleanTo(s, maxMessage))
	if strings.Contains(plain, `"`) || strings.HasSuffix(plain, `\`) {
		return quotedTo(s, maxMessage)
	}

	return markCut(`"`+plain+`"`, s, maxMessage)
}

func quotedTo(s string, limit int) string {
	return markCut(strconv.Quote(strings.Map(plainQuote, cleanTo(s, limit))), s, limit)
}

// markCut says after the quotation of s that not all of it is in there.
func markCut(quotation, s string, limit int) string {
	if cleanTo(s, limit) != cleanTo(s, limit+1) {
		return quotation + " (cut short)"
	}

	return quotation
}

// plainQuote replaces the characters that pass for a double quote.
func plainQuote(r rune) rune {
	switch r {
	case '\u02ba', '\u02ee', '\u201c', '\u201d', '\u201e', '\u201f', '\u2033', '\u2036', '\u301d', '\u301e', '\u301f', '\uff02':
		return '\''
	default:
		return r
	}
}

// packagePrefix is how the errors of the packages under the server begin, which
// says nothing to whoever reads them.
var packagePrefix = regexp.MustCompile(`(^|: )(?:(?:bambu|camera|config|discovery|files|server|studio|threemf): )+`)

// libraryText is a message of a library as it leaves the server. The libraries
// quote the words of others with ASCII quotes, which nothing in them may seem
// to close.
func libraryText(s string) string {
	return cleanTo(strings.Map(plainQuote, packagePrefix.ReplaceAllString(s, "$1")), maxMessage)
}

// joined lists names with commas.
func joined[T ~string](values []T) string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}

	return strings.Join(out, ", ")
}

// filamentTypes are the material types that are written as they are.
var filamentTypes = []string{
	"ABS", "ABS-GF", "ABS-S", "ASA", "ASA-AERO", "ASA-CF", "BVOH", "EVA", "HIPS", "PA", "PA-CF", "PA-GF", "PA-S",
	"PA6", "PA6-CF", "PA6-GF", "PA12-CF", "PAHT", "PAHT-CF", "PC", "PC-ABS", "PCTG", "PE", "PE-CF", "PET",
	"PET-CF", "PETG", "PETG-CF", "PETG-GF", "PHA", "PLA", "PLA-AERO", "PLA-CF", "PLA-S", "PP", "PP-CF", "PP-GF",
	"PPA-CF", "PPA-GF", "PPS", "PPS-CF", "PVA", "TPU", "TPU-AMS",
}

// materialText names a material type of a file or a printer.
func materialText(s string) string {
	if s == "" || slices.ContainsFunc(filamentTypes, func(t string) bool { return strings.EqualFold(t, s) }) {
		return s
	}

	return "unknown material " + quoted(s)
}

var hexColor = regexp.MustCompile(`^#?([0-9A-Fa-f]{6})([0-9A-Fa-f]{2})?$`)

// webColor writes a color of a file or a printer as #RRGGBB, with the alpha
// value behind it when the color is not opaque. What is no color is only cleaned.
func webColor(s string) string {
	m := hexColor.FindStringSubmatch(s)
	if m == nil {
		return clean(s)
	}

	if strings.EqualFold(m[2], "FF") {
		m[2] = ""
	}

	return "#" + strings.ToUpper(m[1]+m[2])
}

// colorText names a color of a file or a printer in a sentence.
func colorText(s string) string {
	if s == "" || hexColor.MatchString(s) {
		return webColor(s)
	}

	return "unreadable color " + quoted(s)
}

// plateText names a plate type, which a file may spell as it likes.
func plateText(s string) string {
	if threemf.PlateSetting(s) != "" {
		return s
	}

	return "unknown plate type " + quoted(s)
}

// stateText names the state a printer reports for its job.
func stateText(s bambu.State) string {
	switch s {
	case bambu.StateIdle, bambu.StatePrepare, bambu.StateRunning, bambu.StatePause,
		bambu.StateFinish, bambu.StateFailed, bambu.StateSlicing:
		return string(s)
	default:
		return quoted(string(s))
	}
}

// flowText names the flow type of a nozzle.
func flowText(s string) string {
	switch {
	case s == "":
		return "unknown"
	case slices.Contains(flowTypes, bambu.Flow(s)):
		return s
	default:
		return quoted(s)
	}
}

// nozzleMaterialText names what a nozzle is made of.
func nozzleMaterialText(s string) string {
	if _, ok := nozzleHardness[strings.TrimPrefix(s, "high_flow_")]; ok || s == "" {
		return s
	}

	return quoted(s)
}

// rewriteStrings returns a decoded JSON value with value applied to every string
// and key to every key.
func rewriteStrings(v any, value, key func(string) string) any {
	switch t := v.(type) {
	case string:
		return value(t)
	case []any:
		for i := range t {
			t[i] = rewriteStrings(t[i], value, key)
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[key(k)] = rewriteStrings(e, value, key)
		}

		return out
	}

	return v
}

// redactor removes access codes from everything that leaves the server.
type redactor struct {
	mu      sync.RWMutex
	secrets []string
}

func (r *redactor) add(secret string) {
	if len(secret) < minSecret {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if !slices.Contains(r.secrets, secret) {
		r.secrets = append(r.secrets, secret)
	}
}

func (r *redactor) scrub(s string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, secret := range r.secrets {
		s = strings.ReplaceAll(s, secret, redacted)
	}

	return s
}

// found reports whether data holds one of the access codes.
func (r *redactor) found(data []byte) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return slices.ContainsFunc(r.secrets, func(s string) bool { return bytes.Contains(data, []byte(s)) })
}

// scrubbed returns v with the access codes removed from its strings.
func scrubbed[T any](r *redactor, v T) (T, error) {
	var zero T

	data, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}

	if !r.found(data) {
		return v, nil
	}

	var decoded any

	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()

	if err := d.Decode(&decoded); err != nil {
		return zero, err
	}

	if data, err = json.Marshal(rewriteStrings(decoded, r.scrub, r.scrub)); err != nil {
		return zero, err
	}

	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		return zero, err
	}

	return out, nil
}

// redactingHandler removes access codes from log records.
type redactingHandler struct {
	next    slog.Handler
	secrets *redactor
}

// Enabled reports whether the wrapped handler logs at level.
func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle scrubs the message and the attributes of the record.
func (h *redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, h.secrets.scrub(r.Message), r.PC)

	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.attr(a))

		return true
	})

	return h.next.Handle(ctx, out)
}

// WithAttrs returns a handler with the scrubbed attributes.
func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	scrubbedAttrs := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		scrubbedAttrs[i] = h.attr(a)
	}

	return &redactingHandler{next: h.next.WithAttrs(scrubbedAttrs), secrets: h.secrets}
}

// WithGroup returns a handler that writes into the group.
func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{next: h.next.WithGroup(name), secrets: h.secrets}
}

func (h *redactingHandler) attr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()

	if v.Kind() == slog.KindString || v.Kind() == slog.KindAny {
		return slog.String(a.Key, h.secrets.scrub(v.String()))
	}

	if v.Kind() != slog.KindGroup {
		return slog.Attr{Key: a.Key, Value: v}
	}

	group := v.Group()
	out := make([]slog.Attr, len(group))

	for i, g := range group {
		out[i] = h.attr(g)
	}

	return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
}
