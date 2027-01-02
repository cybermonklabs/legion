// Package legionregistry serves the routes by which a Legion daemon records its agents and its
// projects, over the registry's bucket.
package legionregistry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/pace"
)

// Registry is the bucket of Legion agents, or the reason that it is not open.
type Registry struct {
	logger             *logging.Logger
	openBucket         func(context.Context, *nats.Conn) (*legionagents.Store, error)
	conn               atomic.Pointer[nats.Conn]
	state              atomic.Pointer[legionAgentState]
	failing            string
	missing            pace.Repeat
	reconnected        chan struct{}
	firstWait, maxWait time.Duration
	stop               context.CancelFunc
	retried            chan struct{}
}

type legionAgentState struct {
	store       *legionagents.Store
	unavailable string
}

const (
	legionAgentRetryFirstWait = time.Second
	legionAgentRetryMaxWait   = time.Minute
)

// Open tries once to open the bucket on conn. Where that fails it still returns, the routes answer 503
// with the reason, and it tries again in the background, each time on the newest connection.
func Open(conn *nats.Conn, logger *logging.Logger, opts ...legionagents.Option) *Registry {
	return startLegionAgentRegistry(conn, logger, func(ctx context.Context, conn *nats.Conn) (*legionagents.Store, error) {
		return legionagents.Open(ctx, conn, opts...)
	}, legionAgentRetryFirstWait, legionAgentRetryMaxWait)
}

func startLegionAgentRegistry(conn *nats.Conn, logger *logging.Logger, openBucket func(context.Context, *nats.Conn) (*legionagents.Store, error), firstWait, maxWait time.Duration) *Registry {
	ctx, stop := context.WithCancel(context.Background())
	r := &Registry{
		logger:      logger,
		openBucket:  openBucket,
		reconnected: make(chan struct{}, 1),
		firstWait:   firstWait,
		maxWait:     maxWait,
		stop:        stop,
		retried:     make(chan struct{}),
	}
	r.conn.Store(conn)
	if r.open(ctx, firstWait) {
		stop()
		close(r.retried)
		return r
	}
	go r.retry(ctx)
	return r
}

func (r *Registry) open(ctx context.Context, next time.Duration) bool {
	conn := r.conn.Load()
	store, err := r.openBucket(ctx, conn)
	if err != nil {
		reason := fmt.Sprintf("envoy: the legion agent registry is unavailable: could not open the %s bucket (a missing grant is the usual cause): %v", bus.LegionAgentBucket, err)
		r.state.Store(&legionAgentState{unavailable: reason})
		repeat := false
		if bus.BucketMissing(err) {
			repeat = r.missing.Due(time.Now(), next)
		} else {
			r.missing.End()
		}
		if r.failing != "open" || repeat {
			r.failing = "open"
			r.logger.Error("legion agent registry unavailable: could not open the "+bus.LegionAgentBucket+" bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background",
				slog.String("bucket", bus.LegionAgentBucket), slog.String("error", err.Error()))
		}
		return false
	}
	r.missing.End()
	r.state.Store(&legionAgentState{store: store})
	if latest := r.conn.Load(); latest != conn {
		if err := store.Reopen(context.Background(), latest); err != nil {
			reason := fmt.Sprintf("envoy: the legion agent registry is unavailable: it opened the %s bucket, then could not move it to the new NATS connection: %v", bus.LegionAgentBucket, err)
			r.state.Store(&legionAgentState{unavailable: reason})
			if r.failing != "move" {
				r.failing = "move"
				r.logger.Error("legion agent registry did not move to the new NATS connection, so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background",
					slog.String("bucket", bus.LegionAgentBucket), slog.String("error", err.Error()))
			}
			return false
		}
	}
	r.logger.Info("legion agent registry opened", slog.String("bucket", bus.LegionAgentBucket))
	return true
}

