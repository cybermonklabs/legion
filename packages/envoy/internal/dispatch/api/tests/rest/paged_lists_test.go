//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

type pagedList struct {
	target   string
	id       string
	send     func(target string) *httptest.ResponseRecorder
	sendAll  func(target string) *httptest.ResponseRecorder
	hidden   string
	noHidden string
	seed     func()
	join     func(first bool)
	leave    func(id string)
	change   map[string]func(id string, first bool)
}

var pagedLists = map[string]func(t *testing.T) pagedList{
	"/api/v2/issues": func(t *testing.T) pagedList {
		list := pagedIssues(t)
		list.target, list.hidden = "/api/v2/issues?label=paged", "VAULT-1"
		return list
	},
	"/api/v2/projects/{key}/issues": func(t *testing.T) pagedList {
		list := pagedIssues(t)
		list.target = "/api/v2/projects/PAGE/issues?label=paged"
		list.noHidden = "a reader sees every issue of one project or none"
		return list
	},
	"/api/v2/tokens": pagedTokens,
}

var listsWithoutAFixedOrder = map[string]string{
	"/api/v2/agents/{session_id}/answers": "until comments and their deliveries are one table",
	"/api/v2/search-results":              "each page is ranked again",
}

var listsWithACursorOfTheirOwn = []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"}

var listsWhoseDefaultOrderMoves = []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"}

var listsPagedByOffsetAlone = []string{
	"/api/v2",
	"/api/v2/agents",
	"/api/v2/agents/pods",
	"/api/v2/agents/states",
	"/api/v2/agents/{session_id}/answers",
	"/api/v2/agents/{session_id}/artifacts",
	"/api/v2/agents/{session_id}/messages",
	"/api/v2/agents/{session_id}/unsubscribe-requests",
	"/api/v2/artifacts/{id}/asks",
	"/api/v2/artifacts/{id}/comments",
	"/api/v2/artifacts/{id}/events",
	"/api/v2/artifacts/{id}/references",
	"/api/v2/artifacts/{id}/reviews",
	"/api/v2/artifacts/{id}/subscribers",
	"/api/v2/artifacts/{id}/versions",
	"/api/v2/asks",
	"/api/v2/block-links",
	"/api/v2/broadcasts",
	"/api/v2/ci-reconcile-passes",
	"/api/v2/comments/{id}/corrections",
	"/api/v2/covered-repositories",
	"/api/v2/credential-grants",
	"/api/v2/credential-requests",
	"/api/v2/dashboard-builds",
	"/api/v2/definitions",
	"/api/v2/deploys",
	"/api/v2/events",
	"/api/v2/going-actions",
	"/api/v2/issues/{key}/artifacts",
	"/api/v2/issues/{key}/ask-threads",
	"/api/v2/issues/{key}/asks",
	"/api/v2/issues/{key}/checks",
	"/api/v2/issues/{key}/collaborators",
	"/api/v2/issues/{key}/comment-threads",
	"/api/v2/issues/{key}/comments",
	"/api/v2/issues/{key}/constraints",
	"/api/v2/issues/{key}/decisions",
	"/api/v2/issues/{key}/events",
	"/api/v2/issues/{key}/handoffs",
	"/api/v2/issues/{key}/message-threads",
	"/api/v2/issues/{key}/messages",
	"/api/v2/issues/{key}/nodes",
	"/api/v2/issues/{key}/pull-requests",
	"/api/v2/issues/{key}/references",
	"/api/v2/issues/{key}/step-tasks",
	"/api/v2/issues/{key}/steps",
	"/api/v2/issues/{key}/subscribers",
	"/api/v2/known-sessions",
	"/api/v2/lens-kinds",
	"/api/v2/machine-logins",
	"/api/v2/me/agent-tokens",
	"/api/v2/me/answers",
	"/api/v2/me/definitions",
	"/api/v2/me/marks",
	"/api/v2/me/reviews",
	"/api/v2/me/signins",
	"/api/v2/me/threads",
	"/api/v2/members",
	"/api/v2/messages/{id}/corrections",
	"/api/v2/nodes",
	"/api/v2/priorities",
	"/api/v2/priorities/{id}/acts",
	"/api/v2/projects",
	"/api/v2/projects/{key}/architecture-sources",
	"/api/v2/projects/{key}/artifacts",
	"/api/v2/projects/{key}/near-copy-checks",
	"/api/v2/projects/{key}/plans",
	"/api/v2/projects/{key}/spec-check-results",
	"/api/v2/projects/{key}/spec-check-run-reads",
	"/api/v2/projects/{key}/spec-sources",
	"/api/v2/reference-reads",
	"/api/v2/reference-rows",
	"/api/v2/reference-targets",
	"/api/v2/references",
	"/api/v2/search-records",
	"/api/v2/search-results",
	"/api/v2/server-processes",
	"/api/v2/users",
	"/api/v2/words",
}

