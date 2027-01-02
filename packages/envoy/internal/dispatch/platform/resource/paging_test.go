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
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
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
	hidden bool
}

var (
	thingName   = keyset.Column{SQL: "name", Type: keyset.Text}
	thingOrders = []keyset.Order{
		{Name: "name", Fixed: true, Columns: []keyset.Column{thingName}},
		{Name: "made", Fixed: true, Columns: []keyset.Column{{SQL: "made", Type: keyset.Time}, thingName}},
		{Name: "seen", Columns: []keyset.Column{{SQL: "seen", Type: keyset.Time, Empty: keyset.EmptyAlwaysLast}, thingName}},
	}
)

func placeOfThing(order keyset.Order, row thing) keyset.Place {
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

type thingPage = dispatchwire.List[thing]

// thingInput is the input of a list with several orders that still takes offset.
type thingInput struct {
	routing.Chain
	resource.TokenPage
	Look
	Include []string `query:"include" enum:"text,colour"`
	Sort    string   `query:"sort" enum:"name,-name,made,-made,seen,-seen" default:"name"`
	Offset  int      `query:"offset" minimum:"0"`
	Colour  string   `query:"colour"`
}

// plainInput is the input of a list with one order, which takes neither sort nor offset.
type plainInput struct {
	routing.Chain
	resource.TokenPage
}

// Look is a part of an input that reads the request in a resolver of its own, beside that of the Chain.
type Look struct{ colour string }

func (look *Look) Resolve(ctx huma.Context) []error {
	if look.colour = ctx.Query("colour"); look.colour == "none" {
		return []error{errors.New("a thing has a colour")}
	}
	return nil
}

// things is a list of its own: a table, and the operation of a list that leaves out its hidden rows after
// the cut. wrong makes the handler leave them out before it.
type things struct {
	t        *testing.T
	database *store.Store
	handler  http.Handler
	wrong    bool
}

func newThings(t *testing.T) *things {
	t.Helper()
	list := &things{t: t, database: storetest.Open(t)}
	list.exec(`create table things (name text primary key, made timestamptz not null, seen timestamptz, hidden boolean not null default false)`)
	serve(list, resource.Paging{Orders: thingOrders, Offset: true}, func(in *thingInput, paging resource.Paging) (resource.PlacePage, int, error) {
		if in.colour != in.Colour {
			t.Errorf("the input's own resolver read the colour %q, and Huma %q", in.colour, in.Colour)
		}
		limit, err := in.LimitWith(in.Address(), in.Include)
		if err != nil {
			return resource.PlacePage{}, 0, err
		}
		page, err := paging.Open(in.Address(), in.Sort, limit)
		return page, in.Offset, err
	})
	return list
}

func servePlain(list *things, order keyset.Order) {
	serve(list, resource.Paging{Orders: []keyset.Order{order}}, func(in *plainInput, paging resource.Paging) (resource.PlacePage, int, error) {
		page, err := paging.Open(in.Address(), "", in.Limit)
		return page, 0, err
	})
}

// serve serves list at /things and at /stuff, each by the operation that resource.List declares for an
// input I, whose page open opens.
func serve[I any](list *things, paging resource.Paging, open func(*I, resource.Paging) (resource.PlacePage, int, error)) {
	list.t.Helper()
	mux := http.NewServeMux()
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header}
		},
	}
	var bindings []routing.Binding
	for _, path := range []string{"/things", "/stuff"} {
		kind := resource.Kind[thing]{Path: path, Pages: paging}
		operation := resource.List[I, thingPage](routing.NewSet("things", routing.Policy{}), kind, "The things.")
		bindings = append(bindings, routing.BindPlain(operation, func(ctx context.Context, in *I) (*resource.Answer[thingPage], error) {
			page, offset, err := open(in, kind.Pages)
			if refused, ok := errors.AsType[*apicode.Refused](err); ok {
				code := refused.Code
				return nil, routing.NewProblem(code.Status(), code.Name(), refused.Message, map[string]string{"code": code.Name()}, nil)
			} else if err != nil {
				return nil, err
			}
			return list.read(ctx, page, offset)
		}, routing.Hooks{}))
	}
	if err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil))), layer, bindings); err != nil {
		list.t.Fatal(err)
	}
	list.handler = mux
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

