package natscred_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

type presented struct {
	mu     sync.Mutex
	tokens []string
}

func (p *presented) serviceToken(_ context.Context, raw string) (identity.Caller, error) {
	p.mu.Lock()
	p.tokens = append(p.tokens, raw)
	p.mu.Unlock()
	return readPlatformToken(raw)
}

func (p *presented) count(token string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, each := range p.tokens {
		if each == token {
			n++
		}
	}
	return n
}

func renewalOf(t *testing.T, token string, loggedIn time.Time) time.Time {
	t.Helper()
	expiry, err := natscred.ExpiryOf(token)
	require.NoError(t, err)
	return loggedIn.Add(natscred.ShortestCalloutLife(min(natscred.LoginLife, expiry.Sub(loggedIn))) - natscred.ServiceLoginRenewBefore)
}

func awaitRenewalOf(t *testing.T, fake *clocktest.Fake, token string) {
	t.Helper()
	fake.AwaitArmedAt(t, "the keeper's wait for the next renewal", renewalOf(t, token, fake.Now()))
}

func watchReconnects(count *atomic.Int64) (<-chan struct{}, nats.Option) {
	first := make(chan struct{})
	return first, nats.ReconnectHandler(func(*nats.Conn) {
		if count.Add(1) == 1 {
			close(first)
		}
	})
}

func awaitReconnect(t *testing.T, reconnected <-chan struct{}, within time.Duration, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatalf("wait for %s: %v", what, ctx.Err())
	}
}

func TestServiceKeeperReconnectsBeforeExpiry(t *testing.T) {
	seen := &presented{}
	rig := newRig(t, nil, seen.serviceToken)
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	first := platformToken(daemonAccount, fake.Now().Add(natscred.ServiceRenewBefore+2*time.Second))
	later := platformToken(daemonAccount, fake.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))

	option, keeper := natscred.ServiceOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	var disconnected, reconnected, laterBeforeReconnect atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	beforeConnect := func(opts *nats.Options) error {
		userInfo := opts.UserInfo
		opts.UserInfo = func() (string, string) {
			user, token := userInfo()
			if token == later {
				laterBeforeReconnect.Store(int64(seen.count(later)))
			}
			return user, token
		}
		return nil
	}
	nc, err := nats.Connect(rig.url, option, beforeConnect, nats.Timeout(10*time.Second),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { disconnected.Add(1) }), onReconnect)
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go keeper.Keep(ctx, nc)

	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	renewal := renewalOf(t, first, fake.Now())
	fake.AwaitArmedAt(t, "the keeper's wait for the first token's renewal", renewal)
	require.Equal(t, natscred.Renewal{}, natscred.Renewals(nc), "the connection counts a planned renewal before the keeper's first")
	fake.Set(renewal)
	awaitReconnect(t, firstReconnect, 10*time.Second, "the keeper's reconnect with the later token")
	require.True(t, nc.IsConnected())
	awaitRenewalOf(t, fake, later)
	require.Equal(t, natscred.Renewal{Began: 1}, natscred.Renewals(nc), "the keeper's reconnect with the later token is not counted as one planned renewal, ended")
	require.Equal(t, 2, seen.count(later), "the keeper probed or reconnected again with a token it had already presented")
	require.EqualValues(t, 1, reconnected.Load(), "the keeper reconnected again with a token it had already presented")
	require.EqualValues(t, 1, disconnected.Load())
	require.EqualValues(t, 1, laterBeforeReconnect.Load(), "the reconnect tried the later token before the probe was admitted")
	require.Equal(t, 1, seen.count(first))
}

func TestServiceKeeperHoldsTheConnectionWhileTheAuthServiceIsDown(t *testing.T) {
	seen := &presented{}
	rig := newRig(t, nil, seen.serviceToken)
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	first := platformToken(daemonAccount, fake.Now().Add(natscred.ServiceRenewBefore+3*time.Second))
	later := platformToken(daemonAccount, fake.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))

	option, keeper := natscred.ServiceOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	var disconnected, reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { disconnected.Add(1) }), onReconnect)
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go keeper.Keep(ctx, nc)

	rig.stopService()
	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	renewal := renewalOf(t, first, fake.Now())
	fake.AwaitArmedAt(t, "the keeper's wait for the first token's renewal", renewal)
	fake.Set(renewal)
	fake.AwaitArmedAt(t, "the keeper's wait to probe again once the down auth service refused a probe", renewal.Add(natscred.ServicePoll))
	require.Zero(t, disconnected.Load(), "the keeper cut the connection while the auth service was down")
	require.True(t, nc.IsConnected(), "the keeper cut the connection while the auth service was down")
	testwait.WithinPolling(t, 5*time.Second, 100*time.Millisecond, "the hub's record of a refused probe", func() bool {
		return slices.Contains(closedNames(t, rig.server), "daemon probe")
	})
	require.Zero(t, seen.count(later), "the auth service was presented the later token while it was down")

	rig.startService(t)
	fake.Advance(natscred.ServicePoll)
	awaitReconnect(t, firstReconnect, 15*time.Second, "the keeper's reconnect once the auth service answered")
	require.True(t, nc.IsConnected())
	awaitRenewalOf(t, fake, later)
	require.EqualValues(t, 1, disconnected.Load(), "the keeper cut the connection again")
	require.EqualValues(t, 1, reconnected.Load(), "the keeper reconnected again")
	require.Equal(t, 2, seen.count(later), "the later token was presented other than by the admitted probe and the reconnect")
	require.Equal(t, 1, seen.count(first))
}

