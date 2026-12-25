package envoyload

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
)

const (
	brokerIntrospectPath   = "/v1/oauth/introspect"
	brokerRepositoriesPath = "/v1/project-repositories"
	brokerMaxFormBytes     = 64 << 10
	brokerStandInShutdown  = 5 * time.Second
)

// BrokerStandInConfig is what a stand-in answers: the bearer each caller must present, the
// introspection answer of each token, the tokens revoked, whether the broker is out, and each
// project's repositories. Its JSON form is the command's -config file, which holds no bearer: the
// command reads that from -bearer-file.
type BrokerStandInConfig struct {
	BearerToken  string                             `json:"-"`
	Identities   map[string]oauthwire.Introspection `json:"identities"`
	Outage503    bool                               `json:"outage_503,omitempty"`
	Revoked      map[string]bool                    `json:"revoked,omitempty"`
	ProjectRepos map[string][]string                `json:"project_repositories,omitempty"`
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
