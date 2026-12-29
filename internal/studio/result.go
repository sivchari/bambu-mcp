package studio

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sivchari/bambu-mcp/internal/threemf"
)

func sliceErrorf(format string, args ...any) error {
	return &SliceError{Reason: fmt.Sprintf(format, args...)}
}

// result reads the sliced file back: Studio exits successfully in cases where it
// left objects out or ignored a value.
func (j *job) result(ctx context.Context, sliced string) (*Result, error) {
	p, err := threemf.OpenContext(ctx, sliced)
	if err != nil {
		return nil, errors.Join(sliceErrorf("the sliced file cannot be read"), err)
	}
	res := &Result{
		PrinterModel:    j.model,
		MachinePreset:   j.machine.name,
		ProcessPreset:   j.process,
		FilamentPresets: j.filaments,
		Notes:           j.notes,
	}
	if p.PrinterModel != j.model {
		return nil, sliceErrorf("the result is for the printer %q, not %q", p.PrinterModel, j.model)
	}
	objects := 0
	for _, pl := range p.Plates {
		if pl.GcodePath == "" && pl.PrintTime == 0 {
			continue
		}
		if pl.PrintTime <= 0 || pl.GcodePath == "" {
			return nil, sliceErrorf("plate %d has no print time or no G-code", pl.Index)
		}
		if want := j.bedType(pl.Index); pl.BedType != want {
			return nil, sliceErrorf("plate %d was sliced for the %q, not the %q", pl.Index, pl.BedType, want)
		}
		res.Plates = append(res.Plates, pl)
		res.PrintTime += pl.PrintTime
		res.FilamentGrams += pl.WeightGrams
		for _, f := range pl.Filaments {
			i := slices.IndexFunc(res.Filaments, func(have threemf.FilamentUse) bool { return have.Index == f.Index })
			if i < 0 {
				res.Filaments = append(res.Filaments, f)
				continue
			}
			res.Filaments[i].Grams += f.Grams
			res.Filaments[i].Metres += f.Metres
		}
		var warnings []string
		for _, w := range pl.Warnings {
			warnings = append(warnings, warningText(w.Message))
		}
		if pl.Outside {
			warnings = append(warnings, "An object reaches beyond the plate.")
		}
		for _, w := range warnings {
			if w != "" && !slices.Contains(res.Warnings, w) {
				res.Warnings = append(res.Warnings, w)
			}
		}
		for _, o := range pl.Objects {
			if !o.Skipped {
				objects++
			}
		}
	}
	if len(res.Plates) == 0 {
		return nil, sliceErrorf("no plate was sliced")
	}
	// The sliced plates must hold at least the objects that were asked for.
	want := len(j.inputs)
	if j.project != nil {
		want = 0
		for _, pl := range j.project.Plates {
			if j.plate > 0 && pl.Index != j.plate {
				continue
			}
			for _, o := range pl.Objects {
				if !o.Skipped {
					want++
				}
			}
		}
	}
	want *= j.copies
	if objects < want || (j.copies > 1 && objects != want) {
		return nil, sliceErrorf("only %d of %d objects are on the sliced plates; they do not fit or lie outside the plate", objects, want)
	}
	// One plate type names all plates, or a note says which plate has which.
	var each []string
	same := true
	for _, pl := range res.Plates {
		each = append(each, fmt.Sprintf("plate %d: %s", pl.Index, pl.BedType))
		same = same && pl.BedType == res.Plates[0].BedType
	}
	if same {
		res.PlateType = res.Plates[0].BedType
	} else {
		res.Notes = append(res.Notes, "The plate types differ: "+strings.Join(each, ", ")+".")
	}
	if len(res.Plates) > 1 && j.project == nil {
		res.Notes = append(res.Notes, "The objects were spread over "+strconv.Itoa(len(res.Plates))+" plates.")
	}
	slices.SortFunc(res.Filaments, func(a, b threemf.FilamentUse) int { return cmp.Compare(a.Index, b.Index) })
	if res.Settings, err = appliedSettings(j.expected, p.Settings, len(j.filaments)); err != nil {
		return nil, err
	}
	return res, nil
}

// place copies the sliced file to output or, when that is taken, to output with
// a number, and returns where it ended up.
func place(sliced, output string) (path string, err error) {
	src, err := os.Open(sliced)
	if err != nil {
		return "", fmt.Errorf("studio: %w", err)
	}
	defer func() { err = errors.Join(err, src.Close()) }()
	// A temporary file next to the target makes the final step atomic.
	tmp, err := os.CreateTemp(filepath.Dir(output), ".slice-*.tmp")
	if err != nil {
		return "", fmt.Errorf("studio: output: %w", err)
	}
	defer func() {
		if rmErr := os.Remove(tmp.Name()); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
	}()
	_, copyErr := io.Copy(tmp, src)
	if err := errors.Join(copyErr, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return "", fmt.Errorf("studio: output: %w", err)
	}
	target := output
	for n := 2; n < 1000; n++ {
		// A link claims the name unless it is taken. Some file systems have no
		// hard links.
		err := os.Link(tmp.Name(), target)
		if err != nil && !errors.Is(err, os.ErrExist) {
			err = copyNew(tmp.Name(), target)
		}
		if err == nil {
			return target, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("studio: output: %w", err)
		}
		target = output[:len(output)-len(".gcode.3mf")] + "-" + strconv.Itoa(n) + ".gcode.3mf"
	}
	return "", fmt.Errorf("%w: %s", ErrOutputExists, output)
}

// copyNew copies the file at from to the new file to, and leaves nothing behind
// when it cannot copy all of it.
func copyNew(from, to string) (err error) {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, src.Close()) }()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	if err := errors.Join(copyErr, dst.Close()); err != nil {
		return errors.Join(err, os.Remove(to))
	}
	return nil
}