// The hub ends each login of a service at most natscred.LoginLife after it began, however long its
// token lives, and NATS renews no login on a live connection. The keeper logs in again, on the same
// token, before each login ends, so the hub ends none. Here the hub ends each login life after it
// began and the token lives an hour.
func TestAServiceKeeperLogsInAgainBeforeTheHubEndsItsLogin(t *testing.T) {
	const life, renewBefore, logins = 8 * time.Second, 4 * time.Second, 3
	seen := &presented{}
	rig := startRig(t, "daemon/-/*="+daemonAccount, natscallout.Deps{ServiceToken: func(ctx context.Context, raw string) (identity.Caller, error) {
		caller, err := seen.serviceToken(ctx, raw)
		now := time.Now()
		caller.IssuedAt, caller.Expiry = now, now.Add(life)
		return caller, err
	}})
	file := filepath.Join(t.TempDir(), "token")
	token := platformToken(daemonAccount, time.Now().Add(time.Hour))
	require.NoError(t, os.WriteFile(file, []byte(token+"\n"), 0o600))
	option, keeper := natscred.ServiceLivingOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), life, renewBefore)
	var reconnected atomic.Int64
	_, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second), onReconnect)
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go keeper.Keep(ctx, nc)

	ended := func() []string {
		var names []string
		for _, each := range connections(t, rig.server, "state=closed") {
			if each.Reason == "Authentication Expired" {
				names = append(names, each.Name)
			}
		}
		return names
	}
	testwait.Until(t, fmt.Sprintf("the connection's %d logins after its first, or the hub's end of one", logins), func() (string, bool) {
		return "", reconnected.Load() >= logins || len(ended()) > 0
	})
	require.Empty(t, ended(), "the hub ended these connections' logins before the keeper logged in again, after %d reconnects:\n%s", reconnected.Load(), rig.log.String())
	probes := 0
	for _, each := range connections(t, rig.server, "state=closed&auth=1") {
		if each.Name == "daemon probe" && each.AuthorizedUser == "daemon/"+daemonAccount {
			probes++
		}
	}
	require.GreaterOrEqual(t, probes, logins, "the hub admitted %d probes before %d reconnects; want one before each", probes, logins)
	require.GreaterOrEqual(t, seen.count(token), 1+2*logins, "the hub was presented the token %d times; want at the connect, and at a probe and a reconnect for each later login", seen.count(token))
}

// A hub that draws the length of each service login can end a login at seven tenths of
// natscred.LoginLife, 10 minutes 30 seconds after it began. On a token that lives an hour, the keeper
// starts to log in again 2 minutes before that at the latest, 8 minutes 30 seconds after the login,
// and not 2 minutes before the full 15 minutes.
func TestAServiceKeeperLogsInAgainBeforeTheShortestLoginTheHubDraws(t *testing.T) {
	t.Parallel()
	rig := newRig(t, nil, (&presented{}).serviceToken)
	fake := clocktest.New(time.Now())
	token := platformToken(daemonAccount, fake.Now().Add(time.Hour))
	option, keeper := natscred.ServiceOn(readerFunc(func() (string, error) { return token, nil }), fake)
	nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second))
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	loggedIn := fake.Now()
	go keeper.Keep(t.Context(), nc)
	fake.AwaitArmedAt(t, "the keeper's wait to log in again 2 minutes before the shortest login the hub draws ends",
		loggedIn.Add(8*time.Minute+30*time.Second))
}

type serviceLogin struct{ at, tokenEnds time.Time }