type declaredList struct {
	address string
	route   core.ApiRouteForTest
	sorts   bool
}

func declaredLists(t *testing.T) map[string]declaredList {
	t.Helper()
	return listsOf(t, requestkit.ServedAtForTest(core.ApiV2ForTest, apptest.Table(false)))
}

func listsOf(t *testing.T, served []core.ApiRouteForTest) map[string]declaredList {
	t.Helper()
	lists := map[string]declaredList{}
	add := func(name, address string, route core.ApiRouteForTest) {
		if route.Query == nil || !route.Decoded() {
			return
		}
		query, err := route.QuerySchema()
		if err != nil {
			t.Fatalf("GET %s: %v", name, err)
		}
		if _, pages := query.Field("limit"); pages {
			_, sorts := query.Field("sort")
			lists[name] = declaredList{address: address, route: route, sorts: sorts}
		}
	}
	for _, route := range served {
		if route.Method != http.MethodGet {
			continue
		}
		if !route.HasCases() {
			add(route.Pattern, route.Pattern, route)
			continue
		}
		for _, entry := range route.Entries {
			add(route.Pattern+" "+entry.Name, route.Pattern, entry.Route)
		}
	}
	return lists
}

func (list declaredList) sortsIn(order keyset.Order) []string {
	if !list.sorts {
		return []string{""}
	}
	return []string{order.Name, "-" + order.Name}
}

func namesOfNoList(named []string, lists map[string]declaredList, ended map[string]string) []string {
	held := map[string]bool{}
	for name, list := range lists {
		held[name], held[list.address] = true, true
	}
	return slices.DeleteFunc(slices.Clone(named), func(name string) bool {
		_, over := ended[http.MethodGet+" "+name]
		return held[name] || over
	})
}

func declaredListFaults(t *testing.T, lists map[string]declaredList, offsetAlone []string, fixtures map[string]func(t *testing.T) pagedList) []string {
	t.Helper()
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(lists)) {
		list := lists[name]
		listed := slices.Contains(offsetAlone, name) || slices.Contains(offsetAlone, list.address)
		_, fixture := fixtures[name]
		switch ordered := len(list.route.Orders) > 0; {
		case !ordered && !listed && list.route.OwnPage == nil:
			faults = append(faults, fmt.Sprintf("GET %s takes a limit and declares no order to page it in: give its row Orders, and add its fixture to pagedLists", name))
		case ordered && listed:
			faults = append(faults, fmt.Sprintf("GET %s declares its orders: remove it from listsPagedByOffsetAlone", name))
		case len(list.route.Orders) > 1 && !list.sorts:
			faults = append(faults, fmt.Sprintf("GET %s declares %d orders and no sort that chooses one", name, len(list.route.Orders)))
		case ordered && !fixture:
			faults = append(faults, fmt.Sprintf("GET %s declares its orders and has no fixture in pagedLists", name))
		}
	}
	return faults
}

