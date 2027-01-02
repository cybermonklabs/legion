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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// The lists of this file are registered with Huma alone, on a table of their own.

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
}

type thingsOutput struct{ Body dispatchwire.List[thing] }

var (
	thingName = keyset.Column{SQL: "name", Type: keyset.Text}
	byName    = keyset.Order{Name: "name", Fixed: true, Columns: []keyset.Column{thingName}}
	byMade    = keyset.Order{Name: "made", Fixed: true, Columns: []keyset.Column{{SQL: "made", Type: keyset.Time}, thingName}}
	bySeen    = keyset.Order{Name: "seen", Columns: []keyset.Column{{SQL: "seen", Type: keyset.Time, Empty: keyset.EmptyAlwaysLast}, thingName}}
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

// things are the table and the list of it. leavesOutFirst makes the list leave the rows that are not the
// caller's out before the cut, and countsAll makes it count them: the two faults that the tests must find.
type things struct {
	t                         *testing.T
	database                  *store.Store
	handler                   http.Handler
	leavesOutFirst, countsAll bool
}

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
	for _, path := range []string{"/things", "/stuff"} {
		huma.Register(api, huma.Operation{Method: http.MethodGet, Path: path, OperationID: path, RejectUnknownQueryParameters: true},
			func(ctx context.Context, in *thingsInput) (*thingsOutput, error) {
				page, err := paging.Open(in.TokenPage, in.Include...)
				if refused, ok := errors.AsType[*apicode.Refused](err); ok {
					return nil, huma.NewError(refused.Code.Status(), refused.Code.Name()+": "+refused.Message)
				} else if err != nil {
					return nil, err
				}
				out := &thingsOutput{}
				out.Body, err = list.read(ctx, page, in.Reader)
				return out, err
			})
	}
	list.handler = mux
}

