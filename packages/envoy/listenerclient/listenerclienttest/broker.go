package listenerclienttest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
)

// Broker is a fake broker: it serves the token exchange that cipherclient makes and records the
// session each trade names.
type Broker struct {
	Token      string
	lookup     map[string]string
	mu         sync.Mutex
	sessions   []string
	userAgents []string
	refused    bool
	sessioned  bool
}

// NewBroker starts a broker and writes a synthetic projected machine token.
func NewBroker(t testing.TB) *Broker {
	t.Helper()
	path := filepath.Join(t.TempDir(), "projected-token")
	if err := os.WriteFile(path, []byte("fixture.projected.token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b := &Broker{Token: "example-envoy-listener-access-token"}
	s := httptest.NewServer(http.HandlerFunc(b.handle))
	t.Cleanup(s.Close)
	b.lookup = map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: path,
		cipherclient.BrokerURLVar:        s.URL,
	}
	return b
}

// Lookup supplies client configuration to elect this broker.
func (b *Broker) Lookup(key string) string { return b.lookup[key] }

// Sessions returns every session name the broker saw, including an empty one.
func (b *Broker) Sessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.sessions)
}

// UserAgents returns the User-Agent of every trade the broker saw.
func (b *Broker) UserAgents() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.userAgents)
}

// Refuse sets whether new token exchanges are refused.
func (b *Broker) Refuse(refused bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refused = refused
}

// RequireSession sets whether a token exchange that names no session is refused, as the real
// exchange refuses it with exchange.ErrSessionRequired for an entry that fixes no session.
func (b *Broker) RequireSession(required bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sessioned = required
}

func (b *Broker) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != cipherclient.TokenPath {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	b.mu.Lock()
	b.sessions = append(b.sessions, r.PostForm.Get("session"))
	b.userAgents = append(b.userAgents, r.Header.Get("User-Agent"))
	refused := b.refused
	unnamed := b.sessioned && r.PostForm.Get("session") == ""
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if unnamed {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "exchange: the request names no session and the entry fixes none"})
		return
	}
	if refused || r.PostForm.Get("grant_type") != cipherclient.GrantTypeTokenExchange || r.PostForm.Get("subject_token") != "fixture.projected.token" || r.Header.Get("DPoP") == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "fixture refused the exchange"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": b.Token, "token_type": "DPoP", "expires_in": 3600})
}
