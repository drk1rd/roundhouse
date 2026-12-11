// Package version holds build information, set with -ldflags at release time.
package version

import "runtime/debug"

// Version is the release version, e.g. "v0.1.0".
var Version = "dev"

// Commit is the git commit the binary was built from.
var Commit = "unknown"

// Builds without -ldflags (go install module@version) still know their
// module version, and builds from a checkout know their commit.
func init() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}
	if Version == "dev" && info.Main.Version != "" && info.Main.Version != "(devel)" {
		Version = info.Main.Version
	}
	if Commit == "unknown" {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				Commit = s.Value
			}
		}
	}
}
