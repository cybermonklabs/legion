package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
// list. It records the most requests in flight at once, each Authorization header, each request's
// form (its User-Agent after loadgen-continuation/) and each request that named no target it
// issued.
type fakeContinuationLists struct {
	totals map[string]int

	mu          sync.Mutex
	inFlight    atomic.Int32
	maxInFlight int32
	bearers     map[string]int
	forms       map[string]int
	issued      map[string]bool
	strangers   []string
	made        int
}

func newFakeContinuationLists(totals map[string]int) *fakeContinuationLists {
	return &fakeContinuationLists{totals: totals, bearers: map[string]int{}, forms: map[string]int{}, issued: map[string]bool{}}
}

func (f *fakeContinuationLists) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := f.inFlight.Add(1)
	defer f.inFlight.Add(-1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.maxInFlight = max(f.maxInFlight, now)
	f.bearers[r.Header.Get("Authorization")]++
	f.forms[strings.TrimPrefix(r.Header.Get("User-Agent"), continuationAgent)]++
	total, ok := f.totals[r.URL.Path]
	query := r.URL.Query()
	if !ok || query.Get("limit") != "250" {
		f.strangers = append(f.strangers, r.RequestURI)
		http.NotFound(w, r)
		return
	}
	id, place := 0, 0
	switch token := query.Get("page_token"); {
	case token == "" && query.Get("continuation") == "true":
		f.made++
		id = f.made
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
	end := min(place+250, total)
	items := make([]map[string]string, 0, end-place)
	for n := place; n < end; n++ {
		items = append(items, map[string]string{"key": fmt.Sprintf("K-%d", n+1)})
	}
	w.Header().Add("Link", `</api/v2>; rel="describedby"`)
	if end < total {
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
		timed, err := timeContinuationList(ctx, client, list, nil)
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

// continuationMerge is the commit the captured healthz-head.json names, which the check's tests
// take as the merge; healthz-base.json names the base, which does not carry it.
const continuationMerge = "822af9aad32287828d0dfff32c3306b6b7914288"

// fakeCheckDeployment answers the check's reads: /healthz with the captured bodies in turn, the
// INFRA list of total issues in pages, a first page with continuation=true answering refusal where
// it is set, and its faults where they are set: a repeated key, a total other than its keys, a
// rel="next" on the plain read, and a second page answering the base's refusal.
type fakeCheckDeployment struct {
	healthz       [][]byte
	keys          []string
	total         int
	refuseFirst   []byte
	plainNext     bool
	refuseSecond  []byte
	healthzReads  atomic.Int32
	pageRequests  atomic.Int32
	issuedTokens  []string
	mu            sync.Mutex
	bearerMissing atomic.Int32
}

func (f *fakeCheckDeployment) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		n := f.healthzReads.Add(1) - 1
		_, _ = w.Write(f.healthz[int(n)%len(f.healthz)])
		return
	}
	f.pageRequests.Add(1)
	if r.Header.Get("Authorization") != "Bearer check-bearer-not-a-secret" {
		f.bearerMissing.Add(1)
	}
	query := r.URL.Query()
	if r.URL.Path != "/api/v2/issues" || query.Get("project") != "INFRA" {
		http.NotFound(w, r)
		return
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	place := 0
	switch {
	case query.Get("page_token") != "":
		place, _ = strconv.Atoi(strings.TrimPrefix(query.Get("page_token"), "secret-page-token-"))
		if f.refuseSecond != nil && place == limit {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(f.refuseSecond)
			return
		}
	case query.Get("continuation") == "true" && f.refuseFirst != nil:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(f.refuseFirst)
		return
	}
	end := min(place+limit, len(f.keys))
	items := []map[string]string{}
	for _, key := range f.keys[place:end] {
		items = append(items, map[string]string{"key": key})
	}
	if end < len(f.keys) && (query.Get("continuation") == "true" || query.Get("page_token") != "" || f.plainNext) {
		token := "secret-page-token-" + strconv.Itoa(end)
		f.mu.Lock()
		f.issuedTokens = append(f.issuedTokens, token)
		f.mu.Unlock()
		w.Header().Add("Link", "</api/v2/issues?limit="+strconv.Itoa(limit)+"&project=INFRA&page_token="+token+`>; rel="next"`)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": f.total, "limit": limit, "offset": place})
}

// TestTheContinuationCheckWalksAListOnceAndPrintsNoToken holds `loadgen continuation-check`
// against fake deployments that answer the captured bodies of the built-server test: a walk under
// healthz-head.json, whose fleet_commit is the merge, reads the list to its end once and passes,
// and fails on a repeated key, on a count other than the first page's total, on a rel="next" the
// read without continuation carries, and on a second page that answers the base's refusal; the
// walk refuses to start, sending no page, under healthz-head-unannounced.json (fleet_commit null),
// under healthz-base.json (a commit that does not carry the merge), and under a mixed fleet whose
// reads answer healthz-head.json and healthz-base.json in turn; --expect-unknown passes on the
// base's refusal of continuation=true (its code, key and declared keys) and fails on a 200, naming
// the commit and the fleet_commit its /healthz answered. No output holds the bearer or a value of
// page_token.
//
// Base verdict: fails at the base commit, which has no continuation-check, so the test does not
// compile there.
func TestTheContinuationCheckWalksAListOnceAndPrintsNoToken(t *testing.T) {
	head, base := readContinuationFixture(t, "healthz-head.json"), readContinuationFixture(t, "healthz-base.json")
	unannounced, refusal := readContinuationFixture(t, "healthz-head-unannounced.json"), readContinuationFixture(t, "base-refused-continuation.json")
	keys := make([]string, 620)
	for i := range keys {
		keys[i] = "INFRA-" + strconv.Itoa(i+1)
	}
	repeated := slices.Clone(keys)
	repeated[400] = repeated[10]
	for _, row := range []struct {
		name          string
		deployment    *fakeCheckDeployment
		expectUnknown bool
		pass          bool
		walked        bool
		output        []string
	}{
		{name: "a walk under the announced merge", deployment: &fakeCheckDeployment{healthz: [][]byte{head}, keys: keys, total: 620},
			pass: true, walked: true, output: []string{"commit " + continuationMerge, "fleet_commit " + continuationMerge, "620 keys", "PASS"}},
		{name: "a repeated key", deployment: &fakeCheckDeployment{healthz: [][]byte{head}, keys: repeated, total: 620}, walked: true, output: []string{"INFRA-11", "FAIL"}},
		{name: "a count other than total", deployment: &fakeCheckDeployment{healthz: [][]byte{head}, keys: keys, total: 621}, walked: true, output: []string{"621", "FAIL"}},
		{name: "a rel=next without continuation", deployment: &fakeCheckDeployment{healthz: [][]byte{head}, keys: keys, total: 620, plainNext: true}, walked: true, output: []string{`rel="next"`, "FAIL"}},
		{name: "a second page the base refuses", deployment: &fakeCheckDeployment{healthz: [][]byte{head}, keys: keys, total: 620, refuseSecond: refusal}, walked: true, output: []string{"QUERY_KEY_UNKNOWN", "FAIL"}},
		{name: "an unannounced fleet", deployment: &fakeCheckDeployment{healthz: [][]byte{unannounced}, keys: keys, total: 620}, output: []string{"fleet_commit null", "FAIL"}},
		{name: "a fleet of the base", deployment: &fakeCheckDeployment{healthz: [][]byte{base}, keys: keys, total: 620}, output: []string{"f7f505871338dfc9b4a39771776c6cbdf2920f12", "FAIL"}},
		{name: "a mixed fleet", deployment: &fakeCheckDeployment{healthz: [][]byte{head, base}, keys: keys, total: 620}, output: []string{"f7f505871338dfc9b4a39771776c6cbdf2920f12", "FAIL"}},
		{name: "the base's refusal under --expect-unknown", deployment: &fakeCheckDeployment{healthz: [][]byte{base}, keys: keys, total: 620, refuseFirst: refusal}, expectUnknown: true,
			pass: true, output: []string{"commit f7f505871338dfc9b4a39771776c6cbdf2920f12", "fleet_commit f7f505871338dfc9b4a39771776c6cbdf2920f12", "400 QUERY_KEY_UNKNOWN", "PASS"}},
		{name: "a 200 under --expect-unknown", deployment: &fakeCheckDeployment{healthz: [][]byte{head}, keys: keys, total: 620}, expectUnknown: true,
			output: []string{"commit " + continuationMerge, "200", "FAIL"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			deployment := row.deployment
			server := httptest.NewServer(deployment)
			defer server.Close()
			var out bytes.Buffer
			check := continuationCheck{
				client: newContinuationClient(server.URL, "check-bearer-not-a-secret"), project: "INFRA",
				merge: continuationMerge, expectUnknown: row.expectUnknown, out: &out,
				carries: func(merge, commit string) (bool, error) { return commit == merge, nil },
			}
			passed, err := check.run(context.Background())
			if err != nil {
				t.Fatalf("the check gave no verdict: %v\n%s", err, out.String())
			}
			if passed != row.pass {
				t.Errorf("the check passed=%t, want %t:\n%s", passed, row.pass, out.String())
			}
			for _, want := range row.output {
				if !strings.Contains(out.String(), want) {
					t.Errorf("the output names no %q:\n%s", want, out.String())
				}
			}
			if walked := deployment.pageRequests.Load() > 1; walked != row.walked {
				t.Errorf("the check sent %d page requests (walked=%t), want walked=%t:\n%s", deployment.pageRequests.Load(), walked, row.walked, out.String())
			}
			if row.walked && deployment.healthzReads.Load() != 1+2*continuationHealthzReads {
				t.Errorf("the check read /healthz %d times, want once and %d times on each side of the walk", deployment.healthzReads.Load(), continuationHealthzReads)
			}
			if deployment.bearerMissing.Load() > 0 {
				t.Errorf("%d page requests did not carry the caller's bearer", deployment.bearerMissing.Load())
			}
			for _, secret := range append([]string{"check-bearer-not-a-secret", "page_token=", "secret-page-token"}, deployment.issuedTokens...) {
				if strings.Contains(out.String(), secret) {
					t.Errorf("the output holds %q:\n%s", secret, out.String())
				}
			}
		})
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
			reading.Tables = map[string]tableCounters{}
			for name, counters := range (*phase)[i].Tables {
				reading.Tables[name] = counters
			}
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
// the cost run's judge: over access lines of the six forms, each of 200 answers of status 200 with
// elapsed_ms within the limits, every group passes; a group of 199 fails, as do a group whose p95
// is 301 ms and one whose p99 is 1,001 ms, each naming its figure. Over the PostgreSQL fixtures of
// capture-counters.sql, the head's second and last pages pass the growth verdict, and the prefix
// read in the last page's place, which reads more key rows than the second page, fails it, the
// verdict naming the rows and bytes of each page.
//
// Base verdict: fails at the base commit, which has no continuation judge, so the test does not
// compile there.
func TestTheContinuationJudgeNamesEachGroupAndTheGrowth(t *testing.T) {
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	forms := []string{"first-issues", "second-issues", "last-issues", "first-project", "second-project", "last-project"}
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
	if !verdict.Passed || len(verdict.Groups) != 6 || verdict.Outside["walk-issues"] != 1 {
		t.Errorf("six forms of 200 answers within the limits judge as %+v, want six groups passed and the walk outside them", verdict)
	}
	top := func(n, at, rest int) func(int) int {
		return func(i int) int { return map[bool]int{true: at, false: rest}[i >= 200-n] }
	}
	verdict, err = judgeContinuationLines(judgedLines(t, log(map[string]int{"first-issues": 199},
		map[string]func(int) int{"second-issues": top(11, 301, 20), "last-project": top(3, 1001, 20)})), continuationByForm)
	if err != nil {
		t.Fatal(err)
	}
	for form, want := range map[string]string{"first-issues": "199", "second-issues": "p95 301 ms", "last-project": "p99 1001 ms"} {
		if group := continuationGroupOf(t, verdict, form); !strings.Contains(strings.Join(group.Failures, "; "), want) {
			t.Errorf("the group %s fails with %v, want a failure naming %q", form, group.Failures, want)
		}
	}
	for _, form := range []string{"last-issues", "first-project", "second-project"} {
		if group := continuationGroupOf(t, verdict, form); len(group.Failures) > 0 {
			t.Errorf("the group %s fails with %v, want a pass", form, group.Failures)
		}
	}
	if verdict.Passed {
		t.Error("a verdict with three failed groups passed")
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
