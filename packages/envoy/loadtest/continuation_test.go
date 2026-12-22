package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
)

// continuationFixture is the path of a file the built-server test of cmd/dispatch captured
// (TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer) or capture-counters.sql wrote.
func continuationFixture(name string) string { return filepath.Join("testdata", "continuation", name) }

// readContinuationFixture reads one captured file, failing the test on an error.
func readContinuationFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(continuationFixture(name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeContinuationLists serves the two lists as a Dispatch that keeps them would: a first page
// with continuation=true answers its first limit keys and a Link rel="next" whose target holds a
// page_token, beside another Link value, and each target it issued answers the next part of its
// list; a first page with neither continuation nor page_token answers its first limit keys and no
// rel="next", as a first page that keeps nothing does. unlinked names, by form, how many first
// pages with continuation=true of that form answer no rel="next" either, as a server that made no
// continuation would. shrinks names, by form, how many first pages with continuation=true of that
// form answer the whole list; each after them answers a list of one page, as a list that lost
// issues during its group would. It records the most requests in flight at once, each Authorization header,
// each request's form (its User-Agent after loadgen-continuation/), the continuation each page of a
// form made or read, in order, and each request that named no target it issued.
type fakeContinuationLists struct {
	totals   map[string]int
	unlinked map[string]int
	shrinks  map[string]int

	mu          sync.Mutex
	inFlight    atomic.Int32
	maxInFlight int32
	bearers     map[string]int
	forms       map[string]int
	ids         map[string][]int
	issued      map[string]bool
	strangers   []string
	made        int
}

func newFakeContinuationLists(totals map[string]int) *fakeContinuationLists {
	return &fakeContinuationLists{totals: totals, bearers: map[string]int{}, forms: map[string]int{}, ids: map[string][]int{}, issued: map[string]bool{}}
}

func (f *fakeContinuationLists) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := f.inFlight.Add(1)
	defer f.inFlight.Add(-1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.maxInFlight = max(f.maxInFlight, now)
	f.bearers[r.Header.Get("Authorization")]++
	form := strings.TrimPrefix(r.Header.Get("User-Agent"), continuationAgent)
	f.forms[form]++
	total, ok := f.totals[r.URL.Path]
	query := r.URL.Query()
	if !ok || query.Get("limit") != "250" {
		f.strangers = append(f.strangers, r.RequestURI)
		http.NotFound(w, r)
		return
	}
	id, place, linked := 0, 0, true
	switch token := query.Get("page_token"); {
	case token == "" && query.Get("continuation") == "true":
		if whole, ok := f.shrinks[form]; ok && f.forms[form] > whole {
			total = min(total, 250)
		}
		if f.unlinked[form] > 0 {
			f.unlinked[form]--
			linked = false
			break
		}
		f.made++
		id = f.made
	case token == "" && !query.Has("continuation"):
		linked = false
	case token != "" && f.issued[r.RequestURI]:
		// The token is "c<id>/<place>==", which its target carries escaped.
		_, err := fmt.Sscanf(token, "c%d/%d==", &id, &place)
		if err != nil {
			f.strangers = append(f.strangers, r.RequestURI)
			http.Error(w, "bad token", http.StatusBadRequest)
			return
		}
	default:
		f.strangers = append(f.strangers, r.RequestURI)
		http.Error(w, "no such target", http.StatusBadRequest)
		return
	}
	f.ids[form] = append(f.ids[form], id)
	end := min(place+250, total)
	items := make([]map[string]string, 0, end-place)
	for n := place; n < end; n++ {
		items = append(items, map[string]string{"key": fmt.Sprintf("K-%d", n+1)})
	}
	w.Header().Add("Link", `</api/v2>; rel="describedby"`)
	if linked && end < total {
		target := r.URL.EscapedPath() + "?limit=250&page_token=" + url.QueryEscape(fmt.Sprintf("c%d/%d==", id, end))
		f.issued[target] = true
		w.Header().Add("Link", "<"+target+`>; rel="next"`)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": total, "limit": 250, "offset": place})
}

// TestTheContinuationClientSendsOneRequestAtATimeAsOneCaller holds the cost run's timed phases
// (timeContinuationList) over a fake Dispatch of the two lists: for each list, 200 first pages
// with continuation=true, the 200 second pages their links name, a walk of a new continuation to
// its last page, and that last page's link 200 times, each request with its form as its
// User-Agent; never two requests in flight; every request with the one bearer of the one caller;
// and every later page sent to a target a link named, unchanged, its escaped page_token among it.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile there.
func TestTheContinuationClientSendsOneRequestAtATimeAsOneCaller(t *testing.T) {
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 300})
	server := httptest.NewServer(fake)
	defer server.Close()
	client := newContinuationClient(server.URL, "test-bearer-not-a-secret")
	ctx := context.Background()
	for _, list := range []continuationList{continuationIssues, newContinuationProjectList("P01")} {
		timed, err := timeContinuationList(ctx, client, list, nil, nil, nil)
		if err != nil {
			t.Fatalf("the timed phases of %s: %v", list.Name, err)
		}
		if want := fake.totals[list.Path]; timed.Total != want || timed.Pages != (want+249)/250 {
			t.Errorf("the walk of %s read a total of %d over %d pages, want %d over %d", list.Name, timed.Total, timed.Pages, want, (want+249)/250)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.maxInFlight != 1 {
		t.Errorf("%d requests were in flight at once, want one at a time", fake.maxInFlight)
	}
	if len(fake.bearers) != 1 || fake.bearers["Bearer test-bearer-not-a-secret"] == 0 {
		t.Errorf("the requests carried the Authorization headers %v, want the one caller's bearer on each", slices.Sorted(maps.Keys(fake.bearers)))
	}
	want := map[string]int{
		"first-issues": 200, "second-issues": 200, "walk-issues": 3, "last-issues": 200,
		"first-project": 200, "second-project": 200, "walk-project": 2, "last-project": 200,
	}
	for form, count := range want {
		if fake.forms[form] != count {
			t.Errorf("the form %s sent %d requests, want %d", form, fake.forms[form], count)
		}
	}
	if len(fake.forms) != len(want) {
		t.Errorf("the requests named the forms %v, want only %v", fake.forms, want)
	}
	if len(fake.strangers) > 0 {
		t.Errorf("%d requests named a target no link named, among them %v", len(fake.strangers), fake.strangers[:min(3, len(fake.strangers))])
	}
}

// capturedPage is one page the built-server test captured: its body and its headers.
type capturedPage struct {
	body    []byte
	headers http.Header
}

func readCapturedPage(t *testing.T, name string) capturedPage {
	t.Helper()
	var headers http.Header
	if err := json.Unmarshal(readContinuationFixture(t, name+".headers.json"), &headers); err != nil {
		t.Fatalf("%s.headers.json: %v", name, err)
	}
	return capturedPage{body: readContinuationFixture(t, name+".json"), headers: headers}
}

// TestTheContinuationClientFollowsTheLinkOfEachCapturedPage walks the pages the built server
// answered (testdata/continuation: first-page, later-page and last-page, each with its headers):
// the load client sends each later page to the target of the Link rel="next" the page before it
// answered, as it is, reads each page's keys and the first page's total, and stops at the page that
// carries no rel="next"; the keys it read are the captured pages' 120, each once.
//
// Base verdict: fails at the base commit, which has no continuation client, so the test does not
// compile there.
func TestTheContinuationClientFollowsTheLinkOfEachCapturedPage(t *testing.T) {
	first, later, last := readCapturedPage(t, "first-page"), readCapturedPage(t, "later-page"), readCapturedPage(t, "last-page")
	laterTarget, lastTarget := nextLink(first.headers), nextLink(later.headers)
	if laterTarget == "" || lastTarget == "" || nextLink(last.headers) != "" {
		t.Fatalf("the captured links read as %q, %q and %q, want a target on the first and later pages and none on the last", laterTarget, lastTarget, nextLink(last.headers))
	}
	const firstTarget = "/api/v2/issues?project=WALK&limit=50&continuation=true"
	pages := map[string]capturedPage{firstTarget: first, laterTarget: later, lastTarget: last}
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.RequestURI)
		mu.Unlock()
		page, ok := pages[r.RequestURI]
		if !ok {
			http.NotFound(w, r)
			return
		}
		for name, values := range page.headers {
			if name == "Date" || name == "Content-Length" {
				continue
			}
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		_, _ = w.Write(page.body)
	}))
	defer server.Close()

	walk, err := newContinuationClient(server.URL, "").walk(context.Background(), firstTarget, "walk-issues")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{firstTarget, laterTarget, lastTarget}; !slices.Equal(sent, want) {
		t.Errorf("the client sent %q, want each captured link's target as it is: %q", sent, want)
	}
	var keys []string
	for _, page := range []capturedPage{first, later, last} {
		var answer struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"items"`
		}
		if err := json.Unmarshal(page.body, &answer); err != nil {
			t.Fatal(err)
		}
		for _, item := range answer.Items {
			keys = append(keys, item.Key)
		}
	}
	if walk.Total != 120 || walk.Pages != 3 || !slices.Equal(walk.Keys, keys) || len(slices.Compact(slices.Sorted(slices.Values(keys)))) != 120 {
		t.Errorf("the walk read %d keys over %d pages of a total of %d, want the captured pages' 120 keys, each once, over 3 pages", len(walk.Keys), walk.Pages, walk.Total)
	}
	if walk.Second != laterTarget || walk.Last != lastTarget {
		t.Errorf("the walk names its second page %q and its last %q, want %q and %q", walk.Second, walk.Last, laterTarget, lastTarget)
	}
}

// continuationGroupOf is the group of verdict named name, failing the test where it holds none.
func continuationGroupOf(t *testing.T, verdict continuationVerdict, name string) continuationGroup {
	t.Helper()
	for _, group := range verdict.Groups {
		if group.Name == name {
			return group
		}
	}
	t.Fatalf("the verdict holds no group %s: %+v", name, verdict.Groups)
	return continuationGroup{}
}

// TestTheContinuationJudgeGroupsLinesByTheirContinuationField holds `loadgen continuation-judge
// --by continuation`, production's judge: over the built server's captured access lines and a
// production-shaped line with continuation=first, first pages (continuation=first) and later
// pages (continuation=later) are counted apart, and the line of ?continuation=false&offset=250,
// whose query_keys names continuation and offset and which carries no continuation field, is in
// neither group; a group whose p95 is above 300 ms fails; and of 1,000 lines within the latency
// limits, two 5xx answers fail the group and one passes it, as the two groups together are held.
//
// Base verdict: fails at the base commit, which has no continuation judge, so the test does not
// compile there.
func TestTheContinuationJudgeGroupsLinesByTheirContinuationField(t *testing.T) {
	captured := strings.TrimSpace(string(readContinuationFixture(t, "access-log.txt")))
	production := `time=2026-12-03T18:17:23.497Z level=INFO msg="dispatch: request" method=GET route=/api/v2/issues path=/api/v2/issues caller_kind=broker-token caller=service:person-0 host=<name>.internal.example address=192.0.2.1 peer=192.0.2.2 user_agent=Python-urllib/3.13 status=200 elapsed_ms=141 bytes=74697 db_ms=140 db_calls=2 db_wait_ms=0 roster_wait_ms=0`
	text := captured + "\n" +
		withFields(production, map[string]string{"query_keys": "continuation,limit", "continuation": "first"}) + "\n" +
		withFields(production, map[string]string{"query_keys": "continuation,limit,offset"}) + "\n"
	verdict, err := judgeContinuationLines(judgedLines(t, text), continuationByContinuation)
	if err != nil {
		t.Fatal(err)
	}
	first, later := continuationGroupOf(t, verdict, "first"), continuationGroupOf(t, verdict, "later")
	if first.Lines != 2 || later.Lines != 4 || verdict.Outside[continuationNoField] != 1 {
		t.Errorf("the lines group as %d first pages, %d later pages and %d of neither, want 2, 4 and the offset page's 1", first.Lines, later.Lines, verdict.Outside[continuationNoField])
	}
	if !verdict.Passed || verdict.Together == nil || verdict.Together.Lines != 6 {
		t.Errorf("the captured lines' verdict is %+v, want a pass over 6 lines together", verdict)
	}

	template := strings.SplitN(captured, "\n", 2)[0]
	lines := func(n int, page string, elapsed func(int) int, status func(int) int) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(withFields(template, map[string]string{"continuation": page, "elapsed_ms": strconv.Itoa(elapsed(i)), "status": strconv.Itoa(status(i))}) + "\n")
		}
		return b.String()
	}
	ten := func(int) int { return 10 }
	ok := func(int) int { return 200 }
	slow := func(i int) int { return map[bool]int{true: 400, false: 20}[i < 6] }
	verdict, err = judgeContinuationLines(judgedLines(t, lines(100, "first", slow, ok)+lines(100, "later", ten, ok)), continuationByContinuation)
	if err != nil {
		t.Fatal(err)
	}
	if group := continuationGroupOf(t, verdict, "first"); group.P95Ms != 400 || len(group.Failures) == 0 || verdict.Passed {
		t.Errorf("a first-page group of p95 %d ms has the failures %v (passed=%t), want a failure above 300 ms", group.P95Ms, group.Failures, verdict.Passed)
	}
	for _, faults := range []int{1, 2} {
		status := func(i int) int { return map[bool]int{true: 500, false: 200}[i < faults] }
		verdict, err = judgeContinuationLines(judgedLines(t, lines(1000, "first", ten, ok)+lines(1000, "later", ten, status)), continuationByContinuation)
		if err != nil {
			t.Fatal(err)
		}
		group := continuationGroupOf(t, verdict, "later")
		if failed := len(group.Failures) > 0; group.Faults != faults || failed != (faults == 2) || verdict.Passed != (faults == 1) {
			t.Errorf("1,000 later pages with %d 5xx answers count %d and fail %v (passed=%t), want them to pass with one and fail with two", faults, group.Faults, group.Failures, verdict.Passed)
		}
		if together := verdict.Together; together == nil || together.Lines != 2000 || together.Faults != faults || len(together.Failures) > 0 {
			t.Errorf("the two groups together with %d 5xx answers in 2,000 lines judge as %+v, want 2,000 lines, %d 5xx and a pass", faults, together, faults)
		}
	}
}

