//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		encodedActor, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		statement, owner := `with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
			insert into events (issue_key, seq, type, actor, payload, notify) select $1, last_seq, $2, $3::jsonb, $4::jsonb, false from next returning id`, issue
		if project != "" {
			statement, owner = `insert into events (project_key, seq, type, actor, payload, notify)
				select $1, coalesce(max(seq), 0) + 1, $2, $3::jsonb, $4::jsonb, false from events where project_key = $1 returning id`, project
		}
		var id int64
		if err := rig.Database.Pool.QueryRow(t.Context(), statement, owner, kind, encodedActor, encoded).Scan(&id); err != nil {
			t.Fatalf("store %s: %v", kind, err)
		}
		return id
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
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=1000", route, after), nil, login)
		apitest.RequireTaken(t, "read "+route+" as "+login, response, http.StatusOK)
		var rows []json.RawMessage
		if strings.HasPrefix(route, "/api/v1/") {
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
