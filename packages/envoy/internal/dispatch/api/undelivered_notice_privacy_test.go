package api

import (
	"encoding/json"
	"maps"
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
// that tells of a child in another project, one that tells of a result which that child recorded, and one of its own. Each is told
// once while nothing is hidden from anybody, as an earlier server stores it, and once after, with the projects of its event. Then
// either the other project is private, or every project is public and a limited person is not on its list. Whoever does not see the
// child finds the third notice alone, in v1, in v2, on the live feed and in its replay, whoever sees it finds all three, and no
// answer has the projects. A document of the other project has a notice of its own event, which is in the whole log and on both feeds
// for whoever sees that project and for nobody else. A notice of an event that is not there is refused. A limited member has no live
// feed.
func TestAnUndeliveredNoticeFollowsTheEventThatItNames(t *testing.T) {
	t.Parallel()
	const outsider, limited = "outsider@example.com", "limited@example.com"
	for name, hides := range map[string]struct {
		private bool
		from    []string
	}{
		"a private project":                     {true, []string{outsider, limited}},
		"everything public, one limited person": {false, []string{limited}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{})
			parent := rig.issue(t, brokerTestProject, "Visible issue with verification", nil)
			child := rig.issue(t, privateTestProject, "Hidden child", nil)
			requireTaken(t, "put the child under the visible issue",
				rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": parent}), http.StatusOK)
			uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
			body := resultBody("k1", "pass", headCommit, nil)
			delete(body, "role")
			requireTaken(t, "record the child's result against the visible issue's check",
				rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+child+"/results", body), http.StatusCreated)
			document := uploadDocument(t, rig.handler, "/api/v1/projects/"+privateTestProject, "vault-plan.md", "The plan of the vault.").Artifact.ID
			seedMember(t, rig.database, rig.deps, outsider, "full", "")

			var written int64
			if err := rig.database.Pool.QueryRow(t.Context(), `select max(id) from events where artifact_id = $1 and type = 'artifact.created'`, document).Scan(&written); err != nil {
				t.Fatalf("read the event that created the document %s: %v", document, err)
			}
			named := map[string]int64{}
			for _, kind := range []string{"child.added", "result.recorded", "issue.created"} {
				var id int64
				if err := rig.database.Pool.QueryRow(t.Context(), `select max(id) from events where issue_key = $1 and type = $2`, parent, kind).Scan(&id); err != nil {
					t.Fatalf("read the %s event of %s: %v", kind, parent, err)
				}
				named[kind] = id
			}
			told := maps.Clone(named)
			told["artifact.created"] = written
			notice := func(tx pgx.Tx, about model.Event, id int64, kind string, projects []string) error {
				about.Type, about.Actor = model.RoleUndeliveredEventType, model.CheckStatesActor
				about.Payload = model.RoleUndeliveredEventPayload{EventID: id, EventType: kind, Role: "worker", Keeps: 3, KeptAt: time.Now(), DroppedAt: time.Now(),
					Reason: model.RoleUndeliveredExpired, EventProjects: projects}
				_, err := rig.deps.Events.Append(t.Context(), tx, about)
				return err
			}
			tell := func(projects []string) {
				t.Helper()
				for kind, id := range named {
					accessWrite(t, rig.database, "record that "+kind+" reached no session", func(tx pgx.Tx) error {
						return notice(tx, model.Event{IssueKey: &parent}, id, kind, projects)
					})
				}
				accessWrite(t, rig.database, "record that the document's event reached no session", func(tx pgx.Tx) error {
					return notice(tx, model.Event{ArtifactID: &document}, written, "artifact.created", projects)
				})
			}
			tell(nil)
			seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
			if hides.private {
				rig.makePrivate(t)
			}

			server := httptest.NewServer(rig.handler)
			testcleanup.Add(t, server.Close)
			after := eventHead(t, rig.database)
			requireNoLiveFeed(t, server, asUser(limited))
			live := map[string]*socketClient{}
			for _, login := range []string{brokerTestPerson, outsider} {
				live[login] = dialEvents(t, server, rig.database, asUser(login))
				subscribeEvents(t, live[login], "events", nil)
			}
			tell([]string{privateTestProject})
			if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
				return notice(tx, model.Event{IssueKey: &parent}, 1<<40, "issue.created", nil)
			}); err == nil {
				t.Error("a notice of an event that is not there was stored, want it refused")
			}
			last := rig.issue(t, brokerTestProject, "End of the notices", nil)

			path := "/issues/" + parent + "/events"
			for _, login := range []string{brokerTestPerson, outsider, limited} {
				t.Run(login, func(t *testing.T) {
					kinds := []string{"child.added", "issue.created", "result.recorded"}
					everywhere := append(slices.Clone(kinds), "artifact.created")
					if slices.Contains(hides.from, login) {
						kinds, everywhere = []string{"issue.created"}, []string{"issue.created"}
					}
					requireNotices := func(where string, events []json.RawMessage, kinds []string, times int) {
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
							if shown.EventID != told[shown.EventType] || shown.EventProjects != nil {
								t.Errorf("%s shows the notice %s", where, event.Payload)
							}
							got = append(got, shown.EventType)
						}
						slices.Sort(got)
						want := slices.Repeat(kinds, times)
						slices.Sort(want)
						if !slices.Equal(got, want) {
							t.Errorf("%s has notices of %v, want of %v", where, got, want)
						}
					}
					first := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1"+path, nil, login)
					requireTaken(t, "read the events in v1", first, http.StatusOK)
					requireNotices("v1", decodeBody[[]json.RawMessage](t, first), kinds, 2)
					second := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2"+path, nil, login)
					requireTaken(t, "read the events in v2", second, http.StatusOK)
					requireNotices("v2", decodeBody[page[json.RawMessage]](t, second).Items, kinds, 2)
					whole := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/events/log?limit=1000&after=0", nil, login)
					requireTaken(t, "read the whole log in v1", whole, http.StatusOK)
					requireNotices("the whole log in v1", decodeBody[[]json.RawMessage](t, whole), everywhere, 2)
					whole = dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/events?limit=1000", nil, login)
					requireTaken(t, "read the whole log in v2", whole, http.StatusOK)
					requireNotices("the whole log in v2", decodeBody[page[json.RawMessage]](t, whole).Items, everywhere, 2)
					if live[login] == nil {
						return
					}
					requireNotices("the live feed", eventsUntilIssue(t, live[login], last), everywhere, 1)
					replay := dialEvents(t, server, rig.database, asUser(login))
					if start := subscribeEventsStart(t, replay, "events", &after); !start.ReplayComplete {
						t.Fatalf("the resume skipped the backlog: %+v", start)
					}
					requireNotices("the replay", eventsUntilIssue(t, replay, last), everywhere, 1)
				})
			}
		})
	}
}
