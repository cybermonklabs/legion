// Package api holds a readMyReviews that reads artifact_reviews no longer.
package api

type server struct{}

func (s *server) readMyReviews(query func(string, ...any)) { // want `^revieworder: readMyReviews \(internal/dispatch/api/reviews_mine\.go\), the one read of artifact_reviews allowed an order across owners, reads artifact_reviews nowhere: drop the exception, or name the read where it is now$`
	query("select id from asks order by created_at desc")
}
