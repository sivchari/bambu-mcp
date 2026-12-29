package server

// Printing through the storage built into a printer, which needs no USB stick.

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/files"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const (
	// internalHistory is where a printer keeps the files uploaded for a print,
	// the only ones whose way of being started is known.
	internalHistory = "/userdata/model/history"
	// maxStem bounds, in bytes, what an uploaded name keeps of the local one.
	maxStem = 80
	// suffixBytes is how much of a hash tells uploads apart.
	suffixBytes = 3
)

// printTarget is where the file of a print and its timelapse go. Its exported
// fields are those a confirmation is bound to.
type printTarget struct {
	Internal bool
	// File is the path on the stick or card, the name under which a local file
	// goes into the internal storage, or the path of a file already there.
	File              string
	InternalTimelapse bool
}

// internalPrintProblem says why the printer cannot print through its internal
// storage, a file that is uploaded with local and one already there otherwise.
func internalPrintProblem(p config.Printer, m bambu.Model, s bambu.Status, local bool) error {
	switch {
	case m.Camera == bambu.CameraJPEG || !s.InternalStorage.Printing:
		return fmt.Errorf("%s does not report that it prints from its internal storage", p.Name)
	case !s.InternalStorage.FileService:
		return fmt.Errorf("%s does not offer the file service that takes files into its internal storage", p.Name)
	case !local && !s.InternalStorage.Models:
		return fmt.Errorf("%s does not let the files in its internal storage be read, so one that is there cannot be "+
			"checked before a print; send the file again with local_file", p.Name)
	default:
		return nil
	}
}

// chooseStorage reports whether a print goes through the internal storage: as
// asked, and otherwise when the stick or card cannot be used and a local file
// can be uploaded instead.
func chooseStorage(p config.Printer, m bambu.Model, s bambu.Status, in startInput) (bool, error) {
	local := in.LocalFile != ""
	external := storageProblem(p, s.Storage, local)
	internal := internalPrintProblem(p, m, s, local)

	switch in.Storage {
	case storageInternal:
		return true, internal
	case storageExternal, "":
	default:
		return false, fmt.Errorf("storage must be %q or %q", storageExternal, storageInternal)
	}

	switch {
	case external == nil:
		return false, nil
	case in.Storage == "" && local && internal == nil:
		return true, nil
	case internal == nil:
		return false, fmt.Errorf("%w. To print through the internal storage instead, set storage to %q", external, storageInternal)
	default:
		return false, external
	}
}

// chooseTimelapse reports whether the timelapse of a print is kept in the
// internal storage: as asked, and otherwise wherever the printer offers it, as
// Bambu Studio chooses.
func chooseTimelapse(p config.Printer, s bambu.Status, in startInput, internalPrint bool) (bool, error) {
	switch {
	case in.TimelapseStorage != "" && !slices.Contains(storageChoices, in.TimelapseStorage):
		return false, fmt.Errorf("timelapse_storage must be %q or %q", storageExternal, storageInternal)
	case !in.Timelapse && in.TimelapseStorage != "":
		return false, errors.New("there is no timelapse to keep: leave timelapse_storage out, or set timelapse")
	case !in.Timelapse:
		return false, nil
	}

	stick := storageProblem(p, s.Storage, true)

	switch {
	case s.InternalStorage.Timelapses && in.TimelapseStorage != storageExternal:
		return true, nil
	case s.InternalStorage.Timelapses:
		return false, stick
	case in.TimelapseStorage == storageInternal:
		return false, fmt.Errorf("%s does not keep timelapse videos in its internal storage", p.Name)
	case stick != nil && internalPrint:
		return false, fmt.Errorf("there is no place for a timelapse of this print, so leave timelapse out: %w", stick)
	default:
		return false, nil
	}
}

// printStorages returns the target of a print apart from its file.
func printStorages(p config.Printer, m bambu.Model, s bambu.Status, in startInput) (t printTarget, err error) {
	if t.Internal, err = chooseStorage(p, m, s, in); err != nil {
		return t, err
	}

	if t.Internal && in.Overwrite {
		return t, errors.New("nothing is replaced in the internal storage, so leave overwrite out")
	}

	t.InternalTimelapse, err = chooseTimelapse(p, s, in, t.Internal)

	return t, err
}

// uploadNames makes the names under which files go into internal storage. A
// name is the same until it is spent, so that a confirmation names what is then
// uploaded, and no two uploads share one.
type uploadNames struct {
	mu    sync.Mutex
	salt  []byte
	spent map[string]int
}

