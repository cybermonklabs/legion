package api

// previousRelease reads the reviews in the order the release before 0120 wrote, as a test does
// on purpose.
func previousRelease(query func(string, ...any)) {
	query("select id from artifact_reviews where artifact_id = $1 order by created_at desc, id desc limit 1") // allowed: a test file is outside the rule
}
