//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// callersOnPrivate are the callers every mount is sent on a server whose projects are private, with
// read-only on every GET, and callersOnPublic those it is sent on one whose projects are public.
// They tell each mount's rule from every kind of rule that any caller of capturedCallers tells it
// from (tellsTheRule). session-none and service-account-unlisted tell no two rules apart: no other
// test sends every route a live credential that Dispatch admits nowhere.
var (
	callersOnPrivate = []string{"none", "cookie", "shared", "personal-person-approve", "service-only", "account-entry", "approve-only",
		"daemon-other", "service-account-listed", "restricted", "daemon", "session-none", "service-account-unlisted"}
	callersOnPublic = []string{"shared", "personal-person", "job", "account-entry", "restricted"}
)

// callerWholeMounts are sent every caller, as the first mount of each kind of rule is
// (deployedCallerMounts): on each a caller outside the lists above is answered as none of theirs is.
var callerWholeMounts = []string{
	// Another full member of the deployment is no owner of the project.
	"PUT /api/v1/projects/{key}/access",
	"PUT /api/v2/projects/{key}/access",
	"PUT /api/v1/projects/{key}/access/persons/{email}",
	"PUT /api/v2/projects/{key}/access/persons/{email}",
	"DELETE /api/v1/projects/{key}/access/persons/{email}",
	"DELETE /api/v2/projects/{key}/access/persons/{email}",
	// A full member who does not see the private project is told that it does not exist.
	"PUT /api/v1/projects/{key}/default-repository",
	"PUT /api/v1/projects/{key}/legion/daemon",
	"PUT /api/v2/projects/{key}/legion/daemon",
	"DELETE /api/v1/projects/{key}/legion/daemon",
	"DELETE /api/v2/projects/{key}/legion/daemon",
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"GET /api/v1/agents/{session_id}/answers",
	"GET /api/v2/agents/{session_id}/answers",
	"PATCH /api/v2/me/marks",
	"POST /api/v2/going-runs",
	// They admit the session that the request names, on its own token, and no other caller.
	"POST /api/v2/agents/{session_id}/artifacts",
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report",
	"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text",
	"PUT /api/v2/issues/{key}/runs/{run}/reports",
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement",
	// It admits a token that reports results, and no other caller.
	"POST /api/v2/projects/{key}/spec-check-results",
	// The project's daemon sees the item only after the item's session has proven the project with its
	// own token.
	"GET /api/v1/agents/{session_id}/artifacts/{slug}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept",
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state",
	"POST /api/v2/messages/{id}/replies",
	// A person who is no administrator approves.
	"POST /api/v1/artifacts/{id}/reviews",
	"POST /api/v2/artifacts/{id}/reviews",
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews",
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
	// Their handlers judge the caller by what the request names (callerValueChecks).
	"POST /api/v1/issues/{key}/nodes/{id}/settle",
	"PUT /api/v2/credential-requests/{id}/state",
	// The approve-only gate reads the kind of an ask that its token sees.
	"POST /api/v1/asks/{id}/answer",
	"PUT /api/v2/asks/{id}/state",
	// A token with a cut searches only what the index held at the cut.
	"GET /api/v1/search",
	"GET /api/v1/search/results",
}

// deployedCallerMounts are the mounts that the matrix sends, each marked whole where it is sent every
// caller. Only a build for tests mounts the others, so no caller of a deployment reaches them.
func deployedCallerMounts(mounts []callerfixture.CallerMount) []callerfixture.CallerMount {
	deployed := slices.DeleteFunc(slices.Clone(mounts), func(mount callerfixture.CallerMount) bool { return mount.Hook })
	kinds := map[routing.CallerKind]bool{}
	for at, mount := range deployed {
		kind := callerMountRule(mount).Kind
		deployed[at].Whole = !kinds[kind] || mount.Socket || slices.Contains(callerWholeMounts, mount.Name())
		kinds[kind] = true
	}
	return deployed
}

// callerSentTo says whether the server sends the mount this caller.
func callerSentTo(kind callerfixture.CapturedCaller, server callerfixture.CallerServer, mount callerfixture.CallerMount) bool {
	switch {
	case kind.Only != nil:
		return slices.Contains(kind.Only, mount.Name())
	case mount.Whole || server.IssueCreateScope:
		return true
	case server.Public:
		return slices.Contains(callersOnPublic, kind.Id)
	case kind.Id == "read-only":
		return mount.Method == http.MethodGet
	}
	return slices.Contains(callersOnPrivate, kind.Id)
}

const passTold = "pass (f): a route given another kind's rule answers a caller it is sent otherwise, where it answers any caller otherwise"

type callerKinds struct{ own, other routing.CallerKind }

