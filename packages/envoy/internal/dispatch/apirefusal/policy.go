package apirefusal

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Scope is where a refusal is written from, which decides the set of codes a route's policy holds
// it to.
type Scope uint8

const (
	// ScopeLayer is a write by a layer outside the route's handler: a gate, the decoder, the keyed
	// layer or the drain. It is the scope of a request that carries no handler mark.
	ScopeLayer Scope = iota
	// ScopeHandler is a write made inside the route's own handler call, by the handler or any
	// helper it calls (WithHandlerScope).
	ScopeHandler
)

// String is the scope's name, as a violation and the log line of one name it.
func (s Scope) String() string {
	if s == ScopeHandler {
		return "handler"
	}
	return "layer"
}

// Violation is a refusal the writer wrote, or would not send, that its route's policy does not
// allow: the route, the scope the write was made in, the code and the reason in words.
type Violation struct {
	Route  string
	Scope  Scope
	Code   apicode.Code
	Detail string
}

// RoutePolicy is the set of codes a route's refusals may carry, by scope. A route that mounts
// one puts it on its requests' context (WithRoutePolicy), and the writer checks each code it
// writes for such a request against the set of the scope the write is made in. Membership is by
// the typed code, not its wire name, since two codes may share a name.
//
// A write of a code outside its scope's set is a violation: the writer still answers it
// unchanged, and reports it. Where Report is set it is the report, and the writer logs nothing;
// where it is nil the writer logs one ERROR line that names the route, the scope and the code.
// Beside the route's report, the writer hands the violation to the receiver of the request it
// belongs to, where its context carries one (WithViolationReport).
type RoutePolicy struct {
	// Route names the route in a violation and in the log line.
	Route string
	// HandlerCodes is the set a write made inside the route's handler is held to.
	HandlerCodes map[apicode.Code]bool
	// LayerCodes is the set a write made by a layer is held to, where CheckLayer is true.
	LayerCodes map[apicode.Code]bool
	// CheckLayer is whether a write made by a layer is checked at all; a route whose layers
	// answer codes no set names leaves it false.
	CheckLayer bool
	// Report receives each violation of the route.
	Report func(Violation)
}

// policyKey, handlerScopeKey and violationReportKey are the request-context keys of the route's
// policy, of the mark of the handler's scope, whose value is the slot that records a missing
// store, and of the request's own receiver of violations.
type (
	policyKey          struct{}
	handlerScopeKey    struct{}
	violationReportKey struct{}
)

// WithRoutePolicy is ctx with policy as the policy of the request it belongs to. A nil policy
// holds a request to none.
func WithRoutePolicy(ctx context.Context, policy *RoutePolicy) context.Context {
	return context.WithValue(ctx, policyKey{}, policy)
}

// WithViolationReport is ctx with report as the receiver of each violation a write for the
// request it belongs to makes, which the writer calls beside its route's Report. The route's
// Report hears every request the route serves at once; this hears the one request, so a test that
// sends it learns of that request's violations alone.
func WithViolationReport(ctx context.Context, report func(Violation)) context.Context {
	return context.WithValue(ctx, violationReportKey{}, report)
}

// WithHandlerScope is ctx marked as the context of the route's own handler: a refusal written for
// a request that carries it is a handler write (ScopeHandler).
func WithHandlerScope(ctx context.Context) context.Context {
	ctx, _ = WithHandlerScopeSlot(ctx)
	return ctx
}

// WithHandlerScopeSlot is WithHandlerScope with the slot NoteStoreMissing sets, which it returns
// too: a layer reads it once the handler it wraps has returned, to learn that a store read inside
// the handler met no store and wrote nothing. The slot is a plain bool: the handler's goroutine
// sets it and the layer's goroutine, the same one, reads it after the handler returns.
func WithHandlerScopeSlot(ctx context.Context) (context.Context, *bool) {
	slot := new(bool)
	return context.WithValue(ctx, handlerScopeKey{}, slot), slot
}

// InHandlerScope reports whether ctx is the handler's (WithHandlerScope).
func InHandlerScope(ctx context.Context) bool {
	slot, _ := ctx.Value(handlerScopeKey{}).(*bool)
	return slot != nil
}

// NoteStoreMissing sets the slot of the handler scope ctx is in (WithHandlerScopeSlot), and
// reports whether ctx is in one.
func NoteStoreMissing(ctx context.Context) bool {
	slot, _ := ctx.Value(handlerScopeKey{}).(*bool)
	if slot == nil {
		return false
	}
	*slot = true
	return true
}

// policyOfRequest is the policy r's context carries, or nil for no request or no policy.
func policyOfRequest(r *http.Request) *RoutePolicy {
	if r == nil {
		return nil
	}
	policy, _ := r.Context().Value(policyKey{}).(*RoutePolicy)
	return policy
}

// scopeOfRequest is the scope a write for r is made in.
func scopeOfRequest(r *http.Request) Scope {
	if r != nil && InHandlerScope(r.Context()) {
		return ScopeHandler
	}
	return ScopeLayer
}

// checkDeclared holds the code written for r to the set of its route's policy for the scope the
// write is made in, and reports one outside it. It changes nothing the writer answers.
func checkDeclared(r *http.Request, code apicode.Code) {
	policy := policyOfRequest(r)
	if policy == nil {
		return
	}
	scope := scopeOfRequest(r)
	declared := policy.HandlerCodes
	if scope == ScopeLayer {
		if !policy.CheckLayer {
			return
		}
		declared = policy.LayerCodes
	}
	if declared[code] {
		return
	}
	if report(r, policy, Violation{Route: policy.Route, Scope: scope, Code: code, Detail: "the code is not declared by its route"}) {
		return
	}
	slog.Error("dispatch: refusal code not declared by its route",
		"route", policy.Route, "scope", scope.String(), "code", code.String())
}

// report hands violation to the receiver r's context carries (WithViolationReport) and to
// policy's Report, and reports whether policy has a Report, which takes the place of the log line.
func report(r *http.Request, policy *RoutePolicy, violation Violation) bool {
	if receive, _ := r.Context().Value(violationReportKey{}).(func(Violation)); receive != nil {
		receive(violation)
	}
	if policy.Report == nil {
		return false
	}
	policy.Report(violation)
	return true
}
