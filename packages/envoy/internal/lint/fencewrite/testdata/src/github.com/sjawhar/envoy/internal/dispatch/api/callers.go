package api

import "net/http"

type callerKind uint8

const (
	callerSignedIn callerKind = iota
	callerPerson
	callerStatusWriter
	callerSettingsOrController
	callerBrowserSignIn
	callerBrowser
	callerLegionDaemon
	callerFenceRaiser
	callerWithNoFenceGate
	callerWithoutFacts
)

type scopeRule uint8

const (
	noScopeRule scopeRule = iota
	controllerRule
)

type routeScopeSet []string

var settingsScope = routeScopeSet{"settings"}

type callerKindFacts struct {
	scopes       routeScopeSet
	alternative  scopeRule
	scopeRefuses func(human bool) bool
	refuses      func(human bool) bool
	fenceRefuses func(human bool) bool
	lateRefuses  func(s *server, r *http.Request) bool
	lateGate     func(s *server, next http.HandlerFunc) http.HandlerFunc
}

type callerRule struct{ Kind callerKind }

func (kind callerKind) facts() callerKindFacts {
	switch kind {
	case callerSignedIn:
		return callerKindFacts{}
	case callerPerson:
		return callerKindFacts{scopes: routeScopeSet{"person"}}
	case callerStatusWriter:
		return callerKindFacts{scopes: routeScopeSet{"legion-status"}, lateRefuses: refusesInTheLatePart}
	case callerSettingsOrController:
		return callerKindFacts{scopes: settingsScope, alternative: controllerRule}
	case callerBrowserSignIn:
		return callerKindFacts{scopeRefuses: refusesAllButABrowser}
	case callerBrowser:
		return callerKindFacts{refuses: refusesAllButABrowser}
	case callerLegionDaemon:
		return callerKindFacts{refuses: refusesAPerson, lateGate: (*server).gateDaemonWriter}
	case callerFenceRaiser:
		return callerKindFacts{fenceRefuses: refusesAPerson}
	case callerWithNoFenceGate:
		return callerKindFacts{fenceRefuses: nil}
	}
	return callerKindFacts{}
}

func refusesAllButABrowser(human bool) bool { return !human }

func refusesAPerson(human bool) bool { return human }

func refusesInTheLatePart(s *server, r *http.Request) bool {
	return s.pool.Exec(r.Context(), "update callers set refused = true") != nil
}

func (s *server) gateDaemonWriter(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = s.pool.Exec(r.Context(), "update callers set judged = true")
		next(w, r)
	}
}

func (s *server) gateCallerRuleLate(route routeRow, next http.HandlerFunc) http.HandlerFunc {
	facts := route.Caller.Kind.facts()
	var gate func(http.HandlerFunc) http.HandlerFunc
	switch {
	case facts.lateRefuses != nil:
		return s.refusingGate(facts.lateRefuses, next)
	case facts.lateGate != nil:
		gate = func(next http.HandlerFunc) http.HandlerFunc { return facts.lateGate(s, next) }
	default:
		return next
	}
	return gate(next)
}

func (s *server) refusingGate(refuses func(s *server, r *http.Request) bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !refuses(s, r) {
			next(w, r)
		}
	}
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/plans/{id}", Caller: callerRule{Kind: callerLegionDaemon}, Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/github-account", Caller: callerRule{Kind: callerBrowser}, Handler: s.postSubscription, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/unknown-callers/{id}", Caller: callerRule{Kind: callerWithoutFacts}, Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/no-callers/{id}", Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2}
})

func (s *server) putUngated(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update ungated set written = true")
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/ungated/{id}", Caller: callerRule{Kind: callerWithNoFenceGate}, Handler: s.putUngated, Scope: scopeProject, Versions: onlyV2}
})
