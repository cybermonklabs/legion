package docs // want `^formgate: formgate\.AskOpeningChangeCensus names asks\.Reopened: WriteRestoredAsks in internal/dispatch/docs/ask_row\.go, which builds no such change there`

// QueueReview is the writer of a review.
func QueueReview(kind string) error { return nil }

func gate(kind string) error { return nil }

// writeCarriedReview no longer writes the review it carries.
func writeCarriedReview(kind string) error { // want `^formgate: the calls the form gate's census rests on moved: docs: QueueReview\(person\) is called from ; formgate\.ApprovalCallers says writeCarriedReview`
	return gate(kind)
}
