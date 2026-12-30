//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dave        = "dave@example.com"
	vaultWords  = "words that only VAULT may read"
	vaultAgent  = "01a0e090-4848-7473-acc5-0000000000aa"
	openAgent   = "01a0e090-4848-7473-acc5-0000000000bb"
	absentAgent = "01a0e090-4848-7473-acc5-0000000000cc"
	responding  = `{"v":1,"responding":true}`
	noResponder = `{"v":1,"responding":false}`
	vaultFrame  = `{"kind":"message","text":"` + vaultWords + `"}`
)

type privacyRig struct {
	*lostProjectRig
	source *historyTestSource
	asked  *atomic.Int32
	held   *testserver.HeldWrites
}

func newPublicRig(t *testing.T, tracer pgx.QueryTracer) *privacyRig {
	t.Helper()
	memory := agentstream.NewMemory()
	rig := &privacyRig{asked: new(atomic.Int32), held: &testserver.HeldWrites{}}
	rig.source = &historyTestSource{Memory: memory, history: func(ctx context.Context, session, before string) (agentstream.Frame, error) {
		rig.asked.Add(1)
		return memory.History(ctx, session, before)
	}}
	database := storetest.Open(t)
	if tracer != nil {
		database = apitest.TracePublicSocketStore(t, database, tracer)
	}
	rig.lostProjectRig = newLostProjectRigOn(t, database, false, testserver.TestServerOptions{AgentStream: rig.source}, rig.held.Listen)
	for _, login := range []string{bob, carol, dave} {
		testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), login, "full", "OPEN")
	}
	for agent, placed := range map[string][2]string{vaultAgent: {"VAULT", bob}, openAgent: {"OPEN", carol}} {
		apitest.SeedSession(t, rig.Database, agent, placed[0])
		apitest.SeedExec(t, rig.Database, "tie the agent to "+placed[1], `insert into session_owners (session_id, login) values ($1, $2)`, agent, placed[1])
		rig.source.SetReplay(agent, agentstream.Frame(vaultFrame))
		rig.source.SetHistory(agent, "cursor", agentstream.Frame(fmt.Sprintf(`{"v":1,"kind":"history","session_id":%q,"frames":[%s]}`, agent, vaultFrame)))
	}
	return rig
}

func newPrivacyRig(t *testing.T, tracer pgx.QueryTracer) *privacyRig {
	t.Helper()
	rig := newPublicRig(t, tracer)
	rig.list(t, bob)
	rig.hideVault(t)
	return rig
}

func (rig *privacyRig) list(t *testing.T, login string) {
	t.Helper()
	rig.write(t, "list "+login+" on VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, broker, "VAULT", access.PrincipalPerson, login, by)
		return err
	})
}

func (rig *privacyRig) unlist(t *testing.T, login string) {
	t.Helper()
	rig.write(t, "take "+login+" off VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, broker, "VAULT", access.PrincipalPerson, login, by)
		return err
	})
}

func (rig *privacyRig) limit(t *testing.T, login string) {
	t.Helper()
	rig.write(t, "make "+login+" a limited member", func(tx pgx.Tx, _ *events.Broker, _ model.Actor) error {
		_, err := access.SetMemberKind(t.Context(), tx, login, model.MemberRestricted)
		return err
	})
}

func (rig *privacyRig) hideOpenAgent(t *testing.T) {
	t.Helper()
	apitest.SeedSession(t, rig.Database, openAgent, "VAULT")
	rig.passAccessRefresh(t)
}

func (rig *privacyRig) changeAccess(t *testing.T, change func(*testing.T, *privacyRig)) {
	t.Helper()
	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	change(t, rig)
	testwait.Receive(t, "the end of the access that the open sockets hold", epoch)
}

func (rig *privacyRig) append(t *testing.T, event model.Event) int64 {
	t.Helper()
	event.Actor = model.Actor{Kind: "user", ID: "alice"}
	rig.write(t, "append "+event.Type, func(tx pgx.Tx, broker *events.Broker, _ model.Actor) error {
		written, err := broker.Append(t.Context(), tx, event)
		event = written
		return err
	})
	return event.ID
}

