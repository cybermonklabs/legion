package docs // want `^formgate: formgate\.AskOpeningChangeCensus names asks\.Reopened: WriteRestoredAsks in internal/dispatch/docs/ask_row\.go, which builds no such change there`

// ReviewKindPerson is the kind of a person's review.
const ReviewKindPerson = "person"

// API is a document service's gate holder.
type API struct{}

// SetFormGate sets the form gate of the service.
func (*API) SetFormGate(gate func(string) error) {}

// WriteRestoredAsks writes withdrawn asks open again, in another file than the census names and
// through no reopen.
func WriteRestoredAsks(ids []string) {}

// QueueReview is the writer of a review.
func QueueReview(kind string) error { return nil }

func gate(kind string) error { return nil }

// writeCarriedReview no longer writes the review it carries.
func writeCarriedReview(kind string) error { // want `^formgate: the calls the form gate's census rests on moved: docs: QueueReview\(person\) is called from ; formgate\.ApprovalCallers says writeCarriedReview`
	return gate(kind)
}
