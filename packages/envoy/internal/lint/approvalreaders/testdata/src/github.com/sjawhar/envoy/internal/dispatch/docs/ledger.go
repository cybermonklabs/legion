// Package docs holds the ledger and the review's statements.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Ledger holds the newest review of each document; an anchor stands in it.
type Ledger struct { // allowed: an anchor stands in it
	pending map[string]model.ArtifactReview
}
