//go:build testhooks

package access_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnEventNamesOnlyWhatItsReaderSees stores one event for each thing that an event of a visible issue or project can name and
// that its reader does not see. The reader gets each event in the log without the name, and with the words beside it. The control
// reader gets the same event with the name: the person outside while every project is public, and for a limited member the full
// member. The page of events is also judged as it stands before the answer is written, since the writer of a list answer leaves
// hidden agents and posts out too, and the socket has no such writer.
func TestAnEventNamesOnlyWhatItsReaderSees(t *testing.T) {
	t.Parallel()
	const outside, limited = "bob", "dave"
	const movedAgent, hiddenAgent = "an-agent-that-moved", "an-agent-of-the-private-project"
	const strangerOfTheProject, words = "a-person-dave-never-met", "The words that everyone reads."
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, outside, "full", "")
	limitMember(t, rig.Database, limited, apitest.BrokerTestProject)
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of every event", nil)
	hiddenIssue := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	apitest.SeedExec(t, rig.Database, "an agent of each project", `
		insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
		values ($1, $2, true, $5, array[$2]), ($3, $4, true, $5, array[$4])`,
		movedAgent, apitest.BrokerTestProject, hiddenAgent, apitest.PrivateTestProject, apitest.BrokerTestPerson)
	message := func(key, body string) string {
		t.Helper()
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": body})
		apitest.RequireTaken(t, "write on "+key, response, http.StatusCreated)
		return apitest.DecodeBody[model.Message](t, response).ID
	}
	hiddenMessage, replyOfTheHiddenAgent := message(hiddenIssue, "A hidden question"), message(issue, "A reply")
	apitest.SeedExec(t, rig.Database, "the hidden agent's reply", `update messages set author = $2::jsonb where id = $1`,
		replyOfTheHiddenAgent, fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, hiddenAgent, apitest.PrivateTestProject))
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+hiddenIssue, "verification.md", apitest.TwoChecks)
	hiddenResult := apitest.RecordResultAsSession(t, rig.Handler, hiddenIssue, apitest.BrokerTestSession,
		apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)).ID
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which path?"})
	apitest.RequireTaken(t, "ask on the visible issue", asked, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, asked).ID

	person := map[string]any{"kind": "user", "id": apitest.BrokerTestPerson}
	stranger := map[string]any{"kind": "user", "id": strangerOfTheProject}
	agentOf := func(session, project string) map[string]any {
		return map[string]any{"kind": "session", "id": session, "project": project}
	}
	store := func(kind string, actor, payload map[string]any, project string) int64 {
		t.Helper()
		if project != "" {
			return storeProjectEvent(t, rig.Database, project, kind, actor, payload)
		}
		return storeIssueEvent(t, rig.Database, issue, kind, actor, payload)
	}
	post := func(fields map[string]any) map[string]any {
		payload := map[string]any{"id": uuid.NewString(), "body": words, "author": person}
		for name, value := range fields {
			payload[name] = value
		}
		return payload
	}

	after := apitest.EventHead(t, rig.Database)
	store("ask.follower_added", agentOf(movedAgent, apitest.PrivateTestProject), map[string]any{"ask_id": ask, "session_id": movedAgent}, "")
	type written struct {
		name, reader, named string
		id                  int64
	}
	events := []written{
		{"the agent that wrote it", outside, hiddenAgent,
			store("comment.created", agentOf(hiddenAgent, apitest.PrivateTestProject), post(nil), "")},
		{"the author of its words", outside, hiddenAgent,
			store("comment.created", person, post(map[string]any{"author": agentOf(hiddenAgent, apitest.PrivateTestProject)}), "")},
		{"the message that it answers", outside, hiddenMessage,
			store("comment.created", person, post(map[string]any{"in_reply_to": hiddenMessage}), "")},
		{"the first line of the message that it answers", outside, "A hidden question",
			store("comment.created", person, post(map[string]any{"in_reply_to": hiddenMessage, "reply_body": "A hidden question"}), "")},
		{"a reply that a hidden agent wrote", outside, replyOfTheHiddenAgent,
			store("comment.created", person, post(map[string]any{"reply_id": replyOfTheHiddenAgent}), "")},
		{"a result of a check that a hidden issue recorded", outside, hiddenResult,
			store(model.CheckStateChangedEventType, person, map[string]any{"check": words, "results": []string{hiddenResult}, "roles": []string{"tester"}}, "")},
		{"an agent whose follow only its hidden self shows", outside, `"` + movedAgent + `"`,
			store("ask.edited", person, map[string]any{"id": ask, "ask_id": ask, "question": words, "ask_sessions": []string{movedAgent}}, "")},
		{"a follower that an older event names beside an approval", outside, `"` + hiddenAgent + `"`,
			store("comment.created", person, post(map[string]any{"approval_followers": map[string]any{hiddenAgent: person}}), "")},
		{"an agent that follows by an act that is hidden", outside, movedAgent,
			store("ask.follower_removed", agentOf(movedAgent, apitest.PrivateTestProject), map[string]any{"ask_id": ask, "session_id": movedAgent, "words": words}, "")},
		{"an agent that somebody else's hidden act makes follow", outside, movedAgent,
			store("thread.follower_added", person, map[string]any{"comment_id": uuid.NewString(), "session_id": movedAgent, "by": agentOf(movedAgent, apitest.PrivateTestProject), "words": words}, "")},
		{"an agent whose taking of a message is hidden", outside, movedAgent,
			store("message.accepted", agentOf(movedAgent, apitest.PrivateTestProject), map[string]any{"message_id": uuid.NewString(), "attempt": 1, "session_id": movedAgent, "target": "role:reviewer", "words": words}, "")},
		{"an agent that takes a project's control by a hidden act", outside, movedAgent,
			store(core.ProjectControllerChangedEvent, agentOf(movedAgent, apitest.PrivateTestProject), map[string]any{"previous_session": nil, "session": movedAgent, "words": words}, apitest.BrokerTestProject)},
		{"who gave a project's source", limited, strangerOfTheProject,
			store("settings.spec_source.updated", stranger, map[string]any{"source": map[string]any{"repo": words, "created_by": stranger}, "deleted": false}, apitest.BrokerTestProject)},
		{"who mapped a repository to a project", limited, strangerOfTheProject,
			store("settings.repo_project.updated", person, map[string]any{"mapping": map[string]any{"repo": words, "created_by": stranger}, "deleted": false}, apitest.BrokerTestProject)},
		{"who gets a project's work", limited, `"` + apitest.BrokerTestPerson + `"`,
			store("settings.project_default_assignee.updated", person, map[string]any{"project": apitest.BrokerTestProject, "assignee": apitest.BrokerTestPerson,
				"thread_logins": []string{apitest.BrokerTestPerson, limited}, "words": words}, apitest.BrokerTestProject)},
		{"the priorities that an issue advances", limited, "a-priority-of-the-company",
			store("issue.updated", person, map[string]any{"key": issue, "title": words, "advances": []string{"a-priority-of-the-company"}, "advances_revision": 4}, "")},
		{"a person whom the reader does not know", limited, strangerOfTheProject,
			store("project.updated", stranger, map[string]any{"key": apitest.BrokerTestProject, "name": words}, apitest.BrokerTestProject)},
	}
	acquaintance := written{name: "a person whom the reader knows", id: store("settings.architecture_source.updated", person,
		map[string]any{"source": map[string]any{"repo": words, "created_by": person}, "deleted": false}, apitest.BrokerTestProject)}

	const page = "the page before its answer"
	log := func(route, login string) map[int64]string {
		t.Helper()
		if route == page {
			request := testserver.WithAdmittedCaller(t, rig.Served, apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/events/log", nil, "", ""), login))
			reader := rig.Served.RequestReader(request)
			ctx := core.WithRequestViewer(api.ServerRequestContextForTest(rig.Served, request.Context()), reader)
			events, err := api.ServerReadEventsAfterIDForTest(rig.Served, ctx, reader, after, apitest.EventHead(t, rig.Database), core.MaxEventReplayForTest)
			if err != nil {
				t.Fatalf("read the page of %s: %v", login, err)
			}
			served := make(map[int64]string, len(events))
			for _, event := range events {
				encoded, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				served[event.ID] = string(encoded)
			}
			return served
		}
		path := fmt.Sprintf("%s?after=%d&limit=1000", route, after)
		return eventRowsByID(t, path+" as "+login, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login))
	}
	require := func(t *testing.T, route, login string, event written, row string, names bool) {
		t.Helper()
		if !strings.Contains(row, words) || strings.Contains(row, event.named) != names {
			t.Errorf("%s for %s, %s: want the event with its words, and the name %q in it: %t; got %s", route, login, event.name, event.named, names, row)
		}
	}
	routes := []string{"/api/v1/events/log", "/api/v2/events", page}
	testserver.SettleServed(t, rig.Served)
	for _, route := range routes {
		served := log(route, outside)
		for _, event := range events {
			require(t, route, outside, event, served[event.id], true)
		}
	}
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	for _, route := range routes {
		served := map[string]map[int64]string{outside: log(route, outside), limited: log(route, limited)}
		owners := log(route, apitest.BrokerTestPerson)
		if row := served[limited][acquaintance.id]; strings.Count(row, `{"id": "`+apitest.BrokerTestPerson+`"`)+strings.Count(row, `"id":"`+apitest.BrokerTestPerson+`"`) != 2 {
			t.Errorf("%s hides from the limited member a person of their own issues: %s", route, row)
		}
		for _, event := range events {
			t.Run(route+"/"+event.name, func(t *testing.T) {
				require(t, route, event.reader, event, served[event.reader][event.id], false)
				require(t, route, apitest.BrokerTestPerson, event, owners[event.id], true)
				if event.reader == limited {
					require(t, route, outside, event, served[outside][event.id], true)
				}
				if event.reader == outside && event.named == hiddenAgent && !strings.Contains(served[outside][event.id], contracts.DispatchHiddenWorkflowActorID) {
					t.Errorf("%s names nobody for the hidden agent: %s", route, served[outside][event.id])
				}
			})
		}
	}
}

