package envoyload

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	brokerIntrospectPath   = "/v1/oauth/introspect"
	brokerRepositoriesPath = "/v1/project-repositories"
	brokerMaxFormBytes     = 64 << 10
)

// BrokerStandInConfig is what a stand-in answers: the bearer each caller must present, the
// introspection answer of each token, the tokens revoked, whether the broker is out, and each
// project's repositories.
type BrokerStandInConfig struct {
	BearerToken  string
	Identities   map[string]oauthwire.Introspection
	Outage503    bool
	Revoked      map[string]bool
	ProjectRepos map[string][]string
}

func (c BrokerStandInConfig) validate() error {
	if c.BearerToken == "" {
		return errors.New("the stand-in has no bearer token for its callers to present")
	}
	for token := range c.Identities {
		if token == "" {
			return errors.New("an identity has an empty token")
		}
	}
	for token := range c.Revoked {
		if token == "" {
			return errors.New("a revoked token is empty")
		}
	}
	for project, repositories := range c.ProjectRepos {
		if project == "" {
			return errors.New("project_repositories names an empty project")
		}
		for _, repository := range repositories {
			if owner, name, ok := strings.Cut(repository, "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
				return fmt.Errorf("project %s's repository %q is no owner/name", project, repository)
			}
		}
	}
	return nil
}

// BrokerStandIn serves a BrokerStandInConfig as the broker's two routes a listener calls, and
// takes changes while it serves: a revocation, an outage and an identity's new answer.
type BrokerStandIn struct {
	mu         sync.Mutex
	bearer     string
	identities map[string]oauthwire.Introspection
	revoked    map[string]bool
	outage     bool
	repos      map[string][]string
}

// NewBrokerStandIn is a stand-in serving cfg, which it copies.
func NewBrokerStandIn(cfg BrokerStandInConfig) (*BrokerStandIn, error) {
	b := &BrokerStandIn{}
	if err := b.Replace(cfg); err != nil {
		return nil, err
	}
	return b, nil
}

// Replace has the stand-in serve cfg from its next request on, the whole of it: a reload of the
// command's config. It keeps what it served when cfg is one validate refuses.
func (b *BrokerStandIn) Replace(cfg BrokerStandInConfig) error {
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("envoyload: the broker stand-in: %w", err)
	}
	identities := make(map[string]oauthwire.Introspection, len(cfg.Identities))
	for token, answer := range cfg.Identities {
		identities[token] = cloneIntrospection(answer)
	}
	repos := make(map[string][]string, len(cfg.ProjectRepos))
	for project, repositories := range cfg.ProjectRepos {
		repos[project] = slices.Clone(repositories)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bearer, b.identities, b.revoked, b.outage, b.repos = cfg.BearerToken, identities, maps.Clone(cfg.Revoked), cfg.Outage503, repos
	if b.revoked == nil {
		b.revoked = map[string]bool{}
	}
	return nil
}

// Revoke has the stand-in answer token {"active":false} from now on, as the broker answers a token
// it revoked. SetIdentity does not undo it: the broker revives no token it revoked.
func (b *BrokerStandIn) Revoke(token string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revoked[token] = true
}

// Revoked says whether the stand-in answers token as revoked.
func (b *BrokerStandIn) Revoked(token string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.revoked[token]
}

// SetOutage starts (on) or ends the broker's outage: while it lasts, every request is answered 503.
func (b *BrokerStandIn) SetOutage(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.outage = on
}

// SetIdentity has the stand-in answer token with answer from now on: a new identity, or a change
// of one, its membership held among them.
func (b *BrokerStandIn) SetIdentity(token string, answer oauthwire.Introspection) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.identities[token] = cloneIntrospection(answer)
}

// Answer is the introspection answer the stand-in gives token now, and false while it is out.
func (b *BrokerStandIn) Answer(token string) (oauthwire.Introspection, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.outage {
		return oauthwire.Introspection{}, false
	}
	answer, ok := b.identities[token]
	if !ok || b.revoked[token] {
		return oauthwire.Introspection{Active: false}, true
	}
	return cloneIntrospection(answer), true
}

