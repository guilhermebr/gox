package admin

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
	"testing"
)

const (
	testRevision = "4f9d0c1b7a2e63580d1c9e4ab7f20c3d5e6a8b91"
	testVCSTime  = "2026-12-20T14:03:11Z"
)

func buildWith(version string, settings ...debug.BuildSetting) *debug.BuildInfo {
	return &debug.BuildInfo{
		GoVersion: "go1.27.5",
		Path:      "example.com/shop/cmd/shop",
		Main:      debug.Module{Path: "example.com/shop", Version: version},
		Settings:  settings,
	}
}

func vcsSettings(modified string) []debug.BuildSetting {
	return []debug.BuildSetting{
		{Key: "-buildmode", Value: "exe"},
		{Key: "vcs", Value: "git"},
		{Key: "vcs.revision", Value: testRevision},
		{Key: "vcs.time", Value: testVCSTime},
		{Key: "vcs.modified", Value: modified},
	}
}

// The contract of /version: the keys and values a deploy script or a
// dashboard reads. service, version and go are always there; commit,
// commit_time and modified come with a build made inside a repository, and
// every value is a string.
func TestVersionBodyContract(t *testing.T) {
	info := Info{Service: "shop", Version: "1.2.3"}
	for _, tc := range []struct {
		name string
		info Info
		bi   *debug.BuildInfo
		want map[string]string
	}{
		{
			name: "build inside a clean repository",
			info: info,
			bi:   buildWith("v1.4.0", vcsSettings("false")...),
			want: map[string]string{"service": "shop", "version": "1.2.3", "go": "go1.27.5", "commit": testRevision, "commit_time": testVCSTime, "modified": "false"},
		},
		{
			name: "build inside a repository with uncommitted changes",
			info: info,
			bi:   buildWith("v1.4.1-0.20261220140311-4f9d0c1b7a2e+dirty", vcsSettings("true")...),
			want: map[string]string{"service": "shop", "version": "1.2.3", "go": "go1.27.5", "commit": testRevision, "commit_time": testVCSTime, "modified": "true"},
		},
		{
			name: "build without version control",
			info: info,
			bi:   buildWith("(devel)", debug.BuildSetting{Key: "-buildmode", Value: "exe"}),
			want: map[string]string{"service": "shop", "version": "1.2.3", "go": "go1.27.5"},
		},
		{
			name: "go install module@version",
			info: info,
			bi:   buildWith("v1.4.0"),
			want: map[string]string{"service": "shop", "version": "1.2.3", "go": "go1.27.5"},
		},
		{
			// New with pkg/buildinfo: such a binary has no vcs settings,
			// but its version names the commit.
			name: "go install module@commit",
			info: info,
			bi:   buildWith("v1.4.1-0.20261220140311-4f9d0c1b7a2e"),
			want: map[string]string{"service": "shop", "version": "1.2.3", "go": "go1.27.5", "commit": "4f9d0c1b7a2e", "commit_time": testVCSTime, "modified": "false"},
		},
		{
			name: "no build information",
			info: info,
			bi:   nil,
			want: map[string]string{"service": "shop", "version": "1.2.3", "go": "go1.27.5"},
		},
		{
			name: "the version is the service's own even when it is empty or a placeholder",
			info: Info{Service: "shop", Version: ""},
			bi:   buildWith("v1.4.0", vcsSettings("false")...),
			want: map[string]string{"service": "shop", "version": "", "go": "go1.27.5", "commit": testRevision, "commit_time": testVCSTime, "modified": "false"},
		},
		{
			name: "a development version is reported as configured",
			info: Info{Service: "shop", Version: "dev"},
			bi:   buildWith("v1.4.0", vcsSettings("false")...),
			want: map[string]string{"service": "shop", "version": "dev", "go": "go1.27.5", "commit": testRevision, "commit_time": testVCSTime, "modified": "false"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := versionBody(tc.info, "go1.27.5", tc.bi); !maps.Equal(got, tc.want) {
				t.Fatalf("versionBody() =\n  %v\nwant\n  %v", got, tc.want)
			}
		})
	}
}

func TestVersionHandlerServesTheBodyOfTheRunningBinary(t *testing.T) {
	info := Info{Service: "shop", Version: "1.2.3"}
	rec := httptest.NewRecorder()
	versionHandler(info).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/version", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, Content-Type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	bi, _ := debug.ReadBuildInfo()
	if want := versionBody(info, runtime.Version(), bi); !maps.Equal(got, want) {
		t.Fatalf("body = %v; want %v", got, want)
	}
}
