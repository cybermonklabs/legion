//go:build !race

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

//nolint:paralleltest // The xid tracer measures a request alone in the process.
func TestXidWindowRouteTable(t *testing.T) {
	for _, test := range []struct {
		name         string
		method       string
		followers    int
		removeEvents int
	}{
		{name: "follow", method: http.MethodPut, followers: 1, removeEvents: 0},
		{name: "unfollow", method: http.MethodDelete, followers: 0, removeEvents: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			tracer := xidwindowtest.NewXidTracer()
			spec, _ := xidSpec(1)
			fixture := (routeFixture{options: testServerOptions{tracer: tracer}, spec: spec}).issue(t, "Follower event batch")
			created := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/asks",
				map[string]any{"question": "Who follows this?"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
			}
			ask := decodeBody[model.Ask](t, created)
			path := "/api/v1/asks/" + ask.ID + "/followers/s3"
			if test.method == http.MethodDelete {
				seeded := dispatchRequest(t, fixture.handler, http.MethodPut, path, nil, "alice")
				if seeded.Code != http.StatusNoContent {
					t.Fatalf("seed existing follower: status=%d body=%s", seeded.Code, seeded.Body.String())
				}
			}
			awaitQuietDatabase(t, fixture.database, true)

			request := newDispatchRequest(t, test.method, path, nil, "alice")
			request = request.WithContext(xidwindowtest.MarkXid(request.Context()))
			answer := httptest.NewRecorder()
			report := tracer.Measure(t, fixture.database.Pool, func() {
				fixture.handler.ServeHTTP(answer, request)
			})
			if answer.Code != http.StatusNoContent {
				t.Fatalf("%s %s: status=%d body=%s", test.method, path, answer.Code, answer.Body.String())
			}
			if followers := fixture.rowCount(t, `select count(*) from ask_followers where ask_id = $1 and session_id = 's3'`, ask.ID); followers != test.followers {
				t.Errorf("ask %s has %d follower rows for s3, want %d", ask.ID, followers, test.followers)
			}
			var added, removed int
			if err := fixture.database.Pool.QueryRow(t.Context(), `
				select count(*) filter (where type = 'ask.follower_added'),
				       count(*) filter (where type = 'ask.follower_removed')
				from events where issue_key = $1 and payload->>'ask_id' = $2 and payload->>'session_id' = 's3'
			`, fixture.issueKey, ask.ID).Scan(&added, &removed); err != nil {
				t.Fatalf("count follower events for ask %s and s3: %v", ask.ID, err)
			}
			if added != 1 || removed != test.removeEvents {
				t.Errorf("ask %s has %d added and %d removed events for s3, want 1 and %d", ask.ID, added, removed, test.removeEvents)
			}
			if len(report.Windows) != 1 {
				t.Fatalf("UNKNOWN: %s %s produced %d xid windows, want one: %v", test.method, path, len(report.Windows), report.Err())
			}
			window := report.Windows[0]
			statements := window.Statements
			if len(statements) < 2 {
				t.Fatalf("UNKNOWN: no event batch and COMMIT in %s", window.Detail())
			}
			batch := strings.ToLower(strings.TrimSpace(statements[len(statements)-2].SQL))
			end := strings.ToLower(strings.TrimSpace(statements[len(statements)-1].SQL))
			batchEndsInSeal := strings.HasSuffix(batch, "select public.graph_tx_seal()")
			if len(statements) >= 3 && end == "commit" && !strings.Contains(batch, "insert into events") && batchEndsInSeal {
				previous := strings.ToLower(statements[len(statements)-3].SQL)
				if strings.Contains(previous, "insert into events") && !strings.Contains(previous, "select public.graph_tx_seal()") {
					t.Errorf("event batch lacked the seal and a separate graph tail ran before COMMIT: %s", window.Detail())
				}
			}
			if !strings.Contains(batch, "insert into events") || !batchEndsInSeal || end != "commit" {
				t.Errorf("event batch was not the last write with the graph seal immediately before COMMIT: %s", window.Detail())
			}
			xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(3, "the follower write, the event batch with its graph seal and its COMMIT"))
			t.Logf("%s %s added=%d removed=%d\n%s", test.method, path, added, removed, window.Detail())
		})
	}
}
