package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAnUndeliveredNoticeFollowsTheEventThatItNames records on a visible issue that three of its events reached no session: one
// that tells of a hidden child, one that tells of a result which the hidden child recorded, and one of its own. Whoever does not
// see the child finds the third notice alone, in v1, in v2, on the live feed and in its replay, and a member of both projects all
// three. A notice of an event that is not there is refused.
func TestAnUndeliveredNoticeFollowsTheEventThatItNames(t *testing.T) {
	t.Parallel()
	const outsider, limited = "outsider@example.com", "limited@example.com"
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible issue with verification", nil)
	child := rig.issue(t, privateTestProject, "Hidden child", map[string]any{"parent": parent})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	body := resultBody("k1", "pass", headCommit, nil)
	delete(body, "role")
	requireTaken(t, "record the child's result against the visible issue's check",
		rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+child+"/results", body), http.StatusCreated)
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	rig.makePrivate(t)

	named := map[string]int64{}
	for _, kind := range []string{"child.added", "result.recorded", "issue.created"} {
		var id int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select max(id) from events where issue_key = $1 and type = $2`, parent, kind).Scan(&id); err != nil {
			t.Fatalf("read the %s event of %s: %v", kind, parent, err)
		}
		named[kind] = id
	}
	notice := func(tx pgx.Tx, id int64, kind string) error {
		_, err := rig.deps.Events.Append(t.Context(), tx, model.Event{Type: model.RoleUndeliveredEventType, IssueKey: &parent, Actor: model.CheckStatesActor,
			Payload: model.RoleUndeliveredEventPayload{EventID: id, EventType: kind, Role: "worker", Keeps: 3, KeptAt: time.Now(), DroppedAt: time.Now(),
				Reason: model.RoleUndeliveredExpired}})
		return err
	}

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	readers := []string{brokerTestPerson, outsider, limited}
	after := eventHead(t, rig.database)
	live := make([]*socketClient, len(readers))
	for index, login := range readers {
		live[index] = dialEvents(t, server, rig.database, asUser(login))
		subscribeEvents(t, live[index], "events", nil)
	}
	for kind, id := range named {
		accessWrite(t, rig.database, "record that "+kind+" reached no session", func(tx pgx.Tx) error { return notice(tx, id, kind) })
	}
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error { return notice(tx, 1<<40, "issue.created") }); err == nil {
		t.Error("a notice of an event that is not there was stored, want it refused")
	}
	last := rig.issue(t, brokerTestProject, "End of the notices", nil)

	path := "/issues/" + parent + "/events"
	for index, login := range readers {
		t.Run(login, func(t *testing.T) {
			want := []string{"issue.created"}
			if login == brokerTestPerson {
				want = []string{"child.added", "issue.created", "result.recorded"}
			}
			requireNotices := func(where string, events []json.RawMessage) {
				t.Helper()
				var got []string
				for _, raw := range events {
					var event feedEvent
					if err := json.Unmarshal(raw, &event); err != nil {
						t.Fatal(err)
					}
					if event.Type != model.RoleUndeliveredEventType {
						continue
					}
					var shown model.RoleUndeliveredEventPayload
					if err := json.Unmarshal(event.Payload, &shown); err != nil {
						t.Fatal(err)
					}
					if shown.EventID != named[shown.EventType] || shown.EventProjects != nil {
						t.Errorf("%s shows the notice %s", where, event.Payload)
					}
					got = append(got, shown.EventType)
				}
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s has notices of %v, want of %v", where, got, want)
				}
			}
			first := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1"+path, nil, login)
			requireTaken(t, "read the events in v1", first, http.StatusOK)
			requireNotices("v1", decodeBody[[]json.RawMessage](t, first))
			second := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2"+path, nil, login)
			requireTaken(t, "read the events in v2", second, http.StatusOK)
			requireNotices("v2", decodeBody[page[json.RawMessage]](t, second).Items)
			requireNotices("the live feed", eventsUntilIssue(t, live[index], last))
			replay := dialEvents(t, server, rig.database, asUser(login))
			if start := subscribeEventsStart(t, replay, "events", &after); !start.ReplayComplete {
				t.Fatalf("the resume skipped the backlog: %+v", start)
			}
			requireNotices("the replay", eventsUntilIssue(t, replay, last))
		})
	}
}