func serviceLogins(t *testing.T, replacedBefore time.Duration, draws ...func(n int64) int64) [][]serviceLogin {
	t.Helper()
	const tokenLife, tokens = time.Hour, 3
	rig := newRig(t, nil, func(_ context.Context, raw string) (identity.Caller, error) {
		caller, err := readPlatformToken(raw)
		caller.IssuedAt = time.Now()
		caller.Expiry = caller.IssuedAt.Add(tokenLife)
		return caller, err
	})
	began := time.Now().Truncate(time.Second)
	fake := clocktest.New(began)
	tokenEnds := func() time.Time {
		replaced := fake.Now().Sub(began) / (tokenLife - replacedBefore)
		return began.Add(replaced*(tokenLife-replacedBefore) + tokenLife)
	}
	reader := readerFunc(func() (string, error) { return platformToken(daemonAccount, tokenEnds()), nil })
	logins := make([][]serviceLogin, len(draws))
	conns := make([]*nats.Conn, len(draws))
	for i, draw := range draws {
		option, keeper := natscred.ServiceDrawing(reader, fake, draw)
		nc, err := nats.Connect(rig.url, option, nats.Name(fmt.Sprintf("copy %d", i)), nats.Timeout(10*time.Second))
		require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
		t.Cleanup(nc.Close)
		conns[i], logins[i] = nc, []serviceLogin{{fake.Now(), tokenEnds()}}
		go keeper.Keep(t.Context(), nc)
		fake.AwaitArmed(t, fmt.Sprintf("the keeper of copy %d to wait for its first renewal", i), i+1)
	}
	for end := began.Add(tokens * (tokenLife - replacedBefore)); ; {
		next := slices.MinFunc(fake.AwaitArmed(t, "each keeper to wait for its next renewal", len(draws)), time.Time.Compare)
		for i, nc := range conns {
			made := int(nc.Stats().Reconnects)
			require.LessOrEqual(t, made, len(logins[i]), "copy %d logged in more than once between two looks", i)
			if made == len(logins[i]) {
				logins[i] = append(logins[i], serviceLogin{fake.Now(), tokenEnds()})
			}
		}
		if next.After(end) {
			return logins
		}
		fake.Set(next)
	}
}

// Two copies of a service that logged in at the same moment, on tokens that end together, do not
// stay in step.
func TestTwoServiceKeepersWhoseTokensEndTogetherLogInAgainApart(t *testing.T) {
	logins := serviceLogins(t, 12*time.Minute, rand.New(rand.NewPCG(1, 1)).Int64N, rand.New(rand.NewPCG(1, 2)).Int64N)
	for i, each := range logins {
		require.Greater(t, len(each), 15, "copy %d logged in %d times over three tokens; want a login at least every 8 minutes 30 seconds", i, len(each))
	}
	began, renewed := logins[0][0].at, logins[0][1:]
	var together []string
	for _, one := range renewed {
		for _, other := range logins[1][1:] {
			if apart := one.at.Sub(other.at).Abs(); apart < time.Second {
				together = append(together, fmt.Sprintf("%v after the start, %v apart", one.at.Sub(began), apart))
			}
		}
	}
	require.Empty(t, together, "the two copies logged in again within a second of each other %d times of %d", len(together), len(renewed))
}

func TestServiceDrawsEachRenewalFromTheLastTwoFifthsOfItsWait(t *testing.T) {
	const longest = 8*time.Minute + 30*time.Second
	loggedIn := time.Now()
	draws := func() (waits []time.Duration) {
		_, keeper := natscred.Service(readerFunc(func() (string, error) { return "", nil }))
		for range 20 {
			wait := natscred.RenewalOf(keeper, loggedIn, loggedIn.Add(time.Hour)).Sub(loggedIn)
			require.GreaterOrEqual(t, wait, longest*3/5)
			require.LessOrEqual(t, wait, longest)
			waits = append(waits, wait)
		}
		return waits
	}
	one, other := draws(), draws()
	require.NotEqual(t, slices.Min(one), slices.Max(one), "the keeper gave one login the same renewal 20 times")
	require.NotEqual(t, one, other, "two keepers drew the same renewals")
}

