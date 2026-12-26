// Command check-published builds the released versions of this repository's
// modules the way a user gets them: from the Go module proxy, in throwaway
// services outside the checkout, with no go.work and no replace directive.
//
//	go run ./scripts/check-published [-root DIR]
//
// The working tree says which modules exist and the git tags say which
// versions are released. A module without a tag is listed and skipped, and a
// go.mod in the working tree that needs a version nobody tagged yet is only
// noted, so preparing a release never fails here. What is released must hold:
// the proxy serves it, its go.mod has no local path and requires released
// versions, it compiles with nothing but its own requirements, all modules
// compile together, and `gox new` generates services that build and pass
// their tests.
//
// The report goes to stdout as Markdown, progress to stderr. It exits 1 when
// a released module is broken.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func main() {
	root := flag.String("root", ".", "gox checkout, with its tags fetched")
	flag.Parse()
	if err := run(*root, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "\n%v\n", err)
		os.Exit(1)
	}
}

// module is one module of the repository at its latest released version.
type module struct {
	dir     string // relative to the repository, "" for the root module
	path    string
	version string                      // "" when it was never released
	files   struct{ Dir, GoMod string } // the released files, in the module cache
	gomod   gomod                       // the released go.mod
	imports []string                    // its public packages
}

func (m module) String() string { return m.path + "@" + m.version }

// gomod is the part of `go mod edit -json` the check reads.
type gomod struct {
	Module  struct{ Path string }
	Require []version
	Replace []struct{ Old, New version }
}

type version struct{ Path, Version string }

func (v version) String() string { return v.Path + "@" + v.Version }

// localReplace returns the first replace that points at a directory.
func (g gomod) localReplace() (dir string, ok bool) {
	for _, r := range g.Replace {
		if r.New.Version == "" {
			return r.New.Path, true
		}
	}
	return "", false
}

type checker struct {
	repo, tmp string
	env       []string
	progress  io.Writer
	tags      []string
	modules   []module
}

// run checks every released module of the checkout at repo. It reports all
// the failures it finds, not only the first.
func run(repo string, report, progress io.Writer) error {
	tmp, err := os.MkdirTemp("", "check-published-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	c := &checker{repo: repo, tmp: tmp, progress: progress}
	// The module cache starts empty: a cached copy would hide a version the
	// proxy cannot serve.
	c.env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-modcacherw",
		"GOMODCACHE="+filepath.Join(tmp, "mod"), "GOBIN="+filepath.Join(tmp, "bin"))

	notes, err := c.discover()
	if err != nil {
		return err
	}

	var errs []error
	var sound []module // published correctly, whether or not they compile
	say(report, "| Module | Version | Requires | Result |\n|---|---|---|---|\n")
	for _, m := range c.modules {
		if m.version == "" {
			continue
		}
		say(progress, "==> %s\n", m)
		err := c.fetch(&m)
		requires := "?"
		if err == nil {
			requires = list(c.siblings(m.gomod))
			err = c.checkGoMod(m)
		}
		if err == nil {
			err = c.listPackages(&m)
		}
		if err == nil {
			sound = append(sound, m)
			err = c.consume("alone/"+m.path, m)
		}
		say(report, "| `%s` | `%s` | %s | %s |\n", m.path, m.version, requires, result(err))
		errs = append(errs, err)
	}

	say(progress, "==> all released modules in one service\n")
	err = c.consume("together", sound...)
	say(report, "\nAll released modules in one service: %s\n", result(err))
	errs = append(errs, err)

	if i := slices.IndexFunc(sound, func(m module) bool { return m.dir == "" }); i >= 0 {
		errs = append(errs, c.generate(report, sound[i]))
	}

	for _, note := range notes {
		say(report, "\n%s\n", note)
	}
	return errors.Join(errs...)
}

// discover lists the modules of the working tree with their latest release,
// and returns what is worth saying about the ones not released yet.
func (c *checker) discover() (notes []string, err error) {
	out, err := c.command(c.repo, "git", "tag", "--list")
	if err != nil {
		return nil, err
	}
	c.tags = strings.Fields(out)
	out, err = c.command(c.repo, "git", "ls-files", "--", "go.mod", "*/go.mod")
	if err != nil {
		return nil, err
	}

	var tree []gomod
	released := false
	for _, file := range strings.Fields(out) {
		mod, err := c.readGoMod(filepath.Join(c.repo, file))
		if err != nil {
			return nil, err
		}
		dir := strings.TrimSuffix(strings.TrimSuffix(file, "go.mod"), "/")
		m := module{dir: dir, path: mod.Module.Path, version: latest(c.tags, dir)}
		released = released || m.version != ""
		c.modules = append(c.modules, m)
		tree = append(tree, mod)
	}
	if !released {
		return nil, errors.New("no module has a release tag: run git fetch --tags in the checkout")
	}

	var unreleased []version
	for i, m := range c.modules {
		if m.version == "" {
			unreleased = append(unreleased, version{Path: m.path})
		}
		if _, local := tree[i].localReplace(); local {
			continue // in development: a local replace provides what it requires
		}
		for _, r := range c.siblings(tree[i]) {
			if !c.isReleased(r) {
				notes = append(notes, fmt.Sprintf("Note: `%s` requires `%s`, which has no tag yet: release it before `%s`.",
					strings.TrimPrefix(m.dir+"/go.mod", "/"), r, m.path))
			}
		}
	}
	if len(unreleased) > 0 {
		notes = append(notes, "Not released, so not checked: "+list(unreleased)+".")
	}
	return notes, nil
}