// seed writes eight rows, d to k, of which each value of made and of seen stands on two or more.
func (list *things) seed(hidden ...string) {
	list.t.Helper()
	list.exec(`delete from things`)
	for index, name := range strings.Split("defghijk", "") {
		var seen *time.Time
		if index < 6 {
			seen = new(minute(40 - index/2))
		}
		list.exec(`insert into things values ($1, $2, $3, $4)`, name, minute(10+index/3), seen, slices.Contains(hidden, name))
	}
}

func (list *things) read(ctx context.Context, page resource.PlacePage, offset int) (*resource.Answer[thingPage], error) {
	behind, place := page.Behind(3)
	statement := `select name, made, seen, hidden from things where ` + behind + ` order by ` + page.Order.Terms() + ` limit $1 offset $2`
	found, err := list.database.Pool.Query(ctx, statement, slices.Concat([]any{page.Fetch(), offset}, place)...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", statement, err)
	}
	defer found.Close()
	var rows []thing
	for found.Next() {
		var row thing
		if err := found.Scan(&row.Name, &row.Made, &row.Seen, &row.hidden); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	if err := found.Err(); err != nil {
		return nil, err
	}
	isHidden := func(row thing) bool { return row.hidden }
	if list.wrong {
		rows = slices.DeleteFunc(rows, isHidden)
	}
	answer := thingPage{}
	answer.Items, answer.Next = resource.Cut(page, rows, placeOfThing)
	answer.Items = slices.DeleteFunc(answer.Items, isHidden)
	if answer.Items == nil {
		answer.Items = []thing{}
	}
	return &resource.Answer[thingPage]{Body: answer}, nil
}

func (list *things) get(address string, into any) int {
	list.t.Helper()
	w := httptest.NewRecorder()
	list.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, address, nil))
	if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
		list.t.Fatalf("GET %s: %d %s", address, w.Code, w.Body)
	}
	return w.Code
}

// walk follows next from address to the last page, and runs between once the second page is read. It
// answers the names in the order that the pages held them, and the number of names of each page.
func (list *things) walk(address string, between func()) (names []string, sizes []int) {
	list.t.Helper()
	for {
		var page thingPage
		if status := list.get(address, &page); status != http.StatusOK {
			list.t.Fatalf("GET %s answers %d", address, status)
		}
		for _, item := range page.Items {
			names = append(names, item.Name)
		}
		if sizes = append(sizes, len(page.Items)); len(sizes) == 2 {
			between()
		}
		if page.Next == nil {
			return names, sizes
		}
		if address = *page.Next; len(sizes) > 50 {
			list.t.Fatalf("the list has no last page: %v", names)
		}
	}
}

// pageFaults says which of the rows that stayed in the list the pages did not hold exactly once.
func pageFaults(names, stayed []string) []string {
	var faults []string
	for _, name := range stayed {
		if count := len(slices.DeleteFunc(slices.Clone(names), func(read string) bool { return read != name })); count != 1 {
			faults = append(faults, fmt.Sprintf("%s comes %d times", name, count))
		}
	}
	return faults
}

func without(names []string, gone ...string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(gone, name) })
}