// TestEachCaseOfAnAddressIsAListOfItsOwn is the control of listsOf on an address with two cases, of
// which one declares its orders: each case is named, and is asked for its orders and its fixture by itself.
func TestEachCaseOfAnAddressIsAListOfItsOwn(t *testing.T) {
	t.Parallel()
	made := func(pattern string) core.RouteRowForTest {
		row := testserver.MadeUpRow()
		row.Pattern, row.Versions, row.Query = pattern, core.OnlyV2ForAPI, struct{ core.PageQueryForTest }{}
		return row
	}
	paged := made("/projects/{key}/made-up-list")
	paged.Query = struct {
		core.PageQueryForTest
		PageToken *string        `query:"page_token"`
		Sort      core.QuerySort `query:"sort" enum:"moved,made" default:"made"`
	}{}
	paged.Orders = []keyset.Order{
		{Name: "moved", Columns: []keyset.Column{{SQL: "made.moved_at", Type: keyset.Time}, {SQL: "made.id", Type: keyset.Text}}},
		{Name: "made", Fixed: true, Columns: []keyset.Column{{SQL: "made.id", Type: keyset.Text}}},
	}
	row := made("/made-up-things")
	row.Handler, row.By = nil, core.CaseChoice{Sent: []string{"project"}, None: "all"}
	row.Cases = core.Cases{"all": {Entry: made("/made-up-list")}, "project": {Entry: paged, Path: map[string]string{"key": "project"}}}
	lists := listsOf(t, requestkit.MountRowForTest(row))
	const address, all, project = "/api/v2/made-up-things", "/api/v2/made-up-things all", "/api/v2/made-up-things project"
	if got, want := slices.Sorted(maps.Keys(lists)), []string{all, project}; !slices.Equal(got, want) {
		t.Fatalf("the lists of an address with two cases are %q, want %q", got, want)
	}
	if !defaultOrderIsFixed(t, lists[project]) {
		t.Errorf("the order of %s without a sort is not the one that its entry names", project)
	}
	fixtures := map[string]func(t *testing.T) pagedList{project: nil}
	for _, control := range []struct {
		name        string
		offsetAlone []string
		fixtures    map[string]func(t *testing.T) pagedList
		want        []string
	}{
		{"with a fixture for the case that is paged, and the other named", []string{all}, fixtures, nil},
		{"with the case that is paged without a fixture", []string{all}, nil, []string{"GET " + project + " declares its orders and has no fixture in pagedLists"}},
		{"with the other case unnamed", nil, fixtures, []string{"GET " + all + " takes a limit and declares no order to page it in: give its row Orders, and add its fixture to pagedLists"}},
		{"with the address named for both", []string{address}, fixtures, []string{"GET " + project + " declares its orders: remove it from listsPagedByOffsetAlone"}},
	} {
		if got := declaredListFaults(t, lists, control.offsetAlone, control.fixtures); !slices.Equal(got, control.want) {
			t.Errorf("%s the faults are %q, want %q", control.name, got, control.want)
		}
	}
	if got := namesOfNoList([]string{address, all, address + " issue"}, lists, nil); !slices.Equal(got, []string{address + " issue"}) {
		t.Errorf("the names of no list are %q, want the case that the address has not", got)
	}
}

func TestANameMayOutliveItsListOnlyWhereTheRouteEnded(t *testing.T) {
	t.Parallel()
	named := []string{"/api/v2/paints", "/api/v2/brushes", "/api/v2/brushs", "/api/v2/frames"}
	lists := map[string]declaredList{"/api/v2/paints": {address: "/api/v2/paints"}}
	ended := map[string]string{"GET /api/v2/brushes": routes.NoSuccessor, "POST /api/v2/frames": routes.NoSuccessor}
	if got, want := namesOfNoList(named, lists, ended), []string{"/api/v2/brushs", "/api/v2/frames"}; !slices.Equal(got, want) {
		t.Errorf("the names of no list are %q, want %q: a name passes where it is a list or its GET ended", got, want)
	}
	if got, want := namesOfNoList(named, lists, nil), named[1:]; !slices.Equal(got, want) {
		t.Errorf("without the ended routes the names of no list are %q, want %q", got, want)
	}
}

