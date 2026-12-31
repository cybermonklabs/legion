package search

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}
