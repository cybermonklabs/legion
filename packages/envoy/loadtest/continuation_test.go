package main

import (
	"bufio"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/continuation"
)

func continuationFixture(name string) string { return filepath.Join("testdata", "continuation", name) }

func readContinuationFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(continuationFixture(name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func withMembers(t *testing.T, line string, set map[string]any) string {
	t.Helper()
	members := map[string]any{}
	decoder := json.NewDecoder(strings.NewReader(line))
	decoder.UseNumber()
	if err := decoder.Decode(&members); err != nil {
		t.Fatalf("the captured request line %q is no JSON object: %v", line, err)
	}
	maps.Copy(members, set)
	written, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return string(written)
}

type fakeAnswer struct{ total, issues, status int }

type fakeContinuationLists struct {
	totals   map[string]int
	unlinked map[string]int
	shrinks  map[string]int
	answers  map[string]fakeAnswer
	keeps    func(query url.Values, total int) int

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
	return &fakeContinuationLists{totals: totals, keeps: keepsFewerUnreadAndUnclaimed, bearers: map[string]int{}, forms: map[string]int{}, ids: map[string][]int{}, issued: map[string]bool{}}
}

func keepsFewerUnreadAndUnclaimed(query url.Values, total int) int {
	if query.Has("unread") || query.Get("claim") == "unclaimed" {
		return total - 100
	}
	return total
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
	limit, err := strconv.Atoi(query.Get("limit"))
	if !ok || err != nil || !slices.Contains([]int{continuationLimit, continuationSmallLimit, continuationPinnedLimit}, limit) {
		f.strangers = append(f.strangers, r.RequestURI)
		http.NotFound(w, r)
		return
	}
	total = f.keeps(query, total)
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
	end := min(place+limit, total)
	answer, wrong := f.answers[form]
	if !wrong {
		answer = fakeAnswer{total: total, issues: end - place}
	}
	if answer.status != 0 {
		http.Error(w, "broken", answer.status)
		return
	}
	items := make([]map[string]string, answer.issues)
	for n := range items {
		items[n] = map[string]string{"key": fmt.Sprintf("K-%d", place+n+1)}
	}
	w.Header().Add("Link", `</api/v2>; rel="describedby"`)
	if linked && end < total {
		target := r.URL.EscapedPath() + "?limit=" + strconv.Itoa(limit) + "&page_token=" + url.QueryEscape(fmt.Sprintf("c%d/%d==", id, end))
		f.issued[target] = true
		w.Header().Add("Link", "<"+target+`>; rel="next"`)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": answer.total, "limit": limit, "offset": place})
}

func withTotal(list continuationList, total int) continuationList {
	list.FirstTotal = total
	return list
}

// TestTheContinuationClientSendsOneRequestAtATimeAsOneCaller holds the cost run's timed phases
// (timeContinuationList) over a fake Dispatch of the two lists: for each list, 200 first pages
// with continuation=true, the 200 second pages their links name, a walk of a new continuation to
// its last page, and that last page's link 200 times, each request with its form as its
// User-Agent; never two requests in flight; every request with the one bearer of the one caller;
// and every later page sent to a target a link named, unchanged, its escaped page_token among it.
func TestTheContinuationClientSendsOneRequestAtATimeAsOneCaller(t *testing.T) {
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 300})
	server := httptest.NewServer(fake)
	defer server.Close()
	client := newContinuationClient(server.URL, "test-bearer-not-a-secret")
	ctx := context.Background()
	for _, list := range []continuationList{withTotal(continuationIssues, 600), withTotal(newContinuationProjectList("P01"), 300)} {
		timed, err := timeContinuationList(ctx, client, list, nil, nil, nil)
		if err != nil {
			t.Fatalf("the timed phases of %s: %v", list.Name, err)
		}
		if want := (list.FirstTotal + 249) / 250; timed.Pages != want {
			t.Errorf("the walk of %s read %d pages, want %d", list.Name, timed.Pages, want)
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
// carries no rel="next"; the keys it read are the captured pages' 120, each once; and each captured
// page, a later one too, carries the list's total and the issues of its place (continuationPageCheck).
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

	client := newContinuationClient(server.URL, "")
	walk, err := client.walk(context.Background(), firstTarget, "walk-issues", 50, 120)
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
	if walk.Pages != 3 || !slices.Equal(walk.Keys, keys) || len(slices.Compact(slices.Sorted(slices.Values(keys)))) != 120 {
		t.Errorf("the walk read %d keys over %d pages, want the captured pages' 120 keys, each once, over 3 pages", len(walk.Keys), walk.Pages)
	}
	if walk.Second != laterTarget || walk.Last != lastTarget {
		t.Errorf("the walk names its second page %q and its last %q, want %q and %q", walk.Second, walk.Last, laterTarget, lastTarget)
	}
	for i, target := range []string{firstTarget, laterTarget, lastTarget} {
		page, err := client.get(context.Background(), target, "captured")
		if err != nil {
			t.Fatal(err)
		}
		check := newContinuationPageCheck("captured", 50*i, 50, 120)
		if check.read(page); page.Status != http.StatusOK || check.Wrong != 0 {
			t.Errorf("the captured page %d answered %s: %s", i+1, page.answer(), check.failure())
		}
	}
}

func TestAMalformedPageFailsTheListAndACutAnswerFailsTheRun(t *testing.T) {
	const target = "/api/v2/issues?limit=250&continuation=true"
	for _, tc := range []struct {
		name, body string
		cut        bool
		want       string
	}{
		{name: "an issue without a key", body: `{"items":[{"key":"K-1"},{}],"total":2}`, want: "no key for issue 2 of its 2"},
		{name: "an issue whose key is null", body: `{"items":[{"key":null},{"key":"K-2"}],"total":2}`, want: "no key for issue 1 of its 2"},
		{name: "no total", body: `{"items":[{"key":"K-1"}]}`, want: "no items with a total"},
		{name: "a total that is null", body: `{"items":[{"key":"K-1"}],"total":null}`, want: "no items with a total"},
		{name: "no items", body: `{"total":600}`, want: "no items with a total"},
		{name: "items that are null", body: `{"items":null,"total":600}`, want: "no items with a total"},
		{name: "an answer cut off", body: `{"items":[{"key":"K-1"}`, cut: true, want: "unexpected EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.cut {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+1))
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			_, err := newContinuationClient(server.URL, "").walk(context.Background(), target, "walk-issues", continuationLimit, 2)
			var wrong *wrongListError
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.As(err, &wrong) == tc.cut {
				t.Errorf("the walk ended with %v (wrong list: %t), want %q as a wrong list: %t", err, errors.As(err, &wrong), tc.want, !tc.cut)
			}
		})
	}
}

func TestEachPageOfAWalkIsHeldToItsPlaceAndAnEmptyListIsWhole(t *testing.T) {
	const target = "/api/v2/issues?limit=2&continuation=true"
	for _, tc := range []struct {
		name, first, later string
		total              int
		want               string
	}{
		{"whole", `{"items":[{"key":"K-1"},{"key":"K-2"}],"total":3}`, `{"items":[{"key":"K-3"}],"total":3}`, 3, ""},
		{"a later page of another total", `{"items":[{"key":"K-1"},{"key":"K-2"}],"total":3}`, `{"items":[{"key":"K-3"}],"total":4}`, 3, "page 2 of the walk (walk-issues): the page at place 2 answered 1 issues of a total of 4, not 1 of 3"},
		{"a short page that a longer one makes up for", `{"items":[{"key":"K-1"}],"total":3}`, `{"items":[{"key":"K-2"},{"key":"K-3"}],"total":3}`, 3, "page 1 of the walk (walk-issues): the page at place 0 answered 1 issues of a total of 3, not 2 of 3"},
		{"another list's total", `{"items":[{"key":"K-1"}],"total":1}`, "", 3, "page 1 of the walk (walk-issues): the page at place 0 answered 1 issues of a total of 1, not 2 of 3"},
		{"an empty list", `{"items":[],"total":0}`, "", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Has("page_token") {
					_, _ = io.WriteString(w, tc.later)
					return
				}
				if tc.later != "" {
					w.Header().Set("Link", `</api/v2/issues?limit=2&page_token=tok>; rel="next"`)
				}
				_, _ = io.WriteString(w, tc.first)
			}))
			defer server.Close()
			_, err := newContinuationClient(server.URL, "").walk(context.Background(), target, "walk-issues", 2, tc.total)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("the walk ended with %v, want a whole walk", err)
				}
				return
			}
			var wrong *wrongListError
			if !errors.As(err, &wrong) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the walk ended with %v, want %q as a wrong list", err, tc.want)
			}
		})
	}
}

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

func counterColumnAt(name string) int {
	at := slices.Index(counterColumns, name)
	if at < 0 {
		panic("table-counters.tsv has no column " + name)
	}
	return at
}

var (
	counterWindowAt   = counterColumnAt("window")
	counterTryAt      = counterColumnAt("try")
	counterPhaseAt    = counterColumnAt("phase")
	counterReadAt     = counterColumnAt("read")
	counterOpenedAt   = counterColumnAt("opened_us")
	counterBoundaryAt = counterColumnAt("boundary_us")
	counterLeaseAt    = counterColumnAt("lease_held")
	counterTableAt    = counterColumnAt("relname")
	counterFieldsAt   = counterColumnAt("seq_tup_read")
)

