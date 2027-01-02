package usecases

import (
	"context"

	"fmt"
	"maps"

	"net/http"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) GateV2Authorities(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if len(route.Authorities) == 0 && !access.AddressesSessions(route.Body) {
		return handler
	}
	for _, rule := range slices.Backward(route.Authorities) {
		if rule.Caller.Kind != routing.CallerUndeclared {
			gated := route
			gated.Caller = rule.Caller
			handler = whereHolds(rule, s.GateCallerRuleLate(gated, handler), handler)
		}
		if rule.Scope != "" {
			handler = whereHolds(rule, s.WithinProjectScope(scopedBy(rule, route), handler), handler)
		}
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := core.DecodedV2(r)
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		proved, _, err := s.CallerSession(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		admission, err := s.authorityRefusal(r.Context(), s.Database(), caller, proved, &mounted, r, decoded)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, requestkit.Of(s.Server).WithControllerAdmission(r, admission))
	}
}

func scopedBy(rule routing.AuthorityRule, route core.ApiRoute) core.ApiRoute {
	route.Scope = rule.Scope
	return route
}

// whereHolds sends the requests that rule is for through gated, and every other request to next.
func whereHolds(rule routing.AuthorityRule, gated, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if decoded, _ := core.DecodedV2(r); requestkit.HoldsFor(rule, r.Header, decoded) {
			gated(w, r)
			return
		}
		next(w, r)
	}
}

