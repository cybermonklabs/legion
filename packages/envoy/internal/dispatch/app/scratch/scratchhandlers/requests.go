package scratchhandlers

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func applyCoat(_ context.Context, in *scratchops.ApplyCoatInput) (*scratchops.CoatOutput, error) {
	coat, err := apply(in)
	if err != nil {
		return nil, err
	}
	return &scratchops.CoatOutput{Body: coat}, nil
}

func applyCoatRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	coat, err := apply(scratchops.ApplyCoat.Input(request))
	write(w, r, http.StatusCreated, coat, err)
}

func apply(in *scratchops.ApplyCoatInput) (scratchops.Coat, error) {
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return scratchops.Coat{}, err
	}
	coat := scratchops.Coat{Tags: in.Tags, Version: in.Version(), By: caller.(model.Actor).ID}
	switch arm := in.Body.(type) {
	case scratchops.WetCoat:
		coat.State, coat.Name, coat.Finish = arm.State, arm.Name, arm.Finish
	case scratchops.DryCoat:
		if arm.Hours < 0 {
			return scratchops.Coat{}, apicode.Refuse(apicode.InvalidBody, "a coat dries in 0 hours or more")
		}
		coat.State, coat.Hours = arm.State, arm.Hours
	default:
		return scratchops.Coat{}, fmt.Errorf("a coat's body is a %T", in.Body)
	}
	return coat, nil
}

func listPaints(_ context.Context, in *scratchops.ListPaintsInput) (*scratchops.PaintPageOutput, error) {
	return &scratchops.PaintPageOutput{Body: pageOf(in)}, nil
}

func listPaintsRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	routing.WriteJSON(w, http.StatusOK, pageOf(scratchops.ListPaints.Input(request)))
}

func pageOf(in *scratchops.ListPaintsInput) scratchops.PaintPage {
	matching := []scratchops.ListedPaint{}
	for _, paint := range []scratchops.ListedPaint{
		{Name: in.Project + " blue", Shade: "light", Issue: in.Project + "-2"},
		{Name: in.Project + " green", Shade: "dark"},
		{Name: in.Project + " red", Issue: in.Project + "-1"},
	} {
		switch {
		case in.Issue.Set && in.Issue.Value != paint.Issue:
		case in.Shade != "" && in.Shade != cmp.Or(paint.Shade, routing.QueryNone):
		case len(in.Names) > 0 && !slices.Contains(in.Names, paint.Name):
		default:
			matching = append(matching, paint)
		}
	}
	sortedBy, descending := strings.CutPrefix(in.Sort, "-")
	slices.SortStableFunc(matching, func(left, right scratchops.ListedPaint) int {
		order := cmp.Compare(left.Name, right.Name)
		if sortedBy == "issue" {
			order = cmp.Compare(left.Issue, right.Issue)
		}
		if descending {
			return -order
		}
		return order
	})
	page := scratchops.PaintPage{Items: []scratchops.ListedPaint{}, Total: len(matching), Limit: in.Limit, Offset: in.Offset}
	if in.Offset < len(matching) {
		page.Items = matching[in.Offset:min(in.Offset+in.Limit, len(matching))]
	}
	return page
}

func addSwatch(_ context.Context, in *scratchops.AddSwatchInput) (*scratchops.SwatchOutput, error) {
	swatch, err := swatchOf(in)
	if err != nil {
		return nil, err
	}
	return &scratchops.SwatchOutput{Body: swatch}, nil
}

func addSwatchRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	swatch, err := swatchOf(scratchops.AddSwatch.Input(request))
	write(w, r, http.StatusCreated, swatch, err)
}

func swatchOf(in *scratchops.AddSwatchInput) (scratchops.Swatch, error) {
	by, err := sender(in.Callers())
	if err != nil {
		return scratchops.Swatch{}, err
	}
	swatch := scratchops.Swatch{Name: in.Body.Name, FileName: in.File.Name, ContentType: in.File.ContentType, Content: in.File.Content, By: by}
	if in.Body.Content != nil {
		swatch.Content = []byte(*in.Body.Content)
	}
	if len(swatch.Content) == 0 {
		return scratchops.Swatch{}, apicode.Refuse(apicode.InvalidBody, "a swatch has content or a file")
	}
	return swatch, nil
}

func addDecal(_ context.Context, in *scratchops.AddDecalInput) (*scratchops.DecalOutput, error) {
	swatch, err := swatchOf(&scratchops.AddSwatchInput{
		Chain: in.Chain, Body: scratchops.NewSwatch{Name: in.Body.Name, Content: in.Body.Content}, File: in.File,
	})
	if err != nil {
		return nil, err
	}
	return &scratchops.DecalOutput{Body: scratchops.Decal{
		Swatch: swatch, Gloss: in.Body.Finish.Gloss, MadeAt: in.Body.MadeAt, Batch: in.Body.Batch, Digest: in.Body.Digest,
		Members: slices.Sorted(maps.Keys(in.Members())),
	}}, nil
}

func readDrying(_ context.Context, in *scratchops.ReadDryingInput) (*scratchops.DryingOutput, error) {
	window, err := in.ReadInput()
	if err != nil {
		return nil, err
	}
	return &scratchops.DryingOutput{Body: scratchops.Drying(window.(scratchops.DryingWindow))}, nil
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
