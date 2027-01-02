package resource_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

type thing struct {
	Name   string     `json:"name"`
	Made   time.Time  `json:"made"`
	Seen   *time.Time `json:"seen"`
	reader string
}

type thingsInput struct {
	resource.TokenPage
	Colour  string   `query:"colour"`
	Include []string `query:"include" enum:"text,size"`
	Reader  string   `header:"Reader"`

	address url.URL
}

// Resolve takes the address of the request, which routing.Chain gives to an input of Dispatch.
func (in *thingsInput) Resolve(ctx huma.Context) []error {
	in.address = ctx.URL()
	return nil
}

type thingsOutput struct{ Body dispatchwire.List[thing] }

var (
	thingName = keyset.Column{SQL: "name", Type: keyset.Text}
	byName    = keyset.Order{Name: "name", Fixed: true, Columns: []keyset.Column{thingName}}
	byMade    = keyset.Order{Name: "made", Fixed: true, Columns: []keyset.Column{{SQL: "made", Type: keyset.Time}, thingName}}
	bySeen    = keyset.Order{Name: "seen", Fixed: true, Columns: []keyset.Column{{SQL: "seen", Type: keyset.Time, Empty: keyset.EmptyAlwaysLast}, thingName}}
	byShared  = keyset.Order{Name: "shared", Fixed: true, Columns: []keyset.Column{{SQL: "made", Type: keyset.Time}}}
)

func placeOf(order keyset.Order) func(thing) keyset.Place {
	return func(row thing) keyset.Place {
		name := keyset.TextValue(row.Name)
		switch order.Name {
		case "shared":
			return keyset.Place{keyset.IntegerValue(row.Made.UnixMicro())}
		case "made":
			return keyset.Place{keyset.IntegerValue(row.Made.UnixMicro()), name}
		case "seen":
			if row.Seen == nil {
				return keyset.Place{{}, name}
			}
			return keyset.Place{keyset.IntegerValue(row.Seen.UnixMicro()), name}
		}
		return keyset.Place{name}
	}
}

type things struct {
	t        *testing.T
	database *store.Store
	handler  http.Handler
	order    keyset.Order
	fault    string
}

const (
	leavesOutBeforeCut = "it leaves the rows that are not in the caller's list out of those that it cuts"
	leavesOutAfterCut  = "it leaves the rows that are not in the caller's list out of those that it cut"
	countsAll          = "it counts the rows that are not in the caller's list"
)

func newThings(t *testing.T, order keyset.Order) *things {
	t.Helper()
	list := &things{t: t, database: storetest.Open(t)}
	list.exec(`create table things (name text primary key, made timestamptz not null, seen timestamptz, reader text not null default '')`)
	list.serve(order)
	return list
}

func (list *things) serve(order keyset.Order) {
	paging, mux := resource.PagedBy(order), http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("things", "1"))
	for _, path := range []string{"/things", "/stuff", "/things/{of}"} {
		huma.Register(api, huma.Operation{Method: http.MethodGet, Path: path, OperationID: path, RejectUnknownQueryParameters: true},
			func(ctx context.Context, in *thingsInput) (*thingsOutput, error) {
				page, err := paging.Open(&in.address, in.Limit, in.Include...)
				if refused, ok := errors.AsType[*apicode.Refused](err); ok {
					return nil, huma.NewError(refused.Code.Status(), fmt.Sprintf("%s of %s: %s", refused.Code.Name(), refused.Input, refused.Message))
				} else if err != nil {
					return nil, err
				}
				out := &thingsOutput{}
				out.Body, err = list.read(ctx, page, in.Reader)
				return out, err
			})
	}
	list.handler, list.order = mux, order
}

