package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantcommit"
)

// handleInertInstalls chains, on its own request's context, a step that refuses after one that
// refuses nothing, so the refusal reaches the commit only through the chain plantcommit stores.
func (s *server) handleInertInstalls(w http.ResponseWriter, r *http.Request) {
	ctx := plantcommit.WithStep(r.Context(), func(context.Context) error { return nil })
	ctx = plantcommit.WithStep(ctx, refuseInstalledStep)
	parkSteps(ctx)
	if err := plantcommit.Begin(ctx).Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

// handleInertPlain commits under its request's own context, on which its path installs no step.
func (s *server) handleInertPlain(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := plantcommit.Begin(ctx).Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

// handleInertAudited stores an audit the census cannot follow, which the scoping of its key must
// not hide.
func (s *server) handleInertAudited(w http.ResponseWriter, r *http.Request) {
	ctx := plantcommit.WithAudit(r.Context(), anyAudit.(plantcommit.Step))
	if err := plantcommit.Audit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

func refuseInstalledStep(context.Context) error {
	return errorf(apicode.IssueClosed, "the issue closed before the write committed")
}

func (s *server) judgeInertInstalls(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) judgeInertPlain(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) judgeInertAudited(input string) (*ruleAtCall, error) { return nil, nil }

var anyAudit any = plantcommit.Step(func(context.Context) error { return nil })

var parked struct{ ctx context.Context }

// parkSteps keeps a context its step is stored on past the request that makes it.
func parkSteps(ctx context.Context) {
	parked.ctx = plantcommit.WithStep(ctx, func(context.Context) error { return nil })
}

// startCommits stores a step on a context no route's request path makes.
func (s *server) startCommits(base context.Context) context.Context {
	return plantcommit.WithStep(base, func(context.Context) error { return nil })
}