// counterFixture reads the captured windows of table-counters.tsv by name.
func counterFixture(t *testing.T) map[string]counterWindow {
	t.Helper()
	readings, err := readCounterReadings(bytes.NewReader(readContinuationFixture(t, "table-counters.tsv")))
	if err != nil {
		t.Fatal(err)
	}
	windows := map[string]counterWindow{}
	for _, window := range counterWindows(readings) {
		windows[window.Name] = window
	}
	return windows
}

// measured is window's page read, failing the test unless the window measured one.
func measured(t *testing.T, window counterWindow) pageRead {
	t.Helper()
	read, again, err := window.measure()
	if err != nil || again != "" {
		t.Fatalf("the window %s measured no page: %q, %v", window.Name, again, err)
	}
	return read
}

// cloneWindow is window with readings of their own, which the test changes.
func cloneWindow(window counterWindow) counterWindow {
	clone := window
	for _, phase := range []*[]counterReading{&clone.Before, &clone.After} {
		readings := make([]counterReading, len(*phase))
		for i, reading := range *phase {
			reading.Tables = maps.Clone(reading.Tables)
			readings[i] = reading
		}
		*phase = readings
	}
	return clone
}

// TestTheContinuationCostReadsTheServersOwnExecutions holds the cost run's reading of the server's
// own executions to the PostgreSQL output capture-counters.sql captured (table-counters.tsv and
// pg-stat-wal.tsv), whose statements are continuation.HeaderStatement and
// continuation.KeyRowsStatement themselves: each window's deltas by table are the rows (seq_tup_read
// plus idx_tup_fetch) and the bytes (every block hit and read, 8,192 bytes each) a page read, one
// header row and one key row for the second page and the last, eleven key rows for the prefix
// read; the window in which a pass's boundary moved is measured again, as is the window in which
// the lease was held though the boundary and n_tup_del stayed, a window whose n_tup_del moved, and
// a window in which a vacuum or an analyze of either table ended (the lease window's autovacuum and
// autoanalyze did); and a window that lacks either table is refused. The readings the run writes
// read back as they were, and the first pages' WAL bytes are the after reading's wal_bytes less the
// before one's.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile there.
func TestTheContinuationCostReadsTheServersOwnExecutions(t *testing.T) {
	script := string(readContinuationFixture(t, "capture-counters.sql"))
	for name, statement := range map[string]string{"HeaderStatement": continuation.HeaderStatement, "KeyRowsStatement": continuation.KeyRowsStatement} {
		if !strings.Contains(script, statement) {
			t.Errorf("capture-counters.sql does not run continuation.%s as the server's text", name)
		}
	}
	windows := counterFixture(t)
	for name, wantKeys := range map[string]int64{"second": 1, "last": 1, "prefix": 11} {
		read := measured(t, windows[name])
		if read.Keys.Rows != wantKeys || read.Header.Rows != 1 || read.Keys.Bytes <= 0 || read.Keys.Bytes%continuationBlockBytes != 0 ||
			read.Total.Rows != read.Header.Rows+read.Keys.Rows || read.Total.Bytes != read.Header.Bytes+read.Keys.Bytes {
			t.Errorf("the %s window read %+v, want %d key rows and one header row, each table's bytes whole blocks, and their sum", name, read, wantKeys)
		}
	}
	if _, again, err := windows["sweep"].measure(); err != nil || !strings.Contains(again, "boundary") {
		t.Errorf("the window a pass ended in measures again for %q (%v), want its boundary named", again, err)
	}
	lease := windows["lease"]
	if len(lease.Before) == 0 || len(lease.After) == 0 {
		t.Fatal("the fixture holds no lease window")
	}
	before, after := lease.Before[len(lease.Before)-1], lease.After[len(lease.After)-1]
	if before.BoundaryUs != lease.OpenedUs || after.BoundaryUs != lease.OpenedUs || !after.LeaseHeld ||
		before.Tables[headerTable].NTupDel != after.Tables[headerTable].NTupDel || before.Tables[keysTable].NTupDel != after.Tables[keysTable].NTupDel {
		t.Fatalf("the lease window's readings are %+v and %+v, want the lease held with the boundary and n_tup_del as they were", before, after)
	}
	if _, again, err := lease.measure(); err != nil || !strings.Contains(again, "lease") {
		t.Errorf("the window the lease was held in measures again for %q (%v), want the lease named", again, err)
	}
	for _, change := range []struct {
		what   string
		change func(*tableCounters)
	}{
		{"n_tup_del", func(c *tableCounters) { c.NTupDel++ }},
		{"vacuum", func(c *tableCounters) { c.Vacuums++ }},
		{"analyze", func(c *tableCounters) { c.Analyzes++ }},
	} {
		changed := cloneWindow(windows["second"])
		counters := changed.After[len(changed.After)-1].Tables[keysTable]
		change.change(&counters)
		changed.After[len(changed.After)-1].Tables[keysTable] = counters
		if _, again, err := changed.measure(); err != nil || !strings.Contains(again, change.what) {
			t.Errorf("a window whose %s moved measures again for %q (%v), want it named", change.what, again, err)
		}
	}
	lacking := cloneWindow(windows["second"])
	delete(lacking.After[len(lacking.After)-1].Tables, headerTable)
	if _, _, err := lacking.measure(); err == nil || !strings.Contains(err.Error(), headerTable) {
		t.Errorf("a window that lacks %s was measured (%v), want it refused naming the table", headerTable, err)
	}

	readings, err := readCounterReadings(bytes.NewReader(readContinuationFixture(t, "table-counters.tsv")))
	if err != nil {
		t.Fatal(err)
	}
	var written bytes.Buffer
	if err := writeCounterReadings(&written, readings, true); err != nil {
		t.Fatal(err)
	}
	again, err := readCounterReadings(&written)
	if err != nil || fmt.Sprint(again) != fmt.Sprint(readings) {
		t.Errorf("the run's readings read back as %v (%v), want %v", again, err, readings)
	}

	wal, err := readWALReadings(bytes.NewReader(readContinuationFixture(t, "pg-stat-wal.tsv")))
	if err != nil {
		t.Fatal(err)
	}
	if len(wal) != 2 || wal[0].At != "before" || wal[1].At != "after" || walBytesBetween(wal[0], wal[1]) <= 0 {
		t.Errorf("pg-stat-wal.tsv reads as %+v, want a before and an after reading whose wal_bytes grew", wal)
	}
}

