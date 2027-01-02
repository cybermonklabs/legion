package envoylogin

import (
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

func readerOf(t *testing.T, clock *clocktest.Fake, answer func() brokerAnswer) *ciphertoken.LoginReader {
	t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		answer := answer()
		w.WriteHeader(answer.status)
		fmt.Fprint(w, answer.body)
	}))
	t.Cleanup(broker.Close)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("the-program's-own-token"), 0o600))
	reader, err := ciphertoken.NewLoginReader(broker.URL, ciphertoken.NewAccountToken(cipherTokenFileSetting, token), broker.Client(), clock)
	require.NoError(t, err)
	return reader
}

func TestOnlyASetupWithoutCipherPassesWithoutItsAnswers(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		withoutCipher   bool
		set, own, named string
		cause           error
	}{
		"Cipher names no id":                                {false, exampleDatabase, exampleDatabase, "", errBrokerNamesNone},
		"the service names no id":                           {true, exampleDatabase, exampleDatabase, "", nil},
		"neither the service nor the setting names an id":   {true, "", exampleDatabase, "", nil},
		"the service names the program's own database":      {true, "", exampleDatabase, exampleDatabase, nil},
		"the service names another database":                {true, exampleDatabase, exampleDatabase, anotherDatabase, errBrokersOtherDatabase},
		"the service alone names a database, another one":   {true, "", exampleDatabase, anotherDatabase, errBrokersOtherDatabase},
		"the setting names another database":                {true, anotherDatabase, exampleDatabase, "", errOtherDatabase},
		"nobody names an id, and the program's is not read": {true, "", "", "", errDatabaseUnread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := clocktest.New(time.Now())
			reader := readerOf(t, clock, func() brokerAnswer {
				if row.named == "" {
					return namingDatabase("")
				}
				return namingDatabase(`, "database": "` + row.named + `"`)
			})
			look := databaseLook(Settings{DatabaseID: row.set, WithoutCipher: row.withoutCipher}, func() string { return row.own }, reader, clock)
			require.ErrorIs(t, look.check(t.Context()), row.cause)
		})
	}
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
			clock := clocktest.New(time.Now())
			reader := readerOf(t, clock, func() brokerAnswer { return *around.broker.Load() })
			user, issuer, xkey := around.seeds[nkeys.PrefixByteUser], around.seeds[nkeys.PrefixByteAccount], around.seeds[nkeys.PrefixByteCurve]
			looks := []*look{
				databaseLook(Settings{DatabaseID: exampleDatabase}, func() string { return *around.database.Load() }, reader, clock),
				keysLook(HubKeys{User: user.public, Issuer: issuer.public, XKey: xkey.public}, config.NATSCallout{SeedFile: user.path, IssuerSeedFile: issuer.path, XKeySeedFile: xkey.path}),
			}
			registry, health := metrics.New(), newHealth(&natslogin.Sets{})
			watchLooks(registry, looks)
			served := routes(registry, health)
			get := func(path string) *httptest.ResponseRecorder {
				answer := httptest.NewRecorder()
				served.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, path, nil))
				return answer
			}
			again, passed := clock.Now().Add(retryEvery), make(chan error, 1)
			go func() { passed <- pass(t.Context(), looks, health, clock, slog.New(slog.DiscardHandler)) }()

			clock.AwaitArmedAt(t, "the next look", again)
			var failed *lookFailed
			require.ErrorIs(t, health.ready(), row.cause)
			require.ErrorAs(t, health.ready(), &failed)
			require.Equal(t, row.look, failed.number)
			require.Equal(t, http.StatusServiceUnavailable, get("/readyz").Code)
			series := fmt.Sprintf("envoy_login_look_failed{look=\"%d\"} ", row.look)
			require.Contains(t, get("/metrics").Body.String(), series+"1\n")

			around.mend(t)
			clock.Advance(retryEvery)
			require.NoError(t, testwait.Receive(t, "the looks to pass", passed))
			require.Contains(t, get("/metrics").Body.String(), series+"0\n")
			require.ErrorIs(t, health.ready(), natscallout.ErrJudgePending)
		})
	}
}
