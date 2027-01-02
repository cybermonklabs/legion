//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *privacyRig) usedBy(t *testing.T, agent, person, project string) {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-"+agent+"-"+person+"-"+project
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = agent, person, []string{project}
	rig.tokens.Says(token, answer)
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	apitest.WantStatus(t, "a read by "+agent+" with a login of "+project, response, http.StatusOK)
}

func (rig *privacyRig) agentAnswers(t *testing.T, login, agent string) []string {
	t.Helper()
	client := rig.DialBuild(t, "dev", apitest.AsUser(login))
	client.SubscribeAgent(t, "agent", agent)
	got := []string{client.AgentFrame(t, "agent", apiaccess.AgentEventResponderForTest)}
	if got[0] == responding {
		got = append(got, client.AgentFrame(t, "agent", apiaccess.AgentEventReplayForTest))
	}
	rig.source.Publish(agent, agentstream.Frame(vaultFrame))
	if got[0] == responding {
		got = append(got, client.AgentFrame(t, "agent", apiaccess.AgentEventFrameForTest))
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, read := range [][]string{{"cursor"}, {"probe"}, {"probe", "true"}} {
			response := rig.history(t, login, version, agent, read[0], read[1:]...)
			got = append(got, strings.ReplaceAll(fmt.Sprintf("%d %v %s", response.Code, response.Header(), response.Body), agent, "the agent"))
		}
	}
	client.SubscribeAgent(t, "next", absentAgent)
	return append(got, client.AgentFrame(t, "next", apiaccess.AgentEventResponderForTest))
}

func (rig *privacyRig) answersFor(agent string) {
	rig.source.SetReplay(agent, agentstream.Frame(vaultFrame))
	rig.source.SetHistory(agent, "cursor", agentstream.Frame(fmt.Sprintf(`{"v":1,"kind":"history","session_id":%q,"frames":[%s]}`, agent, vaultFrame)))
}

func TestAnAgentThatMovedFromAPrivateProjectToAPublicOneStaysHidden(t *testing.T) {
	t.Parallel()
	const moved = "01a0e090-4848-7473-acc5-0000000000dd"
	rig := newPrivacyRig(t, nil, false)
	rig.answersFor(moved)
	rig.usedBy(t, moved, bob, "VAULT")
	rig.usedBy(t, moved, bob, "OPEN")
	hidden, absent := rig.agentAnswers(t, carol, moved), rig.agentAnswers(t, carol, absentAgent)
	if !slices.Equal(hidden, absent) || hidden[0] != noResponder {
		t.Errorf("the outsider got\n%s\nwant what an absent agent answers\n%s", strings.Join(hidden, "\n"), strings.Join(absent, "\n"))
	}
	if asked, watches := rig.asked.Load(), rig.source.Watches(moved); asked != 0 || watches != 0 {
		t.Errorf("%d history requests and %d watches reached the agent", asked, watches)
	}
	if seen := strings.Join(rig.agentAnswers(t, bob, moved), "\n"); strings.Count(seen, vaultWords) != 4 {
		t.Errorf("the member got\n%s\nwant the replay, the frame and two pages of history", seen)
	}
}

func TestALimitedMemberReadsTheirOwnAgentUntilSomebodyElseUsesIt(t *testing.T) {
	t.Parallel()
	const own = "01a0e090-4848-7473-acc5-0000000000ee"
	rig := newPublicRig(t, nil, false)
	rig.answersFor(own)
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) })
	rig.usedBy(t, own, dave, "OPEN")
	apitest.SeedExec(t, rig.Database, "the agent worked in OPEN", `insert into session_projects (session_id, project_key) values ($1, 'OPEN')`, own)
	if _, err := access.TieSession(t.Context(), rig.Database.Pool, own, dave, access.ProofHeld); err != nil {
		t.Fatal(err)
	}
	if seen := strings.Join(rig.agentAnswers(t, dave, own), "\n"); strings.Count(seen, vaultWords) != 4 {
		t.Errorf("the limited member got of their own agent\n%s\nwant the replay, the frame and two pages of history", seen)
	}
	open := rig.DialBuild(t, "dev", apitest.AsUser(dave))
	rig.openAgentView(t, open, own)
	rig.usedBy(t, own, bob, "OPEN")
	if _, err := access.TieSession(t.Context(), rig.Database.Pool, own, bob, access.ProofHeld); err != nil {
		t.Fatal(err)
	}
	if reason := open.EndedAs(t, "agent"); reason != apiaccess.LiveEndedBehindForTest {
		t.Errorf("the open view ended as %q", reason)
	}
	hidden, absent := rig.agentAnswers(t, dave, own), rig.agentAnswers(t, dave, absentAgent)
	if !slices.Equal(hidden, absent) || hidden[0] != noResponder {
		t.Errorf("once somebody else used the agent, the limited member got\n%s\nwant what an absent agent answers\n%s", strings.Join(hidden, "\n"), strings.Join(absent, "\n"))
	}

	const bobsFirst = "01a0e090-4848-7473-acc5-0000000000ef"
	rig.answersFor(bobsFirst)
	token := apitest.MintPersonalToken(t, rig.Handler, bob, "bob's", nil).Token
	apitest.WantStatus(t, "bob's first use of his agent", apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents/"+bobsFirst+"/answers", nil, token), http.StatusOK)
	rig.usedBy(t, bobsFirst, dave, "OPEN")
	if _, err := access.TieSession(t.Context(), rig.Database.Pool, bobsFirst, dave, access.ProofHeld); err != nil {
		t.Fatal(err)
	}
	if hidden := rig.agentAnswers(t, dave, bobsFirst); !slices.Equal(hidden, absent) {
		t.Errorf("of an agent that bob used before the limited member signed in, the limited member got\n%s\nwant what an absent agent answers\n%s", strings.Join(hidden, "\n"), strings.Join(absent, "\n"))
	}

	const named = "01a0e090-4848-7473-acc5-0000000000f0"
	rig.answersFor(named)
	token = apitest.MintListingToken(t, rig.Handler, dave, "dave's", []string{"OPEN"})
	apitest.WantStatus(t, "a comment of the limited member that names an agent", apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.public+"/comments",
		map[string]any{"body": "A note.", "actor": map[string]any{"kind": "session", "id": named}}, token), http.StatusCreated)
	if hidden := rig.agentAnswers(t, dave, named); !slices.Equal(hidden, absent) {
		t.Errorf("of an agent that only the limited member's own token named, the limited member got\n%s\nwant what an absent agent answers\n%s", strings.Join(hidden, "\n"), strings.Join(absent, "\n"))
	}
}
