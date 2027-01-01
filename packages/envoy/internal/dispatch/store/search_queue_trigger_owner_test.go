package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

// TestARequestsVersionOfAPrimaryDocumentQueuesItsIssueForSearch closes the search queue to requests, as its policy will,
// and writes a version of an issue's primary document as a request. The version holds no text, whose trigger queues the
// issue too.
func TestARequestsVersionOfAPrimaryDocumentQueuesItsIssueForSearch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	const write = `insert into artifact_versions (artifact_id, number) values ('@d1', 1)`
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
	queues := func(tx pgx.Tx) (queued bool) {
		queueExec(t, tx, write)
		queueExec(t, tx, "reset role")
		if err := tx.QueryRow(t.Context(), `select exists (select from search_items_queue where kind = 'issue' and item_id = 'CORE-1')`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued
	}

	asRequest(func(tx pgx.Tx) {
		if !queues(tx) {
			t.Error("the version of the issue's document queues no read of the issue")
		}
	})
	asRequest(func(tx pgx.Tx) {
		if queues(tx) {
			t.Error("control: the version queues its issue without the trigger")
		}
	}, "drop trigger artifact_versions_search_items_queue on artifact_versions")
	asRequest(func(tx pgx.Tx) {
		_, err := tx.Exec(t.Context(), queueSQL(write))
		wantInsufficientPrivilege(t, "the version while the trigger has the rights of its caller", err)
	}, "alter function public.artifact_versions_search_items_queue() security invoker")
}
