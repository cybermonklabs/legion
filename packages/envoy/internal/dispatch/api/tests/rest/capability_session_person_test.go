//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

type capabilityNamedSession struct {
	state, session string
	want           apitest.MatrixWant
}

var capabilityNamedSessions = []capabilityNamedSession{
	{"own-session", apitest.BrokerTestSession, apitest.WantAllowed()},
	{"session-of-another-person", apitest.SessionPersonOtherSession, apitest.WantDenied("ACTOR_SESSION_MISMATCH")},
	{"session-no-broker-token-proved", apitest.SessionPersonUnprovedID, apitest.WantAllowed()},
	{"no-actor-session", "", apitest.WantDenied("ACTOR_KIND")},
}

func proveCapabilitySessions(t *testing.T, rig testserver.CapabilityRig) {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	for session, person := range map[string]string{apitest.BrokerTestSession: apitest.BrokerTestPerson, apitest.SessionPersonOtherSession: apitest.SessionPersonOther} {
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Session, answer.Person = session, person
		token := "broker-token-of-" + session
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			twin.Broker.Says(token, answer)
			apitest.WantStatus(t, person+"'s broker token proves "+session,
				twin.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)), http.StatusOK)
			if ties := apitest.CountRows(t, twin.Database, `select count(*) from session_owners where session_id = $1 and login = $2`, session, person); ties != 1 {
				t.Fatalf("%d rows tie %s to %s, want one", ties, session, person)
			}
		}
	}
}

func (rig capabilityMatrixRig) runNaming(t *testing.T, each capabilityMatrixCase, named capabilityNamedSession) {
	t.Helper()
	each.state, each.traced = named.state, true
	each.want = func(apitest.CredentialClass) apitest.MatrixWant { return named.want }
	rig.class.Acting = false
	if named.session != "" {
		actor := map[string]any{"actor": apitest.NamedSession(named.session)}
		each.policy, each.added = mergeMap(each.policy, actor), actor
	}
	rig.Run(t, each)
}

func TestACheckHoldsAnIssueWritersSessionToItsPersonAsTheWriteDoes(t *testing.T) {
	t.Parallel()
	base := testserver.NewCapabilityRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	rig := capabilityMatrixRig{CapabilityRig: base, class: base.Class(t, "writing-personal")}
	proveCapabilitySessions(t, base)
	for _, named := range capabilityNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			targets, policy := titleUpdate(apitest.CapabilityTitled, "Renamed naming "+named.state)
			rig.runNaming(t, capabilityMatrixCase{tool: "dispatch_issue_update", targets: targets, policy: policy}, named)
		})
	}
}

func TestACheckHoldsTheSessionThatActsForAPersonToThatPersonAsTheCloseDoes(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["asks"], "writing-personal")
	proveCapabilitySessions(t, rig.CapabilityRig)
	asks := map[string]string{apitest.BrokerTestSession: matrixAskResolveActor, apitest.SessionPersonOtherSession: matrixAskResolveSession, apitest.SessionPersonUnprovedID: matrixAskResolveOpen, "": matrixAskResolveBlank}
	for _, named := range capabilityNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			policy := map[string]any{"kind": "resolved", "reason": "The person settled the question."}
			resolve := capabilityMatrixCase{tool: "dispatch_resolve_ask", lookup: matrixAskBy(asks[named.session]), policy: policy}
			ask := matrixTargets(t, rig.Check, resolve)["ask"]
			rig.runNaming(t, resolve, named)
			if named.want.Verdict == "denied" {
				apitest.RequireAskState(t, rig.Call.Database, "after the refused close", ask, "open")
				return
			}
			closer := apitest.StoredAskResolution(t, rig.Call.Database, ask).Actor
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
	base := testserver.NewCapabilityRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	rig := capabilityMatrixRig{CapabilityRig: base, class: base.Class(t, "writing-personal")}
	leaveNoPrivateProject(t, base)
	proveCapabilitySessions(t, base)
	restore := capabilityMatrixCase{tool: "dispatch_artifact_restore", route: "POST /api/v2/artifacts/{id}/restores", targets: map[string]string{"artifact": capabilityMissingID}}
	unread := wantTargetHidden()
	unread.CallCode = "ARTIFACT_NOT_FOUND"
	for _, named := range []capabilityNamedSession{
		{"own-session", apitest.BrokerTestSession, unread},
		{"session-of-another-person", apitest.SessionPersonOtherSession, apitest.WantDenied("ACTOR_SESSION_MISMATCH")},
	} {
		t.Run(named.state, func(t *testing.T) {
			rig.runNaming(t, restore, named)
		})
	}
}