func (r *Registry) retry(ctx context.Context) {
	defer close(r.retried)
	wait := r.firstWait
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.reconnected:
			wait = r.firstWait
		case <-timer.C:
			wait = min(wait*2, r.maxWait)
		}
		if r.open(ctx, wait) {
			return
		}
		timer.Reset(wait)
	}
}

// Close stops the tries to open the bucket. It waits for none that is under way, and a store that is
// open still serves.
func (r *Registry) Close(context.Context) {
	if r.stop == nil {
		return
	}
	r.stop()
}

// Reconnect moves an open store to conn. Where the bucket is not open, it starts the next try at once.
func (r *Registry) Reconnect(ctx context.Context, conn *nats.Conn) error {
	r.conn.Store(conn)
	if store := r.state.Load().store; store != nil {
		return store.Reopen(ctx, conn)
	}
	select {
	case r.reconnected <- struct{}{}:
	default:
	}
	return nil
}

func (r *Registry) serving(w http.ResponseWriter) (*legionagents.Store, bool) {
	state := r.state.Load()
	if state.store == nil {
		answer.Outage(w, listenerwire.CodeLegionRegistryUnavailable, state.unavailable)
		return nil, false
	}
	return state.store, true
}

type legionAgentBatchFailure struct {
	Code    string `json:"code,omitempty"`
	Error   string `json:"error"`
	Written int    `json:"written"`
}

func legionAgentErrorStatus(err error) int {
	var conflict *legionagents.ConflictError
	switch {
	case errors.As(err, &conflict):
		return http.StatusConflict
	case errors.Is(err, legionagents.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, legionagents.ErrTooMany), errors.Is(err, bus.ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, bus.ErrRefused):
		return http.StatusBadRequest
	case errors.Is(err, legionagents.ErrMalformedRecord):
		return listenerwire.FaultStatus
	default:
		return http.StatusServiceUnavailable
	}
}

func writeLegionAgentError(w http.ResponseWriter, err error) {
	status := legionAgentErrorStatus(err)
	message := err.Error()
	code := ""
	switch {
	case errors.Is(err, legionagents.ErrMalformedRecord):
		message = "envoy: the legion agent registry holds a record it cannot decode: " + message
		code = listenerwire.CodeMalformedRecord
	case status == http.StatusServiceUnavailable:
		w.Header().Set("Retry-After", "1")
		message = "envoy: the legion agent registry did not answer: " + message
		code = listenerwire.CodeBusUnanswered
		if bus.IsCASConflict(err) {
			code = listenerwire.CodeStoreConflict
		}
	}
	var partial *legionagents.PartialWriteError
	if errors.As(err, &partial) {
		answer.JSON(w, status, legionAgentBatchFailure{Code: code, Error: message, Written: partial.Written})
		return
	}
	answer.JSON(w, status, listenerwire.APIError{Code: code, Error: message})
}

type legionAgentRoutes struct {
	registry *Registry
	policy   callers.LegionKeyPolicy
	logger   *logging.Logger
}

// Register adds the registry's write routes to v1. logger takes the lines of policy.
func (r *Registry) Register(v1 answer.Routes, policy callers.LegionKeyPolicy, logger *logging.Logger) {
	routes := legionAgentRoutes{registry: r, policy: policy, logger: logger}
	v1.HandleFunc("PUT /v1/legion/agents", routes.agents)
	v1.HandleFunc("PUT /v1/legion/agents/sessions/", routes.session)
	v1.HandleFunc("PUT /v1/legion/projects/", routes.project)
}

func (a legionAgentRoutes) refuseWrite(w http.ResponseWriter, r *http.Request) (project string, refused bool) {
	refusal, project := callers.RegistryWriteRule(r, a.policy, a.logger)
	if refusal != "" {
		answer.Error(w, http.StatusForbidden, refusal)
		return "", true
	}
	return project, false
}

