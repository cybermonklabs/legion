// Package docs holds docs.QueueReview, the one writer of a row of artifact_reviews.
package docs

import "github.com/jackc/pgx/v5"

// QueueReview inserts the review and writes the sequence of the event it appended.
func QueueReview(queue func(string, ...any)) {
	queue(`
		insert into artifact_reviews (id, artifact_id, version, state)
		values ($1, $2, $3, $4)`) // allowed: the writer's one insert
	queue(`update artifact_reviews set event_seq = $2 where id = $1`) // allowed: the writer's first update
}

// FillReviewContentHashes writes content_sha256 alone.
func FillReviewContentHashes(queue func(string, ...any)) {
	queue(`update artifact_reviews set content_sha256 = $2 where id = $1`)      // allowed: the writer's second update
	queue(`select count(*) from artifact_reviews where content_sha256 is null`) // allowed: a read
}

// reviewRows names the table for a copy, which the writer may.
var reviewRows = pgx.Identifier{"artifact_reviews"} // allowed: the writer's own file
