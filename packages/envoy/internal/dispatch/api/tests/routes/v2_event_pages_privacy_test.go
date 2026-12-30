//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestV2EventPagesHidePrivateIssuesWithoutChangingVisiblePeers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible event page", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Hidden child event", nil)
	apitest.RequireTaken(t, "give the child its parent", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": parent}), http.StatusOK)
	testserver.SeedMember(t, rig.Database, rig.Deps, "restricted-event-reader@example.com", "restricted", apitest.BrokerTestProject)
	rig.MakePrivate(t)
	readers := []struct {
		name string
		get  func(string) *httptest.ResponseRecorder
	}{
		{"full member", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		}},
		{"project credential", func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		}},
		{"restricted member", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "restricted-event-reader@example.com")
		}},
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			visible := reader.get("/api/v2/issues/" + parent + "/events?sort=-seq&limit=1")
			apitest.RequireTaken(t, "read the visible issue's filtered event total", visible, http.StatusOK)
			counted := apitest.DecodeBody[core.PageForTest[model.Event]](t, visible)
			if counted.Total != 1 || len(counted.Items) != 1 || counted.Items[0].Type != "issue.created" {
				t.Fatalf("hidden child affected visible event count or limit: %s", visible.Body)
			}
			for _, keys := range [][]string{{parent, child, apitest.MissingIssue}, {apitest.MissingIssue, child, parent}} {
				path := "/api/v2/events/pages?" + eventPagesTestQuery(keys, nil, 1).Encode()
				answer := readEventPagesTestAnswer(t, reader.get(path))
				if len(answer.Pages) != len(keys) {
					t.Fatalf("got %d event pages, want %d", len(answer.Pages), len(keys))
				}
				for index, key := range keys {
					page := answer.Pages[index]
					if page.IssueKey != key {
						t.Fatalf("page %d names %s, want requested %s", index, page.IssueKey, key)
					}
					if key == parent {
						if page.Error != nil || len(page.Events) != 1 || string(page.Events[0]["type"]) != `"issue.created"` {
							t.Fatalf("hidden or missing peer changed the visible page: %+v", page)
						}
						continue
					}
					if len(page.Events) != 0 || page.Error == nil || page.Error.Code != apicode.IssueNotFound.Name() || page.Error.Error != "no issue "+key {
						t.Fatalf("hidden and missing issue must give the same empty missing page: %+v", page)
					}
				}
			}
		})
	}
	path := "/api/v2/events/pages?" + eventPagesTestQuery([]string{parent, child}, nil, 1).Encode()
	inside := readEventPagesTestAnswer(t, rig.AsPerson(t, http.MethodGet, path, nil))
	if inside.Pages[0].Error != nil || len(inside.Pages[0].Events) != 1 || string(inside.Pages[0].Events[0]["type"]) != `"child.added"` ||
		inside.Pages[1].Error != nil || len(inside.Pages[1].Events) != 1 {
		t.Fatalf("authorized reader lost the private issue or its child event: %+v", inside)
	}
}

