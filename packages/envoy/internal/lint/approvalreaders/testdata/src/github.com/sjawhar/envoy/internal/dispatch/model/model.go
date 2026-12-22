// Package model declares the review.
package model // want `^approvalreaders: anchor G16 of the approval reader inventory \(packages/contracts/testdata/approval-readers\.json\) cites "type GoneReviewRow struct \{", which no non-test file of envoy/internal/dispatch/model/ holds, so it lists nothing: correct it there and in approvalreaders\.Anchors$`

// ArtifactReview is the review.
type ArtifactReview struct { // allowed: the review's own declaration holds no review
	ID string
}

// MyReviewRow holds the review through a field; an anchor stands in it.
type MyReviewRow struct { // allowed: an anchor stands in it
	Review ArtifactReview
}

// MyReviewsResponse reaches the review through the storage of MyReviewRow, a named type of the
// module (the shape the inventory's control G16 names).
type MyReviewsResponse struct { // want `^approvalreaders: MyReviewsResponse holds model\.ArtifactReview \(type MyReviewsResponse\), and no anchor of the approval reader inventory \(packages/contracts/testdata/approval-readers\.json\) stands in it: give an entry of the inventory an anchor whose text stands in it, and add the anchor to approvalreaders\.Anchors$`
	Rows []MyReviewRow
}

// ReviewEvent holds a review's id, which is no review.
type ReviewEvent struct { // allowed: a string holds no review
	ReviewID string
}