// TestTheContinuationJudgeNamesEachGroupAndTheGrowth holds `loadgen continuation-judge --by form`,
// the cost run's judge: over access lines of the nine forms (the first pages of each list on a
// heap a tenth of whose pages are dirtied among them, first-<list>-dirty10), each of 200 answers of
// status 200 with elapsed_ms within the limits, every group passes; a group of 199 fails, as do a
// group of one line and a group whose lines are all missing, each naming its count, a group whose
// p95 is 301 ms, among them a dirty group, and one whose p99 is 1,001 ms, each naming its figure.
// Over the PostgreSQL fixtures of capture-counters.sql, the head's second and last
// pages pass the growth verdict, and the prefix read in the last page's place, which reads more
// key rows than the second page, fails it, the verdict naming the rows and bytes of each page.
//
// Base verdict: fails at the base commit, which has no continuation judge, so the test does not
// compile there.
func TestTheContinuationJudgeNamesEachGroupAndTheGrowth(t *testing.T) {
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	forms := []string{"first-issues", "first-issues-dirty10", "first-issues-rank", "second-issues", "last-issues", "first-project", "first-project-dirty10", "second-project", "last-project"}
	log := func(count map[string]int, elapsed map[string]func(int) int) string {
		var b strings.Builder
		for _, form := range forms {
			n, ms := 200, func(i int) int { return 5 + i%40 }
			if c, ok := count[form]; ok {
				n = c
			}
			if e, ok := elapsed[form]; ok {
				ms = e
			}
			for i := range n {
				b.WriteString(withFields(template, map[string]string{"user_agent": continuationAgent + form, "elapsed_ms": strconv.Itoa(ms(i)), "status": "200"}) + "\n")
			}
		}
		b.WriteString(withFields(template, map[string]string{"user_agent": continuationAgent + "walk-issues"}) + "\n")
		return b.String()
	}
	verdict, err := judgeContinuationLines(judgedLines(t, log(nil, nil)), continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	if !verdict.Passed || len(verdict.Groups) != 9 || verdict.Outside["walk-issues"] != 1 {
		t.Errorf("nine forms of 200 answers within the limits judge as %+v, want nine groups passed and the walk outside them", verdict)
	}
	top := func(n, at, rest int) func(int) int {
		return func(i int) int { return map[bool]int{true: at, false: rest}[i >= 200-n] }
	}
	verdict, err = judgeContinuationLines(judgedLines(t, log(map[string]int{"first-issues": 199, "first-project": 1, "second-project": 0},
		map[string]func(int) int{"second-issues": top(11, 301, 20), "last-project": top(3, 1001, 20), "first-project-dirty10": top(11, 301, 20)})), continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	for form, want := range map[string]string{"first-issues": "199 answers, 199 of status 200, not exactly 200", "second-issues": "p95 301 ms", "last-project": "p99 1001 ms",
		"first-project-dirty10": "p95 301 ms", "first-project": "1 answers, 1 of status 200, not exactly 200", "second-project": "0 answers, 0 of status 200, not exactly 200"} {
		if group := continuationGroupOf(t, verdict, form); !strings.Contains(strings.Join(group.Failures, "; "), want) {
			t.Errorf("the group %s fails with %v, want a failure naming %q", form, group.Failures, want)
		}
	}
	for _, form := range []string{"last-issues", "first-issues-dirty10"} {
		if group := continuationGroupOf(t, verdict, form); len(group.Failures) > 0 {
			t.Errorf("the group %s fails with %v, want a pass", form, group.Failures)
		}
	}
	if verdict.Passed {
		t.Error("a verdict with six failed groups passed")
	}

	windows := counterFixture(t)
	second, last, prefix := measured(t, windows["second"]), measured(t, windows["last"]), measured(t, windows["prefix"])
	const chunkRowBytes = 2600
	if growth := judgeGrowth("issues", second, last, chunkRowBytes); len(growth.Failures) > 0 {
		t.Errorf("the head's second and last pages fail the growth verdict: %s", growth.line())
	}
	growth := judgeGrowth("issues", second, prefix, chunkRowBytes)
	line := growth.line()
	if len(growth.Failures) == 0 {
		t.Errorf("the prefix read passes the growth verdict: %s", line)
	}
	for _, want := range []string{"1 key row", "11 key rows", strconv.FormatInt(second.Keys.Bytes, 10), strconv.FormatInt(prefix.Keys.Bytes, 10)} {
		if !strings.Contains(line, want) {
			t.Errorf("the growth verdict %q names no %q", line, want)
		}
	}

	renamed := []counterWindow{windows["second"], windows["prefix"]}
	renamed[0].Name, renamed[1].Name = "measure-second-issues", "measure-last-issues"
	verdict, err = judgeContinuationLines(judgedLines(t, log(nil, nil)), continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	growths, err := judgeContinuationGrowth(renamed, chunkRowBytes)
	if err != nil {
		t.Fatal(err)
	}
	verdict.addGrowth(growths)
	var report bytes.Buffer
	if err := writeContinuationVerdict(&report, verdict); err != nil {
		t.Fatal(err)
	}
	lastLine := report.String()[strings.LastIndex(strings.TrimSpace(report.String()), "\n")+1:]
	if verdict.Passed || !strings.HasPrefix(lastLine, "continuation-judge: FAIL") || !strings.Contains(report.String(), "11 key rows") {
		t.Errorf("a run whose groups pass and whose last page reads the prefix judges as:\n%s\nwant a failed verdict that names the growth", report.String())
	}
}

// TestTheContinuationJudgeHoldsEachFilteredGroupOfMoreThanAPage holds addFilteredGroups to the
// check's rule for the filtered groups: a group whose list holds more keys than a page passes
// only within the read limits, with every first page answered and each that answered more keys
// than a page making a continuation; a group whose first pages answered two totals fails, naming
// both, though its other answers pass; a group that left a first page unanswered fails, however
// few keys it read; a group
// whose list fits one page is shown and judged by nothing but its total; a group of a time window
// passes only where the same request without continuation=true answered its total, and fails where
// that read answered another total or none, also for a list that fits one page; a group with a
// first page answered another status than 200 fails, naming its status counts, also one whose
// answers were all refused and so read no key; a group whose lines miss an answered first page
// fails, naming its lines and its pages, whether it holds 49 lines of 50, one of 50 or none of a
// list that fits one page, and so does a group with a line more than it sent, while a page its
// client gave up on may have one line or none; and the groups' lines and their reads without
// continuation=true leave the count of lines outside the groups.
func TestTheContinuationJudgeHoldsEachFilteredGroupOfMoreThanAPage(t *testing.T) {
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	answered := func(form string, ms func(int) int, statuses ...string) string {
		var b strings.Builder
		for i, status := range statuses {
			b.WriteString(withFields(template, map[string]string{"user_agent": continuationAgent + form, "elapsed_ms": strconv.Itoa(ms(i)), "status": status}) + "\n")
		}
		return b.String()
	}
	lines := func(form string, n int, ms func(int) int) string {
		return answered(form, ms, slices.Repeat([]string{"200"}, n)...)
	}
	fast := func(i int) int { return 40 + i%30 }
	slow := func(i int) int { return map[bool]int{true: 320, false: 60}[i >= 45] }
	refused := slices.Repeat([]string{"500"}, 50)
	twoNotFound := append(slices.Repeat([]string{"200"}, 48), "404", "404")
	log := lines("filtered-issues-status-open", 50, fast) + lines("filtered-issues-status-label", 50, slow) +
		lines("filtered-issues-status-advances", 50, fast) + lines("filtered-limited-priority-none", 1, fast) +
		lines("filtered-project-status-route-no-holder", 50, slow) +
		lines("filtered-issues-status-updated", 50, fast) + lines("total-filtered-issues-status-updated", 1, slow) +
		lines("filtered-issues-rank-updated", 50, fast) + lines("total-filtered-issues-rank-updated", 1, fast) +
		lines("filtered-project-status-closed10-label", 50, fast) + lines("total-filtered-project-status-closed10-label", 1, fast) +
		lines("filtered-project-rank-closed10-label", 50, fast) +
		answered("filtered-issues-status-priority-none", fast, refused...) + answered("filtered-project-status-label", fast, twoNotFound...) +
		lines("filtered-issues-status-priority", 49, fast) + lines("filtered-issues-rank-open", 1, fast) +
		lines("filtered-project-rank-open", 51, fast) + lines("filtered-issues-rank-priority-none", 7, fast) +
		lines("filtered-project-rank-label", 50, fast)
	total := func(n int) *int { return &n }
	groups := []continuationFilteredGroup{
		{Form: "filtered-issues-status-open", Keys: 51_099, Sent: 50, Continuations: 50},
		{Form: "filtered-issues-status-label", Keys: 7_661, Sent: 50, Continuations: 50},
		{Form: "filtered-issues-status-advances", Keys: 39_405, Sent: 50, Continuations: 49, Unlinked: 1},
		{Form: "filtered-limited-priority-none", Sent: 2, Unanswered: 2},
		{Form: "filtered-project-status-route-no-holder", Keys: 233, Sent: 50},
		{Form: "filtered-issues-status-updated", Keys: 160_597, Sent: 50, Continuations: 50, PlainTotal: total(160_597)},
		{Form: "filtered-issues-rank-updated", Keys: 160_597, Sent: 50, Continuations: 50, PlainTotal: total(160_596)},
		{Form: "filtered-project-status-closed10-label", Keys: 120, Sent: 50, PlainTotal: total(121)},
		{Form: "filtered-project-rank-closed10-label", Keys: 120, Sent: 50, PlainUnread: "no answer within 2m0s"},
		{Form: "filtered-issues-status-priority-none", Sent: 50},
		{Form: "filtered-project-status-label", Keys: 120, Sent: 50},
		{Form: "filtered-issues-status-priority", Keys: 51_000, Sent: 50, Continuations: 50},
		{Form: "filtered-issues-rank-open", Keys: 51_099, Sent: 50, Continuations: 50},
		{Form: "filtered-project-status-open", Keys: 120, Sent: 50},
		{Form: "filtered-project-rank-open", Keys: 6_000, Sent: 50, Continuations: 50},
		{Form: "filtered-limited-priority", Sent: 2, Unanswered: 2},
		{Form: "filtered-issues-rank-priority-none", Sent: 10, Unanswered: 2, Continuations: 8, Keys: 40_000},
		{Form: "filtered-project-rank-label", Keys: 251, Totals: []int{250, 251}, Sent: 50, Continuations: 25},
	}
	verdict, err := judgeContinuationLines(judgedLines(t, log), continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Outside["filtered-issues-status-open"] != 50 {
		t.Fatalf("before the filtered groups are added, %d of the open group's lines are outside the groups, want 50", verdict.Outside["filtered-issues-status-open"])
	}
	verdict.addFilteredGroups(judgedLines(t, log), groups)
	for form, want := range map[string]string{
		"filtered-issues-status-label":           "p95 320 ms",
		"filtered-issues-status-advances":        "1 of its first pages answered more keys than a page and made no continuation",
		"filtered-project-rank-label":            "its first pages answer 2 totals: 250, 251",
		"filtered-limited-priority-none":         "2 of its first pages did not answer within 2m0s",
		"filtered-issues-rank-updated":           "its first pages answer a total of 160597 and the same request without continuation=true 160596",
		"filtered-project-status-closed10-label": "its first pages answer a total of 120 and the same request without continuation=true 121",
		"filtered-project-rank-closed10-label":   "its request without continuation=true gave no total: no answer within 2m0s",
		"filtered-issues-status-priority-none":   "50 of its 50 first pages answered a status other than 200: 50 of status 500",
		"filtered-project-status-label":          "2 of its 50 first pages answered a status other than 200: 2 of status 404",
		"filtered-issues-status-priority":        "access lines: 49 for its 50 first pages sent, 50 of them answered",
		"filtered-issues-rank-open":              "access lines: 1 for its 50 first pages sent, 50 of them answered",
		"filtered-project-status-open":           "access lines: 0 for its 50 first pages sent, 50 of them answered",
		"filtered-project-rank-open":             "access lines: 51 for its 50 first pages sent, 50 of them answered",
		"filtered-issues-rank-priority-none":     "access lines: 7 for its 10 first pages sent, 8 of them answered",
	} {
		if group := continuationGroupOf(t, verdict, form); !strings.Contains(strings.Join(group.Failures, "; "), want) {
			t.Errorf("the group %s fails with %v, want a failure naming %q", form, group.Failures, want)
		}
	}
	for _, form := range []string{"filtered-issues-status-open", "filtered-project-status-route-no-holder", "filtered-issues-status-updated"} {
		if group := continuationGroupOf(t, verdict, form); len(group.Failures) > 0 {
			t.Errorf("the group %s fails with %v, want a pass", form, group.Failures)
		}
	}
	for _, form := range []string{"filtered-limited-priority-none", "filtered-limited-priority"} {
		if failures := strings.Join(continuationGroupOf(t, verdict, form).Failures, "; "); strings.Contains(failures, "access lines") {
			t.Errorf("the group %s, whose two first pages the client gave up on, fails with %s, want no failure of its lines: such a page has one line or none", form, failures)
		}
	}
	if want := "filtered-issues-status-priority-none: 50 of its 50 first pages answered a status other than 200: 50 of status 500"; !slices.Contains(verdict.failures(), want) {
		t.Errorf("the verdict's failures %v do not name the refused group %q", verdict.failures(), want)
	}
	if len(verdict.Outside) > 0 {
		t.Errorf("the filtered groups' lines are still counted outside the groups: %v", verdict.Outside)
	}
}

// TestTheContinuationFilteredGroupKeepsEachTotalItsFirstPagesAnswered holds sendFilteredGroup
// over the fake Dispatch of the lists, where a group's first 48 first pages answer a list of 600
// issues, two of them with no continuation, and its last two a list of one page: the group keeps
// both totals, the larger as its keys, and the two first pages that answered more keys than a page
// and made no continuation; the judge then fails it for both, and holds it to the read limits,
// where its last answer's total alone would have judged it a list of one page.
func TestTheContinuationFilteredGroupKeepsEachTotalItsFirstPagesAnswered(t *testing.T) {
	const form = "filtered-issues-status-label"
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600})
	fake.unlinked = map[string]int{form: 2}
	fake.shrinks = map[string]int{form: 48}
	var calls []string
	cost := issuesCost(t, &fakeWindowDB{calls: &calls, pages: []relationVisibility{{Pages: 10_000, AllVisible: 9_950}}}, fake)
	plan := filteredPlan{form, filteredTarget(continuationIssues, "status", continuationFilter{Name: "label", Query: "label=api"}), "person-0", cost.client, false}
	if err := cost.sendFilteredGroup(context.Background(), plan); err != nil {
		t.Fatalf("the filtered group failed: %v", err)
	}
	g := cost.summary.FilteredGroups[0]
	if g.Keys != 600 || !slices.Equal(g.Totals, []int{250, 600}) || g.Sent != 50 || g.Continuations != 46 || g.Unlinked != 2 {
		t.Errorf("the group kept %+v, want keys 600, totals 250 and 600, 50 sent, 46 continuations and 2 unlinked", g)
	}

	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	var log strings.Builder
	for i := range continuationFilteredRequests {
		log.WriteString(withFields(template, map[string]string{"user_agent": continuationAgent + form, "elapsed_ms": strconv.Itoa(map[bool]int{true: 320, false: 60}[i >= 45]), "status": "200"}) + "\n")
	}
	verdict, err := judgeContinuationLines(nil, continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	verdict.addFilteredGroups(judgedLines(t, log.String()), []continuationFilteredGroup{g})
	failures := strings.Join(continuationGroupOf(t, verdict, form).Failures, "; ")
	for _, want := range []string{"its first pages answer 2 totals: 250, 600", "2 of its first pages answered more keys than a page and made no continuation", "p95 320 ms"} {
		if !strings.Contains(failures, want) {
			t.Errorf("the group fails with %q, want a failure naming %q", failures, want)
		}
	}
}

// TestTheContinuationJudgeHoldsIssueListTimesToOneRowForEachIssue holds requireIssueListTimes to
// Dispatch's rule for a table: a verdict passes where each reading of issue_list_times holds one row
// for each issue, and fails, naming the reading, where one holds a row fewer or more.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationJudgeHoldsIssueListTimesToOneRowForEachIssue(t *testing.T) {
	kept := []issueListTimesReading{{At: "at the preflight", Rows: 178_440, Issues: 178_440}, {At: "after the measurements", Rows: 178_440, Issues: 178_440}}
	var passing continuationVerdict
	passing.requireIssueListTimes(kept)
	if !passing.Passed || len(passing.Failures) > 0 {
		t.Errorf("a verdict over readings of one row for each issue holds %+v, want a pass", passing)
	}
	for _, rows := range []int64{178_439, 178_441} {
		var v continuationVerdict
		v.requireIssueListTimes([]issueListTimesReading{kept[0], {At: "after the measurements", Rows: rows, Issues: 178_440}})
		if want := fmt.Sprintf("issue_list_times held %d rows for 178440 issues after the measurements", rows); v.Passed || !slices.Contains(v.failures(), want) {
			t.Errorf("a verdict over a reading of %d rows for 178,440 issues holds %+v, want a failure %q", rows, v, want)
		}
	}
}

// scriptedQuietGate is a quiet gate over a fake reader and a fake clock that starts at start: each
// read answers the next entry of reads, the statements it saw active (none for a quiet read), and
// the last entry again once they run out; each sleep moves the clock on and returns at once. Its
// lines go to out.
func scriptedQuietGate(start time.Time, bound time.Duration, reads [][]string, out io.Writer) *quietGate {
	clock, n := start, 0
	return &quietGate{
		read: func(context.Context) ([]string, error) {
			r := reads[min(n, len(reads)-1)]
			n++
			return r, nil
		},
		now:   func() time.Time { return clock },
		sleep: func(_ context.Context, d time.Duration) bool { clock = clock.Add(d); return true },
		out:   out,
		bound: bound,
	}
}

// scriptReads is n reads that each see the statements active, or n quiet reads where it names none.
func scriptReads(n int, active ...string) [][]string {
	reads := make([][]string, n)
	for i := range reads {
		reads[i] = active
	}
	return reads
}

// linesNaming is the lines of out that name phase.
func linesNaming(out, phase string) []string {
	var named []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, phase) {
			named = append(named, strings.TrimSpace(line))
		}
	}
	return named
}

