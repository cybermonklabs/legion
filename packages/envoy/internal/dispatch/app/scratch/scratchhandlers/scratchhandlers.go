// Package scratchhandlers handles the scratch module's operations (package scratchops).
package scratchhandlers

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Bindings binds each scratch operation to its handler, with hooks.
func Bindings(hooks routing.Hooks) []routing.Binding {
	return []routing.Binding{
		routing.Bind(scratchops.ReadPaint, readPaint, hooks),
		routing.Bind(scratchops.CreatePaint, createPaint, hooks),
		routing.BindHandler(scratchops.CreateVarnish, createVarnish, hooks),
		routing.Bind(scratchops.StripPaints, stripPaints, hooks),
	}
}

func readPaint(_ context.Context, in *scratchops.ReadPaintInput) (*scratchops.PaintOutput, error) {
	by, err := sender(in.Callers())
	if err != nil {
		return nil, err
	}
	return &scratchops.PaintOutput{Status: http.StatusOK, Body: scratchops.Paint{
		Name: in.Path("name"), Shade: in.Query().Shade, Version: in.Version(), By: by,
	}}, nil
}

func createPaint(_ context.Context, in *scratchops.CreatePaintInput) (*scratchops.PaintOutput, error) {
	paint, err := mix(in.Body(), in.Version(), in.Callers())
	if err != nil {
		return nil, huma.ErrorWithHeaders(err, http.Header{"Cache-Control": {"no-store"}})
	}
	return &scratchops.PaintOutput{Status: http.StatusCreated, Body: paint}, nil
}

func createVarnish(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := mix(request.Body.(scratchops.NewPaint), request.Version, request.Callers)
	if err != nil {
		routing.WriteError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, paint)
}

func stripPaints(_ context.Context, in *scratchops.StripPaintsInput) (*scratchops.PaintOutput, error) {
	return &scratchops.PaintOutput{Status: http.StatusOK, Body: scratchops.Paint{Name: "bare", Version: in.Version()}}, nil
}

func mix(paint scratchops.NewPaint, version int, callers routing.Callers) (scratchops.Paint, error) {
	if paint.Name == "" {
		return scratchops.Paint{}, routing.Errorf(apicode.InvalidBody, "a paint has a name")
	}
	by, err := sender(callers)
	return scratchops.Paint{Name: paint.Name, Finish: paint.Finish, Version: version, By: by}, err
}

func sender(callers routing.Callers) (string, error) {
	person, err := callers.Person()
	if err != nil {
		return "", err
	}
	return person.(model.Actor).ID, nil
}
