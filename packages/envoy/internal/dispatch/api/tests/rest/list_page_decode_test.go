//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

type pagedWidgetQuery struct {
	core.PageQueryForTest
	Project   []string       `query:"project"`
	Sort      core.QuerySort `query:"sort" enum:"name,made" default:"name"`
	PageToken *string        `query:"page_token"`
}

func widgetOrders() []keyset.Order {
	key := keyset.Column{SQL: "w.key", Type: keyset.Text}
	return []keyset.Order{
		{Name: "name", Columns: []keyset.Column{{SQL: "w.name", Type: keyset.Text}, key}},
		{Name: "made", Fixed: true, Columns: []keyset.Column{{SQL: "w.made", Type: keyset.Time}, key}},
	}
}

func pagedWidgetRoute(change func(*core.RouteRowForTest)) core.ApiRouteForTest {
	row := testserver.MadeUpRow()
	row.Query, row.Orders = pagedWidgetQuery{}, widgetOrders()
	change(&row)
	return testserver.MadeUpV2Route(row)
}

func widgetPage(t *testing.T, route core.ApiRouteForTest, target string) *keyset.Page {
	t.Helper()
	request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, target, nil), route)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return core.V2Page(request)
}

func nextWidgetPage(t *testing.T, route core.ApiRouteForTest, target string, last keyset.Place) string {
	t.Helper()
	page := *widgetPage(t, route, target)
	_, next := keyset.Cut(page, slices.Repeat([]keyset.Place{last}, page.Fetch()), func(place keyset.Place) keyset.Place { return place })
	if next == nil {
		t.Fatalf("GET %s: a page with a row behind it names no next one", target)
	}
	return *next
}

// TestTheV2DecoderOpensThePageOfAListThatDeclaresItsOrders holds what a list's handler is given: the
// page that the query's limit, sort and page_token name. A token that does not fit the query never
// reaches the handler, and a query that is wrong without it is refused for that first.
func TestTheV2DecoderOpensThePageOfAListThatDeclaresItsOrders(t *testing.T) {
	t.Parallel()
	route := pagedWidgetRoute(func(*core.RouteRowForTest) {})
	if first := widgetPage(t, route, "/api/v2/widgets"); first.After != nil || first.Limit != 50 {
		t.Fatalf("the first page is %+v, want the row's default limit and no place", first)
	}
	name := keyset.Place{keyset.TextValue("b"), keyset.TextValue("W-1")}
	next := nextWidgetPage(t, route, "/api/v2/widgets?project=A&limit=2&offset=4", name)
	if strings.Contains(next, "offset") {
		t.Errorf("the page after a page read by offset is %s, which names an offset beside its place", next)
	}
	if second := widgetPage(t, route, next); !slices.Equal(second.After, name) || second.Limit != 2 {
		t.Errorf("%s opens %+v, want limit 2 behind %+v", next, second, name)
	}
	made := keyset.Place{keyset.IntegerValue(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).UnixMicro()), keyset.TextValue("W-1")}
	byMade := nextWidgetPage(t, route, "/api/v2/widgets?sort=-made&limit=2", made)
	if second := widgetPage(t, route, byMade); !slices.Equal(second.After, made) {
		t.Errorf("%s opens %+v, want the page behind %+v", byMade, second, made)
	}
	for target, want := range map[string]apicode.Code{
		strings.Replace(next, "project=A", "project=B", 1): apicode.PageTokenFilters,
		next + "&project=B": apicode.PageTokenFilters,
		next + "&sort=made": apicode.PageTokenFilters,
		strings.Replace(byMade, "sort=-made", "sort=made", 1):                     apicode.PageTokenFilters,
		strings.Replace(next, "/api/v2/widgets", "/api/v2/projects/A/widgets", 1): apicode.PageTokenInvalid,
		"/api/v2/widgets?page_token=bad":                                          apicode.PageTokenInvalid,
		"/api/v2/widgets?page_token=":                                             apicode.PageTokenInvalid,
		next + "&offset=0":                                                        apicode.PageTokenOffset,
		"/api/v2/widgets?page_token=bad&offset=0":                                 apicode.PageTokenOffset,
		"/api/v2/widgets?page_token=bad&limit=x":                                  apicode.InvalidLimit,
		"/api/v2/widgets?page_token=bad&colour=red":                               apicode.QueryKeyUnknown,
	} {
		_, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, target, nil), route)
		if code := refusalCodeOf(err); code != want.Name() {
			t.Errorf("GET %s: %v, want %s", target, err, want.Name())
		}
	}
}

