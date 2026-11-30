package outbox

//ci:reads packages/daemon/internal/store/owner_steps_refused_tasks_extract.txt os.ReadFile (rollbackExtract, ../../../../daemon/internal/store): the copy of the guide's statements whose third, the unpublished count, TestTheRollbacksUnpublishedCountReadsOnlyWhatTheOutboxPublishes runs on Dispatch's own store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// rollbackExtract is the daemon's copy of the four statements docs/kubernetes.md gives to park
// each issue whose plan the release before the daemon's own refuses, under "Rolling back the release
// whose owner does a step of any role". Its third, the unpublished count, runs on Dispatch's
// database, which this package's store is.
var rollbackExtract = filepath.Join("..", "..", "..", "..", "daemon", "internal", "store", "owner_steps_refused_tasks_extract.txt")

// rollbackUnpublishedCount is the third statement of rollbackExtract, with project put in for
// <PROJECT>: the statements under the file's `#` header each end with a line that ends with ";".
func rollbackUnpublishedCount(t *testing.T, project string) string {
	t.Helper()
	raw, err := os.ReadFile(rollbackExtract)
	if err != nil {
		t.Fatalf("read %s: %v", rollbackExtract, err)
	}
	body := string(raw)
	for strings.HasPrefix(body, "#") {
		_, body, _ = strings.Cut(body, "\n")
	}
	statements := strings.SplitAfter(strings.TrimSpace(body), ";\n")
	if len(statements) != 4 {
		t.Fatalf("%s holds %d statements under its header, want four: the list, the acts, the unpublished count and the check", rollbackExtract, len(statements))
	}
	count := strings.TrimSpace(statements[2])
	if !strings.Contains(count, "from events") {
		t.Fatalf("the third statement of %s reads no events of Dispatch:\n%s", rollbackExtract, count)
	}
	return strings.ReplaceAll(count, "<PROJECT>", project)
}

// TestTheRollbacksUnpublishedCountReadsOnlyWhatTheOutboxPublishes runs the guide's unpublished
// count, the drain read an operator makes on Dispatch's database before the daemon of a project
// that rolls back stops, over four events of that project's issue as this store holds them: one
// that waits to be published, one that awaits a retry of its publish, one the outbox published,
// and one pending subscription command, which the outbox never publishes (readBatchSQL reads none)
// and whose completion appends an event of its own. The count is two: the events the outbox still
// publishes, and no more. An event of another project, waiting too, is not counted.
func TestTheRollbacksUnpublishedCountReadsOnlyWhatTheOutboxPublishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Rolls back', 'alice'), ('DEMO', 'Stays', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'Moved to backlog', '{"kind":"user","id":"alice"}', 'U'),
			('DEMO-1', 'DEMO', 1, 'Of another project', '{"kind":"user","id":"alice"}', 'V');
		insert into events (issue_key, seq, type, actor, payload, notify) values
			('ACME-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"status":"backlog"}', true);
		insert into events (issue_key, seq, type, actor, payload, notify, attempt_count, next_attempt_at) values
			('ACME-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"labels":[]}', true, 1, now() + interval '1 hour');
		insert into events (issue_key, seq, type, actor, payload, notify) values
			('ACME-1', 3, 'subscription.remove_requested', '{"kind":"user","id":"alice"}', '{"session_id":"gone","pending":true}', true),
			('DEMO-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"status":"todo"}', true);
		insert into events (issue_key, seq, type, actor, payload, notify, published_at) values
			('ACME-1', 4, 'issue.updated', '{"kind":"user","id":"alice"}', '{"title":"Moved to backlog"}', true, now());
	`); err != nil {
		t.Fatalf("seed the events: %v", err)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, rollbackUnpublishedCount(t, "ACME")).Scan(&count); err != nil {
		t.Fatalf("run the unpublished count: %v", err)
	}
	if count != 2 {
		t.Fatalf("the unpublished count of ACME = %d, want 2: the event waiting to be published and the one awaiting a retry, and not the published one, the pending subscription command or DEMO's event", count)
	}
}