// TestTheContinuationCostWaitsForAQuietDatabase holds the cost run's quiet gate (quietGate) over a
// fake reader of the database's active backends and a fake clock: the first wait, before the
// first timed request, ends at the 30th consecutive read that sees no backend active, a read that
// sees one restarting the count, and records when it started, how long it took and the last
// active statements it saw; a later wait ends at the 5th consecutive quiet read; while it waits it
// says so at most once a minute; a database still busy once the run's waits together reach the
// bound ends the wait with an error that is no verdict (the harness failure continuation-run.sh
// maps to 4), naming the phase, the bound and the statements still active; and summary.json and
// report.md name every wait.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationCostWaitsForAQuietDatabase(t *testing.T) {
	const (
		feed  = "with written as materialized (select s.session_id, s.issue_key from session_issues"
		drift = "select i.key from issues i where i.tasks_version is distinct from"
	)
	start := time.Date(2026, 12, 4, 7, 8, 38, 0, time.UTC)
	// Three minutes of the feed read, ten quiet reads, one read of the drift reconcile (the 191st,
	// 190 s in), then quiet: the 30th quiet read after it is the 221st, 220 s in.
	busyThenQuiet := slices.Concat(scriptReads(180, feed), scriptReads(10), scriptReads(1, drift), scriptReads(30))
	var said bytes.Buffer
	gate := scriptedQuietGate(start, defaultQuietWait, slices.Concat(busyThenQuiet, scriptReads(5)), &said)
	ctx := context.Background()
	at, err := gate.wait(ctx, "first-issues")
	if err != nil {
		t.Fatal(err)
	}
	first, lastActive := gate.waits[0], start.Add(190*time.Second)
	if want := start.Add(220 * time.Second); !at.Equal(want) || first.Phase != "first-issues" || first.Window != 30 || first.Reads != 221 ||
		first.Seconds != 220 || !first.Quiet || !first.Started.Equal(start) || !slices.Equal(first.LastActive, []string{drift}) ||
		first.LastActiveAt == nil || !first.LastActiveAt.Equal(lastActive) {
		t.Errorf("the first wait went quiet at %s as %+v, want at %s after 221 reads, 30 of them quiet in a row once the drift reconcile's read at %s restarted the count",
			at, first, want, lastActive)
	}
	at, err = gate.wait(ctx, "second-issues")
	if err != nil {
		t.Fatal(err)
	}
	if later := gate.waits[1]; !at.Equal(start.Add(224*time.Second)) || later.Window != 5 || later.Reads != 5 || later.Seconds != 4 || !later.Quiet || later.LastActive != nil {
		t.Errorf("a later wait on a quiet database went quiet at %s as %+v, want at its 5th read, 4 s after it started", at, later)
	}
	lines := linesNaming(said.String(), "first-issues")
	if len(lines) < 2 || len(lines) > 1+220/60+1 || !strings.Contains(lines[0], feed) || !strings.Contains(lines[len(lines)-1], drift) {
		t.Errorf("the first wait of 220 s said:\n%s\nwant a line as it starts naming the feed read, at most one a minute after it, and a last line naming the drift reconcile",
			strings.Join(lines, "\n"))
	}

	var bounded bytes.Buffer
	busy := scriptedQuietGate(start, 10*time.Minute, slices.Concat(busyThenQuiet, scriptReads(1, feed, drift)), &bounded)
	if _, err := busy.wait(ctx, "first-issues"); err != nil {
		t.Fatal(err)
	}
	_, err = busy.wait(ctx, "second-issues")
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "second-issues") || !strings.Contains(err.Error(), "600 s") ||
		!strings.Contains(err.Error(), feed) || !strings.Contains(err.Error(), drift) {
		t.Errorf("a database still busy once the waits reach 600 s ends the wait with %v, want a harness failure, no verdict, naming the phase, the bound and the statements still active", err)
	}
	failed := busy.waits[1]
	if failed.Quiet || failed.Reads != 381 || failed.Seconds != 380 || !slices.Equal(failed.LastActive, []string{feed, drift}) {
		t.Errorf("the wait that reached the bound is recorded as %+v, want not quiet after 381 reads in the 380 s the first wait's 220 s left of 600 s", failed)
	}
	if lines := linesNaming(bounded.String(), "second-issues"); len(lines) == 0 || len(lines) > 1+380/60 {
		t.Errorf("the wait of 380 s that reached the bound said:\n%s\nwant a line as it starts and at most one a minute after it", strings.Join(lines, "\n"))
	}

	cost := &continuationCost{out: t.TempDir(), summary: continuationCostSummary{Started: start, BaseURL: "http://127.0.0.1:8080", Caller: "person-0",
		QuietWaitBoundSeconds: int64(defaultQuietWait / time.Second), QuietWaits: slices.Concat(gate.waits, busy.waits[1:])}}
	if err := cost.writeSummary("quiet-second-issues"); err != nil {
		t.Fatal(err)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	if w := summary.QuietWaits; len(w) != 3 || w[0].Phase != "first-issues" || !w[0].Started.Equal(start) || w[0].Seconds != 220 ||
		!slices.Equal(w[0].LastActive, []string{drift}) || w[1].Phase != "second-issues" || !w[1].Quiet || w[2].Quiet || !slices.Equal(w[2].LastActive, []string{feed, drift}) ||
		summary.QuietWaitBoundSeconds != 2700 {
		t.Errorf("summary.json holds the waits %+v under a bound of %d s, want the three waits as they were made under 2700 s", w, summary.QuietWaitBoundSeconds)
	}
	report := string(readCostOutput(t, cost, "report.md"))
	for _, want := range []string{"| first-issues | " + start.Format(time.RFC3339) + " | 220.0 | 221 | 30 | quiet |", drift, lastActive.Format(time.RFC3339),
		"| second-issues | " + start.Add(220*time.Second).Format(time.RFC3339) + " | 4.0 | 5 | 5 | quiet |", "| 380.0 | 381 | 5 | not quiet |", feed, "2700 s"} {
		if !strings.Contains(report, want) {
			t.Errorf("report.md names no %q:\n%s", want, report)
		}
	}
}

// readCostOutput reads the file name of the cost run's directory, failing the test on an error.
func readCostOutput(t *testing.T, r *continuationCost, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.out, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestTheContinuationPhasesWaitForAQuietDatabaseInsideTheirContinuationsLife holds the timed phases
// (timeContinuationList) to their quiet gate over the fake Dispatch of the two lists: each list's
// first, second and last pages start only once the gate has answered for that phase, in that
// order; where it answers that the database went quiet too late in the life of the continuations
// the second pages read (continuationPhaseReserve or less before the first of them expires), 200
// fresh continuations are made (fresh-first-<list>, outside the timed groups) and the gate waited
// on again, and the second pages read those fresh continuations alone; where it does so for the
// last pages, the list is walked again and the last pages read the new walk's continuation; each
// list names the phases whose continuations were made again; and each timed group keeps exactly
// 200 requests.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationPhasesWaitForAQuietDatabaseInsideTheirContinuationsLife(t *testing.T) {
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 500})
	server := httptest.NewServer(fake)
	defer server.Close()
	client := newContinuationClient(server.URL, "test-bearer-not-a-secret")
	var phases []string
	late := map[string]bool{"second-issues": true, "last-project": true}
	quiet := func(_ context.Context, phase string) (time.Time, error) {
		phases = append(phases, phase)
		if late[phase] {
			late[phase] = false
			// Quiet only once the continuations the phase reads have run their life.
			return time.Now().Add(continuation.Life), nil
		}
		return time.Now(), nil
	}
	ctx := context.Background()
	renewed := map[string][]string{}
	for _, list := range []continuationList{continuationIssues, newContinuationProjectList("P01")} {
		timed, err := timeContinuationList(ctx, client, list, nil, quiet, nil)
		if err != nil {
			t.Fatalf("the timed phases of %s: %v", list.Name, err)
		}
		renewed[list.Name] = timed.Renewed
	}
	if want := []string{"first-issues", "second-issues", "second-issues", "last-issues", "first-project", "second-project", "last-project", "last-project"}; !slices.Equal(phases, want) {
		t.Errorf("the phases waited for a quiet database in the order %v, want %v", phases, want)
	}
	if !slices.Equal(renewed["issues"], []string{"second-issues"}) || !slices.Equal(renewed["project"], []string{"last-project"}) {
		t.Errorf("the lists name the phases %v as renewed, want second-issues of issues and last-project of project", renewed)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := map[string]int{
		"first-issues": 200, "fresh-first-issues": 200, "second-issues": 200, "walk-issues": 3, "last-issues": 200,
		"first-project": 200, "second-project": 200, "walk-project": 4, "last-project": 200,
	}
	if !maps.Equal(fake.forms, want) {
		t.Errorf("the requests by form are %v, want %v", fake.forms, want)
	}
	for _, id := range fake.ids["second-issues"] {
		if !slices.Contains(fake.ids["fresh-first-issues"], id) {
			t.Fatalf("a second page of issues read the continuation %d, which no fresh first page made (%v)", id, fake.ids["fresh-first-issues"])
		}
	}
	walks := fake.ids["walk-project"]
	if again := walks[len(walks)-1]; walks[0] == again || slices.ContainsFunc(fake.ids["last-project"], func(id int) bool { return id != again }) {
		t.Errorf("the last pages of project read the continuations %v, want the second walk's %d alone (the walks read %v)", fake.ids["last-project"], again, walks)
	}
}

// fakeWindowDB is a fake of the database calls the cost run makes: each visibleCounts, largest,
// boundary, counters, issuesPages, exec and autovacuum call is recorded in calls in the order it
// ran (a statement exec runs as exec: and the statement), beside the fake server's requests. visibleCounts answers counts and largest size. boundary returns the current
// boundary and moves it on every second read (one poll after the start read of a try). counters
// answers the phase's reading of the try's scripted window (with opened as its boundary_us, so the
// window opens cleanly) twice in a row, so settle settles on its second read. issuesPages and
// autovacuum answer the entries of pages and autovacuums in turn, the last again once they run
// out. exec answers dirtied rows for the
// dirty statement, and fails a statement that has an entry in execErrs with it. wal records its
// label and answers walBytes, which grows by fakeWALStep on each read. sizes answers an empty
// reading.
type fakeWindowDB struct {
	costDatabase
	mu              sync.Mutex
	calls           *[]string
	counts          []continuationProjectCount
	size            continuationSize
	windows         []counterWindow
	boundaryValue   int64
	boundaryReads   int
	pages           []relationVisibility
	pagesReads      int
	dirtied         int64
	execErrs        map[string]error
	autovacuums     []autovacuumReading
	autovacuumReads int
	walBytes        int64
}

func (f *fakeWindowDB) record(call string) {
	f.mu.Lock()
	*f.calls = append(*f.calls, call)
	f.mu.Unlock()
}

// fakeWALStep is the WAL bytes the fake database adds between two reads of pg_stat_wal.
const fakeWALStep = 819_200

func (f *fakeWindowDB) wal(_ context.Context, at string) (walReading, error) {
	f.record("wal:" + at)
	f.walBytes += fakeWALStep
	return walReading{At: at, WALBytes: f.walBytes}, nil
}

func (f *fakeWindowDB) visibleCounts(context.Context, string) ([]continuationProjectCount, error) {
	f.record("visible-counts")
	return f.counts, nil
}

func (f *fakeWindowDB) largest(context.Context) (continuationSize, error) {
	f.record("largest")
	return f.size, nil
}

func (f *fakeWindowDB) sizes(_ context.Context, sent int) (continuationSizes, error) {
	return continuationSizes{Sent: sent}, nil
}

func (f *fakeWindowDB) boundary(context.Context) (int64, error) {
	f.record("boundary")
	f.boundaryReads++
	if f.boundaryReads%2 == 0 {
		f.boundaryValue += 60_000_000
	}
	return f.boundaryValue, nil
}

func (f *fakeWindowDB) counters(_ context.Context, window string, try int, phase string, read int, opened int64) (counterReading, error) {
	f.record(fmt.Sprintf("counters:%d:%s:%d", try, phase, read))
	w := f.windows[min(try-1, len(f.windows)-1)]
	src := w.Before[len(w.Before)-1]
	if phase == "after" {
		src = w.After[len(w.After)-1]
	}
	return counterReading{
		Window: window, Try: try, Phase: phase, Read: read, OpenedUs: opened, BoundaryUs: opened,
		LeaseHeld: src.LeaseHeld, Tables: maps.Clone(src.Tables),
	}, nil
}

func (f *fakeWindowDB) issuesPages(context.Context) (relationVisibility, error) {
	f.record("issues-pages")
	pages := f.pages[min(f.pagesReads, len(f.pages)-1)]
	f.pagesReads++
	return pages, nil
}

func (f *fakeWindowDB) exec(_ context.Context, statement string) (int64, error) {
	f.record("exec:" + statement)
	if err := f.execErrs[statement]; err != nil {
		return 0, err
	}
	if statement == continuationDirtyStatement {
		return f.dirtied, nil
	}
	return 0, nil
}

func (f *fakeWindowDB) autovacuum(context.Context) (autovacuumReading, error) {
	f.record("autovacuum")
	reading := f.autovacuums[min(f.autovacuumReads, len(f.autovacuums)-1)]
	f.autovacuumReads++
	return reading, nil
}