// TestAListThatFollowsTheCasesRefusesABadPageInTheirCodes holds what a list that pages by next answers
// where it follows the cases: a limit or an offset that does not fit is INVALID_INPUT with the key's
// name, and a page_token that does not fit keeps the code of its own case.
func TestAListThatFollowsTheCasesRefusesABadPageInTheirCodes(t *testing.T) {
	t.Parallel()
	route := pagedWidgetRoute(func(row *core.RouteRowForTest) {
		row.Refusals = []apicode.Refusal{
			{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset},
			{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
			{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
		}
	})
	handler := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, api.ServerReadV2QueryForTest(
		&api.ServerForTest{Server: &core.Server{}}, usecases.MustV2DecoderForTest(route),
		func(_ http.ResponseWriter, r *http.Request) { t.Errorf("GET %s: the handler ran", r.URL) }))
	next := nextWidgetPage(t, route, "/api/v2/widgets", keyset.Place{keyset.TextValue("b"), keyset.TextValue("W-1")})
	for target, want := range map[string]struct {
		code  apicode.Code
		input string
	}{
		"/api/v2/widgets?limit=x":                 {apicode.InvalidInput, "limit"},
		"/api/v2/widgets?offset=x":                {apicode.InvalidInput, "offset"},
		"/api/v2/widgets?page_token=bad&offset=0": {apicode.InvalidInput, "offset"},
		"/api/v2/widgets?page_token=bad":          {apicode.PageTokenInvalid, ""},
		next + "&project=B":                       {apicode.PageTokenFilters, ""},
	} {
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(http.MethodGet, target, nil))
		var refused struct{ Code, Input string }
		if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil {
			t.Fatalf("GET %s answered %d %s: %v", target, response.Code, response.Body, err)
		}
		if response.Code != http.StatusBadRequest || refused.Code != want.code.Name() || refused.Input != want.input {
			t.Errorf("GET %s answered %d %s with the input %q, want 400 %s with %q", target, response.Code, refused.Code, refused.Input, want.code.Name(), want.input)
		}
	}
}

// TestTheV2DecoderLeavesAListsOwnPageToItsHandler holds a query that names its page in the list's own
// form: the decoder opens none and judges no token of it.
func TestTheV2DecoderLeavesAListsOwnPageToItsHandler(t *testing.T) {
	t.Parallel()
	route := pagedWidgetRoute(func(row *core.RouteRowForTest) {
		row.OwnPage = func(query url.Values) bool { return query.Has("project") }
	})
	if page := widgetPage(t, route, "/api/v2/widgets?project=A&page_token=of-its-own"); page != nil {
		t.Errorf("the decoder opened %+v for a page that the list reads itself", page)
	}
	if page := widgetPage(t, route, "/api/v2/widgets"); page == nil {
		t.Error("the decoder opened no page for a query that names none of the list's own")
	}
}

// TestAListWhoseOrdersTheV2DecoderCannotPageRefusesToMount holds a row's orders to its query: each
// name that sort takes has an order, each order has a name that sort takes, and each ends in a place
// that no two rows share.
func TestAListWhoseOrdersTheV2DecoderCannotPageRefusesToMount(t *testing.T) {
	t.Parallel()
	if faults := usecases.UndecodableRoutesForTest([]core.ApiRouteForTest{pagedWidgetRoute(func(*core.RouteRowForTest) {})}); len(faults) > 0 {
		t.Fatalf("a well-formed list was refused: %q", faults)
	}
	type sortless struct {
		core.PageQueryForTest
		PageToken *string `query:"page_token"`
	}
	for name, change := range map[string]func(*core.RouteRowForTest){
		"a query that takes no page_token": func(row *core.RouteRowForTest) { row.Query = widgetQuery{} },
		"a sort without an order":          func(row *core.RouteRowForTest) { row.Orders = row.Orders[:1] },
		"an order that no sort names": func(row *core.RouteRowForTest) {
			row.Orders = append(row.Orders, keyset.Order{Name: "size", Columns: row.Orders[0].Columns})
		},
		"one order twice":               func(row *core.RouteRowForTest) { row.Orders = append(row.Orders, row.Orders[0]) },
		"an order of no columns":        func(row *core.RouteRowForTest) { row.Orders[0].Columns = nil },
		"two orders and no sort to ask": func(row *core.RouteRowForTest) { row.Query = sortless{} },
	} {
		if faults := usecases.UndecodableRoutesForTest([]core.ApiRouteForTest{pagedWidgetRoute(change)}); len(faults) != 1 {
			t.Errorf("%s: refused %q, want the row refused once", name, faults)
		}
	}
}

// TestEachListsRequestLineNamesTheDeclaredKeysOfItsQuery holds the log that says who still pages by
// offset or sends no sort: the line of a request to a list of /api/v2 names each key that the list
// declares and the request sends, and neither a value nor a key that the list does not declare.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEachListsRequestLineNamesTheDeclaredKeysOfItsQuery(t *testing.T) {
	logged := apitest.CaptureLog(t)
	for _, list := range declaredLists(t) {
		handler := accesslog.HandlerOn(list.address, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := api.DecodeV2RequestForTest(r, list.route); err != nil {
				w.WriteHeader(http.StatusBadRequest)
			}
		}), nil, nil, nil)
		path := strings.NewReplacer("{", "", "}", "").Replace(list.address)
		for _, key := range testserver.DeclaredQueryKeys(list.route) {
			mark := logged.Len()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path+"?"+key+"=hush-value&hush-key=1", nil))
			lines := accesslogtest.Lines(logged.String()[mark:])
			if len(lines) != 1 {
				t.Fatalf("GET %s?%s wrote %d request lines, want one:\n%s", path, key, len(lines), strings.Join(lines, "\n"))
			}
			if named := accesslogtest.Field(lines[0], "query_keys"); named != key || strings.Contains(lines[0], "hush") {
				t.Errorf("GET %s?%s beside a key of the caller's own: the line names query_keys %q, want the declared key alone:\n%s", path, key, named, lines[0])
			}
		}
	}
}
