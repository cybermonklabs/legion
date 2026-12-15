package textcheck

//ci:reads packages/envoy/**/*.go TestEveryMovedWaitsTransactionIsInTheServerProgramWithItsWayAndBound runs go list -deps ./cmd/dispatch from packages/envoy (../..) and parses each non-test Go file of every package of this module it lists

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// inventoriedTransaction is one transaction of the server program: the way it opens
// (transactionWays) and the bound its whole transaction keeps, or none and why.
type inventoriedTransaction struct {
	way   string
	bound transactionBound
}

// acquiredBegin is the way of a transaction opened on a connection taken from a pool: a
// store.Pool.RunHolding's, after the waits it holds outside, and one on the merge window's lease.
const acquiredBegin = "Begin on a connection held from Pool.Acquire"

// publicationReceiptBound is the bound of the window's writes of a publication's attempt, which a
// lost session's receipt of the same attempt can hold.
var publicationReceiptBound = transactionBound{text: "none",
	why: "one or two writes by key on the lease connection; the only other writer of the attempt's row is a lost session's receipt (mergewindow.(*Evaluator).publicationReceipt), " +
		"one update by key under duty.LeaseCall's deadline, whose plan reads the attempts through their primary key's index and scans nothing sequentially, " +
		"which keeps it one probe of one row at any size of the table (TestALostCreatesRecoveryAnswersAtOnceBesideAHeldAttempt asserts that plan): that holder bounds the wait; no statement_timeout"}

