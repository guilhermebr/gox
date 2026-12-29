// Command gox is the framework's CLI.
//
//	gox new <name> [-module PATH] [-dir DIR] [-postgres] [-web] [-gox-dir DIR]
//	gox migration <name> [-dir DIR]
//	gox docs [-root DIR] [-o FILE] [-check]
//
// new renders a service that builds, tests, runs and answers /healthz with
// zero edits. It exits 0 when the service is ready, 1 when the files could
// not be written, 2 on bad usage and 3 when the files are in place but
// go mod tidy failed; stderr then lists the steps that finish the service.
// migration writes the next numbered pair of SQL migration files. docs
// regenerates llm.txt from source (or verifies it).
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/guilhermebr/gox/cmd/gox/internal/llmdoc"
	"github.com/guilhermebr/gox/cmd/gox/internal/migration"
	"github.com/guilhermebr/gox/cmd/gox/internal/scaffold"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "new":
		os.Exit(newService(os.Args[2:]))
	case "migration":
		os.Exit(newMigration(os.Args[2:]))
	case "docs":
		os.Exit(docs(os.Args[2:]))
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage:")
	fmt.Fprintln(os.Stderr, "  gox new <name> [-module PATH] [-dir DIR] [-postgres] [-web] [-gox-dir DIR]")
	fmt.Fprintln(os.Stderr, "  gox migration <name> [-dir DIR]")
	fmt.Fprintln(os.Stderr, "  gox docs [-root DIR] [-o FILE] [-check]")
}

func newMigration(args []string) int {
	fs := flag.NewFlagSet("migration", flag.ContinueOnError)
	dir := fs.String("dir", "migrations", "directory holding the service's migrations")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: gox migration <name> [flags]")
		fs.PrintDefaults()
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fs.Usage()
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	up, down, err := migration.Create(*dir, args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("created %s\ncreated %s\n", up, down)
	return 0
}

// exitNotTidied is new's exit code when every file was written but
// go mod tidy failed: the service is kept and needs its dependencies
// resolved. 1 stays for errors that leave no complete service.
const exitNotTidied = 3

func newService(args []string) int {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	module := fs.String("module", "", "Go module path (default: github.com/<user>/<name> is NOT guessed; default is the name)")
	dir := fs.String("dir", "", "target directory (default ./<name>)")
	postgres := fs.Bool("postgres", false, "add gox/postgres with a migrations package")
	web := fs.Bool("web", false, "add gox/web with a layout, a home page and static assets")
	goxDir := fs.String("gox-dir", "", "use a local gox checkout via replace directives (development)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: gox new <name> [flags]")
		fs.PrintDefaults()
		fmt.Fprintln(os.Stderr, "exit codes: 0 service ready, 1 files not written, 2 bad usage, 3 files written but go mod tidy failed")
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fs.Usage()
		return 2
	}
	name := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *module == "" {
		*module = name
	}
	if *dir == "" {
		*dir = name
	}
	if *goxDir != "" {
		abs, err := filepath.Abs(*goxDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		*goxDir = abs
	}
	files, err := scaffold.Render(scaffold.Options{Name: name, Module: *module, Postgres: *postgres, Web: *web, GoxDir: *goxDir})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := scaffold.Write(*dir, files); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("created %s (%d files)\n", *dir, len(files))

	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir = *dir
	tidy.Stdout, tidy.Stderr = os.Stdout, os.Stderr
	if err := tidy.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "\ngo mod tidy failed (%v). The files in %s are complete; fix the cause above, then finish from there:\n%s", err, *dir, steps(name, *dir, *postgres, *web, "go mod tidy"))
		return exitNotTidied
	}
	fmt.Printf("\nnext:\n%s", steps(name, *dir, *postgres, *web))
	return 0
}

// steps lists what to run to start the service in dir, one indented line
// each: pending first, then whatever make run needs, then make run.
func steps(name, dir string, postgres, web bool, pending ...string) string {
	lines := append([]string{"cd " + dir}, pending...)
	if postgres {
		prefix := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		lines = append(lines, fmt.Sprintf("export %s_POSTGRES_URL=postgres://user:pass@localhost:5432/%s?sslmode=disable", prefix, name))
	}
	lines = append(lines, "make run                # :8080 public, :9090 admin", "make test lint")
	if web {
		lines = append(lines, "make assets             # vendor htmx and Alpine.js into static/js")
	}
	lines = append(lines, "read AGENTS.md before handing it to an agent")
	return "  " + strings.Join(lines, "\n  ") + "\n"
}

