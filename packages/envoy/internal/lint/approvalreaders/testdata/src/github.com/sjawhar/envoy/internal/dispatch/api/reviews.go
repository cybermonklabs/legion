package api // want `^approvalreaders: anchor G9 of the approval reader inventory \(packages/contracts/testdata/approval-readers\.json\) cites "func \(s \*server\) gone\(", which envoy/internal/dispatch/api/reviews\.go does not hold, so it lists nothing: correct it there and in approvalreaders\.Anchors$` `^approvalreaders: anchor G10 of the approval reader inventory \(packages/contracts/testdata/approval-readers\.json\) cites "", which`

type server struct{}

// loadReviews reads a document's reviews; an anchor stands in the file.
func (s *server) loadReviews() string {
	return "select id from artifact_reviews where artifact_id = $1" // allowed: an anchor stands in the file
}
