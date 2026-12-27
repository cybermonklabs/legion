package readers

import "github.com/sjawhar/envoy/internal/dispatch/model"

func anchored(r model.ArtifactReview) string { return r.ID }

func unanchored(r model.ArtifactReview) string { return r.ID }

func plainOne() {}

func plainTwo() {}
