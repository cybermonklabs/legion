package cievents

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedSuite(t *testing.T, pool *store.Pool, id int64, repo string, repoID int64, sha string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug,
		status, conclusion, latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, first_stored_at,
		last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, $5, $6, 'completed', 'success', 1, true, $7, 1, $7, $7, 1, $8, 'seeded')`,
		id, repoID, repo, sha, testApp, testAppSlug, testStart, testEpoch); err != nil {
		t.Fatal(err)
	}
}

func rowText(t *testing.T, pool *store.Pool, sql string, args ...any) string {
	t.Helper()
	var text string
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

// renamedSuites applies, in one batch, answers under a repository's old name to the reads of check
// suites 9502 and 9501 of head A, whose bodies do not parse, so the batch parks them and records
// each read on the suite's row, or on a stub where the record lacks it; where seeded, the record
// holds both suites under the old name with the repository id repoID, and no check run that names
// that name, and otherwise it holds neither. The batch parks 9502 and stops; a live batch of both
// suites under the repository's new name, with GitHub's id of the repository, begins. Once the live
// batch waits on a lock, the parked batch goes on. Both commit. The control applies the answers in
// their order with no lock of the batch's: it holds 9502, its row or its new stub, and waits for
// 9501, which the live batch locked or inserted before it waited for 9502, and Postgres ends one of
// them with its deadlock (SQLSTATE 40P01).
func renamedSuites(t *testing.T, repoID int64, seeded bool) {
	for _, tc := range []struct {
		name    string
		control bool
	}{
		{name: "the batch as the intake applies it"},
		{name: "the answers applied in their order without the batch's locks, the control", control: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			a := headSHA(104)
			const oldName, newName = "octo-org/octo-old", "octo-org/octo-new"
			if seeded {
				seedSuite(t, pool, 9501, oldName, repoID, a)
				seedSuite(t, pool, 9502, oldName, repoID, a)
			}
			malformed := func(id int64, seq uint64) Raw {
				return rawOf(t, repairOf(t, contracts.RepairInput{
					Kind: contracts.GithubCheckSuite, Repo: oldName, ObjectID: id, HeadSHA: a, Need: "4",
					Reason: contracts.RepairUnresolved, Boundary: 1, BoundaryEpoch: testEpoch, ReadAt: time.Now(), Status: 200,
					Phase: contracts.RepairPhaseObject, Body: json.RawMessage(`{"id":"not a number"}`),
				}, seq))
			}
			live := func(id int64, seq uint64) Raw {
				return rawOf(t, deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
					"action": "completed", "check_suite": newTestSuite(id, a, 1, time.Now()).object(t),
					"repository": map[string]any{"id": testRepoID, "full_name": newName, "name": "octo-new", "default_branch": "main"},
				}), seq))
			}
			parked := []Raw{malformed(9502, 10), malformed(9501, 11)}

			paused, resume := make(chan struct{}), make(chan struct{})
			suites := CheckSuiteHandler()
			apply := suites.Apply
			suites.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				if msg.StreamSeq == 11 {
					close(paused)
					select {
					case <-resume:
					case <-time.After(30 * time.Second):
					}
				}
				return apply(ctx, tx, msg)
			}
			registry := NewRegistry(suites)
			parkedDone := make(chan error, 1)
			go func() {
				parkedDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
					if !tc.control {
						_, err := ApplyBatch(ctx, tx, registry, parked)
						return err
					}
					for _, raw := range parked {
						if _, err := applyOne(ctx, tx, registry, decodeRaw(raw), false); err != nil {
							return err
						}
					}
					return nil
				})
			}()
			testwait.Receive(t, "the batch to park 9502 and stop", paused)
			liveDone := make(chan error, 1)
			go func() {
				liveDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
					_, err := ApplyBatch(ctx, tx, NewRegistry(CheckSuiteHandler()), []Raw{live(9501, 20), live(9502, 21)})
					return err
				})
			}()
			testwait.Until(t, "the live batch to wait on a lock", func() (string, bool) { return lockWaiters(t, pool) })
			close(resume)
			parkedErr := testwait.Receive(t, "the parked batch to end", parkedDone)
			liveErr := testwait.Receive(t, "the live batch to end", liveDone)
			if tc.control {
				if !isDeadlock(parkedErr) && !isDeadlock(liveErr) {
					t.Errorf("the control did not deadlock (parked: %v; live: %v): it shows nothing", parkedErr, liveErr)
				}
				return
			}
			if parkedErr != nil || liveErr != nil {
				t.Errorf("the parked batch ended %v and the live batch %v, want both committed", parkedErr, liveErr)
			}
		})
	}
}

// Answers under a repository's old name whose bodies do not parse, to reads of suites the record
// holds under that name with the repository's id, never deadlock with a live batch of the same
// suites under the repository's new name: both batches take the suites' object locks, and the
// answers' batch also takes the hold locks of the head the suites' stored rows name, the
// repository's id among them (renamedSuites; TestAnOldNameAnswerTakesTheHoldLockOfItsStoredRowsRepositoryID
// keeps the stored id on its own).
//
// Mutant (fails): neither object locks nor the stored rows' heads (the first case deadlocks).
func TestMalformedAnswersUnderARepositorysOldNameNeverDeadlockWithALiveBatchUnderItsNewName(t *testing.T) {
	t.Parallel()
	renamedSuites(t, testRepoID, true)
}

// An answer that names no commit still changes the run its id names, so its batch takes the hold
// locks of the head the run's stored row names before any row: the record holds run 1401 of head A;
// while another transaction holds A's lock, the batch of a 404 to the run's read whose envelope
// names no commit waits and leaves the run's row as it was; once the lock is let go, it records the
// 404 on the run's row.
//
// Mutant (fails): head locks only of the commit a message names (the batch writes the row at once).
func TestAnAnswerThatNamesNoCommitTakesItsStoredHeadsLockFirst(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	a := headSHA(103)
	insertRun(t, pool, testRun{id: 1401, suite: 9401, sha: a, repo: testRepo}, 1)
	row := func() string {
		return rowText(t, pool, `select row_to_json(r)::text from ci_check_runs r where check_run_id = 1401`)
	}
	before := row()
	headless := rawOf(t, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: 1401, Need: "4", Reason: contracts.RepairUnresolved,
		Boundary: 1, BoundaryEpoch: testEpoch, ReadAt: time.Now(), Status: 404, Phase: contracts.RepairPhaseObject,
	}, 10))
	err := applyWhileHeadHeld(t, pool, testRepo, a, headless, func() {
		if got := row(); got != before {
			t.Errorf("the batch changed run 1401 while another transaction held A's hold lock:\n%s\nwant\n%s", got, before)
		}
	})
	if err != nil {
		t.Fatalf("the batch: %v", err)
	}
	if row() == before {
		t.Errorf("after the batch run 1401 is as it was, want the 404 recorded on it")
	}
}
