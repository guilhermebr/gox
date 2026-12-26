package gox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"time"

	"github.com/guilhermebr/gox/pkg/admin"
	"github.com/guilhermebr/gox/pkg/config"
	"github.com/guilhermebr/gox/pkg/health"
	"github.com/guilhermebr/gox/pkg/lifecycle"
	"github.com/guilhermebr/gox/pkg/log"
	goxotel "github.com/guilhermebr/gox/pkg/otel"
)

// BaseConfig is the configuration every service has. Embed it in your own
// config struct and pass that to WithConfig.
type BaseConfig = config.Base

// Option declares one thing the app is made of or one behaviour of it.
type Option func(*Builder) error

// New builds an App: it applies the options, loads and validates config in
// one pass, builds the logger, runs every component factory, and wires the
// admin server. Nothing is started until Run. On error the returned error
// names what to fix, the components already built are discarded (see
// lifecycle.Discarder) and pending telemetry is exported.
func New(name string, opts ...Option) (*App, error) {
	if name == "" {
		return nil, errors.New("gox: New: name must not be empty")
	}
	b := newBuilder(name)
	for _, o := range opts {
		if err := o(b); err != nil {
			return nil, fmt.Errorf("gox: %w", err)
		}
	}
	return b.build()
}

// MustNew is New for main(): --help and --version print and exit 0, any
// other error prints to stderr and exits 1.
func MustNew(name string, opts ...Option) *App {
	a, err := New(name, opts...)
	if err != nil {
		exit(err)
	}
	return a
}

