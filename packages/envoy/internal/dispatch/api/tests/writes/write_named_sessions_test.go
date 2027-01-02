//go:build testhooks

package writes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
	each.state = named.state
	each.want = func(apitest.CredentialClass) apitest.CallWant { return named.want }
	rig.class.Acting = false
	if named.session != "" {
		each.added = map[string]any{"actor": apitest.NamedSession(named.session)}
	}
	rig.Run(t, each)
}

func TestAnIssueWriteHoldsItsSessionToItsPerson(t *testing.T) {
	t.Parallel()
	base := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	rig := writeMatrixRig{WriteRig: base, class: base.Class(t, "writing-personal")}
	proveWriteSessions(t, base)
	for _, named := range writeNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			rig.runNaming(t, writeMatrixCase{tool: "dispatch_issue_update", targets: map[string]string{"issue": apitest.WriteIssueTitled},
				arguments: map[string]any{"title": "Renamed naming " + named.state}}, named)
		})
	}
}

func TestACloseHoldsTheSessionThatActsForAPersonToThatPerson(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["asks"], "writing-personal")
	proveWriteSessions(t, rig.WriteRig)
	asks := map[string]string{apitest.BrokerTestSession: matrixAskResolveActor, apitest.SessionPersonOtherSession: matrixAskResolveSession, apitest.SessionPersonUnprovedID: matrixAskResolveOpen, "": matrixAskResolveBlank}
	for _, named := range writeNamedSessions {
		t.Run(named.state, func(t *testing.T) {
			arguments := map[string]any{"kind": "resolved", "reason": "The person settled the question."}
			resolve := writeMatrixCase{tool: "dispatch_resolve_ask", lookup: matrixAskBy(asks[named.session]), arguments: arguments}
			ask := rig.targets(t, resolve)["ask"]
			rig.runNaming(t, resolve, named)
			if named.want.Code != "" {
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
func TestARestoreRefusesAnotherPersonsSessionBeforeAMissingDocument(t *testing.T) {
	t.Parallel()
	base := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	class := base.Class(t, "writing-personal")
	leaveNoPrivateProject(t, base)
	proveWriteSessions(t, base)
	unread := apitest.CallAnswers(http.StatusNotFound, "ARTIFACT_NOT_FOUND")
	for _, named := range []writeNamedSession{
		{"own-session", apitest.BrokerTestSession, unread},
		{"session-of-another-person", apitest.SessionPersonOtherSession, apitest.CallRefused("ACTOR_SESSION_MISMATCH")},
	} {
		t.Run(named.state, func(t *testing.T) {
			call := base.SendCall(t, class, http.MethodPost, "/api/v2/artifacts/{id}/restores",
				"/api/v2/artifacts/"+writeMissingID+"/restores", map[string]any{"actor": apitest.NamedSession(named.session)})
			apitest.RequireCall(t, "a restore of a missing document by "+named.state, call, named.want)
		})
	}
}

// A personal token proves no session and so has no follower route, so the path
// always names the caller's own. That session is another person's only where another process tied
// it since this one last did.
func TestAFollowHoldsItsPathsSessionToItsPerson(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["asks"], "person-broker")
	proveWriteSessions(t, rig.WriteRig)
	follow := writeMatrixCase{tool: "dispatch_follow", lookup: matrixAskBy(matrixAskFollow)}
	targets := rig.targets(t, follow)
	other := writeNamedSession{"actor-of-another-session", apitest.SessionPersonUnprovedID, apitest.CallRefused("ACTOR_SESSION_MISMATCH")}
	refusals := map[string]string{}
	for _, person := range []string{apitest.BrokerTestPerson, apitest.SessionPersonOther} {
		if _, err := access.TieSession(t.Context(), rig.Database.Pool, apitest.BrokerTestSession, person, access.ProofHeld); err != nil {
			t.Fatalf("another process ties %s to %s: %v", apitest.BrokerTestSession, person, err)
		}
		t.Run("path-session-of-"+person, func(t *testing.T) {
			rig.runNaming(t, follow, other)
			rig.runNaming(t, follow, writeNamedSession{"no-actor-session", "", apitest.CallTaken()})
		})
		call := rig.MakeCall(t, rig.class, follow.tool, callArguments(targets, nil), map[string]any{"actor": apitest.NamedSession(other.session)})
		refusals[person] = call.Body
	}
	if refusals[apitest.BrokerTestPerson] == refusals[apitest.SessionPersonOther] {
		t.Errorf("the route refuses both follows with %q, so whose the path's session is decided neither", refusals[apitest.BrokerTestPerson])
	}
}

func TestAnUnchangedAnswerHoldsItsSessionToItsPerson(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["asks"], "writing-personal")
	proveWriteSessions(t, rig.WriteRig)
	for state, write := range map[string]struct {
		question string
		body     map[string]any
	}{
		"answered": {matrixAskResolveOpen, map[string]any{"text": "The person settled it.", "expected_edited_at": nil}},
		"declined": {matrixAskResolveActor, map[string]any{"reason": "The person needs no answer."}},
	} {
		t.Run(state, func(t *testing.T) {
			ask := rig.RowID(t, matrixAskBy(write.question)["ask"])
			answered := func(session string) apitest.CallResult {
				t.Helper()
				return rig.SendCall(t, rig.class, http.MethodPut, "/api/v2/asks/{id}/state", "/api/v2/asks/"+ask+"/state",
					mergeMap(write.body, map[string]any{"state": state, "actor": apitest.NamedSession(session)}))
			}
			apitest.RequireCall(t, "the first write", answered(apitest.BrokerTestSession), apitest.CallTaken())
			for _, named := range writeNamedSessions {
				if named.session == "" {
					continue
				}
				t.Run(named.state, func(t *testing.T) {
					apitest.RequireCall(t, "the unchanged repeat", answered(named.session), named.want)
				})
			}
		})
	}
}
