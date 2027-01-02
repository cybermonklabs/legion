package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	exampleDatabase = "0b9d2c3e-6a53-4a57-9c34-2f4de1a7c001"
	anotherDatabase = "0b9d2c3e-6a53-4a57-9c34-2f4de1a7c002"
)

type brokerAnswer struct {
	status int
	body   string
}

func namingDatabase(member string) brokerAnswer {
	return brokerAnswer{http.StatusOK, `{"active": false, "login": {"path": {}, "records": {}` + member + `}}`}
}

// surroundings are what the looks look at, all of them right until a test changes one.
type surroundings struct {
	database atomic.Pointer[string]
	broker   atomic.Pointer[brokerAnswer]
	seeds    map[nkeys.PrefixByte]seedFile
}

type seedFile struct{ path, seed, public string }

func (s *surroundings) mend(t *testing.T) {
	t.Helper()
	s.setDatabase(exampleDatabase)
	s.answer(namingDatabase(`, "database": "` + exampleDatabase + `"`))
	for _, file := range s.seeds {
		require.NoError(t, os.WriteFile(file.path, []byte(file.seed), 0o600))
	}
}

func (s *surroundings) setDatabase(id string) { s.database.Store(&id) }

func (s *surroundings) answer(answer brokerAnswer) { s.broker.Store(&answer) }

func newSeedFile(t *testing.T, kind nkeys.PrefixByte) seedFile {
	t.Helper()
	pair, err := nkeys.CreatePair(kind)
	require.NoError(t, err)
	seed, err := pair.Seed()
	require.NoError(t, err)
	public, err := pair.PublicKey()
	require.NoError(t, err)
	file := seedFile{filepath.Join(t.TempDir(), "seed"), string(seed), public}
	require.NoError(t, os.WriteFile(file.path, seed, 0o600))
	return file
}

func TestAFailedLookKeepsTheProgramOutUntilItsCauseIsGone(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		look  int
		fault func(*testing.T, *surroundings)
		cause error
	}{
		"its own database is not read yet": {2, func(_ *testing.T, s *surroundings) { s.setDatabase("") }, errDatabaseUnread},
		"its own database is another one":  {2, func(_ *testing.T, s *surroundings) { s.setDatabase(anotherDatabase) }, errOtherDatabase},
		"the broker has another database": {2, func(_ *testing.T, s *surroundings) {
			s.answer(namingDatabase(`, "database": "` + anotherDatabase + `"`))
		}, errBrokersOtherDatabase},
		"the broker names no database": {2, func(_ *testing.T, s *surroundings) { s.answer(namingDatabase("")) }, errBrokerNamesNone},
		"the broker is older": {2, func(_ *testing.T, s *surroundings) {
			s.answer(brokerAnswer{http.StatusNotFound, "404 page not found"})
		}, ciphertoken.ErrNoLoginRoute},
		"the broker takes it for another account": {2, func(_ *testing.T, s *surroundings) {
			s.answer(brokerAnswer{http.StatusForbidden, `{"code": "ACCOUNT_NOT_LISTED", "error": "no"}`})
		}, ciphertoken.ErrNotTheLoginsAccount},
		"the broker is away": {2, func(_ *testing.T, s *surroundings) {
			s.answer(brokerAnswer{http.StatusServiceUnavailable, "{}"})
		}, ciphertoken.ErrBrokerUnreachable},
		"the hub has another issuer": {3, func(t *testing.T, s *surroundings) {
			require.NoError(t, os.WriteFile(s.seeds[nkeys.PrefixByteAccount].path, []byte(newSeedFile(t, nkeys.PrefixByteAccount).seed), 0o600))
		}, errOtherKeys},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			around := &surroundings{seeds: map[nkeys.PrefixByte]seedFile{}}
			for _, kind := range []nkeys.PrefixByte{nkeys.PrefixByteUser, nkeys.PrefixByteAccount, nkeys.PrefixByteCurve} {
				around.seeds[kind] = newSeedFile(t, kind)
			}
			around.mend(t)
			row.fault(t, around)
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				answer := *around.broker.Load()
				w.WriteHeader(answer.status)
				fmt.Fprint(w, answer.body)
			}))
			t.Cleanup(broker.Close)
			token := filepath.Join(t.TempDir(), "token")
			require.NoError(t, os.WriteFile(token, []byte("the-program's-own-token"), 0o600))
			clock := clocktest.New(time.Now())
			reader, err := ciphertoken.NewLoginReader(broker.URL, ciphertoken.NewAccountToken(cipherTokenFileSetting, token), broker.Client(), clock)
			require.NoError(t, err)
			user, issuer, xkey := around.seeds[nkeys.PrefixByteUser], around.seeds[nkeys.PrefixByteAccount], around.seeds[nkeys.PrefixByteCurve]
			looks := []*look{
				databaseLook(exampleDatabase, func() string { return *around.database.Load() }, func(ctx context.Context) (string, error) {
					_, id, err := reader.Read(ctx, noToken)
					return id, err
				}),
				keysLook(HubKeys{User: user.public, Issuer: issuer.public, XKey: xkey.public}, config.NATSCallout{SeedFile: user.path, IssuerSeedFile: issuer.path, XKeySeedFile: xkey.path}),
			}
			registry, health := metrics.New(), newHealth(&natslogin.Sets{}, nil)
			watchLooks(registry, looks)
			served := routes(registry, health)
			get := func(path string) *httptest.ResponseRecorder {
				answer := httptest.NewRecorder()
				served.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, path, nil))
				return answer
			}
			again, passed := clock.Now().Add(retryEvery), make(chan error, 1)
			go func() { passed <- pass(t.Context(), looks, health, clock, slog.New(slog.DiscardHandler)) }()

			testwait.Eventually(t, "the first round of looks", func() bool { return !errors.Is(health.check(t.Context()), errStarting) })
			clock.AwaitArmedAt(t, "the next look", again)
			var failed *lookFailed
			require.ErrorIs(t, health.check(t.Context()), row.cause)
			require.ErrorAs(t, health.check(t.Context()), &failed)
			require.Equal(t, row.look, failed.number)
			require.Equal(t, http.StatusServiceUnavailable, get("/readyz").Code)
			series := fmt.Sprintf("envoy_login_look_failed{look=\"%d\"} ", row.look)
			require.Contains(t, get("/metrics").Body.String(), series+"1\n")

			around.mend(t)
			clock.Advance(retryEvery)
			require.NoError(t, testwait.Receive(t, "the looks to pass", passed))
			require.Contains(t, get("/metrics").Body.String(), series+"0\n")
			require.ErrorIs(t, health.check(t.Context()), natscallout.ErrJudgePending)
		})
	}
}
