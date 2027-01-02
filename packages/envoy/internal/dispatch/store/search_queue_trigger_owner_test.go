package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// TestARequestsWriteQueuesItsItemForSearch writes each kind of searched item as a request, while search_items_queue is
// closed to requests. The trigger of each write queues the item, because its function runs as the tables' owner. A version
// of an issue's primary document holds no text, and it queues the issue. The control gives the function the rights of its
// caller, and then the write is refused.
func TestARequestsWriteQueuesItsItemForSearch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	for _, test := range []struct {
		name, function, write, kind, id string
	}{
		{"an issue's new title", "issues_search_items_queue()", `update issues set title = 'Renamed' where key = 'CORE-2'`, "issue", "CORE-2"},
		{"a comment's new text", "search_items_queue_by_id()", `update comments set body = 'Changed' where id = '@c1'`, "comment", "@c1"},
		{"an ask's new question", "search_items_queue_by_id()", `update asks set question = 'Which one?' where id = '@a1'`, "ask", "@a1"},
		{"a new message", "messages_search_items_queue()", `insert into messages (id, issue_key, author, body) values ('@e1', 'CORE-1', '@alice', 'Hello')`, "message", "@e1"},
		{"a document's new name", "search_items_queue_by_id()", `update artifacts set name = 'renamed.md' where id = '@d2'`, "document", "@d2"},
		{"a version of an issue's primary document", "artifact_versions_search_items_queue()", `insert into artifact_versions (artifact_id, number) values ('@d1', 1)`, "issue", "CORE-1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			queued := fmt.Sprintf(`select exists (select from search_items_queue where kind = '%s' and item_id = '%s')`, test.kind, test.id)
			inQueueTx(t, database, "", func(tx pgx.Tx) {
				queueExec(t, tx, "delete from search_items_queue")
				queueRequest(t, tx)
				queueExec(t, tx, test.write)
				queueExec(t, tx, "reset role")
				var held bool
				if err := tx.QueryRow(t.Context(), queueSQL(queued)).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if !held {
					t.Errorf("the write queues no read of %s %s", test.kind, test.id)
				}
			})
			inQueueTx(t, database, "", func(tx pgx.Tx) {
				queueExec(t, tx, "alter function public."+test.function+" security invoker")
				queueRequest(t, tx)
				_, err := tx.Exec(t.Context(), queueSQL(test.write))
				wantInsufficientPrivilege(t, "the write while "+test.function+" has the rights of its caller", err)
			})
		})
	}
}