func (list *things) read(ctx context.Context, page resource.PlacePage, reader string) (answer dispatchwire.List[thing], err error) {
	const ofCaller = `(reader in ('', $1) or $2)`
	behind, place := page.Behind(4)
	statement := `select name, made, seen, reader from things where ` + ofCaller + ` and ` + behind + ` order by ` + page.Order.Terms() + ` limit $3`
	inGo := list.fault == leavesOutBeforeCut || list.fault == leavesOutAfterCut
	var rows []thing
	err = list.database.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select count(*) from things where `+ofCaller, reader, list.fault == countsAll).Scan(&answer.Total); err != nil {
			return err
		}
		found, err := tx.Query(ctx, statement, slices.Concat([]any{reader, inGo, page.Fetch()}, place)...)
		if err != nil {
			return err
		}
		rows, err = pgx.CollectRows(found, func(found pgx.CollectableRow) (row thing, err error) {
			return row, found.Scan(&row.Name, &row.Made, &row.Seen, &row.reader)
		})
		return err
	})
	if err != nil {
		return answer, fmt.Errorf("%s: %w", statement, err)
	}
	ofAnother := func(row thing) bool { return row.reader != "" && row.reader != reader }
	if list.fault == leavesOutBeforeCut {
		rows = slices.DeleteFunc(rows, ofAnother)
	}
	answer.Items, answer.Next = keyset.Cut(page.Page, rows, placeOf(page.Order))
	if list.fault == leavesOutAfterCut {
		answer.Items = slices.DeleteFunc(answer.Items, ofAnother)
	}
	return answer, nil
}

func (list *things) exec(statement string, arguments ...any) {
	list.t.Helper()
	if _, err := list.database.Pool.Exec(context.Background(), statement, arguments...); err != nil {
		list.t.Fatalf("%s: %v", statement, err)
	}
}

func minute(number int) time.Time {
	return time.Date(2026, 12, 31, 9, number, 0, 999_000, time.UTC)
}

const allNames = "defghijk"

func (list *things) seed(ofBo string) {
	list.t.Helper()
	list.exec(`delete from things`)
	for index, name := range strings.Split(allNames, "") {
		var seen *time.Time
		if index < 6 {
			seen = new(minute(40 - index/2))
		}
		reader := ""
		if strings.Contains(ofBo, name) {
			reader = "bo"
		}
		list.exec(`insert into things values ($1, $2, $3, $4)`, name, minute(10+index/3), seen, reader)
	}
}

func (list *things) get(address, reader string) *httptest.ResponseRecorder {
	request, w := httptest.NewRequest(http.MethodGet, address, nil), httptest.NewRecorder()
	request.Header.Set("Reader", reader)
	list.handler.ServeHTTP(w, request)
	return w
}

func (list *things) page(address, reader string) (page dispatchwire.List[thing]) {
	list.t.Helper()
	w := list.get(address, reader)
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK {
		list.t.Fatalf("GET %s answers %d %s", address, w.Code, w.Body)
	}
	return page
}

type walked struct {
	names         string
	sizes, totals []int
	lasts         []thing
	nexts         []string
}

func (list *things) walk(address, reader string, between func()) (pages walked) {
	list.t.Helper()
	for {
		page := list.page(address, reader)
		var last thing
		for _, last = range page.Items {
			pages.names += last.Name
		}
		pages.lasts = append(pages.lasts, last)
		pages.sizes, pages.totals = append(pages.sizes, len(page.Items)), append(pages.totals, page.Total)
		if len(pages.sizes) == 2 {
			between()
		}
		if page.Next == nil {
			return pages
		}
		pages.nexts = append(pages.nexts, *page.Next)
		if address = *page.Next; len(pages.sizes) > 50 {
			list.t.Fatalf("the list has no last page: %v", pages)
		}
	}
}

func unchanged() {}

func (pages walked) faults(stayed string) (faults []string) {
	for _, name := range strings.Split(stayed, "") {
		if count := strings.Count(pages.names, name); count != 1 {
			faults = append(faults, fmt.Sprintf("%s comes %d times in %s", name, count, pages.names))
		}
	}
	return faults
}

func without(names, gone string) string {
	return strings.Map(func(name rune) rune {
		if strings.ContainsRune(gone, name) {
			return -1
		}
		return name
	}, names)
}

// TestAListIsReadWholeByItsNextPages reads a list in each of several orders, one and three rows to a page,
// by each page's next as it stands, while rows join and leave behind and before the reader's place. Each value
// of made and of seen stands on two rows or more. Each row that is there from the first page to the last comes
// exactly once.
func TestAListIsReadWholeByItsNextPages(t *testing.T) {
	list := newThings(t, byName)
	for _, order := range []keyset.Order{byName, byName.Reversed(), byMade, byMade.Reversed(), bySeen, bySeen.Reversed()} {
		list.serve(order)
		list.seed("")
		whole := list.walk("/things?limit=100", "", unchanged).names
		if len(whole) != len(allNames) {
			t.Fatalf("by %s: the fixture lists %s, want the rows %s", order.Terms(), whole, allNames)
		}
		for _, limit := range []int{1, 3} {
			read, unread, lastRead := whole[:1], whole[7:], whole[2*limit-1:2*limit]
			for _, step := range []struct {
				name    string
				between func()
				stayed  string
			}{
				{"nothing changes", unchanged, whole},
				{"rows join at both ends", func() {
					list.exec(`insert into things values ('a', $1, $2), ('z', $2, $1)`, minute(0), minute(59))
				}, whole},
				{"a row that was read leaves", func() { list.exec(`delete from things where name = $1`, read) }, without(whole, read)},
				{"a row that was not read leaves", func() { list.exec(`delete from things where name = $1`, unread) }, without(whole, unread)},
				{"the last row that was read leaves", func() { list.exec(`delete from things where name = $1`, lastRead) }, without(whole, lastRead)},
			} {
				list.seed("")
				pages := list.walk(fmt.Sprintf("/things?limit=%d", limit), "", step.between)
				for _, fault := range pages.faults(step.stayed) {
					t.Errorf("by %s, limit=%d, %s: %s", order.Terms(), limit, step.name, fault)
				}
				if step.name == "nothing changes" && (pages.names != whole || slices.Max(pages.sizes) > limit) {
					t.Errorf("by %s, limit=%d: the pages hold %v, want %s", order.Terms(), limit, pages, whole)
				}
			}
		}
	}
}

func (list *things) ownFaults(ofBo string) []string {
	list.t.Helper()
	list.seed(ofBo)
	own := without(allNames, ofBo)
	pages := list.walk("/things?limit=2", "ada", unchanged)
	faults := pages.faults(own)
	if pages.names != own {
		faults = append(faults, fmt.Sprintf("the pages hold %s, want %s", pages.names, own))
	}
	for index, size := range pages.sizes {
		if last := index == len(pages.sizes)-1; size != 2 && !(last && size == 1) {
			faults = append(faults, fmt.Sprintf("page %d of %d holds %d rows", index+1, len(pages.sizes), size))
		}
	}
	for _, total := range pages.totals {
		if total != len(own) {
			faults = append(faults, fmt.Sprintf("a page counts %d, want %d", total, len(own)))
		}
	}
	for index, next := range pages.nexts {
		address, err := url.Parse(next)
		if err != nil {
			list.t.Fatal(err)
		}
		behind, err := keyset.Open(list.order, address.EscapedPath(), address.Query(), 2)
		if err != nil {
			list.t.Fatalf("%s: %v", next, err)
		}
		if last := placeOf(list.order)(pages.lasts[index]); !slices.Equal(behind.After, last) {
			faults = append(faults, fmt.Sprintf("the page behind page %d begins at %v, want its last row %v", index+1, behind.After, last))
		}
	}
	return faults
}

// TestACallerReadsItsOwnRowsToTheLastPage reads a list as ada, in whose list bo's rows are not: one in the
// middle of a page, one at its end, each row of a page, and the last row. Each row of the list comes once, each
// page but the last is full, each page counts the list, and each next page begins behind the last row of the
// page before it.
func TestACallerReadsItsOwnRowsToTheLastPage(t *testing.T) {
	list := newThings(t, byName)
	for _, order := range []keyset.Order{byName, byMade} {
		list.serve(order)
		for _, ofBo := range []string{"d", "e", "fg", "defg", "k", "jk", "ehik"} {
			if faults := list.ownFaults(ofBo); len(faults) > 0 {
				t.Errorf("by %s, without %s: %v", order.Name, ofBo, faults)
			}
			if pages := list.walk("/things?limit=2", "bo", unchanged); pages.names != allNames || len(pages.sizes) != 4 {
				t.Errorf("by %s, the caller of all rows gets %v, want %s on four pages", order.Name, pages, allNames)
			}
		}
	}
}

// TestTheWalkFindsAWrongList is the control of the two tests above.
func TestTheWalkFindsAWrongList(t *testing.T) {
	list := newThings(t, byShared)
	list.seed("")
	if pages := list.walk("/things?limit=1", "", unchanged); len(pages.faults(allNames)) == 0 {
		t.Errorf("no fault is found in an order in which two rows share a place: %v", pages)
	}
	list.serve(byName)
	for fault, finds := range map[string][]string{
		leavesOutBeforeCut: {"the pages hold"},
		leavesOutAfterCut:  {"holds 1 rows", "want its last row"},
		countsAll:          {"a page counts"},
	} {
		list.fault = fault
		found := strings.Join(list.ownFaults("e"), "; ")
		for _, want := range finds {
			if !strings.Contains(found, want) {
				t.Errorf("a list with the fault that %s: found %q, want %q among it", fault, found, want)
			}
		}
	}
}

// TestAPageTokenFitsItsListAlone holds the refusals of a page, and what may change from page to page.
func TestAPageTokenFitsItsListAlone(t *testing.T) {
	list := newThings(t, byName)
	list.seed("")
	first := *list.page("/things?colour=red&limit=2", "").Next
	list.serve(byName.Reversed())
	backwards := *list.page("/things?colour=red&limit=2", "").Next
	list.serve(byName)
	for address, want := range map[string]string{
		strings.Replace(first, "red", "blue", 1):       "PAGE_TOKEN_FILTERS of page_token",
		backwards:                                      "PAGE_TOKEN_FILTERS of page_token",
		strings.Replace(first, "/things", "/stuff", 1): "PAGE_TOKEN_INVALID of page_token",
		"/things?page_token=bad":                       "PAGE_TOKEN_INVALID of page_token",
		"/things?include=text&limit=21":                "INVALID_INPUT of limit: limit must be one integer from 0 to 20 (default 20) with include=text, which renders each listed row",
		"/things?include=text,size&limit=50":           "INVALID_INPUT of limit: limit must be one integer from 0 to 20 (default 20) with include=text or include=size, which render each listed row",
		"/things?offset=0":                             "offset",
		"/things?sort=name":                            "sort",
		"/things?limit=201":                            "limit",
	} {
		if w := list.get(address, ""); w.Code < 400 || w.Code > 499 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s answers %d %s, want a refusal with %s", address, w.Code, w.Body, want)
		}
	}
	if pages := list.walk(strings.Replace(first, "limit=2", "limit=6", 1), "", unchanged); pages.names != "fghijk" || len(pages.sizes) != 1 {
		t.Errorf("a larger limit at the second page gives %v, want the six rows behind the place", pages)
	}
	if none := list.page("/things?limit=0", ""); none.Items == nil || len(none.Items) != 0 || none.Total != 8 || none.Next != nil {
		t.Errorf("limit=0 answers %+v, want no row, the count and no next page", none)
	}
}

// TestEachRefusalHasTheCodeThatThePolicyNames holds that a list answers the refusals of its policy.
func TestEachRefusalHasTheCodeThatThePolicyNames(t *testing.T) {
	list := newThings(t, byName)
	list.seed("")
	addresses := map[apicode.Condition]string{
		apicode.ValueInvalid:               "/things?include=text&limit=21",
		apicode.PageTokenUnreadable:        "/things?page_token=bad",
		apicode.ContinuationOfOtherFilters: *list.page("/things?limit=2", "").Next + "&colour=red",
	}
	refusals := slices.DeleteFunc(resource.PagedBy(byName).Refusals(), func(refusal apicode.Refusal) bool {
		return refusal.Condition == apicode.QueryKeyUndeclared
	})
	if len(refusals) != len(addresses) {
		t.Errorf("the policy names %d refusals, want the %d of a page", len(refusals), len(addresses))
	}
	for _, refusal := range refusals {
		address, want := addresses[refusal.Condition], refusal.Code.Name()+" of "
		if w := list.get(address, ""); w.Code != refusal.Code.Status() || !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s answers %d %s, and the policy names %d %s", address, w.Code, w.Body, refusal.Code.Status(), refusal.Code.Name())
		}
	}
}

// TestNextHoldsThePathAsItWasSent reads a list whose path holds an escaped slash.
func TestNextHoldsThePathAsItWasSent(t *testing.T) {
	list := newThings(t, byName)
	list.seed("")
	const path = "/things/a%2Fb?"
	if first := list.get(path+"limit=1", "").Body.String(); !strings.Contains(first, `"next":"`+path) {
		t.Fatalf("GET %s answers %s, want a next page at the same path", path+"limit=1", first)
	}
	if pages := list.walk(path+"limit=1", "", unchanged); pages.names != allNames {
		t.Errorf("the pages of %s hold %s, want %s", path, pages.names, allNames)
	}
}

