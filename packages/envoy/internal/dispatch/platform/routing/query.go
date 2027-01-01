package routing

import (
	"reflect"

	"github.com/sjawhar/envoy/dispatchwire"
)

// AsOfQuery is the part of a read's query that names the past time to answer.
type AsOfQuery struct {
	AsOf string `query:"as_of"`
}

// PageQuery is the part of a list's query that names a page of it.
type PageQuery struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

// ListQuery is the part of a list's query that names a page of it by the token that the page before it gave.
type ListQuery struct {
	Limit     int     `query:"limit"`
	PageToken *string `query:"page_token"`
}

// QuerySort is the order that a list's query names.
type QuerySort struct {
	Field      string
	Descending bool
}

// QueryFilter is a member of a list's query that names a value, or that names none.
type QueryFilter[T any] struct {
	Set   bool
	None  bool
	Value T
}

// FilterParts hands a decoder the parts to fill, whatever type the value has.
func (filter *QueryFilter[T]) FilterParts() (set, none *bool, value reflect.Value) {
	return &filter.Set, &filter.None, reflect.ValueOf(&filter.Value).Elem()
}

// NewPage is the page that query names, holding items of a list of total. No items answer as an
// empty list, never as null.
func NewPage[T any](items []T, total int, query PageQuery) dispatchwire.Page[T] {
	if items == nil {
		items = []T{}
	}
	return dispatchwire.Page[T]{Items: items, Total: total, Limit: query.Limit, Offset: query.Offset}
}

// PageOf cuts the page that query names out of a whole list. A limit of 0 is the whole list.
func PageOf[T any](items []T, query PageQuery) dispatchwire.Page[T] {
	total := len(items)
	limit := query.Limit
	if limit == 0 {
		limit = total
	}
	start := min(query.Offset, total)
	end := start + min(limit, total-start)
	return NewPage(items[start:end:end], total, PageQuery{Limit: limit, Offset: query.Offset})
}

// NewList is the page of a list of total that holds items, with the address of the next page. No items answer
// as an empty list, never as null.
func NewList[T any](items []T, total int, next *string) dispatchwire.List[T] {
	if items == nil {
		items = []T{}
	}
	return dispatchwire.List[T]{Items: items, Total: total, Next: next}
}