// Whatever a keeper draws, it logs in again before the hub can end its login, and it leaves the hub
// at least a minute between two logins. That holds where each token is replaced
// natscred.ServiceRenewBefore or longer before it ends.
func TestAServiceKeeperLogsInAgainInTimeWhateverItDraws(t *testing.T) {
	for _, draw := range []struct {
		name string
		draw func(n int64) int64
	}{
		{"the earliest moment each time", func(int64) int64 { return 0 }},
		{"the latest moment each time", func(n int64) int64 { return n - 1 }},
	} {
		for _, replacedBefore := range []time.Duration{12 * time.Minute, natscred.ServiceRenewBefore} {
			t.Run(fmt.Sprintf("%s, a token replaced %v before its end", draw.name, replacedBefore), func(t *testing.T) {
				logins := serviceLogins(t, replacedBefore, draw.draw)[0]
				require.Greater(t, len(logins), 10, "the keeper logged in %d times over three tokens", len(logins))
				for i, login := range logins[1:] {
					before := logins[i]
					lasted, shortest := login.at.Sub(before.at), natscred.ShortestCalloutLife(min(natscred.LoginLife, before.tokenEnds.Sub(before.at)))
					require.Less(t, lasted, shortest, "login %d lasted past the shortest that the hub can give", i+1)
					require.GreaterOrEqual(t, lasted, time.Minute, "login %d", i+1)
				}
			})
		}
	}
}

type readerFunc func() (string, error)

func (r readerFunc) Read() (string, error) { return r() }

// On a token with natscred.ServiceRenewBefore or less left the keeper does not log in again, and it
// waits for a later one: a login on that token would end at the token's expiry, or sooner where the
// hub draws its length, so each such login would end sooner than the one before.
func TestAServiceKeeperLogsInAgainOnNoTokenWithTooLittleLeft(t *testing.T) {
	seen := &presented{}
	rig := newRig(t, nil, seen.serviceToken)
	fake := clocktest.New(time.Now())
	token := platformToken(daemonAccount, fake.Now().Add(18*time.Minute))
	later := platformToken(daemonAccount, fake.Now().Add(time.Hour))
	var written atomic.Bool
	option, keeper := natscred.ServiceOn(readerFunc(func() (string, error) {
		if written.Load() {
			return later, nil
		}
		return token, nil
	}), fake)
	var reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second), onReconnect)
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	due := renewalOf(t, token, fake.Now())
	expiry, err := natscred.ExpiryOf(token)
	require.NoError(t, err)
	require.True(t, due.After(expiry.Add(-natscred.ServiceRenewBefore)), "at the login's renewal, at %v, the token may still be used for another login", due)
	go keeper.Keep(t.Context(), nc)

	fake.AwaitArmedAt(t, "the keeper's wait for the login's renewal", due)
	fake.Set(due)
	fake.AwaitArmedAt(t, "the keeper's wait to read the token again", due.Add(natscred.ServicePoll))
	require.Equal(t, 1, seen.count(token), "the keeper presented the token with too little left again")
	require.Zero(t, reconnected.Load(), "the keeper logged in again on the token with too little left")

	written.Store(true)
	fake.Advance(natscred.ServicePoll)
	awaitReconnect(t, firstReconnect, 10*time.Second, "the keeper's reconnect on the later token")
	require.Equal(t, 1, seen.count(token), "the keeper presented the token with too little left again")
	require.Equal(t, 2, seen.count(later), "the hub was presented the later token %d times; want at the probe and the reconnect", seen.count(later))
}

// A reconnect that comes while the keeper probes is the login the keeper wanted: the keeper makes
// no second one.
func TestAServiceKeeperCutsNoLoginMadeWhileItProbed(t *testing.T) {
	rig := newRig(t, nil, (&presented{}).serviceToken)
	fake := clocktest.New(time.Now())
	token := platformToken(daemonAccount, fake.Now().Add(time.Hour))
	var reads atomic.Int64
	probing, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	option, keeper := natscred.ServiceOn(readerFunc(func() (string, error) {
		if reads.Add(1) == 2 {
			close(probing)
			<-release
		}
		return token, nil
	}), fake)
	reconnected := make(chan struct{}, 4)
	nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second),
		nats.ReconnectHandler(func(*nats.Conn) { reconnected <- struct{}{} }))
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()
	renewal := renewalOf(t, token, fake.Now())
	go keeper.Keep(t.Context(), nc)

	fake.AwaitArmedAt(t, "the keeper's wait for the login's renewal", renewal)
	fake.Set(renewal)
	testwait.Receive(t, "the keeper to read the token for its probe", probing)
	require.NoError(t, nc.ForceReconnect(), "a reconnect the keeper did not make")
	testwait.Receive(t, "that reconnect", reconnected)
	close(release)
	awaitRenewalOf(t, fake, token)
	require.Equal(t, nats.CONNECTED, nc.Status(), "the keeper reconnected again after a reconnect it did not make")
	require.EqualValues(t, 1, nc.Stats().Reconnects, "the keeper reconnected again after a reconnect it did not make")
}

