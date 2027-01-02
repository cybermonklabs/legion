package envoylogin

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const lookToken = "access-token-of-the-look"

// copyStand is a database with the login's tables, and a broker that answers the question of the hub's login alone. The
// copies of the program that stand on it are in this process.
type copyStand struct {
	given    map[string]string
	database string
	pool     *pgxpool.Pool
	keys     testnats.CalloutKeys
	// told is what the broker's token for the look's session says of its path.
	told   atomic.Pointer[sessionpath.Told]
	broker atomic.Pointer[http.HandlerFunc]
	signed *ecdsa.PrivateKey
	thumb  string
}

func newCopyStand(t *testing.T, more map[string]string) *copyStand {
	t.Helper()
	s := &copyStand{given: exampleSettings(t), keys: testnats.NewCalloutKeys(t)}
	s.told.Store(&sessionpath.Told{Path: sessionpath.Legacy})
	dir := t.TempDir()
	require.NoError(t, s.keys.WriteSeeds(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "token"), []byte("token-of-the-account"), 0o600))
	maps.Copy(s.given, map[string]string{
		"ENVOY_LOGIN_MODE": "answer", "ENVOY_LOGIN_CIPHER_PUBLIC_URL": "https://broker.example",
		"ENVOY_LOGIN_EXCHANGE_TOKEN_FILE": filepath.Join(dir, "token"), "ENVOY_LOGIN_CIPHER_TOKEN_FILE": filepath.Join(dir, "token"),
		"NATS_SERVICE_TOKEN_FILE": filepath.Join(dir, "token"),
		"BROKER_NATS_SEED_FILE":   filepath.Join(dir, "service.seed"), "BROKER_NATS_ISSUER_SEED_FILE": filepath.Join(dir, "issuer.seed"),
		"BROKER_NATS_XKEY_SEED_FILE": filepath.Join(dir, "xkey.seed"),
		"ENVOY_LOGIN_HUB_KEYS":       "user=" + s.keys.ServicePublic + ",issuer=" + s.keys.IssuerPublic + ",xkey=" + s.keys.XKeyPublic,
		"ENVOY_LOGIN_WITHOUT_CUT":    "true", "BROKER_NATS_LOGIN_DATABASE_URL": storetest.DatabaseURL(t),
	})
	maps.Copy(s.given, more)
	if s.given["BROKER_NATS_SERVER_NAMES"] != "" {
		delete(s.given, "ENVOY_LOGIN_WITHOUT_CUT")
	}
	var id bytes.Buffer
	require.NoError(t, Migrate(t.Context(), from(s.given), &id))
	s.database = strings.TrimSpace(id.String())
	s.given["ENVOY_LOGIN_DATABASE_ID"] = s.database
	var err error
	s.pool, err = pgxpool.New(t.Context(), s.given["BROKER_NATS_LOGIN_DATABASE_URL"])
	require.NoError(t, err)
	t.Cleanup(s.pool.Close)

	s.signed, err = proof.NewKey()
	require.NoError(t, err)
	sum, err := (&jose.JSONWebKey{Key: s.signed.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	s.thumb = base64.RawURLEncoding.EncodeToString(sum)
	s.answer(s.naming(s.database))
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*s.broker.Load())(w, r) }))
	t.Cleanup(broker.Close)
	s.given["ENVOY_LOGIN_CIPHER_URL"] = broker.URL
	return s
}

// answer has the broker answer each question by handler from now on.
func (s *copyStand) answer(handler http.HandlerFunc) { s.broker.Store(&handler) }

// naming is a broker that knows the look's token, and names database as the login's.
func (s *copyStand) naming(database string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := oauthwire.Introspection{}
		if r.PostFormValue("token") == lookToken {
			answer = s.introspection(lookSession)
		}
		_ = json.NewEncoder(w).Encode(oauthwire.ForLogin(answer, database))
	}
}

func refusing(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "{}", status) }
}

func after(wait time.Duration, answer http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		testwait.Pause(wait)
		answer(w, r)
	}
}

func (s *copyStand) introspection(session string) oauthwire.Introspection {
	authority, err := native.EncodeTokenAnswer(native.TokenAnswer{Scope: oauthwire.ProjectScopePublic, OnBehalfOf: "service:" + lookAccount})
	if err != nil {
		panic(err)
	}
	told := s.told.Load()
	return oauthwire.Introspection{
		Active: true, Session: session, Service: lookAccount, ClientID: ciphertoken.ExchangeClientID, ProjectScope: oauthwire.ProjectScopePublic,
		Thumbprint: s.thumb, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), Authority: authority,
		Path: oauthwire.SessionPath{Path: string(told.Path), Problem: string(told.Problem), Programs: []string{"legacy", "native"}},
	}
}

// trade signs in with the token of the look's session.
func (s *copyStand) trade(context.Context) (signIn, error) {
	const nonce = "a-nonce"
	signature, err := cipherclient.ConnectionProof(s.signed, lookToken, nonce)
	return signIn{token: lookToken, nonce: nonce, signature: base64.RawURLEncoding.EncodeToString([]byte(signature)), told: *s.told.Load()}, err
}

