package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}

var RelatedCrossProjectDropReasons = []string{core.CrossProjectGraceEnded, core.CrossProjectSlotWait, core.CrossProjectReadFailed, core.CrossProjectNoConnection}
