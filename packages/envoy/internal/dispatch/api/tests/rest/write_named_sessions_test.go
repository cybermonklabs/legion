//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type writeNamedSession struct {
	state, session string
	want           apitest.CallWant
}

var writeNamedSessions = []writeNamedSession{
	{"own-session", apitest.BrokerTestSession, apitest.CallTaken()},
	{"session-of-another-person", apitest.SessionPersonOtherSession, apitest.CallRefused("ACTOR_SESSION_MISMATCH")},
	{"session-no-broker-token-proved", apitest.SessionPersonUnprovedID, apitest.CallTaken()},
	{"no-actor-session", "", apitest.CallRefused("ACTOR_KIND")},
}

func proveWriteSessions(t *testing.T, rig testserver.WriteRig) {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	for session, person := range map[string]string{apitest.BrokerTestSession: apitest.BrokerTestPerson, apitest.SessionPersonOtherSession: apitest.SessionPersonOther} {
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Session, answer.Person = session, person
		token := "broker-token-of-" + session
		rig.Broker.Says(token, answer)
		apitest.WantStatus(t, person+"'s broker token proves "+session,
			rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)), http.StatusOK)
		if ties := apitest.CountRows(t, rig.Database, `select count(*) from session_owners where session_id = $1 and login = $2`, session, person); ties != 1 {
			t.Fatalf("%d rows tie %s to %s, want one", ties, session, person)
		}
	}
}

func (rig writeMatrixRig) runNaming(t *testing.T, each writeMatrixCase, named writeNamedSession) {
	t.Helper()
	each.state, each.traced = named.state, true
	each.want = func(apitest.CredentialClass) apitest.CallWant { return named.want }
	rig.class.Acting = false
	if named.session != "" {
		actor := map[string]any{"actor": apitest.NamedSession(named.session)}
		each.policy, each.added = mergeMap(each.policy, actor), actor
	}
	rig.Run(t, each)
}

func TestACheckHoldsAnIssueWritersSessionToItsPersonAsTheWriteDoes(t *testing.T) {
	t.Parallel()
	base := testserver.NewWriteRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	rig := writeMatrixRig{WriteRig: base, class: base.Class(t, "writing-personal")}
	proveWriteSessions(t, base)
	for _, named := range writeNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			targets, policy := titleUpdate(apitest.WriteIssueTitled, "Renamed naming "+named.state)
			rig.runNaming(t, writeMatrixCase{tool: "dispatch_issue_update", targets: targets, policy: policy}, named)
		})
	}
}

func TestACheckHoldsTheSessionThatActsForAPersonToThatPersonAsTheCloseDoes(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["asks"], "writing-personal")
	proveWriteSessions(t, rig.WriteRig)
	asks := map[string]string{apitest.BrokerTestSession: matrixAskResolveActor, apitest.SessionPersonOtherSession: matrixAskResolveSession, apitest.SessionPersonUnprovedID: matrixAskResolveOpen, "": matrixAskResolveBlank}
	for _, named := range writeNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			policy := map[string]any{"kind": "resolved", "reason": "The person settled the question."}
			resolve := writeMatrixCase{tool: "dispatch_resolve_ask", lookup: matrixAskBy(asks[named.session]), policy: policy}
			ask := matrixTargets(t, rig.Check, resolve)["ask"]
			rig.runNaming(t, resolve, named)
			if named.want.Verdict == "denied" {
				apitest.RequireAskState(t, rig.Database, "after the refused close", ask, "open")
				return
			}
			closer := apitest.StoredAskResolution(t, rig.Database, ask).Actor
			apitest.RequirePersonActor(t, "the close's", closer, apitest.BrokerTestPerson)
			if closer.Act == nil || closer.Act.Session != named.session || closer.Act.SessionProven {
				t.Errorf("the close records the act %+v, want the unproved word of %s", closer.Act, named.session)
			}
		})
	}
}

// The sight gate answers a missing document before the handler reads who acts, except while no
// project is private.
func TestACheckRefusesAnotherPersonsSessionBeforeAMissingDocument(t *testing.T) {
	t.Parallel()
	base := testserver.NewWriteRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	rig := writeMatrixRig{WriteRig: base, class: base.Class(t, "writing-personal")}
	leaveNoPrivateProject(t, base)
	proveWriteSessions(t, base)
	restore := writeMatrixCase{tool: "dispatch_artifact_restore", route: "POST /api/v2/artifacts/{id}/restores", targets: map[string]string{"artifact": writeMissingID}}
	unread := targetHidden
	unread.CallCode = "ARTIFACT_NOT_FOUND"
	for _, named := range []writeNamedSession{
		{"own-session", apitest.BrokerTestSession, unread},
		{"session-of-another-person", apitest.SessionPersonOtherSession, apitest.CallRefused("ACTOR_SESSION_MISMATCH")},
	} {
		t.Run(named.state, func(t *testing.T) {
			rig.runNaming(t, restore, named)
		})
	}
}

