package cievents

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Answers under a repository's old name whose bodies do not parse, to reads of suites the record
// does not hold yet, never deadlock with a live batch of the same suites under the repository's new
// name, though the two batches share no head lock and neither finds a row to lock: each batch takes
// a lock of each object it writes, keyed by its kind and GitHub's id and taken for ids the record
// holds no row of, before any row (renamedSuites).
//
// Mutant (fails): no lock of an object the record holds no row of (the first case deadlocks on the
// two batches' uncommitted inserts).
func TestAnswersAndALiveBatchOfSuitesTheRecordLacksNeverDeadlockAcrossARename(t *testing.T) {
	t.Parallel()
	renamedSuites(t, testRepoID, false)
}

// An answer under a repository's old name takes the hold lock keyed by the repository id the
// record's stored row of its object holds: the record holds suite 9601 of head A under the old name
// with the repository's id, and no check run names that name; while another transaction holds the
// lock of that id and A, the batch of an old-name answer to 9601's read, whose body does not parse,
// waits; once the lock is let go, it parks the answer.
//
// Mutant (fails): the head locks of a stored row without its repository id (the batch does not
// wait).
func TestAnOldNameAnswerTakesTheHoldLockOfItsStoredRowsRepositoryID(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	a := headSHA(106)
	const oldName = "octo-org/octo-old"
	seedSuite(t, pool, 9601, oldName, testRepoID, a)
	answer := rawOf(t, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckSuite, Repo: oldName, ObjectID: 9601, HeadSHA: a, Need: "4",
		Reason: contracts.RepairUnresolved, Boundary: 1, BoundaryEpoch: testEpoch, ReadAt: time.Now(), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: json.RawMessage(`{"id":"not a number"}`),
	}, 10))
	idKeyLock := `select pg_advisory_xact_lock(hashtext('ci_lane_head_holds'), hashtext('id:' || $1::bigint || '@' || $2))`
	if err := applyWhileHeld(t, pool, idKeyLock, []any{int64(testRepoID), a}, answer, func() {}); err != nil {
		t.Fatalf("the batch: %v", err)
	}
}
