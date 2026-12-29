package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/sivchari/bambu"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/server"
)

// Values of a printer report.
const (
	yes           = "yes"
	no            = "no"
	notChecked    = "not checked"
	unknown       = "unknown"
	notApplicable = "not applicable"
	verified      = "verified"
	mismatch      = "mismatch"
	notVerified   = "not verified"
	accepted      = "accepted"
	rejected      = "rejected"
	missing       = "missing"
	on            = "on"
	off           = "off"
)

type printerReport struct {
	Name          string   `json:"name"`
	Host          string   `json:"host"`
	Serial        string   `json:"serial"`
	Model         string   `json:"model"`
	Reachable     string   `json:"reachable"`
	Certificate   string   `json:"certificate"`
	AccessCode    string   `json:"access_code"`
	Firmware      string   `json:"firmware"`
	DeveloperMode string   `json:"developer_mode"`
	Camera        string   `json:"camera"`
	Liveview      string   `json:"liveview"`
	Storage       string   `json:"storage"`
	Problems      []string `json:"problems,omitempty"`
	Notes         []string `json:"notes,omitempty"`
}

type studioReport struct {
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
}

type ffmpegReport struct {
	// Path is empty when ffmpeg was not found.
	Path     string   `json:"path,omitempty"`
	NeededBy []string `json:"needed_by,omitempty"`
}

type report struct {
	Version  string          `json:"version"`
	Config   string          `json:"config"`
	Printers []printerReport `json:"printers"`
	Studio   studioReport    `json:"bambu_studio"`
	FFmpeg   ffmpegReport    `json:"ffmpeg"`
	// Problems are those that do not belong to one printer.
	Problems []string `json:"problems"`
	OK       bool     `json:"ok"`
}

// diagnose is the check command: it reports what the server would find, without
// changing anything.
func (a *app) diagnose(ctx context.Context, args []string) error {
	var asJSON bool

	fs := a.flagSet("check")
	fs.BoolVar(&asJSON, "json", false, "")

	var o server.Options

	if err := a.parseServer(fs, args, &o); err != nil {
		return err
	}

	file, err := config.Load(o.ConfigPath)
	if err != nil {
		return fmt.Errorf("%w; fix or move that file", err)
	}

	r := a.inspect(ctx, o, file)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check: %w", err)
	}

	if asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)

		if err := enc.Encode(r); err != nil {
			return fmt.Errorf("write the report: %w", err)
		}
	} else {
		a.printReport(r)
	}

	if !r.OK {
		return errReported
	}

	return nil
}

func (a *app) inspect(ctx context.Context, o server.Options, file *config.File) report {
	r := report{
		Version:  a.Version,
		Config:   o.ConfigPath,
		Printers: make([]printerReport, len(file.Printers)),
		Problems: []string{},
	}

	var wg sync.WaitGroup

	for i, p := range file.Printers {
		wg.Go(func() { r.Printers[i] = a.inspectPrinter(ctx, p) })
	}

	wg.Wait()

	if len(file.Printers) == 0 {
		r.Problems = append(r.Problems, "No printers are configured. Run \"bambu-mcp setup\".")
	}

	executable, version, err := a.studioVersion(ctx, o.StudioPath)
	r.Studio = studioReport{Path: executable, Version: version}

	if err != nil {
		r.Problems = append(r.Problems, fmt.Sprintf("%v. Without Bambu Studio, slicing does not work.", err))
	}

	for _, p := range file.Printers {
		if p.BambuModel().Camera == bambu.CameraRTSP {
			r.FFmpeg.NeededBy = append(r.FFmpeg.NeededBy, p.Name)
		}
	}

	path, err := a.lookPath(cmp.Or(o.FFmpegPath, "ffmpeg"))
	if err == nil {
		r.FFmpeg.Path = path
	} else if len(r.FFmpeg.NeededBy) > 0 {
		r.Problems = append(r.Problems, fmt.Sprintf("ffmpeg was not found (%v); the camera of %s needs it. "+
			"Install ffmpeg, or name it with --ffmpeg.", err, strings.Join(r.FFmpeg.NeededBy, ", ")))
	}

	r.OK = len(r.Problems) == 0 &&
		!slices.ContainsFunc(r.Printers, func(p printerReport) bool { return len(p.Problems) > 0 })

	return r
}

func (a *app) inspectPrinter(ctx context.Context, p config.Printer) printerReport {
	m := p.BambuModel()
	r := printerReport{
		Name: p.Name, Host: p.Host, Serial: p.Serial, Model: m.Name,
		Reachable: notChecked, Certificate: notChecked, AccessCode: notChecked,
		Firmware: unknown, DeveloperMode: unknown, Camera: m.Camera.String(), Liveview: unknown, Storage: unknown,
	}

	if m.Camera == bambu.CameraJPEG {
		r.Liveview = notApplicable
	}

	if !m.Known() {
		r.Notes = append(r.Notes, "This model is not known: the server only reads from it and has no camera support.")
	}

	if p.Insecure {
		r.Notes = append(r.Notes, "Certificate verification is off for this printer (\"insecure\" in the printers file).")
	}

	if err := p.Validate(); err != nil {
		r.Problems = append(r.Problems, fmt.Sprintf("%v. Fix the entry in the printers file.", err))

		return r
	}

	code, err := config.AccessCode(p)
	if err != nil {
		r.AccessCode = missing
		r.Problems = append(r.Problems, fmt.Sprintf("%v. Running \"bambu-mcp setup\" stores it.", err))

		return r
	}

	m, status, err := a.readStatus(ctx, p, code)

	certificate := verified
	if p.Insecure {
		certificate = notVerified
	}

	// How far the connection got.
	switch {
	case err == nil || errors.Is(err, bambu.ErrNoReply):
		r.Reachable, r.Certificate, r.AccessCode = yes, certificate, accepted
	case errors.Is(err, bambu.ErrAccessCode):
		r.Reachable, r.Certificate, r.AccessCode = yes, certificate, rejected
	case errors.Is(err, bambu.ErrCertificate):
		r.Reachable, r.Certificate = yes, mismatch
	case errors.Is(err, bambu.ErrUnreachable):
		r.Reachable = no
	}

	switch {
	case errors.Is(err, bambu.ErrAccessCode):
		r.Problems = append(r.Problems, explain(err)+" Run \"bambu-mcp setup\" to store the new one.")
	case err != nil:
		r.Problems = append(r.Problems, explain(err))
	default:
		r.status(m, status)
	}

	return r
}

