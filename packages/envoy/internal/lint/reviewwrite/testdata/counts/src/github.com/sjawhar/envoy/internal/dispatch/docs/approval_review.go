package docs // want `^reviewwrite: internal/dispatch/docs/approval_review\.go holds 1 inserts and 1 updates of artifact_reviews that the fold can see, want 1 insert and 2 updates`

// QueueReview inserts the review; the second update is gone.
func QueueReview(queue func(string, ...any)) {
	queue(`insert into artifact_reviews (id) values ($1)`)
	queue(`update artifact_reviews set event_seq = $2 where id = $1`)
}