// fetch downloads the released module and reads its go.mod.
func (c *checker) fetch(m *module) error {
	out, err := c.command(c.tmp, "go", "mod", "download", "-json", m.String())
	if err != nil {
		return fmt.Errorf("%s is tagged but not available: %w", m, err)
	}
	if err := json.Unmarshal([]byte(out), &m.files); err != nil {
		return fmt.Errorf("%s: read go mod download: %w", m, err)
	}
	if m.gomod, err = c.readGoMod(m.files.GoMod); err != nil {
		return fmt.Errorf("%s: %w", m, err)
	}
	return nil
}

// checkGoMod finds what a build can miss: consumers ignore a replace in a
// dependency, and a newer version elsewhere in the build hides a requirement
// that does not exist.
func (c *checker) checkGoMod(m module) error {
	var errs []error
	if dir, ok := m.gomod.localReplace(); ok {
		errs = append(errs, fmt.Errorf("%s was released with a replace to the local path %s", m, dir))
	}
	for _, r := range c.siblings(m.gomod) {
		if !c.isReleased(r) {
			errs = append(errs, fmt.Errorf("%s requires %s, which has no tag", m, r))
		}
	}
	return errors.Join(errs...)
}

// listPackages finds the packages a service can import. It works on a copy of
// the go.mod, so that a go.sum entry only the module's authors would miss is
// added next to the copy instead of failing.
func (c *checker) listPackages(m *module) error {
	mod, err := os.ReadFile(m.files.GoMod)
	if err != nil {
		return err
	}
	modfile := filepath.Join(c.tmp, "list.mod")
	if err := os.WriteFile(modfile, mod, 0o644); err != nil {
		return err
	}
	out, err := c.command(m.files.Dir, "go", "list", "-mod=mod", "-modfile="+modfile, "-find",
		"-f", `{{if ne .Name "main"}}{{.ImportPath}}{{end}}`, "./...")
	if err != nil {
		return fmt.Errorf("%s: %w", m, err)
	}
	for _, path := range strings.Fields(out) {
		if !slices.Contains(strings.Split(path, "/"), "internal") {
			m.imports = append(m.imports, path)
		}
	}
	return nil
}

// consume builds a service that imports every public package of the modules
// and requires exactly their released versions.
func (c *checker) consume(name string, modules ...module) error {
	dir := filepath.Join(c.tmp, "consumers", filepath.FromSlash(name))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var main strings.Builder
	main.WriteString("package main\n\nimport (\n")
	require := []string{"mod", "edit"}
	for _, m := range modules {
		require = append(require, "-require="+m.String())
		for _, path := range m.imports {
			fmt.Fprintf(&main, "\t_ %q\n", path)
		}
	}
	main.WriteString(")\n\nfunc main() {}\n")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(main.String()), 0o644); err != nil {
		return err
	}

	err := c.steps(dir,
		[]string{"mod", "init", "example.com/consumer"},
		require,
		[]string{"mod", "tidy"},
		[]string{"build", "-o", os.DevNull, "."},
	)
	if err != nil {
		return fmt.Errorf("service using %s: %w", name, err)
	}
	resolved, err := c.resolved(dir)
	if err != nil {
		return err
	}
	for _, m := range modules {
		if i := slices.IndexFunc(resolved, func(v version) bool { return v.Path == m.path }); i >= 0 && resolved[i].Version != m.version {
			return fmt.Errorf("service using %s: built with %s, not the latest release %s", name, resolved[i], m.version)
		}
	}
	return nil
}

