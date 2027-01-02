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
// handler it would have as a row of package api's table, which is nil for an operation at an address
// that no row served.
type Form struct {
	Binding routing.Binding
	Row     http.HandlerFunc
}

// Forms is each scratch operation, with hooks.
func Forms(hooks routing.Hooks) []Form {
	return []Form{
		{routing.Bind(scratchops.ReadPaint, readPaint, hooks), readPaintRow},
		{routing.Bind(scratchops.CreatePaint, createPaint, hooks), createPaintRow},
		{routing.Bind(scratchops.CreateTint, createTint, hooks), nil},
		{routing.BindHandler(scratchops.CreateVarnish, createVarnish, hooks), createVarnish},
		{routing.Bind(scratchops.ReadPalette, readPalette, hooks), readPaletteRow},
		{routing.Bind(scratchops.WatchCoats, watchCoats, hooks), watchCoatsRow},
		{routing.Bind(scratchops.ApplyCoat, applyCoat, hooks), applyCoatRow},
		{routing.Bind(scratchops.ListPaints, listPaints, hooks), listPaintsRow},
		{routing.Bind(scratchops.AddSwatch, addSwatch, hooks), addSwatchRow},
		{routing.Bind(scratchops.ReadDrying, readDrying, hooks).WithInputReader(dryingWindowOf), readDryingRow},
		{routing.Bind(scratchops.RecallPaint, recallPaint, hooks), recallPaintRow},
		{routing.Bind(scratchops.OrderPaint, new(orderBook).order, hooks), new(orderBook).orderRow},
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
	return output(find(in))
}

func readPaintRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := find(scratchops.ReadPaint.Input(request))
	write(w, r, http.StatusOK, paint, err)
}

func createPaint(_ context.Context, in *scratchops.CreatePaintInput) (*scratchops.PaintOutput, error) {
	paint, err := mix(in)
	if err != nil {
		return nil, huma.ErrorWithHeaders(err, http.Header{"Cache-Control": {"no-store"}})
	}
	return output(paint, nil)
}

func createPaintRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := mix(scratchops.CreatePaint.Input(request))
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
	}
	write(w, r, http.StatusCreated, paint, err)
}

func createTint(_ context.Context, in *scratchops.CreateTintInput) (*scratchops.PaintOutput, error) {
	by, err := sender(in.Callers())
	return output(scratchops.Paint{Name: in.Body.Name, Finish: in.Body.Finish, Version: in.Version(), By: by}, err)
}

func createVarnish(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := mix(scratchops.CreateVarnish.Input(request))
	write(w, r, http.StatusCreated, paint, err)
}

func stripPaints(_ context.Context, in *scratchops.StripPaintsInput) (*scratchops.PaintOutput, error) {
	return output(bare(in.Version()), nil)
}

func stripPaintsRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	write(w, r, http.StatusOK, bare(request.Version), nil)
}

func output(paint scratchops.Paint, err error) (*scratchops.PaintOutput, error) {
	if err != nil {
		return nil, err
	}
	return &scratchops.PaintOutput{Body: paint}, nil
}

func write(w http.ResponseWriter, r *http.Request, status int, answer any, err error) {
	if err != nil {
		routing.WriteError(w, r, err)
		return
	}
	routing.WriteJSON(w, status, answer)
}

func find(in *scratchops.ReadPaintInput) (scratchops.Paint, error) {
	by, err := sender(in.Callers())
	return scratchops.Paint{Name: in.Name, Shade: in.Shade, Version: in.Version(), By: by}, err
}

func mix(in *scratchops.CreatePaintInput) (scratchops.Paint, error) {
	if in.Body.Name == "" {
		return scratchops.Paint{}, apicode.Refuse(apicode.InvalidBody, "a paint has a name")
	}
	by, err := sender(in.Callers())
	return scratchops.Paint{Name: in.Body.Name, Finish: in.Body.Finish, Version: in.Version(), By: by}, err
}

func bare(version int) scratchops.Paint { return scratchops.Paint{Name: "bare", Version: version} }

func sender(callers routing.Callers) (string, error) {
	person, err := callers.Person()
	if err != nil {
		return "", err
	}
	return person.(model.Actor).ID, nil
}
