package envoylogin

import (
	"context"
	"crypto"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"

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
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const lookAccount = "system:serviceaccount:example-ns:example-broker"

func TestOnlyRightAnswersPass(t *testing.T) {
	t.Parallel()
	cuts := map[string]string{
		"BROKER_K8S_OIDC_ISSUER": "https://issuer.example", "BROKER_K8S_OIDC_AUDIENCE": "broker", "BROKER_NATS_K8S_AUDIENCE": "envoy-nats",
		"BROKER_NATS_SERVICES": "connection-cut/-/*=" + lookAccount, "BROKER_NATS_SERVER_NAMES": "hub-0",
	}
	startsOnNative := map[string]string{"BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NEW_SESSION_PATH": "native", "BROKER_NATS_NATIVE_INSTALL": "example 1.2.3"}
	onLegacy, onNative, untold := sessionpath.Told{Path: sessionpath.Legacy}, sessionpath.Told{Path: sessionpath.Native}, sessionpath.Told{Problem: sessionpath.TryAgain}
	for name, row := range map[string]struct {
		settings         map[string]string
		told             sessionpath.Told
		onlyReads        bool
		change           func(*answers)
		service, session string
	}{
		"right":                          {told: onLegacy},
		"right, and it cuts connections": {settings: cuts, told: onLegacy},
		"right, on native":               {settings: startsOnNative, told: onNative},
		"right, in a restore":            {settings: map[string]string{"BROKER_NATS_SESSION_PROFILES": "restore"}, told: untold},
		"the broker names no path":       {settings: startsOnNative, told: untold, session: errPathNotTold.Error()},
		"a database user who only reads": {told: onLegacy, onlyReads: true, session: "read-only transaction"},
		"the account's token is not verified": {settings: cuts, told: onLegacy, service: "service token not verified", change: func(a *answers) {
			a.today.ServiceToken = func(context.Context, string) (identity.Caller, error) {
				return identity.Caller{}, errors.New("the token did not verify")
			}
		}},
		"it lets in an account of no list": {settings: cuts, told: onLegacy, service: errCutNotListed.Error(), change: func(a *answers) { a.nats.ServerNames = nil }},
		"the broker gives no token": {told: onLegacy, session: "no token: the broker is away", change: func(a *answers) {
			a.trade = func(context.Context) (signIn, error) { return signIn{}, errors.New("the broker is away") }
		}},
		"the session signed for another nonce": {told: onLegacy, session: "proof invalid", change: func(a *answers) {
			trade := a.trade
			a.trade = func(ctx context.Context) (signIn, error) {
				in, err := trade(ctx)
				in.nonce = "another"
				return in, err
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := answersOf(t, row.settings, row.told, row.onlyReads)
			if row.change != nil {
				row.change(asked)
			}
			for range 2 {
				requireSays(t, row.service, asked.asService(t.Context()))
				requireSays(t, row.session, asked.asSession(t.Context()))
			}
		})
	}
}

func requireSays(t *testing.T, want string, err error) {
	t.Helper()
	if want == "" {
		require.NoError(t, err)
		return
	}
	require.ErrorContains(t, err, want)
}

// answersOf are the answers of a program with the example's settings and these, at a database with the login's tables. The
// broker's token for the look's session names the path as told.
func answersOf(t *testing.T, more map[string]string, told sessionpath.Told, onlyReads bool) *answers {
	t.Helper()
	given := exampleSettings(t)
	maps.Copy(given, more)
	given["NATS_SERVICE_TOKEN_FILE"] = filepath.Join(t.TempDir(), "nats-token")
	require.NoError(t, os.WriteFile(given["NATS_SERVICE_TOKEN_FILE"], []byte("token-of-the-account"), 0o600))
	given["BROKER_NATS_LOGIN_DATABASE_URL"] = storetest.DatabaseURL(t)
	require.NoError(t, Migrate(t.Context(), from(given), io.Discard))
	if onlyReads {
		address, err := url.Parse(given["BROKER_NATS_LOGIN_DATABASE_URL"])
		require.NoError(t, err)
		query := address.Query()
		query.Set("default_transaction_read_only", "on")
		address.RawQuery = query.Encode()
		given["BROKER_NATS_LOGIN_DATABASE_URL"] = address.String()
	}
	settings, err := Load(from(given))
	require.NoError(t, err)
	nats := settings.Login.NATS
	login, err := natslogin.OpenToAnswer(t.Context(), natslogin.Options{NATS: nats, Registry: metrics.New(), Log: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	t.Cleanup(login.Close)
	require.NoError(t, login.Database.Start(t.Context()))

	key, err := proof.NewKey()
	require.NoError(t, err)
	sum, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	authority, err := native.EncodeTokenAnswer(native.TokenAnswer{Scope: oauthwire.ProjectScopePublic, OnBehalfOf: "service:" + lookAccount})
	require.NoError(t, err)
	const token = "access-token-of-the-look"
	deps := natscallout.Deps{
		Introspect: func(_ context.Context, asked string) (oauthwire.Introspection, error) {
			return oauthwire.Introspection{
				Active: asked == token, Session: lookSession, Service: lookAccount, ClientID: ciphertoken.ExchangeClientID, ProjectScope: oauthwire.ProjectScopePublic,
				Thumbprint: base64.RawURLEncoding.EncodeToString(sum), ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), Authority: authority,
				Path: oauthwire.SessionPath{Path: string(told.Path), Problem: string(told.Problem), Programs: []string{"legacy", "native"}},
			}, nil
		},
		ServiceToken: func(context.Context, string) (identity.Caller, error) {
			return identity.Caller{Account: identity.Account{Kind: kubernetes.Kind, Address: lookAccount}, IssuedAt: time.Now(), Expiry: time.Now().Add(time.Hour)}, nil
		},
		Paths: login.Paths.AtTheHub, NativeGrant: natsgrant.NativeSession, Lists: login.Paths.HoldList, Label: login.Database.Label,
		LetsIn: nats.PathsLetIn, Metrics: login.Metrics, Log: slog.New(slog.DiscardHandler), Program: programName,
	}
	return newAnswers(nats, login.Paths, deps, func(context.Context) (signIn, error) {
		const nonce = "a-nonce"
		signature, err := cipherclient.ConnectionProof(key, token, nonce)
		return signIn{token: token, nonce: nonce, signature: base64.RawURLEncoding.EncodeToString([]byte(signature)), told: told}, err
	})
}