func defaultOrderIsFixed(t *testing.T, list declaredList) bool {
	t.Helper()
	route := list.route
	if !list.sorts {
		return route.Orders[0].Fixed
	}
	query, err := core.CompileV2Query(route.Query)
	if err != nil {
		t.Fatal(err)
	}
	sort, _ := query.Field("sort")
	request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, "/api/v2/list", nil), route)
	if err != nil {
		t.Fatalf("GET %s without a query: %v", route.Pattern, err)
	}
	decoded, _ := core.DecodedV2(request)
	order, named := routing.OrderNamed(route.Orders, reflect.ValueOf(decoded.Query).FieldByIndex(sort.Index).Interface().(core.QuerySort))
	return named && order.Fixed
}

// TestEachDeclaredListIsReadWholeByItsNextPages holds each list of /api/v2, which is each GET whose
// decoded query declares limit, and each case of an address with cases, named by the address and the
// case, since each case has orders of its own. A list that declares its orders is read in each of them, forwards and
// backwards, one row to a page, by each page's next as it stands, while its rows join, leave and
// change between two pages (pageFaults). A list whose query declares no sort has one order, and is read in
// that alone: the start of the list, where a fixture's join puts a first row, is then the start as it is read.
// A list offers an order that no change moves, and is read in such an order where the query names none.
//
// A list that is paged by offset alone stands in listsPagedByOffsetAlone, which only gets shorter: a
// list that is not on it declares its orders and has a fixture here. A list on it that is deleted may
// stay there, where routes/v2/ended says that its route ended.
func TestEachDeclaredListIsReadWholeByItsNextPages(t *testing.T) {
	t.Parallel()
	lists := declaredLists(t)
	for name, named := range map[string][]string{
		"listsPagedByOffsetAlone": listsPagedByOffsetAlone, "listsWithoutAFixedOrder": slices.Collect(maps.Keys(listsWithoutAFixedOrder)),
		"listsWithACursorOfTheirOwn": listsWithACursorOfTheirOwn, "listsWhoseDefaultOrderMoves": listsWhoseDefaultOrderMoves,
		"pagedLists": slices.Collect(maps.Keys(pagedLists)),
	} {
		ended := map[string]string{}
		if name == "listsPagedByOffsetAlone" {
			ended = routes.EndedV2Routes
		}
		for _, pattern := range namesOfNoList(named, lists, ended) {
			t.Errorf("%s names GET %s, which is no list of /api/v2: remove it", name, pattern)
		}
	}
	for _, fault := range declaredListFaults(t, lists, listsPagedByOffsetAlone, pagedLists) {
		t.Error(fault)
	}
	for _, name := range slices.Sorted(maps.Keys(lists)) {
		declared := lists[name]
		route := declared.route
		open, fixture := pagedLists[name]
		if own := slices.Contains(listsWithACursorOfTheirOwn, name); own != (route.OwnPage != nil) {
			t.Errorf("GET %s reads a page of its own: %t, and listsWithACursorOfTheirOwn names it: %t", name, route.OwnPage != nil, own)
		}
		if len(route.Orders) == 0 || !fixture {
			continue
		}
		fixed := 0
		for _, order := range route.Orders {
			if order.Fixed {
				fixed++
			}
		}
		if reason := listsWithoutAFixedOrder[name]; (reason != "") != (fixed == 0) {
			t.Errorf("GET %s declares %d fixed orders, and the reason listsWithoutAFixedOrder gives for none is %q", name, fixed, reason)
		}
		if moves := slices.Contains(listsWhoseDefaultOrderMoves, name); moves == defaultOrderIsFixed(t, declared) {
			t.Errorf("GET %s: the order of a query that names none is fixed: %t, and listsWhoseDefaultOrderMoves names it: %t", name, !moves, moves)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list := open(t)
			for _, order := range route.Orders {
				for _, sort := range declared.sortsIn(order) {
					for _, fault := range pageFaults(list, sort, order.Fixed) {
						t.Errorf("GET %s, sort=%s: %s", name, sort, fault)
					}
				}
			}
		})
	}
}

