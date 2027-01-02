//go:build testhooks

package issues_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestACreateRefusedForItsBodyLeavesItsKeyFree: a create whose body cannot be read is refused before its
// handler runs, so the corrected body creates its issue under the same key, and a repeat of that
// answers the kept answer and writes nothing more.
func TestACreateRefusedForItsBodyLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	testserver.CreateTestIssue(t, handler, "KEYS", "Keyed creates")
	for index, row := range []struct {
		name, title, code string
		refused           map[string]any
	}{
		{"a title that is a number", "Paint the garden gate", "INVALID_INPUT", map[string]any{"project": "KEYS", "title": 7}},
		{"no project", "Count every lantern", "INVALID_INPUT", map[string]any{"title": "Count every lantern"}},
		{"labels that are no list", "Mend a harbour bell", "INVALID_INPUT", map[string]any{"project": "KEYS", "labels": "bell"}},
		{"needs that are no list", "Sweep the observatory", "NEEDS_INPUT", map[string]any{"project": "KEYS", "needs": "KEYS-1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := "create-" + strconv.Itoa(index)
			refused := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", row.refused, "alice", key)
			if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != row.code {
				t.Fatalf("the refused body: status=%d code=%s %s, want 400 %s", refused.Code, code, text, row.code)
			}
			corrected := map[string]any{"project": "KEYS", "title": row.title}
			created := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", corrected, "alice", key)
			if created.Code != http.StatusCreated || apitest.Replayed(created) {
				t.Fatalf("the corrected body: status=%d replayed=%v body=%s", created.Code, apitest.Replayed(created), created.Body.String())
			}
			repeat := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", corrected, "alice", key)
			if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) || repeat.Body.String() != created.Body.String() {
				t.Fatalf("its repeat: status=%d replayed=%v body=%s, want the first answer %s",
					repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), created.Body.String())
			}
			if issues := apitest.CountRows(t, database, `select count(*) from issues where title = $1`, row.title); issues != 1 {
				t.Errorf("the key made %d issues, want one", issues)
			}
			if events := apitest.CountRows(t, database,
				`select count(*) from events join issues on issues.key = events.issue_key where type = 'issue.created' and title = $1`, row.title); events != 1 {
				t.Errorf("the key made %d issue.created events, want one", events)
			}
		})
	}
}