// movedWaitTransactions is the inventory of the transactions whose waits for another process's lock
// are held before BEGIN or made tries, of the window's writes that a lost receipt bounds, and of the
// bm25 compaction's, which refuse each such wait at their lock_timeout, keyed as
// transactionSources keys a function.
var movedWaitTransactions = map[string]inventoriedTransaction{
	"internal/dispatch/mergebot/mergebotstore.(*Store).runStaging": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "StartStaging, transition, RecordStagingRefsDeleted and ConsumeStagingHalf: the repository's StagingKey, and the staging's row or the repository's in-flight row, " +
			"are waited for on the held connection before BEGIN and taken at once or NOWAIT in its first round trip; inside it reads and writes one repository's staging rows by key and makes no network call; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).RetireStagingHalf": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the members' head link read locks, read in key order on the pool first (headLinkReadsInKeyOrder), then StagingKey, each member's head row and the parent's row " +
			"are waited for before BEGIN and taken at once or NOWAIT inside; it reads the members' head versions and writes the parent's row; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).ClaimStagingStep": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "stagingClaimKey is held before BEGIN; its one upsert of the repository's claim row is a try (store.TryWrite, lock_timeout 1 ms), a busy row waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).saveHalfCursor": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "stagingClaimKey is held before BEGIN; its one upsert of the repository's claim row is a try (store.TryWrite, lock_timeout 1 ms), a busy row waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).ClaimTreeStep": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "treeClaimKey is held before BEGIN; its one upsert of the repository's claim row is a try (store.TryWrite, lock_timeout 1 ms), a busy row waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).StartTreeCheck": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "one insert of one tree check, a try (store.TryWrite, lock_timeout 1 ms); another transaction's row or uncommitted insert is waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).AdvanceTreeCheck": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "one update of one tree check by key, a try (store.TryWrite, lock_timeout 1 ms); a busy row is waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/mergebot/mergebotstore.(*Store).RecordTreeReconciled": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "one update of one tree check by key, a try (store.TryWrite, lock_timeout 1 ms); a busy row is waited for in rolled-back tries outside it; no statement_timeout"}},
	"internal/dispatch/api.(*MergeBotTeller).Tell": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "the departure's issue's owner lock, where it names an issue, then the repository's StagingKey are held before BEGIN, and the departure's row and the staging's row " +
			"are waited for before BEGIN and taken NOWAIT in its first round trip (mergebotstore.TellHold); a busy legacy owner row is waited for outside it (store.RetryHeld); " +
			"inside it inserts the tell, whose trigger marks the departure and the staging told, and queues one issue comment; no statement_timeout"}},
	"internal/dispatch/store.(*Store).drainSearchItemsQueue": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the search items lock is held before BEGIN; a batch reads at most SearchItemsQueueBatch queue rows, 64 at a time, and writes the items whose text fits SearchItemsBatchBytes, " +
			"past its first item, which it writes whatever its size; with the bm25 indexes' compaction manual, a batch at that budget stayed under 1.5 s with every page it read charged at 0.687 ms, " +
			"and one document of the largest size under 2.5 s; no statement_timeout"}},
	"internal/dispatch/store.(*Store).fillBM25CountsBatch": {way: "Pool.BeginHolding", bound: transactionBound{text: "none",
		why: "the search items lock is held before BEGIN and the progress row taken NOWAIT, a held one answered with ErrBM25CountsFillYielded; " +
			"the batch's size follows the time its last one held the lock (nextBM25CountsFillBatch); no statement_timeout"}},
	"internal/dispatch/store.(*Store).ReopenStaleBM25CountsFill": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "it holds no lock before BEGIN; its one update of the progress row, whose condition reads the stamp index's two ends, is a try (store.TryWrite, lock_timeout 1 ms), " +
			"and a held row ends it with ErrBM25CountsFillYielded, waiting for nothing; no statement_timeout"}},
	"internal/dispatch/mergewindow.(*Evaluator).recoverLostCreates": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "on the lease connection; each write is a try (store.TryWrite, lock_timeout 1 ms), so a row another transaction holds, a lost session's receipt (publicationReceipt) among them, " +
			"ends it with an error and the pass leaves the head unread for the next; no statement_timeout"}},
	"internal/dispatch/mergewindow.holdLostCreate": {way: acquiredBegin, bound: transactionBound{text: "none",
		why: "on the lease connection; its one update of the attempt by key is a try (store.TryWrite, lock_timeout 1 ms), so a held row ends it with an error and leaves the hold beginPublication set; no statement_timeout"}},
	"internal/dispatch/mergewindow.beginPublication":   {way: acquiredBegin, bound: publicationReceiptBound},
	"internal/dispatch/mergewindow.refusePublication":  {way: acquiredBegin, bound: publicationReceiptBound},
	"internal/dispatch/mergewindow.confirmPublication": {way: acquiredBegin, bound: publicationReceiptBound},
	"internal/dispatch/store.(*Store).inBM25Pass": {way: "Pool.Begin", bound: transactionBound{function: "internal/dispatch/store.(*Store).inBM25Pass", text: "bounds.setting()",
		why: "each read of a bm25 index's levels, each bm25_compact_step and each read or write of the rebuilds' record (search_index_rebuilds) of the bm25 compaction (api.RunBM25Compaction) is one statement in a transaction of its own, " +
			"after set local statement_timeout and lock_timeout (store.BM25Bounds: api's bm25CompactionBounds, 2 s and 100 ms): Postgres ends the statement at 2 s, " +
			"and a pass it ends publishes nothing, and refuses each wait for another session's lock, the index's maintenance lock among them, at 100 ms; " +
			"the transaction is its BEGIN, the settings, the one statement and its COMMIT"}},
}

// Each transaction of movedWaitTransactions is a function of the server program, opens a way
// transactionWays lists, and states its whole-transaction bound, or none with why (boundFault).
func TestEveryMovedWaitsTransactionIsInTheServerProgramWithItsWayAndBound(t *testing.T) {
	t.Parallel()
	program := readServerProgram(t)
	var faults []string
	for function, transaction := range movedWaitTransactions {
		if _, ok := program.functions[function]; !ok {
			faults = append(faults, fmt.Sprintf("transaction %s: no function of the server program has that name", function))
		}
		if _, ok := transactionWays[transaction.way]; !ok {
			faults = append(faults, fmt.Sprintf("transaction %s opens by %q, which transactionWays does not list", function, transaction.way))
		}
		if fault := boundFault(program, transaction.bound); fault != "" {
			faults = append(faults, fmt.Sprintf("transaction %s: %s", function, fault))
		}
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		t.Fatalf("%d faults in the inventory of the moved waits' transactions:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}