// TestThePageCheckFindsAListThatRepeatsOrLosesARow is the control of
// TestEachDeclaredListIsReadWholeByItsNextPages: its check fails a list whose next page is counted by
// offset, an order that changes and is called fixed, and an order that nothing changes and is called moving.
func TestThePageCheckFindsAListThatRepeatsOrLosesARow(t *testing.T) {
	t.Parallel()
	if faults := pageFaults(madeUpList(t, madeUp{}), "place", true); len(faults) == 0 {
		t.Error("the check finds no fault in a list whose next page is counted by offset")
	}
	issues := pagedLists["/api/v2/issues"](t)
	if faults := pageFaults(issues, "rank", true); len(faults) == 0 {
		t.Error("the check finds no fault in the order by rank where it is called fixed")
	}
	if faults := pageFaults(issues, "created", false); len(faults) == 0 {
		t.Error("the check finds no fault in the order by creation time where it is called moving")
	}
}

// TestAListIsReadByTheSortThatItsQueryDeclares is the control of TestEachDeclaredListIsReadWholeByItsNextPages on
// sort: a list that takes none passes where its query declares none, and fails where its query declares one,
// whether it refuses the sort or reads past it.
func TestAListIsReadByTheSortThatItsQueryDeclares(t *testing.T) {
	t.Parallel()
	place := keyset.Order{Name: "place", Fixed: true, Columns: []keyset.Column{{SQL: "made.id", Type: keyset.Text}}}
	faultsOf := func(list declaredList, kind madeUp) []string {
		var faults []string
		for _, sort := range list.sortsIn(place) {
			faults = append(faults, pageFaults(madeUpList(t, kind), sort, place.Fixed)...)
		}
		return faults
	}
	for name, kind := range map[string]madeUp{"refuses": {byPlace: true, refusesSort: true}, "ignores": {byPlace: true}} {
		if faults := faultsOf(declaredList{}, kind); len(faults) != 0 {
			t.Errorf("a list that %s sort and declares none has the faults %q", name, faults)
		}
		if faults := faultsOf(declaredList{sorts: true}, kind); len(faults) == 0 {
			t.Errorf("the check finds no fault in a list that %s the sort that it declares", name)
		}
	}
	two := declaredList{address: "/api/v2/made-up-list"}
	two.route.Orders = []keyset.Order{place, {Name: "moved", Columns: place.Columns}}
	fixtures := map[string]func(t *testing.T) pagedList{two.address: nil}
	for sorts, want := range map[bool][]string{true: nil, false: {"GET /api/v2/made-up-list declares 2 orders and no sort that chooses one"}} {
		two.sorts = sorts
		if got := declaredListFaults(t, map[string]declaredList{two.address: two}, nil, fixtures); !slices.Equal(got, want) {
			t.Errorf("a list of two orders, with sort declared: %t, has the faults %q, want %q", sorts, got, want)
		}
	}
}

// TestAListWithAPageOfItsOwnMayDeclareNoOrder is the control of declaredListFaults on a list whose pages
// another server makes.
func TestAListWithAPageOfItsOwnMayDeclareNoOrder(t *testing.T) {
	t.Parallel()
	const name = "/api/v2/made-up-list"
	list := declaredList{address: name}
	if faults := declaredListFaults(t, map[string]declaredList{name: list}, nil, nil); len(faults) != 1 {
		t.Errorf("a list with no order and no page of its own has the faults %q, want one", faults)
	}
	list.route.OwnPage = func(url.Values) bool { return true }
	if faults := declaredListFaults(t, map[string]declaredList{name: list}, nil, nil); len(faults) != 0 {
		t.Errorf("a list with a page of its own has the faults %q", faults)
	}
}

const readBeforeTheChange = 3