// issueListTimes answers one row of issue_list_times for each issue the fake's projects hold, 64
// bytes each.
func (f *fakeWindowDB) issueListTimes(_ context.Context, at string) (issueListTimesReading, error) {
	var issues int64
	for _, c := range f.counts {
		issues += int64(c.Issues)
	}
	return issueListTimesReading{At: at, Rows: issues, Issues: issues, Bytes: 64 * issues}, nil
}

func (f *fakeWindowDB) filterValues(context.Context) (continuationFilterValues, error) {
	f.record("filter values")
	at := func(day int) time.Time { return time.Date(2026, 6, day, 6, 49, 58, 0, time.UTC) }
	return continuationFilterValues{
		Label:      "api",
		Updated:    []time.Time{at(9), at(10), at(11)},
		Closed:     []time.Time{at(1), at(2), at(3)},
		Priorities: []string{"priority-01", "priority-02"},
	}, nil
}

// TestTheContinuationWindowVacuumsBeforeEachTryAndRefusesAVacuumInIt holds measureWindow over a
// fake database and a fake server: it turns autovacuum off on the two continuation tables before
// its first try and back on after its last; at the start of each try and before waiting for a
// maintenance pass's boundary or reading the baseline counters, the run vacuums and analyzes the
// two continuation tables once; a try whose window still sees a vacuum of either table end is
// measured again, keeping the guard, and the next clean try answers its page read while
// table-counters.tsv keeps every try's readings; a vacuum failure ends the window at once as a
// harness failure (not errContinuationVerdict) naming the vacuum, before any boundary read or
// request, and still puts autovacuum back on, naming that failure too where it fails; and a window
// that measured its request but could not put autovacuum back on is a harness failure naming that.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationWindowVacuumsBeforeEachTryAndRefusesAVacuumInIt(t *testing.T) {
	fixtures := counterFixture(t)
	wantRead := measured(t, fixtures["second"])
	vacuumInWindow := cloneWindow(fixtures["second"])
	afterKeys := vacuumInWindow.After[len(vacuumInWindow.After)-1].Tables[keysTable]
	afterKeys.Vacuums++
	vacuumInWindow.After[len(vacuumInWindow.After)-1].Tables[keysTable] = afterKeys

	var calls []string
	db := &fakeWindowDB{
		calls:         &calls,
		windows:       []counterWindow{vacuumInWindow, fixtures["second"]},
		boundaryValue: 1_796_361_240_000_000,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		db.record("request:" + r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[{"key":"P01-1"}],"total":1}`)
	}))
	defer server.Close()

	cost := &continuationCost{
		client: newContinuationClient(server.URL, "test-bearer-not-a-secret"),
		db:     db,
		sleep:  func(time.Duration) {},
		out:    t.TempDir(),
	}
	read, again, err := cost.measureWindow(context.Background(), "measure-last-project", "/api/v2/projects/P01/issues?limit=250&page_token=tok")
	if err != nil {
		t.Fatalf("measureWindow failed: %v", err)
	}
	if read != wantRead {
		t.Errorf("measureWindow read %+v, want %+v", read, wantRead)
	}
	if len(again) != 1 || !strings.Contains(again[0], "vacuum") || !strings.Contains(again[0], keysTable) {
		t.Errorf("measureWindow repeated for %v, want try 1 refused for a vacuum of %s", again, keysTable)
	}
	wantCalls := []string{
		"exec:" + continuationTablesAutovacuumOffStatement,
		callVacuum, "boundary", "boundary",
		"counters:1:before:1", "counters:1:before:2",
		"request:" + continuationAgent + "measure-last-project",
		"counters:1:after:1", "counters:1:after:2",
		callVacuum, "boundary", "boundary",
		"counters:2:before:1", "counters:2:before:2",
		"request:" + continuationAgent + "measure-last-project",
		"counters:2:after:1", "counters:2:after:2",
		"exec:" + continuationTablesAutovacuumResetStatement,
	}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("the window ran %v, want %v", calls, wantCalls)
	}
	readings, err := readCounterReadings(bytes.NewReader(readCostOutput(t, cost, "table-counters.tsv")))
	if err != nil {
		t.Fatal(err)
	}
	if got := counterWindows(readings); len(got) != 2 || got[0].Try != 1 || got[1].Try != 2 {
		t.Errorf("table-counters.tsv holds %d windows (%+v), want tries 1 and 2", len(got), got)
	}

	var failCalls []string
	failDB := &fakeWindowDB{
		calls:   &failCalls,
		windows: []counterWindow{fixtures["second"]},
		execErrs: map[string]error{
			continuationVacuumStatement:                errors.New("permission denied"),
			continuationTablesAutovacuumResetStatement: errors.New("connection reset"),
		},
		boundaryValue: 1_796_361_240_000_000,
	}
	failCost := &continuationCost{
		client: newContinuationClient(server.URL, "test-bearer-not-a-secret"),
		db:     failDB,
		sleep:  func(time.Duration) {},
		out:    t.TempDir(),
	}
	_, _, err = failCost.measureWindow(context.Background(), "measure-last-project", "/api/v2/projects/P01/issues?limit=250&page_token=tok")
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "vacuum") || !strings.Contains(err.Error(), "permission denied") ||
		!strings.Contains(err.Error(), "autovacuum back on") || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("a failing vacuum and a failing reset ended measureWindow with %v, want a harness failure (no verdict) naming both and their causes", err)
	}
	if !slices.Equal(failCalls, []string{"exec:" + continuationTablesAutovacuumOffStatement, callVacuum, "exec:" + continuationTablesAutovacuumResetStatement}) {
		t.Errorf("after a failing vacuum the window ran %v, want nothing after vacuum but autovacuum put back on", failCalls)
	}

	var resetCalls []string
	resetCost := &continuationCost{
		client: newContinuationClient(server.URL, "test-bearer-not-a-secret"),
		db: &fakeWindowDB{
			calls:         &resetCalls,
			windows:       []counterWindow{fixtures["second"]},
			execErrs:      map[string]error{continuationTablesAutovacuumResetStatement: errors.New("lock timeout")},
			boundaryValue: 1_796_361_240_000_000,
		},
		sleep: func(time.Duration) {},
		out:   t.TempDir(),
	}
	read, _, err = resetCost.measureWindow(context.Background(), "measure-last-project", "/api/v2/projects/P01/issues?limit=250&page_token=tok")
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "autovacuum back on") || !strings.Contains(err.Error(), "lock timeout") || read != (pageRead{}) {
		t.Errorf("a window that could not put autovacuum back on answered %+v and %v, want no read and a harness failure naming the reset and its cause", read, err)
	}
}

// issuesCost is a cost run over db, a scripted quiet gate whose reads all see a quiet database and
// fake, the fake Dispatch of the lists. db records each read of the gate as quiet-read and each
// request of the server as request:<form>, beside its own calls. The gate's clock starts now,
// since the timed phases hold the time it answers to the real time their continuations were made,
// and each sleep of the gate or of the wait for an autovacuum moves it on.
func issuesCost(t *testing.T, db *fakeWindowDB, fake *fakeContinuationLists) *continuationCost {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		db.record("request:" + strings.TrimPrefix(r.Header.Get("User-Agent"), continuationAgent))
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	start := time.Now()
	gate := scriptedQuietGate(start, defaultQuietWait, scriptReads(1), io.Discard)
	read := gate.read
	gate.read = func(ctx context.Context) ([]string, error) {
		db.record("quiet-read")
		return read(ctx)
	}
	return &continuationCost{
		client: newContinuationClient(server.URL, "test-bearer-not-a-secret"), db: db, gate: gate, sleep: func(time.Duration) {}, out: t.TempDir(),
		summary: continuationCostSummary{Started: start.UTC(), BaseURL: server.URL, Caller: "person-0", QuietWaitBoundSeconds: int64(defaultQuietWait / time.Second)},
	}
}

// callRuns is calls with each run of one call that repeats written once as call×count.
func callRuns(calls []string) []string {
	var runs []string
	for i := 0; i < len(calls); {
		n := 1
		for i+n < len(calls) && calls[i+n] == calls[i] {
			n++
		}
		if n > 1 {
			runs = append(runs, fmt.Sprintf("%s×%d", calls[i], n))
		} else {
			runs = append(runs, calls[i])
		}
		i += n
	}
	return runs
}

// TestTheContinuationPhasesReadTheIssuesPagesRightAfterTheirFirstWait holds the first-page phase
// of each list (timeContinuationList over the cost run's quiet gate and readIssuesPages, the fake
// database and the fake Dispatch of the two lists): once the run's wait for a quiet database has
// ended, 30 quiet reads for the first phase and 5 for each later one, and before the phase's first
// request, the run reads relpages and relallvisible of issues, once for first-issues and once for
// first-project and for no later phase and no other request; and summary.json keeps each reading
// under its phase, with no run of any vacuum, and report.md says each in one line.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationPhasesReadTheIssuesPagesRightAfterTheirFirstWait(t *testing.T) {
	var calls []string
	db := &fakeWindowDB{calls: &calls, pages: []relationVisibility{{Pages: 15_000, AllVisible: 412}, {Pages: 15_012, AllVisible: 15_008}}}
	cost := issuesCost(t, db, newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 500}))
	ctx := context.Background()
	for _, list := range []continuationList{continuationIssues, newContinuationProjectList("P01")} {
		if _, err := timeContinuationList(ctx, cost.client, list, nil, cost.quiet, cost.readIssuesPages); err != nil {
			t.Fatalf("the timed phases of %s: %v", list.Name, err)
		}
	}
	want := []string{
		"quiet-read×30", "issues-pages", "request:first-issues×200", "quiet-read×5", "request:second-issues×200", "request:walk-issues×3", "quiet-read×5", "request:last-issues×200",
		"quiet-read×5", "issues-pages", "request:first-project×200", "quiet-read×5", "request:second-project×200", "request:walk-project×2", "quiet-read×5", "request:last-project×200",
	}
	if got := callRuns(calls); !slices.Equal(got, want) {
		t.Errorf("the timed phases ran %v, want %v: one reading of issues' pages after the wait of each first-page phase and before its first request", got, want)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	wantReadings := []issuesVisibility{
		{Phase: "first-issues", relationVisibility: relationVisibility{Pages: 15_000, AllVisible: 412}},
		{Phase: "first-project", relationVisibility: relationVisibility{Pages: 15_012, AllVisible: 15_008}},
	}
	if !slices.Equal(summary.IssuesVisibility, wantReadings) {
		t.Errorf("summary.json holds issues_visibility %+v, want %+v", summary.IssuesVisibility, wantReadings)
	}
	report := string(readCostOutput(t, cost, "report.md"))
	for _, want := range []string{"Before `first-issues`, `issues` held 15000 pages (`relpages`), 412 of them all-visible (`relallvisible`): 97.25% (14588 of 15000 pages) not all-visible.",
		"Before `first-project`, `issues` held 15012 pages (`relpages`), 15008 of them all-visible (`relallvisible`): 0.03% (4 of 15012 pages) not all-visible."} {
		if !strings.Contains(report, want) {
			t.Errorf("report.md names no %q:\n%s", want, report)
		}
	}
	if n := strings.Count(report, "Before `first-"); n != 2 {
		t.Errorf("report.md has %d lines of readings, want one for each of the two first-page phases", n)
	}
}

// dirtyScenario is a cost run on db and the fake Dispatch of totals that has made its first wait
// (a later group's wait, a dirty or a rank group's, is then a later one) and holds the reading of
// issues' pages at the start of first-issues, 10,000 pages of which 50 are not all-visible. It
// answers the run and the calls db has recorded since that wait.
func dirtyScenario(t *testing.T, db *fakeWindowDB, totals map[string]int) (*continuationCost, *[]string) {
	t.Helper()
	calls := new([]string)
	db.calls = calls
	cost := issuesCost(t, db, newFakeContinuationLists(totals))
	cost.summary.IssuesVisibility = []issuesVisibility{{Phase: "first-issues", relationVisibility: relationVisibility{Pages: 10_000, AllVisible: 9_950}}}
	if _, err := cost.quiet(context.Background(), "first-issues"); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	return cost, calls
}

// The calls of a dirty group, each statement on issues as the fake database records it.
var (
	callAutovacuumOff   = "exec:" + continuationAutovacuumOffStatement
	callDirty           = "exec:" + continuationDirtyStatement
	callAnalyze         = "exec:" + continuationAnalyzeIssuesStatement
	callAutovacuumReset = "exec:" + continuationAutovacuumResetStatement
	callLogAutovacuum   = "exec:" + continuationLogAutovacuumStatement
	callLogReset        = "exec:" + continuationLogAutovacuumResetStatement
	callVacuum          = "exec:" + continuationVacuumStatement
)

