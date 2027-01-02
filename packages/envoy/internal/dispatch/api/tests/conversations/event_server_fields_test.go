//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEventAnswersCutServerFieldsAfterTheStoredEventIsRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "PUB")
	document := apitest.UploadDocument(t, rig.Handler, "/api/v1/projects/PUB", "proof.md", "Visible document").Artifact
	since := apitest.EventHead(t, rig.Database)
	live := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, live, "live", &since)
	const payload = `{"title":"Visible title","references_changed":[{"kind":"issue","id":"PUB-2","project":"PUB"}],"references_changed_truncated_projects":{"issue":{"PUB":101}},"result_sources":[{"project":"PUB","role":"tester"}],"event_projects":["PUB"]}`
	appendEvent := func(event model.Event) model.Event {
		t.Helper()
		tx, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		written, err := rig.Served.Deps.Events.Append(t.Context(), tx, event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `update events set payload = $2 where id = $1`, written.ID, payload); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		return written
	}
	issueEvent := appendEvent(model.IssueUpdated.New(model.Event{IssueKey: &issue}, model.Actor{Kind: "user", ID: "alice"}, model.IssueEventPayload{}))
	artifactEvent := appendEvent(model.ArtifactRenamed.New(model.Event{ArtifactID: &document.ID}, model.Actor{Kind: "user", ID: "alice"}, model.ArtifactRenamedEventPayload{}))
	assertCut := func(where string, payload json.RawMessage) {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatalf("%s payload: %v: %s", where, err, payload)
		}
		for _, field := range []string{"references_changed_truncated_projects", "result_sources", "event_projects"} {
			if _, held := fields[field]; held {
				t.Errorf("%s exposed %s: %s", where, field, payload)
			}
		}
		if bytes.Contains(fields["references_changed"], []byte(`"project"`)) || string(fields["title"]) != `"Visible title"` || !bytes.Contains(fields["references_changed"], []byte("PUB-2")) {
			t.Errorf("%s did not cut only server fields: %s", where, payload)
		}
	}
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		_, got := testserver.NextEvent(t, live, "live")
		if got.ID != written.ID {
			t.Fatalf("live event %d, want %d", got.ID, written.ID)
		}
		assertCut("live", got.Payload)
	}
	replay := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, replay, "replay", &since)
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		_, got := testserver.NextEvent(t, replay, "replay")
		if got.ID != written.ID {
			t.Fatalf("replayed event %d, want %d", got.ID, written.ID)
		}
		assertCut("replay", got.Payload)
	}
	contract := testserver.NewTourContract(t)
	unscoped := func(events []core.ScopedEvent) []model.Event {
		rows := make([]model.Event, len(events))
		for at, event := range events {
			rows[at] = event.Event
		}
		return rows
	}
	for _, read := range []struct{ route, path string }{
		{"GET /api/v1/issues/{key}/events", "/api/v1/issues/" + issue + "/events?ids=" + strconv.FormatInt(issueEvent.ID, 10)},
		{"GET /api/v1/artifacts/{id}/events", "/api/v1/artifacts/" + document.ID + "/events"},
		{"GET /api/v1/events/log", "/api/v1/events/log?after=" + strconv.FormatInt(since, 10)},
		{"GET /api/v2/issues/{key}/events", "/api/v2/issues/" + issue + "/events"},
		{"GET /api/v2/artifacts/{id}/events", "/api/v2/artifacts/" + document.ID + "/events"},
		{"GET /api/v2/events", "/api/v2/events?after=" + strconv.FormatInt(since, 10)},
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, read.path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", read.path, response.Code, response.Body)
		}
		var raw []apitest.FeedEvent
		if strings.HasPrefix(read.path, "/api/v2/") {
			contract.Hold(t, testserver.TableRoute(t, read.route), response)
			raw = apitest.DecodeBody[struct {
				Items []apitest.FeedEvent `json:"items"`
			}](t, response).Items
		} else {
			raw = apitest.DecodeBody[[]apitest.FeedEvent](t, response)
		}
		var rows []model.Event
		switch read.route {
		case "GET /api/v1/events/log":
			rows = apitest.DecodeBody[[]model.Event](t, response)
		case "GET /api/v2/events":
			rows = apitest.DecodeBody[core.LogPage[model.Event]](t, response).Items
		case "GET /api/v2/issues/{key}/events", "GET /api/v2/artifacts/{id}/events":
			rows = unscoped(apitest.DecodeBody[core.Page[core.ScopedEvent]](t, response).Items)
		default:
			rows = unscoped(apitest.DecodeBody[[]core.ScopedEvent](t, response))
		}
		seen := false
		for at, row := range rows {
			if row.ID == issueEvent.ID || row.ID == artifactEvent.ID {
				seen = true
				assertCut(read.path, raw[at].Payload)
			}
		}
		if !seen {
			t.Errorf("%s returned neither fixture event: %s", read.path, response.Body)
		}
	}
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		var stored json.RawMessage
		if err := rig.Database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, written.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		internal, err := access.Of(rig.Served.Server).ReadEventRows(t.Context(), model.Actor{Kind: "user", ID: "alice"}, core.EventSelect+` where e.id = $1`, written.ID)
		if err != nil || len(internal) != 1 {
			t.Fatalf("raw auth/projection input: %v, %v", internal, err)
		}
		for _, held := range []json.RawMessage{stored, internal[0].Payload.(json.RawMessage)} {
			for _, field := range []string{"project", "references_changed_truncated_projects", "result_sources", "event_projects"} {
				if !bytes.Contains(held, []byte(`"`+field+`"`)) {
					t.Errorf("the stored/auth/projection input lost %s: %s", field, held)
				}
			}
		}
	}
}

