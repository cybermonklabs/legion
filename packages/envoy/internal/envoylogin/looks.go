package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	lookLimit = 5 * time.Second
	// noToken is what look 2 asks the broker about: no token is this word, and the answer names the database all the same.
	noToken = "envoy-login"
)

var (
	errDatabaseUnread       = errors.New("the id of the login's database is not read yet")
	errOtherDatabase        = errors.New("the login's database is not the one of " + databaseIDSetting)
	errBrokersOtherDatabase = errors.New("the program at " + cipherURLSetting + " has another database for the login than this one")
	errBrokerNamesNone      = errors.New("the broker names no database for the login: it has not read its id yet, or has none")
	errOtherKeys            = errors.New("the hub's file has other keys than this program")
)

// look is one check that has to pass before the program joins the hub's login.
type look struct {
	number int
	check  func(context.Context) error
	passed atomic.Bool
}

// lookFailed is why a look did not pass.
type lookFailed struct {
	number int
	cause  error
}

func (f *lookFailed) Error() string { return fmt.Sprintf("look %d: %v", f.number, f.cause) }

func (f *lookFailed) Unwrap() error { return f.cause }

func databaseLook(settings Settings, own func() string, broker *ciphertoken.LoginReader, clock clock.Clock) *look {
	return &look{number: 2, check: func(ctx context.Context) error {
		id := own()
		switch {
		case id == "":
			return errDatabaseUnread
		case settings.DatabaseID != "" && settings.DatabaseID != id:
			return fmt.Errorf("%w: it is %s", errOtherDatabase, id)
		}
		asking, cancel := clock.WithTimeout(ctx, lookLimit)
		defer cancel()
		switch _, named, err := broker.Read(asking, noToken); {
		case err != nil:
			return err
		case named == "" && !settings.WithoutCipher:
			return errBrokerNamesNone
		case named != "" && named != id:
			return fmt.Errorf("%w: it has %s", errBrokersOtherDatabase, named)
		}
		return nil
	}}
}

// keysLook finds out whether the hub's file has the keys whose seeds the program reads.
func keysLook(want HubKeys, files config.NATSCallout) *look {
	return &look{number: 3, check: func(context.Context) error {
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
			sample := metrics.GaugeSample{Labels: [][2]string{{"look", strconv.Itoa(look.number)}}, Value: 1}
			if look.passed.Load() {
				sample.Value = 0
			}
			samples = append(samples, sample)
		}
		return samples
	})
}

// pass makes looks until all pass at one time, and tells health why they do not. Its error is the end of ctx.
func pass(ctx context.Context, looks []*look, health *health, clock clock.Clock, log *slog.Logger) error {
	said := make(map[int]string)
	for {
		var failed []error
		for _, look := range looks {
			cause := look.check(ctx)
			look.passed.Store(cause == nil)
			if cause == nil {
				continue
			}
			failed = append(failed, &lookFailed{look.number, cause})
			if why := cause.Error(); why != said[look.number] && ctx.Err() == nil {
				log.Error("envoy-login: a look failed, and the program stays out of the hub's login until it passes", "look", look.number, "error", why)
				said[look.number] = why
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
