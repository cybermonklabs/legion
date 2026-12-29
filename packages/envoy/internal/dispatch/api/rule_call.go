package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

func (caller ruleCaller) writing(actor model.Actor) issueWriter {
	return issueWriter{actor: actor, credential: caller.credential, caller: caller.actor, callerProject: caller.project}
}

func (s *server) callerOf(r *http.Request) (ruleCaller, error) {
	actor, human, ok := admittedCallerOf(r)
	if !ok {
		return ruleCaller{}, errNoAdmittedCaller
	}
	caller := ruleCaller{actor: actor, human: human, credential: actor.Credential}
	var err error
	if _, caller.broker, err = s.brokerCredentialActor(r); err != nil {
		return ruleCaller{}, err
	}
	if caller.project, _, err = s.callerProject(r); err != nil {
		return ruleCaller{}, err
	}
	if caller.session, _, err = s.callerSession(r); err != nil {
		return ruleCaller{}, err
	}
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
	route    *apiRoute
	path     pathValues
	sentPath string
	body     []byte
	decoded  *v2Request
	// file says the call sends a file of the caller's, which the check never sees.
	file     bool
	standIns []standIn
	linked   refs.Scope
}

func (step *ruleStep) send(standIn, value string) {
	filled := stepPath{}
	for _, name := range PatternWildcards(step.route.Pattern) {
		filled[name] = strings.ReplaceAll(step.path.PathValue(name), standIn, value)
	}
	step.path, step.sentPath = filled, strings.ReplaceAll(step.sentPath, standIn, value)
	step.body = bytes.ReplaceAll(step.body, []byte(standIn), []byte(value))
}

func (step *ruleStep) leavePath(answer capabilityStepAnswer) {
	held := newStandIn(standIn{pending: answer})
	step.standIns, step.sentPath = append(slices.Clip(step.standIns), held), held.id
}

// pending is the answer of the first stand-in that the step still sends, nil where it sends none.
func (step *ruleStep) pending() *capabilityStepAnswer {
	for index := range step.standIns {
		if id := step.standIns[index].id; strings.Contains(step.sentPath, id) || bytes.Contains(step.body, []byte(id)) {
			return &step.standIns[index].pending
		}
	}
	return nil
}

func (step *ruleStep) longValue(human bool) *longValue {
	var body any
	if step.decoded != nil {
		body = step.decoded.body
	}
	return longValueOf(step.route.Method+" "+step.route.Pattern, step.path, body, human)
}

// knownPath is the path of the step's call, "" while it holds a stand-in for anything but an id
// that the request itself gives.
func (step *ruleStep) knownPath() string {
	path := step.sentPath
	for _, held := range step.standIns {
		if held.names != nil && isDocumentID(held.names.document) {
			path = strings.ReplaceAll(path, held.id, held.names.document)
		}
		if strings.Contains(path, held.id) {
			return ""
		}
	}
	return path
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

func stepActingPerson(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (model.Actor, error) {
	if err := routeScopeRefusal(caller.credential, routeScopeSet{model.ScopePerson}); err != nil {
		return model.Actor{}, err
	}
	return actingPersonOf(ctx, q, caller.actor, step.decoded.sessionSent())
}