// TestTheContinuationDirtyGroupRunsBetweenAutovacuumOffAndItsReset holds a dirty group
// (continuationCost.dirtyGroup) over the fake database and the fake Dispatch: it turns autovacuum
// off on issues, dirties a tenth of the heap's pages, analyzes issues, reads and keeps the pages,
// waits through the gate (a later wait, 5 quiet reads), reads pg_stat_wal, sends 200 first pages
// as first-<list>-dirty10, reads pg_stat_wal again and puts autovacuum back, in that order and
// with no vacuum; the reading reaches summary.json with the rows dirtied and report.md in one
// line, and the WAL between the two readings reaches summary.json and report.md as the group's
// own; and autovacuum goes back when the group fails (its first pages answer no link), when a
// statement of it fails (the update, whose failure ends the group before any reading), and when
// the reset itself fails beside a failed group (both errors named), every one a harness failure,
// no verdict. A group that fails, or that is not the last, sets no log_autovacuum_min_duration and
// reads no autovacuum_count.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationDirtyGroupRunsBetweenAutovacuumOffAndItsReset(t *testing.T) {
	ctx := context.Background()
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 8_950}}
	cost, calls := dirtyScenario(t, &fakeWindowDB{pages: pages, dirtied: 1_000}, map[string]int{"/api/v2/issues": 600})
	if err := cost.dirtyGroup(ctx, continuationIssues, false); err != nil {
		t.Fatalf("a dirty group failed: %v", err)
	}
	walBefore, walAfter := "wal:before-first-issues-dirty10", "wal:after-first-issues-dirty10"
	want := []string{callAutovacuumOff, callDirty, callAnalyze, "issues-pages", "quiet-read×5", walBefore, "request:first-issues-dirty10×200", walAfter, callAutovacuumReset}
	if got := callRuns(*calls); !slices.Equal(got, want) {
		t.Errorf("the dirty group ran %v, want %v", got, want)
	}
	if waits := cost.gate.waits; len(waits) != 2 || waits[1].Phase != "first-issues-dirty10" || waits[1].Window != quietLaterReads || !waits[1].Quiet {
		t.Errorf("the gate's waits are %+v, want a later wait (5 quiet reads) before first-issues-dirty10", waits)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	wantReading := issuesVisibility{Phase: "first-issues-dirty10", relationVisibility: pages[0], RowsDirtied: 1_000}
	if got := summary.IssuesVisibility; len(got) != 2 || got[1] != wantReading || summary.IssuesAutovacuum != nil {
		t.Errorf("summary.json holds issues_visibility %+v and issues_autovacuum %+v, want the reading %+v after the first-issues one and no autovacuum wait", got, summary.IssuesAutovacuum, wantReading)
	}
	wantWAL := groupWAL{
		Phase:  "first-issues-dirty10",
		Before: walReading{At: "before-first-issues-dirty10", WALBytes: fakeWALStep},
		After:  walReading{At: "after-first-issues-dirty10", WALBytes: 2 * fakeWALStep},
		Bytes:  fakeWALStep,
		Made:   continuationRequests,
	}
	if got := summary.GroupWAL; len(got) != 1 || got[0] != wantWAL {
		t.Errorf("summary.json holds first_page_group_wal %+v, want the one group %+v", got, wantWAL)
	}
	report := string(readCostOutput(t, cost, "report.md"))
	for _, want := range []string{
		"Before `first-issues-dirty10`, once 1000 rows were updated, one on each of every tenth page, `issues` held 10000 pages (`relpages`), 8950 of them all-visible (`relallvisible`): 10.50% (1050 of 10000 pages) not all-visible.",
		fmt.Sprintf("| `first-issues-dirty10` | %d |", fakeWALStep),
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report.md names no %q:\n%s", want, report)
		}
	}

	// The group's first pages answer no link, so the group fails after its 200 requests; it is the
	// last group, and sets no log setting and reads no autovacuum_count.
	failed, failedCalls := dirtyScenario(t, &fakeWindowDB{pages: pages, dirtied: 1_000}, map[string]int{"/api/v2/issues": 100})
	err := failed.dirtyGroup(ctx, continuationIssues, true)
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "first-issues-dirty10") {
		t.Errorf("a dirty group whose first pages made no continuation ended with %v, want a harness failure naming its form", err)
	}
	if got, want := callRuns(*failedCalls), []string{callAutovacuumOff, callDirty, callAnalyze, "issues-pages", "quiet-read×5", walBefore, "request:first-issues-dirty10×200", callAutovacuumReset}; !slices.Equal(got, want) {
		t.Errorf("the failed dirty group ran %v, want %v: no WAL reading after the failed group, autovacuum put back, no setting of log_autovacuum_min_duration and no wait for an autovacuum", got, want)
	}

	statementDB := &fakeWindowDB{pages: pages, execErrs: map[string]error{continuationDirtyStatement: errors.New("deadlock detected")}}
	statementCost, statementCalls := dirtyScenario(t, statementDB, map[string]int{"/api/v2/issues": 600})
	err = statementCost.dirtyGroup(ctx, continuationIssues, false)
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "deadlock detected") || !strings.Contains(err.Error(), "update public.issues set last_seq = last_seq") {
		t.Errorf("a failing update ended the dirty group with %v, want a harness failure naming the statement and its cause", err)
	}
	if got, want := callRuns(*statementCalls), []string{callAutovacuumOff, callDirty, callAutovacuumReset}; !slices.Equal(got, want) {
		t.Errorf("after a failing update the dirty group ran %v, want %v", got, want)
	}

	resetDB := &fakeWindowDB{pages: pages, dirtied: 1_000, execErrs: map[string]error{continuationAutovacuumResetStatement: errors.New("permission denied for table issues")}}
	resetCost, _ := dirtyScenario(t, resetDB, map[string]int{"/api/v2/issues": 100})
	err = resetCost.dirtyGroup(ctx, continuationIssues, false)
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "first-issues-dirty10") || !strings.Contains(err.Error(), "permission denied for table issues") ||
		!strings.Contains(err.Error(), "reset (autovacuum_enabled)") {
		t.Errorf("a failed group and a failing reset ended the dirty group with %v, want both named", err)
	}
}

// TestTheContinuationDirtyGroupRefusesASharePastItsBounds holds the dirty group to the pages it
// dirtied, at least 9% and at most 12% of relpages, and to a reading of issues' pages that then
// holds at least 9% of them not all-visible (dirtyShareError): 900 and 1,200 dirtied of 10,000
// pass, 899 and 1,201 do not; 1,000 dirtied with 2,500 not all-visible, a heap that held pages
// not all-visible before the group, passes; 1,000 dirtied with 899 not all-visible does not, nor
// does a table with no pages; the error names what it read, the bounds and the share at the start
// of the list's first-page phase; and a dirty group that dirtied 500 of 10,000 pages ends as a
// harness failure, no verdict, after the reading is kept in summary.json and before any wait of
// the gate or any request, with autovacuum put back.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationDirtyGroupRefusesASharePastItsBounds(t *testing.T) {
	start := &issuesVisibility{Phase: "first-issues", relationVisibility: relationVisibility{Pages: 10_000, AllVisible: 9_950}}
	for _, c := range []struct {
		dirtied       int64
		notAllVisible int64
		pages         int64
		ok            bool
	}{
		{900, 900, 10_000, true}, {899, 899, 10_000, false}, {1_200, 1_200, 10_000, true}, {1_201, 1_201, 10_000, false},
		{1_000, 2_500, 10_000, true}, {1_000, 899, 10_000, false}, {0, 0, 0, false},
	} {
		reading := issuesVisibility{Phase: "first-issues-dirty10", relationVisibility: relationVisibility{Pages: c.pages, AllVisible: c.pages - c.notAllVisible}, RowsDirtied: c.dirtied}
		err := dirtyShareError("first-issues-dirty10", reading, start)
		if c.ok != (err == nil) {
			t.Errorf("%d dirtied and %d of %d pages not all-visible: dirtyShareError is %v, want an error only for a dirtied share outside 9%% to 12%% or under 9%% not all-visible", c.dirtied, c.notAllVisible, c.pages, err)
		}
		if err != nil && c.pages > 0 {
			for _, want := range []string{reading.share(), "9%", "at the start of first-issues it was 0.50% (50 of 10000 pages)"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal of %d dirtied and %d of %d pages %q names no %q", c.dirtied, c.notAllVisible, c.pages, err, want)
				}
			}
		}
	}

	db := &fakeWindowDB{pages: []relationVisibility{{Pages: 10_000, AllVisible: 7_500}}, dirtied: 500}
	cost, calls := dirtyScenario(t, db, map[string]int{"/api/v2/issues": 600})
	err := cost.dirtyGroup(context.Background(), continuationIssues, true)
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "dirtied 500 of the 10000 pages") || !strings.Contains(err.Error(), "9% to 12%") {
		t.Errorf("a dirty group that dirtied 500 of 10,000 pages ended with %v, want a harness failure naming what it dirtied and the bounds", err)
	}
	if want := []string{callAutovacuumOff, callDirty, callAnalyze, "issues-pages", callAutovacuumReset}; !slices.Equal(callRuns(*calls), want) {
		t.Errorf("the refused dirty group ran %v, want %v: no wait of the gate, no request, autovacuum put back", callRuns(*calls), want)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	if kept := summary.IssuesVisibility; len(kept) != 2 || kept[1].Phase != "first-issues-dirty10" || kept[1].AllVisible != 7_500 || kept[1].RowsDirtied != 500 {
		t.Errorf("summary.json holds issues_visibility %+v, want the refused reading kept after the first-issues one", kept)
	}
}

// TestTheContinuationWindowDirtyGroupsRunForEachWindowThatKeepsHalfTheList holds
// windowDirtyGroups over the fake database and the fake Dispatch of a largest list of 600 issues:
// the time windows alone whose sort=status group read at least half of the list (540 keys, and 300,
// exactly half) each get a group -dirty10 of 50 first pages at their own target, then one read of
// that target without continuation=true whose total the group keeps, between autovacuum off with a
// tenth of the heap dirtied and autovacuum put back, with the dirtied pages read and kept under its
// form; a window that read fewer (299), a filter that is no window alone, and a window's sort=rank
// group get none; and a failed update ends the run as a harness failure with autovacuum put back
// and no request sent.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationWindowDirtyGroupsRunForEachWindowThatKeepsHalfTheList(t *testing.T) {
	ctx := context.Background()
	filters := []continuationFilter{
		{Name: "label", Query: "label=api"},
		{Name: "updated", Query: "updated_from=2026-06-09T06%3A49%3A58Z", windowed: true, windowAlone: true},
		{Name: "updated-label", Query: "updated_from=2026-06-09T06%3A49%3A58Z&label=api", windowed: true},
		{Name: "updated10", Query: "updated_from=2026-06-11T06%3A49%3A58Z", windowed: true, windowAlone: true},
		{Name: "closed", Query: "closed_from=2026-06-01T06%3A49%3A58Z", windowed: true, windowAlone: true},
	}
	keys := map[string]int{"status-label": 600, "status-updated": 540, "status-updated-label": 500, "status-updated10": 299, "status-closed": 300, "rank-updated10": 540}
	scenario := func(db *fakeWindowDB) (*continuationCost, *[]string) {
		cost, calls := dirtyScenario(t, db, map[string]int{"/api/v2/issues": 600})
		cost.summary.Lists = []continuationListSummary{{continuationList: continuationIssues, FirstTotal: 600}}
		cost.summary.Filters = filters
		for _, sort := range []string{"status", "rank"} {
			for _, f := range filters {
				if n, ok := keys[sort+"-"+f.Name]; ok {
					cost.summary.FilteredGroups = append(cost.summary.FilteredGroups, continuationFilteredGroup{
						Form: continuationFilteredPrefix + "issues-" + sort + "-" + f.Name, Target: filteredTarget(continuationIssues, sort, f), Keys: n,
					})
				}
			}
		}
		return cost, calls
	}
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 8_950}}
	cost, calls := scenario(&fakeWindowDB{pages: pages, dirtied: 1_000})
	if err := cost.windowDirtyGroups(ctx); err != nil {
		t.Fatalf("the window dirty groups failed: %v", err)
	}
	var want []string
	for _, form := range []string{"filtered-issues-status-updated-dirty10", "filtered-issues-status-closed-dirty10"} {
		want = append(want, callAutovacuumOff, callDirty, callAnalyze, "issues-pages", "quiet-read×5", "issues-pages", "request:"+form+"×50", "request:total-"+form, callAutovacuumReset)
	}
	if got := callRuns(*calls); !slices.Equal(got, want) {
		t.Errorf("the window dirty groups ran %v, want %v", got, want)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	added := summary.FilteredGroups[len(keys):]
	if len(added) != 2 || added[0].Form != "filtered-issues-status-updated-dirty10" || added[1].Form != "filtered-issues-status-closed-dirty10" ||
		added[0].Target != filteredTarget(continuationIssues, "status", filters[1]) || added[1].Target != filteredTarget(continuationIssues, "status", filters[4]) ||
		added[0].Continuations != continuationFilteredRequests || added[1].Keys != 600 || added[0].PlainTotal == nil || *added[0].PlainTotal != 600 {
		t.Errorf("summary.json adds the filtered groups %+v, want the two window groups -dirty10 at their windows' targets, each 50 first pages that made a continuation and a total of 600 without continuation=true", added)
	}
	if kept := summary.IssuesVisibility; len(kept) != 3 || kept[1].Phase != "filtered-issues-status-updated-dirty10" || kept[2].Phase != "filtered-issues-status-closed-dirty10" || kept[2].RowsDirtied != 1_000 {
		t.Errorf("summary.json holds issues_visibility %+v, want each window's dirtied pages after the first-issues reading", kept)
	}

	failed, failedCalls := scenario(&fakeWindowDB{pages: pages, execErrs: map[string]error{continuationDirtyStatement: errors.New("deadlock detected")}})
	err := failed.windowDirtyGroups(ctx)
	if err == nil || errors.Is(err, errContinuationVerdict) || !strings.Contains(err.Error(), "deadlock detected") {
		t.Errorf("a failing update ended the window dirty groups with %v, want a harness failure naming its cause", err)
	}
	if got, want := callRuns(*failedCalls), []string{callAutovacuumOff, callDirty, callAutovacuumReset}; !slices.Equal(got, want) {
		t.Errorf("after a failing update the window dirty groups ran %v, want %v", got, want)
	}
}

