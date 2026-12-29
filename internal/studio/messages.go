package studio

import (
	"fmt"
	"strconv"
	"strings"
)

// exitReasons says what the return codes of Bambu Studio's command line mean,
// which are the CLI_ constants of its libslic3r/Utils.hpp. Codes that nothing
// returns, or only options that are never passed here, have no entry.
var exitReasons = map[int]string{
	-1:   "Bambu Studio could not get ready to run on this computer; see whether its window opens",
	-2:   "Bambu Studio turned down what it was asked to do; try again without extras such as copies, rotation or a filament per object",
	-3:   "a file that Bambu Studio was told to read was not there; see that the model is still in its place and try again",
	-5:   "one of the presets was of no use to Bambu Studio; choose another, or open a preset of your own in the window and save it again",
	-6:   "Bambu Studio could not make sense of the model; export it again from the program it came from",
	-7:   "the file or a preset is meant for another kind of 3D printing, such as resin; use settings for a filament printer",
	-13:  "the model was sliced but the result could not be saved; see that the disk has room",
	-16:  "the project is set up for another printer and cannot be moved to this one; change its printer in the Studio window and save it",
	-17:  "the process preset is not made for this printer and nozzle; pick one that is listed for them",
	-18:  "a setting has a value that is not allowed, asked for here or kept in the file; check the changed settings and the filament colors",
	-19:  "the file still holds a post-processing script, which cannot run here: delete it from the process settings in the Studio window and save",
	-21:  "no way was found to lay everything out on the plate: fewer copies or a smaller size may fit, or keep the file's own layout",
	-24:  "the project comes from a newer Bambu Studio than the one installed; update the installed one",
	-50:  "a plate had nothing it could print: it is empty, or no object lies wholly within the space the printer has; check sizes and places",
	-51:  "Bambu Studio found that the settings and the objects do not go together; the log says where",
	-52:  "an object hangs over the edge of the plate; move it, shrink it, or let the objects be arranged",
	-61:  "a filament must not be printed on this plate type; choose another plate type or filament",
	-63:  "printing the objects one after another, the print head would strike a finished one; space them further apart, or print them layer by layer",
	-64:  "objects get in each other's way on the plate; move them apart or let them be arranged",
	-66:  "none of the nozzles can be given one of the filaments; choose another filament for it",
	-68:  "a filament is set to a nozzle that cannot print it; set it to the other one in the Studio window, or choose another filament",
	-100: "the slicing stopped part way, for example at a layer with nothing to print; the log may say where",
	-101: "two toolpaths cross, often where the prime tower stands too close: move them apart or let the objects be arranged",
	-102: "a nozzle would have to print on a part of the bed that it does not reach; move the object, or give its filament to the other nozzle",
	-103: "this plate type does not allow one of the filaments at the bottom of a print; use another plate type",
	-104: "something would be printed off the plate, perhaps support, a brim, the skirt or the prime tower; move the objects inward",
	-105: "something would be printed where the printer goes to check for filament wrapped around the nozzle; move it away from there",
}

// warningText says what a warning key of a sliced file means, and returns ""
// for no key and for the keys about timelapse that ordinary slices carry.
func warningText(key string) string {
	switch key {
	case "", "not_generate_timelapse", "not_support_traditional_timelapse":
		return ""
	case "smooth_timelapse_without_prime_tower":
		return "With smooth timelapse the nozzle leaves the print at every layer, and without a prime tower what oozes meanwhile can spoil it: " +
			"switch the prime tower on, or choose the traditional timelapse."
	}
	return "Slicer warning (text from the file): " + quoteWords(key)
}

// SliceError is Bambu Studio's refusal to slice. It matches ErrSliceFailed.
type SliceError struct {
	Code    int    // the command line's return code; 0 when unknown
	Reason  string // what the code means
	Message string // Studio's own error text
	Detail  []string
}

// Error describes the failure with everything Studio said about it. Studio's
// words are quoted: they can repeat names from the file that was sliced.
func (e *SliceError) Error() string {
	var b strings.Builder
	b.WriteString(ErrSliceFailed.Error())
	b.WriteString(": ")
	b.WriteString(e.Reason)
	if e.Code != 0 {
		fmt.Fprintf(&b, " (code %d)", e.Code)
	}
	if e.Message != "" {
		b.WriteString("; Bambu Studio says: " + quoteWords(e.Message))
	}
	for i, line := range e.Detail {
		if i == 0 {
			b.WriteString("; log: ")
		} else {
			b.WriteString(" | ")
		}
		b.WriteString(quoteWords(line))
	}
	return b.String()
}

// maxWords bounds the runes of one quoted line.
const maxWords = 300

// quoteWords returns a line of the program in quotes it cannot close.
func quoteWords(s string) string {
	if r := []rune(s); len(r) > maxWords {
		s = string(r[:maxWords]) + "..."
	}
	return strconv.Quote(s)
}

// Unwrap makes errors.Is match ErrSliceFailed.
func (e *SliceError) Unwrap() error { return ErrSliceFailed }

// crashed reports whether a process ended without choosing its exit status.
// Unix has no status for a process that a signal ended. Windows reports the
// exception instead, such as 0xC0000005, which read as a signed 32-bit number
// lies far below every return code.
func crashed(status int) bool { return status < 0 || int32(uint32(status)) < -255 }

// codeOfExit returns the return code that a process exit status stands for, and
// whether exitReasons knows it. Unix keeps the low byte of the code, Windows all
// 32 bits.
func codeOfExit(status int) (int, bool) {
	code := int(int32(uint32(status)))
	if code > 0 {
		// Every code lies in -255..-1.
		code -= 256
	}
	_, ok := exitReasons[code]
	return code, ok
}
