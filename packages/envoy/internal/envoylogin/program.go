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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

const programName = "envoy-login"

// retryBuild is another retryEvery, which a build for tests sets.
var retryBuild string

var retryEvery = parseRetry(retryBuild)

func parseRetry(value string) time.Duration {
	if value == "" {
		return 10 * time.Second
	}
	every, err := time.ParseDuration(value)
	if err != nil || every <= 0 {
		panic(fmt.Sprintf("envoylogin: retryBuild %q is not a positive duration", value))
	}
	return every
}

// Run is the program from its settings to the end of ctx. Its error is why it cannot go on.
func Run(ctx context.Context, settings Settings, log *slog.Logger) error {
	running, end := context.WithCancelCause(ctx)
	defer end(nil)
	err := run(running, settings, log, end)
	if ctx.Err() != nil {
		return nil
	}
	if cause := context.Cause(running); cause != nil {
		return cause
	}
	return err
}

func run(ctx context.Context, settings Settings, log *slog.Logger, failed func(error)) error {
	clk, registry, sets := clock.Real(), metrics.New(), &natslogin.Sets{}
	var login *natslogin.Login
	open, health := natslogin.OpenToJudge, newHealth(sets, nil)
	if settings.Answers {
		open = natslogin.OpenToAnswer
		health.others = func(ctx context.Context) (bool, error) { return fresh(ctx, login.Notes(), ends.NoteProgramAtHub) }
	}
	server, err := serve(settings.MetricsListenAddr, routes(registry, health), failed)
	if err != nil {
		return err
	}
	defer server.Close()
	log.Info("envoy-login: started", "servers", strings.Join(settings.Login.NATS.URLs, ","))

	login, err = open(ctx, loginOptions(settings, registry, log))
	if err != nil {
		return err
	}
	defer login.Close()
	broker, err := ciphertoken.NewLoginReader(settings.CipherURL, ciphertoken.NewAccountToken(cipherTokenFileSetting, settings.CipherTokenFile), nil, clk)
	if err != nil {
		return err
	}
	decides := judging(settings, login, sets, health, broker, registry, clk, log)
	if settings.Answers {
		decides = newAnswering(settings, login, sets, health, broker, registry, clk, log).run
	}
	if err := login.Database.Start(ctx); err != nil {
		return err
	}
	identities, err := openIdentities(ctx, settings.Login.Identity, health, clk, log)
	if err != nil {
		return err
	}
	return decides(ctx, login.Deps(identities, introspect(broker, login.Metrics)), failed)
}

// judging is the program as a judge: it passes looks 3 and 2, and listens until its ctx ends.
func judging(settings Settings, login *natslogin.Login, sets *natslogin.Sets, health *health, broker *ciphertoken.LoginReader, registry *metrics.Registry, clock clock.Clock, log *slog.Logger) func(context.Context, natscallout.Deps, func(error)) error {
	looks := []*look{keysLook(settings.HubKeys, settings.Login.NATS), databaseLook(settings.DatabaseID, login.Database.KnownID, func(ctx context.Context) (string, error) {
		_, id, err := broker.Read(ctx, noToken)
		return id, err
	})}
	watchLooks(registry, looks)
	return func(ctx context.Context, deps natscallout.Deps, failed func(error)) error {
		defer sets.Close()
		if err := pass(ctx, looks, health, clock, log); err != nil {
			return err
		}
		if err := sets.Start(ctx, login, deps, func() {}, failed); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
}

func loginOptions(settings Settings, registry *metrics.Registry, log *slog.Logger) natslogin.Options {
	options := natslogin.Options{NATS: settings.Login.NATS, Registry: registry, Log: log, Program: programName}
	if settings.Answers {
		options.Callout = calloutConnection
	}
	return options
}

// openIdentities asks for the keys of the platforms until it has them: their outage ends no program, which would only
// start again. Its error is the end of ctx.
func openIdentities(ctx context.Context, settings identityboot.Settings, health *health, clock clock.Clock, log *slog.Logger) (identityboot.Boot, error) {
	said := ""
	for {
		identities, err := identityboot.Open(ctx, settings, identityboot.KeysOf(nil))
		if err == nil {
			return identities, nil
		}
		health.waitFor(fmt.Errorf("the keys of the platforms that sign the services' tokens: %w", err))
		if why := err.Error(); why != said && ctx.Err() == nil {
			log.Error("envoy-login: the keys of the platforms that sign the services' tokens cannot be read, and the program stays out of the hub's login until they can", "error", why)
			said = why
		}
		if err := clock.Sleep(ctx, retryEvery); err != nil {
			return identityboot.Boot{}, err
		}
	}
}

func serve(address string, routes http.Handler, failed func(error)) (*http.Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", metricsListenSetting, err)
	}
	server := &http.Server{Handler: routes, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			failed(fmt.Errorf("serve %s: %w", metricsListenSetting, err))
		}
	}()
	return server, nil
}