func (rig *privacyRig) history(t *testing.T, login, version, agent, before string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, version+"/agents/"+agent+"/stream/history?before="+before, nil, login)
	for _, value := range header {
		request.Header.Add(contracts.DispatchAgentHistoryProbeHeader, value)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func (rig *privacyRig) awaitOneQueued(t *testing.T) {
	t.Helper()
	socket := rig.Sockets(t, 1)[0]
	apitest.WaitUntil(t, "one frame queued behind the one that is being written", func() bool {
		return rig.held.Waiting.Load() > 0 && len((*core.LiveSocketStreamForTest(socket))) == 1
	})
}

func directMessage(agent, body string) model.Event {
	target := "session:" + agent
	return model.Event{Type: "message.created", Payload: model.MessageEventPayload{Message: model.Message{
		ID: "8d0f3f1e-6b8e-4a53-9a5b-0d6b3c1f2a10", Body: body, Target: &target, Deliveries: []model.MessageDelivery{},
	}}}
}

type writtenEvent struct {
	name          string
	event         model.Event
	full, limited bool
}

func (rig *privacyRig) everyKind() []writtenEvent {
	open, vault := &rig.public, &rig.vault
	const id = "8d0f3f1e-6b8e-4a53-9a5b-0d6b3c1f2a11"
	mark := func(login, agent string) model.Event {
		return model.Event{Type: "user_agent_state.updated", Payload: model.UserAgentStateEventPayload{Login: login, SessionID: agent}}
	}
	return []writtenEvent{
		{"a comment on a public issue", model.Event{IssueKey: open, Type: "comment.created", Payload: map[string]any{"body": "hello"}}, true, true},
		{"a comment on a hidden issue", model.Event{IssueKey: vault, Type: "comment.created", Payload: map[string]any{"body": vaultWords}}, false, false},
		{"a hidden child of a public issue", model.Event{IssueKey: open, Type: contracts.DispatchChildStatus, Payload: map[string]any{"child_key": *vault, "to": vaultWords}}, false, false},
		{"a public child of a hidden issue", model.Event{IssueKey: vault, Type: contracts.DispatchChildStatus, Payload: map[string]any{"child_key": *open, "to": vaultWords}}, false, false},
		{"a public child of a public issue", model.Event{IssueKey: open, Type: contracts.DispatchChildStatus, Payload: map[string]any{"child_key": *open, "to": "done"}}, true, true},
		{"a child event that names no child", model.Event{IssueKey: open, Type: contracts.DispatchChildStatus, Payload: map[string]any{"to": vaultWords}}, false, false},
		{"a result of a public check on a hidden issue", model.Event{IssueKey: open, Type: "result.recorded", Payload: map[string]any{"issue": *vault, "check_issue": *open, "surface": vaultWords}}, false, false},
		{"a result of a public check on a public issue", model.Event{IssueKey: open, Type: "result.recorded", Payload: map[string]any{"issue": *open, "check_issue": *open}}, true, true},
		{"an event of a public issue that reached no session", model.Event{IssueKey: open, Type: model.RoleUndeliveredEventType, Payload: model.RoleUndeliveredEventPayload{EventID: 1, EventType: contracts.DispatchChildStatus, Role: vaultWords}}, false, false},
		{"a conversation with a hidden agent", directMessage(vaultAgent, vaultWords), false, false},
		{"a conversation with a public agent", directMessage(openAgent, "hello"), true, false},
		{"another person's mark on a hidden agent", mark(bob, vaultAgent), false, false},
		{"a full member's own mark on a hidden agent", mark(carol, vaultAgent), true, false},
		{"a limited member's own mark on a hidden agent", mark(dave, vaultAgent), false, true},
		{"a mark on a public agent", mark(carol, openAgent), true, true},
		{"a change of a priority", model.Event{Type: "priority.updated", Payload: model.PriorityEventPayload{ID: id, Change: "created"}}, true, false},
		{"a repository that GitHub took away", model.Event{Type: wireevents.GitHubRepositoryInvalidatedEvent, Payload: wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{"1"}}}, true, true},
		{"the references of a document", model.Event{Type: "references.published", Payload: model.ReferencesPublishedEventPayload{ArtifactID: id, Version: 1}}, false, false},
		{"a change of a group", model.Event{Type: "access_group.changed", Payload: model.AccessGroupEventPayload{Name: vaultWords, Change: model.AccessGroupCreated}}, false, false},
	}
}

func (rig *privacyRig) putVaultUnderPublic(t *testing.T) {
	t.Helper()
	apitest.RequireTaken(t, "put VAULT's issue under the public one", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
		"/api/v1/issues/"+rig.vault, map[string]any{"parent": rig.public}, "alice"), http.StatusOK)
}