func readCounterReadings(r io.Reader) ([]counterReading, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() || scanner.Text() != strings.Join(counterColumns, "\t") {
		return nil, fmt.Errorf("table-counters.tsv does not start with its columns %s", strings.Join(counterColumns, ","))
	}
	var readings []counterReading
	for line := 2; scanner.Scan(); line++ {
		cells := strings.Split(scanner.Text(), "\t")
		if len(cells) != len(counterColumns) {
			return nil, fmt.Errorf("table-counters.tsv line %d holds %d cells, not %d", line, len(cells), len(counterColumns))
		}
		numbers := make([]int64, len(cells))
		for i, cell := range cells {
			if i == counterWindowAt || i == counterPhaseAt || i == counterLeaseAt || i == counterTableAt {
				continue
			}
			n, err := strconv.ParseInt(cell, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("table-counters.tsv line %d: %s %q is no number", line, counterColumns[i], cell)
			}
			numbers[i] = n
		}
		reading := counterReading{Window: cells[counterWindowAt], Try: int(numbers[counterTryAt]), Phase: cells[counterPhaseAt], Read: int(numbers[counterReadAt]),
			OpenedUs: numbers[counterOpenedAt], BoundaryUs: numbers[counterBoundaryAt], LeaseHeld: cells[counterLeaseAt] == "t"}
		var counters tableCounters
		for i, field := range counters.fields() {
			*field = numbers[counterFieldsAt+i]
		}
		if n := len(readings); n > 0 {
			last := &readings[n-1]
			if last.Window == reading.Window && last.Try == reading.Try && last.Phase == reading.Phase && last.Read == reading.Read {
				last.Tables[cells[counterTableAt]] = counters
				continue
			}
		}
		reading.Tables = map[string]tableCounters{cells[counterTableAt]: counters}
		readings = append(readings, reading)
	}
	return readings, scanner.Err()
}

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

func measured(t *testing.T, window counterWindow) pageRead {
	t.Helper()
	read, again, err := window.measure()
	if err != nil || again != "" {
		t.Fatalf("the window %s measured no page: %q, %v", window.Name, again, err)
	}
	return read
}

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
// the lease was held though the boundary and n_tup_del stayed, a window whose n_tup_del moved, a
// window in which a vacuum or an analyze of either table ended , and a window whose last two readings of a phase disagree, which never settled;
// and a window that lacks either table is refused. The readings the run writes read back as they
// were, and the first pages' WAL bytes are the after reading's wal_bytes less the before one's.
func TestTheContinuationCostReadsTheServersOwnExecutions(t *testing.T) {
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
		for i := len(changed.After) - 2; i < len(changed.After); i++ {
			counters := changed.After[i].Tables[keysTable]
			change.change(&counters)
			changed.After[i].Tables[keysTable] = counters
		}
		if _, again, err := changed.measure(); err != nil || !strings.Contains(again, change.what) {
			t.Errorf("a window whose %s moved measures again for %q (%v), want it named", change.what, again, err)
		}
	}
	unsettled := cloneWindow(windows["second"])
	counters := unsettled.After[len(unsettled.After)-1].Tables[keysTable]
	counters.HeapBlksHit++
	unsettled.After[len(unsettled.After)-1].Tables[keysTable] = counters
	if _, again, err := unsettled.measure(); err != nil || !strings.Contains(again, "settle") {
		t.Errorf("a window whose last two readings after its request disagree measures again for %q (%v), want it named unsettled", again, err)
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
	if err := writeCounterReadings(&written, readings); err != nil {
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

func readWALReadings(r io.Reader) ([]walReading, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() || scanner.Text() != strings.Join(walColumns, "\t") {
		return nil, fmt.Errorf("pg-stat-wal.tsv does not start with its columns %s", strings.Join(walColumns, ","))
	}
	var readings []walReading
	for line := 2; scanner.Scan(); line++ {
		cells := strings.Split(scanner.Text(), "\t")
		if len(cells) != len(walColumns) {
			return nil, fmt.Errorf("pg-stat-wal.tsv line %d holds %d cells, not %d", line, len(cells), len(walColumns))
		}
		reading := walReading{At: cells[0]}
		for i, into := range []*int64{&reading.WALRecords, &reading.WALFPI, &reading.WALBytes} {
			n, err := strconv.ParseInt(cells[i+1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("pg-stat-wal.tsv line %d: %s %q is no number", line, walColumns[i+1], cells[i+1])
			}
			*into = n
		}
		readings = append(readings, reading)
	}
	return readings, scanner.Err()
}

// TestTheContinuationJudgeNamesEachGroupAndTheGrowth holds the cost run's judge
// (judgeContinuationLines and judgeContinuationGrowth): over access lines of the nine forms (the
// first pages of each list on a heap a tenth of whose pages are dirtied among them,
// first-<list>-dirty10), each of 200 answers of
// status 200 with elapsed_ms within the limits, every group passes; a group of 199 fails, as do a
// group of one line and a group whose lines are all missing, each naming its count, a group whose
// p95 is 301 ms, among them a dirty group, and one whose p99 is 1,001 ms, each naming its figure.
// Over the PostgreSQL fixtures of capture-counters.sql, the head's second and last
// pages pass the growth verdict, and the prefix read in the last page's place, which reads more
// key rows than the second page, fails it, the verdict naming the rows and bytes of each page. The
// verdict's last line is the one job/continuation-run.sh reads.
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
				b.WriteString(withMembers(t, template, map[string]any{"user_agent": continuationAgent + form, "elapsed_ms": ms(i), "status": 200}) + "\n")
			}
		}
		b.WriteString(withMembers(t, template, map[string]any{"user_agent": continuationAgent + "walk-issues"}) + "\n")
		return b.String()
	}
	verdict := judgeContinuationLines(judgedLines(t, log(nil, nil)))
	if !verdict.Passed || len(verdict.Groups) != 9 || verdict.Outside["walk-issues"] != 1 {
		t.Errorf("nine forms of 200 answers within the limits judge as %+v, want nine groups passed and the walk outside them", verdict)
	}
	top := func(n, at, rest int) func(int) int {
		return func(i int) int { return map[bool]int{true: at, false: rest}[i >= 200-n] }
	}
	verdict = judgeContinuationLines(judgedLines(t, log(map[string]int{"first-issues": 199, "first-project": 1, "second-project": 0},
		map[string]func(int) int{"second-issues": top(11, 301, 20), "last-project": top(3, 1001, 20), "first-project-dirty10": top(11, 301, 20)})))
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

	renamed := []counterWindow{windows["second"], windows["prefix"], windows["second"], windows["last"]}
	renamed[0].Name, renamed[1].Name = "measure-second-issues", "measure-last-issues"
	renamed[2].Name, renamed[3].Name = "measure-second-project", "measure-last-project"
	printed := func(v continuationVerdict) (report, lastLine string) {
		var b strings.Builder
		if err := writeContinuationVerdict(&b, v); err != nil {
			t.Fatal(err)
		}
		report = strings.TrimSpace(b.String())
		return report, report[strings.LastIndex(report, "\n")+1:]
	}
	verdict = judgeContinuationLines(judgedLines(t, log(nil, nil)))
	if _, lastLine := printed(verdict); lastLine != "continuation-judge: PASS" {
		t.Errorf("a passed verdict ends with %q, want continuation-judge: PASS", lastLine)
	}
	growths, err := judgeContinuationGrowth(renamed, chunkRowBytes)
	if err != nil {
		t.Fatal(err)
	}
	verdict.addGrowth(growths)
	if report, lastLine := printed(verdict); verdict.Passed || !strings.HasPrefix(lastLine, "continuation-judge: FAIL: ") || !strings.Contains(report, "11 key rows") {
		t.Errorf("a run whose groups pass and whose last page reads the prefix judges as:\n%s\nwant a failed verdict that names the growth", report)
	}
}

