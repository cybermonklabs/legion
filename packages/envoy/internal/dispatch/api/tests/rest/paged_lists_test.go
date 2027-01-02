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
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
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
	"/api/v2/agents/{session_id}/comments",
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
			lists[name] = declaredList{address: address, route: route}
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
		case !ordered && !listed:
			faults = append(faults, fmt.Sprintf("GET %s takes a limit and declares no order to page it in: give its row Orders, and add its fixture to pagedLists", name))
		case ordered && listed:
			faults = append(faults, fmt.Sprintf("GET %s declares its orders: remove it from listsPagedByOffsetAlone", name))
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
	if !defaultOrderIsFixed(t, lists[project].route) {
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

func defaultOrderIsFixed(t *testing.T, route core.ApiRouteForTest) bool {
	t.Helper()
	query, err := core.CompileV2Query(route.Query)
	if err != nil {
		t.Fatal(err)
	}
	sort, sorts := query.Field("sort")
	if !sorts {
		return route.Orders[0].Fixed
	}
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
// change between two pages (pageFaults). It offers an order that no change moves, and is read in such
// an order where the query names none.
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
		route := lists[name].route
		open, fixture := pagedLists[name]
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
		if moves := slices.Contains(listsWhoseDefaultOrderMoves, name); moves == defaultOrderIsFixed(t, route) {
			t.Errorf("GET %s: the order of a query that names none is fixed: %t, and listsWhoseDefaultOrderMoves names it: %t", name, !moves, moves)
		}
		if own := slices.Contains(listsWithACursorOfTheirOwn, name); own != (route.OwnPage != nil) {
			t.Errorf("GET %s reads a page of its own: %t, and listsWithACursorOfTheirOwn names it: %t", name, route.OwnPage != nil, own)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list := open(t)
			for _, order := range route.Orders {
				for _, sort := range []string{order.Name, "-" + order.Name} {
					for _, fault := range pageFaults(list, sort, order.Fixed) {
						t.Errorf("GET %s, sort=%s: %s", name, sort, fault)
					}
				}
			}
		})
	}
}

// TestEachListOfEventsIsReadWholeByItsNextPages reads GET /api/v2/events page by page over next, in both
// directions, while events join the log and leave it: the whole log, the events of an issue and those of
// a document.
func TestEachListOfEventsIsReadWholeByItsNextPages(t *testing.T) {
	t.Parallel()
	for name, ownedBy := range map[string]func(*routedrives.SightFixture) (issue, document string){
		"the whole log": func(*routedrives.SightFixture) (string, string) { return "", "" },
		"an issue":      func(f *routedrives.SightFixture) (string, string) { return f.Seen.Issue, "" },
		"a document":    func(f *routedrives.SightFixture) (string, string) { return "", f.Seen.Document },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list := pagedEvents(t, ownedBy)
			for _, sort := range []string{"id", "-id"} {
				for _, fault := range pageFaults(list, sort, true) {
					t.Errorf("sort=%s: %s", sort, fault)
				}
			}
		})
	}
}

// TestThePageCheckFindsAListThatRepeatsOrLosesARow is the control of
// TestEachDeclaredListIsReadWholeByItsNextPages: its check fails a list whose next page is counted by
// offset, an order that changes and is called fixed, an order that nothing changes and is called moving, and
// items without the member that names them.
func TestThePageCheckFindsAListThatRepeatsOrLosesARow(t *testing.T) {
	t.Parallel()
	if faults := pageFaults(offsetList(t), "place", true); len(faults) == 0 {
		t.Error("the check finds no fault in a list whose next page is counted by offset")
	}
	issues := pagedLists["/api/v2/issues"](t)
	if faults := pageFaults(issues, "rank", true); len(faults) == 0 {
		t.Error("the check finds no fault in the order by rank where it is called fixed")
	}
	if faults := pageFaults(issues, "created", false); len(faults) == 0 {
		t.Error("the check finds no fault in the order by creation time where it is called moving")
	}
	unnamed := offsetList(t)
	unnamed.id = "key"
	if faults := pageFaults(unnamed, "place", true); len(faults) != 1 || !strings.Contains(faults[0], "item 0 holds no key") {
		t.Errorf("the check of a list whose items lack the member that names them says %q, want that item 0 holds no key", faults)
	}
}

const readBeforeTheChange = 3

