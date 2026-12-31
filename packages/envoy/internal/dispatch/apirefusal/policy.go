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

// RoutePolicy is the set of codes a route's refusals may carry, by scope: HandlerCodes for a
// write inside the route's handler, LayerCodes for a write by a layer. A route that mounts one
// puts it on its requests' context (WithRoutePolicy), and the writer checks each code it writes
// for such a request against the set of the scope the write is made in. A layer's write is
// checked only where CheckLayer is true; a route whose layers answer codes no set names leaves
// it false, and its layers' writes go unchecked. Membership is by the typed code, not its wire
// name, since two codes may share a name.
//
// A write of a code outside its scope's set is a violation: the writer still answers it
// unchanged, and reports it. Where Report is set it is the report, and the writer logs nothing;
// where it is nil the writer logs one ERROR line that names the route, the scope and the code.
// Beside the route's report, the writer hands the violation to the receiver of the request it
// belongs to, where its context carries one (WithViolationReport).
type RoutePolicy struct {
	Route        string
	HandlerCodes apicode.Set
	LayerCodes   apicode.Set
	CheckLayer   bool
	Report       func(Violation)
}

type (
	policyKey          struct{}
	handlerScopeKey    struct{}
	violationReportKey struct{}
	heldViolationsKey  struct{}
)

// WithRoutePolicy is ctx with policy as the policy of the request it belongs to, in a layer's
// scope whatever scope ctx was in: a route served from inside another route's handler is held to
// its own layers' codes until its own handler is marked (WithHandlerScope). A nil policy holds a
// request to none.
func WithRoutePolicy(ctx context.Context, policy *RoutePolicy) context.Context {
	return context.WithValue(context.WithValue(ctx, handlerScopeKey{}, false), policyKey{}, policy)
}

// WithViolationReport is ctx with report as the receiver of each violation a write for the
// request it belongs to makes, which the writer calls beside its route's Report. The route's
// Report hears every request the route serves at once; this hears the one request, so a test that
// sends it learns of that request's violations alone.
func WithViolationReport(ctx context.Context, report func(Violation)) context.Context {
	return context.WithValue(ctx, violationReportKey{}, report)
}

type heldViolations struct{ reports []func() }

func (held *heldViolations) take(report func()) {
	if held == nil {
		report()
		return
	}
	held.reports = append(held.reports, report)
}

func heldViolationsOf(ctx context.Context) *heldViolations {
	held, _ := ctx.Value(heldViolationsKey{}).(*heldViolations)
	return held
}

// HoldViolations is ctx with each undeclared code that a write for the request it belongs to
// answers held back, and the call that reports those held. A caller that buffers an answer it may
// drop for another makes that call only for the answer it sends.
func HoldViolations(ctx context.Context) (context.Context, func()) {
	outer, held := heldViolationsOf(ctx), &heldViolations{}
	return context.WithValue(ctx, heldViolationsKey{}, held), func() {
		for _, report := range held.reports {
			outer.take(report)
		}
	}
}

// WithHandlerScope is ctx marked as the context of the route's own handler: a refusal written for
// a request that carries it is a handler write (ScopeHandler).
func WithHandlerScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, handlerScopeKey{}, true)
}

// InHandlerScope reports whether ctx is the handler's (WithHandlerScope).
func InHandlerScope(ctx context.Context) bool {
	marked, _ := ctx.Value(handlerScopeKey{}).(bool)
	return marked
}

func policyOfRequest(r *http.Request) *RoutePolicy {
	if r == nil {
		return nil
	}
	policy, _ := r.Context().Value(policyKey{}).(*RoutePolicy)
	return policy
}

func scopeOfRequest(r *http.Request) Scope {
	if r != nil && InHandlerScope(r.Context()) {
		return ScopeHandler
	}
	return ScopeLayer
}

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
	if declared.Has(code) {
		return
	}
	heldViolationsOf(r.Context()).take(func() {
		if report(r, policy, Violation{Route: policy.Route, Scope: scope, Code: code, Detail: "the code is not declared by its route"}) {
			return
		}
		slog.Error("dispatch: refusal code not declared by its route",
			"route", policy.Route, "scope", scope.String(), "code", code.String())
	})
}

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
