package model

// MyReviewSummary holds the review through a field; the text of an anchor of the package's
// directory stands in it.
type MyReviewSummary struct { // allowed: the text of an anchor of envoy/internal/dispatch/model/ stands in it
	Newest ArtifactReview
}
