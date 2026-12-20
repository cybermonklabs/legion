// Package inventory reads the reviews through a variable of docs.
package inventory

import d "github.com/sjawhar/envoy/internal/dispatch/docs"

// reviewStatement reads the reviews through docs' variable, under another name of its package.
func reviewStatement() string {
	return d.InventoryReviewSQL // want `^approvalreaders: envoy/internal/dispatch/inventory/read\.go selects from artifact_reviews, in reviewStatement: "select id, state from artifact_reviews where artifact_id = \$1", and no anchor`
}