// TestAListIsReadWholeByItsNextPages reads a list of its own in each of its orders, forwards and
// backwards, one and three rows to a page, by each page's next as it stands, while rows join, leave and
// change behind and before the reader's place. Each row that is there from the first page to the last
// comes exactly once. In an order whose values can change, that holds for a row whose value did not.
func TestAListIsReadWholeByItsNextPages(t *testing.T) {
	list := newThings(t)
	for _, order := range thingOrders {
		for _, sort := range []string{order.Name, "-" + order.Name} {
			for _, limit := range []int{1, 3} {
				address := fmt.Sprintf("/api/v2/things?sort=%s&limit=%d", sort, limit)
				list.seed()
				whole, _ := list.walk(fmt.Sprintf("/api/v2/things?sort=%s&limit=100", sort), func() {})
				if len(whole) != 8 {
					t.Fatalf("%s: the fixture lists %v, want 8 rows", sort, whole)
				}
				read, unread := whole[0], whole[7]
				for _, step := range []struct {
					name    string
					between func()
					stayed  []string
				}{
					{"nothing changes", func() {}, whole},
					{"rows join at both ends", func() {
						list.exec(`insert into things values ('a', $1, $2), ('z', $2, $1)`, minute(0), minute(59))
					}, whole},
					{"a row that was read leaves", func() { list.exec(`delete from things where name = $1`, read) }, without(whole, read)},
					{"a row that was not read leaves", func() { list.exec(`delete from things where name = $1`, unread) }, without(whole, unread)},
					{"the last row that was read leaves", func() { list.exec(`delete from things where name = $1`, whole[2*limit-1]) }, without(whole, whole[2*limit-1])},
					{"the value of a row that was read and of one that was not changes", func() {
						list.exec(`update things set seen = case when seen is null or seen < $2 then $3::timestamptz else $1::timestamptz end where name = any($4)`,
							minute(0), minute(30), minute(59), []string{read, unread})
					}, map[bool][]string{true: whole, false: without(whole, read, unread)}[order.Fixed]},
				} {
					list.seed()
					names, sizes := list.walk(address, step.between)
					for _, fault := range pageFaults(names, step.stayed) {
						t.Errorf("sort=%s, limit=%d, %s: %s in %v", sort, limit, step.name, fault, names)
					}
					if step.name == "nothing changes" && (!slices.Equal(names, whole) || slices.Max(sizes) > limit) {
						t.Errorf("sort=%s, limit=%d: the pages of %v rows hold %v, want %v", sort, limit, sizes, names, whole)
					}
				}
			}
		}
	}
}

// TestAShortPageIsNotTheLastOne reads a list whose handler leaves rows out after the cut: one in the
// middle of a page, every row of a page in the middle, and the last row.
func TestAShortPageIsNotTheLastOne(t *testing.T) {
	list := newThings(t)
	const address = "/api/v2/things?sort=name&limit=2"
	for _, hidden := range [][]string{{"e"}, {"f", "g"}, {"d", "e", "f", "g"}, {"k"}, {"e", "h", "i", "k"}} {
		list.seed(hidden...)
		want := without(strings.Split("defghijk", ""), hidden...)
		names, sizes := list.walk(address, func() {})
		if !slices.Equal(names, want) || len(sizes) != 4 {
			t.Errorf("without %v the pages of %v rows hold %v, want %v on four pages", hidden, sizes, names, want)
		}
	}
}

// TestTheWalkFindsAListThatLosesOrRepeatsARow is the control of the two tests above: a next page that
// is counted by offset, a place that leaves the unique column out, and rows left out before the cut.
func TestTheWalkFindsAListThatLosesOrRepeatsARow(t *testing.T) {
	list := newThings(t)
	list.seed()
	all := strings.Split("defghijk", "")

	byOffset := []string{}
	for offset := 0; offset < 8; offset += 2 {
		if offset == 4 {
			list.exec(`delete from things where name = 'd'`)
		}
		var page thingPage
		list.get(fmt.Sprintf("/api/v2/things?sort=name&limit=2&offset=%d", offset), &page)
		for _, item := range page.Items {
			byOffset = append(byOffset, item.Name)
		}
	}
	if faults := pageFaults(byOffset, without(all, "d")); len(faults) == 0 {
		t.Errorf("no fault is found in a list that is paged by offset while a row leaves: %v", byOffset)
	}

	list.seed()
	servePlain(list, keyset.Order{Name: "shared", Fixed: true, Columns: []keyset.Column{{SQL: "made", Type: keyset.Time}}})
	names, _ := list.walk("/api/v2/things?limit=1", func() {})
	if faults := pageFaults(names, all); len(faults) == 0 {
		t.Errorf("no fault is found in an order in which two rows share a place: %v", names)
	}

	servePlain(list, thingOrders[0])
	list.wrong = true
	list.seed("f")
	names, _ = list.walk("/api/v2/things?limit=2", func() {})
	if faults := pageFaults(names, without(all, "f")); len(faults) == 0 {
		t.Errorf("no fault is found in a list that leaves rows out before the cut: %v", names)
	}
}