func (n *uploadNames) next(printer, local, sum string) string {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.salt == nil {
		n.salt = make([]byte, sha256.Size)
		// Read never fails.
		_, _ = rand.Read(n.salt)
	}

	hash := sha256.Sum256(fmt.Appendf(slices.Clone(n.salt), "%q %s %d", printer, sum, n.spent[printer]))

	return uploadStem(local) + "-" + hex.EncodeToString(hash[:suffixBytes]) + slicedSuffix
}

func (n *uploadNames) spend(printer string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.spent == nil {
		n.spent = map[string]int{}
	}

	n.spent[printer]++
}

// uploadStem returns what an uploaded name keeps of a local file name, without
// what a path or a URL would read as something else.
func uploadStem(local string) string {
	stem := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\#?%`, r) {
			return '_'
		}

		return r
	}, strings.ToValidUTF8(local[:len(local)-len(slicedSuffix)], "_"))

	for len(stem) > maxStem {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}

	return stem
}

// sameNameProblem says why a print of name from the internal storage must not
// start: the stick or card holds a file of that name, which the printer may
// print instead, or that could not be ruled out.
func (c *core) sameNameProblem(ctx context.Context, p config.Printer, s bambu.Storage, name string) error {
	if s == bambu.StorageNone || s == bambu.StorageAbnormal {
		return nil
	}

	for _, dir := range jobDirs {
		remote := path.Join(dir, name)

		found, err := c.existing(ctx, p, remote)
		if err != nil {
			return fmt.Errorf("whether the USB stick or SD card of %s holds a file of the same name as %s, which the "+
				"printer might print instead, could not be checked: %w", p.Name, quoted(name), err)
		}

		if found != nil {
			return fmt.Errorf("the USB stick or SD card of %s holds %s, a file of the same name, which the printer might "+
				"print instead; remove it from there, or rename the file to print", p.Name, quoted(remote))
		}
	}

	return nil
}

// internalSnapshot copies a file of the internal storage that was uploaded for a
// print.
func (c *core) internalSnapshot(
	ctx context.Context, p config.Printer, storage bambu.InternalStorage, remote string,
) (*snapshot, error) {
	if path.Dir(remote) != internalHistory {
		return nil, fmt.Errorf("from the internal storage only a file that was uploaded for a print, below %s/, is "+
			"started; send %s again with local_file", internalHistory, quoted(remote))
	}

	var size int64

	err := c.emmc(ctx, p, storage, func(client *files.InternalClient) error {
		info, err := client.Stat(ctx, remote)
		if err != nil {
			return fmt.Errorf("looking up %s: %w", quoted(remote), cause(err))
		}

		size = info.Size

		return nil
	})
	if err != nil {
		return nil, err
	}

	if limit := threemf.DefaultLimits().MaxArchiveBytes; size > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", quoted(remote), limit)
	}

	return newSnapshot(remote, func(w io.Writer) (err error) {
		dir, err := os.MkdirTemp("", "bambu-internal-*")
		if err != nil {
			return fmt.Errorf("server: %w", err)
		}

		defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()

		// A download starts over when it is repeated, which w cannot.
		copied := filepath.Join(dir, "file")
		if _, _, err := c.downloadInternal(ctx, p, remote, copied); err != nil {
			return err
		}

		f, err := os.Open(filepath.Clean(copied))
		if err != nil {
			return fmt.Errorf("server: %w", err)
		}

		defer func() { err = errors.Join(err, f.Close()) }()

		if _, err := io.Copy(w, f); err != nil {
			return fmt.Errorf("server: %w", err)
		}

		return nil
	})
}

// md5 returns the MD5 of the copy, which a print from the internal storage names.
func (s *snapshot) md5() (_ string, err error) {
	f, err := os.Open(s.path)
	if err != nil {
		return "", fmt.Errorf("server: %w", err)
	}

	defer func() { err = errors.Join(err, f.Close()) }()

	sum := md5.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", fmt.Errorf("server: %w", err)
	}

	return hex.EncodeToString(sum.Sum(nil)), nil
}

// uploadInternal sends the copy into the internal storage under name.
func (c *core) uploadInternal(
	ctx context.Context, req *mcp.CallToolRequest, p config.Printer, storage bambu.InternalStorage, s *snapshot, name string,
) (err error) {
	file, err := os.Open(s.path)
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}

	defer func() { err = errors.Join(err, file.Close()) }()

	progress := c.uploadProgress(ctx, req, p, s.size)

	c.log.Info("uploading into the internal storage", "printer", p.Name, "file", name, "bytes", s.size)

	err = c.emmc(ctx, p, storage, func(client *files.InternalClient) error {
		// A repeated attempt starts over.
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("server: %w", err)
		}

		// The print names the file by the name and the sum of the copy, which the
		// confirmation was bound to.
		_, err := client.Upload(ctx, name, &progressReader{r: file, report: progress}, s.size)

		return err
	})
	if err != nil {
		return fmt.Errorf("uploading into the internal storage failed: %w", err)
	}

	return nil
}