// exit ends main() the way every Must function does: the text of --help or
// --version on stdout and code 0, any other error on stderr and code 1.
func exit(err error) {
	var help *config.HelpError
	var version *config.VersionError
	switch {
	case errors.As(err, &help):
		_, _ = fmt.Fprintln(os.Stdout, help.Usage)
		os.Exit(0)
	case errors.As(err, &version):
		_, _ = fmt.Fprintln(os.Stdout, version.Info)
		os.Exit(0)
	}
	_, _ = fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// LoadConfig loads dst (which must embed BaseConfig) from the environment
// under the service's default prefix, without building an App. Use it when
// a value in the config decides which options to pass to New, such as a
// ROLE that selects components. New loads the same struct again; that is
// cheap and keeps one source of truth.
//
// --help and --version come back as errors, which suits a test; main() wants
// MustLoadConfig, which prints them.
func LoadConfig(name string, dst any) error {
	base, ok := config.BaseOf(dst)
	if !ok {
		return fmt.Errorf("gox: LoadConfig: %T must embed gox.BaseConfig", dst)
	}
	base.ServiceName = name
	err := config.Load(newBuilder(name).prefixOrDefault(), dst)
	var help *config.HelpError
	if errors.As(err, &help) {
		return &config.HelpError{Usage: help.Usage + "\n\n" + loadConfigHelpNote}
	}
	return err
}

// loadConfigHelpNote closes the usage of LoadConfig, which runs before the
// options are known and so cannot list the sections they declare.
const loadConfigHelpNote = "Variables of the feature packages this service enables, such as postgres.Enable(), are not listed here."

// MustLoadConfig is LoadConfig for main(): --help and --version print and
// exit 0, any other error prints to stderr and exits 1. It exits before New
// runs, so --help lists the variables of dst and not the sections that
// feature packages add, and says so. WithVersion has not been applied either:
// set Version on dst first for --version to print it.
func MustLoadConfig(name string, dst any) {
	if err := LoadConfig(name, dst); err != nil {
		exit(err)
	}
}

// ---- Feature options provided by the root ----

// Component adds any user component at StageUser. It is the escape hatch
// for things gox has no option for.
func Component(c lifecycle.Component) Option {
	return func(b *Builder) error {
		if c == nil {
			return errors.New("Component(nil)")
		}
		b.Component(StageUser, func(*App) (lifecycle.Component, error) { return c, nil })
		return nil
	}
}

// Periodic runs fn every interval as a component: staggered first run,
// panic recovery, errors logged, stopped with the app.
func Periodic(name string, every time.Duration, fn func(context.Context) error) Option {
	return func(b *Builder) error {
		if every <= 0 {
			return fmt.Errorf("Periodic(%q): interval must be > 0", name)
		}
		b.Component(StageUser, func(a *App) (lifecycle.Component, error) {
			return lifecycle.Periodic(name, every, fn, lifecycle.WithPeriodicLogger(a.Log())), nil
		})
		return nil
	}
}

// ---- Behaviour options ----

// WithVersion sets the build version reported in logs and on /version.
func WithVersion(v string) Option {
	return func(b *Builder) error {
		b.version = v
		return nil
	}
}

// WithEnvAlias makes the variable name (without the service prefix, such
// as "POSTGRES_URL") fall back to another environment variable when it is
// not set: the name a platform injects ("DATABASE_URL") or one a service
// already deployed under. The service's own variable always wins.
func WithEnvAlias(name, alias string) Option {
	return func(b *Builder) error {
		if name == "" || alias == "" {
			return fmt.Errorf("WithEnvAlias needs a variable name and an alias")
		}
		b.aliases = append(b.aliases, envAlias{name: name, alias: alias})
		return nil
	}
}

// WithConfigPrefix sets the environment prefix. The default is the
// uppercased service name; "" means unprefixed variables (HTTP_ADDR, ...).
func WithConfigPrefix(p string) Option {
	return func(b *Builder) error {
		b.prefix = &p
		return nil
	}
}

// WithConfig registers the service's own config struct, which must embed
// BaseConfig. It is loaded and validated in the same pass as everything else.
func WithConfig(dst any) Option {
	return func(b *Builder) error {
		if dst == nil {
			return errors.New("WithConfig(nil)")
		}
		if _, ok := config.BaseOf(dst); !ok {
			return fmt.Errorf("WithConfig: %T must embed gox.BaseConfig", dst)
		}
		b.userCfg = dst
		return nil
	}
}

// WithShutdownTimeout sets the default per-component stop budget. The
// SHUTDOWN_TIMEOUT variable still overrides it.
func WithShutdownTimeout(d time.Duration) Option {
	return func(b *Builder) error {
		b.shutdownTimeout = d
		return nil
	}
}

// WithoutAdminServer disables the ops server.
func WithoutAdminServer() Option {
	return func(b *Builder) error {
		b.adminDisabled = true
		return nil
	}
}

// WithLogger replaces the logger gox would build from config.
func WithLogger(l *slog.Logger) Option {
	return func(b *Builder) error {
		if l == nil {
			return errors.New("WithLogger(nil)")
		}
		b.logger = l
		return nil
	}
}

// WithLogHandler wraps the handler of the logger gox builds from config;
// level, format, context attributes and the service attribute stay as
// configured. fn receives the JSON or text handler and returns the handler to
// use in its place, such as one that masks sensitive attributes; every record
// of the service goes through it, the ones gox's own middleware writes
// included. The handler it returns must wrap again in WithAttrs and
// WithGroup: the service attribute and the request fields of the access log
// reach it through WithAttrs, not through Handle. The request id and the
// trace and span ids reach it as attributes of the record. Its Enabled
// should delegate to the handler it received, which answers from LOG_LEVEL.
// Several are applied in the order given: the first is closest to the
// output. It has no effect together with WithLogger, which replaces the
// logger: New returns an error when both are given.
func WithLogHandler(fn func(slog.Handler) slog.Handler) Option {
	return func(b *Builder) error {
		if fn == nil {
			return errors.New("WithLogHandler(nil)")
		}
		b.logHandlers = append(b.logHandlers, fn)
		return nil
	}
}

// build runs the parts of New that need the applied options.
func (b *Builder) build() (*App, error) {
	if b.logger != nil && len(b.logHandlers) > 0 {
		return nil, errors.New("gox: WithLogHandler has no effect together with WithLogger, which replaces the logger gox builds: drop WithLogger, or wrap the handler of the logger you pass to it")
	}
	prefix := b.prefixOrDefault()

	base := &config.Base{ServiceName: b.name, Version: b.version}
	if b.shutdownTimeout > 0 {
		base.Shutdown.Timeout = b.shutdownTimeout
	}
	var dst any = base
	if b.userCfg != nil {
		dst = b.userCfg
		ub, _ := config.BaseOf(b.userCfg)
		*ub = *base
		base = ub
	}
	for _, al := range b.aliases {
		name := config.EnvName(prefix, al.name)
		if _, set := os.LookupEnv(name); !set {
			if v, ok := os.LookupEnv(al.alias); ok {
				_ = os.Setenv(name, v)
			}
		}
	}
	if err := config.LoadSections(prefix, dst, b.sections); err != nil {
		return nil, err
	}

	logger := b.logger
	if logger == nil {
		logOpts := []log.Option{log.WithContextAttrs(goxotel.LogAttrs)}
		returnedNil := false
		for _, wrap := range b.logHandlers {
			logOpts = append(logOpts, log.WithHandler(func(h slog.Handler) slog.Handler {
				if wrapped := wrap(h); wrapped != nil {
					return wrapped
				}
				returnedNil = true
				return h
			}))
		}
		var err error
		logger, err = log.New(log.Config{
			Level:       base.Log.Level,
			Format:      base.Log.Format,
			Environment: base.Environment,
		}, logOpts...)
		if err != nil {
			return nil, fmt.Errorf("gox: %w", err)
		}
		if returnedNil {
			return nil, errors.New("gox: WithLogHandler: the function returned a nil handler; return the handler it received to leave it unwrapped")
		}
		logger = logger.With(slog.String("service", base.ServiceName))
		slog.SetDefault(logger)
	}

	providers, err := goxotel.Setup(context.Background(), goxotel.Config{
		ServiceName: base.ServiceName,
		Version:     base.Version,
		Environment: base.Environment,
		Enabled:     base.Otel.Enabled,
		Endpoint:    base.Otel.Endpoint,
		Protocol:    base.Otel.Protocol,
		Insecure:    base.Otel.Insecure,
	})
	if err != nil {
		return nil, fmt.Errorf("gox: %w", err)
	}

	a := &App{
		name:     b.name,
		prefix:   prefix,
		cfg:      base,
		userCfg:  dst,
		sections: b.sections,
		log:      logger,
		health:   health.NewRegistry(),
		manager: lifecycle.NewManager(
			lifecycle.WithLogger(logger),
			lifecycle.WithStopTimeout(base.Shutdown.Timeout),
		),
		values:  b.values,
		mappers: b.mappers,
		otel:    providers,
	}
	if b.httpClient {
		b.buildHTTPClient(a)
	}

	if err := b.assemble(a); err != nil {
		if discardErr := a.manager.Discard(context.Background()); discardErr != nil {
			err = errors.Join(err, discardErr)
		}
		if a.otel.Exporting() {
			// The flush can take seconds when the collector is down; the
			// cause must not wait for it.
			a.log.Error("building the app failed", slog.String("error", err.Error()))
		}
		a.flush()
		return nil, err
	}

	if !b.adminDisabled {
		srv := admin.New(admin.Config{Addr: base.Admin.Addr}, a.health,
			admin.Info{Service: base.ServiceName, Version: base.Version},
			admin.WithLogger(logger))
		srv.Handle("GET /metrics", providers.Metrics)
		a.add(int(stageAdmin), srv)
	}
	return a, nil
}

// assemble runs what the options registered: setups, component factories in
// stage order, then finishes. When it fails, the components it already added
// to a are the caller's to discard.
func (b *Builder) assemble(a *App) error {
	for _, fn := range b.setups {
		if err := fn(a); err != nil {
			return fmt.Errorf("gox: %w", err)
		}
	}
	sort.SliceStable(b.factories, func(i, j int) bool { return b.factories[i].stage < b.factories[j].stage })
	for _, f := range b.factories {
		c, err := f.fn(a)
		if err != nil {
			return fmt.Errorf("gox: building component at stage %d: %w", f.stage, err)
		}
		if c == nil {
			return fmt.Errorf("gox: component factory at stage %d returned nil", f.stage)
		}
		a.add(int(f.stage), c)
	}

	for _, fn := range b.finishes {
		if err := fn(a); err != nil {
			return fmt.Errorf("gox: %w", err)
		}
	}
	return nil
}
