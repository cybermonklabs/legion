package api

// previousRelease inserts a review as the release before 0120 did, as a test does on purpose.
func previousRelease(query func(string, ...any)) {
	query(`insert into artifact_reviews (id, artifact_id) values ($1, $2)`) // allowed: a test file is outside the rule
}