// awaitStart waits for the printer to begin a print that it accepted.
func (c *core) awaitStart(ctx context.Context, p config.Printer, client *bambu.Client) error {
	begun := func(s bambu.Status) bool { return s.State != "" && s.State.MayBeBusy() }
	began := time.Now()

	if c.awaitStatus(ctx, client, settleTime, begun) {
		c.started.note(p.Name, client.Status())

		return nil
	}

	s := client.Status()

	reports := stateText(s.State)
	if s.PrintError != nil {
		reports += " with error " + s.PrintError.ID
	}

	seen := fmt.Sprintf("has not started: %s later it still reports %s", settleTime, reports)
	// Nothing was waited for when the status could not be read, or the call was
	// given up.
	if time.Since(began) < settleTime {
		seen = "its status could not be read to see whether it started (it last reported " + reports + ")"
	}

	return fmt.Errorf("%s accepted the command but %s. It may have refused the file or its MD5, and it may still "+
		"begin. Check printer_status and camera_snapshot before anything is sent again", p.Name, seen)
}

// startedJobs keeps, for each printer, the last print this server sent, until a
// status shows that it is over. It is kept for that one run only: a later job of
// the same name may print anything.
type startedJobs struct {
	mu   sync.Mutex
	jobs map[string]startedJob
}

type startedJob struct {
	sentPrint
	// plate is that of a print from the internal storage, whose file not every
	// printer lets be read back, and zero for any other.
	plate threemf.Plate
}

// add keeps a print that is about to be sent. takeBack is for one that turns out
// to have been refused: what was kept before it may still start.
func (j *startedJobs) add(printer, file string, plate threemf.Plate, at time.Time) (takeBack func()) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if j.jobs == nil {
		j.jobs = map[string]startedJob{}
	}

	before, had := j.jobs[printer]
	j.jobs[printer] = startedJob{sentPrint: sentPrint{name: file, at: at}, plate: plate}

	return func() {
		j.mu.Lock()
		defer j.mu.Unlock()

		if had {
			j.jobs[printer] = before
		} else {
			delete(j.jobs, printer)
		}
	}
}

// note drops what is kept for a printer once s shows that the print is over.
func (j *startedJobs) note(printer string, s bambu.Status) {
	j.mu.Lock()
	defer j.mu.Unlock()

	job, ok := j.jobs[printer]
	if !ok || !s.Complete || s.ReceivedAt.Before(job.seen) {
		return
	}

	if job.over(s) {
		delete(j.jobs, printer)

		return
	}

	j.jobs[printer] = job
}

// unreported reports whether a print was sent that neither s nor a status before
// it has shown to run.
func (j *startedJobs) unreported(printer string, s bambu.Status) bool {
	j.note(printer, s)

	j.mu.Lock()
	defer j.mu.Unlock()

	job, ok := j.jobs[printer]

	return ok && !job.ran
}

// plateOf returns the plate of the running job when this server started it from
// the internal storage.
func (j *startedJobs) plateOf(printer string, s bambu.Status) (threemf.Plate, bool) {
	j.note(printer, s)

	j.mu.Lock()
	defer j.mu.Unlock()

	job, ok := j.jobs[printer]
	// Plates count from 1.
	if !ok || job.plate.Index == 0 || !job.runs(s) {
		return threemf.Plate{}, false
	}

	if m := plateGcode.FindStringSubmatch(s.Job.File); m != nil && m[1] != fmt.Sprint(job.plate.Index) {
		return threemf.Plate{}, false
	}

	return job.plate, true
}

// sourceText says in a confirmation which file is printed and where it goes.
func sourceText(p config.Printer, s bambu.Status, in startInput, t printTarget, file *snapshot) string {
	switch {
	case t.Internal && in.LocalFile != "":
		why := ""
		if storageProblem(p, s.Storage, true) != nil {
			why = " (there is no usable USB stick or SD card)"
		}

		return quoted(file.name) + " from this computer, uploaded into the internal storage of the printer, not onto a " +
			"USB stick or SD card" + why + ", as " + quoted(t.File) +
			". The printer keeps only a few such uploads and deletes the oldest by itself"
	case t.Internal:
		return quoted(path.Base(t.File)) + " in the internal storage of the printer at " + quoted(t.File)
	case in.LocalFile != "":
		return quoted(file.name) + " from this computer, uploaded as " + quoted(t.File)
	default:
		return quoted(path.Base(t.File)) + " on the printer at " + quoted(t.File)
	}
}
