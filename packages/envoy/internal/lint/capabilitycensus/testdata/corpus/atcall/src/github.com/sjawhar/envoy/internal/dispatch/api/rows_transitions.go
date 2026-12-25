package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

// Each route of this file has two judges, as the routes of rows_bindings.go do, and each branch of
// its write builds a transition and hands it to the route's executor, which calls the transition's
// Apply, as each branch of PUT /api/v2/asks/{id}/state hands closeAsk an askTransition. The census
// resolves Apply to every function a builder stores in it, so each binding's walk reaches every
// branch's Apply until a binding stop (Census.BindingStops) leaves the other branch's out.
// heldTransit's route is the control of the other five: each of them differs from it in one fact
// the census checks.

func init() {
	declareCapabilityJudge("POST /api/v2/atcall/transit-held", (*server).judgeHeldTransit)
	declareCapabilityJudge("POST /api/v2/atcall/transit-wrong", (*server).judgeWrongTransit)
	declareCapabilityJudge("POST /api/v2/atcall/transit-every", (*server).judgeEveryTransit)
	declareCapabilityJudge("POST /api/v2/atcall/transit-saved", (*server).judgeSavedTransit)
	declareCapabilityJudge("POST /api/v2/atcall/transit-retargeted", (*server).judgeRetargetTransit)
	declareCapabilityJudge("POST /api/v2/atcall/transit-fallback", (*server).judgeFallbackTransit)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/transit-held", Handler: s.handleHeldTransit, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/transit-wrong", Handler: s.handleWrongTransit, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/transit-every", Handler: s.handleEveryTransit, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/transit-saved", Handler: s.handleSavedTransit, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/transit-retargeted", Handler: s.handleRetargetTransit, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/transit-fallback", Handler: s.handleFallbackTransit, Versions: onlyV2}
})

func holdAtCall() (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Hold), nil
}

func stampAtCall() (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Stamp), nil
}

type heldTransit struct{ Apply func(name string) error }

// runHeldTransit is the route's executor: it calls the Apply of the transition it is handed.
// corpus+: atcall/admitted-binding-stops-leave-out-the-other-transition
func (s *server) runHeldTransit(name string, t heldTransit) error {
	return t.Apply(name)
}

// corpus+: atcall/admitted-binding-stops-leave-out-the-other-transition
func (s *server) heldTransitClose(name string) error {
	return s.runHeldTransit(name, heldTransit{Apply: func(name string) error { return store.Hold(name) }})
}

// corpus+: atcall/admitted-binding-stops-leave-out-the-other-transition
func (s *server) heldTransitPlain(name string) error {
	return s.runHeldTransit(name, heldTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/admitted-binding-stops-leave-out-the-other-transition
func (s *server) handleHeldTransit(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, s.heldTransitClose(r.Method))
		return
	}
	s.writeEach(w, r, s.heldTransitPlain(r.URL.Path))
}

// corpus+: atcall/admitted-binding-stops-leave-out-the-other-transition
func (s *server) judgeHeldTransit(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeHeldTransitClose(input)
	}
	return s.judgeHeldTransitPlain(input)
}

// corpus: atcall/admitted-binding-stops-leave-out-the-other-transition
func (s *server) judgeHeldTransitClose(input string) (*ruleAtCall, error) {
	return holdAtCall()
}

// corpus+: atcall/admitted-binding-stops-leave-out-the-other-transition
func (s *server) judgeHeldTransitPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

type wrongTransit struct{ Apply func(name string) error }

// corpus+: atcall/binding-stop-hands-the-wrong-transition
func (s *server) runWrongTransit(name string, t wrongTransit) error {
	return t.Apply(name)
}

// stampTransit builds the plain branch's transition.
// corpus+: atcall/binding-stop-hands-the-wrong-transition
func stampTransit() wrongTransit {
	return wrongTransit{Apply: func(name string) error { return store.Stamp(name) }}
}

// wrongTransitClose hands the executor the plain branch's transition, which the stop of its
// binding leaves out.
// corpus+: atcall/binding-stop-hands-the-wrong-transition
func (s *server) wrongTransitClose(name string) error {
	return s.runWrongTransit(name, stampTransit())
}

// corpus+: atcall/binding-stop-hands-the-wrong-transition
func (s *server) wrongTransitPlain(name string) error {
	return s.runWrongTransit(name, stampTransit())
}

// corpus+: atcall/binding-stop-hands-the-wrong-transition
func (s *server) handleWrongTransit(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, s.wrongTransitClose(r.Method))
		return
	}
	s.writeEach(w, r, s.wrongTransitPlain(r.URL.Path))
}

// corpus+: atcall/binding-stop-hands-the-wrong-transition
func (s *server) judgeWrongTransit(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeWrongTransitClose(input)
	}
	return s.judgeWrongTransitPlain(input)
}

// corpus: atcall/binding-stop-hands-the-wrong-transition
func (s *server) judgeWrongTransitClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/binding-stop-hands-the-wrong-transition
func (s *server) judgeWrongTransitPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

type everyTransit struct{ Apply func(name string) error }

// corpus+: atcall/binding-stop-left-out-by-every-binding
func (s *server) runEveryTransit(name string, t everyTransit) error {
	return t.Apply(name)
}

