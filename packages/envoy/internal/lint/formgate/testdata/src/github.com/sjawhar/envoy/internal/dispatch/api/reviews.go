package api

// openApprovalAsk opens an approval request.
func (s *server) openApprovalAsk(exec func(string, ...any)) { // allowed: a writer formgate.AskOpeningWriterCensus names
	exec(`insert into asks (id, kind, state) values ($1, 'approval', 'open')`)
}

// loadReviews is the plant: an insert of an ask beside the read of reviews. A writer is reported
// at its name.
func loadReviews(query func(string, ...any)) { // want `^formgate: loadReviews in internal/dispatch/api/reviews\.go writes a statement that opens an ask, and formgate\.AskOpeningWriterCensus does not name it there: a new writer of an open ask must judge the form \(spec_form\.go\) and join the census`
	query(`select id, state from artifact_reviews where artifact_id = $1`)
	_ = "insert into asks (id) values ($1)"
}
