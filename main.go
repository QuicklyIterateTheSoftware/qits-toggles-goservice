// Command qits-toggles-goservice is the platform's feature toggles: declared in code, decided by
// ordered rules, answered once per call chain, and retired when nothing uses them.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-integrations-golib/telemetry"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	"qits.wohlben.eu/qits-integrations-golib/tlsserve"
	"qits.wohlben.eu/qits-toggles-goservice/internal/announce"
	"qits.wohlben.eu/qits-toggles-goservice/internal/config"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/ingress"
	"qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/server"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
	"qits.wohlben.eu/qits-toggles-goservice/migrations"
)

const appName = "qits-toggles-goservice"

func main() { os.Exit(start(nil)) }

// start runs the service until a signal stops it and answers the exit code. listening, when not nil,
// is told the bound addresses.
func start(listening func(plain, secure net.Addr)) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	stopHangups := ignoreHangups(slog.Default())
	err := runService(ctx, listening)
	stopHangups()
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "qits-toggles-goservice stopped: %v\n", err)
		slog.Error("qits-toggles-goservice stopped", "error", err)
		return 1
	}
	return 0
}

func ignoreHangups(log *slog.Logger) func() {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range hup {
			log.Warn("ignored a SIGHUP: only SIGINT and SIGTERM stop this service")
		}
	}()
	return func() {
		signal.Stop(hup)
		close(hup)
		<-done
	}
}

func runService(ctx context.Context, listening func(plain, secure net.Addr)) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	tokens, err := auth.FromEnv()
	if err != nil {
		return err
	}
	certificate, err := certificateFromEnv(cfg, tokens)
	if err != nil {
		return err
	}
	shutdownTel, err := telemetry.Setup(ctx, telemetry.Options{Tokens: tokens})
	switch {
	case errors.Is(err, telemetry.ErrNoEndpoint):
		shutdownTel = func(context.Context) error { return nil }
	case err != nil:
		return err
	}
	defer func() { _ = shutdownTel(context.Background()) }()

	log := telemetry.Logger(appName)
	slog.SetDefault(log)

	pool, err := db.OpenFromEnv(ctx)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer pool.Close()
	if _, err := db.Migrate(ctx, pool, migrations.FS, db.MigrateOptions{}); err != nil {
		return fmt.Errorf("migrate the database: %w", err)
	}
	events, err := openEventstreamDB(ctx)
	if err != nil {
		return err
	}
	defer events.Close()
	bus, err := eventstream.New(eventstream.Options{
		Tokens:    tokens,
		Client:    httpx.NewClient(nil),
		DB:        events,
		Logger:    telemetry.Logger("eventstream"),
		Publisher: appName,
	})
	if err != nil {
		return err
	}
	toggles := store.Open(pool)
	announcer := announce.New(toggles, bus.Publish, log)
	toggles.OnChange = announcer.Changed
	done, err := toggles.Reconcile(ctx, declared.Toggles)
	if err != nil {
		return fmt.Errorf("reconcile the declared toggles: %w", err)
	}
	log.Info("toggles reconciled", "created", done.Created, "kept", done.Kept, "deleted", done.Deleted)

	// These go on until the last request is answered, since that one may change rules. They end
	// before the databases close.
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	var working sync.WaitGroup
	defer func() {
		stop()
		working.Wait()
	}()
	working.Go(func() { toggles.KeepPurging(work, cfg.FreezeTTL, time.Minute, log) })
	working.Go(func() { bus.Run(work) })
	working.Go(func() { announcer.Run(work) })

	var probes health.Registry
	probes.AddReadiness("database", pool.Ping)
	probes.AddReadiness("eventstream database", events.Ping)
	if certificate != nil {
		probes.AddReadiness("public-certificate", func(context.Context) error {
			if !certificate.Ready() {
				return errors.New("no public certificate yet")
			}
			return nil
		})
	}

	validator := auth.NewValidator()
	api := server.New(server.Deps{
		Auth:  validator,
		Store: toggles,
		Retirement: &retirement.Run{
			Store: toggles,
			Peers: &retirement.Client{
				HTTP:        httpx.NewClient(tokens),
				Maintenance: cfg.MaintenanceURL,
				Projects:    cfg.ProjectsURL,
				Deployments: cfg.DeploymentsURL,
			},
			After:   cfg.RetireAfter,
			Project: cfg.RetireProject,
			Log:     log,
		},
		Probes: &probes,
		Log:    log,
	})
	handler := ingress.Wrap(api, ingressOptions(cfg, certificate, validator, tokens, log))

	plain, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	opts := tlsserve.Options{
		PlainListener: plain,
		Log:           log,
		Linger:        30 * time.Second,
		ShutdownDelay: -1,
	}
	var secure net.Addr
	if certificate != nil {
		tl, err := net.Listen("tcp", cfg.TLSAddr)
		if err != nil {
			plain.Close()
			return err
		}
		opts.Source, opts.TLSListener, opts.ShutdownDelay, secure = certificate, tl, 0, tl.Addr()
	}
	log.Info("qits-toggles-goservice listening",
		"addr", plain.Addr().String(),
		"tls", secure != nil,
		"gate", certificate != nil && cfg.Gate)
	if listening != nil {
		listening(plain.Addr(), secure)
	}
	return tlsserve.Serve(ctx, handler, opts)
}

// openEventstreamDB is the migrated database of the event library: what qits-events did not take yet.
func openEventstreamDB(ctx context.Context) (*db.Pool, error) {
	cfg, err := db.ConfigFromPrefix("QITS_RESOURCE_EVENTSTREAM")
	if err != nil {
		return nil, fmt.Errorf("the eventstream database: %w", err)
	}
	pool, err := db.Open(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open the eventstream database: %w", err)
	}
	if _, err := db.Migrate(ctx, pool, eventstream.Migrations, db.MigrateOptions{}); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate the eventstream database: %w", err)
	}
	return pool, nil
}

func certificateFromEnv(cfg config.Config, tokens tlscert.TokenSource) (*tlscert.Holder, error) {
	if !cfg.TLS {
		return nil, nil
	}
	if strings.TrimSpace(os.Getenv(tlscert.EnvCertFile)) == "" && strings.TrimSpace(os.Getenv(tlscert.EnvKeyFile)) == "" {
		return nil, nil
	}
	return tlscert.New(tlscert.Options{Tokens: tokens})
}

func ingressOptions(
	cfg config.Config,
	certificate *tlscert.Holder,
	validator *auth.Validator,
	tokens *auth.ClientCredentials,
	log *slog.Logger,
) ingress.Options {
	if certificate == nil {
		return ingress.Options{}
	}
	o := ingress.Options{CORS: cfg.CORS, Domain: cfg.Domain}
	if cfg.Gate {
		o.Gate = &auth.Normalizer{Validator: validator, Client: tokens, Log: log}
		o.Session = &auth.SessionGate{
			Client: tokens,
			Paths:  ingress.SessionPaths,
			Log:    log,
		}
	}
	return o
}
