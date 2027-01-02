package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/metrics"
)

const programName = "envoy-login"

// Run is the program from its settings to the end of ctx. Its error is why it cannot go on.
func Run(ctx context.Context, settings Settings, log *slog.Logger) error {
	listener, err := net.Listen("tcp", settings.MetricsListenAddr)
	if err != nil {
		return fmt.Errorf("%s: %w", metricsListenSetting, err)
	}
	registry := metrics.New()
	options := loginOptions(settings, registry, log)
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", registry.Handler())
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	defer server.Close()
	failed := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("serve %s: %w", metricsListenSetting, err)
		}
	}()
	log.Info("envoy-login: started", "metrics", listener.Addr().String(), "servers", strings.Join(options.NATS.URLs, ","))
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		return nil
	}
}

// loginOptions is what the program's login is opened with.
func loginOptions(settings Settings, registry *metrics.Registry, log *slog.Logger) natslogin.Options {
	return natslogin.Options{NATS: settings.Login.NATS, Registry: registry, Log: log, Program: programName, Programs: settings.Programs}
}
