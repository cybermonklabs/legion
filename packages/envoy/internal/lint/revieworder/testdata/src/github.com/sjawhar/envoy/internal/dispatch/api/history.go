package api

// historyReader holds a read of the exception's name in another file than the exception's.
type historyReader struct{}

// readMyReviews in another file is no exception: ReviewOrder holds it.
func (h historyReader) readMyReviews(query func(string, ...any)) {
	query("select review.id from artifact_reviews review order by coalesce(e.created_at, review.created_at) desc, e.id desc nulls last, review.id desc") // want `^revieworder: the clause "order by coalesce\(e\.created_at, review\.created_at\) desc, e\.id desc nulls last, review\.id desc" of a read of artifact_reviews`
}