func (rig *privacyRig) retitleVault(t *testing.T) int64 {
	t.Helper()
	before := apitest.EventHead(t, rig.Database)
	apitest.RenameIssue(t, rig.Handler, rig.vault, vaultWords)
	rows, err := rig.Database.Pool.Query(t.Context(), `select id, issue_key || ' ' || type from events where id > $1`, before)
	if err != nil {
		t.Fatalf("read what the new title wrote: %v", err)
	}
	var id int64
	var written string
	read, err := pgx.ForEachRow(rows, []any{&id, &written}, func() error { return nil })
	if err != nil || read.RowsAffected() != 1 || written != rig.vault+" issue.updated" {
		t.Fatalf("the new title wrote %d events, the last %q (%v), want the child's own issue.updated alone", read.RowsAffected(), written, err)
	}
	return id
}

func TestAPageGetsOnlyTheEventsThatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	for name, replayed := range map[string]bool{"live": false, "replayed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			statements := &apitest.PoolStatements{}
			rig := newPrivacyRig(t, statements)
			rig.putVaultUnderPublic(t)
			pages := map[string]*feedPage{bob: rig.open(t, bob), carol: rig.open(t, carol), dave: rig.open(t, dave)}
			rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.limit(t, dave) })
			since := apitest.EventHead(t, rig.Database)
			if !replayed {
				for _, page := range pages {
					page.subscribe(t, nil)
				}
			}
			names := map[int64]string{}
			want := map[string][]int64{}
			for _, written := range rig.everyKind() {
				id := rig.append(t, written.event)
				names[id] = written.name
				for login, gets := range map[string]bool{bob: true, carol: written.full, dave: written.limited} {
					if gets {
						want[login] = append(want[login], id)
					}
				}
			}
			retitled := rig.retitleVault(t)
			names[retitled] = "the new title of a hidden child of a public issue"
			want[bob] = append(want[bob], retitled)
			from := statements.Count()
			if replayed {
				for login, page := range pages {
					page.subscribe(t, &since)
					if again := page.rereads != 0; again != (login == dave) {
						t.Errorf("%s's page was told to read again: %t, want that for the limited member alone, whatever the newest event is", login, again)
					}
				}
			}
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			for login, page := range pages {
				got := page.through(t, last)
				for id, name := range names {
					if gets, may := slices.Contains(got, id), slices.Contains(want[login], id); gets != may {
						t.Errorf("%s got %s: %t, want %t", login, name, gets, may)
					}
				}
				if whole := append(want[login], last); !slices.Equal(got, whole) {
					t.Errorf("%s got the events %v, want %v in the order of the log", login, got, whole)
				}
				if page.ends != 0 || page.names(vaultWords) != (login == bob) {
					t.Errorf("%s's subscription ended %d times and got VAULT's words: %t, want no end and them for bob alone", login, page.ends, page.names(vaultWords))
				}
			}
			if asked := asksOfReaders(statements.Since(from)); replayed && len(asked) > 2*len(pages) {
				t.Errorf("%d replays asked %d times what their readers may see, want one statement for a page of events", len(pages), len(asked))
			}
		})
	}
}

func TestQueuedEventsAreReadAgainAsTheReaderNowSeesThem(t *testing.T) {
	t.Parallel()
	comment := func(rig *privacyRig) model.Event {
		return model.Event{IssueKey: &rig.vault, Type: "comment.created", Payload: map[string]any{"body": vaultWords}}
	}
	conversation := func(*privacyRig) model.Event { return directMessage(openAgent, vaultWords) }
	for _, tc := range []struct {
		name, login string
		event       func(*privacyRig) model.Event
		change      func(*testing.T, *privacyRig)
		keeps       bool
		ends        int
	}{
		{name: "the reader is taken off the project", login: bob, event: comment, ends: 1,
			change: func(t *testing.T, rig *privacyRig) { rig.unlist(t, bob) }},
		{name: "the agent begins to work on a hidden project", login: carol, event: conversation,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
		{name: "the agent begins to work on a project of the reader", login: bob, event: conversation, keeps: true,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivacyRig(t, nil)
			page := rig.open(t, tc.login)
			page.subscribe(t, nil)
			page.forget()
			rig.held.Hold(t)
			want := []int64{apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)}
			queued := rig.append(t, tc.event(rig))
			rig.awaitOneQueued(t)
			rig.changeAccess(t, tc.change)
			rig.held.Release()
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			if tc.keeps {
				want = append(want, queued)
			}
			want = append(want, last)
			if got := page.through(t, last); !slices.Equal(got, want) || page.names(vaultWords) != tc.keeps {
				t.Errorf("%s got the events %v and the queued words: %t, want %v and %t", tc.login, got, page.names(vaultWords), want, tc.keeps)
			}
			if page.ends != tc.ends || page.rereads != tc.ends {
				t.Errorf("the subscription ended %d times and told the page %d times to read again, want %d of each", page.ends, page.rereads, tc.ends)
			}
		})
	}
}