// TestTheContinuationJudgeHoldsEachFilteredGroupOfMoreThanAPage holds addFilteredGroups to the
// check's rule for the filtered groups: a group whose list holds more keys than its own limit passes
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
			b.WriteString(withMembers(t, template, map[string]any{"user_agent": continuationAgent + form, "elapsed_ms": ms(i), "status": json.Number(status)}) + "\n")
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
		lines("filtered-project-rank-label", 50, fast) +
		lines("filtered-issues-status-key", 50, slow) + lines("filtered-issues-status-route-no-holder-advances", 50, slow)
	total := func(n int) *int { return &n }
	groups := []continuationFilteredGroup{
		{Form: "filtered-issues-status-open", Keys: 51_099, Limit: 250, Sent: 50, Continuations: 50},
		{Form: "filtered-issues-status-label", Keys: 7_661, Limit: 250, Sent: 50, Continuations: 50},
		{Form: "filtered-issues-status-advances", Keys: 39_405, Limit: 250, Sent: 50, Continuations: 49, Unlinked: 1},
		{Form: "filtered-limited-priority-none", Limit: 250, Sent: 2, Unanswered: 2},
		{Form: "filtered-project-status-route-no-holder", Keys: 233, Limit: 250, Sent: 50},
		{Form: "filtered-issues-status-updated", Keys: 160_597, Limit: 250, Sent: 50, Continuations: 50, PlainTotal: total(160_597)},
		{Form: "filtered-issues-rank-updated", Keys: 160_597, Limit: 250, Sent: 50, Continuations: 50, PlainTotal: total(160_596)},
		{Form: "filtered-project-status-closed10-label", Keys: 120, Limit: 250, Sent: 50, PlainTotal: total(121)},
		{Form: "filtered-project-rank-closed10-label", Keys: 120, Limit: 250, Sent: 50, PlainUnread: "no answer within 2m0s"},
		{Form: "filtered-issues-status-priority-none", Limit: 250, Sent: 50},
		{Form: "filtered-project-status-label", Keys: 120, Limit: 250, Sent: 50},
		{Form: "filtered-issues-status-priority", Keys: 51_000, Limit: 250, Sent: 50, Continuations: 50},
		{Form: "filtered-issues-rank-open", Keys: 51_099, Limit: 250, Sent: 50, Continuations: 50},
		{Form: "filtered-project-status-open", Keys: 120, Limit: 250, Sent: 50},
		{Form: "filtered-project-rank-open", Keys: 6_000, Limit: 250, Sent: 50, Continuations: 50},
		{Form: "filtered-limited-priority", Limit: 250, Sent: 2, Unanswered: 2},
		{Form: "filtered-issues-rank-priority-none", Limit: 250, Sent: 10, Unanswered: 2, Continuations: 8, Keys: 40_000},
		{Form: "filtered-project-rank-label", Keys: 251, Totals: []int{250, 251}, Limit: 250, Sent: 50, Continuations: 25},
		{Form: "filtered-issues-status-key", Keys: 250, Limit: 50, Sent: 50, Continuations: 50},
		{Form: "filtered-issues-status-route-no-holder-advances", Keys: 50, Limit: 50, Sent: 50},
	}
	verdict := judgeContinuationLines(judgedLines(t, log))
	if verdict.Outside["filtered-issues-status-open"] != 50 {
		t.Fatalf("before the filtered groups are added, %d of the open group's lines are outside the groups, want 50", verdict.Outside["filtered-issues-status-open"])
	}
	verdict.addFilteredGroups(judgedLines(t, log), groups)
	for form, want := range map[string]string{
		"filtered-issues-status-label":           "p95 320 ms",
		"filtered-issues-status-key":             "p95 320 ms",
		"filtered-issues-status-advances":        "1 of its first pages made no continuation of a list that holds more keys than a page",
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
	for _, form := range []string{"filtered-issues-status-open", "filtered-project-status-route-no-holder", "filtered-issues-status-route-no-holder-advances", "filtered-issues-status-updated"} {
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
	label := continuationFilter{Name: "label", Query: "label=api"}
	plan := filteredPlan{form: form, target: filteredTarget(continuationIssues, "status", label, continuationLimit), caller: "person-0", client: cost.client, limit: continuationLimit, filter: label}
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
		log.WriteString(withMembers(t, template, map[string]any{"user_agent": continuationAgent + form, "elapsed_ms": map[bool]int{true: 320, false: 60}[i >= 45], "status": 200}) + "\n")
	}
	verdict := judgeContinuationLines(nil)
	verdict.addFilteredGroups(judgedLines(t, log.String()), []continuationFilteredGroup{g})
	failures := strings.Join(continuationGroupOf(t, verdict, form).Failures, "; ")
	for _, want := range []string{"its first pages answer 2 totals: 250, 600", "2 of its first pages made no continuation of a list that holds more keys than a page", "p95 320 ms"} {
		if !strings.Contains(failures, want) {
			t.Errorf("the group fails with %q, want a failure naming %q", failures, want)
		}
	}
}

// TestAGroupCountedAboveItsLimitIsJudgedWhateverItsFirstPagesAnswer holds a filtered group to the
// count taken before the timing: its 50 first pages answer the keys of one page and no continuation
// and take 320 ms. Counted above its limit, the group fails for the continuations it did not make and
// for its latency, as does its window's dirty group, which has no count of its own. Counted at its
// limit it passes, as a small list on a copy of production's data does.
func TestAGroupCountedAboveItsLimitIsJudgedWhateverItsFirstPagesAnswer(t *testing.T) {
	const form = "filtered-issues-status-key"
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	for _, c := range []struct {
		name, form string
		counted    int
		want       []string
	}{
		{"counted above its limit", form, 250, []string{"50 of its first pages made no continuation of a list that holds more keys than a page", "p95 320 ms"}},
		{"the dirty group of a form counted above its limit", form + continuationDirtySuffix, 250, []string{"50 of its first pages made no continuation of a list that holds more keys than a page", "p95 320 ms"}},
		{"counted at its limit", form, 50, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600})
			fake.keeps = func(url.Values, int) int { return 50 }
			var calls []string
			cost := issuesCost(t, &fakeWindowDB{calls: &calls, pages: []relationVisibility{{Pages: 10_000, AllVisible: 9_950}}}, fake)
			cost.summary.Counted = []continuationCounted{{Form: form, Keys: c.counted, Limit: continuationSmallLimit}}
			named := continuationFilter{Name: "key", Query: "key=P01-1"}
			plan := filteredPlan{form: c.form, target: filteredTarget(continuationIssues, "status", named, continuationSmallLimit), caller: "person-0", client: cost.client, limit: continuationSmallLimit, filter: named}
			if err := cost.sendFilteredGroup(context.Background(), plan); err != nil {
				t.Fatalf("the filtered group failed: %v", err)
			}
			var log strings.Builder
			for range continuationFilteredRequests {
				log.WriteString(withMembers(t, template, map[string]any{"user_agent": continuationAgent + c.form, "elapsed_ms": 320, "status": 200}) + "\n")
			}
			verdict := judgeContinuationLines(nil)
			verdict.addFilteredGroups(judgedLines(t, log.String()), cost.summary.FilteredGroups)
			failures := continuationGroupOf(t, verdict, c.form).Failures
			if len(c.want) == 0 && len(failures) > 0 {
				t.Errorf("the group fails with %q, want a pass", failures)
			}
			for _, want := range c.want {
				if !strings.Contains(strings.Join(failures, "; "), want) {
					t.Errorf("the group fails with %q, want a failure naming %q", failures, want)
				}
			}
		})
	}
}

// TestTheContinuationJudgeHoldsIssueListTimesToOneRowForEachIssue holds requireIssueListTimes to
// Dispatch's rule for a table: a verdict passes where each reading of issue_list_times holds one row
// for each issue, and fails, naming the reading, where one holds a row fewer or more.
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

