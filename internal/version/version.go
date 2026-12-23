// Package version holds K-Vista's version and build metadata.
package version

import "strings"

// Version is K-Vista's version, kept here by hand. Raise it with every change
// pushed to main (third number for fixes, second for features) and end the
// commit subject with it in brackets, e.g. "Add region picker (0.6.0)".
// The UI shows it at the top, `kvista version` and `kvista --version` print
// it, and Update reads it from main to say which version is waiting.
const Version = "0.14.2"

// Commit and Date are set at build time, for example:
//
//	go build -ldflags "-X github.com/magnuscloud/k-vista/internal/version.Commit=$(git rev-parse --short HEAD)"
var (
	Commit = "none"
	Date   = "unknown"
)

// Build is Version plus the commit it was built from ("0.5.0+029325f"), so
// two builds of the same version from different code tell apart. It is
// Version alone when the commit isn't known.
func Build() string {
	if Commit == "" || Commit == "none" {
		return Version
	}
	return Version + "+" + Commit
}

// Short is how a build is shown to people: "0.5.0 (029325f)".
func Short(build string) string {
	v, c, ok := strings.Cut(build, "+")
	if !ok || c == "" {
		return v
	}
	return v + " (" + c + ")"
}