// passedBefore stores that a copy with the stand's address of the broker passed every look long ago.
func (s *copyStand) passedBefore(t *testing.T) {
	t.Helper()
	s.exec(t, `insert into login_contacts (broker_url, answered_at, passed_at) values ($1, now() - interval '1 day', now() - interval '1 day')`, s.given["ENVOY_LOGIN_CIPHER_URL"])
}

// wrote stores that a copy wrote note so long ago.
func (s *copyStand) wrote(t *testing.T, note string, ago time.Duration) {
	t.Helper()
	s.exec(t, `insert into nats_cut_looks (part, done_at) values ($1, clock_timestamp() - $2::interval) on conflict (part) do update set done_at = excluded.done_at`, note, ago)
}

func (s *copyStand) exec(t *testing.T, statement string, values ...any) {
	t.Helper()
	_, err := s.pool.Exec(t.Context(), statement, values...)
	require.NoError(t, err)
}

// notes are the notes of the login that stand in the database, without those of the cut.
func (s *copyStand) notes(t *testing.T) []string {
	t.Helper()
	var notes []string
	require.NoError(t, s.pool.QueryRow(t.Context(), `select array_agg(part order by part) from nats_cut_looks where part like 'login-%'`).Scan(&notes))
	return notes
}

// testCopy is a copy of the program on a copyStand.
type testCopy struct {
	*answering
	registry *metrics.Registry
	logs     *logtest.Buffer
	deps     natscallout.Deps
}

func readingOnly(given map[string]string) {
	address, err := url.Parse(given["BROKER_NATS_LOGIN_DATABASE_URL"])
	if err != nil {
		panic(err)
	}
	query := address.Query()
	query.Set("default_transaction_read_only", "on")
	address.RawQuery = query.Encode()
	given["BROKER_NATS_LOGIN_DATABASE_URL"] = address.String()
}

func (s *copyStand) copy(t *testing.T, changes ...func(map[string]string)) *testCopy {
	t.Helper()
	return s.copyAt(t, clock.Real(), changes...)
}

func (s *copyStand) copyAt(t *testing.T, clock clock.Clock, changes ...func(map[string]string)) *testCopy {
	t.Helper()
	given := maps.Clone(s.given)
	for _, change := range changes {
		change(given)
	}
	settings, err := Load(from(given))
	require.NoError(t, err)
	c := &testCopy{registry: metrics.New(), logs: &logtest.Buffer{}}
	log := slog.New(slog.NewTextHandler(c.logs, nil))
	open := natslogin.OpenToAnswer
	if !settings.Answers {
		open = natslogin.OpenToJudge
	}
	login, err := open(t.Context(), loginOptions(settings, c.registry, log))
	require.NoError(t, err)
	t.Cleanup(login.Close)
	require.NoError(t, login.Database.Start(t.Context()))
	testwait.Eventually(t, "the id of the login's database", func() bool { return login.Database.KnownID() != "" })
	reader, err := ciphertoken.NewLoginReader(settings.CipherURL, ciphertoken.NewAccountToken(cipherTokenFileSetting, settings.CipherTokenFile), nil, clock)
	require.NoError(t, err)
	sets := &natslogin.Sets{}
	health := newHealth(sets, func(ctx context.Context) (bool, error) { return fresh(ctx, login.Notes(), ends.NoteProgramAtHub) })
	c.answering = newAnswering(settings, login, sets, health, reader, c.registry, clock, log)
	c.trade = s.trade
	c.deps = natscallout.Deps{
		Introspect: introspect(reader, login.Metrics),
		ServiceToken: func(context.Context, string) (identity.Caller, error) {
			return identity.Caller{Account: identity.Account{Kind: kubernetes.Kind, Address: lookAccount}, IssuedAt: time.Now(), Expiry: time.Now().Add(time.Hour)}, nil
		},
		Paths: login.Paths.AtTheHub, NativeGrant: natsgrant.NativeSession, Lists: login.Paths.HoldList, Label: login.Database.Label,
		LetsIn: settings.Login.NATS.PathsLetIn, Metrics: login.Metrics, Log: log, Program: programName,
	}
	c.answers = newAnswers(settings.Login.NATS, login.Paths, c.deps, c.trade)
	return c
}

// looksOnce makes one round of looks, and answers why each that keeps the copy out does.
func (c *testCopy) looksOnce(ctx context.Context) []error { return lookOnce(ctx, c.looks(), c.clock) }

// requireSeries holds what envoy_login_look_failed shows of looks 1 and 2.
func (c *testCopy) requireSeries(t *testing.T, look1, look2 int, why string) {
	t.Helper()
	answer := httptest.NewRecorder()
	c.registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for look, want := range map[string]int{"1": look1, "2": look2} {
		require.Contains(t, answer.Body.String(), "envoy_login_look_failed{look=\""+look+"\"} "+string(rune('0'+want))+"\n", why)
	}
}

// start runs the copy until the test or stop ends it.
func (c *testCopy) start(t *testing.T) (stop func()) {
	t.Helper()
	ctx, end := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		ended <- c.run(ctx, c.deps, func(err error) { t.Errorf("the copy cannot go on: %v", err) })
	}()
	stop = sync.OnceFunc(func() {
		end()
		<-ended
	})
	t.Cleanup(stop)
	return stop
}
