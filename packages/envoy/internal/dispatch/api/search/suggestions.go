package search

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}

var RelatedCrossProjectDropReasons = []string{searchkit.CrossProjectGraceEnded, searchkit.CrossProjectSlotWait, searchkit.CrossProjectReadFailed, searchkit.CrossProjectNoConnection}
