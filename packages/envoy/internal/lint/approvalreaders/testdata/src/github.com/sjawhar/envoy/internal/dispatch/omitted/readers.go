package omitted // want "approvalreaders: approvalreaders_exemptions.go is outside the typed Go build"

import "github.com/sjawhar/envoy/internal/dispatch/model"

func anchored(r model.ArtifactReview) string { return r.ID } // want "approvalreaders: anchored holds model.ArtifactReview"
