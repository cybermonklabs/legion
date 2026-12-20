package api

import (
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// artifactReviewRead wraps the review, embedded; an anchor stands in it.
type artifactReviewRead struct { // allowed: an anchor stands in it
	model.ArtifactReview
}

// artifactApprovalRead names the review by another name.
type artifactApprovalRead = model.ArtifactReview // want `^approvalreaders: artifactApprovalRead holds model\.ArtifactReview \(type artifactApprovalRead\), and no anchor`

// ledgerRead reaches the review through the storage of docs.Ledger, a named type of the module.
type ledgerRead struct { // want `^approvalreaders: ledgerRead holds model\.ArtifactReview \(type ledgerRead\), and no anchor`
	ledger *docs.Ledger
}

// current is a ledger, which reaches the review only through Ledger's declaration.
var current *docs.Ledger // allowed: a variable's type enters no named type of the module

// latest is the newest review, a type argument of another module's generic type.
var latest atomic.Pointer[model.ArtifactReview] // want `^approvalreaders: latest holds model\.ArtifactReview \(var latest atomic\.Pointer\[model\.ArtifactReview\]\), and no anchor`

// reviews holds the reviews in an anonymous struct.
var reviews struct{ rows []model.ArtifactReview } // want `^approvalreaders: reviews holds model\.ArtifactReview \(var reviews struct\{rows \[\]model\.ArtifactReview\}\), and no anchor`

// approvalOrigin takes the review; an anchor stands in it.
func approvalOrigin(newest model.ArtifactReview) int { return 0 } // allowed: an anchor stands in it

// reviewOf returns a review, a result with no name.
func reviewOf(id string) *model.ArtifactReview { return nil } // want `^approvalreaders: reviewOf holds model\.ArtifactReview \(\*model\.ArtifactReview\), and no anchor`

// handle takes a function of the review.
func handle(f func(model.ArtifactReview, int)) {} // want `^approvalreaders: handle holds model\.ArtifactReview \(model\.ArtifactReview\), and no anchor`

// newReview writes a review literal.
func newReview() any { return model.ArtifactReview{} } // want `^approvalreaders: newReview holds model\.ArtifactReview \(model\.ArtifactReview\), and no anchor`

// reviewID reads a review's id from the ledger, holding no review of its own.
func reviewID(ledger *docs.Ledger) string { return "" } // allowed: a ledger is held through Ledger's declaration

type (
	// approvalFacts holds reviews; an anchor stands in its spec.
	approvalFacts struct { // allowed: an anchor stands in its spec
		reviews []model.ArtifactReview
	}
	// approvalCounts holds reviews in the same declaration, and no anchor stands in its spec.
	approvalCounts struct { // want `^approvalreaders: approvalCounts holds model\.ArtifactReview \(type approvalCounts\), and no anchor`
		reviews []model.ArtifactReview
	}
)

// reviewQueue is a channel of the review.
var reviewQueue chan model.ArtifactReview // want `^approvalreaders: reviewQueue holds model\.ArtifactReview \(var reviewQueue chan model\.ArtifactReview\), and no anchor`

// lastTwo is an array of the review.
var lastTwo [2]model.ArtifactReview // want `^approvalreaders: lastTwo holds model\.ArtifactReview \(var lastTwo \[2\]model\.ArtifactReview\), and no anchor`

// keep takes the review.
func keep(review model.ArtifactReview) {} // want `^approvalreaders: keep holds model\.ArtifactReview \(var review model\.ArtifactReview\), and no anchor`

// MyReviewRow holds the review; its first line is the text of model.go's anchor, which is no
// anchor of this file.
type MyReviewRow struct { // want `^approvalreaders: MyReviewRow holds model\.ArtifactReview \(type MyReviewRow\), and no anchor`
	Review model.ArtifactReview
}

// page counts rows of a type, and holds none.
type page[T any] struct{ count int } // allowed: a generic type holds no row of its own

// reviewPage counts reviews, the type argument of the module's own generic type.
type reviewPage struct { // want `^approvalreaders: reviewPage holds model\.ArtifactReview \(type reviewPage\), and no anchor`
	reviews page[model.ArtifactReview]
}

// reviewSpan holds the review; the text of an anchor starts in this comment and runs into it.
type reviewSpan struct { // want `^approvalreaders: reviewSpan holds model\.ArtifactReview \(type reviewSpan\), and no anchor`
	review model.ArtifactReview
}

// reviewTail holds the review; the text of an anchor starts in it and runs past its end.
type reviewTail struct{ review model.ArtifactReview } // allowed: an anchor's text starts in it