func scriptedQuietGate(start time.Time, bound time.Duration, reads [][]string, out io.Writer) *quietGate {
	clock, n := start, 0
	return &quietGate{
		command: "continuation-cost",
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

func scriptReads(n int, active ...string) [][]string {
	reads := make([][]string, n)
	for i := range reads {
		reads[i] = active
	}
	return reads
}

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
func TestTheContinuationCostWaitsForAQuietDatabase(t *testing.T) {
	const (
		feed  = "with written as materialized (select s.session_id, s.issue_key from session_issues"
		drift = "select i.key from issues i where i.tasks_version is distinct from"
	)
	start := time.Date(2026, 12, 4, 7, 8, 38, 0, time.UTC)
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
	if err == nil || !strings.Contains(err.Error(), "second-issues") || !strings.Contains(err.Error(), "600 s") ||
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
			return time.Now().Add(continuation.Life), nil
		}
		return time.Now(), nil
	}
	ctx := context.Background()
	renewed := map[string][]string{}
	for _, list := range []continuationList{withTotal(continuationIssues, 600), withTotal(newContinuationProjectList("P01"), 500)} {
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
	pglz            bool
}

func (f *fakeWindowDB) keysCompression(context.Context) (string, error) {
	if f.pglz {
		return "pglz", nil
	}
	return continuationKeysLZ4, nil
}

func (f *fakeWindowDB) record(call string) {
	f.mu.Lock()
	*f.calls = append(*f.calls, call)
	f.mu.Unlock()
}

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

func (f *fakeWindowDB) restore(_ context.Context, statement string) error {
	f.record("restore:" + statement)
	return f.execErrs[statement]
}

func (f *fakeWindowDB) autovacuum(context.Context) (autovacuumReading, error) {
	f.record("autovacuum")
	reading := f.autovacuums[min(f.autovacuumReads, len(f.autovacuums)-1)]
	f.autovacuumReads++
	return reading, nil
}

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
		Label:        "api",
		Updated:      []time.Time{at(9), at(10), at(11)},
		Closed:       []time.Time{at(1), at(2), at(3)},
		ClosedMedian: at(4),
		Priorities:   []string{"priority-01", "priority-02"},
		Keys:         []string{"P01-1", "P01-2"},
		Subtree:      continuationSubtree{Root: "P01-7", Project: "P01", Below: 300},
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
// request, and still puts autovacuum back on, naming that failure too where it fails; a window
// that measured its request but could not put autovacuum back on is a harness failure naming that;
// and a window whose turn-off failed puts autovacuum back on before it ends.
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
	lastPage := newContinuationPageCheck("measure-last-project", 0, continuationLimit, 1)
	read, again, err := cost.measureWindow(context.Background(), lastPage, "/api/v2/projects/P01/issues?limit=250&page_token=tok")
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
		"restore:" + continuationTablesAutovacuumResetStatement,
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
	_, _, err = failCost.measureWindow(context.Background(), lastPage, "/api/v2/projects/P01/issues?limit=250&page_token=tok")
	if err == nil || !strings.Contains(err.Error(), "vacuum") || !strings.Contains(err.Error(), "permission denied") ||
		!strings.Contains(err.Error(), "autovacuum back on") || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("a failing vacuum and a failing reset ended measureWindow with %v, want a harness failure (no verdict) naming both and their causes", err)
	}
	if !slices.Equal(failCalls, []string{"exec:" + continuationTablesAutovacuumOffStatement, callVacuum, "restore:" + continuationTablesAutovacuumResetStatement}) {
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
	read, _, err = resetCost.measureWindow(context.Background(), lastPage, "/api/v2/projects/P01/issues?limit=250&page_token=tok")
	if err == nil || !strings.Contains(err.Error(), "autovacuum back on") || !strings.Contains(err.Error(), "lock timeout") || read != (pageRead{}) {
		t.Errorf("a window that could not put autovacuum back on answered %+v and %v, want no read and a harness failure naming the reset and its cause", read, err)
	}

	var offCalls []string
	offCost := &continuationCost{
		client: newContinuationClient(server.URL, "test-bearer-not-a-secret"),
		db: &fakeWindowDB{
			calls:         &offCalls,
			windows:       []counterWindow{fixtures["second"]},
			execErrs:      map[string]error{continuationTablesAutovacuumOffStatement: context.Canceled},
			boundaryValue: 1_796_361_240_000_000,
		},
		sleep: func(time.Duration) {},
		out:   t.TempDir(),
	}
	_, _, err = offCost.measureWindow(context.Background(), lastPage, "/api/v2/projects/P01/issues?limit=250&page_token=tok")
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "autovacuum off") {
		t.Errorf("a window whose autovacuum change failed ended with %v, want a harness failure naming it", err)
	}
	if want := []string{"exec:" + continuationTablesAutovacuumOffStatement, "restore:" + continuationTablesAutovacuumResetStatement}; !slices.Equal(offCalls, want) {
		t.Errorf("after a failed autovacuum change the window ran %v, want %v: autovacuum put back on and nothing measured", offCalls, want)
	}

	var wrongCalls []string
	wrongDB := &fakeWindowDB{calls: &wrongCalls, windows: []counterWindow{fixtures["second"]}, boundaryValue: 1_796_361_240_000_000}
	wrongCost := &continuationCost{client: newContinuationClient(server.URL, "test-bearer-not-a-secret"), db: wrongDB, sleep: func(time.Duration) {}, out: t.TempDir()}
	_, _, err = wrongCost.measureWindow(context.Background(), newContinuationPageCheck("measure-last-project", 500, continuationLimit, 550), "/api/v2/projects/P01/issues?limit=250&page_token=tok")
	var wrong *wrongListError
	if !errors.As(err, &wrong) || !strings.Contains(err.Error(), "measure-last-project: the page at place 500 answered 1 issues of a total of 1, not 50 of 550") {
		t.Errorf("a measured page of another list ended the window with %v, want it as a wrong list", err)
	}
	if want := []string{
		"exec:" + continuationTablesAutovacuumOffStatement, callVacuum, "boundary", "boundary", "counters:1:before:1", "counters:1:before:2",
		"restore:" + continuationTablesAutovacuumResetStatement,
	}; !slices.Equal(wrongCalls, want) {
		t.Errorf("after a wrong measured page the window ran %v, want no counters read after it and no second try: %v", wrongCalls, want)
	}
}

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
		client: newContinuationClient(server.URL, "test-bearer-not-a-secret"), db: db, gate: gate, sleep: func(time.Duration) {}, out: t.TempDir(), titleWord: continuationTitleWord,
		summary: continuationCostSummary{Started: start.UTC(), BaseURL: server.URL, Caller: "person-0", QuietWaitBoundSeconds: int64(defaultQuietWait / time.Second)},
	}
}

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
func TestTheContinuationPhasesReadTheIssuesPagesRightAfterTheirFirstWait(t *testing.T) {
	var calls []string
	db := &fakeWindowDB{calls: &calls, pages: []relationVisibility{{Pages: 15_000, AllVisible: 412}, {Pages: 15_012, AllVisible: 15_008}}}
	cost := issuesCost(t, db, newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 500}))
	ctx := context.Background()
	for _, list := range []continuationList{withTotal(continuationIssues, 600), withTotal(newContinuationProjectList("P01"), 500)} {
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

var (
	callAutovacuumOff   = "exec:" + continuationAutovacuumOffStatement
	callDirty           = "exec:" + continuationDirtyStatement
	callAnalyze         = "exec:" + continuationAnalyzeIssuesStatement
	callAutovacuumReset = "restore:" + continuationAutovacuumResetStatement
	callLogAutovacuum   = "exec:" + continuationLogAutovacuumStatement
	callLogReset        = "restore:" + continuationLogAutovacuumResetStatement
	callVacuum          = "exec:" + continuationVacuumStatement
)

// TestTheContinuationDirtyGroupRunsBetweenAutovacuumOffAndItsReset holds a dirty group
// (continuationCost.dirtyGroup) over the fake database and the fake Dispatch: it turns autovacuum
// off on issues, dirties a tenth of the heap's pages, analyzes issues, reads and keeps the pages,
// waits through the gate (a later wait, 5 quiet reads), reads pg_stat_wal, sends 200 first pages
// as first-<list>-dirty10, reads pg_stat_wal again and puts autovacuum back, in that order and
// with no vacuum; the reading reaches summary.json with the rows dirtied and report.md in one
// line, and the WAL between the two readings reaches summary.json and report.md as the group's
// own; and autovacuum goes back when the group's first pages answer no link, which ends it as a
// list that is not whole (the run's failed verdict), and when a statement of it fails (the update,
// whose failure ends the group before any reading), a harness failure; a reset that fails beside a
// failed group leaves both errors named. A group that fails, or that is not the last, sets no
// log_autovacuum_min_duration and reads no autovacuum_count.
func TestTheContinuationDirtyGroupRunsBetweenAutovacuumOffAndItsReset(t *testing.T) {
	ctx := context.Background()
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 8_950}}
	cost, calls := dirtyScenario(t, &fakeWindowDB{pages: pages, dirtied: 1_000}, map[string]int{"/api/v2/issues": 600})
	if err := cost.dirtyGroup(ctx, withTotal(continuationIssues, 600), false); err != nil {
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

	failed, failedCalls := dirtyScenario(t, &fakeWindowDB{pages: pages, dirtied: 1_000}, map[string]int{"/api/v2/issues": 100})
	err := failed.dirtyGroup(ctx, withTotal(continuationIssues, 100), true)
	var wrong *wrongListError
	if !errors.As(err, &wrong) || !strings.Contains(err.Error(), "first-issues-dirty10") {
		t.Errorf("a dirty group whose first pages made no continuation ended with %v, want a list that is not whole, naming its form", err)
	}
	if got, want := callRuns(*failedCalls), []string{callAutovacuumOff, callDirty, callAnalyze, "issues-pages", "quiet-read×5", walBefore, "request:first-issues-dirty10×200", callAutovacuumReset}; !slices.Equal(got, want) {
		t.Errorf("the failed dirty group ran %v, want %v: no WAL reading after the failed group, autovacuum put back, no setting of log_autovacuum_min_duration and no wait for an autovacuum", got, want)
	}

	statementDB := &fakeWindowDB{pages: pages, execErrs: map[string]error{continuationDirtyStatement: errors.New("deadlock detected")}}
	statementCost, statementCalls := dirtyScenario(t, statementDB, map[string]int{"/api/v2/issues": 600})
	err = statementCost.dirtyGroup(ctx, withTotal(continuationIssues, 600), false)
	if err == nil || !strings.Contains(err.Error(), "deadlock detected") || !strings.Contains(err.Error(), "update public.issues set last_seq = last_seq") {
		t.Errorf("a failing update ended the dirty group with %v, want a harness failure naming the statement and its cause", err)
	}
	if got, want := callRuns(*statementCalls), []string{callAutovacuumOff, callDirty, callAutovacuumReset}; !slices.Equal(got, want) {
		t.Errorf("after a failing update the dirty group ran %v, want %v", got, want)
	}

	resetDB := &fakeWindowDB{pages: pages, dirtied: 1_000, execErrs: map[string]error{continuationAutovacuumResetStatement: errors.New("permission denied for table issues")}}
	resetCost, _ := dirtyScenario(t, resetDB, map[string]int{"/api/v2/issues": 100})
	err = resetCost.dirtyGroup(ctx, withTotal(continuationIssues, 100), false)
	if err == nil || !strings.Contains(err.Error(), "first-issues-dirty10") || !strings.Contains(err.Error(), "permission denied for table issues") ||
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
	err := cost.dirtyGroup(context.Background(), withTotal(continuationIssues, 600), true)
	if err == nil || !strings.Contains(err.Error(), "dirtied 500 of the 10000 pages") || !strings.Contains(err.Error(), "9% to 12%") {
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

func TestTheContinuationWindowDirtyGroupsRunForEachWindowThatKeepsHalfTheList(t *testing.T) {
	ctx := context.Background()
	filters := []continuationFilter{
		{Name: "label", Query: "label=api"},
		{Name: "updated", Query: "updated_from=2026-06-09T06%3A49%3A58Z", compared: true, dirtied: true},
		{Name: "updated-label", Query: "updated_from=2026-06-09T06%3A49%3A58Z&label=api", compared: true, dirtied: true},
		{Name: "updated10", Query: "updated_from=2026-06-11T06%3A49%3A58Z", compared: true, dirtied: true},
		{Name: "closed", Query: "closed_from=2026-06-01T06%3A49%3A58Z", compared: true, dirtied: true},
		{Name: "closed-label", Query: "closed_from=2026-06-01T06%3A49%3A58Z&label=api", compared: true, dirtied: true},
		{Name: "updated10-label", Query: "updated_from=2026-06-11T06%3A49%3A58Z&label=api", compared: true, dirtied: true},
		{Name: "updated-to", Query: "updated_to=2026-06-10T06%3A49%3A58Z", compared: true},
	}
	keys := map[string]int{"status-label": 600, "status-updated": 540, "status-updated-label": 500, "status-updated10": 299,
		"status-closed": 300, "status-closed-label": 300, "status-updated10-label": 299, "status-updated-to": 540, "rank-updated10": 540}
	scenario := func(db *fakeWindowDB, total int) (*continuationCost, *[]string) {
		cost, calls := dirtyScenario(t, db, map[string]int{"/api/v2/issues": total})
		cost.summary.Lists = []continuationListSummary{{continuationList: withTotal(continuationIssues, total)}}
		cost.summary.Filters = filters
		for _, sort := range []string{"status", "rank"} {
			for _, f := range filters {
				if n, ok := keys[sort+"-"+f.Name]; ok {
					cost.summary.FilteredGroups = append(cost.summary.FilteredGroups, continuationFilteredGroup{
						Form: continuationFilteredPrefix + "issues-" + sort + "-" + f.Name, Target: filteredTarget(continuationIssues, sort, f, continuationLimit), Keys: n, Limit: continuationLimit,
					})
				}
			}
		}
		return cost, calls
	}
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 8_950}}
	cost, calls := scenario(&fakeWindowDB{pages: pages, dirtied: 1_000}, 600)
	if err := cost.windowDirtyGroups(ctx); err != nil {
		t.Fatalf("the window dirty groups failed: %v", err)
	}
	var want []string
	wantForms := []string{"filtered-issues-status-updated-dirty10", "filtered-issues-status-updated-label-dirty10",
		"filtered-issues-status-closed-dirty10", "filtered-issues-status-closed-label-dirty10"}
	for _, form := range wantForms {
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
	if len(added) != 4 {
		t.Fatalf("summary.json adds %d dirty window groups, want 4: %+v", len(added), added)
	}
	for i, filter := range []int{1, 2, 4, 5} {
		if g := added[i]; g.Form != wantForms[i] || g.Target != filteredTarget(continuationIssues, "status", filters[filter], continuationLimit) ||
			g.Continuations != 50 || g.Keys != 600 || g.PlainTotal == nil || *g.PlainTotal != 600 {
			t.Errorf("summary.json adds group %+v, want %s at its original target with 50 continuations and both totals 600", g, wantForms[i])
		}
	}
	if len(summary.IssuesVisibility) != 5 {
		t.Fatalf("summary.json holds %d visibility readings, want the first-page reading and four dirtied windows", len(summary.IssuesVisibility))
	}
	for i, form := range wantForms {
		if kept := summary.IssuesVisibility[i+1]; kept.Phase != form || kept.RowsDirtied != 1_000 {
			t.Errorf("summary.json holds issues_visibility %+v, want %s with 1,000 dirtied rows", kept, form)
		}
	}

	odd, _ := scenario(&fakeWindowDB{pages: pages, dirtied: 1_000}, 601)
	if err := odd.windowDirtyGroups(ctx); err != nil {
		t.Fatal(err)
	}
	if added := odd.summary.FilteredGroups[len(keys):]; len(added) != 2 || added[0].Form != wantForms[0] || added[1].Form != wantForms[1] {
		t.Errorf("a list of 601 selected dirty groups %+v, want only the two groups above 300 keys", added)
	}

	failed, failedCalls := scenario(&fakeWindowDB{pages: pages, execErrs: map[string]error{continuationDirtyStatement: errors.New("deadlock detected")}}, 600)
	err := failed.windowDirtyGroups(ctx)
	if err == nil || !strings.Contains(err.Error(), "deadlock detected") {
		t.Errorf("a failing update ended the window dirty groups with %v, want a harness failure naming its cause", err)
	}
	if got, want := callRuns(*failedCalls), []string{callAutovacuumOff, callDirty, callAutovacuumReset}; !slices.Equal(got, want) {
		t.Errorf("after a failing update the window dirty groups ran %v, want %v", got, want)
	}
}

func TestTheContinuationCheckpointPollNamesEachCheckpointItFound(t *testing.T) {
	base := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	type reading struct {
		begin, end, start int
		done              int64
		idle              bool
		err               error
	}
	first := func(start, by int) checkpointSpan {
		return checkpointSpan{Start: at(start), CompletionBy: at(by), PossibleOverlap: true, Reason: "pg_control_checkpoint()"}
	}
	shown := func(start, after, by int) checkpointSpan {
		return checkpointSpan{Start: at(start), CompletionAfter: at(after), CompletionBy: at(by), PossibleOverlap: true, Reason: "pg_control_checkpoint()"}
	}
	running := func(since int) checkpointSpan {
		return checkpointSpan{PossibleSince: at(since), PossibleOverlap: true, Reason: "a checkpoint possibly still running"}
	}
	poll := func(t *testing.T, readings []reading, stopAfter, stoppedAt int) (checkpointsPolled, error) {
		t.Helper()
		next, clock := 0, at(readings[0].begin)
		stop := &checkpointPollStop{since: clock, done: make(chan struct{})}
		p := checkpointPoll{
			read: func(ctx context.Context) (checkpointReading, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("a checkpoint read has no deadline of its own")
				}
				if next == len(readings) {
					return checkpointReading{}, errors.New("the poll read past the scripted samples")
				}
				r := readings[next]
				next++
				clock = at(r.end)
				return checkpointReading{Start: at(r.start), Done: r.done, Idle: r.idle}, r.err
			},
			sleep: func(context.Context) bool {
				if next == stopAfter {
					stop.at, stop.deadline = at(stoppedAt), time.Now().Add(time.Minute)
					close(stop.done)
				}
				if next < len(readings) {
					clock = at(readings[next].begin)
				}
				return true
			},
			now:    func() time.Time { return clock },
			settle: 6 * time.Second,
		}
		polled, err := p.run(context.Background(), stop)
		if err == nil && !polled.Settled && clock != at(stoppedAt+18) {
			t.Errorf("an unsettled poll ended at %s, want its deadline %s", clock, at(stoppedAt+18))
		}
		return polled, err
	}
	idle := func(from reading) []reading {
		readings := []reading{from}
		for second := from.end + 2; second <= from.end+18; second += 2 {
			readings = append(readings, reading{begin: second, end: second, start: from.start, done: from.done, idle: true})
		}
		return readings
	}
	group := func(form string, s, elapsedMs int) accessLine {
		return accessLine{At: at(s), UserAgent: continuationAgent + form, ElapsedMs: int64(elapsedMs)}
	}

	t.Run("a run with no completion beside its groups names only the checkpoint before it", func(t *testing.T) {
		polled, err := poll(t, []reading{
			{begin: 100, end: 100, start: 0, done: 5},
			{begin: 102, end: 102, start: 0, done: 5, idle: true},
			{begin: 104, end: 104, start: 103, done: 6},
			{begin: 106, end: 106, start: 103, done: 6, idle: true},
			{begin: 108, end: 108, start: 103, done: 6, idle: true},
		}, 1, 101)
		if want := []checkpointSpan{first(0, 100), shown(103, 102, 104)}; err != nil || !polled.Settled || polled.Settle != "6s" || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a poll settled by a checkpoint after its stop answered %+v, %v; want settled with %v and no open span", polled, err, want)
		}
		v := continuationVerdict{Groups: []continuationGroup{{Name: "early"}, {Name: "during"}}}
		v.markCheckpoints([]accessLine{group("early", 100, 200), group("during", 101, 500)}, polled.Spans, "the poll")
		if want := []string{"possible overlap: started 13:00:00.000, completion at or before 13:01:40.000 (pg_control_checkpoint())"}; !slices.Equal(v.Groups[0].Checkpoints, want) || len(v.Groups[1].Checkpoints) != 0 {
			t.Errorf("the groups name %q and %q, want %q on the group before the first sample's return and nothing on the one after it", v.Groups[0].Checkpoints, v.Groups[1].Checkpoints, want)
		}
	})

	t.Run("a completion between samples is bounded by the reads around it", func(t *testing.T) {
		readings := append([]reading{{begin: 100, end: 103, start: 0, done: 5}, {begin: 104, end: 108, start: 70, done: 6}}, idle(reading{begin: 110, end: 110, start: 70, done: 6, idle: true})...)
		polled, err := poll(t, readings, 2, 108)
		if want := []checkpointSpan{first(0, 103), shown(70, 100, 108), running(100)}; err != nil || polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a completion seen by a long read answered %+v, %v; want %v", polled, err, want)
		}
	})

	t.Run("only a completed checkpoint that started after the stop settles", func(t *testing.T) {
		polled, err := poll(t, []reading{
			{begin: 100, end: 100, start: 0, done: 5},
			{begin: 102, end: 102, start: 90, done: 6},
			{begin: 104, end: 104, start: 101, done: 7},
			{begin: 106, end: 106, start: 101, done: 7, idle: true},
			{begin: 108, end: 108, start: 101, done: 7, idle: true},
		}, 1, 100)
		if want := []checkpointSpan{first(0, 100), shown(90, 100, 102), shown(101, 102, 104)}; err != nil || !polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a poll whose running checkpoint completed after its stop answered %+v, %v; want it settled only by the one that started after the stop, %v", polled, err, want)
		}
	})

	t.Run("a checkpoint that started at the stop does not settle", func(t *testing.T) {
		readings := append([]reading{{begin: 100, end: 100, start: 0, done: 5}}, idle(reading{begin: 102, end: 102, start: 102, done: 6})...)
		polled, err := poll(t, readings, 1, 102)
		if want := []checkpointSpan{first(0, 100), shown(102, 100, 102), running(102)}; err != nil || polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a checkpoint whose start equals the stop answered %+v, %v; want %v", polled, err, want)
		}
	})

	t.Run("a count beyond the checkpoints shown names the ones pg_control missed", func(t *testing.T) {
		polled, err := poll(t, []reading{
			{begin: 100, end: 100, start: 0, done: 5},
			{begin: 102, end: 102, start: 101, done: 6},
			{begin: 104, end: 104, start: 101, done: 6, idle: true},
			{begin: 106, end: 106, start: 101, done: 6, idle: true},
			{begin: 108, end: 108, start: 107, done: 8},
			{begin: 110, end: 110, start: 107, done: 8, idle: true},
			{begin: 112, end: 112, start: 107, done: 8, idle: true},
		}, 1, 105)
		missed := checkpointSpan{PossibleSince: at(101), CompletionBy: at(108), PossibleOverlap: true, Reason: "a completed checkpoint pg_control did not show"}
		if want := []checkpointSpan{first(0, 100), shown(101, 100, 102), shown(107, 106, 108), missed}; err != nil || !polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("two completions with one new checkpoint_time answered %+v, %v; want %v", polled, err, want)
		}
		v := continuationVerdict{Groups: []continuationGroup{{Name: "between"}}}
		v.markCheckpoints([]accessLine{group("between", 104, 1_000)}, polled.Spans, "the poll")
		if want := []string{"possible overlap: a completed checkpoint pg_control did not show, from 13:01:41.000 to 13:01:48.000"}; !slices.Equal(v.Groups[0].Checkpoints, want) {
			t.Errorf("a group between the shown checkpoints names %q, want the missed one %q", v.Groups[0].Checkpoints, want)
		}
	})

	t.Run("a count trailing pg_control by a sample names no missed checkpoint", func(t *testing.T) {
		polled, err := poll(t, []reading{
			{begin: 100, end: 100, start: 0, done: 5},
			{begin: 102, end: 102, start: 101, done: 5},
			{begin: 104, end: 104, start: 101, done: 6, idle: true},
			{begin: 106, end: 106, start: 101, done: 6, idle: true},
		}, 1, 100)
		if want := []checkpointSpan{first(0, 100), shown(101, 100, 102)}; err != nil || !polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a count one sample behind answered %+v, %v; want %v", polled, err, want)
		}
	})

	t.Run("a miss hidden behind two counts trailing pg_control is named from where the count last balanced", func(t *testing.T) {
		polled, err := poll(t, []reading{
			{begin: 100, end: 100, start: 90, done: 5},
			{begin: 104, end: 104, start: 103, done: 6},
			{begin: 106, end: 106, start: 105, done: 7},
			{begin: 108, end: 108, start: 105, done: 8, idle: true},
		}, 1, 102)
		pgControl := []checkpointSpan{first(90, 100), shown(103, 100, 104), shown(105, 104, 106)}
		if err != nil || !polled.Settled || len(polled.Spans) != 4 || !slices.Equal(polled.Spans[:3], pgControl) {
			t.Fatalf("a miss hidden behind two trailing counts answered %+v, %v; want it settled with %v and one missed checkpoint", polled, err, pgControl)
		}
		missed := polled.Spans[3]
		if want := (checkpointSpan{PossibleSince: at(90), CompletionBy: at(108), PossibleOverlap: true, Reason: missed.Reason}); missed != want {
			t.Fatalf("the missed checkpoint's span is %v, want %v, from A's start, the earliest B could start, to the fourth sample", missed, want)
		}
		v := continuationVerdict{Groups: []continuationGroup{{Name: "beside-b"}}}
		v.markCheckpoints([]accessLine{group("beside-b", 102, 1_000)}, polled.Spans, "the poll")
		if want := []string{missed.String()}; !slices.Equal(v.Groups[0].Checkpoints, want) {
			t.Errorf("a group between A's sample and C's start names %q, want the missed checkpoint %q", v.Groups[0].Checkpoints, want)
		}
	})

	t.Run("a miss hidden behind a longer chain of trailing counts holds the poll until the count shows it", func(t *testing.T) {
		chain := []reading{
			{begin: 100, end: 100, start: 90, done: 5},
			{begin: 104, end: 104, start: 103, done: 6},
			{begin: 106, end: 106, start: 105, done: 7},
			{begin: 108, end: 108, start: 107, done: 8},
		}
		pgControl := []checkpointSpan{first(90, 100), shown(103, 100, 104), shown(105, 104, 106), shown(107, 106, 108)}
		polled, err := poll(t, append(slices.Clone(chain), reading{begin: 110, end: 110, start: 107, done: 9, idle: true}), 1, 102)
		if err != nil || !polled.Settled || len(polled.Spans) != 5 || !slices.Equal(polled.Spans[:4], pgControl) {
			t.Fatalf("a chain of trailing counts answered %+v, %v; want it settled only after the count shows the missed checkpoint, with %v and that one", polled, err, pgControl)
		}
		missed := polled.Spans[4]
		if want := (checkpointSpan{PossibleSince: at(90), CompletionBy: at(110), PossibleOverlap: true, Reason: missed.Reason}); missed != want {
			t.Fatalf("the missed checkpoint's span is %v, want %v, from A's start to the fifth sample", missed, want)
		}

		failure := errors.New("connection reset")
		polled, err = poll(t, append(slices.Clone(chain), reading{begin: 110, end: 110, err: failure}), 0, 0)
		if want := append(slices.Clone(pgControl), running(90)); !errors.Is(err, failure) || polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a poll that failed with the miss still hidden answered %+v, %v; want its cause and %v", polled, err, want)
		}
	})

	t.Run("a count trailing pg_control past a repeated sample names the miss once the checkpointer sleeps", func(t *testing.T) {
		polled, err := poll(t, []reading{
			{begin: 100, end: 100, start: 90, done: 5},
			{begin: 104, end: 104, start: 103, done: 6},
			{begin: 106, end: 106, start: 103, done: 6},
			{begin: 108, end: 108, start: 103, done: 7, idle: true},
		}, 1, 102)
		pgControl := []checkpointSpan{first(90, 100), shown(103, 100, 104)}
		if err != nil || !polled.Settled || len(polled.Spans) != 3 || !slices.Equal(polled.Spans[:2], pgControl) {
			t.Fatalf("a count trailing past a repeated sample answered %+v, %v; want it settled with %v and one missed checkpoint", polled, err, pgControl)
		}
		missed := polled.Spans[2]
		if want := (checkpointSpan{PossibleSince: at(90), CompletionBy: at(108), PossibleOverlap: true, Reason: missed.Reason}); missed != want {
			t.Fatalf("the missed checkpoint's span is %v, want %v, from A's start, the earliest B could start, to the idle sample", missed, want)
		}
	})

	t.Run("an unsettled end keeps a checkpoint possibly running from the newest completion", func(t *testing.T) {
		readings := append([]reading{{begin: 100, end: 100, start: 0, done: 5}, {begin: 102, end: 102, start: 101, done: 6}}, idle(reading{begin: 104, end: 104, start: 101, done: 6, idle: true})...)
		polled, err := poll(t, readings, 2, 102)
		if want := []checkpointSpan{first(0, 100), shown(101, 100, 102), running(101)}; err != nil || polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a poll with no checkpoint after its stop answered %+v, %v; want %v", polled, err, want)
		}
	})

	t.Run("a count that falls fails the poll", func(t *testing.T) {
		polled, err := poll(t, []reading{{begin: 100, end: 100, start: 0, done: 5}, {begin: 102, end: 102, start: 0, done: 3}}, 0, 0)
		if err == nil || polled.Settled || !slices.Equal(polled.Spans, []checkpointSpan{first(0, 100), running(0)}) {
			t.Fatalf("a num_done that fell from 5 to 3 answered %+v, %v; want an error and the samples before it", polled, err)
		}
	})

	t.Run("a read failure keeps the samples before it", func(t *testing.T) {
		failure := errors.New("connection reset")
		polled, err := poll(t, []reading{
			{begin: 100, end: 100, start: 0, done: 5},
			{begin: 102, end: 102, start: 70, done: 6},
			{begin: 104, end: 104, err: failure},
		}, 0, 0)
		if want := []checkpointSpan{first(0, 100), shown(70, 100, 102), running(0)}; !errors.Is(err, failure) || polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a failed read answered %+v, %v; want its cause and %v", polled, err, want)
		}
	})

	t.Run("a first read failure leaves the whole poll uncertain", func(t *testing.T) {
		failure := errors.New("permission denied for function pg_control_checkpoint")
		polled, err := poll(t, []reading{{begin: 100, end: 100, err: failure}}, 0, 0)
		if want := []checkpointSpan{running(100)}; !errors.Is(err, failure) || polled.Settled || !slices.Equal(polled.Spans, want) {
			t.Fatalf("a failed first read answered %+v, %v; want its cause and %v", polled, err, want)
		}
	})

	for _, firstBlocks := range []bool{true, false} {
		name := "a blocked later read ends at the stop's deadline"
		if firstBlocks {
			name = "a blocked first read ends at the stop's deadline"
		}
		t.Run(name, func(t *testing.T) {
			entered, exited := make(chan struct{}), make(chan struct{})
			reads := 0
			cost := &continuationCost{checkpoints: &checkpointPoll{
				read: func(ctx context.Context) (checkpointReading, error) {
					reads++
					if !firstBlocks && reads == 1 {
						return checkpointReading{Start: at(0), Done: 5}, nil
					}
					close(entered)
					<-ctx.Done()
					close(exited)
					return checkpointReading{}, ctx.Err()
				},
				sleep:  func(context.Context) bool { return true },
				now:    func() time.Time { return at(100) },
				settle: 10 * time.Millisecond,
			}}
			stop, cancelAndWait := cost.startCheckpointPoll(context.Background())
			defer cancelAndWait()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("the checkpoint read did not start")
			}
			began := time.Now()
			polled, err := stop()
			if elapsed := time.Since(began); elapsed > time.Second || err != nil || polled.Settled {
				t.Fatalf("a blocked read stopped after %s with %+v, %v; want unsettled within the deadline", elapsed, polled, err)
			}
			select {
			case <-exited:
			default:
				t.Fatal("the stop returned before the blocked read did")
			}
			since := 0
			if firstBlocks {
				since = 100
			}
			if last := polled.Spans[len(polled.Spans)-1]; last != running(since) {
				t.Fatalf("a poll that reached its deadline ended with %+v, want %+v", last, running(since))
			}
			again, againErr := stop()
			if againErr != nil || !slices.Equal(again.Spans, polled.Spans) || again.Settled != polled.Settled {
				t.Fatalf("a second stop answered %+v, %v, want the first one's %+v", again, againErr, polled)
			}
		})
	}

	t.Run("cancellation joins the read before its connection can close", func(t *testing.T) {
		entered, canceled, releaseRead, exited := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(releaseRead) })
		var connectionClosed atomic.Bool
		cost := &continuationCost{checkpoints: &checkpointPoll{
			read: func(ctx context.Context) (checkpointReading, error) {
				close(entered)
				<-ctx.Done()
				close(canceled)
				<-releaseRead
				if connectionClosed.Load() {
					t.Error("the connection closed before its read returned")
				}
				close(exited)
				return checkpointReading{}, ctx.Err()
			},
			now: time.Now, settle: time.Minute,
		}}
		stop, cancelAndWait := cost.startCheckpointPoll(context.Background())
		defer func() { release(); cancelAndWait() }()
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("the checkpoint read did not start")
		}
		joined := make(chan struct{})
		go func() {
			cancelAndWait()
			connectionClosed.Store(true)
			close(joined)
		}()
		select {
		case <-canceled:
		case <-time.After(time.Second):
			t.Fatal("cancellation did not reach the checkpoint read")
		}
		select {
		case <-joined:
			t.Error("cancellation returned while the read still owned its connection")
		default:
		}
		release()
		select {
		case <-joined:
		case <-time.After(time.Second):
			t.Fatal("cancellation did not join the returned read")
		}
		select {
		case <-exited:
		default:
			t.Fatal("the read did not return before its connection closed")
		}
		if polled, err := stop(); err != nil || polled.Settled {
			t.Fatalf("stopping an already canceled poll answered %+v, %v", polled, err)
		}
	})
}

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

	t.Run("sampled completion marks only possible overlap through its upper bound", func(t *testing.T) {
		sampled := []checkpointSpan{{
			Start: at("21:44:20.000"), CompletionAfter: at("21:44:40.000"), CompletionBy: at("21:44:50.500"),
			PossibleOverlap: true, Reason: "pg_control_checkpoint()",
		}}
		v := continuationVerdict{Groups: []continuationGroup{{Name: "first-issues"}, {Name: "second-issues"}, {Name: "last-issues"}, {Name: "first-project"}, {Name: "second-project"}}}
		v.markCheckpoints(lines, sampled, "sampled completion bounds")
		want := map[string][]string{
			"second-issues": {"possible overlap: started 21:44:20.000, completion between 21:44:40.000 and 21:44:50.500 (pg_control_checkpoint())"},
			"first-project": {"possible overlap: started 21:44:20.000, completion between 21:44:40.000 and 21:44:50.500 (pg_control_checkpoint())"},
		}
		for _, g := range v.Groups {
			if !slices.Equal(g.Checkpoints, want[g.Name]) {
				t.Errorf("sampled attribution for %s is %q, want %q", g.Name, g.Checkpoints, want[g.Name])
			}
		}
	})

	t.Run("an asynchronous baseline can overlap requests before its return", func(t *testing.T) {
		v := continuationVerdict{Groups: []continuationGroup{{Name: "first-issues"}, {Name: "second-issues"}, {Name: "last-issues"}}}
		v.markCheckpoints(lines, []checkpointSpan{{
			Start: at("21:44:00.000"), CompletionBy: at("21:44:25.000"),
			PossibleOverlap: true, Reason: "pg_control_checkpoint()",
		}}, "an asynchronous baseline")
		want := "possible overlap: started 21:44:00.000, completion at or before 21:44:25.000 (pg_control_checkpoint())"
		for _, g := range v.Groups {
			var expected []string
			if g.Name != "last-issues" {
				expected = []string{want}
			}
			if !slices.Equal(g.Checkpoints, expected) {
				t.Errorf("baseline attribution for %s is %q, want %q", g.Name, g.Checkpoints, expected)
			}
		}
	})

	t.Run("checkpoints pg_control never showed overlap from their bound", func(t *testing.T) {
		missed := checkpointSpan{PossibleSince: at("21:44:20.000"), CompletionBy: at("21:45:00.000"), PossibleOverlap: true, Reason: "a completed checkpoint pg_control did not show"}
		running := checkpointSpan{PossibleSince: at("21:44:20.000"), PossibleOverlap: true, Reason: "a checkpoint possibly still running"}
		v := continuationVerdict{Groups: []continuationGroup{{Name: "first-issues"}, {Name: "second-issues"}, {Name: "last-issues"}, {Name: "second-project"}}}
		v.markCheckpoints(lines, []checkpointSpan{missed, running}, "sampled checkpoints")
		missedText := "possible overlap: a completed checkpoint pg_control did not show, from 21:44:20.000 to 21:45:00.000"
		runningText := "possible overlap: a checkpoint possibly still running, from 21:44:20.000 to the poll's end"
		want := map[string][]string{"second-issues": {missedText, runningText}, "last-issues": {missedText, runningText}, "second-project": {runningText}}
		for _, g := range v.Groups {
			if !slices.Equal(g.Checkpoints, want[g.Name]) {
				t.Errorf("the group %s names %q, want %q", g.Name, g.Checkpoints, want[g.Name])
			}
		}
	})
}