func pageFaults(list pagedList, sort string, fixed bool) []string {
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	descending := sort != "" && sort[0] == '-'

	list.seed()
	whole, total, err := list.page(list.send, sort, 100)
	if err != nil {
		return []string{err.Error()}
	}
	if len(whole) < readBeforeTheChange+2 {
		return []string{fmt.Sprintf("the fixture lists %v, too few rows to change one behind the reader's place", whole)}
	}
	if total != nil && *total != len(whole) {
		fault("total is %d, and the reader sees %d rows: %v", *total, len(whole), whole)
	}
	if list.hidden == "" && list.noHidden == "" {
		fault("the fixture holds no row that the reader may not see, and does not say why")
	}
	if list.hidden != "" {
		every, _, err := list.page(list.sendAll, sort, 100)
		if err != nil {
			return []string{err.Error()}
		}
		at := slices.Index(every, list.hidden)
		if at <= 0 || at == len(every)-1 || !slices.Equal(slices.Delete(slices.Clone(every), at, at+1), whole) {
			fault("the reader sees %v, and one who sees %s too %v, want the same rows with it between two of them", whole, list.hidden, every)
		}
	}

	walks := func(name string, disturb func(), want func(read []string) []string, wanted []string) []string {
		list.seed()
		read, err := list.follow(sort, disturb)
		if err != nil {
			fault("%s: %v", name, err)
			return nil
		}
		if got := want(read); !slices.Equal(got, wanted) {
			fault("%s: the pages hold %v, want %v", name, got, wanted)
		}
		return read
	}
	all := func(read []string) []string { return read }
	without := func(rows ...string) func([]string) []string {
		return func(read []string) []string {
			return slices.DeleteFunc(slices.Clone(read), func(id string) bool { return slices.Contains(rows, id) })
		}
	}
	read, unread := whole[1], whole[readBeforeTheChange+1]
	walks("nothing changes", func() {}, all, whole)
	walks("a row joins before the reader's place", func() { list.join(!descending) }, all, whole)
	walks("a row that was read leaves", func() { list.leave(read) }, all, whole)
	walks("a row that was not read leaves", func() { list.leave(unread) }, all, without(unread)(whole))
	moves := false
	for _, value := range slices.Sorted(maps.Keys(list.change)) {
		change := func() {
			list.change[value](unread, !descending)
			list.change[value](read, descending)
		}
		name := "the " + value + " of a row that was not read, and of one that was, changes"
		if fixed {
			walks(name, change, all, whole)
			continue
		}
		held := without(read, unread)
		moves = !slices.Equal(walks(name, change, held, held(whole)), whole) || moves
	}
	if !fixed && !moves {
		fault("no change of %v moves a row, so the order is fixed", slices.Sorted(maps.Keys(list.change)))
	}
	return faults
}

type pagedAnswer struct {
	Items []map[string]json.RawMessage `json:"items"`
	Total *int                         `json:"total"`
	Next  *string                      `json:"next"`
}

func (list pagedList) read(send func(string) *httptest.ResponseRecorder, target string) ([]string, pagedAnswer, error) {
	response := send(target)
	var answer pagedAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK {
		return nil, answer, fmt.Errorf("GET %s: status %d, %v: %s", target, response.Code, err, response.Body.String())
	}
	ids := make([]string, len(answer.Items))
	for index, item := range answer.Items {
		if err := json.Unmarshal(item[list.id], &ids[index]); err != nil {
			return nil, answer, fmt.Errorf("GET %s: the %s of item %d: %w", target, list.id, index, err)
		}
	}
	return ids, answer, nil
}

func (list pagedList) first(sort string, limit int) string {
	query := url.Values{"limit": {strconv.Itoa(limit)}}
	if sort != "" {
		query.Set("sort", sort)
	}
	return apitest.WithQuery(list.target, query.Encode())
}

func (list pagedList) page(send func(string) *httptest.ResponseRecorder, sort string, limit int) ([]string, *int, error) {
	ids, answer, err := list.read(send, list.first(sort, limit))
	if err == nil && answer.Next != nil {
		err = fmt.Errorf("the fixture's list is longer than %d rows", limit)
	}
	return ids, answer.Total, err
}

