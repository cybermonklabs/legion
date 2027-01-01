//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// An import that declares a wait on a person announces workflow.wait.declared once, after its
// commit and before workflow.task.changed: to the process's subscribers, in the committed-event
// counter and in the answer's event ids. An import refused at its commit, a repeat under the same
// key and the same import under another key announce nothing.
func TestAnImportedWaitIsAnnouncedOnceItsImportIsStored(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	ask := f.Open(t)
	revision := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened").Seq
	tally, end := apitest.TallyEvents(t, api.ServerDepsForTest(f.Tour.Served).Events, f.Tour.Database)
	defer end()
	route := f.Tour.RequireMounted(t, http.MethodPut, "/issues/{key}/workflow/import")
	send := func(key, wait, importID string) *httptest.ResponseRecorder {
		return f.Tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"key": f.Issue.Key}, As: f.Daemon, Header: http.Header{"Prefer": {core.RecipientPreference}},
			Body: map[string]any{"import_id": importID, "attempts": []any{}, "person_wait": map[string]any{"id": wait, "ask_id": ask.ID, "ask_revision": revision}},
		}, key)
	}
	require := func(when string, want []string, waits int64) []int64 {
		t.Helper()
		each := map[string]int64{}
		for _, eventType := range want {
			each[eventType]++
		}
		stored := tally.Require(t, when, each)
		declared := apitest.CountRows(t, f.Tour.Database, `select count(*) from workflow_people_waits where issue_key = $1`, f.Issue.Key)
		if !slices.Equal(tally.Announced, want) || declared != waits {
			t.Fatalf("%s: announced %v in this order and %d waits; want %v and %d waits", when, tally.Announced, declared, want, waits)
		}
		return stored
	}

	refused := uuid.NewString()
	apitest.RefuseEventsAtCommit(t, f.Tour.Database, refused)
	if answer := send(uuid.NewString(), refused, uuid.NewString()); answer.Code < 500 {
		t.Fatalf("the import refused at its commit answered %d %s, want a server error", answer.Code, answer.Body.String())
	}
	require("after an import that failed at its commit", nil, 0)

	key, wait, importID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	first := apitest.WantStatus(t, "import the wait", send(key, wait, importID), http.StatusOK)
	want := []string{"workflow.wait.declared", report.TaskChangedEvent}
	stored := require("after the import", want, 1)
	if ids := apitest.NamedEventIDs(t, first); !slices.Equal(ids, stored) {
		t.Errorf("the import's answer names the events %v, want %v", ids, stored)
	}
	var declaration int64
	if err := f.Tour.Database.Pool.QueryRow(t.Context(), `select declaration_event from workflow_people_waits where issue_key = $1 and id = $2`, f.Issue.Key, wait).Scan(&declaration); err != nil {
		t.Fatal(err)
	}
	if declaration != stored[0] {
		t.Errorf("the wait names the event %d as its declaration, want %d", declaration, stored[0])
	}

	if again := send(key, wait, importID); again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Errorf("the repeat answered %d %s, want %d %s", again.Code, again.Body.String(), first.Code, first.Body.String())
	}
	require("after the repeat", want, 1)
	same := apitest.WantStatus(t, "send the same import under another key", send(uuid.NewString(), wait, importID), http.StatusOK)
	if ids := apitest.NamedEventIDs(t, same); len(ids) != 0 {
		t.Errorf("the import that is there already names the events %v, want none", ids)
	}
	require("after the same import under another key", want, 1)
}
