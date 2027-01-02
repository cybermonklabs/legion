package usecases

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	query := reflect.ValueOf(decoded.Query)
	order := d.orders[0]
	if sort, sorts := d.query.Field("sort"); sorts {
		order, _ = routing.OrderNamed(d.orders, query.FieldByIndex(sort.Index).Interface().(core.QuerySort))
	}
	limit, _ := d.query.Field("limit")
	page, err := core.OpenPage(r, d.ownPage, order, int(query.FieldByIndex(limit.Index).Int()))
	if err != nil || page == nil {
		return nil, err
	}
	if offset, pages := d.query.Field("offset"); pages {
		page.Offset = int(query.FieldByIndex(offset.Index).Int())
	}
	return page, nil
}