// A credential that serves several connections schedules each one's renewal from no later token
// than the one it logged in with: also when its keeper starts after the connect timeout, and after
// many later connections presented a later token.
func TestAServiceKeeperRenewsNoLaterThanItsOwnToken(t *testing.T) {
	for _, row := range []struct {
		name   string
		others int
		delay  time.Duration
	}{
		{name: "one connection"},
		{name: "two connections", others: 1},
		{name: "a second connection and the keeper 11 seconds later", others: 1, delay: 11 * time.Second},
		{name: "sixteen later connections", others: 16},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRig(t, nil, (&presented{}).serviceToken)
			fake := clocktest.New(time.Now())
			short := platformToken(daemonAccount, fake.Now().Add(11*time.Minute))
			long := platformToken(daemonAccount, fake.Now().Add(time.Hour))
			var reads atomic.Int64
			option, keeper := natscred.ServiceOn(readerFunc(func() (string, error) {
				if reads.Add(1) == 1 {
					return short, nil
				}
				return long, nil
			}), fake)
			first, err := nats.Connect(rig.url, option, nats.Name("first"), nats.Timeout(10*time.Second))
			require.NoError(t, err)
			defer first.Close()
			fake.Advance(row.delay)
			for range row.others {
				another, err := nats.Connect(rig.url, option, nats.Name("another"), nats.Timeout(10*time.Second))
				require.NoError(t, err)
				defer another.Close()
			}
			go keeper.Keep(t.Context(), first)
			fake.AwaitArmedAt(t, "the first connection's keeper to wait for the renewal of its own token", renewalOf(t, short, fake.Now()))
		})
	}
}

// A credential cannot tell which of the tokens it presented a connection logged in with, so a keeper
// counts from the one that expires first, even another connection's that expires within seconds. It
// then logs in again on a later token at once, rather than wait for an end of the login that is not
// its own. In the control row the other connection's token expired before this one logged in.
func TestAServiceKeeperLogsInAgainAtOnceWhenTheTokenItCountsFromEndsWithinSeconds(t *testing.T) {
	for _, row := range []struct {
		name      string
		after     time.Duration
		presented int
	}{
		{name: "the other connection's token expired before the login", after: 16 * time.Second, presented: 1},
		{name: "the other connection's token expires 15 seconds after the login", presented: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen := &presented{}
			rig := newRig(t, nil, seen.serviceToken)
			fake := clocktest.New(time.Now())
			short := platformToken(daemonAccount, fake.Now().Add(15*time.Second))
			long := platformToken(daemonAccount, fake.Now().Add(time.Hour))
			var reads atomic.Int64
			option, keeper := natscred.ServiceOn(readerFunc(func() (string, error) {
				if reads.Add(1) == 1 {
					return short, nil
				}
				return long, nil
			}), fake)
			other, err := nats.Connect(rig.url, option, nats.Name("other"), nats.Timeout(10*time.Second))
			require.NoError(t, err)
			other.Close()
			fake.Advance(row.after)
			first, err := nats.Connect(rig.url, option, nats.Name("first"), nats.Timeout(10*time.Second))
			require.NoError(t, err)
			defer first.Close()
			go keeper.Keep(t.Context(), first)
			fake.AwaitArmedAt(t, "the keeper to wait for the renewal of the token it logged in with", renewalOf(t, long, fake.Now()))
			require.Equal(t, row.presented, seen.count(long), "the hub was presented the later token %d times; want %d", seen.count(long), row.presented)
		})
	}
}

// The keeper probes past the end of the login it counted only while its connection is connected.
// While nats.go reconnects by itself, the keeper adds no probe to its tries. Here the hub refuses
// every login once the keeper waits for its renewal, so nats.go keeps reconnecting.
func TestAServiceKeeperProbesOnlyWhileItsConnectionIsConnected(t *testing.T) {
	for _, row := range []struct {
		name         string
		reconnecting bool
	}{
		{name: "the control, connected"},
		{name: "reconnecting", reconnecting: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var refuse atomic.Bool
			rig := newRig(t, nil, func(_ context.Context, raw string) (identity.Caller, error) {
				if refuse.Load() {
					return identity.Caller{}, errors.New("the hub refuses every login now")
				}
				return readPlatformToken(raw)
			})
			fake := clocktest.New(time.Now())
			token := platformToken(daemonAccount, fake.Now().Add(time.Hour))
			option, keeper := natscred.ServiceOn(readerFunc(func() (string, error) { return token, nil }), fake)
			nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second),
				nats.MaxReconnects(-1), nats.ReconnectWait(time.Hour), nats.ReconnectJitter(0, 0))
			require.NoError(t, err)
			defer nc.Close()
			ctx, stop := context.WithCancel(t.Context())
			ended := keepUntilEnded(ctx, keeper, nc)
			defer func() {
				stop()
				requireEnded(t, ended, "its context was canceled")
			}()
			loggedIn := fake.Now()
			fake.AwaitArmedAt(t, "the keeper to wait for the renewal", renewalOf(t, token, loggedIn))
			refuse.Store(true)
			if row.reconnecting {
				require.NoError(t, nc.ForceReconnect())
				require.Equal(t, nats.RECONNECTING, nc.Status())
			}

			fake.Set(loggedIn.Add(natscred.LoginLife + time.Second))
			probed := testwait.Holds(2*time.Second, 25*time.Millisecond, func() bool {
				return slices.Contains(closedNames(t, rig.server), "daemon probe")
			})
			require.Equal(t, !row.reconnecting, probed, "the keeper probed past the end of the login it counted: %t; want %t", probed, !row.reconnecting)
			if row.reconnecting {
				require.Equal(t, nats.RECONNECTING, nc.Status())
			}
		})
	}
}