func (list pagedList) follow(sort string, disturb func()) ([]string, error) {
	var read []string
	target := list.first(sort, 1)
	for pages := 1; pages <= 50; pages++ {
		ids, answer, err := list.read(list.send, target)
		if err != nil {
			return read, err
		}
		read = append(read, ids...)
		if pages == readBeforeTheChange {
			disturb()
		}
		if answer.Next == nil {
			return read, nil
		}
		if len(ids) != 1 {
			return read, fmt.Errorf("GET %s: a page of %d rows at limit 1 names a next page", target, len(ids))
		}
		target = *answer.Next
	}
	return read, fmt.Errorf("the list names a next page after 50 pages: %v", read)
}

func pagedIssues(t *testing.T) pagedList {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, nil)
	for _, project := range []string{"PAGE", "OPEN", "VAULT"} {
		apitest.SeedExec(t, database, "project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	put := func(project string, number, status int, rank string, minute, closed int) {
		t.Helper()
		key := fmt.Sprintf("%s-%d", project, number)
		var closedAt *time.Time
		if closed > 0 {
			closedAt = new(start.Add(time.Duration(closed) * time.Minute))
		}
		apitest.SeedExec(t, database, "issue "+key, `
			insert into issues (key, project_key, number, title, status, rank, created_at, closed_at, labels, created_by)
			values ($1, $2, $3, $1, $4, $5, $6, $7, '{paged}', '{"kind":"user","id":"alice"}'::jsonb)
			on conflict (key) do update set status = excluded.status, rank = excluded.rank, closed_at = excluded.closed_at, labels = excluded.labels`,
			key, project, number, model.IssueStatuses[status], rank, start.Add(time.Duration(minute)*time.Minute), closedAt)
	}
	leave := func(key string) {
		t.Helper()
		apitest.SeedExec(t, database, key+" leaves", `update issues set labels = '{}' where key = $1`, key)
	}
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}
	const first, last = 90, 91
	return pagedList{
		id: "key", send: as("bob"), sendAll: as("alice"), leave: leave,
		seed: func() {
			put("PAGE", 1, 1, "b", 1, 20)
			put("PAGE", 2, 2, "c", 2, 30)
			put("PAGE", 10, 2, "c", 2, 30)
			put("VAULT", 1, 2, "c", 2, 30)
			put("PAGE", 3, 2, "c", 3, 40)
			put("PAGE", 4, 2, "d", 4, 0)
			put("PAGE", 5, 3, "e", 5, 0)
			for _, number := range []int{first, last} {
				leave(fmt.Sprintf("PAGE-%d", number))
			}
		},
		join: func(atStart bool) {
			if atStart {
				put("PAGE", first, 0, "a", 0, 10)
			} else {
				put("PAGE", last, 4, "z", 9, 50)
			}
		},
		change: map[string]func(string, bool){
			"rank": func(key string, toStart bool) {
				rank := "z"
				if toStart {
					rank = "a"
				}
				apitest.SeedExec(t, database, "the rank of "+key, `update issues set rank = $2 where key = $1`, key, rank)
			},
			"status": func(key string, toStart bool) {
				status := model.IssueStatuses[4]
				if toStart {
					status = model.IssueStatuses[0]
				}
				apitest.SeedExec(t, database, "the status of "+key, `update issues set status = $2 where key = $1`, key, status)
			},
			"close": func(key string, toStart bool) {
				closed := start.Add(50 * time.Minute)
				if toStart {
					closed = start.Add(10 * time.Minute)
				}
				apitest.SeedExec(t, database, "the close of "+key, `update issues set closed_at = $2 where key = $1`, key, closed)
			},
		},
	}
}