// corpus+: atcall/binding-stop-left-out-by-every-binding
func (s *server) everyTransitClose(name string) error {
	return s.runEveryTransit(name, everyTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-left-out-by-every-binding
func (s *server) everyTransitPlain(name string) error {
	return s.runEveryTransit(name, everyTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// everyTransitOther builds a transition no branch of the write calls, which the stops of both
// bindings leave out.
// corpus+: atcall/binding-stop-left-out-by-every-binding
func (s *server) everyTransitOther(name string) error {
	return s.runEveryTransit(name, everyTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-left-out-by-every-binding
func (s *server) handleEveryTransit(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, s.everyTransitClose(r.Method))
		return
	}
	s.writeEach(w, r, s.everyTransitPlain(r.URL.Path))
}

// corpus+: atcall/binding-stop-left-out-by-every-binding
func (s *server) judgeEveryTransit(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeEveryTransitClose(input)
	}
	return s.judgeEveryTransitPlain(input)
}

// corpus: atcall/binding-stop-left-out-by-every-binding
func (s *server) judgeEveryTransitClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/binding-stop-left-out-by-every-binding
func (s *server) judgeEveryTransitPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

type savedTransit struct{ Apply func(name string) error }

type savedHolder struct{ t savedTransit }

// corpus+: atcall/binding-stop-transition-read-from-a-field
func (s *server) runSavedTransit(name string, t savedTransit) error {
	return t.Apply(name)
}

// savedTransitClose hands the executor a transition it reads from a field.
// corpus+: atcall/binding-stop-transition-read-from-a-field
func (s *server) savedTransitClose(name string) error {
	held := savedHolder{t: savedTransit{Apply: func(name string) error { return store.Stamp(name) }}}
	return s.runSavedTransit(name, held.t)
}

// corpus+: atcall/binding-stop-transition-read-from-a-field
func (s *server) savedTransitPlain(name string) error {
	return s.runSavedTransit(name, savedTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-transition-read-from-a-field
func (s *server) handleSavedTransit(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, s.savedTransitClose(r.Method))
		return
	}
	s.writeEach(w, r, s.savedTransitPlain(r.URL.Path))
}

// corpus+: atcall/binding-stop-transition-read-from-a-field
func (s *server) judgeSavedTransit(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeSavedTransitClose(input)
	}
	return s.judgeSavedTransitPlain(input)
}

// corpus: atcall/binding-stop-transition-read-from-a-field
func (s *server) judgeSavedTransitClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/binding-stop-transition-read-from-a-field
func (s *server) judgeSavedTransitPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

type retargetTransit struct{ Apply func(name string) error }

// corpus+: atcall/binding-stop-callee-writes-a-func-field
func (s *server) runRetargetTransit(name string, t retargetTransit) error {
	return t.Apply(name)
}

// retarget writes the Apply of the transition it is handed, between its build and its call.
// corpus+: atcall/binding-stop-callee-writes-a-func-field
func retarget(t *retargetTransit) {
	t.Apply = func(name string) error { return store.Stamp(name) }
}

// corpus+: atcall/binding-stop-callee-writes-a-func-field
func (s *server) retargetTransitClose(name string) error {
	t := retargetTransit{Apply: func(name string) error { return store.Stamp(name) }}
	retarget(&t)
	return s.runRetargetTransit(name, t)
}

// corpus+: atcall/binding-stop-callee-writes-a-func-field
func (s *server) retargetTransitPlain(name string) error {
	return s.runRetargetTransit(name, retargetTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-callee-writes-a-func-field
func (s *server) handleRetargetTransit(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, s.retargetTransitClose(r.Method))
		return
	}
	s.writeEach(w, r, s.retargetTransitPlain(r.URL.Path))
}

// corpus+: atcall/binding-stop-callee-writes-a-func-field
func (s *server) judgeRetargetTransit(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeRetargetTransitClose(input)
	}
	return s.judgeRetargetTransitPlain(input)
}

// corpus: atcall/binding-stop-callee-writes-a-func-field
func (s *server) judgeRetargetTransitClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/binding-stop-callee-writes-a-func-field
func (s *server) judgeRetargetTransitPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

type fallbackTransit struct{ Apply func(name string) error }

// fallbackOf builds a transition no branch hands the executor.
// corpus+: atcall/binding-stop-executor-calls-another-value
func fallbackOf() fallbackTransit {
	return fallbackTransit{Apply: func(name string) error { return store.Stamp(name) }}
}

// runFallbackTransit calls the Apply of a transition other than the one it is handed.
// corpus+: atcall/binding-stop-executor-calls-another-value
func (s *server) runFallbackTransit(name string, t fallbackTransit) error {
	if name == "" {
		other := fallbackOf()
		return other.Apply(name)
	}
	return t.Apply(name)
}

// corpus+: atcall/binding-stop-executor-calls-another-value
func (s *server) fallbackTransitClose(name string) error {
	return s.runFallbackTransit(name, fallbackTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-executor-calls-another-value
func (s *server) fallbackTransitPlain(name string) error {
	return s.runFallbackTransit(name, fallbackTransit{Apply: func(name string) error { return store.Stamp(name) }})
}

// corpus+: atcall/binding-stop-executor-calls-another-value
func (s *server) handleFallbackTransit(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, s.fallbackTransitClose(r.Method))
		return
	}
	s.writeEach(w, r, s.fallbackTransitPlain(r.URL.Path))
}

// corpus+: atcall/binding-stop-executor-calls-another-value
func (s *server) judgeFallbackTransit(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeFallbackTransitClose(input)
	}
	return s.judgeFallbackTransitPlain(input)
}

// corpus: atcall/binding-stop-executor-calls-another-value
func (s *server) judgeFallbackTransitClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/binding-stop-executor-calls-another-value
func (s *server) judgeFallbackTransitPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}
