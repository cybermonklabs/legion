package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// LegionAgentRole reads only the listener's own 404 for a session its Legion agent registry holds
// no entry of, in the text the listener writes (listenerwire.UnknownLegionAgentError), as "no
// agent". A session id the registry can hold no entry of (listenerwire.IsLegionAgentSessionID),
// priv=held among them, is ErrUnavailable with no call made: the listener lets such a session claim
// a Legion role, and the registry can never name it. The controls: the entry's role token for a
// session the registry names, and every other 404 - the router's of a listener without the route,
// and an unknown-agent answer naming another session - and a 503, which are each ErrUnavailable,
// never "no agent".
func TestLegionAgentRoleReadsOnlyTheRegistrysOwnUnknownAgentAnswerAsNoAgent(t *testing.T) {
	var calls atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		sessionID, ok := strings.CutPrefix(r.URL.Path, "/v1/legion/agents/sessions/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch sessionID {
		case "ses-agent":
			_ = json.NewEncoder(w).Encode(listenerwire.LegionAgentAnswer{LegionAgent: listenerwire.LegionAgent{
				SessionID: sessionID, RoleToken: "legion-priv-priv-1-reviewer",
			}})
		case "ses-none":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: listenerwire.UnknownLegionAgentError(sessionID)})
		case "ses-another":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: listenerwire.UnknownLegionAgentError("ses-none")})
		case "ses-router":
			http.NotFound(w, r)
		case "ses.bad":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: `session_id "ses.bad" must be letters, digits, '-' and '_'`})
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: "the registry did not answer"})
		}
	}))
	defer listener.Close()
	path := filepath.Join(t.TempDir(), "listener-account-token")
	writeAccountToken(t, path, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour)))
	client := New(listener.URL, WithAccountTokenFile(path), WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))))

	if token, err := client.LegionAgentRole(context.Background(), "ses-agent"); err != nil || token != "legion-priv-priv-1-reviewer" {
		t.Fatalf("a session the registry names: %q, %v; want its role token", token, err)
	}
	if token, err := client.LegionAgentRole(context.Background(), "ses-none"); !errors.Is(err, ErrNotFound) || token != "" {
		t.Fatalf("a session the registry names no entry of: %q, %v; want ErrNotFound", token, err)
	}
	for _, sessionID := range []string{"ses-another", "ses-router", "ses-down"} {
		if token, err := client.LegionAgentRole(context.Background(), sessionID); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) || token != "" {
			t.Fatalf("%s: %q, %v; want ErrUnavailable", sessionID, token, err)
		}
	}
	before := calls.Load()
	for _, sessionID := range []string{"priv=held", "ses.bad", strings.Repeat("s", listenerwire.MaxLegionAgentSessionIDBytes+1), ""} {
		if token, err := client.LegionAgentRole(context.Background(), sessionID); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) || token != "" {
			t.Errorf("a session id the registry holds no entry of, %q: %q, %v; want ErrUnavailable", sessionID, token, err)
		}
	}
	if made := calls.Load() - before; made != 0 {
		t.Errorf("the reads of session ids the registry holds no entry of made %d listener calls, want none", made)
	}
}
