// Command standalone uses gox packages without the framework: there is no
// gox.New, no configuration loader and no OpenTelemetry in this binary. It
// owns its main and takes only the logger, the lifecycle manager, the health
// registry, the coded errors and the JSON helpers.
//
//	go run ./examples/standalone -addr :8080
//	curl localhost:8080/items/1
//	curl localhost:8080/items/9
//	curl localhost:8080/readyz
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	goxerrors "github.com/guilhermebr/gox/pkg/errors"
	"github.com/guilhermebr/gox/pkg/health"
	"github.com/guilhermebr/gox/pkg/httpx"
	"github.com/guilhermebr/gox/pkg/lifecycle"
	"github.com/guilhermebr/gox/pkg/log"
)

// Stages: lower starts first and stops last, so the server stops taking
// requests before the job it reports on goes away.
const (
	stageJobs = iota
	stageServers
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	flag.Parse()
	if err := run(*addr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(addr string) error {
	logger, err := log.New(log.Config{Level: "info", Format: "auto", Environment: os.Getenv("ENVIRONMENT")})
	if err != nil {
		return err
	}

	// The heartbeat stands for the work a service does in the background. The
	// readiness check fails until it has run once.
	var beats atomic.Int64
	heartbeat := lifecycle.Periodic("heartbeat", 10*time.Second,
		func(context.Context) error {
			beats.Add(1)
			return nil
		},
		lifecycle.WithPeriodicLogger(logger),
		lifecycle.WithInitialDelay(0),
	)

	checks := health.NewRegistry()
	checks.AddReadiness("heartbeat", func(context.Context) error {
		if beats.Load() == 0 {
			return errors.New("no heartbeat yet")
		}
		return nil
	})

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", checks.LivenessHandler())
	mux.Handle("GET /readyz", checks.ReadinessHandler())
	mux.HandleFunc("GET /items/{id}", getItem)

	manager := lifecycle.NewManager(lifecycle.WithLogger(logger), lifecycle.WithStopTimeout(10*time.Second))
	manager.Add(stageJobs, heartbeat)
	manager.Add(stageServers, &server{
		srv: &http.Server{Addr: addr, Handler: withLogger(logger, mux), ReadHeaderTimeout: 5 * time.Second},
		log: logger,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := manager.Start(ctx); err != nil {
		return err
	}
	checks.SetReady(true)

	// Wait returns nil on a signal and the error of a component whose Run
	// failed otherwise. Either way everything that started is stopped, in
	// reverse order.
	runErr := manager.Wait(ctx)
	checks.SetReady(false)
	return errors.Join(runErr, manager.Stop(context.Background()))
}

var items = map[string]string{"1": "keyboard", "2": "monitor"}

func getItem(w http.ResponseWriter, r *http.Request) {
	name, ok := items[r.PathValue("id")]
	if !ok {
		// A coded error becomes the status and the JSON envelope: 404 here.
		httpx.Error(w, r, goxerrors.NotFound("item %s not found", r.PathValue("id")))
		return
	}
	_ = httpx.JSON(w, http.StatusOK, map[string]string{"id": r.PathValue("id"), "name": name})
}

// withLogger puts the logger in the request context, where httpx.Error looks
// for it when it logs a server-side failure.
func withLogger(l *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(log.WithContext(r.Context(), l)))
	})
}

// server adapts an http.Server to the lifecycle contract: Start binds the
// port, so a port in use fails the start, Run serves until Stop shuts the
// server down, and a serve error ends the whole program through
// Manager.Wait.
type server struct {
	srv *http.Server
	log *slog.Logger
	ln  net.Listener
}

func (s *server) Name() string { return "http" }

func (s *server) Start(ctx context.Context) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.srv.Addr)
	if err != nil {
		return err
	}
	s.ln = ln
	s.log.Info("listening", slog.String("addr", ln.Addr().String()))
	return nil
}

func (s *server) Run(context.Context) error {
	if err := s.srv.Serve(s.ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *server) Stop(ctx context.Context) error {
	return s.srv.Shutdown(ctx)
}