func TestTheOperatorsRenewalIsDecidedAsTheOperator(t *testing.T) {
	seen := &presented{}
	rig := newOperatorRig(t, seen.serviceToken)
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	option, keeper := natscred.ServiceOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	nc := rig.renewedOnce(t, seen, keptService{
		who:    "the operator",
		name:   "operator",
		inbox:  natsgrant.OperatorInbox,
		probe:  "operator probe",
		user:   "operator/" + operatorAccount,
		option: option,
		keeper: keeper,
		file:   file,
		fake:   fake,
		first:  platformToken(operatorAccount, fake.Now().Add(30*time.Minute)),
		later:  platformToken(operatorAccount, fake.Now().Add(50*time.Minute)),
	})

	list := "$JS.API.STREAM.LIST"
	require.NotContains(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased).Publish, list)
	require.NotContains(t, natsgrant.Operator(natsgrant.OperatorPhasePrepare).Publish, list)
	reply, err := nc.Request(list, []byte("{}"), 5*time.Second)
	require.NoError(t, err, "the reconnect's stream list, which Operator(held) publishes")
	var answer struct {
		Type  string `json:"type"`
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(reply.Data, &answer), "%s", reply.Data)
	require.Nil(t, answer.Error, "%s", reply.Data)
	require.Equal(t, "io.nats.jetstream.api.v1.stream_list_response", answer.Type)
}

const stepdownAccount = "system:serviceaccount:example-ns:example-stepdown"

func userInfo(t *testing.T, option nats.Option) (string, string) {
	t.Helper()
	opts := nats.GetDefaultOptions()
	require.NoError(t, option(&opts))
	require.NotNil(t, opts.UserInfo, "the option sets no UserInfo handler")
	require.True(t, opts.IgnoreAuthErrorAbort, "the option does not retry a refused token")
	return opts.UserInfo()
}

func TestTheStepDownCredentialSendsUserStepDownAndTheReadersToken(t *testing.T) {
	require.Equal(t, "stepdown", natscred.StepDownUser)
	require.Equal(t, "service", natscred.ServiceUser)
	file := filepath.Join(t.TempDir(), "token")
	first := platformToken(stepdownAccount, time.Now().Add(time.Hour))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))
	reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")

	option, _ := natscred.StepDown(reader)
	user, password := userInfo(t, option)
	require.Equal(t, natscred.StepDownUser, user)
	require.Equal(t, first, password)
	later := platformToken(stepdownAccount, time.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	user, password = userInfo(t, option)
	require.Equal(t, natscred.StepDownUser, user, "the next CONNECT")
	require.Equal(t, later, password, "the next CONNECT sent a token the reader no longer holds")

	t.Run("control: Service sends the user service", func(t *testing.T) {
		option, _ := natscred.Service(reader)
		user, password := userInfo(t, option)
		require.Equal(t, natscred.ServiceUser, user)
		require.Equal(t, later, password)
	})
}

func TestAProgramSignsInAgainBeforeTheShortestLoginThatTheHubGivesIt(t *testing.T) {
	option, keeper := natscred.Program(readerFunc(func() (string, error) { return "a token", nil }))
	user, password := userInfo(t, option)
	require.Equal(t, natscred.ProgramUser, user)
	require.Equal(t, "a token", password)
	loggedIn := time.Now()
	for range 20 {
		wait := natscred.RenewalOf(keeper, loggedIn, loggedIn.Add(time.Hour)).Sub(loggedIn)
		require.LessOrEqual(t, wait, natscred.ShortestCalloutLife(natsgrant.MailLoginLife)-natscred.ServiceLoginRenewBefore)
	}
}

