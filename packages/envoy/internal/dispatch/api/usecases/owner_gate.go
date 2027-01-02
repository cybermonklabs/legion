package usecases

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// StatesOwner reports whether route names what it works on by owner keys.
func StatesOwner(route core.ApiRoute) bool { return route.Owner.Stated() }

// GateOwner decides what a request to route works on by the owner key that it sends, and holds the
// caller to it, before the handler runs and before an answer that is kept under an Idempotency-Key is
// given again. The handler finds what was decided on its request value.
func (s *Server) GateOwner(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		read, _ := core.DecodedV2(r)
		sent, err := sentOwner(&mounted, r.URL.RawQuery, read)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if sent == nil {
			next(w, r.WithContext(routing.WithOwner(r.Context(), routing.DecidedOwner{})))
			return
		}
		var by core.RuleCaller
		if sent.Of != routing.ProjectPathNone || sent.FullMembersOnly {
			if r, by, err = s.ownerCallerOf(r); err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
		}
		owner, err := s.decideOwner(r.Context(), s.Database(), &mounted, by, *sent)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r.WithContext(routing.WithOwner(r.Context(), owner)))
	}
}

func (s *Server) ownerCallerOf(r *http.Request) (*http.Request, core.RuleCaller, error) {
	if _, err := s.ReadyPool(); err != nil {
		return r, core.RuleCaller{}, err
	}
	r, viewer, _, err := s.RequestViewerOf(r)
	if err != nil {
		return r, core.RuleCaller{}, err
	}
	by, err := requestkit.Of(s.Server).CallerOf(r)
	by.Viewer = viewer
	return r, by, err
}

// JudgeOwner is GateOwner for a write that nobody has sent yet.
func (s *Server) JudgeOwner(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	sentTo, err := url.Parse(step.SentPath)
	if err != nil {
		return requestkit.LayerJudgement{}, err
	}
	sent, err := sentOwner(step.Route, sentTo.RawQuery, step.Decoded)
	var owner routing.DecidedOwner
	if err == nil && sent != nil {
		owner, err = s.decideOwner(ctx, q, step.Route, caller, *sent)
	}
	return requestkit.LayerJudgement{Refusal: err, Marked: routing.WithOwner(ctx, owner)}, nil
}

func sentOwner(route *core.ApiRoute, query string, read *core.V2Request) (*routing.SentOwner, error) {
	if route.Owner.In == routing.PartBody {
		if read == nil {
			read = &core.V2Request{}
		}
		return route.Owner.InMembers(read.Members)
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return nil, core.Errorf(apicode.InvalidInput, "the query cannot be read: %v", err)
	}
	return route.Owner.InQuery(values)
}

func (s *Server) decideOwner(
	ctx context.Context, q core.Queryer, route *core.ApiRoute, by core.RuleCaller, sent routing.SentOwner,
) (routing.DecidedOwner, error) {
	method, pattern := route.CalledAddress()
	if sent.FullMembersOnly {
		if err := core.FullMemberRefusal(method+" "+pattern+" with "+sent.Name+" is served to no restricted member", by.Viewer); err != nil {
			return routing.DecidedOwner{}, err
		}
	}
	owner := routing.DecidedOwner{Key: sent.Name, Of: sent.Of, ID: sent.Value}
	writes := route.Scope == routing.ScopeOwner
	switch sent.Of {
	case routing.ProjectPathNone:
		return owner, nil
	case routing.ProjectPathSession:
		if !writes {
			return owner, nil
		}
		if !text.IsSessionID(sent.Value) {
			return routing.DecidedOwner{}, core.InputErrorf(sent.Name, apicode.InvalidInput, "%s %q is not a session id, and no reference could name it", sent.Name, sent.Value)
		}
		return owner, requestkit.OtherSessionRefusal(by.Session, method, pattern, sent.Value)
	}
	scoped := writes && by.Project.Tied()
	if scoped {
		apiaccess.HoldListedProject(ctx, by.Credential, by.Viewer, by.Project.Key())
	}
	row, err := sightkit.ReadOwnerRow(asof.WithoutCut(ctx), q, sent.Of, sent.Value, by.Viewer)
	if err != nil {
		return routing.DecidedOwner{}, err
	}
	if scoped {
		err = outsideProjectRefusal(route, by.Project, by.Credential, by.Viewer, row.Project, row.Private)
	} else if !row.Sees {
		err = ownerNotFound(sent.Of)
	}
	owner.ID, owner.Project = row.ID, row.Project
	return owner, err
}