// TestTheContinuationCheckpointPollNamesEachCheckpointItFound holds checkpointPoll.run over
// scripted readings of pg_control_checkpoint(), one every 2 s, with a checkpoint_timeout of 6 s:
// the checkpoint its first reading finds completed before the poll and names no span; each later
// reading that finds a newer checkpoint names a span from that checkpoint's start to the reading,
// and one that finds the same checkpoint again names none. Once stopped, the poll settles after
// 6 s with no new checkpoint; a checkpoint that started before the stop and completes after it is
// kept, and the 6 s start again from its completion; one that started after the stop settles the
// poll at once; checkpoints that keep completing leave it unsettled after three periods. A reading
// that fails ends the poll with its error and the spans found before it, unless the run ended the
// poll, which ends it with no error.
func TestTheContinuationCheckpointPollNamesEachCheckpointItFound(t *testing.T) {
	base := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	span := func(start, end int) checkpointSpan {
		return checkpointSpan{Start: at(start), End: at(end), Reason: "pg_control_checkpoint()"}
	}
	poll := func(ctx context.Context, readings []time.Time, failure error, stopAfter int, cancel func()) (checkpointsPolled, error) {
		reads := 0
		stop := make(chan struct{})
		p := checkpointPoll{
			read: func(context.Context) (time.Time, error) {
				reads++
				if reads > len(readings) {
					return time.Time{}, failure
				}
				return readings[reads-1], nil
			},
			sleep: func(context.Context) bool {
				if reads == stopAfter {
					close(stop)
				}
				if cancel != nil && reads == len(readings) {
					cancel()
				}
				return true
			},
			now:    func() time.Time { return at(100 + 2*reads) },
			settle: 6 * time.Second,
		}
		return p.run(ctx, stop)
	}
	repeat := func(head []time.Time, last time.Time, n int) []time.Time {
		return append(head, slices.Repeat([]time.Time{last}, n)...)
	}

	polled, err := poll(context.Background(), repeat([]time.Time{at(0), at(0), at(30), at(30)}, at(60), 10), nil, 5, nil)
	if want := []checkpointSpan{span(30, 106), span(60, 110)}; err != nil || !polled.Settled || !slices.Equal(polled.Spans, want) || polled.Settle != "6s" {
		t.Errorf("a poll with no checkpoint after its stop answered %+v and %v, want the spans %v, settled after 6s", polled, err, want)
	}

	polled, err = poll(context.Background(), repeat([]time.Time{at(0), at(0), at(0), at(0)}, at(104), 10), nil, 3, nil)
	if want := []checkpointSpan{span(104, 110)}; err != nil || !polled.Settled || !slices.Equal(polled.Spans, want) {
		t.Errorf("a poll stopped while a checkpoint ran answered %+v and %v, want that checkpoint's span %v once it completed, settled", polled, err, want)
	}

	polled, err = poll(context.Background(), repeat([]time.Time{at(0), at(0), at(0), at(0), at(109), at(109)}, at(200), 10), nil, 3, nil)
	if want := []checkpointSpan{span(109, 110)}; err != nil || !polled.Settled || !slices.Equal(polled.Spans, want) {
		t.Errorf("a poll whose stop a later checkpoint followed answered %+v and %v, want %v, settled at once", polled, err, want)
	}

	busy := []time.Time{at(0)}
	for n := range 20 {
		busy = append(busy, at(10+n))
	}
	polled, err = poll(context.Background(), busy, nil, 1, nil)
	if err != nil || polled.Settled || len(polled.Spans) != 10 {
		t.Errorf("a poll whose checkpoints kept completing answered %d spans, settled %v and %v, want it unsettled 18 s after its stop, with one span for each reading from the second to the eleventh", len(polled.Spans), polled.Settled, err)
	}

	polled, err = poll(context.Background(), []time.Time{at(0), at(30)}, errors.New("connection reset"), 0, nil)
	if err == nil || !strings.Contains(err.Error(), "connection reset") || !slices.Equal(polled.Spans, []checkpointSpan{span(30, 104)}) {
		t.Errorf("a poll whose third reading failed answered %+v and %v, want the span of 13:00:30 and the reading's error", polled, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	polled, err = poll(ctx, []time.Time{at(0), at(30)}, context.Canceled, 0, cancel)
	if err != nil || len(polled.Spans) != 1 {
		t.Errorf("a poll the run ended answered %+v and %v, want the span of 13:00:30 and no error", polled, err)
	}

	if _, err := poll(context.Background(), nil, errors.New("permission denied for function pg_control_checkpoint"), 0, nil); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("a poll whose first reading failed answered %v, want the reading's error", err)
	}
}

// TestTheContinuationJudgeNamesTheCheckpointsEachGroupRanBeside holds readCheckpoints and
// markCheckpoints over a PostgreSQL log in two files: a completion with no start before it (its
// checkpoint began in an earlier log) is passed over; a checkpoint marks each group whose requests
// ran while it did, from the start of a group's first request (its line's time less elapsed_ms) to
// the end of its last, and no group that ended before it started or started after it completed; and
// a checkpoint with no completion logged runs to the end of the log.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationJudgeNamesTheCheckpointsEachGroupRanBeside(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"postgresql-20261220-2140.log": "2026-12-20 21:40:02.100 UTC [17481] LOG:  checkpoint complete: wrote 12 buffers (0.0%)\n" +
			"2026-12-20 21:44:20.000 UTC [17481] LOG:  checkpoint starting: time\n",
		"postgresql-20261220-2145.log": "2026-12-20 21:45:00.000 UTC [17490] [unknown] LOG:  duration: 90.153 ms  statement: commit\n" +
			"2026-12-20 21:44:50.500 UTC [17481] LOG:  checkpoint complete: wrote 4096 buffers (3.1%)\n" +
			"2026-12-20 21:50:00.000 UTC [17481] LOG:  checkpoint starting: wal\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spans, err := readCheckpoints(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := func(clock string) time.Time {
		v, err := time.Parse("2006-01-02 15:04:05.000", "2026-12-20 "+clock)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if want := []checkpointSpan{{Start: at("21:44:20.000"), End: at("21:44:50.500"), Reason: "time"}, {Start: at("21:50:00.000"), Reason: "wal"}}; !slices.Equal(spans, want) {
		t.Fatalf("the log holds the checkpoints %+v, want %+v", spans, want)
	}
	line := func(form, clock string, elapsed int64) accessLine {
		return accessLine{At: at(clock), UserAgent: continuationAgent + form, ElapsedMs: elapsed}
	}
	lines := []accessLine{
		line("first-issues", "21:44:10.000", 100), line("first-issues", "21:44:19.999", 100),
		line("second-issues", "21:44:21.000", 2_000),
		line("last-issues", "21:44:51.000", 400),
		line("first-project", "21:44:51.000", 600),
		line("second-project", "21:55:00.000", 50),
	}
	v := continuationVerdict{Groups: []continuationGroup{{Name: "first-issues"}, {Name: "second-issues"}, {Name: "last-issues"}, {Name: "first-project"}, {Name: "second-project"}}}
	v.markCheckpoints(lines, spans, "from the stack's PostgreSQL log")
	first, open := "21:44:20.000 to 21:44:50.500 (time)", "21:50:00.000 to no completion logged (wal)"
	want := map[string][]string{"second-issues": {first}, "first-project": {first}, "second-project": {open}}
	for _, g := range v.Groups {
		if !slices.Equal(g.Checkpoints, want[g.Name]) {
			t.Errorf("the group %s names the checkpoints %q, want %q", g.Name, g.Checkpoints, want[g.Name])
		}
	}
}

