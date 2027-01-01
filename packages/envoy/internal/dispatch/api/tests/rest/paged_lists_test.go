//go:build testhooks

package rest_test

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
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
	steady   string
	most     int
}

var pagedLists = map[string]func(t *testing.T) pagedList{
	"/api/v2": func(t *testing.T) pagedList {
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		send := func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "")
		}
		return pagedList{
			target: "/api/v2", id: "path method", most: 1000, send: send, sendAll: send,
			noHidden: "everyone reads every route", steady: "a build serves the same routes to its end",
		}
	},
	"/api/v2/issues": func(t *testing.T) pagedList {
		list := pagedIssues(t)
		list.target, list.hidden = "/api/v2/issues?label=paged", "VAULT-1"
		return list
	},
	"/api/v2/deploys": pagedDeploys,
	"/api/v2/projects/{key}/issues": func(t *testing.T) pagedList {
		list := pagedIssues(t)
		list.target = "/api/v2/projects/PAGE/issues?label=paged"
		list.noHidden = "a reader sees every issue of one project or none"
		return list
	},
}

var listsWithoutAFixedOrder = []string{"/api/v2/agents/{session_id}/answers", "/api/v2/search-results"}

var listsWithACursorOfTheirOwn = []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"}

var listsWhoseDefaultOrderMoves = []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"}

var listsPagedByOffsetAlone = []string{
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

func declaredLists(t *testing.T) map[string]core.ApiRouteForTest {
	t.Helper()
	lists := map[string]core.ApiRouteForTest{}
	for _, route := range requestkit.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method != http.MethodGet || route.Query == nil || !route.Decoded() {
			continue
		}
		query, err := core.CompileV2Query(route.Query)
		if err != nil {
			t.Fatalf("GET %s: %v", route.Pattern, err)
		}
		if _, pages := query.Field("limit"); pages {
			lists[route.Pattern] = route
		}
	}
	return lists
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
	order, named := core.OrderNamed(route.Orders, reflect.ValueOf(decoded.Query).FieldByIndex(sort.Index).Interface().(core.QuerySort))
	return named && order.Fixed
}

func sortsOf(t *testing.T, route core.ApiRouteForTest, order keyset.Order) []string {
	t.Helper()
	query, err := core.CompileV2Query(route.Query)
	if err != nil {
		t.Fatal(err)
	}
	if _, sorts := query.Field("sort"); !sorts {
		return []string{""}
	}
	return []string{order.Name, "-" + order.Name}
}