func TestAQueuedEventNamesItsAgentAsItsReaderNowSeesIt(t *testing.T) {
	t.Parallel()
	for login, named := range map[string]bool{bob: true, carol: false} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			rig := newPrivacyRig(t, nil)
			page := rig.open(t, login)
			page.subscribe(t, nil)
			page.forget()
			rig.held.Hold(t)
			want := []int64{apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)}
			want = append(want, rig.append(t, model.Event{IssueKey: &rig.public, Type: "message.withdrawn", Payload: model.MessageWithdrawnEventPayload{
				MessageID: "8d0f3f1e-6b8e-4a53-9a5b-0d6b3c1f2a12", Attempt: 1, SessionID: openAgent, Target: "role:reviewer", TurnID: "turn-1",
			}}))
			rig.awaitOneQueued(t)
			rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) })
			rig.held.Release()
			want = append(want, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
			if got := page.through(t, want[len(want)-1]); !slices.Equal(got, want) || page.names(openAgent) != named {
				t.Errorf("%s got the events %v and the name of an agent that began to work on VAULT: %t, want %v and %t", login, got, page.names(openAgent), want, named)
			}
		})
	}
}

func TestAPageGetsAPublicProjectMadeAfterItsSocketOpened(t *testing.T) {
	t.Parallel()
	rig := newLostProjectRig(t, true)
	rig.hideVault(t)
	page := rig.open(t, bob)
	later := testserver.CreatePlainIssue(t, rig.Handler, "LATER")
	page.subscribe(t, nil)
	want := apitest.SeedEvents(t, rig.Database, later, 1, 0)
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	if got := page.through(t, last); !slices.Equal(got, []int64{want, last}) {
		t.Errorf("bob got the events %v, want LATER's %d and OPEN's %d", got, want, last)
	}
}

func TestAHiddenAgentAnswersAsOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil)
	answers := func(login, agent string) []string {
		t.Helper()
		client := rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.SubscribeAgent(t, "agent", agent)
		got := []string{client.AgentFrame(t, "agent", api.AgentEventResponderForTest)}
		if got[0] == responding {
			got = append(got, client.AgentFrame(t, "agent", api.AgentEventReplayForTest))
		}
		rig.source.Publish(agent, agentstream.Frame(vaultFrame))
		if got[0] == responding {
			got = append(got, client.AgentFrame(t, "agent", api.AgentEventFrameForTest))
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, read := range [][]string{{"cursor"}, {"probe"}, {"probe", "true"}} {
				response := rig.history(t, login, version, agent, read[0], read[1:]...)
				got = append(got, strings.ReplaceAll(fmt.Sprintf("%d %v %s", response.Code, response.Header(), response.Body), agent, "the agent"))
			}
		}
		client.SubscribeAgent(t, "next", absentAgent)
		return append(got, client.AgentFrame(t, "next", api.AgentEventResponderForTest))
	}

	hidden, absent := answers(carol, vaultAgent), answers(carol, absentAgent)
	if !slices.Equal(hidden, absent) || hidden[0] != noResponder {
		t.Errorf("a hidden agent answered\n%s\nwant what an absent agent answers\n%s", strings.Join(hidden, "\n"), strings.Join(absent, "\n"))
	}
	if asked, watches := rig.asked.Load(), rig.source.Watches(vaultAgent); asked != 0 || watches != 0 {
		t.Errorf("%d history requests and %d watches reached the agents that carol may not see, want none", asked, watches)
	}
	if seen := strings.Join(answers(bob, vaultAgent), "\n"); strings.Count(seen, vaultWords) != 4 {
		t.Errorf("bob, whom the project lists, got\n%s\nwant the replay, the frame and two pages of history", seen)
	}
}