// TestTheContinuationCostWaitsForOneAutovacuumOfIssuesAfterItsLastDirtyGroup holds the end of the
// last dirty group over the fake database and its fake clock: the group sets
// log_autovacuum_min_duration to 0 on issues, reads autovacuum_count, puts autovacuum back, polls
// autovacuum_count every 5 s until it rises, reads issues' pages and takes the setting off, in
// that order; summary.json and report.md record the time the autovacuum started (last_autovacuum),
// how long the wait took from the reset (10 s over three polls), both counts and the pages after
// it; and a count that never rises is a timeout after 600 s, 121 polls, recorded as a timeout and
// no failure, with the setting taken off all the same.
func TestTheContinuationCostWaitsForOneAutovacuumOfIssuesAfterItsLastDirtyGroup(t *testing.T) {
	ctx := context.Background()
	started := time.Date(2026, 12, 4, 15, 7, 31, 0, time.UTC)
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 8_950}, {Pages: 10_002, AllVisible: 10_002}}
	db := &fakeWindowDB{pages: pages, dirtied: 1_000, autovacuums: []autovacuumReading{{Count: 7}, {Count: 7}, {Count: 7}, {Count: 8, Last: &started}}}
	cost, calls := dirtyScenario(t, db, map[string]int{"/api/v2/issues": 600})
	if err := cost.dirtyGroup(ctx, withTotal(continuationIssues, 600), true); err != nil {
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
	if err := stuckCost.dirtyGroup(ctx, withTotal(continuationIssues, 600), true); err != nil {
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
func TestTheContinuationRankGroupReadsTheIssuesPagesAndItsWAL(t *testing.T) {
	pages := []relationVisibility{{Pages: 10_000, AllVisible: 9_990}}
	cost, calls := dirtyScenario(t, &fakeWindowDB{pages: pages}, map[string]int{"/api/v2/issues": 600})
	if err := cost.rankFirstPages(context.Background(), withTotal(continuationIssues, 600)); err != nil {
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

func nineFormsWithinTheLimits(t *testing.T) []accessLine {
	t.Helper()
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	var b strings.Builder
	for _, form := range continuationForms {
		for i := range continuationRequests {
			b.WriteString(withMembers(t, template, map[string]any{"user_agent": continuationAgent + form, "elapsed_ms": 5 + i%40, "status": 200}) + "\n")
		}
	}
	return judgedLines(t, b.String())
}

func TestTheContinuationFirstPageGroupsRequireEachFirstPageToMakeAContinuation(t *testing.T) {
	var calls []string
	db := &fakeWindowDB{calls: &calls, pages: []relationVisibility{{Pages: 10_000, AllVisible: 8_950}}, dirtied: 1_000}
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600})
	fake.unlinked = map[string]int{"first-issues": 3, "first-issues-dirty10": 3}
	cost := issuesCost(t, db, fake)
	issues := withTotal(continuationIssues, 600)
	cost.summary.Lists = []continuationListSummary{{continuationList: issues, SQLTotal: 600}}
	cost.summary.IssuesVisibility = []issuesVisibility{{Phase: "first-issues", relationVisibility: relationVisibility{Pages: 10_000, AllVisible: 9_950}}}
	ctx := context.Background()
	late := true
	quiet := func(_ context.Context, phase string) (time.Time, error) {
		if phase == "second-issues" && late {
			late = false
			return time.Now().Add(continuation.Life), nil
		}
		return time.Now(), nil
	}
	timed, err := timeContinuationList(ctx, cost.client, issues, nil, quiet, nil)
	if err != nil {
		t.Fatalf("the timed phases failed: %v", err)
	}
	if timed.Made != 197 || !slices.Equal(timed.Renewed, []string{"second-issues"}) {
		t.Errorf("the timed phases counted %d continuations made and renewed %v, want 197 before the renewal of second-issues", timed.Made, timed.Renewed)
	}
	if err := cost.recordTimed(&cost.summary.Lists[0], timed); err != nil {
		t.Fatalf("record the timed phases: %v", err)
	}
	if err := cost.rankFirstPages(ctx, issues); err != nil {
		t.Fatalf("the rank group failed: %v", err)
	}
	if err := cost.dirtyGroup(ctx, issues, false); err != nil {
		t.Fatalf("the dirty group failed: %v", err)
	}
	var summary continuationCostSummary
	if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Lists) != 1 {
		t.Fatalf("summary.json holds %d timed lists, want one", len(summary.Lists))
	}
	if list := summary.Lists[0]; list.Name != "issues" || list.Made != 197 || list.Pages != 3 || !slices.Equal(list.Renewed, []string{"second-issues"}) {
		t.Errorf("summary.json holds the timed list %+v, want issues with 197 continuations, 3 pages and second-issues renewed", list)
	}
	made := map[string]int{}
	for _, group := range summary.GroupWAL {
		made[group.Phase] = group.Made
	}
	if want := map[string]int{"first-issues-rank": 200, "first-issues-dirty10": 197}; !maps.Equal(made, want) {
		t.Errorf("summary.json holds the continuations made %v, want %v", made, want)
	}

	verdict := judgeContinuationLines(nineFormsWithinTheLimits(t))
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

	whole := judgeContinuationLines(nineFormsWithinTheLimits(t))
	whole.requireContinuations(map[string]int{"first-issues": 200, "first-project": 200, "first-issues-rank": 200, "first-issues-dirty10": 200})
	if !whole.Passed {
		t.Errorf("a verdict whose first-page groups made 200 continuations each failed: %v", whole.failures())
	}
}

// TestTheContinuationCostRefusesAGroupThatWouldTimeNothingBeforeAnyTiming holds the count of the
// groups' keys (countFilteredGroups) and the compression of the kept keys (requireLZ4Keys): a run
// whose key= group holds no more keys than its own limit of 50, or whose pinned= groups no more
// than theirs of 5, whose open_asks= group holds one page, whose unread= group keeps the whole
// list, or whose kept keys are not lz4, ends before its first timed request with a harness failure
// that names each such group with its keys, and summary.json keeps the counts. A run that expects no total, on a copy of production's data, names
// the groups that are too small and goes on, and refuses the others alike.
func TestTheContinuationCostRefusesAGroupThatWouldTimeNothingBeforeAnyTiming(t *testing.T) {
	for _, c := range []struct {
		name        string
		pglz        bool
		copyRefuses bool
		keeps       func(query url.Values, total int) int
		want        []string
	}{
		{"key= at its own limit", false, false, func(query url.Values, total int) int {
			if query.Has("key") {
				return 50
			}
			return keepsFewerUnreadAndUnclaimed(query, total)
		}, []string{"filtered-issues-status-key holds 50 keys, no more than its limit of 50"}},
		{"open_asks= of one page", false, false, func(query url.Values, total int) int {
			if query.Has("open_asks") {
				return 250
			}
			return keepsFewerUnreadAndUnclaimed(query, total)
		}, []string{"filtered-issues-status-open-asks holds 250 keys, no more than its limit of 250", "filtered-project-rank-open-asks holds 250 keys"}},
		{"pinned= at its own limit", false, false, func(query url.Values, total int) int {
			if query.Has("pinned") {
				return 5
			}
			return keepsFewerUnreadAndUnclaimed(query, total)
		}, []string{"filtered-issues-status-pinned-priority holds 5 keys, no more than its limit of 5", "filtered-issues-status-pinned-advances holds 5 keys"}},
		{"unread= of the whole list", false, true, func(_ url.Values, total int) int { return total },
			[]string{"filtered-project-status-unread holds 500 keys, no fewer than the 500 of its list with no filter", "filtered-issues-rank-claim-unclaimed holds 600 keys"}},
		{"label= of one page", false, false, func(query url.Values, total int) int {
			if query.Has("label") {
				return 250
			}
			return keepsFewerUnreadAndUnclaimed(query, total)
		}, []string{"filtered-issues-status-label holds 250 keys, no more than its limit of 250", "filtered-project-rank-closed10-label holds 250 keys"}},
		{"route_status=no_holder of one page, which the one project's list may hold", false, false, func(query url.Values, total int) int {
			if query.Get("route_status") == "no_holder" && query.Get("limit") == "250" {
				return 233
			}
			return keepsFewerUnreadAndUnclaimed(query, total)
		}, []string{"filtered-issues-status-route-no-holder holds 233 keys, no more than its limit of 250"}},
		{"q= of fewer than one in ten", false, true, func(query url.Values, total int) int {
			if query.Has("q") {
				return 59
			}
			return keepsFewerUnreadAndUnclaimed(query, total)
		}, []string{"filtered-issues-status-q holds 59 keys, fewer than one in ten of the 600 of its list with no filter"}},
		{"q= of one in ten", false, false, func(query url.Values, total int) int {
			if query.Has("q") {
				return 60
			}
			return keepsFewerUnreadAndUnclaimed(query, total)
		}, []string{"filtered-issues-status-q holds 60 keys, no more than its limit of 250"}},
		{"keys not lz4", true, true, keepsFewerUnreadAndUnclaimed, []string{"issue_continuation_keys.keys is compressed by pglz, not lz4"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls []string
			db := &fakeWindowDB{calls: &calls, pglz: c.pglz, counts: []continuationProjectCount{{Key: "P01", Issues: 500}, {Key: "P02", Issues: 100}}}
			fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 500})
			fake.keeps = c.keeps
			cost := issuesCost(t, db, fake)
			cost.project, cost.summary.ExpectTotal = "P01", 600
			err := cost.run(context.Background(), 600)
			if err == nil || errors.Is(err, errContinuationVerdict) {
				t.Fatalf("the run ended with %v, want a harness failure", err)
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the run ended with %v, want it to name %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "filtered-project-status-route-no-holder") {
				t.Errorf("the run ended with %v, which refuses the one group that may be short", err)
			}
			if slices.Contains(calls, "request:first-issues") {
				t.Error("the refused run sent a timed first page")
			}
			var summary continuationCostSummary
			if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
				t.Fatal(err)
			}
			if !c.pglz && len(summary.Counted) == 0 {
				t.Error("summary.json keeps no counted group")
			}
			cost.summary.ExpectTotal, cost.summary.Counted, cost.plans = 0, nil, nil
			err = cost.planGroups(context.Background())
			if c.copyRefuses {
				if err == nil || !strings.Contains(err.Error(), c.want[0]) {
					t.Errorf("a run on a copy of production's data ended with %v, want it to name %q", err, c.want[0])
				}
				return
			}
			if err != nil {
				t.Errorf("a run on a copy of production's data, which expects no total, refused its small groups: %v", err)
			}
			for _, want := range c.want {
				if !slices.ContainsFunc(cost.summary.Short, func(short string) bool { return strings.HasPrefix(short, want) }) {
					t.Errorf("a run on a copy names the small groups %v, want %q among them", cost.summary.Short, want)
				}
			}
		})
	}
}

