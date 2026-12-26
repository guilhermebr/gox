package main

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fixture is a small framework repository plus a file-system module proxy
// holding what it has published. The two are written separately because the
// check is about the places where they differ.
type fixture struct {
	t           *testing.T
	repo, proxy string
}

type files map[string]string

// newFixture returns a repository with a released root, whose cmd/gox
// generates a service, and a released feature that needs only root v0.1.0.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, repo: t.TempDir(), proxy: t.TempDir()}
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(f.proxy))
	t.Setenv("GOSUMDB", "off")
	f.git("init", "-q")

	f.release("", "v0.1.0", rootFiles("func One() {}"))
	f.release("", "v0.2.0", rootFiles("func One() {}\nfunc Two() {}"))
	f.release("postgres", "v0.1.0", featureFiles("postgres", "v0.1.0", "One"))
	return f
}

func rootFiles(api string) files {
	return files{
		"go.mod":               "module example.com/fw\n\ngo 1.26\n",
		"fw.go":                "package fw\n\n" + api + "\n",
		"pkg/log/log.go":       "package log\n",
		"internal/priv/p.go":   "package priv\n",
		"cmd/gox/main.go":      fakeCLI,
		"testdata/bad/main.go": "this is not Go\n",
	}
}

// featureFiles is a module that calls fn from the root at version rootVersion.
func featureFiles(name, rootVersion, fn string) files {
	return files{
		"go.mod":     "module example.com/fw/" + name + "\n\ngo 1.26\n\nrequire example.com/fw " + rootVersion + "\n",
		"feature.go": "package " + name + "\n\nimport \"example.com/fw\"\n\nfunc init() { fw." + fn + "() }\n",
	}
}

const fakeCLI = `package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

func main() {
	dir := ""
	for i, arg := range os.Args {
		if arg == "-dir" {
			dir = os.Args[i+1]
		}
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			panic(err)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	write("go.mod", "module example.com/shop\n\ngo 1.26\n")
	write("main.go", "package main\n\nimport \"example.com/fw\"\n\nfunc main() { fw.One() }\n")
	write("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestMain_(t *testing.T) { main() }\n")
	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir = dir
	tidy.Stderr = os.Stderr
	if err := tidy.Run(); err != nil {
		os.Exit(3)
	}
}
`

