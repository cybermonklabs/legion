package docs

import (
	"cmp"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
)

// plantedCarry is the deleted control's carry that writes a person's approval with no gate.
func plantedCarry(reviewKind string) error {
	kind := cmp.Or(reviewKind, ReviewKindPerson)
	return QueueReview(kind) // want `^formgate: the calls the form gate's census rests on moved: docs: QueueReview\(person\) is called from QueueReview, plantedCarry, plantedLedgerCarry, writeCarriedReview; formgate\.ApprovalCallers says writeCarriedReview`
}

// plantedLedgerCarry is the deleted control's carry through a ledger with no gate.
func plantedLedgerCarry(ledger *Ledger, reviewKind string) error {
	kind := cmp.Or(reviewKind, ReviewKindPerson)
	return ledger.QueueReview(kind) // want `^formgate: the calls the form gate's census rests on moved: docs: QueueReview\(person\) is called from`
}

// QueueReview on another receiver than the ledger is no writer of a review but a caller of one:
// the deleted control's docs method of the name.
func (s *Service) QueueReview(kind string) error {
	return queueReview(s.logger, ReviewKindPerson) // want `^formgate: the calls the form gate's census rests on moved: docs: QueueReview\(person\) is called from QueueReview, `
}

// plantedChange builds a change literal, which can name any state.
func plantedChange(state string) asks.Change {
	return asks.Change{State: state} // want `^formgate: asks\.Change: plantedChange in internal/dispatch/docs/planted\.go builds a change of an ask's answer state that can leave the ask open, and formgate\.AskOpeningChangeCensus does not name it there`
}