func TestV2EventPagesUseTheCanonicalActorProjection(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Every summary actor class", nil)
	ask := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "an approval actor source", `insert into asks (id, issue_key, author, question)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Approve?')`, ask, issue)
	said := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "Visible message"})
	apitest.RequireTaken(t, "write on the issue", said, http.StatusCreated)
	message := apitest.DecodeBody[model.Message](t, said).ID
	hidden := model.Actor{Kind: "session", ID: "hidden-summary-writer", Project: new(apitest.PrivateTestProject), Owner: new("hidden-owner")}
	source := model.Actor{Kind: "session", ID: "source-summary-writer", Project: new(apitest.BrokerTestProject)}
	human := model.Actor{Kind: "user", ID: "visible-human", Project: new(apitest.PrivateTestProject)}
	type actorCase struct {
		kind      string
		approval  bool
		actor     model.Actor
		concealed bool
	}
	cases := []actorCase{}
	for _, kind := range []string{
		"workflow.task.changed", "workflow.report.accepted", "handoff.recorded", "step.recorded", "plan.recorded",
		"artifact.created", "artifact.renamed", "artifact.removed", "artifact.approved", "artifact.changes_requested", "document.retired", "artifact.version",
		"ask.follower_added", "ask.follower_removed",
	} {
		cases = append(cases, actorCase{kind: kind, actor: hidden, concealed: true})
	}
	for _, kind := range []string{"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed"} {
		cases = append(cases, actorCase{kind: kind, approval: true, actor: hidden, concealed: true}, actorCase{kind: kind, actor: hidden, concealed: true})
	}
	for _, kind := range []string{"issue.updated", "comment.created", "message.created", "result.recorded", "issue.closed"} {
		cases = append(cases, actorCase{kind: kind, actor: hidden, concealed: true}, actorCase{kind: kind, actor: source})
	}
	cases = append(cases,
		actorCase{kind: "workflow.task.changed", actor: source},
		actorCase{kind: "workflow.task.changed", actor: human},
		actorCase{kind: "workflow.task.changed", actor: model.Actor{Kind: "session", ID: "legion-daemon:" + apitest.PrivateTestProject}, concealed: true},
	)
	first := 0
	expected := map[int]model.Actor{}
	stored := map[int]model.Actor{}
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, row := range cases {
		kind := "question"
		if row.approval {
			kind = "approval"
		}
		var payload any = map[string]any{
			"id": ask, "issue": issue, "kind": kind, "question": "Visible question", "body": "Visible body", "unused": strings.Repeat("unused payload ", 128),
		}
		if row.kind == "message.created" {
			payload.(map[string]any)["id"] = message
		}
		if row.kind == "ask.opened" {
			payload = model.NewAskEventPayload(model.Ask{
				ID: ask, IssueKey: &issue, Kind: kind, Question: "Visible question", Author: model.BrowserActor("alice"),
			}, model.ReferenceChanges{}, "")
		}
		event, err := rig.Deps.Events.Append(t.Context(), tx, core.IssueOwnerForTest(issue).Event(row.kind, row.actor, payload))
		if err != nil {
			t.Fatal(err)
		}
		if first == 0 {
			first = event.Seq
		}
		stored[event.Seq] = row.actor
		expected[event.Seq] = row.actor
		if row.concealed {
			expected[event.Seq] = model.Actor{Kind: "system", ID: "dispatch"}
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	for _, reader := range []struct {
		login      string
		authorized bool
	}{{"bob", false}, {"alice", true}} {
		summary := testserver.ListRead(t, rig.Handler, "/api/v2/events/pages?issue="+issue+"&events_limit=100", apitest.ListReadOptions{Login: reader.login})
		answer := readEventPagesTestAnswer(t, summary)
		seen := map[int]bool{}
		for _, event := range answer.Pages[0].Events {
			var seq int
			var actor model.Actor
			if err := json.Unmarshal(event["seq"], &seq); err != nil {
				t.Fatal(err)
			}
			want, held := expected[seq]
			if !held {
				continue
			}
			seen[seq] = true
			if reader.authorized {
				want = stored[seq]
			}
			if err := json.Unmarshal(event["actor"], &actor); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actor, want) {
				t.Errorf("%s summary actor at seq %d = %+v, want %+v", reader.login, seq, actor, want)
			}
		}
		if len(seen) != len(expected) {
			var missing []string
			for index, row := range cases {
				if !seen[first+index] {
					missing = append(missing, fmt.Sprintf("%s by %s", row.kind, row.actor.ID))
				}
			}
			t.Fatalf("summary leaves out %s", strings.Join(missing, ", "))
		}
		for _, version := range []string{"v1", "v2"} {
			response := testserver.ListRead(t, rig.Handler, "/api/"+version+"/issues/"+issue+"/events?limit=100", apitest.ListReadOptions{Login: reader.login})
			apitest.RequireTaken(t, "read canonical full event actors", response, http.StatusOK)
			var events []model.Event
			if version == "v1" {
				events = apitest.DecodeBody[[]model.Event](t, response)
			} else {
				events = apitest.DecodeBody[core.PageForTest[model.Event]](t, response).Items
			}
			seen := map[int]bool{}
			for _, event := range events {
				want, held := expected[event.Seq]
				if !held {
					continue
				}
				seen[event.Seq] = true
				if reader.authorized {
					want = stored[event.Seq]
				}
				if !reflect.DeepEqual(event.Actor, want) {
					t.Errorf("%s %s actor at seq %d = %+v, want %+v", reader.login, version, event.Seq, event.Actor, want)
				}
			}
			if len(seen) != len(expected) {
				t.Fatalf("%s included %d of %d actor cases", version, len(seen), len(expected))
			}
		}
	}
	for seq, want := range stored {
		var raw []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `select actor from events where issue_key = $1 and seq = $2`, issue, seq).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var actor model.Actor
		if err := json.Unmarshal(raw, &actor); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(actor, want) {
			t.Fatalf("actor response projection changed stored seq %d: %+v, want %+v", seq, actor, want)
		}
	}
}
