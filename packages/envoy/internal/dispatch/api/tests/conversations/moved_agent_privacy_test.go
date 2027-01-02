//go:build testhooks

package conversations_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// TestAnAgentThatOnlyALimitedMembersTokenNamedReadsAsOneThatDoesNotRun names a colleague's running agent, and one that nobody
// has, with a limited member's token. The member reads both alike, and the colleague reads that the first one runs. A claim
// alone stays with the running one: another agent of the member is refused it, and is told nothing of the holder. Of an agent
// that a colleague used before, the member reads no title either. Of the threads with both, the member reads their own alone.
func TestAnAgentThatOnlyALimitedMembersTokenNamedReadsAsOneThatDoesNotRun(t *testing.T) {
	t.Parallel()
	const running, nobodys, used, another = "01a0e090-4848-7473-acc5-0000000000f1", "01a0e090-4848-7473-acc5-0000000000f2", "01a0e090-4848-7473-acc5-0000000000f3", "01a0e090-4848-7473-acc5-0000000000f4"
	listenerURL, listener := testserver.NewFakeListener(t, nil, []map[string]any{{"session_id": running, "title": "Veiled work", "dir": "/srv/veiled", "machine_id": "m1", "last_seen": time.Now().UnixMilli()}})
	rig := newPublicRigWith(t, nil, false, testserver.TestServerOptions{EnvoyURL: listenerURL})
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) })
	token := apitest.MintListingToken(t, rig.Handler, dave, "dave's", []string{"OPEN"})
	claim := func(issue, agent string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{"actor": apitest.NamedSession(agent)}, token)
	}
	type claimed struct {
		State    string
		Takeable bool
	}
	told := func(agent string) (answers map[string][]string, claims map[string]claimed, taken *httptest.ResponseRecorder) {
		t.Helper()
		issue := apitest.CreatedIssue(t, "file an issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": "OPEN", "title": "Issue", "force": true}, bob)).Key
		listener.Mu.Lock()
		listener.Interests[running] = []string{"notifications.dispatch.issue." + issue + ".>"}
		listener.Mu.Unlock()
		apitest.WantStatus(t, "the limited member's token claims the issue as the agent", claim(issue, agent), http.StatusOK)
		apitest.WantStatus(t, "the issue goes to the agent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"route": "session:" + agent}, bob), http.StatusOK)
		answers, claims = map[string][]string{}, map[string]claimed{}
		for _, reader := range []string{bob, dave} {
			body := apitest.WantStatus(t, reader+" reads the issue", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+issue, nil, reader), http.StatusOK)
			titled := strings.Contains(apitest.WantStatus(t, reader+" reads who works on the issue", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+issue+"/collaborators", nil, reader), http.StatusOK).Body.String(), "Quiet work")
			page := apitest.DecodeBody[struct {
				RouteStatus *string `json:"route_status"`
				HolderState *string `json:"holder_state"`
			}](t, body)
			if page.RouteStatus == nil || page.HolderState == nil {
				t.Fatalf("%s reads the issue as %s, want the state of its route and of its claim", reader, body.Body)
			}
			takeable := strings.Contains(apitest.WantStatus(t, reader+" lists the issues that can be taken", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues?project=OPEN&claim=takeable", nil, reader), http.StatusOK).Body.String(), `"`+issue+`"`)
			claims[reader] = claimed{*page.HolderState, takeable}
			answers[reader] = []string{*page.RouteStatus,
				strings.TrimSpace(apitest.WantStatus(t, reader+" reads the subscribers", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+issue+"/subscribers", nil, reader), http.StatusOK).Body.String()),
				strconv.FormatBool(titled)}
		}
		return answers, claims, claim(issue, another)
	}
	of, claims, refused := told(running)
	absent, free, taken := told(nobodys)
	if !slices.Equal(of[dave], absent[dave]) {
		t.Errorf("of a colleague's agent that their token named, the limited member reads %q, want what an agent that nobody has reads as: %q", of[dave], absent[dave])
	}
	if got := strings.Join(of[bob], " "); !strings.HasPrefix(got, model.RouteLive+" ") || !strings.Contains(got, "Veiled work") {
		t.Errorf("the colleague reads %q, want that the agent runs and subscribes", got)
	}
	if want := map[string]claimed{bob: {"live", false}, dave: {model.ClaimHolderUnknown, false}}; !maps.Equal(claims, want) {
		t.Errorf("the claim of a running agent reads as %+v, want %+v", claims, want)
	}
	if want := (claimed{"gone", true}); free[dave] != want || taken.Code != http.StatusOK {
		t.Errorf("the claim of an agent that nobody has reads as %+v to the limited member, and another agent of theirs gets %d for it, want %+v and %d", free[dave], taken.Code, want, http.StatusOK)
	}
	if refusal := apitest.WantStatus(t, "another agent of the limited member claims what the running one holds", refused, http.StatusConflict).Body.String(); !strings.Contains(refusal, "still holds it") || strings.Contains(refusal, "Veiled work") {
		t.Errorf("another agent of the limited member is refused with %s, want that the agent still holds the claim, and no title", refusal)
	}

	apitest.WantStatus(t, "bob's token comments as the agent", apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.public+"/comments",
		map[string]any{"body": "From bob's agent.", "actor": apitest.NamedSession(used)}, apitest.MintPersonalToken(t, rig.Handler, bob, "bob's", nil).Token), http.StatusCreated)
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into session_titles (session_id, title, titled_at) values ($1, 'Quiet work', now())`, used); err != nil {
		t.Fatalf("record the agent's title: %v", err)
	}
	if got, _, _ := told(used); got[dave][2] != "false" || got[bob][2] != "true" {
		t.Errorf("the title of an agent that bob used first: on the limited member's page %s, and on bob's %s; want it on bob's alone", got[dave][2], got[bob][2])
	}

	asked := requireCreatedMessage(t, apitest.PostAgentMessage(t, rig.Handler, running, map[string]any{"body": "For bob's agent.", "delivery": "steer"}, bob)).ID
	const noMessage = "00000000-0000-4000-8000-000000000000"
	for what, answerTo := range map[string]func(message string) *httptest.ResponseRecorder{
		"the limited member": func(message string) *httptest.ResponseRecorder {
			return apitest.PostAgentMessage(t, rig.Handler, running, map[string]any{"body": "And for me?", "delivery": "steer", "in_reply_to": message}, dave)
		},
		"their token as the agent": func(message string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+message+"/reply", map[string]any{"body": "As the agent.", "attempt": 1, "actor": apitest.NamedSession(running)}, token)
		},
		"their token as the agent, in the conversation": func(message string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/"+running+"/messages",
				map[string]any{"body": "As the agent.", "delivery": "steer", "in_reply_to": message, "actor": apitest.NamedSession(running)}, token)
		},
	} {
		got, missing := answerTo(asked), answerTo(noMessage)
		if got.Code < http.StatusBadRequest || got.Code != missing.Code || got.Body.String() != strings.ReplaceAll(missing.Body.String(), noMessage, asked) {
			t.Errorf("%s answers what bob wrote to the agent: %d %s, want the refusal of an answer to a message that does not exist: %d %s", what, got.Code, got.Body, missing.Code, missing.Body)
		}
	}
	for login, body := range map[string]string{dave: "Did you read it?", bob: "Bob asks too."} {
		requireCreatedMessage(t, apitest.PostAgentMessage(t, rig.Handler, nobodys, map[string]any{"body": body, "delivery": "steer"}, login))
	}
	for agent, want := range map[string][]string{running: nil, nobodys: {"Did you read it?"}} {
		var got []string
		for _, thread := range apitest.DecodeBody[[]struct{ Message model.Message }](t, apitest.WantStatus(t, "the limited member reads the agent's threads",
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents/"+agent+"/messages", nil, dave), http.StatusOK)) {
			got = append(got, thread.Message.Body)
		}
		if !slices.Equal(got, want) {
			t.Errorf("of the agent %s, which only their token named, the limited member reads the threads %q, want %q", agent, got, want)
		}
	}
}

func TestALimitedMemberDoesNotLearnWhetherAnAgentThatTheirTokenNamedRunsWhileNoAbsenceIsKnown(t *testing.T) {
	t.Parallel()
	const named, other = "01a0e090-4848-7473-acc5-0000000000f4", "01a0e090-4848-7473-acc5-0000000000f5"
	sessions := &apitest.NativeSessions{}
	listener := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, listener.Close)
	rig := newPublicRigWith(t, nil, false, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyDirectory: testserver.NativeDirectory(sessions)})
	*core.RosterCacheTtlForTest(api.ServerRostersForTest(rig.Served)) = 0
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) })
	token := apitest.MintListingToken(t, rig.Handler, dave, "dave's", []string{"OPEN"})
	for name, stored := range map[string]map[string]time.Time{
		"live":                {named: time.Now()},
		"ended":               nil,
		"silent for too long": {named: time.Now().Add(-30 * time.Minute)},
	} {
		sessions.Stand(apitest.ReadServiceAway(), stored)
		issue := apitest.CreatedIssue(t, "file an issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": "OPEN", "title": "Issue", "force": true}, bob)).Key
		claim := func(agent string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{"actor": apitest.NamedSession(agent)}, token)
		}
		apitest.WantStatus(t, "the limited member's token claims the issue as the agent", claim(named), http.StatusOK)
		read := apitest.WantStatus(t, "the limited member reads the issue", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+issue, nil, dave), http.StatusOK)
		holder := apitest.DecodeBody[struct {
			State      string     `json:"holder_state"`
			TakeableAt *time.Time `json:"takeable_at"`
		}](t, read)
		taken := claim(other)
		if holder.State != model.ClaimHolderUnknown || holder.TakeableAt != nil || taken.Code != http.StatusConflict {
			t.Errorf("of an agent that is %s, the limited member reads the holder %q, takeable at %v, and their other agent's claim gets %d %s; want unknown, no time and 409 in each case",
				name, holder.State, holder.TakeableAt, taken.Code, taken.Body)
		}
	}
}
