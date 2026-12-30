//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seededIssuePayload(t testing.TB, status string, changed ...string) string {
	t.Helper()
	fields := map[string]any{"status": status}
	if len(changed) > 0 {
		fields["changed"] = changed
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode an issue event payload: %v", err)
	}
	return string(payload)
}

func retractedAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return speedcorpus.RetractedAdvancesTuple(issueKey, priority, at)
}

const issuesLastEventAtFillMigration = "20261125144002_issues_last_event_at_backfill.up.sql"

func fillNewestEventPairs(t *testing.T, database *store.Store) {
	t.Helper()
	sql, err := os.ReadFile("../../../store/migrations/" + issuesLastEventAtFillMigration)
	if err != nil {
		t.Fatalf("read %s: %v", issuesLastEventAtFillMigration, err)
	}
	if _, err := database.Pool.Exec(context.Background(), string(sql)); err != nil {
		t.Fatalf("apply %s: %v", issuesLastEventAtFillMigration, err)
	}
}
