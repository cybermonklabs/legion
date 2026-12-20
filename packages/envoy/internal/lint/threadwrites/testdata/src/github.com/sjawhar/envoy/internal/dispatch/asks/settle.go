// Package asks writes an ask's answer state.
package asks

// Tx runs a statement.
type Tx interface {
	Exec(sql string, args ...any)
}

// Queue sets an ask's answer, a listed site.
func Queue(tx Tx, id string) {
	tx.Exec(`update asks
	   set answer = $2
	 where id = $1`, id, "Yes") // allowed: a listed site
}

// Answered records an answer.
func Answered(tx Tx, id string) {}

// Resolved records a decline.
func Resolved(tx Tx, id string) {}

// Restored records a restored ask's answer.
func Restored(tx Tx, id string) {}

// Recorded records an answer an event caught up.
func Recorded(tx Tx, id string) {}

// Reopened clears an answer.
func Reopened(tx Tx, id string) {}

// AnswerFacts writes an ask's answer facts.
func AnswerFacts(tx Tx, id string) {}

// reopen clears an answer through Reopened, inside package asks.
func reopen(tx Tx, id string) {
	Reopened(tx, id) // allowed: a call inside package asks is not qualified by the name asks
}
