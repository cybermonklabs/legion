package api

// readMyReviews reads a person's reviews (the shape the inventory's control G16 names).
func (s *server) readMyReviews() string {
	return "select r.id from artifact_reviews r join artifacts a on a.id = r.artifact_id" // want `^approvalreaders: envoy/internal/dispatch/api/reviews_mine\.go selects from artifact_reviews, in server\.readMyReviews: "select r\.id from artifact_reviews r join artifacts a on a\.id = r\.artifact_id", and no anchor of the approval reader inventory \(packages/contracts/testdata/approval-readers\.json\) stands in the file: give an entry of the inventory an anchor whose text stands in the file, and add the anchor to approvalreaders\.Anchors$`
}
