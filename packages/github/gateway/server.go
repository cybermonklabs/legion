// Package gateway is the GitHub gateway's read path.
package gateway

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/budget"
	"github.com/sjawhar/legion/github/gateway/immutable"
	"github.com/sjawhar/legion/github/gateway/rules"
	"github.com/sjawhar/legion/github/gateway/tokens"
	"github.com/sjawhar/legion/github/gateway/validators"
)

// Delegator is a workload that may state a delegation.
type Delegator struct{ Issuer, Namespace, ServiceAccount string }

// Config is what a Server runs on.
type Config struct {
	Tokens     *tokens.Tokens
	Validators *validators.Store
	Immutable  *immutable.Store
	Budget     *budget.Budget
	Verifiers  callerid.Verifiers
	Delegators []Delegator
	AppSource  string
	APIURL     string
	Transport  http.RoundTripper
	Pool       *pgxpool.Pool
	Log        *slog.Logger
}

// Read is one read a Source is asked for.
type Read struct {
	Caller       rules.Caller
	Route        rules.Route
	Installation int64
	Account      string
	Path         string
	Query        string
	Accept       string
	APIVersion   string
}

// Answer is a Source's answer.
type Answer struct {
	Status   int
	Header   http.Header
	Body     []byte
	Accepted string
}

// Source is a place a read may be answered from before GitHub.
type Source interface {
	Name() gatewaywire.Source
	Answer(ctx context.Context, r *Read) (Answer, bool, error)
}

// Server is the gateway.
type Server struct{}

// New makes a Server.
func New(cfg Config, extra ...Source) (*Server, error) { return &Server{}, nil }

// Handler serves the gateway's API.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not implemented", http.StatusNotImplemented)
	})
}

// Close stops the Server's background work.
func (s *Server) Close() {}
