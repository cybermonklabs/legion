package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// pathValues is what a rule reads of a path: each wildcard's value by name. A write's
// *http.Request meets it as it stands, and a planned step's stepPath meets it too, so a write and
// a capability check hand one predicate the same values.
type pathValues interface {
	PathValue(name string) string
}

// stepPath is a planned step's path: each wildcard of its route's pattern by name, the whole value
// the call's path fills it with.
type stepPath map[string]string

// PathValue is the value of the wildcard name, "" for one the path does not fill.
func (path stepPath) PathValue(name string) string {
	return path[name]
}

// ruleCaller is what the capability route reads of its caller, resolved once before its
// transaction opens (callerOf), as every route resolves its caller: the actor optionalActor
// resolves and whether it is a person at a browser, its credential, whether that credential is a
// broker-issued token that resolved (brokerCredentialActor), the one project it names
// (callerProject) and the session it proved (callerSession). viewer, the projects the credential
// reads now, is read on the check's transaction (withViewer), so every read of the check is in it.
type ruleCaller struct {
	actor      model.Actor
	human      bool
	credential *model.Credential
	broker     bool
	project    string
	session    string
	viewer     model.Viewer
}

// personPod reports whether the caller's credential is a token the secrets broker minted for a
// person's pod (model.Credential.PersonPod), as personPodRequest reads it for a route's handler.
func (caller ruleCaller) personPod() bool {
	return caller.credential != nil && caller.credential.PersonPod
}

// delegated reports whether the caller's credential is a delegated token
// (model.Credential.Delegated), as delegatedRequest reads it for a route's layers.
func (caller ruleCaller) delegated() bool {
	return caller.credential != nil && caller.credential.Delegated
}

// callerOf resolves r's caller once, carrying it on the request each helper below reads, so a
// broker-issued token's proof is presented once however many of them ask (withResolvedCaller).
// A caller that does not resolve is its error, which the route answers as every route does.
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

// withViewer is caller with the projects its credential reads now, read on q as viewerOf reads
// them on the pool: today's, whatever cut the request reads at.
func (caller ruleCaller) withViewer(ctx context.Context, q queryer) (ruleCaller, error) {
	viewer, err := access.Resolve(asof.WithoutCut(ctx), q, caller.actor)
	if err != nil {
		return ruleCaller{}, err
	}
	caller.viewer = viewer
	return caller, nil
}

// readsProjects answers the projects withViewer read, in the form of the reader a predicate asks
// only where it needs them (projectScopeRefusal, closedOwnerRefusal).
func (caller ruleCaller) readsProjects(context.Context) (model.Viewer, error) {
	return caller.viewer, nil
}

// ruleStep is one step as its judge reads it: its route, its path with each wildcard's whole value
// once the prefix layer's rule has resolved it (resolveStepPrefixes), and its body as the decoder
// read it, nil for a route the decoder does not read. A write builds none: each predicate takes
// only the values it reads.
type ruleStep struct {
	route   *apiRoute
	path    pathValues
	decoded *v2Request
}

// memberSent reports whether the step's body names member. A client sends a check no prose, so a
// rule over a member the step leaves out is judged as the call that sends it may pass it, or named
// at-call where the rule reads the member.
func (step ruleStep) memberSent(member string) bool {
	_, sent := step.decoded.members[member]
	return sent
}

// stepActingPerson is the person actingPerson resolves for caller on step: its refusal of a
// credential without the person scope (routeScopeRefusal), then the person it acts for, held to
// the session parameter the step sends (actingPersonOf).
func stepActingPerson(caller ruleCaller, step ruleStep) (model.Actor, error) {
	if err := routeScopeRefusal(caller.credential, routeScopeSet{model.ScopePerson}); err != nil {
		return model.Actor{}, err
	}
	return actingPersonOf(caller.actor, step.decoded.sessionSent())
}