// generate installs the released CLI and builds and tests what it generates.
// The generated go.mod names no gox version, so the services are moved to the
// tagged ones: the proxy's idea of the latest can lag behind a new tag.
func (c *checker) generate(report io.Writer, root module) error {
	say(c.progress, "==> gox new\n")
	if _, err := c.command(c.tmp, "go", "install", root.path+"/cmd/gox@"+root.version); err != nil {
		say(report, "\n`go install %s/cmd/gox@%s`: %s\n", root.path, root.version, result(err))
		return err
	}
	var errs []error
	for i, flags := range [][]string{nil, {"-postgres", "-web"}} {
		name := strings.Join(append([]string{"gox new shop"}, flags...), " ")
		dir := filepath.Join(c.tmp, "generated", strconv.Itoa(i))
		resolved, err := c.generated(dir, flags)
		if err != nil {
			err = fmt.Errorf("%s from %s: %w", name, root, err)
		}
		with := ""
		if len(resolved) > 0 {
			with = ", with " + list(resolved)
		}
		say(report, "\n`%s`: %s%s\n", name, result(err), with)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (c *checker) generated(dir string, flags []string) ([]version, error) {
	args := append([]string{"new", "shop", "-module", "example.com/shop", "-dir", dir}, flags...)
	if _, err := c.command(c.tmp, filepath.Join(c.tmp, "bin", "gox"), args...); err != nil {
		return nil, err
	}
	resolved, err := c.resolved(dir)
	if err != nil {
		return nil, err
	}
	get := []string{"get"}
	for _, v := range resolved {
		i := slices.IndexFunc(c.modules, func(m module) bool { return m.path == v.Path })
		get = append(get, c.modules[i].String())
	}
	err = c.steps(dir,
		get,
		[]string{"mod", "tidy"},
		[]string{"build", "-o", os.DevNull, "./..."},
		[]string{"test", "./..."},
	)
	if err != nil {
		return nil, err
	}
	return c.resolved(dir)
}

// steps runs go commands in dir until one fails.
func (c *checker) steps(dir string, steps ...[]string) error {
	for _, args := range steps {
		if _, err := c.command(dir, "go", args...); err != nil {
			return err
		}
	}
	return nil
}

// resolved returns the versions of this repository's modules in the build
// list of the service in dir.
func (c *checker) resolved(dir string) ([]version, error) {
	out, err := c.command(dir, "go", "list", "-m", "-f", "{{.Path}} {{.Version}}", "all")
	if err != nil {
		return nil, err
	}
	var all []version
	for line := range strings.Lines(out) {
		path, v, _ := strings.Cut(strings.TrimSpace(line), " ")
		all = append(all, version{Path: path, Version: v})
	}
	return c.siblings(gomod{Require: all}), nil
}

// siblings returns the requirements that are modules of this repository.
func (c *checker) siblings(g gomod) []version {
	var out []version
	for _, r := range g.Require {
		if slices.ContainsFunc(c.modules, func(m module) bool { return m.path == r.Path }) {
			out = append(out, r)
		}
	}
	return out
}

func (c *checker) isReleased(v version) bool {
	i := slices.IndexFunc(c.modules, func(m module) bool { return m.path == v.Path })
	return i >= 0 && slices.Contains(c.tags, strings.TrimPrefix(c.modules[i].dir+"/"+v.Version, "/"))
}

func (c *checker) readGoMod(file string) (gomod, error) {
	var mod gomod
	out, err := c.command(c.tmp, "go", "mod", "edit", "-json", absolute(file))
	if err != nil {
		return mod, err
	}
	if err := json.Unmarshal([]byte(out), &mod); err != nil {
		return mod, fmt.Errorf("read %s: %w", file, err)
	}
	return mod, nil
}

// command runs a program and returns its stdout. The error carries
// everything it printed.
func (c *checker) command(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, c.env
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", filepath.Base(name), strings.Join(args, " "), err, strings.TrimSpace(stdout.String()+stderr.String()))
	}
	return stdout.String(), nil
}

var release = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

// latest returns the highest release among the tags of the module in dir, or
// "" when it has none. Prereleases do not count.
func latest(tags []string, dir string) string {
	var best []int
	version := ""
	for _, tag := range tags {
		v := tag
		if dir != "" {
			var ok bool
			if v, ok = strings.CutPrefix(tag, dir+"/"); !ok {
				continue
			}
		}
		parts := release.FindStringSubmatch(v)
		if parts == nil {
			continue
		}
		var n []int
		for _, p := range parts[1:] {
			i, _ := strconv.Atoi(p) // the expression only matches digits
			n = append(n, i)
		}
		if slices.Compare(n, best) > 0 {
			best, version = n, v
		}
	}
	return version
}

// say prints a line of the report or the progress. A closed output is not a
// broken module, so it does not count as a failure.
func say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func absolute(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

func result(err error) string {
	if err != nil {
		return "**FAIL**"
	}
	return "ok"
}

// list formats versions for the report.
func list(versions []version) string {
	if len(versions) == 0 {
		return "none"
	}
	out := make([]string, len(versions))
	for i, v := range versions {
		out[i] = "`" + strings.TrimSuffix(v.String(), "@") + "`"
	}
	return strings.Join(out, ", ")
}