// A check chooses no follower route for a personal token, which proves no session, so the path
// always names the caller's own. That session is another person's where another process tied it
// since this one last did, or where the broker says that another person holds its name.
func TestACheckHoldsAFollowersPathSessionToItsPersonAsTheFollowDoes(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["asks"], "person-broker")
	proveCapabilitySessions(t, rig.CapabilityRig)
	follow := capabilityMatrixCase{tool: "dispatch_follow", lookup: matrixAskBy(matrixAskFollow)}
	targets := matrixTargets(t, rig.Check, follow)
	other := capabilityNamedSession{"actor-of-another-session", apitest.SessionPersonUnprovedID, apitest.WantDenied("ACTOR_SESSION_MISMATCH")}
	refusals := map[string]string{}
	for _, person := range []string{apitest.BrokerTestPerson, apitest.SessionPersonOther} {
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			if _, err := access.TieSession(t.Context(), twin.Database.Pool, apitest.BrokerTestSession, person, access.ProofHeld); err != nil {
				t.Fatalf("another process ties %s to %s: %v", apitest.BrokerTestSession, person, err)
			}
		}
		t.Run("path-session-of-"+person, func(t *testing.T) {
			rig.runNaming(t, follow, other)
			rig.runNaming(t, follow, capabilityNamedSession{"no-actor-session", "", apitest.WantAllowed()})
		})
		answer := rig.Ask(t, rig.class, follow.tool, targets, map[string]any{"actor": apitest.NamedSession(other.session)}).Answer
		refusals[person] = apitest.OneStep(t, "a follow for "+person+"'s session", answer).Message
	}
	if refusals[apitest.BrokerTestPerson] == refusals[apitest.SessionPersonOther] {
		t.Errorf("the check refuses both follows with %q, so whose the path's session is decided neither", refusals[apitest.BrokerTestPerson])
	}
}

func TestACheckHoldsAnUnchangedAnswersSessionToItsPersonAsTheRepeatDoes(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["asks"], "writing-personal")
	proveCapabilitySessions(t, rig.CapabilityRig)
	const pattern = "/api/v2/asks/{id}/state"
	route := requestkit.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Check.Served), http.MethodPut, pattern)
	for state, write := range map[string]struct {
		question string
		body     map[string]any
	}{
		"answered": {matrixAskResolveOpen, map[string]any{"text": "The person settled it.", "expected_edited_at": nil}},
		"declined": {matrixAskResolveActor, map[string]any{"reason": "The person needs no answer."}},
	} {
		t.Run(state, func(t *testing.T) {
			ask := matrixTargets(t, rig.Check, capabilityMatrixCase{tool: state, lookup: matrixAskBy(write.question)})["ask"]
			step := func(session string) requestkit.PlannedStepForTest {
				t.Helper()
				body, err := json.Marshal(mergeMap(write.body, map[string]any{"state": state, "actor": apitest.NamedSession(session)}))
				if err != nil {
					t.Fatal(err)
				}
				return *requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{
					Route: route, Path: strings.Replace(pattern, "{id}", ask, 1), Values: core.StepPathForTest{"id": ask}, Body: body,
				})
			}
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				if first := testserver.ServeRawPairCall(t, twin, rig.class, step(apitest.BrokerTestSession)); first.Status != http.StatusOK {
					t.Fatalf("the first write answered %d %s, want 200", first.Status, first.Body)
				}
			}
			for _, named := range capabilityNamedSessions {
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
