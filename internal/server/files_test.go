package server

// Which files may be read, written, replaced or deleted, on the printer and on
// this computer.

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sivchari/bambu/bambutest"

	"github.com/sivchari/bambu-mcp/internal/config"
)

// writeFile creates a file on this computer.
func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantContent(t *testing.T, path, want string) {
	t.Helper()

	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Errorf("%s = %q, %v; want %q", path, data, err, want)
	}
}

func mkdir(t *testing.T, path string) string {
	t.Helper()

	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestDownloadFile(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{}, idleP2S())
	h.printer.PutFile("/timelapse/a.mp4", []byte("video"))

	dir := t.TempDir()
	saved := filepath.Join(dir, "a.mp4")
	get := j{"printer_file": "/timelapse/a.mp4", "save_to": dir}

	var out downloadOutput
	h.ok("download_file", get, &out)

	if out.SavedTo != saved || out.Size != 5 {
		t.Errorf("output = %+v", out)
	}

	wantContent(t, saved, "video")

	writeFile(t, saved, "mine")

	second := filepath.Join(dir, "a-2.mp4")
	h.ok("download_file", get, &out)

	if out.SavedTo != second {
		t.Errorf("saved to %s, want %s", out.SavedTo, second)
	}

	wantContent(t, saved, "mine")
	wantContent(t, second, "video")

	h.wantRefusal("download_file", j{"printer_file": "/timelapse/a.mp4", "save_to": "relative.mp4"}, "absolute")
	// As when save_to is left out and there is no Downloads folder.
	h.wantRefusal("download_file", j{"printer_file": "/timelapse/a.mp4", "save_to": filepath.Join(dir, "no")}, "does not exist")
	h.wantRefusal("download_file", j{"printer_file": "/nope.mp4", "save_to": dir}, "no such file")
	h.wantRefusal("list_files", j{"printer_directory": "/../x"}, "path")

	if left, err := os.ReadDir(dir); err != nil || len(left) != 2 {
		t.Errorf("files left behind: %v, %v", left, err)
	}
}

// A file on the printer's stick must not become the server's configuration or a
// file that a shell or another program runs or reads.
func TestDownloadFile_RefusesDangerousTargets(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{}, idleP2S())

	for _, name := range []string{"/printers.json", "/run.sh", "/.cache.jpg", "/shot.jpg", `/a\..\b.jpg`} {
		h.printer.PutFile(name, []byte("evil"))
	}

	before, err := os.ReadFile(h.cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	hidden := mkdir(t, filepath.Join(home, ".ssh"))

	tests := map[string]struct {
		args j
		want string
	}{
		"printers file":      {j{"printer_file": "/printers.json", "save_to": h.cfgPath}, "only"},
		"a script":           {j{"printer_file": "/run.sh", "save_to": home}, "only"},
		"a hidden name":      {j{"printer_file": "/.cache.jpg", "save_to": home}, "hidden"},
		"another extension":  {j{"printer_file": "/shot.jpg", "save_to": filepath.Join(home, "printers.json")}, ".jpg"},
		"a hidden directory": {j{"printer_file": "/shot.jpg", "save_to": hidden}, "hidden directory"},
		"a colon":            {j{"printer_file": "/shot.jpg", "save_to": filepath.Join(home, "a:b.jpg")}, "file name"},
		"a backslash":        {j{"printer_file": `/a\..\b.jpg`, "save_to": home}, "cannot be used"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h.wantRefusal("download_file", tt.args, tt.want)
		})
	}

	wantContent(t, h.cfgPath, string(before))

	for _, dir := range []string{home, hidden} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}

		for _, e := range entries {
			if !e.IsDir() {
				t.Errorf("%s was written in %s", e.Name(), dir)
			}
		}
	}
}

func TestDownloadFile_Links(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege on Windows")
	}

	h := newHarness(t, harnessConfig{}, idleP2S())
	h.printer.PutFile("/shot.jpg", []byte("picture"))

	dir := t.TempDir()
	mine := filepath.Join(dir, "mine.txt")
	writeFile(t, mine, "mine")

	for link, target := range map[string]string{"innocent": mkdir(t, filepath.Join(dir, ".secret")), "shot.jpg": mine} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	h.wantRefusal("download_file", j{"printer_file": "/shot.jpg", "save_to": filepath.Join(dir, "innocent")}, "hidden directory")
	var out downloadOutput
	h.ok("download_file", j{"printer_file": "/shot.jpg", "save_to": dir}, &out)

	if want := filepath.Join(dir, "shot-2.jpg"); out.SavedTo != want {
		t.Errorf("saved to %s, want %s", out.SavedTo, want)
	}

	wantContent(t, mine, "mine")
}