// TestTheContinuationCostRunsEveryTimedPhaseAndDirtyGroupBeforeAnyMeasurementWindow holds the
// order of the whole cost run (continuationCost.run) over the fake database and the fake Dispatch
// of the two lists: the preflight, the filters' values and the count of the keys of each group that
// must hold more than its limit; the largest list's timed phases, its rank group and its dirty
// group, then the largest continuation's size; the project's timed phases and its dirty group, the
// last, and the wait for one autovacuum of issues; the filtered groups with their windows' reads
// without continuation=true and their dirty groups; and only then each list's measurement windows,
// so the first VACUUM the run sends (the first window's) comes after every timed phase and dirty
// group. summary.json and report.md name the node the run's pod ran on, summary.json holds a
// reading of issue_list_times at the preflight and one after the measurements, and the run's
// verdict fails the rank group, three of whose first pages made no continuation. With the
// checkpoints read by a poll of pg_control, the verdict names that source and summary.json keeps
// the poll, settled once no checkpoint completed for its checkpoint_timeout after the groups.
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
		read: func(context.Context) (checkpointReading, error) {
			return checkpointReading{Start: started, Done: 1}, nil
		},
		sleep:  func(ctx context.Context) bool { return sleepUntil(ctx, time.Now().Add(time.Millisecond)) },
		now:    time.Now,
		settle: 20 * time.Millisecond,
	}
	cost.log = filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(cost.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cost.run(context.Background(), 0); !errors.Is(err, errContinuationVerdict) {
		t.Fatalf("the cost run ended with %v, want its failed verdict", err)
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
		case request && strings.HasPrefix(step, "count-"):
			step = "the groups' counts"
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
		"preflight-issues", "preflight-project", "the filters' values", "the groups' counts",
		"first-issues", "second-issues", "walk-issues", "last-issues", "first-issues-rank", "first-issues-dirty10", "largest",
		"first-project", "second-project", "walk-project", "last-project", "first-project-dirty10", waited,
		"the filtered groups",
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
	if polled := summary.CheckpointPoll; polled == nil || polled.Settled || summary.Judge.CheckpointsUnsettled == "" ||
		len(polled.Spans) != 2 || !polled.Spans[0].PossibleOverlap || !polled.Spans[0].End.IsZero() ||
		!polled.Spans[1].PossibleOverlap || !polled.Spans[1].CompletionBy.IsZero() {
		t.Errorf("summary.json holds the checkpoint poll %+v and warning %q, want unresolved possible overlap rather than a settled idle poll", polled, summary.Judge.CheckpointsUnsettled)
	}
	if got := summary.IssueListTimes; len(got) != 2 || got[0].At != "at the preflight" || got[1].At != "after the measurements" || got[1].Rows != 600 {
		t.Errorf("summary.json holds the readings of issue_list_times %+v, want one at the preflight and one after the measurements, each of the 600 issues", got)
	}
	if report, want := string(readCostOutput(t, cost, "report.md")), "The run's pod ran on the node `"+node+"`."; !strings.Contains(report, want) {
		t.Errorf("report.md names no %q:\n%s", want, report)
	}
}