func (list *things) read(ctx context.Context, page resource.PlacePage, reader string) (answer dispatchwire.List[thing], err error) {
	const ofReader = ` where ($1 or reader in ('', $2))`
	if err := list.database.Pool.QueryRow(ctx, `select count(*) from things`+ofReader, list.countsAll, reader).Scan(&answer.Total); err != nil {
		return answer, err
	}
	behind, place := page.Behind(2)
	statement := `select name, made, seen, reader from things where ` + behind + ` order by ` + page.Order.Terms() + ` limit $1`
	found, err := list.database.Pool.Query(ctx, statement, slices.Concat([]any{page.Fetch()}, place)...)
	if err != nil {
		return answer, fmt.Errorf("%s: %w", statement, err)
	}
	defer found.Close()
	rows := []thing{}
	for found.Next() {
		var row thing
		if err := found.Scan(&row.Name, &row.Made, &row.Seen, &row.reader); err != nil {
			return answer, err
		}
		rows = append(rows, row)
	}
	ofAnother := func(row thing) bool { return row.reader != "" && row.reader != reader }
	if list.leavesOutFirst {
		rows = slices.DeleteFunc(rows, ofAnother)
	}
	rows, answer.Next = resource.Cut(page, rows, placeOf(page.Order))
	answer.Items = slices.DeleteFunc(rows, ofAnother)
	return answer, found.Err()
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

// seed writes eight rows, d to k, of which each value of made and of seen stands on two or more. Those
// that ofBo names are bo's alone.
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

// walked is what the pages of a list held: the names in their order, and of each page the number of its
// rows and the total.
type walked struct {
	names         string
	sizes, totals []int
}

// walk follows next from address to the last page, as reader, and runs between once the second page is read.
func (list *things) walk(address, reader string, between func()) (pages walked) {
	list.t.Helper()
	for {
		page := list.page(address, reader)
		for _, item := range page.Items {
			pages.names += item.Name
		}
		pages.sizes, pages.totals = append(pages.sizes, len(page.Items)), append(pages.totals, page.Total)
		if len(pages.sizes) == 2 {
			between()
		}
		if page.Next == nil {
			return pages
		}
		if address = *page.Next; len(pages.sizes) > 50 {
			list.t.Fatalf("the list has no last page: %v", pages)
		}
	}
}

func unchanged() {}

// faults says which of the rows that stayed in the list the pages did not hold exactly once.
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
// by each page's next as it stands, while rows join, leave and change behind and before the reader's place.
// Each row that is there from the first page to the last comes exactly once. In an order whose values can
// change, that holds for a row whose value did not.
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
			ofValue := whole
			if !order.Fixed {
				ofValue = without(whole, read+unread)
			}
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
				{"the value of a row that was read and of one that was not changes", func() {
					list.exec(`update things set seen = case when seen is null or seen < $2 then $3::timestamptz else $1::timestamptz end where name = any($4)`,
						minute(0), minute(30), minute(59), []string{read, unread})
				}, ofValue},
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

// ownFaults reads the list of two rows to a page in which the rows of ofBo are bo's alone, as ada, and says
// what is wrong with what ada gets.
func (list *things) ownFaults(ofBo string) []string {
	list.t.Helper()
	list.seed(ofBo)
	own := without(allNames, ofBo)
	pages := list.walk("/things?limit=2", "ada", unchanged)
	faults := pages.faults(own)
	if pages.names != own {
		faults = append(faults, fmt.Sprintf("the pages hold %s, want %s", pages.names, own))
	}
	for _, total := range pages.totals {
		if total != len(own) {
			faults = append(faults, fmt.Sprintf("a page counts %d, want %d", total, len(own)))
		}
	}
	return faults
}

// TestACallerReadsItsOwnRowsToTheLastPage reads a list as a caller whom some of its rows are not for: one
// in the middle of a page, one at the end of a page, each row of a page, and the last row. The caller gets
// each of its own rows once, no short page ends the list, and each page counts the caller's own rows.
func TestACallerReadsItsOwnRowsToTheLastPage(t *testing.T) {
	list := newThings(t, byName)
	for _, ofBo := range []string{"d", "e", "fg", "defg", "k", "jk", "ehik"} {
		if faults := list.ownFaults(ofBo); len(faults) > 0 {
			t.Errorf("without %s: %v", ofBo, faults)
		}
		if pages := list.walk("/things?limit=2", "bo", unchanged); pages.names != allNames || len(pages.sizes) != 4 {
			t.Errorf("the caller of all rows gets %v, want %s on four pages", pages, allNames)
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
	list.leavesOutFirst = true
	if len(list.ownFaults("f")) == 0 {
		t.Error("no fault is found in a list that leaves rows out before the cut")
	}
	list.leavesOutFirst, list.countsAll = false, true
	if len(list.ownFaults("f")) == 0 {
		t.Error("no fault is found in a list that counts rows that are not the caller's")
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
		strings.Replace(first, "red", "blue", 1):       "PAGE_TOKEN_FILTERS",
		backwards:                                      "PAGE_TOKEN_FILTERS",
		strings.Replace(first, "/things", "/stuff", 1): "PAGE_TOKEN_INVALID",
		"/things?page_token=bad":                       "PAGE_TOKEN_INVALID",
		"/things?page_token=":                          "PAGE_TOKEN_INVALID",
		"/things?include=text&limit=21":                "INVALID_LIMIT: limit must be one integer from 0 to 20 (default 20) with include=text, which renders each listed row",
		"/things?include=text,size&limit=50":           "INVALID_LIMIT: limit must be one integer from 0 to 20 (default 20) with include=text or include=size, which render each listed row",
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

// TestAPolicyGetsWhatAListRefuses holds what the policy of each list takes from here, each refusal once.
func TestAPolicyGetsWhatAListRefuses(t *testing.T) {
	var codes []string
	for _, refusal := range slices.Concat(resource.ListRefusals, resource.PagedBy(byName).Refusals()) {
		codes = append(codes, refusal.Code.Name())
	}
	if want := []string{"QUERY_KEY_UNKNOWN", "INVALID_LIMIT", "PAGE_TOKEN_INVALID", "PAGE_TOKEN_FILTERS"}; !slices.Equal(codes, want) {
		t.Errorf("a list refuses %v, want %v", codes, want)
	}
	if least, fallback, most := resource.Bounds.Limits(); least != 0 || fallback != 50 || most != 200 {
		t.Errorf("the bounds are %d, %d and %d, want those of TokenPage's tags: 0, 50 and 200", least, fallback, most)
	}
}

// TestNextIsTheAddressThatWasSent holds that next keeps the path and each key of the request.
func TestNextIsTheAddressThatWasSent(t *testing.T) {
	list := newThings(t, byName)
	list.seed("")
	next, err := url.Parse(*list.page("/things?limit=2&colour=dark%20red%26blue", "").Next)
	if err != nil || next.Path != "/things" || next.IsAbs() {
		t.Fatalf("next is %v (%v), want the path of the list", next, err)
	}
	sent := next.Query()
	if sent.Del("page_token"); sent.Encode() != "colour=dark+red%26blue&limit=2" {
		t.Errorf("next keeps %q of the request", sent.Encode())
	}
}

// Look is a part of an input that reads the request in a resolver of its own.
type Look struct{ colour string }

func (look *Look) Resolve(ctx huma.Context) []error {
	look.colour = ctx.Query("colour")
	return nil
}

// Part is a part of an input that holds the page.
type Part struct{ resource.TokenPage }

type (
	besideLook struct {
		resource.TokenPage
		Look
		Sort string `query:"sort" enum:"newest"`
	}
	inPart struct {
		Part
		Sort string `query:"sort"`
	}
	underLook struct {
		Part
		Look
	}
	underItsOwn struct {
		resource.TokenPage
		look Look
	}
)

func (in *underItsOwn) Resolve(ctx huma.Context) []error { return in.look.Resolve(ctx) }

// readBy is the input I as Huma fills it from one request, and what the page in it opens as.
func readBy[I any](t *testing.T, page func(*I) resource.TokenPage) (read *I, next *string, failed error) {
	t.Helper()
	mux := http.NewServeMux()
	huma.Register(humago.New(mux, huma.DefaultConfig("things", "1")), huma.Operation{Method: http.MethodGet, Path: "/things"},
		func(_ context.Context, in *I) (*thingsOutput, error) {
			opened, err := resource.PagedBy(byName).Open(page(in))
			if err == nil {
				_, next = resource.Cut(opened, []thing{{Name: "a"}, {Name: "b"}}, placeOf(byName))
			}
			read, failed = in, err
			return &thingsOutput{}, nil
		})
	w := httptest.NewRecorder()
	if mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/things?limit=1&sort=newest&colour=red", nil)); read == nil {
		t.Fatalf("an input of the type %T answers %d %s", *new(I), w.Code, w.Body)
	}
	return read, next, failed
}

// TestHumaFindsThePageOfAnInput holds that the page opens beside a sort of the input and a part with a
// resolver, and in a part that the input embeds.
func TestHumaFindsThePageOfAnInput(t *testing.T) {
	const want = "/things?colour=red&limit=1&sort=newest&page_token="
	beside, next, err := readBy(t, func(in *besideLook) resource.TokenPage { return in.TokenPage })
	if err != nil || next == nil || !strings.HasPrefix(*next, want) || beside.colour != "red" {
		t.Errorf("beside a part with a resolver the page names %v (%v), and that part reads %q", next, err, beside.colour)
	}
	if _, next, err := readBy(t, func(in *inPart) resource.TokenPage { return in.TokenPage }); err != nil || next == nil || !strings.HasPrefix(*next, want) {
		t.Errorf("in a part of the input the page names %v (%v)", next, err)
	}
}

// TestAPageUnderAnotherResolverIsNotOpened holds that the list fails, and answers no page without the
// request's other keys, where the input has a Resolve that hides the page's: Huma calls the outermost alone.
func TestAPageUnderAnotherResolverIsNotOpened(t *testing.T) {
	if _, next, err := readBy(t, func(in *underItsOwn) resource.TokenPage { return in.TokenPage }); err == nil {
		t.Errorf("under a Resolve of the input the page opens and names %v", next)
	}
	if _, next, err := readBy(t, func(in *underLook) resource.TokenPage { return in.TokenPage }); err == nil {
		t.Errorf("under the Resolve of a nearer part the page opens and names %v", next)
	}
}

// TestAPageThatHumaDidNotReadIsNotOpened holds that a handler whose input another reader filled fails, and
// answers no next page without the request's other keys.
func TestAPageThatHumaDidNotReadIsNotOpened(t *testing.T) {
	if page, err := resource.PagedBy(byName).Open(resource.TokenPage{Limit: 1}); err == nil {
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
	maybe := thingName
	maybe.Empty = keyset.EmptyLast
	for what, order := range map[string]keyset.Order{
		"no order":                        {},
		"no name":                         {Columns: []keyset.Column{thingName}},
		"no column":                       {Name: "name"},
		"a last column that can be empty": {Name: "name", Columns: []keyset.Column{thingName, maybe}},
	} {
		if stops(order) == nil {
			t.Errorf("a list with %s is declared", what)
		}
	}
	if said := stops(byName); said != nil {
		t.Errorf("a list by name is not declared: %v", said)
	}
	if page, err := (resource.Paging{}).Open(resource.TokenPage{Limit: 1}); err == nil {
		t.Errorf("a list with no order opens the page %+v", page)
	}
}