func (s *Server) authorityRefusal(ctx context.Context, q core.Queryer, caller model.Actor, provedSession string, route *core.ApiRoute, r *http.Request, decoded *core.V2Request) (*requestkit.ControllerAdmission, error) {
	if decoded == nil {
		return nil, fmt.Errorf("%s %s: the authority gate holds no decoded request", route.Method, route.Pattern)
	}
	var admission *requestkit.ControllerAdmission
	for _, rule := range route.Authorities {
		if !requestkit.HoldsFor(rule, r.Header, decoded) {
			continue
		}
		if credential := caller.Credential; credential != nil {
			switch {
			case rule.RefusesApproveOnly && credential.ApproveOnly:
				return nil, core.Errorf(apicode.ApproveOnlyToken,
					"this request's credential is an approve-only token, which may not send %s %s as %s", route.Method, route.Pattern, rule)
			case rule.CreatesCredential && credential.SignInApprove:
				return nil, core.CredentialNeedsBrowserError()
			}
		}
		for _, scope := range rule.Scopes {
			if caller.Credential.Holds(scope) {
				continue
			}
			if rule.Alternative == routing.ControllerRule {
				if admission != nil {
					continue
				}
				held, ok, err := s.controllerAdmissionFor(ctx, q, route, caller, r)
				if err != nil {
					return nil, err
				}
				if ok {
					admission = &held
					continue
				}
				return nil, core.MissingScopeError(scope, requestkit.ControllerRuleRefusal(scope, rule.String()))
			}
			return nil, core.MissingScopeError(scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, which %s requires", scope, rule))
		}
	}
	if access.AddressesSessions(route.Body) {
		method, pattern := route.CalledAddress()
		for _, session := range requestkit.SessionsAddressedBy(decoded.Body, r) {
			if err := requestkit.OtherSessionRefusal(provedSession, method, pattern, session); err != nil {
				return nil, err
			}
		}
	}
	return admission, nil
}

func (d *V2Decoder) authorityFaults(route core.ApiRoute) []string {
	var faults []string
	body := route.Body
	for _, rule := range route.Authorities {
		fault := ""
		switch {
		case rule.Where.Name == "" || rightsOf(rule) != 1:
			fault = "names no member or key, or not one of a scope, a caller rule and Anyone"
		case rule.Caller.Kind != routing.CallerUndeclared && !decidedLateAlone(rule.Caller.Kind):
			fault = "names a caller kind that no late gate alone decides, or one that reads the path"
		case rule.Scope != "" && rule.Scope != routing.ScopeDeployment:
			fault = "names a write scope that is not the deployment's"
		case rule.Absent && (rule.Where.In != routing.PartQuery && rule.Where.In != routing.PartHeader || rule.Value != ""):
			fault = "holds the absence of what it names, which only a query key or a header with no Value reads"
		case rule.RefusesApproveOnly && !route.ApproveOnly:
			fault = "keeps a request from an approve-only token, which the route admits to none"
		case rule.Where.In == routing.PartHeader && rule.Value != "":
			fault = "names a value of a header, of which a rule reads only whether it is there"
		case rule.Where.In == routing.PartHeader && !slices.ContainsFunc(route.Authorities, func(other routing.AuthorityRule) bool {
			return other.Where == rule.Where && other.Absent != rule.Absent
		}):
			fault = "has no rule beside it for the request where the same header is the other way round, there or absent"
		case rule.Where.In == routing.PartHeader:
		case rule.Where.In == routing.PartQuery:
			field, declared := d.query.Field(rule.Where.Name)
			switch {
			case !declared:
				fault = "reads a query key the route's Query does not declare"
			case rule.Value != "" && field.Enum != nil && !slices.Contains(field.Enum, rule.Value):
				fault = "names a value the key's enum does not list"
			}
		case rule.Where.In != routing.PartBody:
			fault = fmt.Sprintf("reads %q, which is no part of a request a rule reads (body, query, header)", rule.Where.In)
		case body.Kind != routing.BodyJSON && body.Kind != routing.BodyStateUnion && body.Kind != routing.BodyKindUnion:
			fault = "reads a body member of a route whose body is no JSON body the gate sees decoded"
		case !BodyDeclaresMember(body, rule.Where.Name):
			fault = "reads a body member no type of the route's Body declares"
		case rule.Value != "" && requestkit.UnionMember(body) == rule.Where.Name && body.Arms[rule.Value] == nil:
			fault = "names a " + rule.Where.Name + " no arm of the union is"
		}
		if fault != "" {
			faults = append(faults, fmt.Sprintf("its authority rule %+v %s", rule, fault))
		}
	}
	return append(faults, fieldsWithoutRight(route)...)
}

func rightsOf(rule routing.AuthorityRule) int {
	stated := 0
	for _, right := range []bool{len(rule.Scopes) > 0, rule.Caller.Kind != routing.CallerUndeclared, rule.Anyone} {
		if right {
			stated++
		}
	}
	return stated
}

func decidedLateAlone(kind routing.CallerKind) bool {
	facts := core.CallerKindFactsOf(kind)
	late := facts.LateGate != nil || facts.LateRefuses != nil || facts.LateRefusesUnlisted
	earlier := len(facts.Scopes) > 0 || facts.ScopeRefuses != nil || facts.Refuses != nil || facts.RefusesUnlisted ||
		facts.FenceRefuses != nil || facts.SocketGate != nil || facts.OwnSession
	return late && !earlier && facts.Path == ""
}

func fieldsWithoutRight(route core.ApiRoute) []string {
	if route.Method != http.MethodPatch || len(route.Authorities) == 0 {
		return nil
	}
	stated := map[string]bool{"actor": true}
	for _, rule := range route.Authorities {
		stated[rule.Where.Name] = stated[rule.Where.Name] || rule.Where.In == routing.PartBody
	}
	var faults []string
	for _, typ := range access.BodyTypes(route.Body) {
		for _, member := range slices.Sorted(maps.Keys(core.MembersDeclaredBy(typ))) {
			if !stated[member] {
				stated[member] = true
				faults = append(faults, fmt.Sprintf("it lists who may change a field and not who may change %s: state its right in Authorities, or Anyone", member))
			}
		}
	}
	return faults
}

func BodyDeclaresMember(body routing.RequestBody, member string) bool {
	return slices.ContainsFunc(access.BodyTypes(body), func(typ reflect.Type) bool {
		return core.DeclaresMember(core.MembersDeclaredBy(typ), member)
	})
}
