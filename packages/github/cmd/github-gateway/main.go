// Command github-gateway serves the GitHub gateway (packages/github/gateway) from the settings in
// its environment, which settings.go reads, and /healthz and /metrics on an admin port of its own.
package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/legion/github/gateway"
	"github.com/sjawhar/legion/github/gateway/budget"
	"github.com/sjawhar/legion/github/gateway/immutable"
	"github.com/sjawhar/legion/github/gateway/schema"
	"github.com/sjawhar/legion/github/gateway/tokens"
	"github.com/sjawhar/legion/github/gateway/validators"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stderr)
	stop()
	os.Exit(code)
}

// Bounds of the command's own waits: a request to GitHub or an issuer at boot, one schema apply, a
// check of /healthz, and the drain of requests under way at shutdown.
const (
	bootBound     = 30 * time.Second
	applyBound    = 30 * time.Second
	healthBound   = 2 * time.Second
	shutdownBound = 20 * time.Second
)

// run serves until ctx ends and answers the exit status: 0 after ctx ended, 2 for a setting it
// refuses, 1 when it cannot start.
func run(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintf(stderr, "github-gateway: takes no arguments, only the settings of its environment; got %q\n", args[0])
		return 2
	}
	cfg, err := load(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "github-gateway: %v\n", err)
		return 2
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	if err := serve(ctx, cfg, log); err != nil {
		log.Error("github gateway: cannot start", "err", err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, cfg settings, log *slog.Logger) error {
	pool, err := pgxpool.New(ctx, cfg.databaseURL)
	if err != nil {
		return errors.New("open the database pool")
	}
	defer pool.Close()
	if applySchema(ctx, pool, log) != nil {
		background, stop := context.WithCancel(ctx)
		applying := make(chan struct{})
		go func() {
			defer close(applying)
			keepApplying(background, pool, log)
		}()
		defer func() {
			stop()
			<-applying
		}()
	}

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	counted := budget.New(registry, log, time.Now)
	block, err := aes.NewCipher(cfg.sealKey)
	if err != nil {
		return fmt.Errorf("the token seal key: %w", err)
	}
	seal, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("the token seal key: %w", err)
	}
	boot, cancelBoot := context.WithTimeout(ctx, bootBound)
	defer cancelBoot()
	held, err := tokens.New(boot, tokens.Config{
		AppID: cfg.appID, Key: cfg.appKey, APIURL: cfg.apiURL, HTTP: &http.Client{Timeout: bootBound},
		Pool: pool, Seal: seal, Now: time.Now, Budget: counted,
	})
	if err != nil {
		return fmt.Errorf("read the App's installations: %w", err)
	}
	bucket, err := immutable.NewGCS(boot, cfg.bucket)
	if err != nil {
		return fmt.Errorf("open the bucket: %w", err)
	}
	var verifiers callerid.Verifiers
	for _, issuer := range cfg.issuers {
		verifier, err := callerid.NewVerifier(boot, callerid.Config{Issuer: issuer, Audience: cfg.audience, Client: &http.Client{Timeout: bootBound}})
		if err != nil {
			return fmt.Errorf("read issuer %s: %w", issuer, err)
		}
		verifiers = append(verifiers, verifier)
	}
	server, err := gateway.New(gateway.Config{
		Tokens:     held,
		Validators: validators.New(pool, cfg.memoryBytes/2),
		Immutable:  immutable.New(bucket, cfg.memoryBytes/2),
		Budget:     counted,
		Verifiers:  verifiers,
		Delegators: cfg.delegators,
		AppSource:  cfg.appSource,
		APIURL:     cfg.apiURL,
		Pool:       pool,
		Log:        log,
	})
	if err != nil {
		return err
	}
	defer server.Close()

	api, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		return fmt.Errorf("GITHUB_GATEWAY_LISTEN: %w", err)
	}
	admin, err := net.Listen("tcp", cfg.adminListen)
	if err != nil {
		_ = api.Close()
		return fmt.Errorf("GITHUB_GATEWAY_ADMIN_LISTEN: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { healthz(w, r, pool, bucket, counted) })
	servers := []*http.Server{
		{Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second},
		{Handler: mux, ReadHeaderTimeout: 10 * time.Second},
	}
	failed := make(chan error, len(servers))
	for i, listener := range []net.Listener{api, admin} {
		go func() {
			if err := servers[i].Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}()
	}
	log.Info("github gateway: listening", "addr", api.Addr().String(), "admin_addr", admin.Addr().String())
	var served error
	select {
	case <-ctx.Done():
	case served = <-failed:
	}
	drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownBound)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(drain)
	}
	return served
}

// applySchema applies the gateway's schema once, within applyBound.
func applySchema(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) error {
	attempt, cancel := context.WithTimeout(ctx, applyBound)
	defer cancel()
	if err := schema.Apply(attempt, pool); err != nil {
		log.Warn("github gateway: the schema could not be applied; serving without the database", "err", err)
		return err
	}
	log.Info("github gateway: the schema is applied")
	return nil
}

// keepApplying applies the schema again until it applies or ctx ends, each wait twice the last up
// to half a minute: the gateway serves degraded meanwhile, and a database that comes back gets its
// schema before the gateway's writes reach it.
func keepApplying(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if applySchema(ctx, pool, log) == nil {
			return
		}
	}
}

// health is /healthz's body: whether the database and the bucket answer, and each rate-limit
// window the gateway has read from GitHub's answers.
type health struct {
	Database string          `json:"database"`
	Bucket   string          `json:"bucket"`
	Windows  []budget.Window `json:"windows"`
}

// healthz answers 200 whenever the command serves: it started only once it held the App's key and
// had read its installations, and it serves degraded without its database.
func healthz(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, bucket immutable.Bucket, counted *budget.Budget) {
	ctx, cancel := context.WithTimeout(r.Context(), healthBound)
	defer cancel()
	h := health{Database: "ok", Bucket: "ok", Windows: counted.Windows()}
	if err := pool.Ping(ctx); err != nil {
		h.Database = "unreachable"
	}
	// An object no one writes answers not found from a bucket that is there and readable.
	if body, _, err := bucket.Open(ctx, "healthz/absent"); err == nil {
		_ = body.Close()
	} else if !errors.Is(err, immutable.ErrNotFound) {
		h.Bucket = "unreachable"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h)
}
