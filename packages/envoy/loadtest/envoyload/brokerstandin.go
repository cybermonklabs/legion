package envoyload

// brokerstandin.go is `loadgen envoy-broker-standin`: the secrets broker as a run's listeners
// meet it. The listener reads a session's broker token back through the broker's introspection
// (internal/ciphertoken's introspect, POST /v1/oauth/introspect, at ENVOY_AGENT_SECRETS_URL), and
// the edge listener reads each project's repositories (cmd/listener's edge_repositories.go,
// GET /v1/project-repositories?project=<KEY>). The stand-in answers both for the identities a run
// names, in the broker's own answer shape: an introspection answer is oauthwire.Introspection,
// encoded as the broker's route encodes it (internal/cipher/api's writeJSON), and the answers it is
// held to are captured from internal/cipher/ciphertest's rig (testdata/introspection-*.json,
// TestCaptureTheBrokersIntrospectionAnswers).
//
// A token the run does not name, and one the run revoked, is answered {"active":false}, as the
// broker answers a token it never issued, one it revoked and one that expired alike
// (internal/cipher/api's handlers_introspect.go). An outage answers 503, as the broker answers a
// storage it cannot read. A held membership is an identity whose answer holds `held`.
//
// A native run's fanoutproto reads each project's visibility from the stand-in as from Dispatch
// (internal/fanout/store's DispatchVisibility, GET /api/v2/projects/<KEY>/membership), and the
// stand-in answers each project it names public as public.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// brokerIntrospectPath is the broker's introspection route (ciphertoken.IntrospectPath).
	brokerIntrospectPath = "/v1/oauth/introspect"
	// brokerRepositoriesPath is the broker's route an edge listener reads a project's
	// repositories on (cmd/listener's edgeRepositoriesPath).
	brokerRepositoriesPath = "/v1/project-repositories"
	// dispatchMembershipPrefix and dispatchMembershipSuffix bound Dispatch's membership route of a
	// project, which fanoutproto's visibility reader asks (internal/fanout/store's membershipPath).
	dispatchMembershipPrefix = "/api/v2/projects/"
	dispatchMembershipSuffix = "/membership"
	// brokerMaxFormBytes caps an introspection's form, as the broker caps an OAuth form.
	brokerMaxFormBytes = 64 << 10
	// brokerStandInShutdown is how long the command waits for requests in flight at its end.
	brokerStandInShutdown = 5 * time.Second
)

// BrokerStandInConfig is what a stand-in answers: the bearer each caller must present, the
// introspection answer of each token, the tokens revoked, whether the broker is out, and each
// project's repositories. Its JSON form is the command's -config file, which holds no bearer: the
// command reads that from -bearer-file.
type BrokerStandInConfig struct {
	// BearerToken is the account token each caller presents (Authorization: Bearer), as the
	// listener presents its own account's token (ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE).
	BearerToken string `json:"-"`
	// Identities is the answer of each token a run names, by token.
	Identities map[string]oauthwire.Introspection `json:"identities"`
	// Outage503 answers every request 503, as the broker answers one it cannot serve.
	Outage503 bool `json:"outage_503,omitempty"`
	// Revoked are the tokens answered {"active":false} whatever Identities says.
	Revoked map[string]bool `json:"revoked,omitempty"`
	// ProjectRepos are the repositories, each owner/name, of each project an edge serves.
	ProjectRepos map[string][]string `json:"project_repositories,omitempty"`
	// PublicProjects are the projects Dispatch's membership route answers as public.
	PublicProjects []string `json:"public_projects,omitempty"`
}

// validate refuses a config no stand-in can serve: no bearer, an empty token, and a repository
// that is not owner/name, which the edge itself refuses.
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
	public     map[string]bool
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
	b.public = map[string]bool{}
	for _, project := range cfg.PublicProjects {
		b.public[project] = true
	}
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

// ServeHTTP answers the broker's two routes and Dispatch's membership route, and refuses every
// other path 404.
func (b *BrokerStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch path := r.URL.Path; {
	case path == brokerIntrospectPath:
		b.introspect(w, r)
	case path == brokerRepositoriesPath:
		b.repositories(w, r)
	case strings.HasPrefix(path, dispatchMembershipPrefix) && strings.HasSuffix(path, dispatchMembershipSuffix):
		b.membership(w, r, strings.TrimSuffix(strings.TrimPrefix(path, dispatchMembershipPrefix), dispatchMembershipSuffix))
	default:
		writeStandInError(w, http.StatusNotFound, "NOT_FOUND", "the broker stand-in serves "+brokerIntrospectPath+", "+brokerRepositoriesPath+" and "+dispatchMembershipPrefix+"<KEY>"+dispatchMembershipSuffix+" alone")
	}
}

