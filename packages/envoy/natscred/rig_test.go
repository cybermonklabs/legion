package natscred_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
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
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
)

const daemonAccount = "system:serviceaccount:example-ns:example-daemon"

type rig struct {
	url      string
	log      *logtest.Buffer
	registry *metrics.Registry
}

func newRig(t *testing.T, introspect func(context.Context, string) (oauthwire.Introspection, error),
	serviceToken func(context.Context, string) (identity.Caller, error)) *rig {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		return path
	}
	listed, err := config.ParseNATSServices("daemon/-/*="+daemonAccount, boot.Settings{})
	require.NoError(t, err)
	protected, err := calloutinventory.Of(listed, nil)
	require.NoError(t, err)
	r := &rig{url: url, log: &logtest.Buffer{}, registry: metrics.New()}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs:     []string{url},
		SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: listed,
		Protected: protected,
	}, natscallout.Deps{
		Introspect: introspect, ServiceToken: serviceToken,
		Log: slog.New(slog.NewTextHandler(r.log, nil)), Metrics: natscallout.NewMetrics(r.registry),
	})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	require.NoError(t, service.Ready(ctx))
	return r
}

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