// spec lists what llm.txt documents, in order. Adding a feature package
// means adding a line here. The root's API comes from the root package and
// its env vars from pkg/config.Base, hence two entries.
func spec(root string) llmdoc.Spec {
	return llmdoc.Spec{
		Fragments: filepath.Join(root, "docs", "llm"),
		Packages: []llmdoc.Package{
			{Title: "gox (root)", ImportPath: "github.com/guilhermebr/gox", Dir: root},
			{Title: "gox (root)", ImportPath: "github.com/guilhermebr/gox", Dir: filepath.Join(root, "pkg", "config"), Config: "Base", ConfigOnly: true},
			{Title: "postgres", ImportPath: "github.com/guilhermebr/gox/postgres", Dir: filepath.Join(root, "postgres"), Config: "Config", Section: "POSTGRES", DeclaredBy: "postgres.Enable()"},
			{Title: "pgmigrate (SQL migrations without gox.New)", ImportPath: "github.com/guilhermebr/gox/postgres/pgmigrate", Dir: filepath.Join(root, "postgres", "pgmigrate")},
			{Title: "pgpool (a pinged pgx pool without gox.New)", ImportPath: "github.com/guilhermebr/gox/postgres/pgpool", Dir: filepath.Join(root, "postgres", "pgpool")},
			{Title: "jobs", ImportPath: "github.com/guilhermebr/gox/jobs", Dir: filepath.Join(root, "jobs"), Config: "Config", Section: "JOBS", DeclaredBy: "jobs.Enable()"},
			{Title: "jwt", ImportPath: "github.com/guilhermebr/gox/jwt", Dir: filepath.Join(root, "jwt"), Config: "Config", Section: "JWT", DeclaredBy: "jwt.Enable()"},
			{Title: "openapi", ImportPath: "github.com/guilhermebr/gox/openapi", Dir: filepath.Join(root, "openapi")},
			{Title: "opt (tri-state fields for PATCH and sparse JSON)", ImportPath: "github.com/guilhermebr/gox/pkg/opt", Dir: filepath.Join(root, "pkg", "opt")},
			{Title: "ratelimit (a keyed token bucket; standard library only)", ImportPath: "github.com/guilhermebr/gox/pkg/ratelimit", Dir: filepath.Join(root, "pkg", "ratelimit")},
			{Title: "buildinfo (version, commit and date of the running binary; standard library only)", ImportPath: "github.com/guilhermebr/gox/pkg/buildinfo", Dir: filepath.Join(root, "pkg", "buildinfo")},
			{Title: "monetary (money as integer minor units with a currency or arbitrary precision)", ImportPath: "github.com/guilhermebr/gox/monetary", Dir: filepath.Join(root, "monetary")},
			{Title: "i18n (catalogs, locale matching and the locale middleware)", ImportPath: "github.com/guilhermebr/gox/pkg/i18n", Dir: filepath.Join(root, "pkg", "i18n")},
			{Title: "sse (the Hub, Update and Transport behind gox.WithSSE)", ImportPath: "github.com/guilhermebr/gox/pkg/sse", Dir: filepath.Join(root, "pkg", "sse")},
			{Title: "mail (the Message, Sender, SMTP, Restrict and Recorder)", ImportPath: "github.com/guilhermebr/gox/pkg/mail", Dir: filepath.Join(root, "pkg", "mail")},
			{Title: "mailgun", ImportPath: "github.com/guilhermebr/gox/providers/mailgun", Dir: filepath.Join(root, "providers", "mailgun"), Config: "Config", Section: "MAILGUN", DeclaredBy: "mailgun.Enable()"},
			{Title: "resend", ImportPath: "github.com/guilhermebr/gox/providers/resend", Dir: filepath.Join(root, "providers", "resend"), Config: "Config", Section: "RESEND", DeclaredBy: "resend.Enable()"},
			{Title: "storage (the Bucket interface and upload tokens)", ImportPath: "github.com/guilhermebr/gox/pkg/storage", Dir: filepath.Join(root, "pkg", "storage")},
			{Title: "storagetest (an in-memory Bucket for tests)", ImportPath: "github.com/guilhermebr/gox/pkg/storage/storagetest", Dir: filepath.Join(root, "pkg", "storage", "storagetest")},
			{Title: "posthog", ImportPath: "github.com/guilhermebr/gox/providers/posthog", Dir: filepath.Join(root, "providers", "posthog"), Config: "Config", Section: "POSTHOG", DeclaredBy: "posthog.Enable()"},
			{Title: "s3", ImportPath: "github.com/guilhermebr/gox/providers/s3", Dir: filepath.Join(root, "providers", "s3"), Config: "Config", Section: "S3", DeclaredBy: "s3.Enable()"},
			{Title: "stripe", ImportPath: "github.com/guilhermebr/gox/providers/stripe", Dir: filepath.Join(root, "providers", "stripe"), Config: "Config", Section: "STRIPE", DeclaredBy: "stripe.Enable()"},
			{Title: "supabase", ImportPath: "github.com/guilhermebr/gox/providers/supabase", Dir: filepath.Join(root, "providers", "supabase"), Config: "Config", Section: "SUPABASE", DeclaredBy: "supabase.Enable()"},
			{Title: "temporal", ImportPath: "github.com/guilhermebr/gox/providers/temporal", Dir: filepath.Join(root, "providers", "temporal"), Config: "Config", Section: "TEMPORAL", DeclaredBy: "temporal.Enable()"},
			{Title: "workos", ImportPath: "github.com/guilhermebr/gox/providers/workos", Dir: filepath.Join(root, "providers", "workos"), Config: "Config", Section: "WORKOS", DeclaredBy: "workos.Enable()"},
			{Title: "workostest (sessions and authenticated requests for tests)", ImportPath: "github.com/guilhermebr/gox/providers/workos/workostest", Dir: filepath.Join(root, "providers", "workos", "workostest")},
			{Title: "web", ImportPath: "github.com/guilhermebr/gox/web", Dir: filepath.Join(root, "web"), Config: "Config", Section: "WEB", DeclaredBy: "web.Enable()"},
		},
	}
}

func docs(args []string) int {
	fs := flag.NewFlagSet("docs", flag.ContinueOnError)
	root := fs.String("root", ".", "repository root")
	out := fs.String("o", "llm.txt", "output file (relative to root)")
	check := fs.Bool("check", false, "exit 1 if the output file is not current")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	generated, err := llmdoc.Generate(spec(*root))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	target := filepath.Join(*root, *out)
	if *check {
		current, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(current, generated) {
			fmt.Fprintf(os.Stderr, "%s is stale: run `make llm`\n", *out)
			return 1
		}
		fmt.Printf("%s is current\n", *out)
		return 0
	}
	if err := os.WriteFile(target, generated, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("wrote %s (%d bytes)\n", *out, len(generated))
	return 0
}
