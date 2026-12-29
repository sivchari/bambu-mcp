package studio

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const flatpakID = "com.bambulab.BambuStudio"

var executableNames = []string{"bambu-studio.exe", "bambu-studio", "BambuStudio", "bambustudio"}

// Install is where an installed Bambu Studio keeps its files.
type Install struct {
	Executable string
	AppBundle  string // macOS only
	Resources  string // presets and error texts shipped with the program; may be empty
	DataDir    string // the user's presets and downloads; only read
}

func locate(override string) (Install, error) {
	exe := ""
	if override != "" {
		// A wrong path is reported, not replaced by a guess.
		if exe = resolve(override); exe == "" {
			return Install{}, fmt.Errorf("%w at %q", ErrNotFound, override)
		}
	} else {
		for _, c := range candidates() {
			if exe = resolve(c); exe != "" {
				break
			}
		}
		if exe == "" {
			return Install{}, fmt.Errorf("%w: install it or name it with --studio", ErrNotFound)
		}
	}
	in := Install{Executable: exe, DataDir: dataDir(exe)}
	if dir := filepath.Dir(exe); filepath.Base(dir) == "MacOS" && strings.HasSuffix(filepath.Dir(filepath.Dir(dir)), ".app") {
		in.AppBundle = filepath.Dir(filepath.Dir(dir))
	}
	in.Resources = findResources(exe)
	return in, nil
}

// resolve returns the executable that path stands for, or "".
func resolve(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			return ""
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return ""
		}
		return abs
	}
	dir := path
	if strings.HasSuffix(filepath.Clean(path), ".app") {
		dir = filepath.Join(path, "Contents", "MacOS")
	}
	for _, name := range executableNames {
		c := filepath.Join(dir, name)
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return resolve(c)
		}
	}
	return ""
}

func candidates() []string {
	home, _ := os.UserHomeDir() // "" when there is none
	var out []string
	switch runtime.GOOS {
	case "darwin":
		for _, dir := range []string{"/Applications", filepath.Join(home, "Applications")} {
			out = append(out, filepath.Join(dir, "BambuStudio.app"), filepath.Join(dir, "Bambu Studio.app"))
		}
	case "windows":
		for _, v := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
			if root := os.Getenv(v); root != "" {
				out = append(out, filepath.Join(root, "Bambu Studio"), filepath.Join(root, "BambuStudio"))
				if v == "LOCALAPPDATA" {
					out = append(out, filepath.Join(root, "Programs", "Bambu Studio"))
				}
			}
		}
	default:
		for _, name := range []string{"bambu-studio", "BambuStudio", flatpakID} {
			if p, err := exec.LookPath(name); err == nil {
				out = append(out, p)
			}
		}
		for _, dir := range []string{"/opt/bambu-studio/bin", "/opt/BambuStudio/bin", "/usr/bin", "/usr/local/bin", "/var/lib/flatpak/exports/bin"} {
			out = append(out, filepath.Join(dir, "bambu-studio"), filepath.Join(dir, flatpakID))
		}
		out = append(out, filepath.Join(home, ".local/share/flatpak/exports/bin", flatpakID))
	}
	return out
}

func findResources(exe string) string {
	// A link to the program lives apart from the program's files. A Flatpak
	// export links to the flatpak launcher, so its own place is what counts.
	if info, err := os.Lstat(exe); err == nil && info.Mode()&os.ModeSymlink != 0 && filepath.Base(exe) != flatpakID {
		if target, err := filepath.EvalSymlinks(exe); err == nil {
			exe = target
		}
	}
	dir := filepath.Dir(exe)
	candidates := []string{
		filepath.Join(dir, "..", "Resources"),
		filepath.Join(dir, "resources"),
		filepath.Join(dir, "..", "resources"),
		filepath.Join(dir, "..", "share", "BambuStudio"),
	}
	if filepath.Base(exe) == flatpakID {
		// <install>/exports/bin/<id> and <install>/app/<id>/current/active/files.
		candidates = append(candidates, filepath.Join(dir, "..", "..", "app", flatpakID, "current", "active", "files", "share", "BambuStudio"))
	}
	for _, c := range candidates {
		if info, err := os.Stat(filepath.Join(c, "profiles", "BBL")); err == nil && info.IsDir() {
			return filepath.Clean(c)
		}
	}
	return ""
}

func dataDir(exe string) string {
	home, _ := os.UserHomeDir() // "" when there is none
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "BambuStudio")
	case "windows":
		if d := os.Getenv("APPDATA"); d != "" {
			return filepath.Join(d, "BambuStudio")
		}
		return filepath.Join(home, "AppData", "Roaming", "BambuStudio")
	}
	if filepath.Base(exe) == flatpakID {
		return filepath.Join(home, ".var", "app", flatpakID, "config", "BambuStudio")
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "BambuStudio")
	}
	return filepath.Join(home, ".config", "BambuStudio")
}
