package natscred_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/natsgrant"
)

const daemonAccount = "system:serviceaccount:example-ns:example-daemon"

const operatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"

type rig struct {
	url      string
	server   *testnats.Server
	xkeySeed string
	log      *logtest.Buffer
	registry *metrics.Registry

	settings natscallout.Settings
	deps     natscallout.Deps
	service  *natscallout.Service
}

func newRig(t *testing.T, introspect func(context.Context, string) (oauthwire.Introspection, error),
	serviceToken func(context.Context, string) (identity.Caller, error)) *rig {
	t.Helper()
	return startRig(t, "daemon/-/*="+daemonAccount, natscallout.Deps{Introspect: introspect, ServiceToken: serviceToken})
}

func newOperatorRig(t *testing.T, serviceToken func(context.Context, string) (identity.Caller, error)) *rig {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signedAt := time.Now().UTC().Truncate(time.Microsecond)
	held := string(natsgrant.OperatorPhaseHeld)
	sig, err := signedrecord.Sign(private, signedrecord.HoldRow(1, held, "hold-1", signedAt))
	require.NoError(t, err)
	row := natshold.Reading{Gen: 1, Phase: held, HoldID: "hold-1", SignedAt: signedAt, Sig: sig}
	read := func(context.Context) (natshold.Reading, bool, error) { return row, true, nil }
	return startRig(t, "operator/-/*="+operatorAccount, natscallout.Deps{
		ServiceToken: serviceToken,
		Hold:         natscallout.NewHoldView(read, []ed25519.PublicKey{public}, nil, nil),
	})
}

func startRig(t *testing.T, services string, deps natscallout.Deps, static ...testnats.StaticUser) *rig {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys, static...)
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		return path
	}
	listed, err := config.ParseNATSServices(services, boot.Settings{})
	require.NoError(t, err)
	protected, err := calloutinventory.Of(listed, deps.DaemonProjects)
	require.NoError(t, err)
	log := &logtest.Buffer{}
	registry := metrics.New()
	deps.Log = slog.New(slog.NewTextHandler(log, nil))
	deps.Metrics = natscallout.NewMetrics(registry)
	r := &rig{
		url: url, server: server, xkeySeed: keys.XKeySeed, log: log, registry: registry,
		settings: natscallout.Settings{
			URLs:     []string{url},
			SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
			XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: listed,
			Protected: protected,
		},
		deps: deps,
	}
	r.startService(t)
	return r
}

func (r *rig) startService(t *testing.T) {
	t.Helper()
	service, err := natscallout.Start(t.Context(), r.settings, r.deps)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	require.NoError(t, service.Ready(ctx))
	r.service = service
}

func (r *rig) stopService() { r.service.Close() }

func (r *rig) refused(t *testing.T, label string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	total := 0
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		if !strings.HasPrefix(line, "broker_nats_callout_decisions_total{") || !strings.Contains(line, `outcome="refused",reason="`+label+`"}`) {
			continue
		}
		n, err := strconv.Atoi(line[strings.LastIndex(line, " ")+1:])
		if err != nil {
			t.Errorf("a counter line %q: %v", line, err)
			continue
		}
		total += n
	}
	return total
}

func thumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	sum, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(sum)
}

func liveFor(jkt string, tokens func(string) bool) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(_ context.Context, token string) (oauthwire.Introspection, error) {
		if !tokens(token) {
			return oauthwire.Introspection{}, nil
		}
		return oauthwire.Introspection{
			Active: true, Session: "ses_a", Person: "person@example.com", ClientID: ciphertoken.ExchangeClientID,
			ProjectScope: ciphertoken.ProjectScopePerson, Thumbprint: jkt, ExpiresAt: time.Now().Add(15 * time.Minute).Unix(),
			ValidFor: new(int64(oauthwire.MaxValidFor / time.Second)),
		}, nil
	}
}

func platformToken(account string, expiry time.Time) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": time.Now().Unix(), "exp": expiry.Unix()}) + ".unsigned"
}

func readPlatformToken(raw string) (identity.Caller, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return identity.Caller{}, errors.New("no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return identity.Caller{}, err
	}
	var claims struct {
		Sub      string `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return identity.Caller{}, fmt.Errorf("claims: %w", err)
	}
	account, err := config.ParseAccount("the platform token", claims.Sub, claims.Sub)
	if err != nil {
		return identity.Caller{}, err
	}
	return identity.Caller{Account: account, IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
}

const (
	loginRequests = "$SYS.REQ.USER.AUTH"
	loginAnswers  = "$SYS._INBOX.>"
)

func loginObserver(t *testing.T) (testnats.StaticUser, string) {
	t.Helper()
	seed, key := testnats.User(t)
	return testnats.StaticUser{NKey: key, Publish: []string{"observer.publishes.nothing"}, Subscribe: []string{loginRequests, loginAnswers}}, seed
}

func (r *rig) hearLogins(t *testing.T, observerSeed string) <-chan *jwt.UserClaims {
	t.Helper()
	xkey, err := nkeys.FromSeed([]byte(r.xkeySeed))
	require.NoError(t, err)
	conn, err := testnats.ConnectSeed(t, r.url, observerSeed)
	require.NoError(t, err, "the hub did not admit the observer")
	t.Cleanup(conn.Close)
	heard, logins := make(chan *nats.Msg, 64), make(chan *jwt.UserClaims, 64)
	for _, subject := range []string{loginRequests, loginAnswers} {
		_, err := conn.ChanSubscribe(subject, heard)
		require.NoError(t, err)
	}
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	admitted := func(answer []byte, serverXKey string) (*jwt.UserClaims, error) {
		opened, err := xkey.Open(answer, serverXKey)
		if err != nil {
			return nil, err
		}
		response, err := jwt.DecodeAuthorizationResponseClaims(string(opened))
		if err != nil {
			return nil, err
		}
		return jwt.DecodeUserClaims(response.Jwt)
	}
	go func() {
		var serverXKey string
		for {
			select {
			case <-t.Context().Done():
				return
			case msg := <-heard:
				if msg.Subject == loginRequests {
					serverXKey = msg.Header.Get("Nats-Server-Xkey")
					continue
				}
				user, err := admitted(msg.Data, serverXKey)
				if err != nil {
					t.Errorf("the auth service's answer admits no user: %v", err)
					return
				}
				logins <- user
			}
		}
	}()
	return logins
}