// TestAPageTokenFitsItsListAlone holds the refusals of a token, and that the page behind one that offset
// named is found by its place alone.
func TestAPageTokenFitsItsListAlone(t *testing.T) {
	list := newThings(t)
	list.seed()
	next := func(address string) string {
		t.Helper()
		var page thingPage
		if list.get(address, &page); page.Next == nil {
			t.Fatalf("GET %s names no next page", address)
		}
		return *page.Next
	}
	first := next("/api/v2/things?colour=red&sort=name&limit=2")
	for address, want := range map[string]string{
		first + "&offset=0":                                 "PAGE_TOKEN_OFFSET",
		strings.Replace(first, "red", "blue", 1):            "PAGE_TOKEN_FILTERS",
		strings.Replace(first, "sort=name", "sort=made", 1): "PAGE_TOKEN_FILTERS",
		strings.Replace(first, "/things", "/stuff", 1):      "PAGE_TOKEN_INVALID",
		"/api/v2/things?sort=name&limit=2&page_token=bad":   "PAGE_TOKEN_INVALID",
		"/api/v2/things?sort=name&limit=2&page_token=":      "PAGE_TOKEN_INVALID",
	} {
		var refusal struct{ Code string }
		if status := list.get(address, &refusal); status != http.StatusBadRequest || refusal.Code != want {
			t.Errorf("GET %s answers %d %+v, want %s", address, status, refusal, want)
		}
	}
	for address, want := range map[string]string{
		"/api/v2/things?sort=name&limit=2&offset=1": "efghijk",
		"/api/v2/things?sort=name&limit=5":          "defghijk",
	} {
		if names, _ := list.walk(address, func() {}); strings.Join(names, "") != want {
			t.Errorf("GET %s and its next pages hold %v, want %s", address, names, want)
		}
		if behind, err := url.Parse(next(address)); err != nil || behind.Query().Has("offset") {
			t.Errorf("GET %s names %v as its next page (%v), want no offset in it", address, behind, err)
		}
	}
	larger := strings.Replace(first, "limit=2", "limit=6", 1)
	if names, sizes := list.walk(larger, func() {}); strings.Join(names, "") != "fghijk" || len(sizes) != 1 {
		t.Errorf("GET %s holds %v on %d pages, want the six rows behind the place: limit may change from page to page", larger, names, len(sizes))
	}
	var none thingPage
	if status := list.get("/api/v2/things?sort=name&limit=0", &none); status != http.StatusOK || len(none.Items) != 0 || none.Next != nil {
		t.Errorf("limit=0 answers %d %+v, want no row and no next page", status, none)
	}
}

// TestAPageWithAMemberOfEachRowIsSmaller reads a list of 45 rows with and without a member that each row
// then holds. The bound holds where the request names no limit too, and on each next page.
func TestAPageWithAMemberOfEachRowIsSmaller(t *testing.T) {
	list := newThings(t)
	list.exec(`insert into things select 'n' || lpad(i::text, 2, '0'), $1::timestamptz from generate_series(1, 45) i`, minute(1))
	for query, want := range map[string][]int{
		"":                                 {45},
		"?limit=21":                        {21, 21, 3},
		"?include=text":                    {20, 20, 5},
		"?include=text,colour":             {20, 20, 5},
		"?include=text&limit=20":           {20, 20, 5},
		"?include=text&limit=19&sort=name": {19, 19, 7},
		"?include=text&limit=0":            {0},
	} {
		if _, sizes := list.walk("/api/v2/things"+query, func() {}); !slices.Equal(sizes, want) {
			t.Errorf("the pages of things%s hold %v rows, want %v", query, sizes, want)
		}
	}
	for query, want := range map[string]string{
		"include=text&limit=21":        "limit must be one integer from 0 to 20 (default 20) with include=text, which renders each listed row",
		"include=text,colour&limit=50": "limit must be one integer from 0 to 20 (default 20) with include=text and include=colour, which render each listed row",
	} {
		var refusal struct{ Code, Error string }
		if status := list.get("/api/v2/things?"+query, &refusal); status != http.StatusBadRequest || refusal.Code != "INVALID_LIMIT" || refusal.Error != want {
			t.Errorf("?%s answers %d %+v, want INVALID_LIMIT: %s", query, status, refusal, want)
		}
	}
}