// TestEachDeclaredListIsReadWholeByItsNextPages holds each list of /api/v2, which is each GET whose
<<<<<<< 874315aa814810457f32237bb193c69565f4338f
// decoded query declares limit. A list that declares its orders is read in each of them, forwards and
// backwards, one row to a page, by each page's next as it stands, while its rows join, leave and
=======
// query declares limit. A list that declares its orders is read in each of them, forwards and, where
// its query takes a sort, backwards, one row to a page, by each page's next as it stands, while its rows join, leave and
>>>>>>> HEAD
// change between two pages (pageFaults). It offers an order that no change moves, and is read in such
// an order where the query names none.
//
// A list that is paged by offset alone stands in listsPagedByOffsetAlone, which only gets shorter: a
// list that is not on it declares its orders and has a fixture here.
func TestEachDeclaredListIsReadWholeByItsNextPages(t *testing.T) {
	t.Parallel()
	lists := declaredLists(t)
	for name, named := range map[string][]string{
		"listsPagedByOffsetAlone": listsPagedByOffsetAlone, "listsWithoutAFixedOrder": listsWithoutAFixedOrder,
		"listsWithACursorOfTheirOwn": listsWithACursorOfTheirOwn, "listsWhoseDefaultOrderMoves": listsWhoseDefaultOrderMoves,
		"pagedLists": slices.Collect(maps.Keys(pagedLists)),
	} {
		for _, pattern := range named {
			if _, declared := lists[pattern]; !declared {
				t.Errorf("%s names GET %s, which is no list of /api/v2: remove it", name, pattern)
			}
		}
	}
	for _, pattern := range slices.Sorted(maps.Keys(lists)) {
		route := lists[pattern]
		offsetAlone := slices.Contains(listsPagedByOffsetAlone, pattern)
		if len(route.Orders) == 0 {
			if !offsetAlone {
				t.Errorf("GET %s takes a limit and declares no order to page it in: give its row Orders, and add its fixture to pagedLists", pattern)
			}
			continue
		}
		if offsetAlone {
			t.Errorf("GET %s declares its orders: remove it from listsPagedByOffsetAlone", pattern)
		}
		open, fixture := pagedLists[pattern]
		if !fixture {
			t.Errorf("GET %s declares its orders and has no fixture in pagedLists", pattern)
			continue
		}
		fixed := 0
		for _, order := range route.Orders {
			if order.Fixed {
				fixed++
			}
		}
		if exempt := slices.Contains(listsWithoutAFixedOrder, pattern); exempt != (fixed == 0) {
			t.Errorf("GET %s declares %d fixed orders, and listsWithoutAFixedOrder names it: %t", pattern, fixed, exempt)
		}
		if moves := slices.Contains(listsWhoseDefaultOrderMoves, pattern); moves == defaultOrderIsFixed(t, route) {
			t.Errorf("GET %s: the order of a query that names none is fixed: %t, and listsWhoseDefaultOrderMoves names it: %t", pattern, !moves, moves)
		}
		if own := slices.Contains(listsWithACursorOfTheirOwn, pattern); own != (route.OwnPage != nil) {
			t.Errorf("GET %s reads a page of its own: %t, and listsWithACursorOfTheirOwn names it: %t", pattern, route.OwnPage != nil, own)
		}
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()
			list := open(t)
			for _, order := range route.Orders {
				for _, sort := range sortsOf(t, route, order) {
					for _, fault := range pageFaults(list, sort, order.Fixed) {
						t.Errorf("GET %s, sort=%q: %s", pattern, sort, fault)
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
}

const readBeforeTheChange = 3

func pageFaults(list pagedList, sort string, fixed bool) []string {
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	descending := strings.HasPrefix(sort, "-")

	if list.steady == "" {
		list.seed()
	}
	most := cmp.Or(list.most, 100)
	whole, total, err := list.page(list.send, sort, most)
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
		every, _, err := list.page(list.sendAll, sort, most)
		if err != nil {
			return []string{err.Error()}
		}
		at := slices.Index(every, list.hidden)
		if at <= 0 || at == len(every)-1 || !slices.Equal(slices.Delete(slices.Clone(every), at, at+1), whole) {
			fault("the reader sees %v, and one who sees %s too %v, want the same rows with it between two of them", whole, list.hidden, every)
		}
	}

	walks := func(name string, disturb func(), want func(read []string) []string, wanted []string) []string {
		if list.steady == "" {
			list.seed()
		}
		read, err := list.follow(sort, most, disturb)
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
	if list.steady != "" {
		return faults
	}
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
		for _, key := range strings.Fields(list.id) {
			var part string
			if err := json.Unmarshal(item[key], &part); err != nil {
				return nil, answer, fmt.Errorf("GET %s: the %s of item %d: %w", target, key, index, err)
			}
			ids[index] = strings.TrimSpace(ids[index] + " " + part)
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

func (list pagedList) follow(sort string, most int, disturb func()) ([]string, error) {
	var read []string
	target := list.first(sort, 1)
	for pages := 1; pages <= most; pages++ {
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
	return read, fmt.Errorf("the list names a next page after %d pages: %v", most, read)
}

func pagedIssues(t *testing.T) pagedList {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, nil)
	for _, project := range []string{"PAGE", "VAULT"} {
		apitest.SeedExec(t, database, "project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	put := func(project string, number, status int, rank string, minute int) {
		t.Helper()
		key := fmt.Sprintf("%s-%d", project, number)
		apitest.SeedExec(t, database, "issue "+key, `
			insert into issues (key, project_key, number, title, status, rank, created_at, labels, created_by)
			values ($1, $2, $3, $1, $4, $5, $6, '{paged}', '{"kind":"user","id":"alice"}'::jsonb)
			on conflict (key) do update set status = excluded.status, rank = excluded.rank, labels = excluded.labels`,
			key, project, number, model.IssueStatuses[status], rank, start.Add(time.Duration(minute)*time.Minute))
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
			put("PAGE", 1, 1, "b", 1)
			put("PAGE", 2, 2, "c", 2)
			put("PAGE", 10, 2, "c", 2)
			put("VAULT", 1, 2, "c", 2)
			put("PAGE", 3, 2, "c", 3)
			put("PAGE", 4, 2, "d", 4)
			put("PAGE", 5, 3, "e", 5)
			for _, number := range []int{first, last} {
				leave(fmt.Sprintf("PAGE-%d", number))
			}
		},
		join: func(atStart bool) {
			if atStart {
				put("PAGE", first, 0, "a", 0)
			} else {
				put("PAGE", last, 4, "z", 9)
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
		},
	}
}

func pagedDeploys(t *testing.T) pagedList {
	t.Helper()
	handler, database, _, _ := testserver.NewInteractionServer(t, nil)
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	deploy := func(program string, minute int) {
		t.Helper()
		apitest.SeedExec(t, database, "a deploy of "+program, `
			insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
			values ('acme/widgets', $1, repeat('a', 40), $2, 'route', '{"kind":"user","id":"alice"}'::jsonb)`,
			program, start.Add(time.Duration(minute)*time.Minute))
	}
	send := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
	}
	return pagedList{
		target: "/api/v2/deploys?repo=acme/widgets", id: "program", send: send, sendAll: send,
		noHidden: "who may read this list reads every deploy of the repository",
		seed: func() {
			apitest.SeedExec(t, database, "no deploy", `delete from deploys`)
			for minute, program := range []string{"c", "b-2", "b", "f", "d", "e", "b2"} {
				deploy(program, minute)
			}
		},
		join: func(atStart bool) {
			if atStart {
				deploy("a", 20)
			} else {
				deploy("z", 20)
			}
		},
		leave: func(program string) {
			apitest.SeedExec(t, database, program+" leaves", `delete from deploys where program = $1`, program)
		},
		change: map[string]func(string, bool){
			"time of the newest deploy": func(program string, toStart bool) {
				minute := 30
				if toStart {
					minute = 31
				}
				deploy(program, minute)
			},
		},
	}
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