// TestAPageWithAMemberOfEachRowIsSmaller reads 55 rows with and without a member that each row then holds.
func TestAPageWithAMemberOfEachRowIsSmaller(t *testing.T) {
	list := newThings(t, byName)
	list.exec(`insert into things select 'n' || lpad(i::text, 2, '0'), $1::timestamptz from generate_series(1, 55) i`, minute(1))
	for query, want := range map[string][]int{
		"":                       {50, 5},
		"?limit=21":              {21, 21, 13},
		"?include=text":          {20, 20, 15},
		"?include=text,size":     {20, 20, 15},
		"?include=text&limit=20": {20, 20, 15},
		"?include=text&limit=19": {19, 19, 17},
		"?include=text&limit=0":  {0},
	} {
		if pages := list.walk("/things"+query, "", unchanged); !slices.Equal(pages.sizes, want) {
			t.Errorf("the pages of /things%s hold %v rows, want %v", query, pages.sizes, want)
		}
	}
}

// TestAnEmptyListAnswersAnEmptyArray holds that items is never null, in an answer and in the document.
func TestAnEmptyListAnswersAnEmptyArray(t *testing.T) {
	page, err := resource.PagedBy(byName).Open(&url.URL{Path: "/things"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	var empty dispatchwire.List[thing]
	empty.Items, empty.Next = keyset.Cut(page.Page, []thing(nil), placeOf(page.Order))
	if body, err := json.Marshal(empty); err != nil || string(body) != `{"items":[],"total":0,"next":null}` {
		t.Errorf("an empty list answers %s (%v), want an empty array of items", body, err)
	}
	schema := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer).Schema(reflect.TypeOf(empty), false, "")
	if items := schema.Properties["items"]; items.Type != huma.TypeArray || items.Nullable {
		t.Errorf("the document says of items the type %s, null allowed: %t, want an array alone", items.Type, items.Nullable)
	}
}

// TestThePolicyBoundsAPageAsItsTagsDo holds that the policy of a list and the input that Huma reads say the
// same of limit.
func TestThePolicyBoundsAPageAsItsTagsDo(t *testing.T) {
	limit, _ := reflect.TypeFor[resource.TokenPage]().FieldByName("Limit")
	least, fallback, most := resource.Bounds.Limits()
	for tag, want := range map[string]int{"minimum": least, "default": fallback, "maximum": most} {
		if got := limit.Tag.Get(tag); got != strconv.Itoa(want) {
			t.Errorf("the tag %s of limit is %q, and the policy says %d", tag, got, want)
		}
	}
}

// TestThePolicyHasTheOrderThatAPageIsReadIn holds each column of it with its direction.
func TestThePolicyHasTheOrderThatAPageIsReadIn(t *testing.T) {
	for _, order := range []keyset.Order{byMade, byMade.Reversed()} {
		paging := resource.PagedBy(order)
		page, err := paging.Open(&url.URL{Path: "/things"}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if orders := paging.Orders(); !reflect.DeepEqual(orders, []keyset.Order{order}) || !reflect.DeepEqual(page.Order, order) {
			t.Errorf("the policy has the orders %+v and a page is read in %+v, want %+v for both", orders, page.Order, order)
		}
	}
}

// TestAListComposesWithItsPolicy holds that the composition takes the bounds and the order of a list that
// embeds a TokenPage.
func TestAListComposesWithItsPolicy(t *testing.T) {
	type input struct {
		routing.Chain
		resource.TokenPage
	}
	layer := routing.Layer{
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler { return next }
		},
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
	}
	list := routing.Bind(routing.Operation[input, struct{}]{
		Huma:   huma.Operation{Method: http.MethodGet, Path: "/things"},
		Policy: routing.Policy{Versions: routing.OnlyV2, List: resource.Bounds, Orders: resource.PagedBy(byName).Orders()},
	}, func(context.Context, *input) (*struct{}, error) { return nil, nil }, routing.Hooks{})
	if err := routing.Compose(humago.New(http.NewServeMux(), huma.DefaultConfig("things", "1")), layer, []routing.Binding{list}); err != nil {
		t.Errorf("a list with its bounds and its order does not start: %v", err)
	}
}

// TestAPageWithoutAnAddressIsNotOpened holds that the list then fails, and names no next page that lacks
// the request's other keys.
func TestAPageWithoutAnAddressIsNotOpened(t *testing.T) {
	if page, err := resource.PagedBy(byName).Open(nil, 1); err == nil {
		t.Errorf("a page with no address opens as %+v", page)
	}
}

// TestAWrongOrderStopsTheStart holds that a list is never declared in an order that has no next page.
func TestAWrongOrderStopsTheStart(t *testing.T) {
	stops := func(order keyset.Order) (said any) {
		defer func() { said = recover() }()
		resource.PagedBy(order)
		return nil
	}
	moving := byName
	moving.Fixed = false
	for what, order := range map[string]keyset.Order{"no order": {Fixed: true}, "an order that is not fixed": moving} {
		if stops(order) == nil {
			t.Errorf("a list with %s is declared", what)
		}
	}
	if said := stops(byName); said != nil {
		t.Errorf("a list by name is not declared: %v", said)
	}
	if page, err := (resource.Paging{}).Open(&url.URL{Path: "/things"}, 1); err == nil {
		t.Errorf("a list with no order opens the page %+v", page)
	}
}
