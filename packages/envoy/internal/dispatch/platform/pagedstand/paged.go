package resource

import (
	"errors"
	"net/url"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Bounds are what TokenPage states of limit in its tags.
var Bounds = routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true}

// ListRefusals are those of every list.
var ListRefusals = []apicode.Refusal{
	{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
	{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
}

// TokenPage is the part of a list's input that names a page of it.
type TokenPage struct {
	Limit     int    `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most things that the page holds. 0 answers no thing and no next page."`
	PageToken string `query:"page_token" doc:"The place of this page. The next of the page before it holds it: send that address as it stands."`

	address url.URL
}

// Resolve takes the address of the request from Huma.
func (page *TokenPage) Resolve(ctx huma.Context) []error {
	page.address = ctx.URL()
	return nil
}

// Paged is how a list names its next page by the place of its last row.
type Paged struct{ order keyset.Order }

// PagedBy is the paging of a list in order.
func PagedBy(order keyset.Order) Paged { return Paged{order} }

// Refusals are those of a page_token.
func (paged Paged) Refusals() []apicode.Refusal {
	return []apicode.Refusal{
		{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
		{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
	}
}

// PlacePage is one page of a list that is found by the place of a row.
type PlacePage struct {
	keyset.Page
	Order keyset.Order
}

// Open is the page that in asks for. included are the members that the request adds to each row.
func (paged Paged) Open(in TokenPage, included ...string) (PlacePage, error) {
	limit, sent := in.Limit, in.address.Query()
	switch {
	case len(included) == 0:
	case !sent.Has("limit"):
		limit = routing.IncludedPageDefault(Bounds)
	case limit > routing.IncludedPageMax:
		return PlacePage{}, apicode.Refuse(apicode.InvalidLimit, "limit must be one integer from %s%s",
			routing.IncludedPageText(Bounds, included), routing.RendersEachRowText(included))
	}
	page, err := keyset.Open(paged.order, in.address.EscapedPath(), sent, limit)
	switch {
	case errors.Is(err, keyset.ErrToken):
		err = apicode.Refuse(apicode.PageTokenInvalid,
			"page_token is no token of this list: send the address in the next of the page before it as it stands, or read the list from its first page")
	case errors.Is(err, keyset.ErrFilters):
		err = apicode.Refuse(apicode.PageTokenFilters,
			"page_token was made with other filters, another sort or other options: send the address in the next of the page before it as it stands, or read the list with these from its first page")
	}
	return PlacePage{Page: page, Order: paged.order}, err
}

// Behind is the condition of the rows of the page and of all later ones, with its parameters, of which
// the first is $first.
func (page PlacePage) Behind(first int) (condition string, arguments []any) {
	if page.After == nil {
		return "true", nil
	}
	return page.Order.After(first), page.Order.Arguments(page.After)
}

// Cut is the rows that the page answers, and the address of the next page or nil on the last one.
func Cut[T any](page PlacePage, rows []T, place func(row T) keyset.Place) ([]T, *string) {
	return keyset.Cut(page.Page, rows, place)
}
