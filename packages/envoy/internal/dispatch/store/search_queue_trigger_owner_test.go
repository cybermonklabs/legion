package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestARequestsVersionOfAPrimaryDocumentQueuesItsIssueForSearch closes the search queue to requests, as its policy will,
// and writes a version of an issue's primary document as a request.
func TestARequestsVersionOfAPrimaryDocumentQueuesItsIssueForSearch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedQueueRows(t, database)
	const write = `insert into artifact_versions (artifact_id, number, markdown) values ('@d1', 1, 'See CORE-2')`
	asRequest := func(run func(pgx.Tx), before ...string) {
		inQueueTx(t, database, "", func(tx pgx.Tx) {
			for _, statement := range append([]string{
				"delete from search_items_queue",
				"alter table search_items_queue enable row level security",
				"revoke all on search_items_queue from dispatch_app",
			}, before...) {
				queueExec(t, tx, statement)
			}
			queueRequest(t, tx)
			run(tx)
		})
	}

	asRequest(func(tx pgx.Tx) {
		queueExec(t, tx, write)
		queueExec(t, tx, "reset role")
		var queued bool
		if err := tx.QueryRow(t.Context(), `select exists (select from search_items_queue where kind = 'issue' and item_id = 'CORE-1')`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if !queued {
			t.Error("the version of the issue's document queues no read of the issue")
		}
	})

	asRequest(func(tx pgx.Tx) {
		_, err := tx.Exec(t.Context(), queueSQL(write))
		wantQueueRefusal(t, "the version while the trigger has the rights of its caller", err)
	}, "alter function public.artifact_versions_search_items_queue() security invoker")
}
