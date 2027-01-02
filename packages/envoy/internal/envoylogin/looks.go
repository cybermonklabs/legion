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
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	lookLimit = 10 * time.Second
	// noToken is what look 2 asks the broker about: no token is this word, and the answer names the database all the same.
	noToken = "envoy-login"
)

var (
	errDatabaseUnread       = errors.New("the id of the login's database is not read yet")
	errOtherDatabase        = errors.New("the login's database is not the one of " + databaseIDSetting)
	errBrokersOtherDatabase = errors.New("the broker has another database for the login than " + databaseIDSetting + " says")
	errBrokerNamesNone      = errors.New("the broker names no database for the login: it has not read its id yet, or has none")
	errOtherKeys            = errors.New("the hub's file has other keys than this program")
)

// look is one check that has to pass before the program joins the hub's login.
type look struct {
	number int
	check  func(context.Context) error
	passed atomic.Bool
	failed bool
	// lacks is what the look could not see when it last let the program join all the same (incomplete).
	lacks error
}

// incomplete is the result of a look that lets the program join though it did not pass. It counts as failed until it has.
type incomplete struct{ cause error }

func (i *incomplete) Error() string { return i.cause.Error() }

func (i *incomplete) Unwrap() error { return i.cause }

// make checks once. A look that has passed counts as failed from its second failure in a row: a read that takes too long
// once wakes nobody. Its error is why the program stays out.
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

// lookFailed is why a look did not pass.
type lookFailed struct {
	number int
	cause  error
}

func (f *lookFailed) Error() string { return fmt.Sprintf("look %d: %v", f.number, f.cause) }

func (f *lookFailed) Unwrap() error { return f.cause }

// databaseLook finds out whether the program, its setting and the broker mean one database. broker asks the broker for its
// id.
func databaseLook(want string, own func() string, broker func(context.Context) (string, error)) *look {
	return &look{number: 2, check: func(ctx context.Context) error {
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

// lookOnce makes each look once, and answers a *lookFailed for each that keeps the program out.
func lookOnce(ctx context.Context, looks []*look, clock clock.Clock) []error {
	var failed []error
	for _, look := range looks {
		if cause := look.make(ctx, clock); cause != nil {
			failed = append(failed, &lookFailed{look.number, cause})
		}
	}
	return failed
}

// pass makes looks until all pass at one time, and tells health why they do not. Its error is the end of ctx.
func pass(ctx context.Context, looks []*look, health *health, clock clock.Clock, log *slog.Logger) error {
	said := make(map[int]string)
	for {
		failed := lookOnce(ctx, looks, clock)
		for _, err := range failed {
			var look *lookFailed
			if why := err.Error(); errors.As(err, &look) && why != said[look.number] && ctx.Err() == nil {
				log.Error("envoy-login: a look failed, and the program stays out of the hub's login until it passes", "look", look.number, "error", look.cause)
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
