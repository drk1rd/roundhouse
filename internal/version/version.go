// Package version holds build information, set with -ldflags at release time.
package version

// Version is the release version, e.g. "v0.1.0".
var Version = "dev"

// Commit is the git commit the binary was built from.
var Commit = "unknown"