func storeIssueEvent(t *testing.T, database *store.Store, issue, kind string, actor, payload any) int64 {
	t.Helper()
	return storeEvent(t, database, `with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify) select $1, last_seq, $2, $3::jsonb, $4::jsonb, false from next returning id`,
		issue, kind, actor, payload)
}

func storeProjectEvent(t *testing.T, database *store.Store, project, kind string, actor, payload any) int64 {
	t.Helper()
	return storeEvent(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
		select $1, coalesce(max(seq), 0) + 1, $2, $3::jsonb, $4::jsonb, false from events where project_key = $1 returning id`,
		project, kind, actor, payload)
}

func storeEvent(t *testing.T, database *store.Store, statement, owner, kind string, actor, payload any) int64 {
	t.Helper()
	encodedActor, actorErr := json.Marshal(actor)
	encoded, payloadErr := json.Marshal(payload)
	if err := errors.Join(actorErr, payloadErr); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := database.Pool.QueryRow(t.Context(), statement, owner, kind, encodedActor, encoded).Scan(&id); err != nil {
		t.Fatalf("store %s: %v", kind, err)
	}
	return id
}

func eventRowsByID(t *testing.T, path string, response *httptest.ResponseRecorder) map[int64]string {
	t.Helper()
	apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
	var rows []json.RawMessage
	if strings.HasPrefix(path, "/api/v1/") {
		rows = apitest.DecodeBody[[]json.RawMessage](t, response)
	} else {
		rows = apitest.DecodeBody[struct {
			Items []json.RawMessage `json:"items"`
		}](t, response).Items
	}
	served := make(map[int64]string, len(rows))
	for _, row := range rows {
		var event struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(row, &event); err != nil {
			t.Fatal(err)
		}
		served[event.ID] = string(row)
	}
	return served
}

var ownProjectEvents = []string{"user_state.updated", "user_thread_state.updated"}

var eventsNeverOnAProjectAlone = []string{
	"access_group.changed", "artifact.approved", "artifact.changes_requested", "artifact.created", "artifact.human_edited",
	"artifact.removed", "artifact.renamed", "artifact.restored", "artifact.version", "ask.anchor_refreshed", "ask.answered",
	"ask.asked_of", "ask.edited", "ask.follower_added", "ask.follower_removed", "ask.handed_back", "ask.opened", "ask.resolved",
	"ask.rewrite_failed", "ask.rewriting", "block.invalid", "block.repaired", "check.state_changed", "child.added", "child.removed",
	"child.status", "comment.anchor_refreshed", "comment.answered", "comment.created", "comment.deleted", "comment.delivery",
	"comment.edited", "comment.reopened", "comment.resolved", "controller.feed", "decision.kept", "deploy.recorded",
	"document.retired", "github_repository.invalidated", "handoff.recorded", "issue.claimed", "issue.closed", "issue.created",
	"issue.deployed", "issue.eligibility_changed", "issue.pull_request_attribution_changed", "issue.pull_request_closed",
	"issue.released", "issue.role_holders_changed", "issue.stopped", "issue.updated", "message.accepted", "message.answered",
	"message.created", "message.deleted", "message.delivery", "message.edited", "message.withdrawn", "plan.recorded",
	"priority.updated", "pull_request.finalized", "references.published", "result.recorded", "result.retracted",
	"result.superseded", "role.undelivered", "step.recorded", "subscription.remove_requested", "subscription.removed",
	"suggestion.accepted", "suggestion.rejected", "thread.follower_added", "thread.follower_removed", "user_agent_state.updated",
	"workflow.report.accepted", "workflow.task.changed", "workflow.task.github_readiness.changed", "workflow.wait.acknowledged",
	"workflow.wait.declared",
}

// TestALimitedMemberReadsOfAProjectOnlyWhatIsDecided stores each recorded payload of every event type on a project alone. A person
// whom the limited member does not know wrote it, and stands in it wherever the recording names its first person. A type of
// core.LimitedProjectEvents reaches the limited member without that person and keeps the member's own name, and a full member reads
// it with the person. Any other type reaches the limited member only where the event is about the member. A new event type fails
// here until it is decided whether code stores it on a project alone, and then what a limited member reads of it.
func TestALimitedMemberReadsOfAProjectOnlyWhatIsDecided(t *testing.T) {
	t.Parallel()
	const full, limited, stranger = "bob", "dave", "a-person-dave-never-met"
	decided := slices.Concat(core.LimitedProjectEvents, ownProjectEvents, eventsNeverOnAProjectAlone)
	if slices.Sort(decided); !slices.Equal(decided, slices.Sorted(slices.Values(contracts.DispatchEventTypes))) {
		t.Fatalf("each event type stands in exactly one list of what a limited member reads; decided are %v", decided)
	}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, full, "full", "")
	limitMember(t, rig.Database, limited, apitest.BrokerTestProject)
	paths, err := filepath.Glob("../../../model/testdata/event_payloads/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find the recorded payloads: %d files (%v)", len(paths), err)
	}
	type written struct {
		recording, kind string
		reads, owns     bool
	}
	events := map[int64]written{}
	after := apitest.EventHead(t, rig.Database)
	record := func(path string, alone bool) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		about := func(person string) (kind string, payload json.RawMessage) {
			var recorded struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			named := strings.NewReplacer(`"alice"`, `"`+person+`"`, `"alice@example.com"`, `"`+person+`"`, `"bob"`, `"`+limited+`"`, `"bob@example.com"`, `"`+limited+`"`)
			if err := json.Unmarshal([]byte(named.Replace(string(raw))), &recorded); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			return recorded.Type, recorded.Payload
		}
		kind, payload := about(stranger)
		if kind == "" || alone == slices.Contains(eventsNeverOnAProjectAlone, kind) {
			return
		}
		recording := filepath.Base(path)
		id := storeProjectEvent(t, rig.Database, apitest.BrokerTestProject, kind, map[string]any{"kind": "user", "id": stranger}, payload)
		events[id] = written{recording, kind, slices.Contains(core.LimitedProjectEvents, kind), false}
		if slices.Contains(ownProjectEvents, kind) {
			_, own := about(limited)
			events[storeProjectEvent(t, rig.Database, apitest.BrokerTestProject, kind, map[string]any{"kind": "user", "id": limited}, own)] = written{recording + " of the member", kind, true, true}
		}
	}
	routes := []string{"/api/v1/events/log", "/api/v2/events"}
	read := func(login string) map[string]map[int64]string {
		t.Helper()
		answers := map[string]map[int64]string{}
		for _, route := range routes {
			served, from, more := map[int64]string{}, after, true
			for more {
				path := fmt.Sprintf("%s?after=%d&limit=%d", route, from, core.MaxEventPageForTest)
				page := eventRowsByID(t, path, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login))
				maps.Copy(served, page)
				if more = len(page) == core.MaxEventPageForTest; more {
					from = slices.Max(slices.Collect(maps.Keys(page)))
				}
			}
			answers[route] = served
		}
		return answers
	}
	for _, path := range paths {
		record(path, true)
	}
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	everybodys := read(full)
	for _, path := range paths {
		record(path, false)
	}
	testserver.SettleServed(t, rig.Served)
	theirs := read(limited)
	for _, route := range routes {
		for id, event := range events {
			row, arrives := theirs[route][id]
			if arrives != event.reads || strings.Contains(row, stranger) {
				t.Errorf("%s, %s: want it to reach a limited member: %t, without the person whom they do not know; got %q", route, event.recording, event.reads, row)
			}
			whole := everybodys[route][id]
			if event.reads && !event.owns && !strings.Contains(whole, stranger) {
				t.Errorf("%s, %s: a full member reads it without the person who wrote it: %q", route, event.recording, whole)
			}
			if strings.Contains(whole, `"thread_logins"`) && event.reads && !strings.Contains(row, `"`+limited+`"`) {
				t.Errorf("%s, %s: a limited member does not read their own name in thread_logins: %s", route, event.recording, row)
			}
		}
	}
}

// TestAnAgentReadsItsOwnNameWhateverItsProjects: an agent got its first project from a private one, and its credential now names
// the public project alone. It reads itself as the session that follows a thread and as a follower of a question, in the log and
// in the question's own list. Another agent of the private project stays out of each.
func TestAnAgentReadsItsOwnNameWhateverItsProjects(t *testing.T) {
	t.Parallel()
	const other = "another-agent-of-the-private-project"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of the question", nil)
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which path?"})
	apitest.RequireTaken(t, "ask on the visible issue", asked, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	apitest.SeedExec(t, rig.Database, "two agents of the private project", `
		insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) select id, $2, true, $3, array[$2] from unnest($1::text[]) id
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true, target_project_keys = excluded.target_project_keys`,
		[]string{apitest.BrokerTestSession, other}, apitest.PrivateTestProject, apitest.BrokerTestPerson)
	rig.MakePrivate(t)
	after := apitest.EventHead(t, rig.Database)
	person := map[string]any{"kind": "user", "id": apitest.BrokerTestPerson}
	follows := map[string]int64{}
	for _, session := range []string{apitest.BrokerTestSession, other} {
		storeIssueEvent(t, rig.Database, issue, "ask.follower_added", person, map[string]any{"ask_id": ask, "session_id": session, "by": person})
		apitest.SeedExec(t, rig.Database, "the agent follows the question", `insert into ask_followers (ask_id, session_id) values ($1, $2) on conflict do nothing`, ask, session)
		follows[session] = storeIssueEvent(t, rig.Database, issue, "thread.follower_added", person,
			map[string]any{"comment_id": uuid.NewString(), "session_id": session, "by": person})
	}
	edited := storeIssueEvent(t, rig.Database, issue, "ask.edited", person,
		map[string]any{"id": ask, "ask_id": ask, "question": "Which way?", "ask_sessions": []string{apitest.BrokerTestSession, other}})
	testserver.SettleServed(t, rig.Served)
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		path := fmt.Sprintf("%s?after=%d&limit=100", route, after)
		served := eventRowsByID(t, path, rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil))
		for what, id := range map[string]int64{"the follow of the agent": follows[apitest.BrokerTestSession], "the followers of the question": edited} {
			if row := served[id]; !strings.Contains(row, apitest.BrokerTestSession) || strings.Contains(row, other) {
				t.Errorf("%s, %s: want the agent's own name and not the other agent's: %q", route, what, row)
			}
		}
		if row, arrives := served[follows[other]]; !arrives || strings.Contains(row, other) {
			t.Errorf("%s: want the follow of the other agent without its name: %q", route, row)
		}
	}
	owner := apitest.BrokerTestPerson
	viewer, err := rig.Served.ViewerOf(t.Context(), model.Actor{
		Kind: "session", ID: apitest.BrokerTestSession, Owner: &owner, Credential: &model.Credential{Projects: []string{apitest.BrokerTestProject}},
	})
	if err != nil {
		t.Fatal(err)
	}
	followers := []model.AskFollower{{SessionID: apitest.BrokerTestSession}, {SessionID: other}}
	ctx := store.WithViewerSource(core.WithHeldViewerForTest(t.Context(), viewer), core.ServerStoreViewerForTest(rig.Served.Server))
	if err := rig.Served.ProjectAskFollowers(ctx, viewer, []core.AskFollowerList{{Ask: ask, Followers: &followers}}); err != nil {
		t.Fatal(err)
	}
	if len(followers) != 1 || followers[0].SessionID != apitest.BrokerTestSession {
		t.Errorf("want the reading agent alone among the followers of the question: %v", followers)
	}
}

// TestAReplacedResultReachesOnlyAReaderOfBothItsIssues: an event of a visible issue says that one result of its check replaces
// another. Where a hidden issue recorded one of the two, a list gives the event only to a reader who sees that issue too. Where one
// of the two cannot be found, it gives the event only to a reader who sees every project. The event of two results that the visible
// issue recorded reaches each reader.
func TestAReplacedResultReachesOnlyAReaderOfBothItsIssues(t *testing.T) {
	t.Parallel()
	const outside, limited, ofBoth, unrelated = "bob", "dave", "carol@example.com", "UNREL"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.RequireTaken(t, "create a project of neither issue", rig.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": unrelated, "name": "Unrelated"}), http.StatusCreated)
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of the check", nil)
	hiddenIssue := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue under it", nil)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.SeedExec(t, rig.Database, "the hidden issue stands under the visible one", `update issues set parent_key = $2 where key = $1`, hiddenIssue, issue)
	record := func(recorder, commit string) string {
		t.Helper()
		result := apitest.RecordResultAsSession(t, rig.Handler, recorder, apitest.BrokerTestSession, apitest.ResultBody("k1", "pass", commit, nil))
		if result.CheckIssueKey != issue {
			t.Fatalf("the result of %s stands against the check of %s, want %s", recorder, result.CheckIssueKey, issue)
		}
		return result.ID
	}
	first, second, hidden := record(issue, apitest.HeadCommit), record(issue, apitest.NewHeadCommit), record(hiddenIssue, apitest.MergeCommit)
	rig.MakePrivate(t)
	apitest.AccessWrite(t, rig.Database, "make the unrelated project private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, unrelated, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, unrelated, model.ProjectPrivate, by)
		return err
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, outside, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, ofBoth, "full", apitest.PrivateTestProject)
	limitMember(t, rig.Database, limited, apitest.BrokerTestProject)
	after := apitest.EventHead(t, rig.Database)
	person := map[string]any{"kind": "user", "id": apitest.BrokerTestPerson}
	replaced := func(later, earlier string) int64 {
		t.Helper()
		return storeIssueEvent(t, rig.Database, issue, "result.superseded", person,
			map[string]any{"result_id": later, "supersedes": earlier, "check_block_id": "k1", "commit_sha": apitest.HeadCommit})
	}
	everybody := []string{outside, limited, ofBoth, apitest.BrokerTestPerson}
	events := []struct {
		name    string
		id      int64
		readers []string
	}{
		{"two results of the visible issue", replaced(second, first), everybody},
		{"a result of the hidden issue is replaced", replaced(first, hidden), []string{ofBoth, apitest.BrokerTestPerson}},
		{"a result of the hidden issue replaces one", replaced(hidden, first), []string{ofBoth, apitest.BrokerTestPerson}},
		{"the replaced result cannot be found", replaced(first, uuid.NewString()), []string{apitest.BrokerTestPerson}},
		{"the later result cannot be found", replaced(uuid.NewString(), first), []string{apitest.BrokerTestPerson}},
	}
	testserver.SettleServed(t, rig.Served)
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"} {
		from := after
		if strings.Contains(route, "/issues/") {
			from = 0
		}
		for _, reader := range everybody {
			path := fmt.Sprintf("%s?after=%d&limit=%d", route, from, core.MaxEventPageForTest)
			served := eventRowsByID(t, path, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader))
			for _, event := range events {
				if row, arrives := served[event.id]; arrives != slices.Contains(event.readers, reader) {
					t.Errorf("%s for %s, %s: arrives %t, want %t: %s", route, reader, event.name, arrives, !arrives, row)
				}
			}
		}
	}
}