// status records what a connected printer reported.
func (r *printerReport) status(m bambu.Model, s bambu.Status) {
	r.Firmware = cmp.Or(printable(s.FirmwareVersion), unknown)
	r.DeveloperMode = s.DeveloperMode.String()

	switch s.DeveloperMode {
	case bambu.DeveloperModeOff:
		// Reading works without it.
		r.Notes = append(r.Notes, developerModeOffText)
	case bambu.DeveloperModeUnknown:
		note := "The printer does not say whether Developer Mode is on; control may be refused."
		if since := m.DeveloperModeSince; since != "" {
			note += " The " + m.Name + " asks for it from firmware " + since + " on."
		}

		r.Notes = append(r.Notes, note)
	case bambu.DeveloperModeOn:
	}

	if m.Camera == bambu.CameraRTSP {
		switch {
		case s.LiveView == nil:
		case !*s.LiveView:
			r.Liveview = off
			r.Problems = append(r.Problems,
				"The camera is off: enable \"LAN Mode Liveview\" in the settings on the printer's screen.")
		default:
			r.Liveview = on
		}
	}

	r.Storage = s.Storage.String()

	// Status and camera work without storage, so none of this is a problem.
	switch s.Storage {
	case bambu.StorageNone, bambu.StorageAbnormal:
		note, which := "There is no USB stick or SD card in the printer. ", "one"
		if s.Storage == bambu.StorageAbnormal {
			note, which = "The printer reports its USB stick or SD card as abnormal. ", "a working one"
		}

		// The models with the JPEG camera offer nothing of an internal storage,
		// whatever they report.
		internal := m.Camera != bambu.CameraJPEG

		if internal && s.InternalStorage.Printing && s.InternalStorage.FileService {
			note += "Listing its files and uploading to it need " + which + ". Prints can still be started: " +
				"start_print with local_file puts the file into the printer's internal storage instead."
		} else {
			note += "Listing its files, uploading to it and starting prints need " + which + "."
		}

		if internal && len(s.InternalStorage.Kinds()) > 0 {
			note += ` What the printer keeps in its internal storage can be read with list_files and storage "internal".`
		}

		r.Notes = append(r.Notes, note)
	case bambu.StorageReadOnly:
		r.Notes = append(r.Notes, "The printer's USB stick or SD card is read-only, so nothing can be uploaded to it.")
	case bambu.StorageUnknown, bambu.StorageNormal:
	}

	// Only a P2S has been tried on hardware.
	switch {
	case m.Known() && m.NozzleRack:
		r.Notes = append(r.Notes, "Starting a print on this model has not been tried on hardware: the server does it "+
			"only with --allow-untried, and otherwise the sliced file is opened in Bambu Studio.")
	case m.Known() && m.Name != "P2S":
		r.Notes = append(r.Notes, "Starting a print on this model has not been tried on hardware.")
	}
}

// printable drops what could disturb a terminal from a text the printer sent.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}

		return r
	}, s)
}

func (a *app) printReport(r report) {
	a.printf("bambu-mcp %s, printers file %s\n", r.Version, r.Config)

	problems := len(r.Problems)

	for _, p := range r.Printers {
		a.printf("\n%s (%s, serial %s)\n", p.Name, p.Host, p.Serial)

		for _, row := range [][2]string{
			{"reachable", p.Reachable},
			{"certificate", p.Certificate},
			{"access code", p.AccessCode},
			{"model", p.Model},
			{"firmware", p.Firmware},
			{"developer mode", p.DeveloperMode},
			{"camera", p.Camera},
			{"liveview", p.Liveview},
			{"storage", p.Storage},
		} {
			a.printf("  %-16s %s\n", row[0], row[1])
		}

		for _, text := range p.Problems {
			a.printf("  problem: %s\n", text)
		}

		for _, text := range p.Notes {
			a.printf("  note: %s\n", text)
		}

		problems += len(p.Problems)
	}

	studio := unknown
	if r.Studio.Path != "" {
		studio = fmt.Sprintf("%s (%s)", cmp.Or(r.Studio.Version, "version unknown"), r.Studio.Path)
	}

	ffmpeg := cmp.Or(r.FFmpeg.Path, "not found")
	if len(r.FFmpeg.NeededBy) > 0 {
		ffmpeg += " (needed by " + strings.Join(r.FFmpeg.NeededBy, ", ") + ")"
	} else {
		ffmpeg += " (no configured printer needs it)"
	}

	a.printf("\n%-16s %s\n", "Bambu Studio", studio)
	a.printf("%-16s %s\n", "ffmpeg", ffmpeg)

	for _, text := range r.Problems {
		a.printf("problem: %s\n", text)
	}

	if problems == 0 {
		a.printf("\nNo problems.\n")
	} else {
		a.printf("\nProblems: %d\n", problems)
	}
}
