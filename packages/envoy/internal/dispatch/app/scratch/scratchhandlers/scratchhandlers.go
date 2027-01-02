//go:build testhooks

// Package scratchhandlers handles the scratch module's operations (package scratchops).
package scratchhandlers

import (
	"context"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Form is one scratch operation in the two forms in which a server can serve it, which answer
// alike: both call one function for what they answer. Binding serves it on Huma, and Row is the
// handler it would have as a row of package api's table: it writes an error with its server's own writer,
// and reads a request that the caller gave its request value (routing.WithRequest). Row is nil for an
// operation at an address that no row served.
type Form struct {
	Binding routing.Binding
	Row     func(server *core.Server, w http.ResponseWriter, r *http.Request)
}

// Forms is each scratch operation, with hooks.
func Forms(hooks routing.Hooks) []Form {
	return []Form{
		{routing.Bind(scratchops.ReadPaint, readPaint, hooks), readPaintRow},
		{routing.Bind(scratchops.CreatePaint, createPaint, hooks), createPaintRow},
		{routing.Bind(scratchops.CreateTint, createTint, hooks), nil},
		{routing.Bind(scratchops.ReadPalette, readPalette, hooks), readPaletteRow},
		{routing.Bind(scratchops.WatchCoats, watchCoats, hooks), watchCoatsRow},
		{routing.Bind(scratchops.ApplyCoat, applyCoat, hooks), applyCoatRow},
		{routing.Bind(scratchops.ListPaints, listPaints, hooks), listPaintsRow},
		{routing.Bind(scratchops.AddSwatch, addSwatch, hooks), addSwatchRow},
		{routing.Bind(scratchops.AddDecal, addDecal, hooks), nil},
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
	return output(find(in.Callers(), in.Version(), in.Name, in.Shade))
}

func readPaintRow(server *core.Server, w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := find(request.Callers, request.Version, r.PathValue("name"), queryField[string](request, "Shade"))
	write(server, w, r, http.StatusOK, paint, err)
}

func createPaint(_ context.Context, in *scratchops.CreatePaintInput) (*scratchops.PaintOutput, error) {
	paint, err := mix(in.Callers(), in.Version(), in.Body)
	if err != nil {
		return nil, huma.ErrorWithHeaders(err, http.Header{"Cache-Control": {"no-store"}})
	}
	return output(paint, nil)
}

func createPaintRow(server *core.Server, w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	paint, err := mix(request.Callers, request.Version, request.Body.(scratchops.NewPaint))
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
	}
	write(server, w, r, http.StatusCreated, paint, err)
}

func createTint(_ context.Context, in *scratchops.CreateTintInput) (*scratchops.PaintOutput, error) {
	by, err := sender(in.Callers())
	return output(scratchops.Paint{Name: in.Body.Name, Finish: in.Body.Finish, Version: in.Version(), By: by}, err)
}

func output(paint scratchops.Paint, err error) (*scratchops.PaintOutput, error) {
	if err != nil {
		return nil, err
	}
	return &scratchops.PaintOutput{Body: paint}, nil
}

func write(server *core.Server, w http.ResponseWriter, r *http.Request, status int, answer any, err error) {
	if err != nil {
		server.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, status, answer)
}

func queryField[T any](request *routing.Request, name string) T {
	return reflect.ValueOf(request.Query).FieldByName(name).Interface().(T)
}

func find(callers routing.Callers, version int, name, shade string) (scratchops.Paint, error) {
	by, err := sender(callers)
	return scratchops.Paint{Name: name, Shade: shade, Version: version, By: by}, err
}

func mix(callers routing.Callers, version int, body scratchops.NewPaint) (scratchops.Paint, error) {
	if body.Name == "" {
		return scratchops.Paint{}, apicode.Refuse(apicode.InvalidBody, "a paint has a name")
	}
	by, err := sender(callers)
	return scratchops.Paint{Name: body.Name, Finish: body.Finish, Version: version, By: by}, err
}

func sender(callers routing.Callers) (string, error) {
	person, err := callers.Person()
	if err != nil {
		return "", err
	}
	return person.(model.Actor).ID, nil
}
