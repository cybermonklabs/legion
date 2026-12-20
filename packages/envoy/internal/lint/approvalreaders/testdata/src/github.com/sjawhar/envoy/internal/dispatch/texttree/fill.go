// Package texttree reads the review table through a constant of docs.
package texttree

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// source names the review table through docs' constant.
func source() string {
	return docs.ReviewsTable // want `^approvalreaders: envoy/internal/dispatch/texttree/fill\.go names artifact_reviews where the rule cannot place it after a from or a join, in source: "artifact_reviews", and no anchor`
}
