package onesource

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dpopproof"
)

// Tokens stands in for the secrets broker of a server that the program starts for itself. It gives out tokens that
// name a session, answers the server's question about them, and signs the proof that goes with each request.
type Tokens struct {
	person string
	key    *ecdsa.PrivateKey
	print  string
	bearer string
	file   string
	server *http.Server
	base   string

	mu   sync.Mutex
	says map[string]map[string]any
}

const (
	tokenStands = 24 * time.Hour
	askAgain    = 8
	ofDaemon    = "legion-daemon:"
)

// OpenTokens starts the stand-in. What it gives out acts for this person, and dir gets the file with the word by
// which it knows the server.
func OpenTokens(ctx context.Context, dir, person string) (*Tokens, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, Fail("the key of the sessions", err)
	}
	public := jose.JSONWebKey{Key: &key.PublicKey}
	print, err := public.Thumbprint(crypto.SHA256)
	if err != nil {
		return nil, Fail("the key of the sessions", err)
	}
	t := &Tokens{person: person, key: key, print: base64.RawURLEncoding.EncodeToString(print), bearer: uuid.NewString(), file: filepath.Join(dir, "session-tokens"), says: map[string]map[string]any{}}
	if err := os.WriteFile(t.file, []byte(t.bearer), 0o600); err != nil {
		return nil, Fail("the file for the stand-in of the secrets broker", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, Fail("the stand-in of the secrets broker", err)
	}
	t.base = "http://" + listener.Addr().String()
	t.server = &http.Server{Handler: t, ReadHeaderTimeout: requestWithin}
	go func() { _ = t.server.Serve(listener) }()
	return t, nil
}

// Close ends the stand-in.
func (t *Tokens) Close() { _ = t.server.Close() }

// Settings are those by which a server asks this stand-in.
func (t *Tokens) Settings() []string {
	return []string{"DISPATCH_AGENT_SECRETS_URL=" + t.base, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + t.file}
}

// Session gives the token of this session.
func (t *Tokens) Session(id string) string {
	return t.give(id, map[string]any{"session": id, "project_scope": "person", "scope": "person"})
}

// Daemon gives the token of the daemon that runs the agents of this project.
func (t *Tokens) Daemon(project string) string {
	return t.give(ofDaemon+project, map[string]any{"session": ofDaemon + project, "project_scope": "named", "projects": []string{project}, "scope": "legion-status"})
}

func (t *Tokens) give(name string, says map[string]any) string {
	token := "measures." + base64.RawURLEncoding.EncodeToString([]byte(name))
	says["active"], says["person"], says["client_id"] = true, t.person, "dispatch-token-exchange"
	says["jkt"], says["valid_for"], says["exp"] = t.print, askAgain, time.Now().Add(tokenStands).Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.says[token] = says
	return token
}

func (t *Tokens) sign(request *http.Request, token string) error {
	address, _, _ := strings.Cut(request.URL.String(), "?")
	proof, err := dpopproof.Sign(t.key, request.Method, address, "", dpopproof.TokenHash(token))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "DPoP "+token)
	request.Header.Set("DPoP", proof)
	return nil
}

func (t *Tokens) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer "+t.bearer {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED"}`))
		return
	}
	var says any = map[string][]string{"pending": {}, "grants": {}, "credentials": {}, "signins": {}}
	if r.URL.Path == "/v1/oauth/introspect" {
		token := r.PostFormValue("token")
		t.mu.Lock()
		known, given := t.says[token]
		t.mu.Unlock()
		if says = known; !given {
			says = map[string]bool{"active": false}
		}
	}
	_ = json.NewEncoder(w).Encode(says)
}
