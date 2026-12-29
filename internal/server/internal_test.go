package server

// The internal storage: printing from it, and remembering the plate of such a
// print, whose file cannot be read back.

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

const (
	// noStick is the aux field of a P2S without a USB stick.
	noStick = "2800004"

	history = "/userdata/model/history/cube.gcode.3mf"
)

// uploadedName is how a file of cube.gcode.3mf is named in the internal storage.
var uploadedName = regexp.MustCompile(`cube-[0-9a-f]{6}\.gcode\.3mf`)

// internalPrinter is a server for a P2S that prints from its internal storage
// and begins the job when it accepts one. fields are added to its status.
func internalPrinter(t *testing.T, options Options, fields j) *harness {
	t.Helper()

	options.AllowPrint = true
	spec := idleP2S()
	maps.Copy(spec.status, fields)

	h := newHarness(t, harnessConfig{options: options}, spec)
	// The simulator answers the project_file and checks it.
	h.printer.setReply(func(c bambutest.Command) ([]bambutest.Report, bool) {
		if c.Name() == "project_file" {
			h.printer.status["gcode_state"], h.printer.status["subtask_name"] = "PREPARE", c.Body["subtask_name"]
		}

		return nil, false
	})

	return h
}

func md5Of(data []byte) string {
	sum := md5.Sum(data)

	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func (f *fake) noSession(t *testing.T) {
	t.Helper()

	if got := f.InternalSessions(); got != 0 {
		t.Errorf("internal sessions = %d", got)
	}
}

func TestStartPrint_WithoutAStickGoesThroughTheInternalStorage(t *testing.T) {
	t.Parallel()

	h := internalPrinter(t, Options{}, j{"aux": noStick})
	local := write3MF(t, "cube.gcode.3mf", p2sSpec())
	start := j{"local_file": local}

	c := h.prepare("start_print", start)
	contains(t, c.Message, "internal storage", "no usable USB stick", "deletes the oldest")
	h.printer.untouched(t)
	var out printOutput
	h.ok("start_print", c.with(start), &out)

	name := uploadedName.FindString(c.Message)
	if name == "" || !out.Accepted || out.PrinterFile != name || out.Storage != "internal" {
		t.Errorf("name = %q, output = %+v", name, out)
	}

	data, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}

	h.printer.wantFields(t, j{
		"url": "brtc://emmc/" + name, "file": name, "subtask_name": strings.TrimSuffix(name, ".gcode.3mf"),
		"md5": md5Of(data), "param": "Metadata/plate_1.gcode",
	})

	if stored, ok := h.printer.InternalFile(bambutest.InternalHistory + "/" + name); !ok || !bytes.Equal(stored, data) {
		t.Errorf("internal storage holds %d bytes under %q", len(stored), name)
	}

	if w := h.printer.writes(); len(w) != 0 {
		t.Errorf("FTP writes = %v", w)
	}

	// The next upload of the same file must not take the place of this one.
	h.printer.set(j{"gcode_state": "FINISH"})
	h.seen(func(s bambu.Status) bool { return s.State == bambu.StateFinish })

	if second := uploadedName.FindString(h.prepare("start_print", start).Message); second == "" || second == name {
		t.Errorf("names = %q and %q", name, second)
	}
}

// An upload that got no answer may be whole or not, so no print is started.
func TestStartPrint_UploadWithoutAnswerStartsNothing(t *testing.T) {
	t.Parallel()

	start := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}

	stick := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	// The reply that confirms the size never comes in a readable form.
	stick.printer.SetFTPReply("SIZE", "not a reply")

	c := stick.prepare("start_print", start)
	stick.wantRefusal("start_print", c.with(start), "no print was started", "outcome unknown", "upload")
	stick.printer.wantSent(t)

	internal := internalPrinter(t, Options{}, j{"aux": noStick})
	// The connection ends after the last piece, which carries the MD5.
	internal.printer.ScriptInternal(func(r bambutest.InternalRequest) (bambutest.InternalAnswer, bool) {
		return bambutest.InternalAnswer{HangUp: true}, r.Req["file_md5"] != nil
	})

	c = internal.prepare("start_print", start)
	internal.wantRefusal("start_print", c.with(start), "no print was started", "outcome unknown", "upload")
	internal.printer.untouched(t)
}

func TestInternalStorage_ListAndDownload(t *testing.T) {
	t.Parallel()

	const lapse = "/userdata/media/timelapse/video_2026-12-20_10-00-00.mp4"

	// What a P2S reports when it offers its timelapse videos.
	h := internalPrinter(t, Options{}, j{"fun": "64039FD1B3FF9CB3", "fun2": "3973"})
	video := bytes.Repeat([]byte("video"), 20_000)
	h.printer.PutInternalFile(lapse, video, time.Time{})

	var listed listFilesOutput
	h.ok("list_files", j{"storage": "internal"}, &listed)

	if len(listed.Entries) != 1 || listed.Entries[0].Path != lapse {
		t.Errorf("entries = %+v", listed.Entries)
	}

	var out downloadOutput
	h.ok("download_file", j{"storage": "internal", "printer_file": lapse, "save_to": t.TempDir()}, &out)

	if data, err := os.ReadFile(out.SavedTo); err != nil || !bytes.Equal(data, video) {
		t.Errorf("%s = %d bytes, %v", out.SavedTo, len(data), err)
	}

	h.printer.ScriptInternal(func(r bambutest.InternalRequest) (bambutest.InternalAnswer, bool) {
		if r.Command != bambutest.InternalDownload {
			return bambutest.InternalAnswer{}, false
		}

		return bambutest.InternalAnswer{Send: r.Reply(2, nil, nil)}, true
	})

	dir := t.TempDir()
	h.wantRefusal("download_file", j{"storage": "internal", "printer_file": lapse, "save_to": dir}, "does not let this be read")

	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("files left behind: %v, %v", left, err)
	}
}

