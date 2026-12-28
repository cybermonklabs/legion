package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

// crossOwnerOrder is the order of the one history across owners: recorded time, global event id,
// then the review's id.
const crossOwnerOrder = " order by coalesce(e.created_at, review.created_at) desc, e.id desc nulls last, review.id desc"

type server struct{}

// readMyReviews is the one read of artifact_reviews across owners, in its own order, and the
// orders it may not use.
func (s *server) readMyReviews(query func(string, ...any)) {
	query("select review.id from artifact_reviews review join artifacts ar on ar.id = review.artifact_id" + crossOwnerOrder + " limit $2 offset $3") // allowed: the one cross-owner history, in its own order
	query("select review.id from artifact_reviews review order by review.created_at desc, review.id desc")                                           // want `^revieworder: readMyReviews \(internal/dispatch/api/reviews_mine\.go\), the one read of artifact_reviews across owners, orders it by "order by review\.created_at desc, review\.id desc"`
	query("select id from artifact_reviews order by " + docs.ReviewOrder)                                                                            // want `^revieworder: readMyReviews \(internal/dispatch/api/reviews_mine\.go\), the one read of artifact_reviews across owners, orders it by "order by event_seq desc nulls last, created_at desc, artifact_reviews\.id desc"`
}

// anotherReviewRead is another reader in the exception's file: ReviewOrder holds it.
func anotherReviewRead(query func(string, ...any)) {
	query("select review.id from artifact_reviews review join artifacts ar on ar.id = review.artifact_id" + crossOwnerOrder) // want `^revieworder: the clause "order by coalesce\(e\.created_at, review\.created_at\) desc, e\.id desc nulls last, review\.id desc" of a read of artifact_reviews`
	query("select id from artifact_reviews order by " + docs.ReviewOrder)                                                    // allowed: another reader keeps ReviewOrder
}