func TestTheStepDownKeeperProbesAndRenewsAsTheStepDownUser(t *testing.T) {
	seen := &presented{}
	rig := startRig(t, "stepdown/-/*="+stepdownAccount, natscallout.Deps{ServiceToken: seen.serviceToken})
	file := filepath.Join(t.TempDir(), "token")
	fake := clocktest.New(time.Now())
	first := platformToken(stepdownAccount, fake.Now().Add(30*time.Minute))
	option, keeper := natscred.StepDownOn(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"), fake)
	rig.renewedOnce(t, seen, keptService{
		who:    "the step-down service",
		name:   "stepdown",
		inbox:  natsgrant.StepDownInbox,
		probe:  "stepdown probe",
		user:   "stepdown/" + stepdownAccount,
		option: option,
		keeper: keeper,
		file:   file,
		fake:   fake,
		first:  first,
		later:  platformToken(stepdownAccount, fake.Now().Add(50*time.Minute)),
	})
	require.Equal(t, 1, seen.count(first))
	require.Zero(t, rig.refused(t, "service_not_listed"), "a connection of the step-down credential asked for an entry other than its stepdown entry")
}

type keptService struct {
	who, name, inbox, probe, user string
	option                        nats.Option
	keeper                        natscred.Keeper
	fake                          *clocktest.Fake
	file, first, later            string
}

func (r *rig) renewedOnce(t *testing.T, seen *presented, service keptService) *nats.Conn {
	t.Helper()
	require.NoError(t, os.WriteFile(service.file, []byte(service.first+"\n"), 0o600))
	var reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(r.url, service.option, nats.Name(service.name), nats.CustomInboxPrefix(service.inbox),
		nats.Timeout(10*time.Second), onReconnect)
	require.NoError(t, err, "%s's token was refused:\n%s", service.who, r.log.String())
	t.Cleanup(nc.Close)
	before, err := nc.GetClientID()
	require.NoError(t, err)
	require.Equal(t, service.user, authorizedUser(t, r.server, before), "%s's first connection", service.who)
	go service.keeper.Keep(t.Context(), nc)

	require.NoError(t, os.WriteFile(service.file, []byte(service.later+"\n"), 0o600))
	renewal := renewalOf(t, service.first, service.fake.Now())
	service.fake.AwaitArmedAt(t, "the keeper's wait for the first token's renewal", renewal)
	service.fake.Set(renewal)
	var refusedAs []string
	admitted := func() bool {
		refusedAs = refusedAs[:0]
		for _, each := range connections(t, r.server, "state=closed&auth=1") {
			if each.Name != service.probe {
				continue
			}
			if each.AuthorizedUser == service.user {
				return true
			}
			refusedAs = append(refusedAs, each.AuthorizedUser+" ("+each.Reason+")")
		}
		return false
	}
	if !testwait.Holds(10*time.Second, 100*time.Millisecond, admitted) {
		t.Fatalf("the keeper's probe %q was never admitted as %s: the hub closed it %d times, as %v, and the connection reconnected %d times\n%s",
			service.probe, service.user, len(refusedAs), refusedAs, reconnected.Load(), r.log.String())
	}

	awaitReconnect(t, firstReconnect, 10*time.Second, "the keeper's reconnect with the later token")
	require.True(t, nc.IsConnected())
	awaitRenewalOf(t, service.fake, service.later)
	require.EqualValues(t, 1, reconnected.Load(), "the keeper reconnected more than once")
	require.Equal(t, 2, seen.count(service.later), "only the probe and reconnect present the later token")
	after, err := nc.GetClientID()
	require.NoError(t, err)
	require.NotEqual(t, before, after, "the keeper's reconnect kept the client id of the connection it replaced")
	require.Equal(t, service.user, authorizedUser(t, r.server, after), "the keeper's reconnect")
	return nc
}

type connection struct {
	CID            uint64 `json:"cid"`
	Name           string `json:"name"`
	AuthorizedUser string `json:"authorized_user"`
	Reason         string `json:"reason"`
}

func connections(t *testing.T, server *testnats.Server, query string) []connection {
	t.Helper()
	response, err := http.Get(server.MonitorURL() + "/connz?" + query)
	require.NoError(t, err)
	var connz struct {
		Connections []connection `json:"connections"`
	}
	decoded := json.NewDecoder(response.Body).Decode(&connz)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode, "/connz?%s", query)
	require.NoError(t, decoded)
	return connz.Connections
}

