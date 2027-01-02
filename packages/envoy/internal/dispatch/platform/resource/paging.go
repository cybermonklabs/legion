// Package resource holds what the operations of Dispatch's lists share: how a list names its next page. An
// input embeds a TokenPage, the handler opens it with the list's Paging, and the answer embeds a
// dispatchwire.List. The operation is registered with Huma as any other.
package resource

import (
	"errors"
	"fmt"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Bounds is how many things a page of a list holds, for its policy.
var Bounds = routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true}

// OwnPage is, for its policy, that the list opens its page itself. Its one check of the order is then PagedBy.
var OwnPage routing.OwnPage = func(url.Values) bool { return true }

// ListRefusals are those of every list, for its policy.
var ListRefusals = []apicode.Refusal{
	{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
	{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidInput},
}

// Paging finds the pages of a list by the place of a row in the list's one order. PagedBy makes it.
type Paging struct{ order keyset.Order }

// PagedBy is the paging of a list in order. It panics on an order in which no next page can be found, and on
// one that is not fixed, in which a row can move past a reader between two pages. So a server that declares
// such a list does not start.
func PagedBy(order keyset.Order) Paging {
	err := order.Check()
	if err == nil && !order.Fixed {
		err = fmt.Errorf("the order %s is not fixed", order.Name)
	}
	if err != nil {
		panic(fmt.Sprintf("a list has no next page: %v", err))
	}
	return Paging{order: order}
}

// Refusals are those of a page_token, for the policy of a list beside ListRefusals.
func (Paging) Refusals() []apicode.Refusal {
	return []apicode.Refusal{
		{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
		{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
	}
}

// TokenPage is the part of a list's input that names a page of it: the one behind the place that
// page_token holds, or the first.
type TokenPage struct {
	Limit     int    `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most things that the page holds. 0 answers no thing and no next page."`
	PageToken string `query:"page_token" doc:"The place of this page. The next of the page before it holds it: send that address as it stands."`
}

// PlacePage is one page of a list, and the order that the list is read in.
type PlacePage struct {
	keyset.Page
	Order keyset.Order
}

// Open is the page that the request to address asks for. The address of the next page is that one with
// another place. members are those that the request includes in each row. A page with one of them holds at
// most routing.IncludedPageMax rows, also where the request names no limit.
func (paging Paging) Open(address *url.URL, asked TokenPage, members ...string) (PlacePage, error) {
	switch {
	case paging.order.Name == "":
		return PlacePage{}, errors.New("the list names no order: PagedBy makes its paging")
	case address == nil:
		return PlacePage{}, errors.New("the page has no address to make next from")
	}
	sent, limit := address.Query(), asked.Limit
	switch {
	case len(members) == 0:
	case !sent.Has("limit"):
		limit = routing.IncludedPageDefault(Bounds)
	case limit > routing.IncludedPageMax:
		return PlacePage{}, apicode.RefuseInput("limit", apicode.InvalidInput, "limit must be one integer from %s%s",
			routing.IncludedPageText(Bounds, members), routing.RendersEachRowText(members))
	}
	page, err := keyset.Open(paging.order, address.EscapedPath(), sent, limit)
	switch {
	case errors.Is(err, keyset.ErrToken):
		err = apicode.RefuseInput("page_token", apicode.PageTokenInvalid,
			"page_token is no token of this list: send the address in the next of the page before it as it stands, or read the list from its first page")
	case errors.Is(err, keyset.ErrFilters):
		err = apicode.RefuseInput("page_token", apicode.PageTokenFilters,
			"page_token was made with other filters or other options: send the address in the next of the page before it as it stands, or read the list with these from its first page")
	}
	return PlacePage{Page: page, Order: paging.order}, err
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
// the Fetch rows that the query read. The query leaves out each row that is not in the caller's list, here
// and for total, so each page but the last holds as many rows as its limit. Where SQL cannot say which rows
// those are, Go leaves them out of the whole list, and keyset.Sort cuts it.
func Cut[T any](page PlacePage, rows []T, place func(row T) keyset.Place) ([]T, *string) {
	items, next := keyset.Cut(page.Page, rows, place)
	if items == nil {
		items = []T{}
	}
	return items, next
}