func TestDeleteFile(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: control()}, idleP2S())
	h.printer.PutFile("/old.gcode.3mf", []byte("abc"))

	remove := j{"printer_file": "/old.gcode.3mf"}
	c := h.prepare("delete_file", remove)
	contains(t, c.Message, "/old.gcode.3mf")
	h.printer.untouched(t)

	h.printer.PutFile("/old.gcode.3mf", []byte("something else"))
	h.wantRefusal("delete_file", c.with(remove), "token")
	h.printer.untouched(t)

	h.confirm("delete_file", remove, nil)

	if _, ok := h.printer.File("/old.gcode.3mf"); ok {
		t.Error("not deleted")
	}

	// A removal that got no readable answer may have happened.
	h.printer.PutFile("/old.gcode.3mf", []byte("abc"))
	h.printer.SetFTPReply("DELE", "not a reply")
	c = h.prepare("delete_file", remove)
	h.wantRefusal("delete_file", c.with(remove), "outcome unknown", "remove", "do not retry")

	// Part of a status may leave out that the printer prints this file. The
	// library waits long for the rest, so the time is not real.
	synctest.Test(t, func(t *testing.T) {
		partial := newHarness(t, harnessConfig{options: control()}, idleP2S())
		partial.printer.partial = true
		partial.printer.PutFile("/old.gcode.3mf", []byte("abc"))
		partial.wantRefusal("delete_file", remove, "whole status")
		partial.printer.untouched(t)
	})
}

func TestDeleteFile_RunningJob(t *testing.T) {
	t.Parallel()

	// A state that is not known may be that of a printer that prints.
	unknown := busyP2S()
	unknown.status["gcode_state"] = "INIT"
	// The job of a print is often named after the title of its project, and then
	// no file can be recognized as the one being printed.
	titled := busyP2S()
	titled.status["subtask_name"] = "A title no file has"

	tests := map[string]struct {
		spec fakeSpec
		want string
	}{
		"the file that prints":        {busyP2S(), "is printing"},
		"in an unknown state":         {unknown, "is printing"},
		"when the job cannot be told": {titled, "cannot be told"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, harnessConfig{options: printing()}, tt.spec)
			h.printer.PutFile("/bracket.gcode.3mf", []byte("the job"))

			h.wantRefusal("delete_file", j{"printer_file": "/bracket.gcode.3mf"}, tt.want)
			// The storage of a printer does not tell the cases of a name apart.
			h.wantRefusal("upload_file",
				j{"local_file": write3MF(t, "BRACKET.gcode.3mf", p2sSpec()), "overwrite": true}, tt.want)
			h.wantRefusal("delete_file", j{"printer_file": "/"}, "file")
			h.printer.untouched(t)

			// A video cannot be what is being printed.
			h.printer.PutFile("/timelapse/v.mp4", []byte("video"))
			h.confirm("delete_file", j{"printer_file": "/timelapse/v.mp4"}, nil)
		})
	}
}

// On the FAT file systems of sticks and cards, names that differ in case are one
// file.
func TestUploadFile_AnotherCaseIsTheSameFile(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessConfig{options: printing()}, idleP2S())
	h.printer.PutFile("/Cube.gcode.3mf", []byte("the user's own file"))

	args := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}
	h.wantRefusal("upload_file", args, "already exists")
	h.printer.untouched(t)

	args["overwrite"] = true
	contains(t, h.prepare("upload_file", args).Message, `"/Cube.gcode.3mf" (19 bytes`)
}

func TestStorage_ReadOnly(t *testing.T) {
	t.Parallel()

	// The printer does not print from its internal storage, so a print of a
	// local file needs the stick.
	spec := idleP2S()
	maps.Copy(spec.status, bambutest.StorageFields(3))
	spec.status["fun2"] = "3972"

	h := newHarness(t, harnessConfig{options: printing()}, spec)
	local := j{"local_file": write3MF(t, "cube.gcode.3mf", p2sSpec())}

	h.wantRefusal("upload_file", local, "read-only")
	h.wantRefusal("start_print", local, "read-only")
	h.printer.untouched(t)
}

// ffmpeg has no use for access codes, so it gets none of any printer.
func TestCameraSnapshot_FFmpegEnvironment(t *testing.T) {
	log := filepath.Join(t.TempDir(), "environment")
	t.Setenv(fakeFFmpegEnv, log)
	t.Setenv(config.AccessCodeEnv("another"), "0therC0de")
	t.Setenv("BAMBU_UNRELATED", "kept")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, harnessConfig{options: Options{FFmpegPath: self}}, idleP2S())
	h.wantRefusal("camera_snapshot", nil, "usable picture")

	seen, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("ffmpeg did not run: %v", err)
	}

	if env := string(seen); !strings.Contains(env, "BAMBU_UNRELATED=kept") || strings.Contains(env, "0therC0de") ||
		strings.Contains(env, testCode) {
		t.Errorf("environment = %q", env)
	}
}
