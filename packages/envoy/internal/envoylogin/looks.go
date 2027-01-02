package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	lookLimit    = 10 * time.Second
	noToken      = "envoy-login"
	lookSignIn   = "sign-in"
	lookDatabase = "database"
	lookKeys     = "keys"
)

var (
	errDatabaseUnread       = errors.New("the id of the login's database is not read yet")
	errOtherDatabase        = errors.New("the login's database is not the one of " + databaseIDSetting)
	errBrokersOtherDatabase = errors.New("the broker has another database for the login than " + databaseIDSetting + " says")
	errBrokerNamesNone      = errors.New("the broker names no database for the login: it has not read its id yet, or has none")
	errOtherKeys            = errors.New("the hub's file has other keys than this program")
)

type look struct {
	name   string
	check  func(context.Context) error
	passed atomic.Bool
	failed bool
	lacks  error
}

type incomplete struct{ cause error }

func (i *incomplete) Error() string { return i.cause.Error() }

func (i *incomplete) Unwrap() error { return i.cause }

func (l *look) make(ctx context.Context, clock clock.Clock) error {
	looking, cancel := clock.WithTimeout(ctx, lookLimit)
	defer cancel()
	err := l.check(looking)
	if err == nil || l.failed {
		l.passed.Store(err == nil)
	}
	l.failed, l.lacks = err != nil, nil
	var lacking *incomplete
	if errors.As(err, &lacking) {
		l.lacks = lacking.cause
		return nil
	}
	return err
}

type lookFailed struct {
	name  string
	cause error
}

func (f *lookFailed) Error() string { return fmt.Sprintf("look %s: %v", f.name, f.cause) }

func (f *lookFailed) Unwrap() error { return f.cause }

func databaseLook(want string, own func() string, broker func(context.Context) (string, error)) *look {
	return &look{name: lookDatabase, check: func(ctx context.Context) error {
		if _, err := broker(ctx); err != nil {
			return err
		}
		switch id := own(); id {
		case want:
		case "":
			return errDatabaseUnread
		default:
			return fmt.Errorf("%w: it is %s", errOtherDatabase, id)
		}
		switch id, err := broker(ctx); {
		case err != nil:
			return err
		case id == "":
			return errBrokerNamesNone
		case id != want:
			return fmt.Errorf("%w: it has %s", errBrokersOtherDatabase, id)
		}
		return nil
	}}
}

func keysLook(want HubKeys, files config.NATSCallout) *look {
	return &look{name: lookKeys, check: func(context.Context) error {
		var others []string
		for _, key := range []struct {
			setting, file string
			kind          nkeys.PrefixByte
			want          string
		}{
			{"BROKER_NATS_SEED_FILE", files.SeedFile, nkeys.PrefixByteUser, want.User},
			{"BROKER_NATS_ISSUER_SEED_FILE", files.IssuerSeedFile, nkeys.PrefixByteAccount, want.Issuer},
			{"BROKER_NATS_XKEY_SEED_FILE", files.XKeySeedFile, nkeys.PrefixByteCurve, want.XKey},
		} {
			pair, err := config.ReadSeedFile(key.setting, key.file, key.kind)
			if err != nil {
				return err
			}
			public, err := pair.PublicKey()
			if err != nil {
				return fmt.Errorf("%s: %w", key.setting, err)
			}
			if public != key.want {
				others = append(others, key.setting+" has the seed of "+public)
			}
		}
		if len(others) > 0 {
			return fmt.Errorf("%w: %s, which %s does not name", errOtherKeys, strings.Join(others, ", "), hubKeysSetting)
		}
		return nil
	}}
}

func watchLooks(registry *metrics.Registry, looks []*look) {
	registry.NewGaugeSetFunc("envoy_login_look_failed", "1 while a look of envoy-login before it joins the hub's login has not passed, and 0 once it has, by look.", func() []metrics.GaugeSample {
		var samples []metrics.GaugeSample
		for _, look := range looks {
			sample := metrics.GaugeSample{Labels: [][2]string{{"look", look.name}}, Value: 1}
			if look.passed.Load() {
				sample.Value = 0
			}
			samples = append(samples, sample)
		}
		return samples
	})
}

func lookOnce(ctx context.Context, looks []*look, clock clock.Clock) []error {
	var failed []error
	for _, look := range looks {
		if cause := look.make(ctx, clock); cause != nil {
			failed = append(failed, &lookFailed{look.name, cause})
		}
	}
	return failed
}

func pass(ctx context.Context, looks []*look, health *health, clock clock.Clock, log *slog.Logger) error {
	said := make(map[string]string)
	for {
		failed := lookOnce(ctx, looks, clock)
		for _, err := range failed {
			var look *lookFailed
			if why := err.Error(); errors.As(err, &look) && why != said[look.name] && ctx.Err() == nil {
				log.Error("envoy-login: a look failed, and the program stays out of the hub's login until it passes", "look", look.name, "error", look.cause)
				said[look.name] = why
			}
		}
		health.waitFor(errors.Join(failed...))
		if len(failed) == 0 {
			return nil
		}
		if err := clock.Sleep(ctx, retryEvery); err != nil {
			return err
		}
	}
}
