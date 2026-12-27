package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type pathValues interface {
	PathValue(name string) string
}

type stepPath map[string]string

// PathValue is the value of the wildcard name, "" for one the path does not fill.
func (path stepPath) PathValue(name string) string {
	return path[name]
}

type ruleCaller struct {
	actor      model.Actor
	human      bool
	credential *model.Credential
	broker     bool
	project    string
	session    string
	viewer     model.Viewer
}

func (caller ruleCaller) personPod() bool {
	return caller.credential != nil && caller.credential.PersonPod
}

func (caller ruleCaller) delegated() bool {
	return caller.credential != nil && caller.credential.Delegated
}

func (s *server) callerOf(r *http.Request) (ruleCaller, error) {
	r = s.withResolvedCaller(r)
	actor, human, err := s.optionalActor(r)
	if err != nil {
		return ruleCaller{}, err
	}
	caller := ruleCaller{actor: actor, human: human, credential: actor.Credential}
	_, caller.broker = s.brokerCredentialActor(r)
	caller.project, _ = s.callerProject(r)
	caller.session, _ = s.callerSession(r)
	return caller, nil
}

func (caller ruleCaller) withViewer(ctx context.Context, q queryer) (ruleCaller, error) {
	viewer, err := access.Resolve(asof.WithoutCut(ctx), q, caller.actor)
	if err != nil {
		return ruleCaller{}, err
	}
	caller.viewer = viewer
	return caller, nil
}

func (caller ruleCaller) readsProjects(context.Context) (model.Viewer, error) {
	return caller.viewer, nil
}

type ruleStep struct {
	route   *apiRoute
	path    pathValues
	decoded *v2Request
}

func (step ruleStep) memberSent(member string) bool {
	parent, child, nested := strings.Cut(member, ".")
	value, sent := step.decoded.members[parent]
	if !sent || !nested {
		return sent
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(value, &members) != nil {
		return false
	}
	_, sent = members[child]
	return sent
}

func (step ruleStep) leftOutRefusal(err error) *apiError {
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.input == "" || step.decoded == nil || step.decoded.body == nil || step.memberSent(refusal.input) {
		return nil
	}
	if member, _, _ := strings.Cut(refusal.input, "."); !declaresMember(membersDeclaredBy(reflect.TypeOf(step.decoded.body)), member) {
		return nil
	}
	return refusal
}

func stepActingPerson(caller ruleCaller, step ruleStep) (model.Actor, error) {
	if err := routeScopeRefusal(caller.credential, routeScopeSet{model.ScopePerson}); err != nil {
		return model.Actor{}, err
	}
	return actingPersonOf(caller.actor, step.decoded.sessionSent())
}
