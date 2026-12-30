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

// Form is one scratch operation in the two forms in which a server can serve it, which answer
// alike: both call one function for what they answer. Binding serves it on Huma, and Row is the
// handler it would have as a row of package api's table.
type Form struct {
	Binding routing.Binding
	Row     http.HandlerFunc
}

// Forms is each scratch operation, with hooks.
func Forms(hooks routing.Hooks) []Form {
	return []Form{
		{routing.Bind(scratchops.ReadPaint, readPaint, hooks), readPaintRow},
		{routing.Bind(scratchops.CreatePaint, createPaint, hooks), createPaintRow},
		{routing.BindHandler(scratchops.CreateVarnish, createVarnish, hooks), createVarnish},
		{routing.Bind(scratchops.ReadPalette, readPalette, hooks), readPaletteRow},
		{routing.Bind(scratchops.WatchCoats, watchCoats, hooks), watchCoatsRow},
		{routing.Bind(scratchops.ApplyCoat, applyCoat, hooks), applyCoatRow},
		{routing.Bind(scratchops.ListPaints, listPaints, hooks), listPaintsRow},
		{routing.Bind(scratchops.AddSwatch, addSwatch, hooks), addSwatchRow},
		{routing.Bind(scratchops.ReadDrying, readDrying, hooks).WithInputReader(dryingWindowOf), readDryingRow},
		{routing.Bind(scratchops.RecallPaint, recallPaint, hooks), recallPaintRow},
		{routing.Bind(scratchops.StripPaints, stripPaints, hooks), stripPaintsRow},
	}
}

// Bindings binds each scratch operation to its handler, with hooks.
func Bindings(hooks routing.Hooks) []routing.Binding {
	var bindings []routing.Binding
	for _, form := range Forms(hooks) {
		bindings = append(bindings, form.Binding)
	}
	return bindings
}

func readPaint(_ context.Context, in *scratchops.ReadPaintInput) (*scratchops.PaintOutput, error) {
	paint, err := find(in.Path("name"), in.Query(), in.Version(), in.Callers())
	return output(http.StatusOK, paint, err)
}

func readPaintRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := find(request.PathValue("name"), request.Query.(scratchops.PaintQuery), request.Version, request.Callers)
	write(w, r, http.StatusOK, paint, err)
}

func createPaint(_ context.Context, in *scratchops.CreatePaintInput) (*scratchops.PaintOutput, error) {
	paint, err := mix(in.Body(), in.Version(), in.Callers())
	if err != nil {
		return nil, huma.ErrorWithHeaders(err, http.Header{"Cache-Control": {"no-store"}})
	}
	return output(http.StatusCreated, paint, nil)
}

func createPaintRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := mix(request.Body.(scratchops.NewPaint), request.Version, request.Callers)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
	}
	write(w, r, http.StatusCreated, paint, err)
}

func createVarnish(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := mix(request.Body.(scratchops.NewPaint), request.Version, request.Callers)
	write(w, r, http.StatusCreated, paint, err)
}

func stripPaints(_ context.Context, in *scratchops.StripPaintsInput) (*scratchops.PaintOutput, error) {
	return output(http.StatusOK, bare(in.Version()), nil)
}

func stripPaintsRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	write(w, r, http.StatusOK, bare(request.Version), nil)
}

func output(status int, paint scratchops.Paint, err error) (*scratchops.PaintOutput, error) {
	if err != nil {
		return nil, err
	}
	return &scratchops.PaintOutput{Status: status, Body: paint}, nil
}

func write(w http.ResponseWriter, r *http.Request, status int, answer any, err error) {
	if err != nil {
		routing.WriteError(w, r, err)
		return
	}
	routing.WriteJSON(w, status, answer)
}

func refusal(code apicode.Code, message string) error {
	return routing.NewProblem(code.Status(), code.Name(), message, routing.ErrorBody{Code: code.Name(), Error: message}, nil)
}

func find(name string, query scratchops.PaintQuery, version int, callers routing.Callers) (scratchops.Paint, error) {
	by, err := sender(callers)
	return scratchops.Paint{Name: name, Shade: query.Shade, Version: version, By: by}, err
}

func mix(paint scratchops.NewPaint, version int, callers routing.Callers) (scratchops.Paint, error) {
	if paint.Name == "" {
		return scratchops.Paint{}, refusal(apicode.InvalidBody, "a paint has a name")
	}
	by, err := sender(callers)
	return scratchops.Paint{Name: paint.Name, Finish: paint.Finish, Version: version, By: by}, err
}

func bare(version int) scratchops.Paint { return scratchops.Paint{Name: "bare", Version: version} }

func sender(callers routing.Callers) (string, error) {
	person, err := callers.Person()
	if err != nil {
		return "", err
	}
	return person.(model.Actor).ID, nil
}
