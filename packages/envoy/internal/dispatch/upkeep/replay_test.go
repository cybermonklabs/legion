package upkeep_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPausedWorkerRecordsEachWriteUnderItsOwnTransaction(t *testing.T) {
	for _, scenario := range []string{"a replace delete and move", "b truncate", "b2 repeatable-read truncate", "c repeatable-read replacement", "d read-committed replacement", "e write during replay"} {
		t.Run(scenario, func(t *testing.T) {
			f := openFixture(t, true)
			f.api(t)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			issue := f.create(t, "Introducing the issue", "Version one.")
			var destination model.Issue
			if scenario[0] == 'a' {
				destination = f.create(t, "Destination", "")
				exec(t, f.Pool, `update artifacts set is_primary = false, slug = 'destination-original'
					where id = $1`, destination.PrimaryArtifactID)
			}
			drain(t, w, f)
			exec(t, f.Pool, `delete from search_upkeep_enqueues`)
			var want []audit
			add := func(key string) { want = append(want, queuedWrite(t, f, key)) }
			if scenario[0] == 'a' || scenario == "b truncate" {
				f.upload(t, issue.Key, "spec.md", "Version two.")
				add(issue.Key)
			}
			switch scenario {
			case "a replace delete and move":
				exec(t, f.Pool, `update artifact_versions set markdown = 'Replaced in place.'
					where artifact_id = $1 and number = 2`, issue.PrimaryArtifactID)
				add(issue.Key)
				f.upload(t, issue.Key, "spec.md", "Version three.")
				add(issue.Key)
				exec(t, f.Pool, `delete from artifact_versions where artifact_id = $1 and number = 3`, issue.PrimaryArtifactID)
				add(issue.Key)
				exec(t, f.Pool, `update artifacts set issue_key = $2 where id = $1`, issue.PrimaryArtifactID, destination.Key)
				add(issue.Key)
				add(destination.Key)
			case "b truncate":
				exec(t, f.Pool, `truncate artifact_versions cascade`)
				want = append(want, audit{key: issue.Key, hash: hash(currentText(t, f, issue.Key)), outcome: "repair"})
			case "b2 repeatable-read truncate", "c repeatable-read replacement":
				tx := begin(t, f, pgx.RepeatableRead)
				exec(t, tx, `select pg_current_snapshot()`)
				f.title(t, issue.Key, "Edit committed after the snapshot")
				add(issue.Key)
				statement, args := `truncate artifact_versions cascade`, []any(nil)
				if scenario[0] == 'c' {
					statement = `update artifact_versions set markdown = 'Retried replacement.' where artifact_id = $1`
					args = []any{issue.PrimaryArtifactID}
				}
				_, err := tx.Exec(t.Context(), statement, args...)
				sqlState(t, err, pgerrcode.SerializationFailure)
				must(t, tx.Rollback(t.Context()))
				retry := begin(t, f, pgx.RepeatableRead)
				exec(t, retry, statement, args...)
				must(t, retry.Commit(t.Context()))
				if scenario[0] == 'c' {
					add(issue.Key)
				} else {
					want = append(want, audit{key: issue.Key, hash: hash(currentText(t, f, issue.Key)), outcome: "repair"})
				}
			case "d read-committed replacement":
				const title = "Title held in its write"
				body := textAt(t, f, `select issue_embedding_text($1, issue_embedding_spec($2))`, title, issue.Key)
				barrier := holdTitle(t, f, title, false)
				write := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": title})
				storetest.WaitForLockWaiters(t, barrier, 1)
				tx := begin(t, f, pgx.ReadCommitted)
				replacement := async(func() error {
					_, err := tx.Exec(t.Context(), `update artifact_versions set markdown = 'New markdown.' where artifact_id = $1`, issue.PrimaryArtifactID)
					return err
				})
				waitForLocked(t, f, txPID(t, tx))
				must(t, barrier.Rollback(t.Context()))
				answered(t, testwait.Receive(t, "the title edit to commit", write), http.StatusOK)
				must(t, testwait.Receive(t, "the subsequent replacement to take the slot", replacement))
				add(issue.Key)
				if want[0].hash != hash(body) {
					t.Fatalf("the title edit committed with a different markdown hash: %+v", want[0])
				}
				must(t, tx.Commit(t.Context()))
				add(issue.Key)
			case "e write during replay":
				f.title(t, issue.Key, "API edit")
				add(issue.Key)
				entered, release := make(chan struct{}), make(chan struct{})
				w.AfterIssueMarks(func(ctx context.Context) error {
					close(entered)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				batch := async(func() error { _, err := w.Batch(t.Context()); return err })
				testwait.Receive(t, "the batch to hold the slot after reading marks", entered)
				tx := begin(t, f, pgx.ReadCommitted)
				pid := txPID(t, tx)
				write := async(func() error {
					_, err := tx.Exec(t.Context(), `update issues set title = 'Plain SQL edit' where key = $1`, issue.Key)
					return err
				})
				waitForLocked(t, f, pid)
				close(release)
				must(t, testwait.Receive(t, "the batch to commit before the SQL edit", batch))
				w.AfterIssueMarks(nil)
				requireAudits(t, f, want...)
				must(t, testwait.Receive(t, "the SQL edit to get the slot", write))
				must(t, tx.Commit(t.Context()))
				add(issue.Key)
			}
			drain(t, w, f)
			requireAudits(t, f, want...)
			requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
			if destination.Key != "" {
				requireQueue(t, f, destination.Key, currentText(t, f, destination.Key))
			}
			if n := number(t, f, `select count(*) from search_upkeep_mark_texts`); n != 0 {
				t.Fatalf("%d preserved markdown rows left after their marks were applied", n)
			}
		})
	}
}

// TestAVersionWriteWaitingOnASlotFollowsItsPrimaryArtifact: the document becomes its issue's primary one while the write of
// its version waits for the issue's slot. The writer looks again, and queues the text that its own write gave the issue. A
// move to another issue can't come in between: the write holds the document's row, whose issue is part of a key.
func TestAVersionWriteWaitingOnASlotFollowsItsPrimaryArtifact(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Title", "The first document.")
	second := f.create(t, "Another title", "Before the replacement.").PrimaryArtifactID
	exec(t, f.Pool, `update artifacts set issue_key = $2, is_primary = false, slug = 'second' where id = $1`, second, issue.Key)
	drain(t, w, f)

	change := begin(t, f, pgx.ReadCommitted)
	storetest.HoldUpkeepSlot(t, change, "issue", issue.Key)
	replacement := begin(t, f, pgx.ReadCommitted)
	var xid string
	must(t, replacement.QueryRow(t.Context(), `select pg_current_xact_id()::text`).Scan(&xid))
	write := async(func() error {
		_, err := replacement.Exec(t.Context(), `update artifact_versions set markdown = 'After the change.'
			where artifact_id = $1 and number = 1`, second)
		return err
	})
	storetest.WaitForLockWaiters(t, change, 1)
	exec(t, change, `update artifacts set is_primary = false where id = $1`, issue.PrimaryArtifactID)
	exec(t, change, `update artifacts set is_primary = true where id = $1`, second)
	must(t, change.Commit(t.Context()))
	must(t, testwait.Receive(t, "the version replacement to get the slot", write))
	must(t, replacement.Commit(t.Context()))

	drain(t, w, f)
	want := currentText(t, f, issue.Key)
	if !strings.Contains(want, "After the change.") {
		t.Fatalf("the issue's text is %q, want that of its new primary document", want)
	}
	requireQueue(t, f, issue.Key, want)
	if n := number(t, f, `select count(*) from search_upkeep_enqueues
		where id = $1 and write_xid = $2::text::xid8 and content_hash = $3 and outcome = 'queued'`,
		issue.Key, xid, hash(want)); n != 1 {
		t.Fatalf("the version write queued the issue's new text %d times under its own transaction, want 1", n)
	}
}

func waitForLocked(t *testing.T, f *fixture, pid int32) {
	t.Helper()
	testwait.Eventually(t, "the transaction to wait on another writer", func() bool {
		return number(t, f, `select cardinality(pg_blocking_pids($1))`, pid) != 0
	})
}

func gate(t *testing.T, f *fixture, on, kept bool) {
	t.Helper()
	g, err := upkeep.ReadGate(t.Context(), f.Pool)
	must(t, err)
	if g.On != on || g.KeptTriggers != kept {
		t.Fatalf("gate = %+v, want on=%v kept=%v", g, on, kept)
	}
}
