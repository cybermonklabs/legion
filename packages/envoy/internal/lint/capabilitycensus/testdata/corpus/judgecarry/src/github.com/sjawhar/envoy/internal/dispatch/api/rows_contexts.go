package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// refusalKey keys a refusal a context holds, and callerKey the caller's name.
type (
	refusalKey struct{}
	callerKey  struct{}
)

// callerName is a caller's name as a context holds it.
type callerName string

func (s *server) handleContexts(w http.ResponseWriter, r *http.Request) {
	ctx := claimContext(r.Context(), r.Method)
	if err := context.Cause(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx = refusalValueContext(ctx, r.Method)
	if err, refused := ctx.Value(refusalKey{}).(error); refused {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx = callerContext(ctx, r.Method)
	if err := boundedRefusal(ctx, r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeContexts(ctx context.Context, input string) (*ruleAtCall, error) {
	ctx = claimContext(ctx, input)
	ctx = refusalValueContext(ctx, input)
	ctx = callerContext(ctx, input)
	ctx = movedCallerContext(ctx, input)
	if err := boundedRefusal(ctx, input); err != nil {
		return nil, err
	}
	return nil, nil
}

// A context derived with a refusal as its cause.
// corpus: judgecarry/context-cause-dropped
func claimContext(ctx context.Context, state string) context.Context {
	derived, cancel := context.WithCancelCause(ctx)
	if state == "claimed" {
		cancel(errorf(apicode.IssueClaimed, "another session claimed the issue"))
	}
	return derived
}

// A context derived with a refusal as a value.
// corpus: judgecarry/context-value-error
func refusalValueContext(ctx context.Context, state string) context.Context {
	if state == "closed" {
		return context.WithValue(ctx, refusalKey{}, errorf(apicode.IssueClosed, "the issue is closed"))
	}
	return ctx
}

// A context derived with a plain string type as a value.
// corpus: judgecarry/admitted-context-value
func callerContext(ctx context.Context, state string) context.Context {
	return context.WithValue(ctx, callerKey{}, callerName(state))
}

// A context derived with a plain string type as a value, which the tree's census table names with
// a pin of its code from before an edit that moved it.
// corpus: judgecarry/context-code-moved
func movedCallerContext(ctx context.Context, state string) context.Context {
	return context.WithValue(ctx, callerKey{}, callerName(state+"/moved"))
}

// A deferred cancel of context.WithCancel in a function with a named result.
// corpus: judgecarry/admitted-defer-cancel
func boundedRefusal(ctx context.Context, state string) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if state == "unbounded" && ctx.Err() == nil {
		return errorf(apicode.PreconditionFailed, "the write's bound no longer holds")
	}
	return nil
}