func callerRulesOf(mounts []callerfixture.CallerMount) []routing.Caller {
	var rules []routing.Caller
	for _, mount := range mounts {
		rule := callerMountRule(mount)
		if !slices.ContainsFunc(rules, func(held routing.Caller) bool { return held.Kind == rule.Kind }) {
			rules = append(rules, rule)
		}
	}
	return rules
}

// tellsTheRule gives the mount's route the rule of each other kind that Register takes on it, and
// asks the router what it then answers. Where that is another answer than the route's own to any
// caller, it must be one to a caller the mount is sent. The callers that a server of public
// projects sends are asked while the mount's projects are public, so a mount's private world alone
// asks for both.
func (run *callerRun) tellsTheRule(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) {
	t.Helper()
	own := callerMountRule(mount)
	others := slices.DeleteFunc(slices.Clone(run.rules), func(rule routing.Caller) bool {
		route := mount.Route
		route.Caller = rule
		return rule.Kind == own.Kind || len(usecases.CallerRuleRefusalsForTest([]core.ApiRouteForTest{route}, nil)) > 0
	})
	for _, asked := range []struct{ sent, public bool }{{sent: true}, {sent: true, public: true}, {public: true}, {}} {
		if len(others) == 0 {
			break
		}
		callerShowProjects(t, w, built.Target.Projects, asked.public)
		callers := slices.DeleteFunc(slices.Clone(callerfixture.CapturedCallers), func(kind callerfixture.CapturedCaller) bool {
			return kind.Only != nil && !slices.Contains(kind.Only, mount.Name()) || callerSentTo(kind, callerfixture.CallerServer{Public: asked.public}, mount) != asked.sent
		})
		answers := map[string]string{}
		others = slices.DeleteFunc(others, func(rule routing.Caller) bool {
			kinds := callerKinds{own.Kind, rule.Kind}
			// The caller that told these two kinds apart on the last mount mostly does on this one.
			if at := slices.IndexFunc(callers, func(kind callerfixture.CapturedCaller) bool { return kind.Id == run.told[kinds] }); at > 0 {
				callers[0], callers[at] = callers[at], callers[0]
			}
			for _, kind := range callers {
				if _, ok := answers[kind.Id]; !ok {
					answers[kind.Id] = callerAnswersUnder(t, w, mount, own, kind, built)
				}
				other := callerAnswersUnder(t, w, mount, rule, kind, built)
				if other == answers[kind.Id] {
					continue
				}
				run.told[kinds] = kind.Id
				if asked.sent {
					run.Count(passTold, "told by "+kind.Id)
				} else {
					run.Fail(passTold, "%s is %s, and were it %s no caller it is sent would be answered otherwise, while %s, on a server with %s, would be: %s in place of %s. Name the mount in callerWholeMounts",
						mount.Name(), requestkit.CallerKindNameForTest(own.Kind), requestkit.CallerKindNameForTest(rule.Kind), kind.Id,
						callerfixture.CallerServer{Public: asked.public}, other, answers[kind.Id])
				}
				return true
			}
			return false
		})
	}
	callerShowProjects(t, w, built.Target.Projects, false)
	for _, rule := range others {
		run.Count(passTold, fmt.Sprintf("told by no caller: %s, which is %s, from %s", mount.Name(), requestkit.CallerKindNameForTest(own.Kind), requestkit.CallerKindNameForTest(rule.Kind)))
	}
}

func callerAnswersUnder(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, rule routing.Caller, kind callerfixture.CapturedCaller, built callerfixture.CallerBuilt) (answer string) {
	t.Helper()
	selected, bound := w.ForCaller(t, mount, kind)
	bound.Route.Caller = rule
	request := kind.Present(t, selected, callerSendRekeyed(callerReleaseProof(t, mount, kind, built.Send)), built.Target)
	if rule.Kind != callerMountRule(mount).Kind {
		// The mount's row declares the refusals of its own rule alone.
		ctx, forget := apitest.UnrecordedRoutePolicyViolations(request.Context())
		request = request.WithContext(ctx)
		defer forget()
		// A rule that reads a body the route does not take panics, so the route would not answer.
		defer func() {
			if recovered := recover(); recovered != nil {
				answer = fmt.Sprint("a panic: ", recovered)
			}
		}()
	}
	reply, ran := selected.Probe(t, bound, request)
	if ran > 0 {
		return "its handler's"
	}
	return reply.String()
}

func callerShowProjects(t *testing.T, w *callerfixture.CallerWorld, keys []string, public bool) {
	t.Helper()
	visibility := model.ProjectPrivate
	if public {
		visibility = model.ProjectPublic
	}
	if _, err := w.Database.Pool.Exec(context.Background(), `update projects set visibility = $1 where key = any($2) and visibility <> $1`, visibility, keys); err != nil {
		t.Fatalf("make the projects %v %s: %v", keys, visibility, err)
	}
}
