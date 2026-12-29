# Use the logger without the framework

`pkg/log` builds the `slog.Logger` a gox service uses. A program that owns
its `main` can take it alone: no `gox.New`, no configuration loader. The
program decides where the settings come from and hands over a `log.Config`.

```go path=main.go
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"

	"github.com/guilhermebr/gox/pkg/log"
)

func main() {
	logger, err := newLogger(os.Getenv)
	if err != nil {
		// An unknown level or format is an error, not a silent default.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	// log.New does not touch the slog default. Install it here, once, if
	// the program or its libraries log through the slog package functions.
	slog.SetDefault(logger)

	// Fields carried by the context are stamped on every record written
	// with a context: this line has request_id=req-42.
	ctx := log.WithRequestID(context.Background(), "req-42")
	logger.InfoContext(ctx, "order accepted", slog.Int("items", 3))

	// A logger travels in the context too, with its own attributes.
	ctx = log.WithContext(ctx, logger.With(slog.String(log.KeyComponent, "billing")))
	charge(ctx)
}

func charge(ctx context.Context) {
	log.FromContext(ctx).InfoContext(ctx, "card charged")
}

// newLogger maps the program's own settings to a log.Config. The variable
// names are the program's choice; pkg/log reads no environment.
func newLogger(getenv func(string) string) (*slog.Logger, error) {
	// Standard error is the default output. WithWriter takes any io.Writer:
	// a file, a buffer in a test.
	var out io.Writer = os.Stdout
	if toStderr, _ := strconv.ParseBool(getenv("LOGGING_STDERR")); toStderr {
		out = os.Stderr
	}
	return log.New(log.Config{
		Level:  orDefault(getenv("LOGGING_LEVEL"), "info"), // debug, info, warn, error
		Format: orDefault(getenv("LOGGING_TYPE"), "text"),  // json, text, auto
		// With Format "auto", Environment "production" means JSON and
		// anything else means text.
		Environment: getenv("ENVIRONMENT"),
	}, log.WithWriter(out))
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
```

```go path=main_test.go
package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/guilhermebr/gox/pkg/log"
)

// A test gets its own logger over a buffer. Nothing global changes, so tests
// that log can run in parallel.
func TestLogsTheLevelItWasAskedFor(t *testing.T) {
	before := slog.Default()
	var buf bytes.Buffer
	logger, err := log.New(log.Config{Level: "warn", Format: "json"}, log.WithWriter(&buf))
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("dropped")
	logger.Warn("kept")

	if got := buf.String(); strings.Contains(got, "dropped") || !strings.Contains(got, `"msg":"kept"`) {
		t.Errorf("output = %s", got)
	}
	if slog.Default() != before {
		t.Error("log.New replaced the slog default")
	}
}
```

## Coming from the removed `logger` module

`github.com/guilhermebr/gox/logger` was removed from this repository.
`newLogger` above keeps its three variables and its defaults. What differs:

| `logger.NewLogger(prefix)` | `log.New(cfg, opts...)` |
|---|---|
| reads `LOGGING_LEVEL`, `LOGGING_TYPE`, `LOGGING_STDERR` and `ENVIRONMENT` itself | reads nothing; the program fills `log.Config` |
| installs the logger as the `slog` default | never does; call `slog.SetDefault` if you want it |
| writes to standard output unless `LOGGING_STDERR` is set | writes to standard error unless `WithWriter` says otherwise |
| `Type`: `json` or `text` | `Format`: `json`, `text` or `auto` |
| an unknown level or type falls back to a default | an unknown level or format is an error |
| with no level set, `ENVIRONMENT=development` means debug | an empty level is info; set `debug` yourself |
| with no type set, JSON unless `ENVIRONMENT=development` | `auto` is JSON only when `Environment` is `production` |

Levels and formats are matched without regard to case, and `warning` is
accepted for `warn`, as before.
