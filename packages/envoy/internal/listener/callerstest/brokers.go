// Package callerstest holds the identities and the requests that tests of the listener's callers use:
// what a broker says of a token, a request signed for it, and the issuers of identity tokens.
package callerstest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Origin is the listener's own origin in the tests, which each proof of BrokerRequest names.
const Origin = "http://127.0.0.1:9020"

// Account is an identity token that the listener calls the broker with.
type Account string

func (a Account) Read() (string, error) { return string(a), nil }

// ProofsInMemory holds the proofs already used, in place of the listener's bucket.
type ProofsInMemory struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (s *ProofsInMemory) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	key := jti + "\x00" + htu
	used := s.seen[key]
	s.seen[key] = true
	return used, nil
}

// ServeTokens has tokens, which are a listener's callers.Brokers, checked by the broker at brokerURL. replay
// holds the proofs already used.
func ServeTokens(t *testing.T, tokens interface {
	Serve(ciphertoken.Options) error
}, brokerURL string, replay rfc9449.DPoPReplayStorage, adjust ...func(*ciphertoken.Options)) {
	t.Helper()
	options := ciphertoken.Options{
		BrokerURL: brokerURL,
		Account:   Account("listener-account-token"),
		Origins:   []string{Origin},
		Replay:    replay,
		WaitArm:   testwait.BoundArm(t),
	}
	for _, change := range adjust {
		change(&options)
	}
	if err := tokens.Serve(options); err != nil {
		t.Fatalf("build the broker-token verifier: %v", err)
	}
}

// SessionAnswer is the broker's answer for a token of a person's session.
func SessionAnswer(session, person, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:            true,
		Session:           session,
		Person:            person,
		ProjectScope:      ciphertoken.ProjectScopePerson,
		ValidFor:          new(int64(8)),
		ClientID:          ciphertoken.ExchangeClientID,
		Thumbprint:        jkt,
		ProjectsCheckedAt: time.Now().UnixMilli(),
	}
}

// ServiceAnswer is the broker's answer for a token of a service's session.
func ServiceAnswer(session, service, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:            true,
		Session:           session,
		Service:           service,
		ProjectScope:      ciphertoken.ProjectScopePerson,
		ValidFor:          new(int64(8)),
		ClientID:          ciphertoken.ExchangeClientID,
		Thumbprint:        jkt,
		ProjectsCheckedAt: time.Now().UnixMilli(),
	}
}

// ReadOnlyAnswer is the broker's answer for a token that may only read, and no project.
func ReadOnlyAnswer(session, service, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      session,
		Service:      service,
		ProjectScope: ciphertoken.ProjectScopeNone,
		Scope:        ciphertoken.ScopeRead,
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

// BrokerRequest returns a request with token and a new proof of it. Its context ends when the test
// gives up.
func BrokerRequest(t *testing.T, caller *ciphertokentest.Caller, method, path, token, body string) *http.Request {
	t.Helper()
	signed := caller.Signed(t, method, Origin+path, token)
	ctx, hangUp := context.WithCancel(context.Background())
	context.AfterFunc(testwait.Context(t), hangUp)
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	return request
}

// RequireRejectionLog requires one line that refuses a broker token for wantReason, or none where that
// is empty, and that the log holds neither the token nor its proof.
func RequireRejectionLog(t *testing.T, logged, wantReason, token, proof string) {
	t.Helper()
	const message = "listener: broker token rejected"
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(logged), "\n") {
		if strings.Contains(line, message) {
			lines++
			if !strings.Contains(line, `"reason":"`+wantReason+`"`) {
				t.Fatalf("rejection line does not name reason %q: %s", wantReason, line)
			}
		}
	}
	want := 0
	if wantReason != "" {
		want = 1
	}
	if lines != want {
		t.Fatalf("logged %d rejection lines, want %d; log: %s", lines, want, logged)
	}
	if token != "" && strings.Contains(logged, token) {
		t.Fatalf("the log repeats the access token it refused: %s", logged)
	}
	if proof != "" && strings.Contains(logged, proof) {
		t.Fatalf("the log repeats the proof it refused: %s", logged)
	}
}
