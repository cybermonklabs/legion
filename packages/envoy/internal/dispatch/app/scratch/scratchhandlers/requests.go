package scratchhandlers

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func applyCoat(_ context.Context, in *scratchops.ApplyCoatInput) (*scratchops.CoatOutput, error) {
	coat, err := apply(in.Body(), in.Query(), in.Version(), in.Callers())
	if err != nil {
		return nil, err
	}
	return &scratchops.CoatOutput{Status: http.StatusCreated, Body: coat}, nil
}

func applyCoatRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	coat, err := apply(request.Body, request.Query.(scratchops.CoatQuery), request.Version, request.Callers)
	write(w, r, http.StatusCreated, coat, err)
}

func apply(body any, query scratchops.CoatQuery, version int, callers routing.Callers) (scratchops.Coat, error) {
	caller, _, err := callers.Admitted()
	if err != nil {
		return scratchops.Coat{}, err
	}
	coat := scratchops.Coat{Tags: query.Tags, Version: version, By: caller.(model.Actor).ID}
	switch arm := body.(type) {
	case scratchops.WetCoat:
		coat.State, coat.Name, coat.Finish = arm.State, arm.Name, arm.Finish
	case scratchops.DryCoat:
		if arm.Hours < 0 {
			return scratchops.Coat{}, apicode.Refuse(apicode.InvalidBody, "a coat dries in 0 hours or more")
		}
		coat.State, coat.Hours = arm.State, arm.Hours
	default:
		return scratchops.Coat{}, fmt.Errorf("a coat's body is a %T", body)
	}
	return coat, nil
}

func listPaints(_ context.Context, in *scratchops.ListPaintsInput) (*scratchops.PaintPageOutput, error) {
	return &scratchops.PaintPageOutput{Status: http.StatusOK, Body: pageOf(in.Path("key"), in.Query())}, nil
}

func listPaintsRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	routing.WriteJSON(w, http.StatusOK, pageOf(request.PathValue("key"), request.Query.(scratchops.ListPaintsQuery)))
}

func pageOf(project string, query scratchops.ListPaintsQuery) scratchops.PaintPage {
	matching := []scratchops.ListedPaint{}
	for _, paint := range []scratchops.ListedPaint{
		{Name: project + " blue", Shade: "light", Issue: project + "-2"},
		{Name: project + " green", Shade: "dark"},
		{Name: project + " red", Issue: project + "-1"},
	} {
		switch {
		case query.Issue != nil && *query.Issue != paint.Issue:
		case query.Shade.None && paint.Shade != "":
		case query.Shade.Set && !query.Shade.None && query.Shade.Value != paint.Shade:
		case len(query.Name) > 0 && !slices.Contains(query.Name, paint.Name):
		default:
			matching = append(matching, paint)
		}
	}
	slices.SortStableFunc(matching, func(left, right scratchops.ListedPaint) int {
		order := cmp.Compare(left.Name, right.Name)
		if query.Sort.Field == "issue" {
			order = cmp.Compare(left.Issue, right.Issue)
		}
		if query.Sort.Descending {
			return -order
		}
		return order
	})
	page := scratchops.PaintPage{Items: []scratchops.ListedPaint{}, Total: len(matching), Limit: query.Limit, Offset: query.Offset}
	if query.Offset < len(matching) {
		page.Items = matching[query.Offset:min(query.Offset+query.Limit, len(matching))]
	}
	return page
}

func addSwatch(_ context.Context, in *scratchops.AddSwatchInput) (*scratchops.SwatchOutput, error) {
	swatch, err := swatchOf(in.Body(), in.File(), in.Callers())
	if err != nil {
		return nil, err
	}
	return &scratchops.SwatchOutput{Status: http.StatusCreated, Body: swatch}, nil
}

func addSwatchRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	var file routing.UploadFile
	if request.File != nil {
		file = *request.File
	}
	swatch, err := swatchOf(request.Body.(scratchops.NewSwatch), file, request.Callers)
	write(w, r, http.StatusCreated, swatch, err)
}

func swatchOf(body scratchops.NewSwatch, file routing.UploadFile, callers routing.Callers) (scratchops.Swatch, error) {
	by, err := sender(callers)
	if err != nil {
		return scratchops.Swatch{}, err
	}
	swatch := scratchops.Swatch{Name: body.Name, FileName: file.Name, ContentType: file.ContentType, Content: file.Content, By: by}
	if body.Content != nil {
		swatch.Content = []byte(*body.Content)
	}
	if len(swatch.Content) == 0 {
		return scratchops.Swatch{}, apicode.Refuse(apicode.InvalidBody, "a swatch has content or a file")
	}
	return swatch, nil
}

func readDrying(_ context.Context, in *scratchops.ReadDryingInput) (*scratchops.DryingOutput, error) {
	window, err := in.ReadInput()
	if err != nil {
		return nil, err
	}
	return &scratchops.DryingOutput{Status: http.StatusOK, Body: scratchops.Drying(window.(scratchops.DryingWindow))}, nil
}

func readDryingRow(w http.ResponseWriter, r *http.Request) {
	window, err := dryingWindowOf(r)
	if err != nil {
		routing.WriteError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, scratchops.Drying(window.(scratchops.DryingWindow)))
}

func dryingWindowOf(r *http.Request) (any, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, apicode.Refuse(apicode.InvalidQuery, "the query is not readable")
	}
	hours, err := strconv.ParseFloat(values.Get("hours"), 64)
	if err != nil {
		return nil, apicode.Refuse(apicode.InvalidQuery, "hours must be a number")
	}
	window := scratchops.DryingWindow{Hours: hours}
	if values.Has("issue") {
		window.Issue = new(values.Get("issue"))
	}
	return window, nil
}