// TestAListSaysItsEnvelope holds the members of a list's answer, by what its document states and by what
// it sends.
func TestAListSaysItsEnvelope(t *testing.T) {
	registry := routing.NewRegistry(nil)
	schema := registry.Schema(reflect.TypeFor[thingPage](), false, "")
	routing.FinishSchemas(registry, 2, routing.SchemaSets{})
	slices.Sort(schema.Required)
	if want := []string{"items", "next", "total"}; !slices.Equal(schema.Required, want) || len(schema.Properties) != len(want) {
		t.Errorf("a list requires %v of %d members, want %v alone", schema.Required, len(schema.Properties), want)
	}
	if next := schema.Properties["next"]; next == nil || !next.Nullable || next.Type != huma.TypeString {
		t.Errorf("the document states next as %+v, want a text or null", next)
	}
	if got := routing.SchemaName(reflect.TypeFor[thingPage]()); got != "ListOfThing" {
		t.Errorf("the document names a list of things %q", got)
	}
	sent, err := json.Marshal(thingPage{Items: []thing{}})
	if want := `{"items":[],"total":0,"next":null}`; err != nil || string(sent) != want {
		t.Errorf("an empty list is sent as %s (%v), want %s", sent, err, want)
	}
}

// TestAListOfOneOrderTakesNoSort reads a list whose query is limit and page_token alone. It pages in
// its one order, and offset is then a key that it does not declare.
func TestAListOfOneOrderTakesNoSort(t *testing.T) {
	list := newThings(t)
	list.seed("g")
	servePlain(list, thingOrders[0])
	if names, sizes := list.walk("/api/v2/things?limit=3", func() {}); strings.Join(names, "") != "defhijk" || len(sizes) != 3 {
		t.Errorf("the pages of %v rows hold %v, want the seven rows on three pages", sizes, names)
	}
	for _, query := range []string{"offset=0", "sort=name", "colour=red", "limit=201"} {
		w := httptest.NewRecorder()
		list.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v2/things?"+query, nil))
		if w.Code < 400 || w.Code > 499 {
			t.Errorf("?%s answers %d, want a refusal", query, w.Code)
		}
	}
}

// TestAnInputHoldsAPageBesideAResolverOfItsOwn has both parts of one input answer: the one that refuses a
// colour, and the Chain, whose address the page is opened from.
func TestAnInputHoldsAPageBesideAResolverOfItsOwn(t *testing.T) {
	list := newThings(t)
	list.seed()
	if names, _ := list.walk("/api/v2/things?colour=red&limit=3", func() {}); strings.Join(names, "") != "defghijk" {
		t.Errorf("the pages hold %v, want all rows", names)
	}
	w := httptest.NewRecorder()
	list.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v2/things?colour=none", nil))
	if w.Code < 400 || w.Code > 499 {
		t.Errorf("?colour=none answers %d, want the refusal of the input's own resolver", w.Code)
	}
}

// TestAListDeclaresThePageTokensRefusals holds what each kind of list says that it refuses of its page.
func TestAListDeclaresThePageTokensRefusals(t *testing.T) {
	token := []string{"PAGE_TOKEN_INVALID", "PAGE_TOKEN_FILTERS"}
	for name, test := range map[string]struct {
		paging resource.Paging
		want   []string
	}{
		"by offset alone": {resource.Paging{}, []string{"INVALID_OFFSET"}},
		"by token alone":  {resource.Paging{Orders: thingOrders}, token},
		"by both":         {resource.Paging{Orders: thingOrders, Offset: true}, slices.Concat([]string{"INVALID_OFFSET"}, token, []string{"PAGE_TOKEN_OFFSET"})},
	} {
		policy := resource.List[plainInput, thingPage](routing.NewSet("things", routing.Policy{}), resource.Kind[thing]{Path: "/things", Pages: test.paging}, "The things.").Policy
		var codes []string
		for _, refusal := range policy.Refusals {
			codes = append(codes, refusal.Code.Name())
		}
		if want := slices.Concat([]string{"QUERY_KEY_UNKNOWN", "INVALID_LIMIT"}, test.want); !slices.Equal(codes, want) {
			t.Errorf("a list %s declares %v, want %v", name, codes, want)
		}
		if len(policy.Orders) != len(test.paging.Orders) {
			t.Errorf("a list %s declares %d orders, want %d", name, len(policy.Orders), len(test.paging.Orders))
		}
	}
}
