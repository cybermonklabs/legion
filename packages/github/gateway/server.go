// Package gateway answers the GitHub API reads the secrets broker's airlock forwards for agents'
// grants: it authorizes each against the grant the airlock states, answers it from what it keeps
// where it may, and otherwise asks GitHub on one token per installation of its App, so that every
// grant's reads share GitHub's validators.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/budget"
	"github.com/sjawhar/legion/github/gateway/immutable"
	"github.com/sjawhar/legion/github/gateway/rules"
	"github.com/sjawhar/legion/github/gateway/tokens"
	"github.com/sjawhar/legion/github/gateway/validators"
)

// Delegator is a workload that may state a delegation: a projected service-account token's
// verified issuer, namespace and ServiceAccount.
type Delegator struct{ Issuer, Namespace, ServiceAccount string }

// Config is what a Server runs on. Pool may be nil, and the Server then runs degraded; every other
// field but Transport and Log is required.
type Config struct {
	Tokens     *tokens.Tokens
	Validators *validators.Store
	Immutable  *immutable.Store
	Budget     *budget.Budget
	Verifiers  callerid.Verifiers
	Delegators []Delegator
	// AppSource is the broker's stored github-app secret of this gateway's App: a delegation cut
	// from another is refused.
	AppSource string
	// APIURL is GitHub's REST API, https://api.github.com.
	APIURL string
	// Transport sends each request to GitHub; nil is http.DefaultTransport. The Server sends one
	// round trip per request, so it follows no redirect.
	Transport http.RoundTripper
	// Pool is the gateway's database, read for repository names and probed for the degraded header.
	Pool *pgxpool.Pool
	Log  *slog.Logger
}

// Read is one read a Source is asked for, as the gateway has authorized it.
type Read struct {
	Caller       rules.Caller
	Route        rules.Route
	Installation int64
	Account      string // the installation's lowercase login
	Path         string // the escaped path as received
	Query        string // canonical: keys sorted, values in their order
	Accept       string // rules.CanonicalAccept
	APIVersion   string // rules.CanonicalAPIVersion
}

// Answer is a Source's answer to a Read.
type Answer struct {
	Status   int
	Header   http.Header // no hop-by-hop, X-RateLimit- or Legion- header
	Body     []byte
	Accepted string // the X-Accepted-GitHub-Permissions it was made under; "" where none is known
}

// Source is a place a read is answered from before the gateway's own: New's extra sources run in
// their order, ahead of the immutable answers, the validators and GitHub.
type Source interface {
	Name() gatewaywire.Source
	// Answer reports false when it holds no answer; an error is logged and read as false.
	Answer(ctx context.Context, r *Read) (Answer, bool, error)
}

// Server is the gateway. Handler serves its API; Close stops its background work.
type Server struct {
	cfg       Config
	extra     []Source
	api       string
	transport http.RoundTripper
	log       *slog.Logger
	merge     merger
	names     repositoryNames

	// The database's state as the last probe found it, which the degraded header reports: a read
	// served from memory touches no database, so only a probe can see the database gone.
	probedAt atomic.Int64
	down     atomic.Bool
	probes   sync.WaitGroup
	closed   atomic.Bool
}

// A probe of the database runs at most once a probeEvery, on a request's arrival, and gives up
// after probeBound.
const (
	probeEvery = time.Second
	probeBound = 2 * time.Second
)

// New checks cfg and makes a Server whose reads ask extra, in order, before its own sources.
func New(cfg Config, extra ...Source) (*Server, error) {
	for _, missing := range []struct {
		field string
		unset bool
	}{
		{"Tokens", cfg.Tokens == nil},
		{"Validators", cfg.Validators == nil},
		{"Immutable", cfg.Immutable == nil},
		{"Budget", cfg.Budget == nil},
		{"Verifiers", len(cfg.Verifiers) == 0},
		{"Delegators", len(cfg.Delegators) == 0},
		{"AppSource", cfg.AppSource == ""},
	} {
		if missing.unset {
			return nil, fmt.Errorf("gateway: Config.%s is required", missing.field)
		}
	}
	api, err := url.Parse(cfg.APIURL)
	if err != nil || (api.Scheme != "https" && api.Scheme != "http") || api.Host == "" || api.RawQuery != "" || api.Fragment != "" {
		return nil, errors.New("gateway: Config.APIURL is not an http or https URL of a host")
	}
	s := &Server{
		cfg:       cfg,
		extra:     extra,
		api:       strings.TrimSuffix(api.String(), "/"),
		transport: cfg.Transport,
		log:       cfg.Log,
	}
	if s.transport == nil {
		s.transport = http.DefaultTransport
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if cfg.Pool == nil {
		s.down.Store(true)
		cfg.Budget.Degraded("database", true)
	}
	return s, nil
}

// Handler serves the gateway's API: GitHub's REST paths, delegated.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serve) }

// Close stops new probes of the database and waits for the one running.
func (s *Server) Close() {
	s.closed.Store(true)
	s.probes.Wait()
}

// databaseDown reports the database's state as the last probe found it, and starts the next probe
// when the last is a probeEvery old.
func (s *Server) databaseDown() bool {
	if s.cfg.Pool == nil {
		return true
	}
	now := time.Now().UnixNano()
	last := s.probedAt.Load()
	if now-last >= int64(probeEvery) && !s.closed.Load() && s.probedAt.CompareAndSwap(last, now) {
		s.probes.Add(1)
		go s.probe()
	}
	return s.down.Load()
}

func (s *Server) probe() {
	defer s.probes.Done()
	ctx, cancel := context.WithTimeout(context.Background(), probeBound)
	defer cancel()
	err := s.cfg.Pool.Ping(ctx)
	if was := s.down.Swap(err != nil); was != (err != nil) {
		s.cfg.Budget.Degraded("database", err != nil)
		if err != nil {
			s.log.Warn("github gateway: the database is unreachable; serving from memory", "err", err)
		} else {
			s.log.Info("github gateway: the database is reachable again")
		}
	}
}
