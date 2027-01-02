package usecases

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type ownerCaller struct {
	actor           model.Actor
	human           bool
	session, proved string
	viewer          model.Viewer
	project         core.ProjectTie
}

// StatesOwner reports whether route names what it works on by owner keys.
func StatesOwner(route core.ApiRoute) bool { return route.Owner.Stated() }

// GateOwner decides what a request to route works on by the owner key that it sends, and holds the
// caller to it, before the handler runs and before an answer that is kept under an Idempotency-Key is
// given again. The handler finds what was decided on its request value.
func (s *Server) GateOwner(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		sent, err := sentOwner(&mounted, r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if sent == nil {
			next(w, r.WithContext(routing.WithOwner(r.Context(), routing.DecidedOwner{})))
			return
		}
		var by ownerCaller
		if sent.Of != routing.ProjectPathNone || sent.FullMembersOnly {
			if r, by, err = s.ownerCallerOf(r); err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
		}
		owner, err := s.decideOwner(r.Context(), s.Database(), &mounted, r, by, *sent)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r.WithContext(routing.WithOwner(r.Context(), owner)))
	}
}

func (s *Server) ownerCallerOf(r *http.Request) (*http.Request, ownerCaller, error) {
	if _, err := s.ReadyPool(); err != nil {
		return r, ownerCaller{}, err
	}
	r, viewer, _, err := s.RequestViewerOf(r)
	if err != nil {
		return r, ownerCaller{}, err
	}
	by := ownerCaller{viewer: viewer, session: core.RequestSession(r)}
	by.actor, by.human, _ = core.AdmittedCallerOf(r)
	if by.project, err = s.CallerProject(r); err != nil {
		return r, ownerCaller{}, err
	}
	by.proved, _, err = s.CallerSession(r)
	return r, by, err
}

// JudgeOwner is GateOwner for a write that nobody has sent yet.
func (s *Server) JudgeOwner(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
	sentTo, err := url.Parse(step.SentPath)
	if err != nil {
		return requestkit.LayerJudgement{}, err
	}
	sent, err := readOwner(step.Route, sentTo.RawQuery, body)
	if err != nil || sent == nil {
		return requestkit.LayerJudgement{Refusal: err}, nil
	}
	by := ownerCaller{actor: caller.Actor, human: caller.Human, session: caller.Session, viewer: caller.Viewer, project: caller.Project}
	if caller.Broker && caller.Actor.Kind == "session" {
		by.proved = caller.Actor.ID
	}
	_, err = s.decideOwner(ctx, q, step.Route, step.Path, by, *sent)
	return requestkit.LayerJudgement{Refusal: err}, nil
}

func sentOwner(route *core.ApiRoute, r *http.Request) (*routing.SentOwner, error) {
	if route.Owner.In != routing.PartBody {
		return readOwner(route, r.URL.RawQuery, nil)
	}
	body, err := core.ReadBounded(r, route.BodyLimit)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return readOwner(route, "", body)
}

func readOwner(route *core.ApiRoute, query string, body []byte) (*routing.SentOwner, error) {
	if route.Owner.In != routing.PartBody {
		values, err := url.ParseQuery(query)
		if err != nil {
			return nil, core.Errorf(apicode.InvalidInput, "the query cannot be read: %v", err)
		}
		return route.Owner.InQuery(values)
	}
	members, err := core.BodyMembers(body)
	if err != nil {
		return nil, err
	}
	return route.Owner.InMembers(func(yield func(string, json.RawMessage) bool) {
		for _, member := range members {
			if !yield(member.Name, member.Value) {
				return
			}
		}
	})
}

