package buildinfo_test

import (
	"runtime/debug"
	"testing"

	"github.com/guilhermebr/gox/pkg/buildinfo"
)

const (
	revision = "4f9d0c1b7a2e63580d1c9e4ab7f20c3d5e6a8b91"
	vcsTime  = "2026-12-20T14:03:11Z"
)

func vcs(modified string) []debug.BuildSetting {
	return []debug.BuildSetting{
		{Key: "-buildmode", Value: "exe"},
		{Key: "vcs", Value: "git"},
		{Key: "vcs.revision", Value: revision},
		{Key: "vcs.time", Value: vcsTime},
		{Key: "vcs.modified", Value: modified},
	}
}

func main(version string, settings []debug.BuildSetting) *debug.BuildInfo {
	return &debug.BuildInfo{
		GoVersion: "go1.27.5",
		Path:      "example.com/shop/cmd/shop",
		Main:      debug.Module{Path: "example.com/shop", Version: version},
		Settings:  settings,
	}
}

func TestFrom(t *testing.T) {
	for _, tc := range []struct {
		name    string
		bi      *debug.BuildInfo
		stamped buildinfo.Info
		want    buildinfo.Info
	}{
		{
			name: "local build in a clean checkout of a tag",
			bi:   main("v1.4.0", vcs("false")),
			want: buildinfo.Info{Version: "v1.4.0", Commit: revision, Date: vcsTime},
		},
		{
			name: "local build between tags",
			bi:   main("v1.4.1-0.20261220140311-4f9d0c1b7a2e", vcs("false")),
			want: buildinfo.Info{Version: "v1.4.1-0.20261220140311-4f9d0c1b7a2e", Commit: revision, Date: vcsTime},
		},
		{
			name: "local build with uncommitted changes",
			bi:   main("v1.4.1-0.20261220140311-4f9d0c1b7a2e+dirty", vcs("true")),
			want: buildinfo.Info{Version: "v1.4.1-0.20261220140311-4f9d0c1b7a2e+dirty", Commit: revision, Date: vcsTime, Modified: true},
		},
		{
			name: "local build by a toolchain that leaves the version out",
			bi:   main("(devel)", vcs("false")),
			want: buildinfo.Info{Commit: revision, Date: vcsTime},
		},
		{
			name: "go install module@version",
			bi:   main("v1.4.0", []debug.BuildSetting{{Key: "-buildmode", Value: "exe"}}),
			want: buildinfo.Info{Version: "v1.4.0"},
		},
		{
			name: "go install module@commit",
			bi:   main("v1.4.1-0.20261220140311-4f9d0c1b7a2e", nil),
			want: buildinfo.Info{Version: "v1.4.1-0.20261220140311-4f9d0c1b7a2e", Commit: "4f9d0c1b7a2e", Date: "2026-12-20T14:03:11Z"},
		},
		{
			name: "go install module@commit before the first tag",
			bi:   main("v0.0.0-20261220140311-4f9d0c1b7a2e", nil),
			want: buildinfo.Info{Version: "v0.0.0-20261220140311-4f9d0c1b7a2e", Commit: "4f9d0c1b7a2e", Date: "2026-12-20T14:03:11Z"},
		},
		{
			name: "go install module@commit after a pre-release",
			bi:   main("v2.0.0-rc.1.0.20261220140311-4f9d0c1b7a2e+incompatible", nil),
			want: buildinfo.Info{Version: "v2.0.0-rc.1.0.20261220140311-4f9d0c1b7a2e+incompatible", Commit: "4f9d0c1b7a2e", Date: "2026-12-20T14:03:11Z"},
		},
		{
			name: "a pre-release that only looks like a commit is not one",
			bi:   main("v1.4.0-20261340996199-4f9d0c1b7a2e", nil),
			want: buildinfo.Info{Version: "v1.4.0-20261340996199-4f9d0c1b7a2e"},
		},
		{
			name:    "stamped build",
			bi:      main("v1.4.1-0.20261220140311-4f9d0c1b7a2e+dirty", vcs("true")),
			stamped: buildinfo.Info{Version: "1.5.0", Commit: "abc1234", Date: "2026-12-21"},
			want:    buildinfo.Info{Version: "1.5.0", Commit: "abc1234", Date: "2026-12-21", Modified: true},
		},
		{
			name:    "stamped as modified",
			bi:      main("v1.4.0", vcs("false")),
			stamped: buildinfo.Info{Modified: true},
			want:    buildinfo.Info{Version: "v1.4.0", Commit: revision, Date: vcsTime, Modified: true},
		},
		{
			name:    "stamped version only: the rest comes from the build",
			bi:      main("v1.4.0", vcs("false")),
			stamped: buildinfo.Info{Version: "1.5.0"},
			want:    buildinfo.Info{Version: "1.5.0", Commit: revision, Date: vcsTime},
		},
		{
			name:    "stamped placeholders lose to the build",
			bi:      main("v1.4.0", vcs("false")),
			stamped: buildinfo.Info{Version: "dev", Commit: "unknown", Date: "undefined"},
			want:    buildinfo.Info{Version: "v1.4.0", Commit: revision, Date: vcsTime},
		},
		{
			name:    "placeholders in any case and with spaces",
			bi:      main("v1.4.0", vcs("false")),
			stamped: buildinfo.Info{Version: " DEV ", Commit: "Unknown", Date: "\tUNDEFINED\n"},
			want:    buildinfo.Info{Version: "v1.4.0", Commit: revision, Date: vcsTime},
		},
		{
			name:    "build placeholders never replace a stamped value",
			bi:      main("(devel)", []debug.BuildSetting{{Key: "vcs.revision", Value: "unknown"}, {Key: "vcs.time", Value: ""}}),
			stamped: buildinfo.Info{Version: "1.5.0", Commit: "abc1234", Date: "2026-12-21"},
			want:    buildinfo.Info{Version: "1.5.0", Commit: "abc1234", Date: "2026-12-21"},
		},
		{
			name:    "build without version control",
			bi:      main("(devel)", []debug.BuildSetting{{Key: "-buildmode", Value: "exe"}}),
			stamped: buildinfo.Info{Version: "dev", Commit: "unknown"},
			want:    buildinfo.Info{Version: "dev", Commit: "unknown"},
		},
		{
			name: "build without version control and nothing stamped",
			bi:   main("", nil),
			want: buildinfo.Info{},
		},
		{
			name:    "no build information at all",
			bi:      nil,
			stamped: buildinfo.Info{Version: "1.5.0", Commit: "undefined"},
			want:    buildinfo.Info{Version: "1.5.0", Commit: "undefined"},
		},
		{
			name: "a modified flag that is not true is false",
			bi:   main("v1.4.0", []debug.BuildSetting{{Key: "vcs.revision", Value: revision}, {Key: "vcs.modified", Value: "maybe"}}),
			want: buildinfo.Info{Version: "v1.4.0", Commit: revision},
		},
		{
			name: "a dirty version without settings is modified",
			bi:   main("v1.4.0+dirty", nil),
			want: buildinfo.Info{Version: "v1.4.0+dirty", Modified: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildinfo.From(tc.bi, tc.stamped); got != tc.want {
				t.Fatalf("From() =\n  %+v\nwant\n  %+v", got, tc.want)
			}
		})
	}
}

func TestReadUsesTheRunningBinary(t *testing.T) {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		t.Skip("this test binary carries no build information")
	}
	stamped := buildinfo.Info{Version: "1.5.0", Commit: "dev"}
	if got, want := buildinfo.Read(stamped), buildinfo.From(bi, stamped); got != want {
		t.Fatalf("Read() = %+v; want what From gives for this binary, %+v", got, want)
	}
	if got := buildinfo.Read(stamped).Version; got != "1.5.0" {
		t.Fatalf("Version = %q; want the stamped 1.5.0", got)
	}
}
