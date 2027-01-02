package resource

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	pageTokenKey = "page_token"
	offsetKey    = "offset"
)

// Paging is how a list names its next page by the place of its last row. Orders are the orders that the
// list can be read in; a list of several takes a sort whose values name them, each also with a - before
// it. Offset says that the list still takes offset beside page_token, until its callers have left it. A
// list with no order has no next page and is read by offset alone.
type Paging struct {
	Orders []keyset.Order
	Offset bool
}

func (paging Paging) refusals() []apicode.Refusal {
	var refusals []apicode.Refusal
	if len(paging.Orders) == 0 || paging.Offset {
		refusals = append(refusals, badOffset)
	}
	if len(paging.Orders) > 0 {
		refusals = append(refusals, tokenUnreadable, tokenOfOtherFilters)
	}
	if len(paging.Orders) > 0 && paging.Offset {
		refusals = append(refusals, offsetBesideToken)
	}
	return refusals
}

var (
	tokenUnreadable     = apicode.Refusal{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid}
	tokenOfOtherFilters = apicode.Refusal{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters}
	offsetBesideToken   = apicode.Refusal{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset}
)

// TokenPage is the part of a list's input that names a page of it: the one behind the place that
// page_token holds, or the first.
type TokenPage struct {
	Limit     int    `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most things that the page holds. 0 answers no thing and no next page."`
	PageToken string `query:"page_token" doc:"The place of this page. The next of the page before it holds it: send that address as it stands."`
}

// LimitWith is the limit of a page whose rows each hold the members that the request includes: at most
// routing.IncludedPageMax, and that many where the request at address names no limit. Without such a
// member it is Limit.
func (page TokenPage) LimitWith(address *url.URL, members []string) (int, error) {
	switch {
	case len(members) == 0:
		return page.Limit, nil
	case !address.Query().Has("limit"):
		return routing.IncludedPageDefault(listBounds), nil
	case page.Limit > routing.IncludedPageMax:
		return 0, apicode.Refuse(apicode.InvalidLimit, "limit must be one integer from %s%s",
			routing.IncludedPageText(listBounds, members), routing.RendersEachRowText(members))
	}
	return page.Limit, nil
}

// PlacePage is one page of a list that is found by the place of a row, and the order that it is read in.
type PlacePage struct {
	keyset.Page
	Order keyset.Order
}

// Open is the page that the request at address asks for, in the order that sort names, with a - before
// the name of one that is read backwards. An empty sort is the order of a list that takes none.
//
// The next page is found by the place of the last row of this one, so its address holds no offset.
func (paging Paging) Open(address *url.URL, sort string, limit int) (PlacePage, error) {
	if sort == "" && len(paging.Orders) == 1 {
		sort = paging.Orders[0].Name
	}
	name, descending := strings.CutPrefix(sort, "-")
	order, declared := routing.OrderNamed(paging.Orders, routing.QuerySort{Field: name, Descending: descending})
	if !declared {
		return PlacePage{}, fmt.Errorf("the list declares no order %q", name)
	}
	sent := address.Query()
	if sent.Has(pageTokenKey) && sent.Has(offsetKey) {
		return PlacePage{}, apicode.Refuse(apicode.PageTokenOffset,
			"page_token holds the place of the page, so it takes no offset: send the address in next as it stands, or page by offset without page_token")
	}
	page, err := keyset.Open(order, address.EscapedPath(), sent, limit)
	switch {
	case errors.Is(err, keyset.ErrToken):
		err = apicode.Refuse(apicode.PageTokenInvalid,
			"page_token is no token of this list: send the address in the next of the page before it as it stands, or read the list from its first page")
	case errors.Is(err, keyset.ErrFilters):
		err = apicode.Refuse(apicode.PageTokenFilters,
			"page_token was made with other filters, another sort or other options: send the address in the next of the page before it as it stands, or read the list with these from its first page")
	}
	return PlacePage{Page: page, Order: order}, err
}

// Behind is the condition of the rows of the page and of all later ones, with its parameters, of which
// the first is $first. On the first page it is true.
func (page PlacePage) Behind(first int) (condition string, arguments []any) {
	if page.After == nil {
		return "true", nil
	}
	return page.Order.After(first), page.Order.Arguments(page.After)
}

// Cut is the rows that the page answers, and the address of the next page or nil on the last one. rows are
// the Fetch rows that the query read. A handler that leaves a row out does so after Cut: a page can then
// hold fewer rows than its limit, or none, and still name a next one.
func Cut[T any](page PlacePage, rows []T, place func(order keyset.Order, row T) keyset.Place) ([]T, *string) {
	return keyset.Cut(page.Page, rows, func(row T) keyset.Place { return place(page.Order, row) })
}