func (s *Server) decideOwner(
	ctx context.Context, q core.Queryer, route *core.ApiRoute, path core.PathValues, by ownerCaller, sent routing.SentOwner,
) (routing.DecidedOwner, error) {
	method, pattern := route.CalledAddress()
	if sent.FullMembersOnly {
		if err := core.FullMemberRefusal(method+" "+pattern+" with "+sent.Name+" is served to no restricted member", by.viewer); err != nil {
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
		return owner, requestkit.OtherSessionRefusal(by.proved, method, pattern, sent.Value)
	}
	id, err := s.wholeOwnerID(ctx, q, by, sent)
	if err != nil {
		return routing.DecidedOwner{}, err
	}
	scoped := writes && by.project.Tied()
	if scoped {
		apiaccess.HoldListedProject(ctx, by.actor.Credential, by.viewer, by.project.Key())
	}
	row, err := sightkit.ReadOwnerRow(asof.WithoutCut(ctx), q, sent.Of, id, by.viewer)
	if err != nil {
		return routing.DecidedOwner{}, err
	}
	if scoped {
		err = s.ownerScopeRefusal(ctx, q, route, path, by, row)
	} else if !row.Sees {
		err = ownerNotFound(sent.Of)
	}
	owner.ID, owner.Project = row.ID, row.Project
	return owner, err
}

func (s *Server) ownerScopeRefusal(ctx context.Context, q core.Queryer, route *core.ApiRoute, path core.PathValues, by ownerCaller, row sightkit.OwnerRow) error {
	ofProject := *route
	ofProject.Scope = routing.ScopeProject
	ofProject.Hooks.Project = func(context.Context, routing.PathValues) (string, bool, error) { return row.Project, row.Private, nil }
	viewer := func(context.Context) (model.Viewer, error) { return by.viewer, nil }
	return s.projectScopeRefusal(ctx, q, by.project, by.actor.Credential, viewer, &ofProject, path)
}

func (s *Server) wholeOwnerID(ctx context.Context, q core.Queryer, by ownerCaller, sent routing.SentOwner) (string, error) {
	kind := core.SightRows[sent.Of].Kind
	if kind == "" || !mentions.IsIDPrefix(sent.Value) {
		return sent.Value, nil
	}
	viewer := refs.Viewer{Human: by.human, Session: by.session, Origins: s.Deps.Origins, Projects: by.viewer, Documents: true}
	if access.SeesEveryRow(by.viewer) {
		viewer.Projects = *model.ServerViewer
	}
	whole, err := s.WholeID(ctx, q, kind, refs.Scope{}, sent.Value, by.actor, viewer)
	if err == nil && whole == "" {
		err = ownerNotFound(sent.Of)
	}
	return whole, err
}

func ownerNotFound(of routing.ProjectPath) error {
	code, message := apiaccess.SightNotFound(of, &routing.IDRoute{Kind: "ask", NotFound: apicode.AskNotFound})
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
		case holdsOwnerRow(key.Of):
			code, _ := apiaccess.SightNotFound(key.Of, &routing.IDRoute{Kind: "ask", NotFound: apicode.AskNotFound})
			codes = append(codes, code)
			if core.SightRows[key.Of].Kind != "" {
				codes = append(codes, apicode.IDAmbiguous)
			}
			if policy.Scope == routing.ScopeOwner {
				codes = append(codes, apicode.ProjectScope)
			}
		case key.Of == routing.ProjectPathSession && policy.Scope == routing.ScopeOwner:
			codes = append(codes, apicode.SessionScope)
		}
	}
	return codes
}

func holdsOwnerRow(of routing.ProjectPath) bool {
	return of != routing.ProjectPathNone && of != routing.ProjectPathSession
}

// OwnerRowAlwaysHeld reports whether each request that route admits names a thing that GateOwner holds
// its caller to, so that what the route answers about that thing can be given again.
func OwnerRowAlwaysHeld(route core.ApiRoute) bool {
	return route.Owner.Stated() && !route.Owner.OrNone &&
		!slices.ContainsFunc(route.Owner.Keys, func(key routing.OwnerKey) bool { return !holdsOwnerRow(key.Of) })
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
	each := !slices.ContainsFunc(route.Owner.Keys, func(key routing.OwnerKey) bool { return key.Of == routing.ProjectPathNone })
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
		{route.Owner.Stated() && route.Decoded(), "it states owner keys, and the server's own decoder reads its request"},
		{route.Owner.In == routing.PartBody && (reads || route.Body.Kind != routing.BodyJSON), "its owner keys stand in a JSON body, which it does not take"},
	} {
		if fault.held {
			faults = append(faults, name+fault.why)
		}
	}
	for _, fault := range ownerKeysWithoutField(route) {
		faults = append(faults, name+fault)
	}
	return faults
}

func ownerKeysWithoutField(route core.ApiRoute) []string {
	owner, texts := route.Owner, map[string]bool{}
	declare := func(name string, of reflect.Type) {
		if of.Kind() == reflect.Pointer {
			of = of.Elem()
		}
		texts[name] = of.Kind() == reflect.String
	}
	switch {
	case owner.In == routing.PartQuery && route.Query != nil:
		for _, field := range reflect.VisibleFields(reflect.TypeOf(route.Query)) {
			key, _, _ := strings.Cut(field.Tag.Get("query"), ",")
			declare(key, field.Type)
		}
	case owner.In == routing.PartBody && route.Body.Type != nil:
		wirekit.EachDeclaredMember(reflect.TypeOf(route.Body.Type), declare)
	}
	var faults []string
	for _, key := range owner.Keys {
		text, declared := texts[key.Name]
		switch {
		case !declared:
			faults = append(faults, fmt.Sprintf("its owner key %s is no field of its %s", key.Name, owner.In))
		case !text && (!key.HandlerChecks || owner.In == routing.PartBody):
			faults = append(faults, fmt.Sprintf("its owner key %s holds no single text in its %s", key.Name, owner.In))
		}
	}
	return faults
}