func pagedTokens(t *testing.T) pagedList {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, nil)
	for _, project := range []string{"PAGE", "VAULT"} {
		apitest.SeedExec(t, database, "project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	made := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/tokens",
		map[string]any{"name": "the reader", "scopes": []string{model.ScopePerson}, "projects": []string{"PAGE"}}, "alice")
	apitest.RequireTaken(t, "make the reader's token", made, http.StatusCreated)
	reader := apitest.DecodeBody[apitest.AgentTokenResponse](t, made)
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	id := func(number int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", number) }
	put := func(number, minute int, projects ...string) {
		t.Helper()
		apitest.SeedExec(t, database, "token "+id(number), `
			insert into agent_tokens (id, owner, name, token_hash, prefix, scopes, projects, created_at)
			select $1::uuid, owner, 'listed', $2::bytea, 'listed00', '{person}', coalesce($3::text[], '{}'), $4::timestamptz from agent_tokens where id = $5::uuid
			on conflict (id) do update set created_at = excluded.created_at, revoked_at = null, last_used_at = null`,
			id(number), []byte(id(number)), projects, start.Add(time.Duration(minute)*time.Minute), reader.ID)
	}
	set := func(column string) func(string, bool) {
		return func(token string, _ bool) {
			apitest.SeedExec(t, database, "the "+column+" of "+token, `update agent_tokens set `+column+` = now() where id = $1`, token)
		}
	}
	leave := func(token string) {
		t.Helper()
		apitest.SeedExec(t, database, token+" leaves", `delete from agent_tokens where id = $1`, token)
	}
	const first, last = 90, 91
	return pagedList{
		target: "/api/v2/tokens", id: "id", hidden: id(3), leave: leave,
		send: func(target string) *httptest.ResponseRecorder {
			return apitest.BearerTokenRequest(t, handler, http.MethodGet, target, reader.Token, nil)
		},
		sendAll: func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		},
		seed: func() {
			apitest.SeedExec(t, database, "the reader's token is the newest", `update agent_tokens set created_at = $2 where id = $1`, reader.ID, start.Add(9*time.Minute))
			put(5, 8)
			put(4, 7, "PAGE")
			put(3, 7, "VAULT")
			put(2, 7)
			put(1, 6)
			put(0, 5)
			leave(id(first))
			leave(id(last))
		},
		join: func(atStart bool) {
			if atStart {
				put(first, 20)
			} else {
				put(last, 0)
			}
		},
		change: map[string]func(string, bool){"revocation": set("revoked_at"), "last use": set("last_used_at")},
	}
}

type madeUp struct{ byPlace, refusesSort bool }

func madeUpList(t *testing.T, kind madeUp) pagedList {
	t.Helper()
	var rows []string
	send := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		limit, err := strconv.Atoi(request.FormValue("limit"))
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		if kind.refusesSort && request.FormValue("sort") != "" {
			response.WriteHeader(http.StatusBadRequest)
			return response
		}
		offset, _ := strconv.Atoi(request.FormValue("offset"))
		if kind.byPlace {
			var held bool
			if offset, held = slices.BinarySearch(rows, request.FormValue("behind")); held {
				offset++
			}
		}
		answer := pagedAnswer{Items: []map[string]json.RawMessage{}}
		for _, row := range rows[min(offset, len(rows)):min(offset+limit, len(rows))] {
			answer.Items = append(answer.Items, map[string]json.RawMessage{"id": json.RawMessage(strconv.Quote(row))})
		}
		if offset+limit < len(rows) {
			next := fmt.Sprintf("/list?limit=%d&offset=%d", limit, offset+limit)
			if kind.byPlace {
				next = fmt.Sprintf("/list?limit=%d&behind=%s", limit, rows[offset+limit-1])
			}
			answer.Next = &next
		}
		if err := json.NewEncoder(response).Encode(answer); err != nil {
			t.Fatal(err)
		}
		return response
	}
	return pagedList{
		target: "/list", id: "id", send: send, noHidden: "every reader sees the whole list",
		seed: func() { rows = []string{"b", "c", "d", "e", "f", "g"} },
		join: func(atStart bool) {
			if atStart {
				rows = slices.Insert(rows, 0, "a")
			} else {
				rows = append(rows, "z")
			}
		},
		leave: func(id string) {
			rows = slices.DeleteFunc(rows, func(row string) bool { return row == id })
		},
	}
}