// ServeHTTP answers the broker's two routes and refuses every other path 404.
func (b *BrokerStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case brokerIntrospectPath:
		b.introspect(w, r)
	case brokerRepositoriesPath:
		b.repositories(w, r)
	default:
		writeStandInError(w, http.StatusNotFound, "NOT_FOUND", "the broker stand-in serves "+brokerIntrospectPath+" and "+brokerRepositoriesPath+" alone")
	}
}

func (b *BrokerStandIn) introspect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeStandInError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", brokerIntrospectPath+" takes POST")
		return
	}
	if !b.authorized(r) {
		writeStandInError(w, http.StatusUnauthorized, "STANDIN_BEARER_REFUSED", "the caller presented no bearer the broker stand-in takes")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, brokerMaxFormBytes)
	if err := r.ParseForm(); err != nil {
		writeStandInError(w, http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("the form must parse and be at most %d bytes", brokerMaxFormBytes))
		return
	}
	token := r.PostForm.Get("token")
	if token == "" {
		writeStandInError(w, http.StatusBadRequest, "TOKEN_REQUIRED", "token is required")
		return
	}
	answer, up := b.Answer(token)
	if !up {
		writeStandInError(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "introspect token failed: a dependency the broker needs is unavailable")
		return
	}
	writeStandInJSON(w, http.StatusOK, answer)
}

func (b *BrokerStandIn) repositories(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeStandInError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", brokerRepositoriesPath+" takes GET")
		return
	}
	if !b.authorized(r) {
		writeStandInError(w, http.StatusUnauthorized, "STANDIN_BEARER_REFUSED", "the caller presented no bearer the broker stand-in takes")
		return
	}
	project := r.URL.Query().Get("project")
	b.mu.Lock()
	repositories, ok := b.repos[project]
	repositories = slices.Clone(repositories)
	out := b.outage
	b.mu.Unlock()
	if out || !ok {
		writeStandInError(w, http.StatusServiceUnavailable, "REPOSITORIES_UNKNOWN", "the repositories of project "+project+" could not be read")
		return
	}
	if repositories == nil {
		repositories = []string{}
	}
	writeStandInJSON(w, http.StatusOK, struct {
		Project      string   `json:"project"`
		Repositories []string `json:"repositories"`
	}{project, repositories})
}

func (b *BrokerStandIn) authorized(r *http.Request) bool {
	presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	b.mu.Lock()
	bearer := b.bearer
	b.mu.Unlock()
	return ok && subtle.ConstantTimeCompare([]byte(presented), []byte(bearer)) == 1
}

func writeStandInJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeStandInError(w http.ResponseWriter, status int, code, message string) {
	writeStandInJSON(w, status, map[string]string{"code": code, "error": message})
}

func cloneIntrospection(answer oauthwire.Introspection) oauthwire.Introspection {
	answer.Projects = slices.Clone(answer.Projects)
	if answer.CI != nil {
		run := *answer.CI
		answer.CI = &run
	}
	return answer
}

// IdentityAs is template, a live answer the broker gave (a captured fixture), as the answer for
// one identity of a run: the session it names, the thumbprint of the key that identity's proofs
// are signed with (RFC 9449's jkt), and when its token expires. Every other field is the
// template's, so the identity is answered as the broker answered the template's token.
func IdentityAs(template oauthwire.Introspection, session, thumbprint string, expires time.Time) (oauthwire.Introspection, error) {
	if !template.Active {
		return oauthwire.Introspection{}, errors.New("envoyload: an identity is built from a live answer, and the template is not active")
	}
	if session == "" || thumbprint == "" {
		return oauthwire.Introspection{}, errors.New("envoyload: an identity names its session and its key's thumbprint")
	}
	answer := cloneIntrospection(template)
	answer.Session, answer.Thumbprint, answer.ExpiresAt = session, thumbprint, expires.Unix()
	return answer, nil
}