func (f *fixture) git(args ...string) {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	cmd.Dir = f.repo
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (f *fixture) write(path, body string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// commit puts the files in the working tree of the module in dir.
func (f *fixture) commit(dir string, content files) {
	f.t.Helper()
	for name, body := range content {
		f.write(filepath.Join(f.repo, dir, name), body)
	}
	f.git("add", "-A")
	f.git("commit", "-q", "--allow-empty", "-m", "change")
}

// tag commits the files and tags the module, without publishing it.
func (f *fixture) tag(dir, version string, content files) {
	f.t.Helper()
	f.commit(dir, content)
	if dir != "" {
		version = dir + "/" + version
	}
	f.git("tag", version)
}

// release tags the module and puts it on the proxy.
func (f *fixture) release(dir, version string, content files) {
	f.t.Helper()
	f.tag(dir, version, content)

	path := "example.com/fw"
	if dir != "" {
		path += "/" + dir
	}
	at := filepath.Join(f.proxy, filepath.FromSlash(path), "@v")
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, body := range content {
		w, err := z.Create(path + "@" + version + "/" + name)
		if err != nil {
			f.t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		f.t.Fatal(err)
	}
	list, _ := os.ReadFile(filepath.Join(at, "list"))
	f.write(filepath.Join(at, "list"), string(list)+version+"\n")
	f.write(filepath.Join(at, version+".info"), `{"Version":"`+version+`"}`)
	f.write(filepath.Join(at, version+".mod"), content["go.mod"])
	f.write(filepath.Join(at, version+".zip"), archive.String())
}

func (f *fixture) check() (report string, err error) {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	err = run(f.repo, &stdout, &stderr)
	f.t.Logf("report:\n%s\nprogress:\n%s\nerror: %v", &stdout, &stderr, err)
	return stdout.String(), err
}

func contains(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing in:\n%s", want, got)
		}
	}
}

func TestReportsWhatWasValidated(t *testing.T) {
	f := newFixture(t)
	f.commit("stripe", files{
		"go.mod":    "module example.com/fw/stripe\n\ngo 1.26\n\nrequire example.com/fw v0.0.0\n\nreplace example.com/fw => ../\n",
		"stripe.go": "package stripe\n",
	})

	report, err := f.check()
	if err != nil {
		t.Fatal(err)
	}
	contains(t, report,
		"| `example.com/fw` | `v0.2.0` | none | ok |",
		"| `example.com/fw/postgres` | `v0.1.0` | `example.com/fw@v0.1.0` | ok |",
		"All released modules in one service: ok",
		"`gox new shop`: ok, with `example.com/fw@v0.2.0`",
		"`gox new shop -postgres -web`: ok",
		"Not released, so not checked: `example.com/fw/stripe`",
	)
}

func TestFailsOnATagTheProxyCannotServe(t *testing.T) {
	f := newFixture(t)
	f.tag("jobs", "v0.1.0", featureFiles("jobs", "v0.1.0", "One"))

	report, err := f.check()
	if err == nil {
		t.Fatal("a tag without a published module passed")
	}
	contains(t, err.Error(), "example.com/fw/jobs@v0.1.0", "not available")
	contains(t, report, "| `example.com/fw/jobs` | `v0.1.0` |", "FAIL", "| `example.com/fw/postgres` | `v0.1.0` | `example.com/fw@v0.1.0` | ok |")
}

func TestFailsOnAPublishedLocalReplace(t *testing.T) {
	f := newFixture(t)
	content := featureFiles("jobs", "v0.1.0", "One")
	content["go.mod"] += "\nreplace example.com/fw => ../\n"
	f.release("jobs", "v0.1.0", content)

	_, err := f.check()
	if err == nil {
		t.Fatal("a published replace with a local path passed")
	}
	contains(t, err.Error(), "example.com/fw/jobs@v0.1.0", "local path ../")
}

func TestFailsOnAPublishedRequirementThatWasNeverReleased(t *testing.T) {
	f := newFixture(t)
	f.release("jobs", "v0.1.0", featureFiles("jobs", "v0.0.0", "One"))

	_, err := f.check()
	if err == nil {
		t.Fatal("a requirement on an unreleased version passed")
	}
	contains(t, err.Error(), "example.com/fw/jobs@v0.1.0 requires example.com/fw@v0.0.0, which has no tag")
}

// Next to a newer root the module compiles, so only a consumer that has
// nothing else sees that the module declares too old a minimum.
func TestFailsWhenAModuleNeedsMoreThanItRequires(t *testing.T) {
	f := newFixture(t)
	f.release("jobs", "v0.1.0", featureFiles("jobs", "v0.1.0", "Two"))

	report, err := f.check()
	if err == nil {
		t.Fatal("a module that does not build with its own requirements passed")
	}
	contains(t, err.Error(), "example.com/fw/jobs@v0.1.0", "undefined: fw.Two")
	contains(t, report, "All released modules in one service: ok")
}

func TestFailsWhenTheGeneratedServiceDoesNotBuild(t *testing.T) {
	f := newFixture(t)
	f.release("", "v0.3.0", rootFiles("func Two() {}"))

	_, err := f.check()
	if err == nil {
		t.Fatal("a generated service that does not build passed")
	}
	contains(t, err.Error(), "gox new shop", "undefined: fw.One")
}

// A pull request that prepares a release points a module at a root version
// whose tag comes after the merge.
func TestAnUnpublishedVersionInTheWorkingTreeIsOnlyANote(t *testing.T) {
	f := newFixture(t)
	f.commit("postgres", featureFiles("postgres", "v0.9.0", "One"))

	report, err := f.check()
	if err != nil {
		t.Fatal(err)
	}
	contains(t, report, "| `example.com/fw/postgres` | `v0.1.0` |",
		"`postgres/go.mod` requires `example.com/fw@v0.9.0`, which has no tag yet: release it before `example.com/fw/postgres`")
}

func TestFailsWithoutTags(t *testing.T) {
	f := newFixture(t)
	f.git("tag", "-d", "v0.1.0", "v0.2.0", "postgres/v0.1.0")

	_, err := f.check()
	if err == nil {
		t.Fatal("a checkout without tags passed without checking anything")
	}
	contains(t, err.Error(), "git fetch --tags")
}

func TestLatestIgnoresPrereleasesAndOtherModules(t *testing.T) {
	tags := []string{"v0.9.0", "v0.10.0", "v0.11.0-rc.1", "jobs/v1.0.0", "providers/jobs/v2.0.0", "v2"}
	for dir, want := range map[string]string{"": "v0.10.0", "jobs": "v1.0.0", "providers/jobs": "v2.0.0", "web": ""} {
		if got := latest(tags, dir); got != want {
			t.Errorf("latest(%q) = %q, want %q", dir, got, want)
		}
	}
}
