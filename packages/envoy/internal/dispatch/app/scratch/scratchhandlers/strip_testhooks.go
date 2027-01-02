//go:build testhooks

package scratchhandlers

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func hookForms(hooks routing.Hooks) []Form {
	return []Form{{routing.Bind(scratchops.StripPaints, stripPaints, hooks), stripPaintsRow}}
}

func stripPaints(_ context.Context, in *scratchops.StripPaintsInput) (*scratchops.PaintOutput, error) {
	return output(bare(in.Version()), nil)
}

func stripPaintsRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	write(w, r, http.StatusOK, bare(request.Version), nil)
}

func bare(version int) scratchops.Paint { return scratchops.Paint{Name: "bare", Version: version} }
