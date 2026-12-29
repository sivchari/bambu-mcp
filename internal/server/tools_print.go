package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/files"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const slicedSuffix = ".gcode.3mf"

type uploadInput struct {
	Printer     string `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	LocalFile   string `json:"local_file" jsonschema:"absolute path of a .gcode.3mf on this computer"`
	PrinterFile string `json:"printer_file,omitempty" jsonschema:"path to write on the printer (default / and the file name)"`
	Overwrite   bool   `json:"overwrite,omitempty" jsonschema:"write over a file that the printer already has; needs the user's confirmation"`
	Token       string `json:"confirmation_token,omitempty" jsonschema:"replacing only: from the first call, only after the user agreed"`
}

type uploadOutput struct {
	outcome

	PrinterFile string   `json:"printer_file,omitempty"`
	Size        int64    `json:"size"`
	Notes       []string `json:"notes,omitempty"`
}

type startInput struct {
	Printer     string       `json:"printer,omitempty" jsonschema:"printer name; may be omitted with one printer"`
	LocalFile   string       `json:"local_file,omitempty" jsonschema:"absolute path of a .gcode.3mf to upload and print"`
	PrinterFile string       `json:"printer_file,omitempty" jsonschema:"a .gcode.3mf already on the printer"`
	Plate       int          `json:"plate,omitempty" jsonschema:"plate to print; may be omitted when one plate is sliced"`
	Filaments   []trayChoice `json:"filaments,omitempty" jsonschema:"which tray feeds which filament; one not named here gets a tray with its material and the closest color"`

	AcceptMaterialMismatch bool `json:"accept_material_mismatch,omitempty" jsonschema:"allow a named tray with another material, only if the user wants that"`
	Overwrite              bool `json:"overwrite,omitempty" jsonschema:"with local_file: write over the printer's file of that name"`

	Timelapse bool `json:"timelapse,omitempty"`

	BedLeveling     string `json:"bed_leveling,omitempty" jsonschema:"default on; auto, on models that offer it, lets the printer decide"`
	FlowCalibration string `json:"flow_calibration,omitempty" jsonschema:"default off; auto as for bed_leveling"`

	VibrationCalibration bool `json:"vibration_calibration,omitempty"`
	FirstLayerInspection bool `json:"first_layer_inspection,omitempty" jsonschema:"X1 series only"`

	Storage          string `json:"storage,omitempty" jsonschema:"where the file is printed from; default external (USB stick or SD card), or internal for a local_file when there is no usable one"`
	TimelapseStorage string `json:"timelapse_storage,omitempty" jsonschema:"with timelapse: where it is kept; default internal where the printer offers it"`

	Token string `json:"confirmation_token,omitempty" jsonschema:"from the first call, only after the user agreed"`
}

type startResult struct {
	outcome

	PrinterFile  string       `json:"printer_file,omitempty"`
	Storage      string       `json:"storage,omitempty"`
	Plate        int          `json:"plate,omitempty"`
	PrintMinutes int          `json:"print_minutes,omitempty"`
	Grams        float64      `json:"filament_grams,omitempty"`
	Filaments    []assignment `json:"filaments,omitempty"`
}

func (c *core) addPrintTools() {
	addTool(c, toolSpec{
		name: "upload_file", title: "Upload a sliced file", effect: destroys,
		description: "Copy a .gcode.3mf sliced for this printer to its storage. Does not start it. " +
			"Replacing a file needs overwrite and the user's confirmation.",
	}, c.uploadFile)

	addTool(c, toolSpec{
		name: "start_print", title: "Start a print", effect: destroys,
		description: "Start a print from a local .gcode.3mf (local_file) or one on the printer (printer_file). " +
			"Checks the printer, the file and the filaments first and needs the user's confirmation; " +
			"the printer heats and moves as soon as it starts, so the user has to have looked that the plate is empty. " +
			"Without a usable USB stick or SD card " +
			"a local_file goes through the printer's internal storage, on printers that print from there.",
		enums: map[string][]string{"bed_leveling": {"on", "off", "auto"}, "flow_calibration": {"on", "off", "auto"}, "storage": storageChoices, "timelapse_storage": storageChoices},
	}, c.startPrint)
}

// snapshot is a private copy of a sliced file, so that what was checked is what
// gets sent.
type snapshot struct {
	path string
	size int64
	sum  string
	// name is how the user knows the file.
	name string
	dir  string
}

func (s *snapshot) remove() error {
	if err := os.RemoveAll(s.dir); err != nil {
		return fmt.Errorf("server: removing the temporary copy: %w", err)
	}

	return nil
}

// project reads the copy. Errors name the file as the user knows it.
func (s *snapshot) project(ctx context.Context) (*threemf.Project, error) {
	p, err := threemf.OpenContext(ctx, s.path)
	if err != nil {
		if stopped := ctx.Err(); stopped != nil {
			return nil, fmt.Errorf("reading %s: %w", quoted(s.name), stopped)
		}

		return nil, fmt.Errorf("reading %s: %s", quoted(s.name), strings.ReplaceAll(err.Error(), s.path, "the file"))
	}

	return p, nil
}

// newSnapshot fills a temporary file with what fill writes.
func newSnapshot(name string, fill func(io.Writer) error) (_ *snapshot, err error) {
	dir, err := os.MkdirTemp("", "bambu-print-*")
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}

	s := &snapshot{path: filepath.Join(dir, "file"+slicedSuffix), name: name, dir: dir}

	defer func() {
		if err != nil {
			err = errors.Join(err, s.remove())
		}
	}()

	f, err := os.OpenFile(filepath.Clean(s.path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}

	sum := sha256.New()
	fillErr := fill(io.MultiWriter(f, sum))

	info, statErr := f.Stat()
	if err := errors.Join(fillErr, statErr, f.Close()); err != nil {
		return nil, err
	}

	s.size, s.sum = info.Size(), hex.EncodeToString(sum.Sum(nil))

	return s, nil
}

func localSnapshot(name string) (*snapshot, error) {
	if !filepath.IsAbs(name) {
		return nil, errors.New("local_file must be an absolute path")
	}

	file := filepath.Clean(name)
	if !strings.HasSuffix(strings.ToLower(file), slicedSuffix) {
		return nil, fmt.Errorf("local_file must be a sliced %s file", slicedSuffix)
	}

	limit := threemf.DefaultLimits().MaxArchiveBytes

	return newSnapshot(filepath.Base(file), func(w io.Writer) (err error) {
		source, err := os.Open(file)
		if err != nil {
			return fmt.Errorf("opening local_file: %w", err)
		}

		defer func() { err = errors.Join(err, source.Close()) }()

		info, err := source.Stat()
		if err != nil {
			return fmt.Errorf("local_file: %w", err)
		}

		if !info.Mode().IsRegular() || info.Size() > limit {
			return fmt.Errorf("local_file must be a file of at most %d bytes", limit)
		}

		if _, err := io.Copy(w, io.LimitReader(source, limit)); err != nil {
			return fmt.Errorf("reading local_file: %w", err)
		}

		return nil
	})
}

func (c *core) printerSnapshot(ctx context.Context, p config.Printer, remote string) (*snapshot, error) {
	return newSnapshot(remote, func(w io.Writer) error {
		return c.files(ctx, p, func(client *files.Client) error {
			entry, err := statFile(ctx, client, remote)
			if err != nil {
				return err
			}

			if limit := threemf.DefaultLimits().MaxArchiveBytes; entry.Size > limit {
				return fmt.Errorf("%s is larger than %d bytes", quoted(remote), limit)
			}

			if _, err := client.Download(ctx, remote, w); err != nil {
				return fmt.Errorf("downloading %s: %w", quoted(remote), cause(err))
			}

			return nil
		})
	})
}

// printerFile is what of a file on the printer a confirmation is bound to. Its
// exported fields are those the digest of a state includes.
type printerFile struct {
	Name     string
	Size     int64
	Modified time.Time
	IsDir    bool
	// shown is Modified as the user is shown it.
	shown string
}

// existing returns a file on the printer, or nil when there is none. A file
// whose name differs only in case counts: USB sticks and SD cards are mostly
// FAT or exFAT, where it is the same file.
func (c *core) existing(ctx context.Context, p config.Printer, remote string) (*printerFile, error) {
	var found *printerFile

	err := c.files(ctx, p, func(client *files.Client) error {
		entry, err := client.Stat(ctx, remote)
		if errors.Is(err, fs.ErrNotExist) {
			entry, err = otherCase(ctx, client, remote)
		}

		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("looking up %s: %w", quoted(remote), cause(err))
		}

		found = &printerFile{
			Name: path.Base(entry.Path), Size: entry.Size, Modified: entry.ModTime, IsDir: entry.IsDir,
			shown: "at an unknown time",
		}
		if shown := c.shownModTime(p, entry); !shown.IsZero() {
			found.shown = shown.Format(timeLayout)
		}

		return nil
	})

	return found, err
}

// otherCase looks for a file whose name is that of remote in another case, and
// fails with fs.ErrNotExist without one.
func otherCase(ctx context.Context, client *files.Client, remote string) (files.Info, error) {
	entries, err := client.ReadDir(ctx, path.Dir(remote))
	if err != nil {
		return files.Info{}, err
	}

	for _, e := range entries {
		if strings.EqualFold(path.Base(e.Path), path.Base(remote)) {
			return e, nil
		}
	}

	return files.Info{}, fs.ErrNotExist
}

// progressReader reports how much of r has been sent. An upload reads again only
// after it has sent what the last read returned, so each read reports the total
// before it.
type progressReader struct {
	r      io.Reader
	read   int64
	report func(sent int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	p.report(p.read)

	n, err := p.r.Read(b)
	p.read += int64(n)

	return n, err
}

// upload sends the copy to the printer and reports how far it is.
func (c *core) upload(ctx context.Context, req *mcp.CallToolRequest, p config.Printer, s *snapshot, remote string) (err error) {
	file, err := os.Open(s.path)
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}

	defer func() { err = errors.Join(err, file.Close()) }()

	progress := c.uploadProgress(ctx, req, p, s.size)

	c.log.Info("uploading", "printer", p.Name, "file", remote, "bytes", s.size)

	return c.files(ctx, p, func(client *files.Client) error {
		if _, err := client.Upload(ctx, remote, &progressReader{r: file, report: progress}, s.size); err != nil {
			return fmt.Errorf("uploading %s failed, a partial file may be on the printer: %w", quoted(remote), cause(err))
		}

		return nil
	})
}

// uploadProgress tells the client how much of an upload of size bytes is sent.
func (c *core) uploadProgress(
	ctx context.Context, req *mcp.CallToolRequest, p config.Printer, size int64,
) func(sent int64) {
	token := req.Params.GetProgressToken()
	last := int64(0)
	step := max(size/20, 1)

	return func(sent int64) {
		if token == nil || (sent-last < step && sent != size) || sent == last {
			return
		}

		last = sent

		err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token, Progress: float64(sent), Total: float64(size),
			Message: c.secrets.scrub("Uploading to " + p.Name),
		})
		if err != nil {
			c.log.Debug("progress notification", "error", err)
		}
	}
}

// replaceProblem says why the file at remote must not be written over: it is the
// running job, or overwrite was not asked for. It returns nil when entry is nil,
// as there is then nothing to replace.
func replaceProblem(p config.Printer, s bambu.Status, remote string, entry *printerFile, overwrite bool) error {
	switch {
	case entry == nil:
		return nil
	case entry.IsDir:
		return fmt.Errorf("%s is a directory on %s", quoted(remote), p.Name)
	case printingFile(s, remote):
		return fmt.Errorf("%s is printing %s, so it is not replaced", p.Name, quoted(remote))
	case !overwrite:
		return fmt.Errorf("%s already exists on %s; set overwrite to replace it, "+
			"or name it as printer_file in start_print to print what is there", quoted(remote), p.Name)
	default:
		return nil
	}
}

// uploadState is what a confirmation to replace a file on a printer is bound to.
type uploadState struct {
	Replaces *printerFile
	Sum      string
}

func (c *core) uploadFile(
	ctx context.Context, req *mcp.CallToolRequest, in uploadInput,
) (_ *mcp.CallToolResult, out uploadOutput, err error) {
	p, err := c.printerNamed(in.Printer)
	if err != nil {
		return nil, out, err
	}

	file, err := localSnapshot(in.LocalFile)
	if err != nil {
		return nil, out, err
	}

	defer func() { err = errors.Join(err, file.remove()) }()

	remote, err := printerPath(cmp.Or(in.PrinterFile, "/"+file.name))
	if err != nil {
		return nil, out, err
	}

	if !strings.HasSuffix(strings.ToLower(remote), slicedSuffix) {
		return nil, out, fmt.Errorf("the path on the printer must be a sliced %s file", slicedSuffix)
	}

	project, err := file.project(ctx)
	if err != nil {
		return nil, out, err
	}

	m := p.BambuModel()
	if !m.Known() {
		return nil, out, fmt.Errorf("the model of %s is unknown, so whether the file fits cannot be checked; "+
			"set \"model\" in the printers file", p.Name)
	}

	plates := slices.DeleteFunc(slices.Clone(project.Plates), func(plate threemf.Plate) bool { return !plateSliced(plate) })
	if len(plates) == 0 {
		return nil, out, errors.New("the file is not sliced; slice it with slice_model")
	}

	if err := modelMismatch(p, m, project); err != nil {
		return nil, out, err
	}

	defer c.lockTransfers(p.Name)()

	_, status, err := c.fresh(ctx, p)
	if err != nil {
		return nil, out, err
	}

	if !status.Complete {
		return nil, out, fmt.Errorf("nothing was uploaded: %s has not sent its whole status yet", p.Name)
	}

	if err := storageProblem(p, status.Storage, true); err != nil {
		if internalPrintProblem(p, m, status, true) == nil {
			err = fmt.Errorf("%w. start_print can print the file through the internal storage without one", err)
		}

		return nil, out, fmt.Errorf("nothing was uploaded: %w", err)
	}

	// Plates that the installed nozzles cannot print are refused, and what could
	// not be compared is noted. A printer with a nozzle rack changes its nozzles
	// during a print.
	if m.NozzleRack || status.Rack != nil {
		out.Notes = []string{"The nozzles were not compared: this printer takes them from a rack."}
	} else {
		for _, plate := range plates {
			if err := nozzleMismatch(p, m, status, plate); err != nil {
				return nil, out, err
			}

			flow, err := flowWarnings(p, m, status, plate)
			if err != nil {
				return nil, out, err
			}

			for _, w := range flow {
				if !slices.Contains(out.Notes, w) {
					out.Notes = append(out.Notes, w)
				}
			}
		}
	}

	entry, err := c.existing(ctx, p, remote)
	if err != nil {
		return nil, out, err
	}

	if err := replaceProblem(p, status, remote, entry, in.Overwrite); err != nil {
		return nil, out, err
	}

	if entry != nil {
		if err := c.unidentifiedJobProblem(ctx, p, status, remote); err != nil {
			return nil, out, err
		}
	}

	if entry != nil || answering(req, in.Token) {
		old := "a file that is no longer there"
		if entry != nil {
			old = fmt.Sprintf("%s (%d bytes, modified %s)",
				quoted(path.Join(path.Dir(remote), entry.Name)), entry.Size, entry.shown)
		}

		token := in.Token
		in.Printer, in.PrinterFile, in.Token = p.Name, remote, ""

		waiting, err := c.approve(req, approvalRequest{
			tool: "upload_file", printer: p.Name, args: in, token: token,
			state: uploadState{Replaces: entry, Sum: file.sum},
			summary: fmt.Sprintf("Replace a file on printer %s:\n%s\nwith %s from this computer (%d bytes). "+
				"The old file is lost.", p.Name, old, quoted(file.name), file.size),
		})
		if err != nil {
			return nil, uploadOutput{}, err
		}

		if waiting != nil {
			out.outcome = waiting.output

			return waiting.result, out, nil
		}
	}

	if err := c.upload(ctx, req, p, file, remote); err != nil {
		return nil, out, err
	}

	// Confirmations about this printer's files no longer describe it.
	c.confirm.invalidate(p.Name)

	out.outcome = outcome{Printer: p.Name, Accepted: true, Message: "Copied the file to " + quoted(remote) + ". Nothing was started."}
	out.PrinterFile, out.Size = clean(remote), file.size

	return nil, out, nil
}

// choices are the words that a calibration before a print is asked for with.
var choices = map[string]bambu.Choice{"on": bambu.ChoiceOn, "off": bambu.ChoiceOff, "auto": bambu.ChoiceAuto}

// startProblem says why the printer must not or cannot be started now, or nil.
// A printer with a nozzle rack is started only with untried.
func startProblem(p config.Printer, m bambu.Model, s bambu.Status, untried bool) error {
	if !m.Known() {
		return fmt.Errorf("the model of %s is unknown; set \"model\" in the printers file", p.Name)
	}

	bySerial, known := bambu.ModelBySerial(p.Serial)

	if m.NozzleRack || s.Rack != nil || (known && bySerial.NozzleRack) {
		switch {
		case !untried:
			return fmt.Errorf("prints on %s (%s) are not started from here: it takes nozzles from a rack, and doing that "+
				"is not confirmed on hardware. Use open_in_bambu_studio and let the user send the file, or, only if the "+
				"user wants to try it, restart the server with "+untriedHelp, p.Name, m.Name)
		case !m.NozzleRack:
			return fmt.Errorf("%s reports a nozzle rack, which a %s does not have; use open_in_bambu_studio", p.Name, m.Name)
		}
	}

	if known && bySerial.ID != m.ID {
		return fmt.Errorf("the printers file says %s is a %s, but its serial number belongs to a %s; correct the file", p.Name, m.Name, bySerial.Name)
	}

	if !s.Complete {
		return fmt.Errorf("%s has not sent its whole status yet, so the file cannot be checked against it", p.Name)
	}

	// The library refuses a busy printer too, but only once the file was read.
	switch s.State {
	case bambu.StateIdle, bambu.StateFinish, bambu.StateFailed:
	default:
		return fmt.Errorf("%s reports %s; a print is started only when it is idle, finished or failed", p.Name, stateText(s.State))
	}

	if s.DeveloperMode == bambu.DeveloperModeOff {
		return fmt.Errorf("%s does not accept a print from here because %s", p.Name, developerModeHelp)
	}

	return nil
}

// developerModeFirmware says what the printer's firmware means for Developer
// Mode, and nothing when no release note does.
func developerModeFirmware(m bambu.Model, firmware string) string {
	since := m.DeveloperModeSince

	// Versions of one layout, such as 01.05.00.00, compare as text.
	switch {
	case since == "" || len(firmware) != len(since):
		return ""
	case firmware < since:
		return fmt.Sprintf(" This firmware, %s, is older than %s, which first asked for it.", firmware, since)
	default:
		return fmt.Sprintf(" From firmware %s on, the %s refuses it unless Developer Mode is on (on the printer: LAN Only "+
			"mode, then Developer Mode); this one runs %s.", since, m.Name, firmware)
	}
}

// printJob is the command that starts plan from the file at t.
func printJob(in startInput, plan printPlan, t printTarget, file *snapshot) (bambu.PrintJob, error) {
	timelapse := bambu.TimelapseOff

	switch {
	case in.Timelapse && t.InternalTimelapse:
		timelapse = bambu.TimelapseInternal
	case in.Timelapse:
		timelapse = bambu.TimelapseExternal
	}

	extruders := map[int]bool{}
	for _, f := range plan.plate.Filaments {
		extruders[f.NozzleID] = true
	}

	job := bambu.PrintJob{
		File: bambu.ExternalPrintFile(t.File), Plate: plan.plate.Index,
		Filaments: printSlots(plan.project, plan.assignments),
		Timelapse: timelapse, VibrationCalibration: in.VibrationCalibration,
		BedLeveling: choices[cmp.Or(in.BedLeveling, "on")], FlowCalibration: choices[cmp.Or(plan.flowCalibration, "off")],
		FirstLayerInspection: in.FirstLayerInspection, ExtrudersUsed: len(extruders),
	}

	if !t.Internal {
		return job, nil
	}

	sum, err := file.md5()
	if err != nil {
		return job, err
	}

	job.File = bambu.InternalPrintFile(path.Base(t.File), sum)

	return job, nil
}

// printPlan is a print that passed every check.
type printPlan struct {
	plate       threemf.Plate
	project     *threemf.Project
	assignments []assignment
	warnings    []string
	// slicing is set for a printer with a nozzle rack.
	slicing *bambu.RackSlicing
	// flowCalibration is whether the flow is calibrated: asked for, and of use.
	flowCalibration string
}

// planPrint checks the file against the printer as it is now. untried
// allows the sources that are not confirmed.
func planPrint(
	p config.Printer, m bambu.Model, s bambu.Status, project *threemf.Project, in startInput, untried bool,
) (printPlan, error) {
	plan := printPlan{project: project}

	var err error
	if plan.plate, err = choosePlate(project, in.Plate); err != nil {
		return plan, err
	}

	if err := modelMismatch(p, m, project); err != nil {
		return plan, err
	}

	// The nozzles of a rack printer are compared hotend by hotend, by the
	// library.
	if m.NozzleRack {
		slicing, err := rackSlicing(plan.plate)
		if err != nil {
			return plan, err
		}

		plan.slicing = &slicing
		plan.warnings = append(plan.warnings, rackWarning)
	} else {
		if plan.plate.DynamicNozzleMap {
			return plan, errors.New("the plate lets the printer move filaments between its nozzles while it prints; " +
				"only Bambu Studio can start that, as it asks the printer where each filament goes. To print from here, " +
				"slice it again with \"Enable smart filament assign\" off, which Bambu Studio turns on for a printer " +
				"with a filament switcher")
		}

		if err := nozzleMismatch(p, m, s, plan.plate); err != nil {
			return plan, err
		}

		// Bambu Studio warns too where the plate and the printer disagree on a
		// filament switcher.
		switch {
		case s.FilamentSwitcher && !plan.plate.ForSwitcher:
			plan.warnings = append(plan.warnings, "The file was not sliced for a filament switcher, which this printer "+
				"has: slice it again if the print looks wrong.")
		case !s.FilamentSwitcher && plan.plate.ForSwitcher:
			plan.warnings = append(plan.warnings, "The file was sliced for a filament switcher, but no filament switcher "+
				"is installed: slice it again for this printer.")
		}

		if note := switcherNote(s); note != "" {
			plan.warnings = append(plan.warnings, strings.TrimSpace(note))
		}

		flow, err := flowWarnings(p, m, s, plan.plate)
		if err != nil {
			return plan, err
		}

		plan.warnings = append(plan.warnings, flow...)
	}

	mapping := &mapper{
		printer: p, model: m, status: s, acceptMismatch: in.AcceptMaterialMismatch, untried: untried,
	}
	if plan.assignments, err = mapping.mapTrays(plan.plate, in.Filaments); err != nil {
		return plan, err
	}

	var lite []string

	for _, a := range plan.assignments {
		if a.Slot.Kind() == bambu.SlotAMSLite {
			lite = append(lite, fmt.Sprintf("%d for slot %d", firstTrayOfLite+a.Slot.Tray(), a.Slot.Tray()+1))
		}
	}

	if len(lite) > 0 {
		plan.warnings = append(plan.warnings, "Printing from the AMS lite of an A2L is not tried on "+
			"hardware. Its trays are sent as Bambu Studio numbers them ("+strings.Join(lite, ", ")+"), but another "+
			"program sends 0 to 3 instead: if the firmware reads them that way, another spool feeds. Check that the "+
			"right color comes out and stop the print if not; wait_for_print and printer_status warn when the printer "+
			"names another tray.")
	}

	if w := modeWarning(p, s); w != "" {
		plan.warnings = append(plan.warnings, w)
	}

	if s.DeveloperMode == bambu.DeveloperModeUnknown {
		plan.warnings = append(plan.warnings, "Whether Developer Mode is on is unknown; the printer may refuse the print."+
			developerModeFirmware(m, clean(s.FirmwareVersion)))
	}

	plan.warnings = append(plan.warnings, mapping.warnings...)

	plan.flowCalibration = in.FlowCalibration
	// Whether a filament's flow can be calibrated goes by the material in its
	// tray and the id in the file.
	calibrates := func(a assignment) bool { return m.CalibratesFlowOf(a.sliced.FilamentID, a.TrayType) }
	if (in.FlowCalibration == "on" || in.FlowCalibration == "auto") &&
		!slices.ContainsFunc(plan.assignments, calibrates) {
		plan.flowCalibration = "off"
		plan.warnings = append(plan.warnings,
			"Flow calibration was switched off: Bambu Studio does not run it for any filament this plate uses.")
	}

	// What the slicer wrote about the plate into the file is repeated.
	for i, w := range plan.plate.Warnings {
		if i == maxSlicerWarnings {
			plan.warnings = append(plan.warnings, fmt.Sprintf("And %d more slicer warnings in the file.",
				len(plan.plate.Warnings)-maxSlicerWarnings))

			break
		}

		plan.warnings = append(plan.warnings, "Slicer warning (text from the file): "+quoted(w.Message))
	}

	plan.warnings = append(plan.warnings, layerWarnings(plan.plate)...)

	if plan.plate.Outside {
		plan.warnings = append(plan.warnings, "An object reaches beyond the plate.")
	}

	return plan, nil
}

// maxSlicerWarnings bounds how many warnings of a file are spelled out.
const maxSlicerWarnings = 8

// startState is what of the printer and the files a confirmation of a start is
// bound to. Two of them are compared by their JSON, so what can differ between
// two looks at a printer is exported.
type startState struct {
	State     bambu.State
	Job       jobState
	Developer bambu.DeveloperMode
	Diameters []float64
	// NozzleTypes are the material and flow type of the installed nozzles.
	NozzleTypes []string
	Rack        *bambu.Rack
	// Alerts are the open door and errors the user is told of.
	Alerts      []string
	Assignments []assignment
	File        string
	Replaces    *printerFile
	Target      printTarget
	// Print.File has no field that encodes: File and Target bind it.
	Print bambu.PrintJob
}

// preparedPrint is a print that passed every check against the printer as it was
// then.
type preparedPrint struct {
	client *bambu.Client
	status bambu.Status
	plan   printPlan
	state  startState
	// send starts state.Print.
	send func(context.Context) error
}

// readPrint returns the file of a print from the internal storage or not, its
// path on the printer and the file that it would replace there.
type readPrint func(s bambu.Status, internal bool) (file *snapshot, remote string, replaces *printerFile, err error)

// prepare looks at the printer and works out the print of the file that read
// returns. What a confirmation shows and what is then sent both come from here.
func (c *core) prepare(ctx context.Context, p config.Printer, in startInput, read readPrint) (preparedPrint, error) {
	var none preparedPrint

	client, status, err := c.fresh(ctx, p)
	if err != nil {
		return none, err
	}

	// The printer is looked at before any file is read or written.
	m := client.Model()

	if err := startProblem(p, m, status, c.options.AllowUntried); err != nil {
		return none, err
	}

	if in.FirstLayerInspection && !m.InspectsFirstLayer {
		return none, fmt.Errorf("a %s has no first layer inspection; leave first_layer_inspection out", m.Name)
	}

	// "auto" is refused on a model that does not decide this itself.
	var unsupported []error
	if in.BedLeveling == "auto" && !m.AutoCalibrates {
		unsupported = append(unsupported, fmt.Errorf("a %s cannot decide this itself, so bed_leveling \"auto\" is not "+
			"offered; use on or off", m.Name))
	}

	if in.FlowCalibration == "auto" && !m.AutoCalibrates {
		unsupported = append(unsupported, fmt.Errorf("a %s cannot decide this itself, so flow_calibration \"auto\" is not "+
			"offered; use on or off", m.Name))
	}

	if err := errors.Join(unsupported...); err != nil {
		return none, err
	}

	// Where the print and its timelapse go; the file's path follows below.
	target, err := printStorages(p, m, status, in)
	if err != nil {
		return none, err
	}

	file, remote, replaces, err := read(status, target.Internal)
	if err != nil {
		return none, err
	}

	project, err := file.project(ctx)
	if err != nil {
		return none, err
	}

	plan, err := planPrint(p, m, status, project, in, c.options.AllowUntried)
	if err != nil {
		return none, err
	}

	target.File = remote

	// Only a P2S has been tried on hardware. A nozzle rack has a warning of its
	// own.
	if m.Name != "P2S" && plan.slicing == nil {
		plan.warnings = append(plan.warnings, "Starting a print from here has been tried on a P2S only, not on the "+
			m.Name+": watch the start.")
	}

	job, err := printJob(in, plan, target, file)
	if err != nil {
		return none, err
	}

	// The plan has refused by now what only the switch allows.
	job.AllowUntried = c.options.AllowUntried
	send := func(ctx context.Context) error { return client.StartPrint(ctx, job) }

	// A filament change or an upgrade, which the state does not show, is refused
	// here too. A printer with a nozzle rack is checked by planning the print,
	// which asks it, so that comes after everything else that could refuse.
	if plan.slicing == nil {
		if err := client.DryRun().StartPrint(ctx, job); err != nil {
			return none, err
		}
	} else {
		rack, err := c.planRack(ctx, client, p, status, job, &plan)
		if err != nil {
			return none, err
		}

		send = rack.Start
	}

	state := startState{
		State: status.State, Job: c.jobOf(p.Name, status), Developer: status.DeveloperMode, Rack: status.Rack,
		Alerts: c.alerts(p, status), Assignments: plan.assignments, File: file.sum, Replaces: replaces,
		Target: target, Print: job,
	}

	for _, n := range status.Nozzles {
		state.Diameters = append(state.Diameters, n.Diameter)
		state.NozzleTypes = append(state.NozzleTypes, n.Material+" "+string(n.Flow))
	}

	return preparedPrint{client: client, status: status, plan: plan, state: state, send: send}, nil
}

// startSummary says what a start will do, what needs a look first.
func startSummary(
	p config.Printer, m bambu.Model, s bambu.Status, job bambu.PrintJob, plan printPlan, heat heating, source string,
) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Start a print on %s (%s).\nFile: %s\n", p.Name, m.Name, source)

	if len(plan.warnings) > 0 {
		b.WriteString("Warnings:\n")

		for _, w := range plan.warnings {
			fmt.Fprintf(&b, "  - %s\n", w)
		}
	}

	fmt.Fprintf(&b, "Plate %d", plan.plate.Index)

	if plan.plate.Name != "" {
		b.WriteString(" " + quoted(plan.plate.Name))
	}

	minutes := int(plan.plate.PrintTime.Round(time.Minute) / time.Minute)

	about := fmt.Sprintf("%dm", minutes)
	if minutes >= 60 {
		about = fmt.Sprintf("%dh%dm", minutes/60, minutes%60)
	}

	fmt.Fprintf(&b, ": about %s, %.1f g.\nFilament:\n", about, plan.plate.WeightGrams)

	for _, a := range plan.assignments {
		fmt.Fprintf(&b, "  %d: %s %s from %s (%s %s), %.1f g, %s",
			a.Filament, materialText(a.Type), colorText(a.Color), a.From, materialText(a.TrayType), colorText(a.TrayColor),
			a.Grams, heat.nozzle[a.Filament])

		if a.Hotend != "" {
			fmt.Fprintf(&b, ", printed by %s", a.Hotend)
		}

		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "%s\n", heat.bedAndChamber)

	onOff := map[bool]string{true: "on", false: "off"}

	// Where the printer has the choice, it is said where a timelapse is kept.
	timelapse := onOff[job.Timelapse != bambu.TimelapseOff]
	if job.Timelapse != bambu.TimelapseOff && s.InternalStorage.Timelapses {
		timelapse = "on, kept on the USB stick or SD card"
		if job.Timelapse == bambu.TimelapseInternal {
			timelapse = "on, kept in the internal storage"
		}
	}

	fmt.Fprintf(&b, "Bed leveling %s, timelapse %s, flow calibration %s, vibration calibration %s, first layer inspection %s.\n",
		job.BedLeveling, timelapse, job.FlowCalibration,
		onOff[job.VibrationCalibration], onOff[job.FirstLayerInspection])

	// The question about the plate names the type the file was sliced for.
	plate := plan.plate.BedType

	switch {
	case plate == "":
		b.WriteString("Is the plate clear?")
	case threemf.PlateSetting(plate) != "":
		b.WriteString("Is the plate clear and is the " + plate + " installed?")
	default:
		b.WriteString("The file names an " + plateText(plate) + " (text from the file): check that the installed plate " +
			"suits it.\nIs the plate clear?")
	}

	return b.String()
}

// startSource reads the file the arguments name. remote is where it is, or goes,
// on the printer; through the internal storage a local file goes under a name of
// its own.
func (c *core) startSource(
	ctx context.Context, p config.Printer, s bambu.Status, in startInput, internal bool,
) (file *snapshot, remote string, err error) {
	if in.LocalFile != "" {
		if file, err = localSnapshot(in.LocalFile); err != nil {
			return nil, "", err
		}

		if internal {
			return file, c.names.next(p.Name, file.name, file.sum), nil
		}

		if remote, err = printerPath("/" + file.name); err != nil {
			return nil, "", errors.Join(err, file.remove())
		}

		return file, remote, nil
	}

	if remote, err = printerPath(in.PrinterFile); err != nil {
		return nil, "", err
	}

	if !strings.HasSuffix(strings.ToLower(remote), slicedSuffix) {
		return nil, "", fmt.Errorf("printer_file must be a sliced %s file", slicedSuffix)
	}

	if internal {
		file, err = c.internalSnapshot(ctx, p, s.InternalStorage, remote)
	} else {
		file, err = c.printerSnapshot(ctx, p, remote)
	}

	if err != nil {
		return nil, "", err
	}

	return file, remote, nil
}

func (c *core) startPrint(
	ctx context.Context, req *mcp.CallToolRequest, in startInput,
) (_ *mcp.CallToolResult, out startResult, err error) {
	p, err := c.printerNamed(in.Printer)
	if err != nil {
		return nil, out, err
	}

	if (in.LocalFile == "") == (in.PrinterFile == "") {
		return nil, out, errors.New("give exactly one of local_file and printer_file")
	}

	defer c.lockTransfers(p.Name)()

	var file *snapshot

	defer func() {
		if file != nil {
			err = errors.Join(err, file.remove())
		}
	}()

	approved, err := c.prepare(ctx, p, in, func(s bambu.Status, internal bool) (*snapshot, string, *printerFile, error) {
		read, remote, err := c.startSource(ctx, p, s, in, internal)
		if err != nil {
			return nil, "", nil, err
		}

		file = read

		// A print from the internal storage writes over nothing, but is refused
		// while the stick or card holds a file of its name.
		if internal {
			return file, remote, nil, c.sameNameProblem(ctx, p, s.Storage, path.Base(remote))
		}

		if in.LocalFile == "" {
			return file, remote, nil, nil
		}

		replaces, err := c.existing(ctx, p, remote)
		if err == nil {
			err = replaceProblem(p, s, remote, replaces, in.Overwrite)
		}

		return file, remote, replaces, err
	})
	if err != nil {
		return nil, out, fmt.Errorf("no print was started: %w", err)
	}

	m, status, plan, state := approved.client.Model(), approved.status, approved.plan, approved.state
	remote := state.Target.File

	source := sourceText(p, status, in, state.Target, file)
	if state.Replaces != nil {
		source += fmt.Sprintf("\nThis will replace %s (%d bytes, modified %s), which is lost.",
			quoted(path.Join(path.Dir(remote), state.Replaces.Name)), state.Replaces.Size, state.Replaces.shown)
	}

	// What can hurt the printer or a person comes first.
	heat := heatingOf(m, status, plan)
	plan.warnings = slices.Concat(state.Alerts, heat.warnings, abrasionWarnings(p, status, plan), plan.warnings)
	if c.started.unreported(p.Name, status) {
		plan.warnings = slices.Insert(plan.warnings, 0, "A print was already sent to this printer, which has not "+
			"reported it yet and may still start it: look at the printer before you send another.")
	}

	storage := storageExternal
	if state.Target.Internal {
		storage = storageInternal
	}

	out = startResult{
		outcome: outcome{Printer: p.Name, Warnings: plan.warnings}, PrinterFile: clean(remote), Storage: storage,
		Plate:        plan.plate.Index,
		PrintMinutes: int(plan.plate.PrintTime.Round(time.Minute) / time.Minute),
		Grams:        plan.plate.WeightGrams, Filaments: plan.assignments,
	}

	token := in.Token
	in.Printer, in.Token = p.Name, ""

	waiting, err := c.approve(req, approvalRequest{
		tool: "start_print", printer: p.Name, args: in, state: state, token: token,
		summary: startSummary(p, m, status, state.Print, plan, heat, source),
	})
	if err != nil {
		return nil, startResult{}, err
	}

	if waiting != nil {
		waiting.output.Warnings = plan.warnings
		out.outcome = waiting.output

		return waiting.result, out, nil
	}

	sent, err := c.uploadAndStart(ctx, req, p, in, approved, file)
	if err != nil {
		return nil, startResult{}, err
	}

	job := state.Print
	out.Accepted = true
	out.Message = fmt.Sprintf("%s accepted the start of plate %d of %s. It is only now preparing, and can still fail: "+
		"follow it with wait_for_print, camera_snapshot or printer_status.", p.Name, job.Plate, quoted(path.Base(remote)))

	if slices.ContainsFunc(job.Filaments, untriedSlot) {
		c.compareTrays(ctx, sent, p, job, &out.outcome)
	}

	return nil, out, nil
}

// uploadAndStart carries out an approved start and returns the connection the
// job was sent on. An error says what was left on the printer.
func (c *core) uploadAndStart(
	ctx context.Context, req *mcp.CallToolRequest, p config.Printer, in startInput, approved preparedPrint,
	file *snapshot,
) (*bambu.Client, error) {
	t := approved.state.Target

	// A local file goes first to the storage it is printed from. The unknown
	// outcome an upload can have is not that of a print.
	switch {
	case in.LocalFile == "":
	case !t.Internal:
		if err := c.upload(ctx, req, p, file, t.File); err != nil {
			return nil, fmt.Errorf("no print was started: %w", err)
		}
	default:
		err := c.uploadInternal(ctx, req, p, approved.status.InternalStorage, file, t.File)
		// Whatever becomes of this upload, the next one has another name.
		c.names.spend(p.Name)

		if err != nil {
			return nil, fmt.Errorf("no print was started: %w", err)
		}
	}

	client, err := c.sendPrint(ctx, p, in, approved, file)

	switch {
	case err == nil || in.LocalFile == "":
		return client, err
	case t.Internal:
		return nil, fmt.Errorf("%w. The file was uploaded into the internal storage as %s", err, quoted(t.File))
	default:
		return nil, fmt.Errorf("%w. The file was uploaded to %s", err, quoted(t.File))
	}
}

// compareTrays waits for the printer to name the trays of a job that was just
// started and says how they compare with what was asked.
func (c *core) compareTrays(
	ctx context.Context, client *bambu.Client, p config.Printer, job bambu.PrintJob, out *outcome,
) {
	// Waited for is a source named for every filament that was asked from a slot.
	named := c.awaitStatus(ctx, client, readBack, func(s bambu.Status) bool {
		if s.Job.Name != job.Name() || !s.State.MayBeBusy() {
			return false
		}

		for i, want := range job.Filaments {
			if want == bambu.UnusedSlot || outside(want) {
				continue
			}

			if i >= len(s.JobSlots) || s.JobSlots[i] != want {
				return false
			}
		}

		return true
	})
	warnings := c.trays.observe(p.Name, c.jobs.current(p.Name, client.Status()))
	out.Warnings = append(out.Warnings, warnings...)
	c.trays.tell(p.Name, warnings)

	switch {
	case len(warnings) > 0:
	case named:
		out.Message += " The printer names the trays that were asked for; it has not fed them yet, " +
			"and wait_for_print warns if another one does."
	default:
		out.Warnings = append(out.Warnings, "The printer has not said yet which tray it feeds from; follow the print with "+
			"wait_for_print or printer_status, which warn about another tray.")
	}
}

// sendPrint looks at the printer once more and starts the job only when nothing
// that was confirmed has changed. It returns the connection the job was sent on.
func (c *core) sendPrint(
	ctx context.Context, p config.Printer, in startInput, approved preparedPrint, file *snapshot,
) (*bambu.Client, error) {
	now, err := c.prepare(ctx, p, in, func(bambu.Status, bool) (*snapshot, string, *printerFile, error) {
		return file, approved.state.Target.File, approved.state.Replaces, nil
	})
	if err != nil {
		return nil, fmt.Errorf("the print was not started: %w", err)
	}

	if digest(now.state) != digest(approved.state) {
		return nil, errors.New("the print was not started: the printer changed after the confirmation; check it and ask the user again")
	}

	client, status, job := now.client, now.status, now.state.Print

	c.log.Info("starting a print", "printer", p.Name, "file", job.File.Path(), "plate", job.Plate)

	// Kept before the command, whose outcome may stay unknown.
	var plate threemf.Plate
	if job.File.Internal() {
		plate = now.plan.plate
	}

	takeBack := c.started.add(p.Name, job.File.Path(), plate, status.ReceivedAt)

	// Recorded before sending: a command whose outcome is unknown may have run.
	c.trays.expect(p.Name, status, job.Name(), job.Filaments...)

	if err := now.send(ctx); err != nil {
		// Only a command that got no reply may still start the print.
		if !errors.Is(err, bambu.ErrNoReply) {
			takeBack()
		}

		if errors.Is(err, bambu.ErrRackCheck) {
			return nil, fmt.Errorf("no print was started on %s: %w. Resolve it, or use open_in_bambu_studio", p.Name, err)
		}

		return nil, c.explain(p, err)
	}

	if job.File.Internal() {
		if err := c.awaitStart(ctx, p, client); err != nil {
			return nil, err
		}
	}

	return client, nil
}
