package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/metrics"
)

// An import that declares a wait on a person announces workflow.wait.declared once, after its
// commit and before workflow.task.changed: to the process's subscribers, in the committed-event
// counter and in the answer's event ids. An import refused at its commit, a repeat under the same
// key and the same import under another key announce nothing.
func TestAnImportedWaitIsAnnouncedOnceItsImportIsStored(t *testing.T) {
	t.Parallel()
	f := newPeopleReviewFixture(t)
	ask := f.open(t)
	revision := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.opened").Seq
	broker, registry := f.tour.served.deps.Events, metrics.New()
	broker.Count(registry)
	stream, unsubscribe := broker.Subscribe()
	defer unsubscribe()
	route := f.tour.requireMounted(t, http.MethodPut, "/issues/{key}/workflow/import")
	send := func(key, wait, importID string) *httptest.ResponseRecorder {
		return f.tour.send(t, route, tourRequest{
			Path: map[string]string{"key": f.issue.Key}, As: f.daemon, Header: http.Header{"Prefer": {RecipientPreference}},
			Body: map[string]any{"import_id": importID, "attempts": []any{}, "person_wait": map[string]any{"id": wait, "ask_id": ask.ID, "ask_revision": revision}},
		}, key)
	}
	type effects struct {
		stored, announced []string
		ids               []int64
		counted           map[string]int64
		waits             int
	}
	seen := effects{}
	read := func() effects {
		t.Helper()
		now := effects{announced: seen.announced, counted: committedCounts(t, registry)}
		maps.DeleteFunc(now.counted, func(eventType string, _ int64) bool { return !strings.HasPrefix(eventType, "workflow.") })
		rows, err := f.tour.database.Pool.Query(t.Context(), `select id, type from events where issue_key = $1 and type like 'workflow.%' order by id`, f.issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		var eventType string
		if _, err := pgx.ForEachRow(rows, []any{&id, &eventType}, func() error {
			now.ids, now.stored = append(now.ids, id), append(now.stored, eventType)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.tour.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_people_waits where issue_key = $1`, f.issue.Key).Scan(&now.waits); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case event, open := <-stream:
				if !open {
					t.Fatal("the broker ended the test's subscription")
				}
				if strings.HasPrefix(event.Type, "workflow.") {
					now.announced = append(now.announced, event.Type)
				}
			default:
				seen = now
				return now
			}
		}
	}
	require := func(when string, want []string, waits int) effects {
		t.Helper()
		got, counts := read(), map[string]int64{}
		for _, eventType := range want {
			counts[eventType]++
		}
		if !slices.Equal(got.stored, want) || !slices.Equal(got.announced, want) || !maps.Equal(got.counted, counts) || got.waits != waits {
			t.Fatalf("%s: stored %v, announced %v, counted %v and %d waits; want %v each and %d waits", when, got.stored, got.announced, got.counted, got.waits, want, waits)
		}
		return got
	}
	named := func(answer *httptest.ResponseRecorder) []int64 {
		t.Helper()
		var receipt struct {
			Recipients struct {
				EventIDs []int64 `json:"event_ids"`
			} `json:"write_recipients"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		return receipt.Recipients.EventIDs
	}

	refused := uuid.NewString()
	refuseEventsAtCommit(t, f.tour.database, refused)
	if answer := send(uuid.NewString(), refused, uuid.NewString()); answer.Code < 500 {
		t.Fatalf("the import refused at its commit answered %d %s, want a server error", answer.Code, answer.Body.String())
	}
	require("after an import that failed at its commit", nil, 0)

	key, wait, importID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	first := wantStatus(t, "import the wait", send(key, wait, importID), http.StatusOK)
	want := []string{"workflow.wait.declared", report.TaskChangedEvent}
	stored := require("after the import", want, 1)
	if ids := named(first); !slices.Equal(ids, stored.ids) {
		t.Errorf("the import's answer names the events %v, want %v", ids, stored.ids)
	}
	var declaration int64
	if err := f.tour.database.Pool.QueryRow(t.Context(), `select declaration_event from workflow_people_waits where issue_key = $1 and id = $2`, f.issue.Key, wait).Scan(&declaration); err != nil {
		t.Fatal(err)
	}
	if declaration != stored.ids[0] {
		t.Errorf("the wait names the event %d as its declaration, want %d", declaration, stored.ids[0])
	}

	if again := send(key, wait, importID); again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Errorf("the repeat answered %d %s, want %d %s", again.Code, again.Body.String(), first.Code, first.Body.String())
	}
	require("after the repeat", want, 1)
	same := wantStatus(t, "send the same import under another key", send(uuid.NewString(), wait, importID), http.StatusOK)
	if ids := named(same); len(ids) != 0 {
		t.Errorf("the import that is there already names the events %v, want none", ids)
	}
	require("after the same import under another key", want, 1)
}