// membership is Dispatch's GET /api/v2/projects/<KEY>/membership asked with no person, under the
// caller's bearer: {"project","visibility","visibility_revision"} for a project the stand-in names
// public, and Dispatch's 404 for any other. A project's visibility never changes here, so every
// answer names revision 1. An outage answers 503.
func (b *BrokerStandIn) membership(w http.ResponseWriter, r *http.Request, project string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeStandInError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", dispatchMembershipPrefix+"<KEY>"+dispatchMembershipSuffix+" takes GET")
		return
	}
	if !b.authorized(r) {
		writeStandInError(w, http.StatusUnauthorized, "STANDIN_BEARER_REFUSED", "the caller presented no bearer the broker stand-in takes")
		return
	}
	b.mu.Lock()
	public, out := b.public[project], b.outage
	b.mu.Unlock()
	switch {
	case out:
		writeStandInError(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the project record of "+project+" could not be read")
	case !public:
		writeStandInError(w, http.StatusNotFound, "PROJECT_NOT_FOUND", "project "+project+" not found")
	default:
		writeStandInJSON(w, http.StatusOK, struct {
			Project            string `json:"project"`
			Visibility         string `json:"visibility"`
			VisibilityRevision uint64 `json:"visibility_revision"`
		}{project, string(native.ProjectVisibilityPublic), 1})
	}
}

// introspect is POST /v1/oauth/introspect: a form whose token parameter names the token, under
// the caller's bearer, answered with the token's identity as the broker's route answers it, or
// {"active":false}. The broker's own refusals of a form it cannot read are its words; a bearer it
// does not take is a 401 of the stand-in's own, which the listener reads as it reads every status
// but 200: the broker unreachable, never a refusal of the token.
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

// repositories is GET /v1/project-repositories?project=<KEY>: the project's repositories, as
// {"project","repositories"}, under the caller's bearer. A project the stand-in names no list for,
// and every project during an outage, is 503 REPOSITORIES_UNKNOWN, the broker's answer when it
// cannot read the list.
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

// authorized reports whether r presents the stand-in's bearer.
func (b *BrokerStandIn) authorized(r *http.Request) bool {
	presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	b.mu.Lock()
	bearer := b.bearer
	b.mu.Unlock()
	return ok && subtle.ConstantTimeCompare([]byte(presented), []byte(bearer)) == 1
}

// writeStandInJSON writes v as the broker's routes write an answer: JSON from json.Encoder, which
// ends it with a newline.
func writeStandInJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeStandInError writes a refusal as the broker writes one: {"code","error"}.
func writeStandInError(w http.ResponseWriter, status int, code, message string) {
	writeStandInJSON(w, status, map[string]string{"code": code, "error": message})
}

// cloneIntrospection is answer with lists of its own.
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

// readBrokerStandInConfig reads the command's config file, refusing a field it does not know,
// and its bearer file, whose token it trims.
func readBrokerStandInConfig(configPath, bearerPath string) (BrokerStandInConfig, error) {
	f, err := os.Open(configPath)
	if err != nil {
		return BrokerStandInConfig{}, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var cfg BrokerStandInConfig
	if err := dec.Decode(&cfg); err != nil {
		return BrokerStandInConfig{}, fmt.Errorf("read %s: %w", configPath, err)
	}
	bearer, err := os.ReadFile(bearerPath)
	if err != nil {
		return BrokerStandInConfig{}, err
	}
	cfg.BearerToken = strings.TrimSpace(string(bearer))
	return cfg, nil
}

// RunBrokerStandInCommand is `loadgen envoy-broker-standin`: it serves the -config file's
// identities on -addr, under the bearer -bearer-file holds, and prints the URL it serves on (and
// writes it to -addr-file, where named). SIGHUP reads both files again and serves them whole, so a
// run revokes a token, starts or ends an outage or holds a membership by rewriting the config;
// a config it cannot read keeps what it served. SIGTERM or an interrupt ends it.
func RunBrokerStandInCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-broker-standin", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:0", "the address to serve on")
	configPath := fs.String("config", "", "the identities, revoked tokens, outage and project repositories, as JSON")
	bearerPath := fs.String("bearer-file", "", "the file holding the bearer every caller presents: the listener's account token")
	addrFile := fs.String("addr-file", "", "a file to write the URL served on to, once it serves")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *configPath == "" || *bearerPath == "" || fs.NArg() > 0 {
		return errors.New("envoy-broker-standin: usage: -config <identities.json> -bearer-file <file> [-addr 127.0.0.1:0] [-addr-file <file>]")
	}
	cfg, err := readBrokerStandInConfig(*configPath, *bearerPath)
	if err != nil {
		return fmt.Errorf("envoy-broker-standin: %w", err)
	}
	standIn, err := NewBrokerStandIn(cfg)
	if err != nil {
		return fmt.Errorf("envoy-broker-standin: %w", err)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("envoy-broker-standin: %w", err)
	}
	served := "http://" + ln.Addr().String()
	if *addrFile != "" {
		if err := writeAuthFile(*addrFile, []byte(served+"\n")); err != nil {
			_ = ln.Close()
			return fmt.Errorf("envoy-broker-standin: %w", err)
		}
	}
	fmt.Println(served)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	srv := &http.Server{Handler: standIn, ReadHeaderTimeout: 10 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	for {
		select {
		case <-hup:
			next, err := readBrokerStandInConfig(*configPath, *bearerPath)
			if err == nil {
				err = standIn.Replace(next)
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "envoy-broker-standin: the reload kept the answers it served: %v\n", err)
				continue
			}
			fmt.Fprintf(os.Stderr, "envoy-broker-standin: reloaded %s: %d identities, %d revoked, outage %t\n", *configPath, len(next.Identities), len(next.Revoked), next.Outage503)
		case err := <-serveErr:
			return fmt.Errorf("envoy-broker-standin: %w", err)
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), brokerStandInShutdown)
			defer cancel()
			return srv.Shutdown(shutdown)
		}
	}
}
