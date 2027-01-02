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
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	programName = "envoy-login"
	retryEvery  = 10 * time.Second
)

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
	health := newHealth(sets)
	server, err := serve(settings.MetricsListenAddr, routes(registry, health), failed)
	if err != nil {
		return err
	}
	defer server.Close()
	log.Info("envoy-login: started", "servers", strings.Join(settings.Login.NATS.URLs, ","))
	if settings.WithoutCipher {
		log.Info("envoy-login: " + withoutCipherSetting + " is true, so the program checks less: it joins the hub's login also where the answer about a token names no database")
	}

	login, err := natslogin.OpenToJudge(ctx, loginOptions(settings, registry, log))
	if err != nil {
		return err
	}
	defer login.Close()
	defer sets.Close()
	broker, err := ciphertoken.NewLoginReader(settings.CipherURL, ciphertoken.NewAccountToken(cipherTokenFileSetting, settings.CipherTokenFile), nil, clk)
	if err != nil {
		return err
	}
	looks := []*look{databaseLook(settings, login.Database.KnownID, broker, clk), keysLook(settings.HubKeys, settings.Login.NATS)}
	watchLooks(registry, looks)

	if err := login.Database.Start(ctx); err != nil {
		return err
	}
	identities, err := openIdentities(ctx, settings.Login.Identity, health, clk, log)
	if err != nil {
		return err
	}
	if err := pass(ctx, looks, health, clk, log); err != nil {
		return err
	}
	if settings.DatabaseID == "" {
		log.Warn("envoy-login: "+databaseIDSetting+" is not set, so nothing shows whether this is the right database: set it to this id at the next deploy", "id", login.Database.KnownID())
	}
	if err := sets.Start(ctx, login, login.Deps(identities, introspect(broker, login.Metrics)), func() {}, failed); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func loginOptions(settings Settings, registry *metrics.Registry, log *slog.Logger) natslogin.Options {
	return natslogin.Options{NATS: settings.Login.NATS, Registry: registry, Log: log, Program: programName}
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
