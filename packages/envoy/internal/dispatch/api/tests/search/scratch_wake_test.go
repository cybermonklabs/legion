//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

func TestScratchWake(t *testing.T) {
	for _, event := range []bool{false, true} {
		t.Run(fmt.Sprintf("event=%v", event), func(t *testing.T) {
			ctx := context.Background()
			objects := filestest.NewMemory()
			_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: objects})
			seedSearchItemsParent(t, database)
			testserver.StartFileTextExtractor(t, database, objects)
			searchItemsCommit(t, database, "an empty queue, as after the search worker", []searchItemsStatement{searchItemsSQL(`delete from search_items_queue`)})
			time.Sleep(2 * time.Second)
			id := uuid.NewString()
			statements := insertSearchFile(id, "scratch.log", "A log, wake.")
			if event {
				statements = append(statements, searchItemsSQL(`insert into events (artifact_id, seq, type, actor, payload, notify) values ($1, 1, 'artifact.version', $2, '{}', false)`, id, searchItemsAuthorJSON))
			}
			statements = append(statements, searchItemsSQL(`delete from search_items_queue where item_id = $1`, id))
			searchItemsCommit(t, database, "a file version whose queue row is gone", statements)
			var rows, log int
			if err := database.Pool.QueryRow(ctx, `select (select count(*) from search_items_queue), (select count(*) from events)`).Scan(&rows, &log); err != nil {
				t.Fatal(err)
			}
			t.Logf("SCRATCH queue rows %d, events %d", rows, log)
			began := time.Now()
			for time.Since(began) < 15*time.Second {
				var state string
				if err := database.Pool.QueryRow(ctx, `select state from file_text where artifact_id = $1::text::uuid`, id).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if state != "pending" {
					t.Logf("SCRATCH state %s after %v", state, time.Since(began).Round(time.Millisecond))
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Logf("SCRATCH still pending after %v", time.Since(began).Round(time.Second))
			searchItemsCommit(t, database, "the next write's event", []searchItemsStatement{searchItemsSQL(`insert into events (artifact_id, seq, type, actor, payload, notify) values ($1, 2, 'artifact.version', $2, '{}', false)`, id, searchItemsAuthorJSON)})
			for began := time.Now(); time.Since(began) < 15*time.Second; time.Sleep(20 * time.Millisecond) {
				var state string
				if err := database.Pool.QueryRow(ctx, `select state from file_text where artifact_id = $1::text::uuid`, id).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if state != "pending" {
					t.Logf("SCRATCH state %s %v after the next write", state, time.Since(began).Round(time.Millisecond))
					return
				}
			}
		})
	}
}