// A file of the internal storage that cannot be read back cannot be checked
// against the printer, so it is not printed.
func TestStartPrint_InternalStorageRefusals(t *testing.T) {
	t.Parallel()

	h := internalPrinter(t, Options{}, nil)

	h.wantRefusal("start_print", j{"printer_file": history, "storage": "internal"}, "cannot be checked")
	h.printer.untouched(t)
	h.printer.noSession(t)
}

// The storage is chosen again after the confirmation and must be the same.
func TestStartPrint_StickRemovedWhileAskingIsNotPrintedAround(t *testing.T) {
	t.Parallel()

	h := internalPrinter(t, Options{}, nil)
	start := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}

	c := h.prepare("start_print", start)
	h.printer.set(j{"aux": noStick})
	h.seen(func(s bambu.Status) bool { return s.Storage == bambu.StorageNone })

	h.wantRefusal("start_print", c.with(start), "token")
	h.printer.untouched(t)
	h.printer.noSession(t)
}

// The printer may look for the name on the stick before the internal storage.
func TestStartPrint_StickHoldsTheNameOfTheUpload(t *testing.T) {
	t.Parallel()

	h := internalPrinter(t, Options{}, nil)
	start := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec()), "storage": "internal"}

	c := h.prepare("start_print", start)
	name := uploadedName.FindString(c.Message)
	h.printer.PutFile("/cache/"+strings.ToUpper(name), []byte("other"))

	h.wantRefusal("start_print", c.with(start), "same name", name)
	h.printer.untouched(t)
	h.printer.noSession(t)
}

func TestStartPrint_FileAlreadyInTheInternalStorage(t *testing.T) {
	t.Parallel()

	// An X2D lets the files of its internal storage be read.
	h := internalPrinter(t, Options{}, j{"fun2": "23973", "aux": noStick})
	data := read3MF(t, p2sSpec())
	h.printer.PutInternalFile(history, data, time.Time{})

	var out printOutput
	contains(t, h.confirm("start_print", j{"printer_file": history, "storage": "internal"}, &out).Message,
		history, "internal storage")

	if out.PrinterFile != history {
		t.Errorf("output = %+v", out)
	}

	h.printer.wantFields(t, j{"url": "brtc://emmc/cube.gcode.3mf", "md5": md5Of(data)})

	h.printer.set(j{"gcode_state": "IDLE"})
	h.seen(func(s bambu.Status) bool { return s.State == bambu.StateIdle })
	h.wantRefusal("start_print", j{"printer_file": "/userdata/model/other/cube.gcode.3mf", "storage": "internal"},
		bambutest.InternalHistory)
}

func TestSkipObjects_OfAPrintFromTheInternalStorage(t *testing.T) {
	t.Parallel()

	h := internalPrinter(t, control(), j{"aux": noStick})
	h.confirm("start_print", j{"local_file": write3MF(t, "cube.gcode.3mf", twoObjects())}, nil)
	name, _ := h.printer.onlySent(t)["subtask_name"].(string)

	h.printer.set(j{"gcode_state": "RUNNING", "subtask_name": name, "gcode_file": "/data/Metadata/plate_1.gcode"})
	h.seen(func(s bambu.Status) bool { return s.State == bambu.StateRunning })

	skip := j{"ids": []int{10, 11}}
	contains(t, h.prepare("skip_objects", skip).Message,
		`"cube" (id 10)`, `"ring" (id 11)`, `Still printed afterwards, 1: "vase" (id 12)`)

	// Another job of the printer is not taken for it.
	h.printer.set(j{"subtask_name": "cube"})
	h.seen(func(s bambu.Status) bool { return s.Job.Name == "cube" })
	contains(t, h.prepare("skip_objects", skip).Message, "unknown")
}

// The plate remembered for a print from the internal storage belongs to that
// run only: a later job of the same name keeps its file protected.
func TestDeleteFile_ALaterJobOfTheSameNameIsProtected(t *testing.T) {
	t.Parallel()

	// A printer that lets its internal model files be read, and has a stick.
	h := internalPrinter(t, control(), j{"fun2": "23973"})

	there := bambutest.InternalHistory + "/Benchy.gcode.3mf"
	h.printer.PutInternalFile(there, read3MF(t, twoObjects()), time.Time{})
	h.confirm("start_print", j{"printer_file": there, "storage": "internal"}, nil)

	h.printer.set(j{"gcode_state": "FINISH", "mc_percent": 100})
	eventually(t, "the end of the print", func() bool {
		h.core.started.mu.Lock()
		defer h.core.started.mu.Unlock()

		_, kept := h.core.started.jobs["desk"]

		return !kept
	})

	// A job named after its project title, printed from a file of another name.
	h.printer.PutFile("/export_0.4mm.gcode.3mf", read3MF(t, p2sSpec()))
	h.printer.set(j{
		"gcode_state": "RUNNING", "subtask_name": "Benchy", "mc_percent": 30, "gcode_file": "/data/Metadata/plate_1.gcode",
	})
	h.seen(func(s bambu.Status) bool { return s.State == bambu.StateRunning })

	h.wantRefusal("delete_file", j{"printer_file": "/export_0.4mm.gcode.3mf"}, "cannot be told")
}