func TestAnEventWithoutServerFieldsKeepsItsPayloadBytes(t *testing.T) {
	t.Parallel()
	const payload = `{ "title" : "Public title", "references_changed" : [{"kind":"issue","id":"PUB-2"}] }`
	event := apitest.LiveFixtureEvent()
	event.Payload = json.RawMessage(payload)
	shown, err := core.EventAnswerPayload(event)
	if err != nil || !bytes.Equal(shown.(json.RawMessage), []byte(payload)) || string(event.Payload.(json.RawMessage)) != payload {
		t.Fatalf("a public payload changed: %s, %v", shown, err)
	}
	bad := event
	bad.Payload = json.RawMessage(`{"references_changed":[7]}`)
	if _, err := core.EncodeLiveEvent(bad); err == nil {
		t.Fatal("a malformed reference entry was sent as a live event")
	}
}

func TestAnEventsReferencesAreCountedByWhatItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Public issue", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1001, 1101) n`, apitest.BrokerTestProject); err != nil {
		t.Fatal(err)
	}
	rig.MakePrivate(t)
	type references struct {
		Changed   json.RawMessage `json:"references_changed"`
		Truncated bool            `json:"references_changed_truncated"`
		Kinds     []string        `json:"references_changed_truncated_kinds"`
	}
	read := func(t *testing.T, comment, token string) (references, string) {
		t.Helper()
		path := "/api/v2/issues/" + issue + "/events"
		response := rig.AsPerson(t, http.MethodGet, path, nil)
		if token != "" {
			response = rig.Send(t, token, http.MethodGet, path, nil)
		}
		apitest.RequireTaken(t, "read the issue's events", response, http.StatusOK)
		for _, event := range apitest.DecodeBody[struct {
			Items []apitest.FeedEvent `json:"items"`
		}](t, response).Items {
			var named struct{ ID string }
			var held references
			if err := json.Unmarshal(event.Payload, &named); err != nil {
				t.Fatal(err)
			}
			if named.ID != comment {
				continue
			}
			if err := json.Unmarshal(event.Payload, &held); err != nil {
				t.Fatal(err)
			}
			return held, string(event.Payload)
		}
		t.Fatalf("the events of %s hold no comment %s: %s", issue, comment, response.Body)
		return references{}, ""
	}
	for _, row := range []struct {
		name                 string
		visible              int
		cut, cutForTheMember bool
	}{
		{"as many as the limit", contracts.CountedReferenceLimit, false, true},
		{"one more than the limit", contracts.CountedReferenceLimit + 1, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var visible strings.Builder
			for number := range row.visible {
				visible.WriteString(" " + apitest.BrokerTestProject + "-" + strconv.Itoa(1001+number))
			}
			told := map[string]references{}
			for _, other := range []string{private, apitest.PrivateTestProject + "-999999"} {
				written := rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "See " + other + visible.String()})
				apitest.RequireTaken(t, "comment on "+issue, written, http.StatusCreated)
				comment := apitest.DecodeBody[struct{ ID string }](t, written).ID
				scoped, payload := read(t, comment, apitest.ScopedToken)
				if scoped.Truncated != row.cut || (len(scoped.Changed) == 0) != row.cut || row.cut && !slices.Equal(scoped.Kinds, []string{"issue"}) {
					t.Errorf("beside %s, the event is cut for a reader of the public project: %t, want %t: %.400s", other, scoped.Truncated, row.cut, payload)
				}
				told[other] = scoped
				if other != private {
					continue
				}
				if whole, payload := read(t, comment, ""); whole.Truncated != row.cutForTheMember {
					t.Errorf("the event is cut for a reader of both projects: %t, want %t: %.400s", whole.Truncated, row.cutForTheMember, payload)
				}
			}
			if beside, without := told[private], told[apitest.PrivateTestProject+"-999999"]; !reflect.DeepEqual(beside, without) {
				t.Errorf("the event that touched the private issue names %.400s, want what the other one names: %.400s", beside.Changed, without.Changed)
			}
		})
	}
}
