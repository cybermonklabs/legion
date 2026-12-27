package missing

import "github.com/sjawhar/envoy/internal/dispatch/model"

//approvalreaders:exempt ["G1", "readers.go", "func unanchored("]
func unanchored(r model.ArtifactReview) string { return r.ID } // want "approvalreaders: unanchored holds model.ArtifactReview"