func refuseOtherProject(w http.ResponseWriter, project, written string) bool {
	if project == "" || written == project {
		return false
	}
	answer.Error(w, http.StatusForbidden, fmt.Sprintf("this access token is the Legion daemon of project %s, and may not write the Legion agent registry of project %s", project, written))
	return true
}

func refuseOtherProjectIssue(w http.ResponseWriter, project, issue string) bool {
	cut := strings.LastIndexByte(issue, '-')
	if project == "" || cut < 1 || legionclaim.ProjectToken(issue[:cut]) == project {
		return false
	}
	answer.Error(w, http.StatusBadRequest, fmt.Sprintf("this access token is the Legion daemon of project %s, and may not write the Legion agent registry entry of issue %s", project, issue), "issue")
	return true
}

func (a legionAgentRoutes) session(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimPrefix(r.URL.Path, "/v1/legion/agents/sessions/")
	if sessionID == "" {
		answer.Error(w, http.StatusBadRequest, "session_id is required", "session_id")
		return
	}
	project, refused := a.refuseWrite(w, r)
	if refused {
		return
	}
	if err := legionagents.ValidateSessionID(sessionID); err != nil {
		writeLegionAgentError(w, err)
		return
	}
	var entry legionagents.Entry
	if !answer.Body(w, r, &entry) {
		return
	}
	if entry.SessionID != sessionID {
		answer.Error(w, http.StatusBadRequest, fmt.Sprintf("session_id %q is not the path's %q", entry.SessionID, sessionID), "session_id")
		return
	}
	if refuseOtherProject(w, project, entry.LegionProject) || refuseOtherProjectIssue(w, project, entry.Issue) {
		return
	}
	registry, ok := a.registry.serving(w)
	if !ok {
		return
	}
	stored, err := registry.Put(r.Context(), entry)
	if err != nil {
		writeLegionAgentError(w, err)
		return
	}
	answer.JSON(w, http.StatusOK, stored)
}

func (a legionAgentRoutes) agents(w http.ResponseWriter, r *http.Request) {
	project, refused := a.refuseWrite(w, r)
	if refused {
		return
	}
	var body listenerwire.LegionAgentBatch
	if !answer.Body(w, r, &body) {
		return
	}
	if body.Entries == nil {
		answer.Error(w, http.StatusBadRequest, "entries is required", "entries")
		return
	}
	for _, entry := range body.Entries {
		if refuseOtherProject(w, project, entry.LegionProject) || refuseOtherProjectIssue(w, project, entry.Issue) {
			return
		}
	}
	registry, ok := a.registry.serving(w)
	if !ok {
		return
	}
	stored, err := registry.PutAll(r.Context(), body.Entries)
	if err != nil {
		writeLegionAgentError(w, err)
		return
	}
	answer.JSON(w, http.StatusOK, listenerwire.LegionAgentBatch{Entries: stored})
}

func (a legionAgentRoutes) project(w http.ResponseWriter, r *http.Request) {
	writable, refused := a.refuseWrite(w, r)
	if refused {
		return
	}
	project := strings.TrimPrefix(r.URL.Path, "/v1/legion/projects/")
	if project == "" {
		answer.Error(w, http.StatusBadRequest, "legion_project is required", "legion_project")
		return
	}
	if refuseOtherProject(w, writable, project) {
		return
	}
	if err := legionagents.ValidateProject(project); err != nil {
		writeLegionAgentError(w, err)
		return
	}
	var body listenerwire.LegionProjectRequest
	if !answer.Body(w, r, &body) {
		return
	}
	if body.Answering == nil {
		answer.Error(w, http.StatusBadRequest, "answering is required", "answering")
		return
	}
	registry, ok := a.registry.serving(w)
	if !ok {
		return
	}
	stored, err := registry.PutProject(r.Context(), project, legionagents.Project{Answering: *body.Answering, UpdatedAt: body.UpdatedAt})
	if err != nil {
		writeLegionAgentError(w, err)
		return
	}
	answer.JSON(w, http.StatusOK, stored)
}
