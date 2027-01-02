package usecases

import (
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (d *V2Decoder) pagesAs(route core.ApiRoute) bool {
	return reflect.DeepEqual(d.orders, route.Orders) &&
		reflect.ValueOf(d.ownPage).Pointer() == reflect.ValueOf(route.OwnPage).Pointer()
}

func (d *V2Decoder) noteListQuery(r *http.Request, given url.Values) {
	if _, pages := d.query.Field("limit"); !pages {
		return
	}
	accesslog.NoteListQuery(r.Context(), slices.DeleteFunc(d.query.Declared(), func(key string) bool {
		return !given.Has(key) || key == "session" && d.NoSession
	}))
}

func (d *V2Decoder) openPage(r *http.Request, decoded *core.V2Request) (*keyset.Page, error) {
	if len(d.orders) == 0 {
		return nil, nil
	}
	sent := core.SentQuery(r)
	if d.ownPage != nil && d.ownPage(sent) {
		return nil, nil
	}
	if sent.Has("page_token") && sent.Has("offset") {
		return nil, core.Errorf(apicode.PageTokenOffset,
			"page_token holds the place of the page, so it takes no offset: send the address in next as it stands, or page by offset without page_token")
	}
	query := reflect.ValueOf(decoded.Query)
	order := d.orders[0]
	if sort, sorts := d.query.Field("sort"); sorts {
		order, _ = routing.OrderNamed(d.orders, query.FieldByIndex(sort.Index).Interface().(core.QuerySort))
	}
	limit, _ := d.query.Field("limit")
	page, err := keyset.Open(order, r.URL.EscapedPath(), sent, int(query.FieldByIndex(limit.Index).Int()))
	if sent.Has("page_token") && !errors.Is(err, keyset.ErrToken) {
		accesslog.NotePlacePage(r.Context())
	}
	switch {
	case errors.Is(err, keyset.ErrToken):
		return nil, core.Errorf(apicode.PageTokenInvalid,
			"page_token is no token of this list: send the address in the next of the page before it as it stands, or read the list from its first page")
	case errors.Is(err, keyset.ErrFilters):
		return nil, core.Errorf(apicode.PageTokenFilters,
			"page_token was made with other filters, another sort or other options: send the address in the next of the page before it as it stands, or read the list with these from its first page")
	case err != nil:
		return nil, err
	}
	if offset, pages := d.query.Field("offset"); pages {
		page.Offset = int(query.FieldByIndex(offset.Index).Int())
	}
	return &page, nil
}
