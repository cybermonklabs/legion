package api // allowed: an anchor of a test file is not read

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAReviewIsRead(t *testing.T) {
	var review model.ArtifactReview                     // allowed: a test file is not read
	_ = "select id from artifact_reviews where id = $1" // allowed: a test file is not read
	_ = review
}