// TestTheContinuationCostWaitsForOneAutovacuumOfIssuesAfterItsLastDirtyGroup holds the end of the
// last dirty group over the fake database and its fake clock: the group sets
// log_autovacuum_min_duration to 0 on issues, reads autovacuum_count, puts autovacuum back, polls
// autovacuum_count every 5 s until it rises, reads issues' pages and takes the setting off, in
// that order; summary.json and report.md record the time the autovacuum started (last_autovacuum),
// how long the wait took from the reset (10 s over three polls), both counts and the pages after
// it; and a count that never rises is a timeout after 600 s, 121 polls, recorded as a timeout and
// no failure, with the setting taken off all the same.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationCostWaitsForOneAutovacuumOfIssuesAfterItsLastDirtyGroup(t *testing.T) {
	ctx := context.Background()
	started := time.Date(2026, 12, 4, 15, 7, 31, 0, time.UTC)
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 8_950}, {Pages: 10_002, AllVisible: 10_002}}
	db := &fakeWindowDB{pages: pages, dirtied: 1_000, autovacuums: []autovacuumReading{{Count: 7}, {Count: 7}, {Count: 7}, {Count: 8, Last: &started}}}
	cost, calls := dirtyScenario(t, db, map[string]int{"/api/v2/issues": 600})
	if err := cost.dirtyGroup(ctx, continuationIssues, true); err != nil {
		t.Fatalf("the last dirty group failed: %v", err)
	}
	want := []string{callAutovacuumOff, callDirty, callAnalyze, "issues-pages", "quiet-read×5", "wal:before-first-issues-dirty10", "request:first-issues-dirty10×200", "wal:after-first-issues-dirty10",
		callLogAutovacuum, "autovacuum", callAutovacuumReset, "autovacuum×3", "issues-pages", callLogReset}
	if got := callRuns(*calls); !slices.Equal(got, want) {
		t.Errorf("the last dirty group ran %v, want %v", got, want)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	waited := summary.IssuesAutovacuum
	if waited == nil || waited.TimedOut || waited.WaitedMs != 10_000 || waited.CountBefore != 7 || waited.CountAfter != 8 || waited.LastAutovacuum == nil || !waited.LastAutovacuum.Equal(started) || waited.After != pages[1] {
		t.Errorf("summary.json holds issues_autovacuum %+v, want no timeout after 10000 ms, the count 7 to 8, the start %s and the pages %+v", waited, started, pages[1])
	}
	report := string(readCostOutput(t, cost, "report.md"))
	for _, want := range []string{"`autovacuum_count` rose from 7 to 8 within 10000 ms", "started at " + started.Format(time.RFC3339), "`issues` then held 10002 pages, 10002 of them all-visible"} {
		if !strings.Contains(report, want) {
			t.Errorf("report.md names no %q:\n%s", want, report)
		}
	}

	stuck := &fakeWindowDB{pages: pages, dirtied: 1_000, autovacuums: []autovacuumReading{{Count: 7}}}
	stuckCost, stuckCalls := dirtyScenario(t, stuck, map[string]int{"/api/v2/issues": 600})
	if err := stuckCost.dirtyGroup(ctx, continuationIssues, true); err != nil {
		t.Fatalf("a last dirty group whose autovacuum never came failed: %v", err)
	}
	want = []string{callAutovacuumOff, callDirty, callAnalyze, "issues-pages", "quiet-read×5", "wal:before-first-issues-dirty10", "request:first-issues-dirty10×200", "wal:after-first-issues-dirty10",
		callLogAutovacuum, "autovacuum", callAutovacuumReset, "autovacuum×121", "issues-pages", callLogReset}
	if got := callRuns(*stuckCalls); !slices.Equal(got, want) {
		t.Errorf("the last dirty group without an autovacuum ran %v, want %v", got, want)
	}
	summary = continuationCostSummary{}
	if err := json.Unmarshal(readCostOutput(t, stuckCost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	if got := summary.IssuesAutovacuum; got == nil || !got.TimedOut || got.WaitedMs != 600_000 || got.CountBefore != 7 || got.CountAfter != 7 || got.LastAutovacuum != nil {
		t.Errorf("summary.json holds issues_autovacuum %+v, want a timeout after 600000 ms with the count at 7 and no start", got)
	}
	if report := string(readCostOutput(t, stuckCost, "report.md")); !strings.Contains(report, "waited 600000 ms") || !strings.Contains(report, "a timeout, which fails nothing") {
		t.Errorf("report.md of the timeout names no wait of 600000 ms and no timeout:\n%s", report)
	}
}

// TestTheContinuationRankGroupReadsTheIssuesPagesAndItsWAL holds the rank group
// (continuationCost.rankFirstPages) over the fake database and the fake Dispatch: once the gate
// passes (a later wait, 5 quiet reads), it reads the pages of issues, reads pg_stat_wal, sends 200
// first pages as first-<list>-rank and reads pg_stat_wal again, in that order; summary.json keeps
// the reading of the pages under first-issues-rank and the WAL between the two readings as the
// group's own, and report.md names that WAL.
//
// Base verdict: fails at the base commit, which has no continuation cost run.
func TestTheContinuationRankGroupReadsTheIssuesPagesAndItsWAL(t *testing.T) {
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 9_990}}
	cost, calls := dirtyScenario(t, &fakeWindowDB{pages: pages}, map[string]int{"/api/v2/issues": 600})
	if err := cost.rankFirstPages(context.Background(), continuationIssues); err != nil {
		t.Fatalf("the rank group failed: %v", err)
	}
	want := []string{"quiet-read×5", "issues-pages", "wal:before-first-issues-rank", "request:first-issues-rank×200", "wal:after-first-issues-rank"}
	if got := callRuns(*calls); !slices.Equal(got, want) {
		t.Errorf("the rank group ran %v, want %v", got, want)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	wantReading := issuesVisibility{Phase: "first-issues-rank", relationVisibility: pages[0]}
	if got := summary.IssuesVisibility; len(got) != 2 || got[1] != wantReading {
		t.Errorf("summary.json holds issues_visibility %+v, want the reading %+v after the first-issues one", got, wantReading)
	}
	wantWAL := groupWAL{
		Phase:  "first-issues-rank",
		Before: walReading{At: "before-first-issues-rank", WALBytes: fakeWALStep},
		After:  walReading{At: "after-first-issues-rank", WALBytes: 2 * fakeWALStep},
		Bytes:  fakeWALStep,
		Made:   continuationRequests,
	}
	if got := summary.GroupWAL; len(got) != 1 || got[0] != wantWAL {
		t.Errorf("summary.json holds first_page_group_wal %+v, want the one group %+v", got, wantWAL)
	}
	if want, report := fmt.Sprintf("| `first-issues-rank` | %d |", fakeWALStep), string(readCostOutput(t, cost, "report.md")); !strings.Contains(report, want) {
		t.Errorf("report.md names no %q:\n%s", want, report)
	}
}

// nineFormsWithinTheLimits is access lines of the cost run's nine forms, each of 200 answers of
// status 200 within the read limits, on the first line of the captured access log.
func nineFormsWithinTheLimits(t *testing.T) []accessLine {
	t.Helper()
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	var b strings.Builder
	for _, form := range continuationForms {
		for i := range continuationRequests {
			b.WriteString(withFields(template, map[string]string{"user_agent": continuationAgent + form, "elapsed_ms": strconv.Itoa(5 + i%40), "status": "200"}) + "\n")
		}
	}
	return judgedLines(t, b.String())
}

// TestTheContinuationFirstPageGroupsRequireEachFirstPageToMakeAContinuation holds every first-page
// group to what a list's timed first pages are held to through its second pages when their
// continuations are not made again: each of their 200 first pages makes a continuation. Over the
// fake Dispatch, three of whose first pages of first-issues and three of first-issues-dirty10
// answer no rel="next" link, with the database quiet too late for the second pages of issues, so
// that their continuations are made again: the list counts the 197 timed first pages that made one,
// before the renewal; summary.json keeps 200 continuations made for first-issues-rank and 197 for
// first-issues-dirty10; over access lines of the nine forms, each of 200 answers within the
// limits, the verdict then fails first-issues and the dirty group, each naming 197 of 200, and
// passes where every group made 200.
//
// Base verdict: fails at the base commit, which has no continuation cost run, so the test does not
// compile.
func TestTheContinuationFirstPageGroupsRequireEachFirstPageToMakeAContinuation(t *testing.T) {
	var calls []string
	db := &fakeWindowDB{calls: &calls, pages: []relationVisibility{{Pages: 10_000, AllVisible: 8_950}}, dirtied: 1_000}
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600})
	fake.unlinked = map[string]int{"first-issues": 3, "first-issues-dirty10": 3}
	cost := issuesCost(t, db, fake)
	cost.summary.IssuesVisibility = []issuesVisibility{{Phase: "first-issues", relationVisibility: relationVisibility{Pages: 10_000, AllVisible: 9_950}}}
	ctx := context.Background()
	late := true
	quiet := func(_ context.Context, phase string) (time.Time, error) {
		if phase == "second-issues" && late {
			late = false
			// Quiet only once the continuations the second pages read have run their life.
			return time.Now().Add(continuation.Life), nil
		}
		return time.Now(), nil
	}
	timed, err := timeContinuationList(ctx, cost.client, continuationIssues, nil, quiet, nil)
	if err != nil {
		t.Fatalf("the timed phases failed: %v", err)
	}
	if timed.Made != 197 || !slices.Equal(timed.Renewed, []string{"second-issues"}) {
		t.Errorf("the timed phases counted %d continuations made and renewed %v, want 197 before the renewal of second-issues", timed.Made, timed.Renewed)
	}
	if err := cost.rankFirstPages(ctx, continuationIssues); err != nil {
		t.Fatalf("the rank group failed: %v", err)
	}
	if err := cost.dirtyGroup(ctx, continuationIssues, false); err != nil {
		t.Fatalf("the dirty group failed: %v", err)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	made := map[string]int{}
	for _, group := range summary.GroupWAL {
		made[group.Phase] = group.Made
	}
	if want := map[string]int{"first-issues-rank": 200, "first-issues-dirty10": 197}; !maps.Equal(made, want) {
		t.Errorf("summary.json holds the continuations made %v, want %v", made, want)
	}

	verdict, err := judgeContinuationLines(nineFormsWithinTheLimits(t), continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	summary.Lists = []continuationListSummary{{continuationList: continuationIssues, Made: timed.Made}}
	verdict.requireContinuations(summary.continuationsMade())
	for _, group := range verdict.Groups {
		failures := strings.Join(group.Failures, "; ")
		if group.Name == "first-issues" || group.Name == "first-issues-dirty10" {
			if !strings.Contains(failures, "197 of its first pages made a continuation, not 200") {
				t.Errorf("the group %s, whose first pages made 197 continuations, fails with %q, want a failure naming 197 of 200", group.Name, failures)
			}
		} else if failures != "" {
			t.Errorf("the group %s fails with %q, want a pass", group.Name, failures)
		}
	}
	if verdict.Passed {
		t.Error("a verdict whose timed first pages and dirty group made 197 continuations each passed")
	}

	whole, err := judgeContinuationLines(nineFormsWithinTheLimits(t), continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	whole.requireContinuations(map[string]int{"first-issues": 200, "first-project": 200, "first-issues-rank": 200, "first-issues-dirty10": 200})
	if !whole.Passed {
		t.Errorf("a verdict whose first-page groups made 200 continuations each failed: %v", whole.failures())
	}
}

// TestTheContinuationCostRunsEveryTimedPhaseAndDirtyGroupBeforeAnyMeasurementWindow holds the
// order of the whole cost run (continuationCost.run) over the fake database and the fake Dispatch
// of the two lists: the preflight; the largest list's timed phases, its rank group and its dirty
// group, then the largest continuation's size; the project's timed phases and its dirty group, the
// last, and the wait for one autovacuum of issues; the filtered groups with their windows' reads
// without continuation=true and their dirty groups; and only then each list's measurement windows,
// so the first VACUUM the run sends (the first window's) comes after every timed phase and dirty
// group. summary.json and report.md name the node the run's pod ran on, summary.json holds a
// reading of issue_list_times at the preflight and one after the measurements, and the run's
// verdict fails the rank group, three of whose first pages made no continuation. With the
// checkpoints read by a poll of pg_control, the verdict names that source and summary.json keeps
// the poll, settled once no checkpoint completed for its checkpoint_timeout after the groups.
//
// Base verdict: fails at the base commit, which has no continuation cost run.
func TestTheContinuationCostRunsEveryTimedPhaseAndDirtyGroupBeforeAnyMeasurementWindow(t *testing.T) {
	started := time.Date(2026, 12, 4, 15, 7, 31, 0, time.UTC)
	var calls []string
	db := &fakeWindowDB{
		calls:         &calls,
		counts:        []continuationProjectCount{{Key: "P01", Issues: 500}, {Key: "P02", Issues: 100}},
		size:          continuationSize{Total: 600, ChunkRowBytes: 2600},
		windows:       []counterWindow{counterFixture(t)["second"]},
		boundaryValue: 1_796_361_240_000_000,
		pages:         []relationVisibility{{Pages: 10_000, AllVisible: 8_950}},
		dirtied:       1_000,
		autovacuums:   []autovacuumReading{{Count: 7}, {Count: 8, Last: &started}},
	}
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 500})
	fake.unlinked = map[string]int{"first-issues-rank": 3}
	cost := issuesCost(t, db, fake)
	const node = "gke-builds-pool-1-a1b2"
	cost.project, cost.summary.Node = "P01", node
	cost.checkpoints = &checkpointPoll{
		read:   func(context.Context) (time.Time, error) { return started, nil },
		sleep:  func(ctx context.Context) bool { return sleepUntil(ctx, time.Now().Add(time.Millisecond)) },
		now:    time.Now,
		settle: 20 * time.Millisecond,
	}
	cost.log = filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(cost.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cost.run(context.Background(), 0); err != nil {
		t.Fatalf("the cost run failed: %v", err)
	}
	const waited = "the end of the wait for an autovacuum of issues"
	var order []string
	for _, call := range calls {
		step, request := strings.CutPrefix(call, "request:")
		switch {
		case request && (strings.HasPrefix(step, continuationFilteredPrefix) || strings.HasPrefix(step, continuationPlainTotalPrefix+continuationFilteredPrefix)):
			step = "the filtered groups"
		case request && strings.HasPrefix(step, "choose-"):
			step = "the filters' values"
		case request, call == callVacuum, call == "largest":
		case call == callLogReset:
			step = waited
		default:
			continue
		}
		if n := len(order); n == 0 || order[n-1] != step {
			order = append(order, step)
		}
	}
	want := []string{
		"preflight-issues", "preflight-project",
		"first-issues", "second-issues", "walk-issues", "last-issues", "first-issues-rank", "first-issues-dirty10", "largest",
		"first-project", "second-project", "walk-project", "last-project", "first-project-dirty10", waited,
		"the filters' values", "the filtered groups",
		"measure-walk-issues", callVacuum, "measure-second-issues", callVacuum, "measure-last-issues",
		"measure-walk-project", callVacuum, "measure-second-project", callVacuum, "measure-last-project",
	}
	if !slices.Equal(order, want) {
		t.Errorf("the cost run ran, in this order:\n%s\nwant:\n%s", strings.Join(order, "\n"), strings.Join(want, "\n"))
	}

	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Phase != "judged" || summary.Node != node || summary.Judge == nil || summary.IssuesAutovacuum == nil ||
		len(summary.Lists) != 2 || summary.Lists[0].Reads == nil || summary.Lists[1].Reads == nil {
		t.Fatalf("summary.json holds the phase %q, the node %q, the judge %v, the autovacuum %v and the lists %+v, want the judged run on %s with both lists measured",
			summary.Phase, summary.Node, summary.Judge, summary.IssuesAutovacuum, summary.Lists, node)
	}
	if rank := continuationGroupOf(t, *summary.Judge, "first-issues-rank"); summary.Judge.Passed ||
		!strings.Contains(strings.Join(rank.Failures, "; "), "197 of its first pages made a continuation, not 200") {
		t.Errorf("the run's verdict holds the rank group %+v (passed=%t), want it failed for the 197 continuations its first pages made", rank, summary.Judge.Passed)
	}
	if dirty := continuationGroupOf(t, *summary.Judge, "first-issues-dirty10"); strings.Contains(strings.Join(dirty.Failures, "; "), "made a continuation") {
		t.Errorf("the run's verdict fails the dirty group, whose 200 first pages each made a continuation, with %v", dirty.Failures)
	}
	if polled := summary.CheckpointPoll; polled == nil || !polled.Settled || summary.Judge.CheckpointsFrom != "from pg_control_checkpoint(), read every 2s" {
		t.Errorf("summary.json holds the checkpoint poll %+v and the judge's source %q, want a settled poll read from pg_control_checkpoint() every 2s", polled, summary.Judge.CheckpointsFrom)
	}
	if got := summary.IssueListTimes; len(got) != 2 || got[0].At != "at the preflight" || got[1].At != "after the measurements" || got[1].Rows != 600 {
		t.Errorf("summary.json holds the readings of issue_list_times %+v, want one at the preflight and one after the measurements, each of the 600 issues", got)
	}
	if report, want := string(readCostOutput(t, cost, "report.md")), "The run's pod ran on the node `"+node+"`."; !strings.Contains(report, want) {
		t.Errorf("report.md names no %q:\n%s", want, report)
	}
}