// A check chooses no follower route for a personal token, which proves no session, so the path
// always names the caller's own. That session is another person's only where another process tied
// it since this one last did.
func TestACheckHoldsAFollowersPathSessionToItsPersonAsTheFollowDoes(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["asks"], "person-broker")
	proveWriteSessions(t, rig.WriteRig)
	follow := writeMatrixCase{tool: "dispatch_follow", lookup: matrixAskBy(matrixAskFollow)}
	targets := matrixTargets(t, rig.Check, follow)
	other := writeNamedSession{"actor-of-another-session", apitest.SessionPersonUnprovedID, apitest.CallRefused("ACTOR_SESSION_MISMATCH")}
	refusals := map[string]string{}
	for _, person := range []string{apitest.BrokerTestPerson, apitest.SessionPersonOther} {
		if err := access.TieSession(t.Context(), rig.Database.Pool, apitest.BrokerTestSession, person); err != nil {
			t.Fatalf("another process ties %s to %s: %v", apitest.BrokerTestSession, person, err)
		}
		t.Run("path-session-of-"+person, func(t *testing.T) {
			rig.runNaming(t, follow, other)
			rig.runNaming(t, follow, writeNamedSession{"no-actor-session", "", apitest.CallTaken()})
		})
		answer := rig.Ask(t, rig.class, follow.tool, targets, map[string]any{"actor": apitest.NamedSession(other.session)}).Answer
		refusals[person] = apitest.OneStep(t, "a follow for "+person+"'s session", answer).Message
	}
	if refusals[apitest.BrokerTestPerson] == refusals[apitest.SessionPersonOther] {
		t.Errorf("the check refuses both follows with %q, so whose the path's session is decided neither", refusals[apitest.BrokerTestPerson])
	}
}

func TestACheckHoldsAnUnchangedAnswersSessionToItsPersonAsTheRepeatDoes(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["asks"], "writing-personal")
	proveWriteSessions(t, rig.WriteRig)
	const pattern = "/api/v2/asks/{id}/state"
	route := api.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Served), http.MethodPut, pattern)
	for state, write := range map[string]struct {
		question string
		body     map[string]any
	}{
		"answered": {matrixAskResolveOpen, map[string]any{"text": "The person settled it.", "expected_edited_at": nil}},
		"declined": {matrixAskResolveActor, map[string]any{"reason": "The person needs no answer."}},
	} {
		t.Run(state, func(t *testing.T) {
			ask := matrixTargets(t, rig.Check, writeMatrixCase{tool: state, lookup: matrixAskBy(write.question)})["ask"]
			step := func(session string) api.PlannedStepForTest {
				t.Helper()
				body, err := json.Marshal(mergeMap(write.body, map[string]any{"state": state, "actor": apitest.NamedSession(session)}))
				if err != nil {
					t.Fatal(err)
				}
				return *api.NewPlannedStepForTest(api.PlannedStepFieldsForTest{
					Route: route, Path: strings.Replace(pattern, "{id}", ask, 1), Values: core.StepPathForTest{"id": ask}, Body: body,
				})
			}
			if first := testserver.ServeRawPairCall(t, rig, rig.class, step(apitest.BrokerTestSession)); first.Status != http.StatusOK {
				t.Fatalf("the first write answered %d %s, want 200", first.Status, first.Body)
			}
			for _, named := range writeNamedSessions {
				if named.session == "" {
					continue
				}
				t.Run(named.state, func(t *testing.T) {
					advice := testserver.DirectStepAdvice(t, rig.Check, rig.class, step(named.session))
					if advice.Step.Verdict != named.want.Verdict || advice.Step.Code != named.want.Code {
						t.Errorf("the check answered %+v, want %s", *advice.Step, named.want)
					}
					requireAdviceMatchesCall(t, "the unchanged repeat", advice, testserver.ServeRawPairCall(t, rig.Call, rig.class, step(named.session)))
				})
			}
		})
	}
}