func authorizedUser(t *testing.T, server *testnats.Server, cid uint64) string {
	t.Helper()
	open := connections(t, server, "auth=1&cid="+strconv.FormatUint(cid, 10))
	require.Len(t, open, 1, "the hub's open connection %d", cid)
	require.Equal(t, cid, open[0].CID, "the hub answered another connection than %d", cid)
	return open[0].AuthorizedUser
}

func closedNames(t *testing.T, server *testnats.Server) []string {
	t.Helper()
	closed := connections(t, server, "state=closed")
	names := make([]string, 0, len(closed))
	for _, each := range closed {
		names = append(names, each.Name)
	}
	return names
}

func TestServiceCredentialRetriesAfterRefusals(t *testing.T) {
	var asked atomic.Int64
	refuseTwice := func(_ context.Context, raw string) (identity.Caller, error) {
		if asked.Add(1) <= 2 {
			return identity.Caller{}, errors.New("the broker could not verify the token yet")
		}
		return readPlatformToken(raw)
	}
	rig := newRig(t, nil, refuseTwice)
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(platformToken(daemonAccount, time.Now().Add(time.Hour))), 0o600))
	retrying := []nats.Option{nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.ReconnectWait(50 * time.Millisecond), nats.Timeout(5 * time.Second)}

	option, _ := natscred.Service(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"))
	nc, err := nats.Connect(rig.url, append(retrying, option)...)
	require.NoError(t, err)
	defer nc.Close()
	testwait.WithinPolling(t, 20*time.Second, 50*time.Millisecond, "the service's connection after two refusals", nc.IsConnected)
	require.GreaterOrEqual(t, asked.Load(), int64(3))

	t.Run("control: without IgnoreAuthErrorAbort", func(t *testing.T) {
		asked.Store(0)
		reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")
		closed := make(chan struct{})
		control, err := nats.Connect(rig.url, append(retrying,
			nats.UserInfoHandler(func() (string, string) { token, _ := reader.Read(); return natscred.ServiceUser, token }),
			nats.ClosedHandler(func(*nats.Conn) { close(closed) }))...)
		require.NoError(t, err)
		defer control.Close()
		select {
		case <-closed:
		case <-time.After(20 * time.Second):
			t.Fatalf("the control kept trying after the same refusal twice; connected: %t", control.IsConnected())
		}
		require.False(t, control.IsConnected())
	})
}

func TestIdentityNamesTheTokensAccount(t *testing.T) {
	account, err := natscred.Identity(platformToken(daemonAccount, time.Now().Add(time.Hour)))
	require.NoError(t, err)
	require.Equal(t, daemonAccount, account)
	encode := base64.RawURLEncoding.EncodeToString
	issuer, account, err := natscred.IssuerAndAccount(encode([]byte(`{}`)) + "." + encode([]byte(`{"iss":"https://accounts.google.com","sub":"117","email":"watch@example-project.iam.gserviceaccount.com"}`)) + ".x")
	require.NoError(t, err)
	require.Equal(t, []string{"https://accounts.google.com", "watch@example-project.iam.gserviceaccount.com"}, []string{issuer, account})
	_, err = natscred.Identity("not-a-jwt")
	require.Error(t, err)
}

func TestTheConnectUserCheckTakesTheServiceUsers(t *testing.T) {
	t.Parallel()
	for user, want := range map[string]bool{
		"service":                 true,
		"stepdown":                true,
		"capture-read":            true,
		"role-storage":            true,
		"Capture-read":            false,
		"role-service":            true,
		"Role-service":            false,
		"audit-drill":             true,
		"audit-drill-control":     true,
		"audit-read":              false,
		"wake-advisories":         false,
		"audit-drill-":            false,
		"hold-census":             true,
		"connection-cut":          true,
		"connection-cut-":         false,
		"catchup-store":           true,
		"catchup-answer":          true,
		"catchup":                 false,
		"catchup-census":          false,
		"Catchup-store":           false,
		"fanout":                  true,
		"fanout-answer":           true,
		"fanout-":                 false,
		"operator-notifications":  true,
		"operator-rolesuccession": true,
		"operator-catchup_store":  true,
		"operator-nosuch":         true,
		"":                        false,
		"clickhouse":              false,
		"session":                 false,
		"program":                 false,
		"operator":                false,
		"operator-":               false,
		"operator-Notifications":  false,
		"operator-a.b":            false,
		"operator-*":              false,
		"operator->":              false,
		"operator-a b":            false,
		"Operator-notifications":  false,
		"hold-census-2":           false,
		"Service":                 false,
		" service":                false,
		"stepdown ":               false,
	} {
		require.Equal(t, want, natscred.IsServiceUser(user), "IsServiceUser(%q)", user)
	}
}