func TestAPersonalTokenReadsItsPersonsAgentOnlyWhereItListsTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil)
	for _, tc := range []struct {
		name     string
		projects []string
		opens    bool
	}{
		{"lists VAULT", []string{"VAULT"}, true},
		{"lists no project", []string{}, false},
	} {
		token := apitest.MintListingToken(t, rig.Handler, bob, tc.name, tc.projects)
		client := rig.DialBuild(t, "dev", apitest.WithBearer(token))
		answers := map[string][]string{}
		for _, agent := range []string{absentAgent, vaultAgent} {
			client.SubscribeAgent(t, agent, agent)
			got := []string{client.AgentFrame(t, agent, api.AgentEventResponderForTest)}
			for _, version := range []string{"/api/v1", "/api/v2"} {
				for _, before := range []string{"cursor", "probe"} {
					response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, version+"/agents/"+agent+"/stream/history?before="+before, nil, token)
					got = append(got, strings.ReplaceAll(fmt.Sprintf("%d %v %s", response.Code, response.Header(), response.Body), agent, "the agent"))
				}
			}
			answers[agent] = got
		}
		seen, absent := answers[vaultAgent], answers[absentAgent]
		if opens := seen[0] == responding && strings.Count(strings.Join(seen, "\n"), vaultWords) == 2; opens != tc.opens {
			t.Errorf("bob's agent opened for his token that %s: %t, want %t:\n%s", tc.name, opens, tc.opens, strings.Join(seen, "\n"))
		}
		if !tc.opens && !slices.Equal(seen, absent) {
			t.Errorf("bob's token that %s got\n%s\nwant what an absent agent answers\n%s", tc.name, strings.Join(seen, "\n"), strings.Join(absent, "\n"))
		}
	}
}

func TestAnOpenAgentViewEndsWhenItsReaderLosesTheAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, login, agent string
		change             func(*testing.T, *privacyRig)
		keeps              bool
	}{
		{name: "the reader is taken off the project", login: bob, agent: vaultAgent,
			change: func(t *testing.T, rig *privacyRig) { rig.unlist(t, bob) }},
		{name: "the agent begins to work on a hidden project", login: carol, agent: openAgent,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
		{name: "the agent begins to work on a project of the reader", login: bob, agent: openAgent, keeps: true,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const first = `{"kind":"status","n":1}`
			rig := newPrivacyRig(t, nil)
			client := rig.DialBuild(t, "dev", apitest.AsUser(tc.login))
			client.SubscribeAgent(t, "agent", tc.agent)
			if got := client.AgentFrame(t, "agent", api.AgentEventResponderForTest); got != responding {
				t.Fatalf("the view opened with %s, want %s", got, responding)
			}
			client.AgentFrame(t, "agent", api.AgentEventReplayForTest)
			if response := rig.history(t, tc.login, "/api/v2", tc.agent, "cursor"); response.Code != http.StatusOK {
				t.Fatalf("the history answered %d %s before the change, want a page", response.Code, response.Body)
			}
			rig.held.Hold(t)
			rig.source.Publish(tc.agent, agentstream.Frame(first))
			rig.source.Publish(tc.agent, agentstream.Frame(vaultFrame))
			rig.awaitOneQueued(t)
			rig.changeAccess(t, tc.change)
			if !tc.keeps {
				apitest.WaitUntil(t, "the view to leave the agent's frames", func() bool { return rig.source.Viewers(tc.agent) == 0 })
			}
			asked, watches := rig.asked.Load(), rig.source.Watches(tc.agent)
			rig.held.Release()
			if got := client.AgentFrame(t, "agent", api.AgentEventFrameForTest); got != first {
				t.Fatalf("the frame that was being written = %s, want %s", got, first)
			}
			if tc.keeps {
				if got := client.AgentFrame(t, "agent", api.AgentEventFrameForTest); got != vaultFrame {
					t.Fatalf("the queued frame = %s, want %s", got, vaultFrame)
				}
				return
			}
			if reason := client.EndedAs(t, "agent"); reason != api.LiveEndedBehindForTest {
				t.Fatalf("the view ended as %q, want %q", reason, api.LiveEndedBehindForTest)
			}
			client.SubscribeAgent(t, "agent", tc.agent)
			if got := client.AgentFrame(t, "agent", api.AgentEventResponderForTest); got != noResponder {
				t.Errorf("the view opened again with %s, want %s", got, noResponder)
			}
			if response := rig.history(t, tc.login, "/api/v2", tc.agent, "cursor"); response.Code != http.StatusConflict {
				t.Errorf("the history answered %d %s after the change, want the 409 of an absent agent", response.Code, response.Body)
			}
			if rig.asked.Load() != asked || rig.source.Watches(tc.agent) != watches {
				t.Error("a history request or a watch reached the agent after the change")
			}
		})
	}
}

