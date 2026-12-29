package cli

import "runtime/debug"

// Version returns override, set at link time, or else what the build recorded:
// the module version, or the commit it was built from.
func Version(override string, info *debug.BuildInfo, ok bool) string {
	const devel = "devel"

	if override != "" {
		return override
	}

	if !ok || info == nil {
		return devel
	}

	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}

	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}

	revision := settings["vcs.revision"]
	if revision == "" {
		return devel
	}

	v := devel + "-" + revision[:min(len(revision), 12)]
	if settings["vcs.modified"] == "true" {
		v += "-dirty"
	}

	return v
}
