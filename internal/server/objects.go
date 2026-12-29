package server

// Which objects of the running print a skip leaves, read from the sliced file on
// the printer's storage when it can be told which file is printing.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/files"

	"github.com/sivchari/bambu-mcp/internal/config"
	"github.com/sivchari/bambu-mcp/internal/threemf"
)

const (
	// maxObjectsFile is the largest file that is downloaded during a print to
	// name its objects, and objectsTimeout the longest that may take.
	maxObjectsFile = 200 << 20
	objectsTimeout = time.Minute

	// maxNamed bounds how many objects a confirmation names.
	maxNamed = 10
)

// jobDirs are the directories of the storage that hold the files of prints.
var jobDirs = []string{"/", "/cache"}

// plateGcode is how a report names the G-code of the plate being printed.
var plateGcode = regexp.MustCompile(`(?:^|/)plate_([0-9]{1,4})\.gcode$`)

var errUnknownObjects = errors.New("the file being printed cannot be told")

// jobFiles lists the model files of the storage that the running job may be, in
// the directories dirs.
func (c *core) jobFiles(ctx context.Context, p config.Printer, s bambu.Status, dirs []string) ([]string, error) {
	var out []string

	// The G-code of a plate has the same name in every job.
	if plateGcode.MatchString(s.Job.File) {
		s.Job.File = ""
	}

	err := c.files(ctx, p, func(client *files.Client) error {
		for _, dir := range dirs {
			entries, err := client.ReadDir(ctx, dir)

			switch {
			case errors.Is(err, fs.ErrNotExist):
				continue
			case err != nil:
				return fmt.Errorf("listing %s: %w", quoted(dir), cause(err))
			}

			for _, e := range entries {
				if name := path.Base(e.Path); !e.IsDir && isModelFile(name) && printingFile(s, name) {
					out = append(out, path.Join(dir, name))
				}
			}
		}

		return nil
	})

	slices.Sort(out)

	return slices.Compact(out), err
}

// unidentifiedJobProblem says why the model file at remote must not be deleted
// or replaced now: a job runs whose own file is not found on the storage, so it
// may be that one. A job is often named after the title of its project rather
// than after its file.
func (c *core) unidentifiedJobProblem(ctx context.Context, p config.Printer, s bambu.Status, remote string) error {
	if !s.State.MayBeBusy() || !isModelFile(remote) {
		return nil
	}

	// A job this server started from the internal storage has a name of its own,
	// which [printingFile] protects.
	if _, ok := c.started.plateOf(p.Name, s); ok {
		return nil
	}

	found, err := c.jobFiles(ctx, p, s, append(slices.Clone(jobDirs), "/model", path.Dir(remote)))
	if err != nil {
		return err
	}

	if len(found) == 0 {
		return fmt.Errorf("%s is printing, and which file it prints cannot be told (the job is called %s and no file "+
			"of that name is there), so %s is left alone until the print ends", p.Name, quoted(s.Job.Name), quoted(remote))
	}

	return nil
}

// isModelFile reports whether a printer could be printing the file.
func isModelFile(name string) bool {
	ext := strings.ToLower(path.Ext(name))

	return ext == ".3mf" || ext == ".gcode"
}

// printingPlate reads the plate being printed from the printer's storage, or
// returns the one of a print that was started through the internal storage.
func (c *core) printingPlate(ctx context.Context, p config.Printer, s bambu.Status) (plate threemf.Plate, err error) {
	if started, ok := c.started.plateOf(p.Name, s); ok {
		return started, nil
	}

	ctx, cancel := context.WithTimeout(ctx, objectsTimeout)
	defer cancel()

	found, err := c.jobFiles(ctx, p, s, jobDirs)
	if err != nil {
		return plate, err
	}

	if len(found) != 1 || !strings.HasSuffix(strings.ToLower(found[0]), slicedSuffix) {
		return plate, errUnknownObjects
	}

	entry, err := c.existing(ctx, p, found[0])
	if err != nil {
		return plate, err
	}

	if entry == nil || entry.Size > maxObjectsFile {
		return plate, errUnknownObjects
	}

	file, err := c.printerSnapshot(ctx, p, found[0])
	if err != nil {
		return plate, err
	}

	defer func() { err = errors.Join(err, file.remove()) }()

	project, err := file.project(ctx)
	if err != nil {
		return plate, err
	}

	wanted := 0
	if m := plateGcode.FindStringSubmatch(s.Job.File); m != nil {
		if wanted, err = strconv.Atoi(m[1]); err != nil {
			return plate, err
		}
	}

	return choosePlate(project, wanted)
}

// describeSkip says which objects a skip of ids removes and which are left. It
// fails when none would be left.
func (c *core) describeSkip(ctx context.Context, t target, ids []int) (string, error) {
	asked := make([]string, len(ids))
	for i, id := range ids {
		asked[i] = strconv.Itoa(id)
	}

	unknown := fmt.Sprintf("Object ids to skip: %s.\nWhich objects these are and how many remain is unknown",
		strings.Join(asked, ", "))
	if len(t.status.SkippedObjects) > 0 {
		unknown += fmt.Sprintf(" (already skipped: %v)", t.status.SkippedObjects)
	}

	const consequence = ". If these are all that is left, the print ends with nothing finished."

	plate, err := c.printingPlate(ctx, t.printer, t.status)
	if err != nil {
		c.log.Debug("reading the objects of the print", "error", err)

		return unknown + ": the file being printed could not be read" + consequence, nil
	}

	objects := map[int]threemf.Object{}
	for _, o := range plate.Objects {
		objects[o.ID] = o
	}

	name := func(o threemf.Object) string {
		if clean(o.Name) == "" {
			return fmt.Sprintf("unnamed object (id %d)", o.ID)
		}

		return fmt.Sprintf("%s (id %d)", quoted(o.Name), o.ID)
	}

	var skipped, left []string

	for _, id := range ids {
		o, ok := objects[id]
		if !ok {
			return fmt.Sprintf("%s: the file of that name on the printer has no object %d%s", unknown, id, consequence), nil
		}

		skipped = append(skipped, name(o))
	}

	for _, o := range plate.Objects {
		if !o.Skipped && !slices.Contains(ids, o.ID) && !slices.Contains(t.status.SkippedObjects, o.ID) {
			left = append(left, name(o))
		}
	}

	if len(left) == 0 {
		return "", errors.New("that would skip every object that is still being printed, so the print would end " +
			"with nothing finished; to end it, use control_print with action stop")
	}

	// Of a long list the first few are named.
	some := func(names []string) string {
		if len(names) <= maxNamed {
			return strings.Join(names, ", ")
		}

		return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNamed], ", "), len(names)-maxNamed)
	}

	return fmt.Sprintf("Skipped: %s.\nStill printed afterwards, %d: %s.", some(skipped), len(left), some(left)), nil
}
