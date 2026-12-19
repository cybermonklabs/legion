// Package docs holds the writer of a review, the carry of an approval beside its gate, and the
// builders of the changes that can leave an ask open.
package docs

// The kinds of a review.
const (
	ReviewKindPerson     = "person"
	ReviewKindPlanReview = "plan_review"
)

// Ledger hands a review's warning to its service's logger.
type Ledger struct{ logger func(string) }

// Service is a document service.
type Service struct{ logger func(string) }

// API is a document service's gate holder.
type API struct{}

// SetFormGate sets the form gate of the service.
func (*API) SetFormGate(gate func(string) error) {}

// QueueReview is the writer of a review, which the census names by who calls it.
func QueueReview(kind string) error { return queueReview(nil, kind) } // allowed: the writer of a review itself

// QueueReview is the ledger's writer of a review.
func (l *Ledger) QueueReview(kind string) error { return queueReview(l.logger, kind) } // allowed: the ledger's writer of a review itself

func queueReview(logger func(string), kind string) error { return nil }

// FormGate is the form gate a carry holds.
type FormGate struct{}

// Breaks judges kind's approval against the form.
func (FormGate) Breaks(kind string) error { return nil }

// writeCarriedReview is the carry of an approval, beside its call of the form gate.
func writeCarriedReview(gate FormGate, kind string) error {
	if err := gate.Breaks(kind); err != nil { // allowed: the carry's gate, which formgate.ApprovalCallers names
		return err
	}
	return QueueReview(kind) // allowed: the carry's write of a person's review, which formgate.ApprovalCallers names
}

// writePlanReview writes the plan review's own kind, which is no person's.
func writePlanReview() error {
	return QueueReview(ReviewKindPlanReview) // allowed: a plan review's write is no person's review
}
