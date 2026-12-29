package server

// What the tools may write on this computer. File names and contents come from
// printers and from files, so a write is limited to what a printer makes and to
// places that are not hidden, and it replaces nothing.

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// artefactExtensions are the kinds of file a printer stores that may be written
// here: models, G-code, timelapse and camera recordings, and pictures.
var artefactExtensions = []string{".3mf", ".gcode", ".mp4", ".avi", ".jpg", ".jpeg", ".png"}

// writablePath returns where target is on this computer once the links of its
// directory are followed. It fails for a target that is not an artefact of a
// printer, or is hidden or lies in a hidden directory. What is there already
// does not matter, as nothing is written over.
func writablePath(target string) (string, error) {
	base := filepath.Base(target)

	switch {
	case strings.HasPrefix(base, "."):
		return "", fmt.Errorf("%s is a hidden file, and none is written; choose another name", quoted(base))
	// Windows reads "name:stream" as data hidden in another file, and it has
	// names that stand for devices.
	case strings.Contains(base, ":") || !filepath.IsLocal(base):
		return "", fmt.Errorf("%s cannot be used as a file name; choose another", quoted(base))
	case !slices.Contains(artefactExtensions, strings.ToLower(filepath.Ext(base))):
		return "", fmt.Errorf("only %s files are written, not %s", strings.Join(artefactExtensions, ", "), quoted(base))
	}

	dir, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return "", fmt.Errorf("writing next to %s: %w", quotedPath(target), err)
	}

	if slices.ContainsFunc(strings.Split(filepath.ToSlash(dir), "/"), func(part string) bool {
		return strings.HasPrefix(part, ".")
	}) {
		return "", fmt.Errorf("%s is in a hidden directory, where no file is written", quotedPath(filepath.Join(dir, base)))
	}

	return filepath.Join(dir, base), nil
}
