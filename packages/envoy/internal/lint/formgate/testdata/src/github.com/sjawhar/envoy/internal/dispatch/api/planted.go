package api

import (
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// Writers the census must name, each reported at its name.

func plantedReopen(exec func(string, ...any), id string) { // want `^formgate: plantedReopen in internal/dispatch/api/planted\.go writes a statement that opens an ask`
	exec(`update asks set state = 'open' where id = $1`, id)
}

func plantedRestore(exec func(string, ...any), id, state string) { // want `^formgate: plantedRestore in internal/dispatch/api/planted\.go writes a statement that opens an ask`
	exec("update public.asks\n\t\tset state = $2, answer = null where id = $1", id, state)
}

const plantedReopenSQL = "update asks set state = 'open' where id = $1" // want `^formgate: plantedReopenSQL in internal/dispatch/api/planted\.go writes a statement that opens an ask`

// plantedUse passes the constant on, and is not named for it.
func plantedUse(exec func(string, ...any), id string) {
	exec(plantedReopenSQL, id) // allowed: a bare name of a constant is the statement of its own declaration
}

var plantedCopy = pgx.Identifier{"asks"} // want `^formgate: plantedCopy in internal/dispatch/api/planted\.go writes a statement that opens an ask`

func plantedMerge(exec func(string, ...any)) { // want `^formgate: plantedMerge in internal/dispatch/api/planted\.go writes a statement that opens an ask`
	exec(`merge into asks using incoming on asks.id = incoming.id when not matched then insert (id, state) values (incoming.id, 'open')`)
}

func plantedCopyStatement(exec func(string, ...any)) { // want `^formgate: plantedCopyStatement in internal/dispatch/api/planted\.go writes a statement that opens an ask`
	exec(`copy public.asks (id, state) from stdin`)
}

// plantedNarrow writes statements that open no ask.
func plantedNarrow(exec func(string, ...any), id string) {
	exec(`update asks set state = 'answered' where id = $1`, id)        // allowed: an update that writes no open state
	exec(`insert into asks_archive (id) values ($1)`, id)               // allowed: another table
	exec(`update asks set body = $2 where id = $1 returning state`, id) // allowed: the state after the set list is no assignment
}

// Second callers the caller part must refuse, each reported at its call.

func plantedApprove() error {
	return docs.QueueReview(docs.ReviewKindPerson) // want `^formgate: the calls the form gate's census rests on moved: docs\.QueueReview\(person\) is called from plantedApprove, plantedLedgerApprove, queueApprovalReviews; formgate\.ApprovalCallers says queueApprovalReviews`
}

func plantedLedgerApprove(ledger *docs.Ledger) error {
	return ledger.QueueReview(docs.ReviewKindPerson) // want `^formgate: the calls the form gate's census rests on moved: docs\.QueueReview\(person\) is called from`
}

func (s *server) plantedQueueApproval() error {
	return s.queueApprovalReviews() // want `^formgate: the calls the form gate's census rests on moved: queueApprovalReviews is called from plantedQueueApproval, recordAnswer, recordReview; formgate\.ApprovalCallers says recordAnswer, recordReview`
}

func plantedRestoreAll(ids []string) {
	docs.WriteRestoredAsks(ids) // want `^formgate: the calls the form gate's census rests on moved: docs\.WriteRestoredAsks is called from openRestoredRequests, plantedRestoreAll, prepareRestoration; formgate\.ApprovalCallers says openRestoredRequests, prepareRestoration`
}

func plantedPlanReview() error {
	return docs.QueueReview(docs.ReviewKindPlanReview) // allowed: a plan review's write is no person's review
}

// plantedReopenChange is a second builder of a reopen of an ask.
func plantedReopenChange(id string) asks.Settled {
	return asks.Settle(id, asks.Reopened()) // want `^formgate: asks\.Reopened: plantedReopenChange in internal/dispatch/api/planted\.go builds a change of an ask's answer state that can leave the ask open`
}

// askOpening returns the rule's own pattern, its words apart by \s+.
func askOpening() *regexp.Regexp {
	return regexp.MustCompile(`\binsert\s+into\s+asks\b`) // allowed: the pattern folds to no statement that opens an ask
}
