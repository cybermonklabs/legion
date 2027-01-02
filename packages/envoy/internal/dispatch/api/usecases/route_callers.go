package usecases

import (
	"context"
	"net/http"
	"sort"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func CallerRuleRefusals(routes []core.ApiRoute, sockets []core.RouteDecl) []string {
	var refused []string
	refuse := func(name string, rule routing.Caller) {
		facts := core.CallerKindFactsOf(rule.Kind)
		kind := requestkit.CallerKindName(rule.Kind)
		switch lack := facts.Lacks(); {
		case rule.Kind == routing.CallerUndeclared:
			refused = append(refused, name+": states no caller rule (Caller)")
		case facts.Name == "":
			refused = append(refused, name+": its caller rule is "+kind+", which is no kind route_callers.go declares")
		case lack != "":
			refused = append(refused, name+": its caller rule is "+kind+", whose kind "+lack)
		case rule.NativeSessionID && rule.Kind != routing.CallerNamedSession:
			refused = append(refused, name+": its caller rule is "+kind+" and names NativeSessionID, which only the gate of a callerNamedSession rule reads")
		case rule.Kind == routing.CallerBearer:
			if _, known := core.BearerRefusalMessage(rule.Refusal); !known {
				refused = append(refused, name+": its caller rule is callerBearer and names no Refusal, or one no bearer route gives "+
					"(bearerRefusalMessage), the code the route answers a person at a browser with")
			}
		case !rule.Refusal.IsZero() && rule.Kind != core.CallerNamedSessionForAPI:
			refused = append(refused, name+": its caller rule is "+kind+", whose refusal is its kind's ("+
				core.CallerRuleRefusalCode(rule).Name()+"), and it names the Refusal "+rule.Refusal.Name()+": only a callerBearer or a callerNamedSession rule names its own")
		case facts.Record && rule.Record == "":
			refused = append(refused, name+": its caller rule is "+kind+" and names no Record, the record its refusal names")
		}
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		refuse(name, route.Caller)
		facts, kind := core.CallerKindFactsOf(route.Caller.Kind), requestkit.CallerKindName(route.Caller.Kind)
		switch oneSession := access.AddressesOneSession(route); {
		case oneSession && !facts.OwnSession && !facts.IntoAnotherSession && facts.Path != route.SessionPath:
			refused = append(refused, name+": writes into the session its path names, and its caller rule is "+
				kind+", which holds no session: state callerOwnSession, or callerPerson for a person's write into another session")
		case facts.OwnSession && !oneSession:
			refused = append(refused, name+": its caller rule is "+kind+", and it writes into no one session its path names, so the rule holds no session")
		}
		switch {
		case facts.SocketGate != nil:
			refused = append(refused, name+": its caller rule is "+kind+", a socket's rule, whose gate no row of the table mounts")
		case facts.FenceRefuses != nil && route.Method == http.MethodGet:
			refused = append(refused, name+": its caller rule is "+kind+", whose gate stands where a write's fence check does, and it is a read")
		case facts.Path != "" && !routing.PatternNames(route.Pattern, facts.Path):
			refused = append(refused, name+": its caller rule is "+kind+", whose gate reads {"+facts.Path+"}, and its path names none")
		case facts.NoCredential && (route.Method != http.MethodGet || len(route.Authorities) > 0 || KeyedMethod(route) || route.IDs != nil && core.Resolves(*route.IDs)):
			refused = append(refused, name+": its caller rule is "+kind+", which admits no credential, and it writes, states an authority rule, "+
				"takes an idempotency key or resolves an id written short, each of which reads the caller")
		}
	}
	for _, socket := range sockets {
		refuse("the socket "+socket.Method+" "+socket.Pattern, socket.Caller)
	}
	sort.Strings(refused)
	return refused
}

func (s *Server) GateCallerScopes(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := core.CallerKindFactsOf(route.Caller.Kind)
	if facts.NoCredential {
		return next
	}
	if facts.ScopeRefuses != nil {
		next = requestkit.Of(s.Server).RefusingGate(route, facts.ScopeRefuses, next)
	}
	admitted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, human, _ := core.AdmittedCallerOf(r)
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		refusal := requestkit.CallerScopesRefusal(actor, facts)
		if facts.Alternative == core.DocumentDeleteRuleForAPI {
			flag := s.DocumentDeleteFlag()
			r = r.WithContext(context.WithValue(r.Context(), documents.DocumentDeleteRequestFlagKey{}, flag))
			if refusal != nil {
				var allowed bool
				r, allowed = s.markedDeleteAllowsCaller(r, flag, actor, human)
				if allowed {
					refusal = nil
				}
			}
		}
		timed.Stop()
		if refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
		next(w, r)
	})
	if route.Sight == core.SightProjectSettingsForAPI {
		admitted = s.HoldOpenViewer(requestkit.ProjectSettingsRefusal, admitted)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		actor, human, err := s.OptionalActor(r)
		timed.Stop()
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		caller := core.ResolvedCaller{Actor: actor, Human: human}
		admitted(w, core.AdmitCaller(r, caller))
	}
}

func (s *Server) GateCallerRule(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	facts := core.CallerKindFactsOf(rule.Kind)
	if facts.OwnSession {
		if !access.AddressesOneSession(route) {
			return next
		}
		method, pattern := route.CalledAddress()
		sessionPath := route.SessionPath
		return func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := s.AdmittedCaller(w, r); !ok {
				return
			}
			if requestkit.Of(s.Server).RefusesSessionOtherThanProved(w, r, method, pattern, r.PathValue(sessionPath)) {
				return
			}
			next(w, r)
		}
	}
	refuses := facts.Refuses
	if facts.RefusesUnlisted {
		refuses = requestkit.OutsideServiceList(facts.Services, refuses)
	}
	if refuses == nil {
		return next
	}
	return requestkit.Of(s.Server).RefusingGate(route, refuses, next)
}

func (s *Server) SocketGate(pattern string, next http.HandlerFunc) http.HandlerFunc {
	socket := core.DeclaredSocket(pattern)
	if gate := core.CallerKindFactsOf(socket.Caller.Kind).SocketGate; gate != nil {
		return gate(s.Server, next)
	}
	route := core.ApiRoute{RouteRow: core.RouteRow{Method: socket.Method, Pattern: socket.Pattern, Caller: socket.Caller}}
	return s.GateCallerScopes(route, s.GateCallerRule(route, next))
}
