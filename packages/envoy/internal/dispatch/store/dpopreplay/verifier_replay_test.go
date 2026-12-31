package dpopreplay

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	replayOrigin       = "https://dispatch.test"
	replayResourcePath = "/api/v1/sessions"
)

type replayRig struct {
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
	verifier *ciphertoken.Verifier
}

func newReplayRig(t *testing.T, token string, origins ...string) *replayRig {
	t.Helper()
	database := storetest.Open(t)
	now := time.Now()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("dispatchs-own-projected-service-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the account token file: %v", err)
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", path),
		Origins:   origins,
		Replay:    NewDPoPProofs(database.Pool),
		Address:   func(r *http.Request) string { return r.RemoteAddr },
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("ciphertoken.New: %v", err)
	}
	broker.Says(token, ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_a1b2c3",
		Person:       "sjawhar",
		ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects:     []string{"INFRA"},
		Scope:        "dispatch.write",
		ExpiresAt:    now.Add(time.Hour).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   caller.JKT(),
	})
	return &replayRig{broker: broker, caller: caller, verifier: verifier}
}

func (r *replayRig) request(t *testing.T, url, token string) *http.Request {
	t.Helper()
	signed := r.caller.Signed(t, http.MethodGet, url, token)
	signed.RemoteAddr = "203.0.113.7:51789"
	return signed
}

func TestAReplayedProofIsRefused(t *testing.T) {
	t.Parallel()
	const token = "a-token-whose-proof-is-captured"
	rig := newReplayRig(t, token, replayOrigin)
	signed := rig.request(t, replayOrigin+replayResourcePath, token)

	if _, err := rig.verifier.Verify(t.Context(), signed); err != nil {
		t.Fatalf("the first presentation: %v", err)
	}
	_, err := rig.verifier.Verify(t.Context(), signed)
	if !errors.Is(err, ciphertoken.ErrProofInvalid) {
		t.Fatalf("the replayed proof answered %v, want ErrProofInvalid", err)
	}
	if rig.broker.Count() != 1 {
		t.Fatalf("the replay cost %d introspections in all, want 1: it was refused by the store", rig.broker.Count())
	}
}

func TestAProofSpentAtOneOriginDispatchNamesIsRefusedAtTheOther(t *testing.T) {
	t.Parallel()
	const inClusterOrigin = "http://dispatch.internal.example:8766"
	const token = "a-token-presented-inside-the-cluster"
	rig := newReplayRig(t, token, replayOrigin, inClusterOrigin)

	for signedFor, presentedAt := range map[string]string{replayOrigin: inClusterOrigin, inClusterOrigin: replayOrigin} {
		first := rig.request(t, signedFor+replayResourcePath, token)
		if _, err := rig.verifier.Verify(t.Context(), first); err != nil {
			t.Fatalf("a proof for %s, presented there first: %v", signedFor, err)
		}
		other, err := url.Parse(presentedAt)
		if err != nil {
			t.Fatal(err)
		}
		second := first.Clone(t.Context())
		second.URL.Scheme, second.URL.Host, second.Host = other.Scheme, other.Host, other.Host
		if _, err := rig.verifier.Verify(t.Context(), second); !errors.Is(err, ciphertoken.ErrProofInvalid) || !strings.Contains(err.Error(), "already been used") {
			t.Fatalf("the proof for %s, presented again at %s, answered %v, want ErrProofInvalid as a replay", signedFor, presentedAt, err)
		}
	}
}