func ownerNotFound(of routing.ProjectPath) error {
	code, message := apiaccess.SightNotFound(of, nil)
	return core.Errorf(code, "%s", message)
}

// OwnerCodes are the refusals that GateOwner answers at an operation of policy.
func OwnerCodes(policy routing.Policy) []apicode.Code {
	var codes []apicode.Code
	if policy.Owner.Stated() {
		codes = append(codes, apicode.InvalidInput)
	}
	for _, key := range policy.Owner.Keys {
		if key.FullMembersOnly {
			codes = append(codes, apicode.RestrictedMember)
		}
		switch {
		case sightkit.FindsOwnerRow(key.Of):
			code, _ := apiaccess.SightNotFound(key.Of, nil)
			codes = append(codes, code)
			if policy.Scope == routing.ScopeOwner {
				codes = append(codes, apicode.ProjectScope)
			}
		case key.Of == routing.ProjectPathSession && policy.Scope == routing.ScopeOwner:
			codes = append(codes, apicode.SessionScope)
		}
	}
	return codes
}

// OwnerFaults are the reasons that the server cannot hold a request to what the owner keys of route
// state.
func OwnerFaults(route core.ApiRoute) []string {
	name := route.Method + " " + route.Pattern + ": "
	var faults []string
	for _, fault := range route.Owner.Faults() {
		faults = append(faults, name+fault)
	}
	holds, reads := route.Owner.HoldsRows(), route.Method == http.MethodGet
	each, variesHeld := true, route.Judge == nil || route.Judge.Varies == ""
	for _, key := range route.Owner.Keys {
		found := sightkit.FindsOwnerRow(key.Of)
		each = each && key.Of != routing.ProjectPathNone
		variesHeld = variesHeld || found && key.Name == route.Judge.Varies
		if !found && key.Of != routing.ProjectPathNone && key.Of != routing.ProjectPathSession {
			faults = append(faults, name+"its owner key "+key.Name+" names a kind of thing that the server finds by no owner key (Of)")
		}
	}
	_, addressed := core.SightRows[route.ProjectOf]
	for _, fault := range []struct {
		held bool
		why  string
	}{
		{holds != (route.Sight == routing.SightOwner), "an owner key that names a thing (Of) and the sight class sightOwner go together"},
		{holds && addressed, "its path names a row, and its owner keys name another"},
		{holds && !reads && route.Scope != routing.ScopeOwner, "its owner keys name the thing that it writes to, and its write scope is not owner"},
		{route.Scope == routing.ScopeOwner && (reads || !holds || !each || route.Owner.OrNone),
			"the write scope owner needs a write that always names an owner, by keys that each state what they name (Of)"},
		{route.Owner.Stated() && !route.HumaReads, "it states owner keys, and Huma does not read its request"},
		{route.Owner.In == routing.PartBody && (reads || route.Body.Kind != routing.BodyJSON), "its owner keys stand in a JSON body, which it does not take"},
		{!variesHeld, "its judge chooses the value of a key (Varies) by which the server finds no thing"},
		{route.Owner.In == routing.PartBody && route.Body.Sensitive, "its owner keys stand in a body that it states as Sensitive, and no layer looks into that"},
	} {
		if fault.held {
			faults = append(faults, name+fault.why)
		}
	}
	for _, fault := range ownerMembersWithoutField(route) {
		faults = append(faults, name+fault)
	}
	return faults
}

func ownerMembersWithoutField(route core.ApiRoute) []string {
	if route.Owner.In != routing.PartBody || route.Body.Type == nil {
		return nil
	}
	texts := map[string]bool{}
	wirekit.EachDeclaredMember(reflect.TypeOf(route.Body.Type), func(name string, of reflect.Type) {
		if of.Kind() == reflect.Pointer {
			of = of.Elem()
		}
		texts[name] = of.Kind() == reflect.String
	})
	var faults []string
	for _, key := range route.Owner.Keys {
		switch text, declared := texts[key.Name]; {
		case !declared:
			faults = append(faults, fmt.Sprintf("its owner key %s is no field of its body", key.Name))
		case !text:
			faults = append(faults, fmt.Sprintf("its owner key %s holds no single text in its body", key.Name))
		}
	}
	return faults
}
