package api

import (
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// The deleted control's writers the census must name, each reported at its name.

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

// plantedNarrow writes statements that open no ask.
func plantedNarrow(exec func(string, ...any), id string) {
	exec(`update asks set state = 'answered' where id = $1`, id)        // allowed: an update that writes no open state
	exec(`insert into asks_archive (id) values ($1)`, id)               // allowed: another table
	exec(`update asks set body = $2 where id = $1 returning state`, id) // allowed: the state after the set list is no assignment
}

// The deleted control's second callers the caller part must refuse, each reported at its call.

func plantedApprove() error {
	return docs.QueueReview(docs.ReviewKindPerson) // want `^formgate: the calls the form gate's census rests on moved: docs\.QueueReview\(person\) is called from plantedApprove, plantedLedgerApprove, queueApprovalReviews; formgate\.ApprovalCallers says queueApprovalReviews`
}

func plantedLedgerApprove(ledger *docs.Ledger) error {
	return ledger.QueueReview(docs.ReviewKindPerson) // want `^formgate: the calls the form gate's census rests on moved: docs\.QueueReview\(person\) is called from`
}

func plantedRestoreAll(ids []string) {
	docs.WriteRestoredAsks(ids) // want `^formgate: the calls the form gate's census rests on moved: docs\.WriteRestoredAsks is called from plantedRestoreAll, prepareRestoration, prepareRestoration; formgate\.ApprovalCallers says prepareRestoration, prepareRestoration`
}

func plantedPlanReview() error {
	return docs.QueueReview(docs.ReviewKindPlanReview) // allowed: a plan review's write is no person's review
}

// plantedReopenChange is the deleted control's second builder of a reopen of an ask.
func plantedReopenChange(id string) asks.Settled {
	return asks.Settle(id, asks.Reopened()) // want `^formgate: asks\.Reopened: plantedReopenChange in internal/dispatch/api/planted\.go builds a change of an ask's answer state that can leave the ask open`
}

// askOpening returns the rule's own pattern, its words apart by \s+.
func askOpening() *regexp.Regexp {
	return regexp.MustCompile(`\binsert\s+into\s+asks\b`) // allowed: the pattern folds to no statement that opens an ask
}