func TestAHiddenAgentOpensOnceItsReaderMaySeeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, agent string
		change      func(*testing.T, *privacyRig)
	}{
		{"the project lists the reader", vaultAgent, func(t *testing.T, rig *privacyRig) { rig.list(t, carol) }},
		{"a new agent proves its person", absentAgent, func(t *testing.T, rig *privacyRig) {
			apitest.SeedSession(t, rig.Database, absentAgent, "")
			if err := access.TieSession(t.Context(), rig.Database.Pool, absentAgent, carol); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivacyRig(t, nil)
			rig.source.SetReplay(tc.agent, agentstream.Frame(vaultFrame))
			client := rig.DialBuild(t, "dev", apitest.AsUser(carol))
			client.SubscribeAgent(t, "agent", tc.agent)
			if got := client.AgentFrame(t, "agent", api.AgentEventResponderForTest); got != noResponder {
				t.Fatalf("the view opened with %s, want %s", got, noResponder)
			}
			tc.change(t, rig)
			if reason := client.EndedAs(t, "agent"); reason != api.LiveEndedBehindForTest {
				t.Fatalf("the view ended as %q, want %q", reason, api.LiveEndedBehindForTest)
			}
			client.SubscribeAgent(t, "agent", tc.agent)
			if got := client.AgentFrame(t, "agent", api.AgentEventResponderForTest); got != responding {
				t.Errorf("the view opened again with %s, want %s", got, responding)
			}
		})
	}
}

func TestAnAgentViewEndsWhenItsQuestionGetsNoAnswer(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	rig := newPrivacyRig(t, gate)
	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	client.SubscribeAgent(t, "agent", vaultAgent)
	client.AgentFrame(t, "agent", api.AgentEventResponderForTest)
	client.AgentFrame(t, "agent", api.AgentEventReplayForTest)
	gate.Arm(func(query pgx.TraceQueryStartData) bool { return strings.Contains(query.SQL, "SessionContentClause") },
		func(ctx context.Context, _ *pgx.Conn) { <-ctx.Done() })
	rig.passAccessRefresh(t)
	limit := rig.fake.Now().Add(api.AgentStreamSightTimeoutForTest)
	rig.fake.AwaitArmedAt(t, "the limit of the question", limit)
	rig.fake.Set(limit)
	if reason := client.EndedAs(t, "agent"); reason != api.LiveEndedDroppedForTest {
		t.Errorf("the view ended as %q, want %q", reason, api.LiveEndedDroppedForTest)
	}
}

func asksOfReaders(statements []apitest.DrivenStatement) []apitest.DrivenStatement {
	return slices.DeleteFunc(statements, func(statement apitest.DrivenStatement) bool {
		return !strings.Contains(statement.Sql, "record_visibility") && !strings.Contains(statement.Sql, "SessionContentClause")
	})
}

func TestAPageAsksNothingMoreWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	statements := &apitest.PoolStatements{}
	rig := newPublicRig(t, statements)
	page := rig.open(t, carol)
	page.subscribe(t, nil)
	from := statements.Count()
	var want []int64
	for _, written := range rig.everyKind() {
		want = append(want, rig.append(t, written.event))
	}
	if got := page.through(t, want[len(want)-1]); !slices.Equal(got, want) {
		t.Errorf("carol got the events %v, want each of %v", got, want)
	}
	page.client.SubscribeAgent(t, "agent", vaultAgent)
	page.client.AgentFrame(t, "agent", api.AgentEventResponderForTest)
	if got := page.client.AgentFrame(t, "agent", api.AgentEventReplayForTest); got != vaultFrame {
		t.Errorf("the replay = %s, want %s", got, vaultFrame)
	}
	if response := rig.history(t, carol, "/api/v2", vaultAgent, "cursor"); response.Code != http.StatusOK {
		t.Errorf("the history answered %d %s, want a page", response.Code, response.Body)
	}
	if asked := asksOfReaders(statements.Since(from)); len(asked) != 0 {
		t.Errorf("the page asked what its reader may see: %+v", asked)
	}
}