func pageFaults(list pagedList, sort string, fixed bool) []string {
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	descending := sort[0] == '-'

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
		ids[index] = strings.Trim(string(item[list.id]), `"`)
		if ids[index] == "" || ids[index] == "null" {
			return nil, answer, fmt.Errorf("GET %s: item %d holds no %s", target, index, list.id)
		}
	}
	return ids, answer, nil
}

func (list pagedList) page(send func(string) *httptest.ResponseRecorder, sort string, limit int) ([]string, *int, error) {
	ids, answer, err := list.read(send, apitest.WithQuery(list.target, url.Values{"sort": {sort}, "limit": {strconv.Itoa(limit)}}.Encode()))
	if err == nil && answer.Next != nil {
		err = fmt.Errorf("the fixture's list is longer than %d rows", limit)
	}
	return ids, answer.Total, err
}

func (list pagedList) follow(sort string, disturb func()) ([]string, error) {
	var read []string
	target := apitest.WithQuery(list.target, url.Values{"sort": {sort}, "limit": {"1"}}.Encode())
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

// pagedEvents is a log of the events that ownedBy places: those of an issue, of a document, or of the
// whole log where it names neither. Their ids leave room, so that an event can join before the others.
func pagedEvents(t *testing.T, ownedBy func(*routedrives.SightFixture) (issue, document string)) pagedList {
	t.Helper()
	f := routedrives.NewSightFixture(t)
	issue, document := ownedBy(f)
	before := apitest.EventHead(t, f.Rig.Database) + 1000
	put := func(place int64, issue, document string) {
		t.Helper()
		kind, seq := model.PriorityUpdatedEventType, int64(0)
		switch {
		case issue != "":
			kind, seq = "comment.created", 1000+place
		case document != "":
			kind, seq = "artifact.renamed", 1000+place
		}
		apitest.SeedExec(t, f.Rig.Database, fmt.Sprintf("event %d", before+place), `
			insert into events (id, issue_key, artifact_id, seq, type, actor, payload, notify)
			values ($1, nullif($2, ''), nullif($3, '')::uuid, $4, $5, '{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false)
			on conflict (id) do nothing`, before+place, issue, document, seq, kind)
	}
	leave := func(id string) {
		t.Helper()
		apitest.SeedExec(t, f.Rig.Database, "event "+id+" leaves", `delete from events where id = $1::text::bigint`, id)
	}
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, login)
		}
	}
	const first, last = 5, 90
	list := pagedList{
		target: fmt.Sprintf("/api/v2/events?after=%d", before), id: "id",
		send: as(apitest.SightOutsider), sendAll: as(apitest.SightControl), leave: leave,
		noHidden: "a reader sees every event of one issue or document or none, and one that names a hidden issue keeps its place",
		join: func(atStart bool) {
			if atStart {
				put(first, issue, document)
			} else {
				put(last, issue, document)
			}
		},
	}
	hidden := int64(0)
	switch {
	case issue != "":
		list.target += "&issue=" + issue
	case document != "":
		list.target += "&artifact=" + document
	default:
		hidden = 35
		list.hidden, list.noHidden = strconv.FormatInt(before+hidden, 10), ""
	}
	list.seed = func() {
		for _, place := range []int64{10, 20, 30, 40, 50, 60} {
			put(place, issue, document)
		}
		if hidden != 0 {
			put(hidden, f.Hidden.Issue, "")
		}
		for _, place := range []int64{first, last} {
			leave(strconv.FormatInt(before+place, 10))
		}
	}
	return list
}

func offsetList(t *testing.T) pagedList {
	t.Helper()
	var rows []string
	send := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		limit, err := strconv.Atoi(request.FormValue("limit"))
		if err != nil {
			t.Fatal(err)
		}
		offset, _ := strconv.Atoi(request.FormValue("offset"))
		answer := pagedAnswer{Items: []map[string]json.RawMessage{}}
		for _, row := range rows[min(offset, len(rows)):min(offset+limit, len(rows))] {
			answer.Items = append(answer.Items, map[string]json.RawMessage{"id": json.RawMessage(strconv.Quote(row))})
		}
		if offset+limit < len(rows) {
			next := fmt.Sprintf("/list?limit=%d&offset=%d", limit, offset+limit)
			answer.Next = &next
		}
		response := httptest.NewRecorder()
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
