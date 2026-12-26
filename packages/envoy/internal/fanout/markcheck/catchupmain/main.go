// Command catchupmain is envoy-catchup as the joined rig runs it: cmd/catchup's program, which
// binds no reader of the sessions' verified transition history (its unboundHistory answers every
// read failed, so it admits no native registration), with catchuptest.Histories bound in its place,
// which answers every session as one created native. It is test code: only markcheck's cases build
// it (cmdtest.BuildCommand), from source, in their own go test run.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenfd"
)

func main() {
	// Register before the settings, the health listener or a NATS connection can hold the start.
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, os.Args[1:], os.Environ(), os.Stderr)
	stop()
	os.Exit(code)
}

// testSettings applies the settings only a build with the tag natslive reads (copy_ttl_natslive.go),
// to config before catchup.New; nil in a build without the tag.
var testSettings func(environ []string, config *catchup.Config) error

const healthListenFDEnv = "ENVOY_CATCHUP_TEST_HEALTH_FD"

func openHealthListener(environ []string, port uint16) (net.Listener, error) {
	raw, ok := "", false
	for _, entry := range environ {
		if value, found := strings.CutPrefix(entry, healthListenFDEnv+"="); found {
			raw, ok = value, true
		}
	}
	if !ok {
		return nil, errors.New(healthListenFDEnv + " is required")
	}
	socket, err := listenfd.Inspect(healthListenFDEnv, raw)
	if err != nil {
		return nil, err
	}
	if err := socket.CheckAgainst(listenfd.Setting{}, listenfd.Setting{
		Name:  catchup.HealthPortSetting,
		Value: strconv.Itoa(int(port)),
		Set:   true,
	}); err != nil {
		return nil, err
	}
	return listenfd.Adopt(socket)
}

// run is cmd/catchup's program on args and environ, logging to stderr, with its exit codes: 2 when
// its arguments or settings are refused, 1 when its health port cannot be opened, the service
// refused to start, its health server failed, or its drain did not end within the table's drain
// limit, and 0 after a drain that ended within it. parent's end begins the drain.
func run(parent context.Context, args, environ []string, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	slog.SetDefault(logger)
	flags := flag.NewFlagSet("envoy-catchup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var ages catchup.CollectionAges
	flags.DurationVar(&ages.Refresh, "collection-refresh", 0, "the age past which the collection stores a key again, 0 for R7's")
	flags.DurationVar(&ages.Delete, "collection-delete", 0, "the age past which the collection deletes a key, a retired context's head among them, 0 for R7's")
	flags.DurationVar(&ages.Every, "collection-every", 0, "the time between the starts of two collection passes, 0 for R7's")
	flags.DurationVar(&ages.SkipWindow, "collection-skip-window", 0, "the fallback sync's skip window, 0 for R7's")
	flags.DurationVar(&ages.PassHour, "collection-pass-hour", 0, "the time a collection pass runs within, 0 for R7's")
	flags.StringVar(&ages.MarkerTTL, "collection-marker-ttl", "", "the Nats-TTL of the collection's delete markers, empty for R7's")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		logger.Error("catch-up arguments refused", "error", "unexpected argument")
		return 2
	}
	values, err := catchup.ReadSettings(environ)
	if err != nil {
		logger.Error("catch-up settings refused", "error", err)
		return 2
	}
	config := catchup.Config{Settings: values, Logger: logger, ProfileHistory: catchuptest.NewHistories()}
	if testSettings != nil {
		if err := testSettings(environ, &config); err != nil {
			logger.Error("catch-up test settings refused", "error", err)
			return 2
		}
	}
	if err := setCollectionAges(&config, ages); err != nil {
		logger.Error("catch-up collection ages refused", "error", err)
		return 2
	}
	service, err := catchup.New(config)
	if err != nil {
		logger.Error("catch-up settings refused", "error", err)
		return 2
	}
	listener, err := openHealthListener(environ, values.HealthPort)
	if err != nil {
		logger.Error("catch-up health listen failed", "setting", catchup.HealthPortSetting, "error", err)
		return 1
	}
	health := &http.Server{Handler: service.Handler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	served := make(chan error, 1)
	go func() {
		if err := health.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			served <- err
		}
	}()
	logger.Info("catch-up started", "health_listen", listener.Addr().String())

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	started := make(chan error, 1)
	go func() { started <- service.Start(ctx) }()
	failed := false
	for {
		select {
		case err := <-started:
			if err == nil {
				// Start answers once, and a nil channel is never ready, so the loop waits on for the
				// stop or the health server's failure.
				started = nil
				continue
			}
			failed = ctx.Err() == nil
		case <-ctx.Done():
		case err := <-served:
			logger.Error("catch-up health server failed", "error", err)
			failed = true
		}
		break
	}
	cancel()
	if err := serviceboot.Run(ctx, values.DrainLimit, func(ctx context.Context) error {
		return errors.Join(service.Stop(ctx), health.Shutdown(ctx))
	}); err != nil {
		logger.Error("catch-up stop failed", "setting", catchup.DrainLimitSetting, "drain_limit", values.DrainLimit.String(), "error", err)
		return 1
	}
	logger.Info("catch-up stopped")
	if failed {
		return 1
	}
	return 0
}
