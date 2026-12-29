// Package buildinfo answers "which build is this?" for a --version flag, a
// /version endpoint or a startup log line: the version, the commit, its date
// and whether the tree had uncommitted changes. It imports only the standard
// library.
//
// A release build stamps the values with the linker and any build still
// knows what the Go toolchain recorded, so both are merged:
//
//	var version, commit, date string // -ldflags "-X main.version=1.5.0 -X main.commit=..."
//
//	func main() {
//		info := buildinfo.Read(buildinfo.Info{Version: version, Commit: commit, Date: date})
//		...
//	}
package buildinfo

import (
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

// Info describes a build. A field nothing is known about is empty, or keeps
// the placeholder it was stamped with.
type Info struct {
	// Version is the release, such as "1.5.0" or "v1.5.0": no prefix is
	// added or removed.
	Version string
	// Commit is the revision the binary was built from: the full hash when
	// the toolchain recorded it, twelve characters when it is taken from a
	// pseudo-version.
	Commit string
	// Date is when Commit was made, in RFC 3339 unless stamped otherwise.
	Date string
	// Modified reports a build from a tree with uncommitted changes.
	Modified bool
}

// Read resolves the running binary's Info: From with what
// debug.ReadBuildInfo returns.
func Read(stamped Info) Info {
	bi, _ := debug.ReadBuildInfo()
	return From(bi, stamped)
}

// From resolves an Info from the values stamped at link time and the build
// information the Go toolchain embeds; bi may be nil. For each field the
// first usable value wins:
//
//   - the stamped one;
//   - for Version, the main module's version, which go install module@version
//     and a build inside a repository both set;
//   - for Commit and Date, the vcs.revision and vcs.time settings of a build
//     inside a repository, then the commit a pseudo-version names
//     (go install module@commit).
//
// "", "dev", "undefined", "unknown" and Go's own "(devel)", in any case, are
// placeholders: one never replaces a real value, whichever side it comes
// from. When there is no real value, the field keeps what was stamped.
//
// Modified is true when stamped so, when vcs.modified is true or when the
// module version ends in "+dirty".
func From(bi *debug.BuildInfo, stamped Info) Info {
	info := stamped
	if bi == nil {
		return info
	}
	var revision, at string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.time":
			at = s.Value
		case "vcs.modified":
			info.Modified = info.Modified || s.Value == "true"
		}
	}
	version := bi.Main.Version
	if strings.HasSuffix(version, "+dirty") {
		info.Modified = true
	}
	pseudoCommit, pseudoDate := pseudo(version)
	info.Version = first(stamped.Version, version)
	info.Commit = first(stamped.Commit, revision, pseudoCommit)
	info.Date = first(stamped.Date, at, pseudoDate)
	return info
}

// first returns the first value that is not a placeholder, or the stamped
// one when all are.
func first(stamped string, others ...string) string {
	if !placeholder(stamped) {
		return stamped
	}
	for _, v := range others {
		if !placeholder(v) {
			return v
		}
	}
	return stamped
}

func placeholder(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "dev", "undefined", "unknown", "(devel)":
		return true
	}
	return false
}

// A pseudo-version ends in a UTC timestamp and the first twelve characters
// of the commit, after a dash or a dot depending on what precedes them:
// v0.0.0-20261220140311-4f9d0c1b7a2e, v1.4.1-0.20261220140311-4f9d0c1b7a2e.
var pseudoVersion = regexp.MustCompile(`[-.](\d{14})-([0-9a-f]{12})(\+[0-9A-Za-z.]+)?$`)

// pseudo returns the commit and its date when version is a pseudo-version.
func pseudo(version string) (commit, date string) {
	m := pseudoVersion.FindStringSubmatch(version)
	if m == nil {
		return "", ""
	}
	at, err := time.Parse("20060102150405", m[1])
	if err != nil {
		return "", ""
	}
	return m[2], at.Format(time.RFC3339)
}
