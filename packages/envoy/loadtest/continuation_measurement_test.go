package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/continuation"
)

type peakMeasurementDB struct {
	*fakeWindowDB
	requests int
	sampled  []int
}

func (d *peakMeasurementDB) sizes(_ context.Context, sent int) (continuationSizes, error) {
	d.sampled = append(d.sampled, sent)
	return continuationSizes{Sent: sent, Total: int64(d.requests)}, nil
}

func TestContinuationMeasurementsRefuseAnIncompleteFreshWalk(t *testing.T) {
	for _, c := range []struct{ mismatch, want string }{
		{"missing later link", "read 500 keys of the expected 600"},
		{"short later pages", "page 2 of the walk (measure-walk-issues): the page at place 250 answered 100 issues of a total of 600, not 250 of 600"},
	} {
		t.Run(c.mismatch, func(t *testing.T) {
			var later atomic.Int32
			var calls []string
			at := time.Now()
			db := &fakeWindowDB{
				calls: &calls, counts: []continuationProjectCount{{Key: "P01", Issues: 500}, {Key: "P02", Issues: 100}},
				size: continuationSize{Total: 600, ChunkRowBytes: 2600}, windows: []counterWindow{counterFixture(t)["second"]},
				pages: []relationVisibility{{Pages: 10000, AllVisible: 8950}}, dirtied: 1000,
				autovacuums: []autovacuumReading{{Count: 7}, {Count: 8, Last: &at}},
			}
			fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 500})
			cost := issuesCost(t, db, fake)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("User-Agent") == continuationAgent+"measure-walk-issues" && r.URL.Query().Get("page_token") != "" {
					size := 250
					if c.mismatch == "short later pages" {
						size = 100
						if later.Add(1) == 1 {
							w.Header().Set("Link", "<"+r.URL.Path+"?"+r.URL.RawQuery+"&part=2>; rel=\"next\"")
						}
					}
					w.Header().Set("Content-Type", "application/json")
					items := make([]map[string]string, size)
					for i := range items {
						items[i] = map[string]string{"key": "K"}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": 600})
					return
				}
				fake.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			cost.client = newContinuationClient(server.URL, "fixture-token")
			cost.project = "P01"
			cost.log = filepath.Join(t.TempDir(), "dispatch.log")
			if err := os.WriteFile(cost.log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err := cost.run(context.Background(), 0)
			if !errors.Is(err, errContinuationVerdict) {
				t.Fatalf("the run ended with %v, want its failed verdict", err)
			}
			if failed := strings.Join(cost.summary.Judge.failures(), "; "); !strings.Contains(failed, "measure-walk-issues") || !strings.Contains(failed, c.want) {
				t.Fatalf("the verdict fails %q, want the measurement walk's incompleteness: %s", failed, c.want)
			}
			for _, call := range calls {
				if call == callVacuum || strings.HasPrefix(call, "counters:") {
					t.Fatalf("incomplete fresh walk reached a measurement window: %s", call)
				}
			}
			if _, err := os.Stat(filepath.Join(cost.out, "table-counters.tsv")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("incomplete walk wrote counter evidence: %v", err)
			}
		})
	}
}

func TestContinuationPeakSamplingIncludesTheLimitedCaller(t *testing.T) {
	var calls []string
	at := time.Now()
	db := &peakMeasurementDB{fakeWindowDB: &fakeWindowDB{
		calls: &calls, counts: []continuationProjectCount{{Key: "P01", Issues: 500}, {Key: "P02", Issues: 1000}},
		size: continuationSize{Total: 1500, ChunkRowBytes: 2600}, windows: []counterWindow{counterFixture(t)["second"]},
		pages: []relationVisibility{{Pages: 10000, AllVisible: 8950}}, dirtied: 1000,
		autovacuums: []autovacuumReading{{Count: 7}, {Count: 8, Last: &at}},
	}}
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 1500, "/api/v2/projects/P01/issues": 500})
	limited := newFakeContinuationLists(map[string]int{"/api/v2/issues": 500})
	cost := issuesCost(t, db.fakeWindowDB, fake)
	cost.db = db
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if form := strings.TrimPrefix(r.Header.Get("User-Agent"), continuationAgent); !strings.HasPrefix(form, "preflight-") &&
			!strings.HasPrefix(form, "choose-") && !strings.HasPrefix(form, "count-") && form != "limited-count" {
			db.requests++
		}
		if r.Header.Get("Authorization") == "Bearer limited-fixture" {
			limited.ServeHTTP(w, r)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cost.client = newContinuationClient(server.URL, "full-fixture")
	cost.limited = newContinuationClient(server.URL, "limited-fixture")
	cost.summary.Limited = &continuationLimitedCaller{Caller: "limited"}
	cost.project = "P01"
	cost.log = filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(cost.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cost.run(context.Background(), 0); !errors.Is(err, errContinuationVerdict) {
		t.Fatalf("the run over an empty access log ended with %v, want its failed verdict", err)
	}
	want := db.requests
	if cost.requests != want || len(db.sampled) == 0 || db.sampled[len(db.sampled)-1] != want/continuationSizeEvery*continuationSizeEvery {
		t.Fatalf("sampled %v with count %d after %d HTTP requests, want shared count %d", db.sampled, cost.requests, db.requests, want)
	}
	if cost.limited.sent != 103 {
		t.Fatalf("limited caller sent %d requests, want the count of its issues, the count of each group's keys and both 50-page groups", cost.limited.sent)
	}
	for i, sent := range db.sampled {
		if sent != (i+1)*continuationSizeEvery {
			t.Fatalf("sample %d follows request %d, want %d", i, sent, (i+1)*continuationSizeEvery)
		}
	}
}

func judgedContinuationRun(t *testing.T, answers map[string]fakeAnswer, unlinked map[string]int) *continuationCost {
	t.Helper()
	var calls []string
	at := time.Now()
	db := &fakeWindowDB{
		calls: &calls, counts: []continuationProjectCount{{Key: "P02", Issues: 900}, {Key: "P01", Issues: 550}},
		size: continuationSize{Total: 1450, ChunkRowBytes: 2600}, windows: []counterWindow{counterFixture(t)["second"]},
		pages: []relationVisibility{{Pages: 10000, AllVisible: 8950}}, dirtied: 1000,
		autovacuums: []autovacuumReading{{Count: 7}, {Count: 8, Last: &at}},
	}
	everyone := newFakeContinuationLists(map[string]int{"/api/v2/issues": 1450, "/api/v2/projects/P01/issues": 550})
	limited := newFakeContinuationLists(map[string]int{"/api/v2/issues": 550})
	everyone.answers, limited.answers, everyone.unlinked = answers, answers, unlinked
	cost := issuesCost(t, db, everyone)
	var quietTooLate atomic.Bool
	now := cost.gate.now
	cost.gate.now = func() time.Time {
		if quietTooLate.Load() {
			return now().Add(continuation.Life)
		}
		return now()
	}
	cost.log = filepath.Join(t.TempDir(), "dispatch.log")
	log, err := os.Create(cost.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent := r.Header.Get("User-Agent")
		if _, err := log.WriteString(withMembers(t, template, map[string]any{"user_agent": agent}) + "\n"); err != nil {
			t.Error(err)
		}
		switch strings.TrimPrefix(agent, continuationAgent) {
		case "first-issues":
			quietTooLate.Store(true)
		case "fresh-first-issues":
			quietTooLate.Store(false)
		}
		if r.Header.Get("Authorization") == "Bearer limited-fixture" {
			limited.ServeHTTP(w, r)
			return
		}
		everyone.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cost.client = newContinuationClient(server.URL, "full-fixture")
	cost.limited = newContinuationClient(server.URL, "limited-fixture")
	cost.summary.Limited = &continuationLimitedCaller{Caller: "limited"}
	cost.project = "P01"
	err = cost.run(context.Background(), 1450)
	if cost.summary.Judge == nil {
		t.Fatalf("the run ended with no verdict: %v", err)
	}
	var want error
	if !cost.summary.Judge.Passed {
		want = errContinuationVerdict
	}
	if !errors.Is(err, want) {
		t.Fatalf("the run ended with %v beside a verdict of passed=%t", err, cost.summary.Judge.Passed)
	}
	return cost
}

type wrongAnswer struct {
	answer fakeAnswer
	want   string
}

// TestTheContinuationRunFailsEachGroupWhosePagesAreNotItsLists holds every timed page to the total
// its list had before the timing and to the issues its place gives, over whole runs whose access log
// holds a fast line for each request, so only a page's content can fail one. The one run that reads
// wrong pages names each group that did. The database goes quiet too late for the first
// continuations of issues, so both runs read fresh-first-issues, which no group judges: the verdict
// itself names those pages.
func TestTheContinuationRunFailsEachGroupWhosePagesAreNotItsLists(t *testing.T) {
	for _, c := range []struct {
		name  string
		wrong map[string]wrongAnswer
	}{
		{"each page is its list's", nil},
		{"a group of each kind reads wrong pages", map[string]wrongAnswer{
			"first-issues":                          {fakeAnswer{total: 1450, issues: 0}, "200 of its pages at place 0 are wrong: the first answered 0 issues of a total of 1450, not 250 of 1450"},
			"fresh-first-issues":                    {fakeAnswer{total: 1450, issues: 249}, "200 of its pages at place 0 are wrong: the first answered 249 issues of a total of 1450, not 250 of 1450"},
			"second-issues":                         {fakeAnswer{total: 1450, issues: 0}, "200 of its pages at place 250 are wrong: the first answered 0 issues of a total of 1450, not 250 of 1450"},
			"last-issues":                           {fakeAnswer{total: 1450, issues: 199}, "200 of its pages at place 1250 are wrong: the first answered 199 issues of a total of 1450, not 200 of 1450"},
			"last-project":                          {fakeAnswer{total: 549, issues: 50}, "200 of its pages at place 500 are wrong: the first answered 50 issues of a total of 549, not 50 of 550"},
			"first-issues-rank":                     {fakeAnswer{total: 1449, issues: 250}, "200 of its pages at place 0 are wrong: the first answered 250 issues of a total of 1449, not 250 of 1450"},
			"first-project-dirty10":                 {fakeAnswer{total: 551, issues: 250}, "200 of its pages at place 0 are wrong: the first answered 250 issues of a total of 551, not 250 of 550"},
			"filtered-issues-status-label":          {fakeAnswer{total: 1449, issues: 250}, "50 of its pages at place 0 are wrong: the first answered 250 issues of a total of 1449, not 250 of 1450"},
			"filtered-project-rank-unread":          {fakeAnswer{total: 450, issues: 0}, "50 of its pages at place 0 are wrong: the first answered 0 issues of a total of 450, not 250 of 450"},
			"filtered-issues-status-closed-dirty10": {fakeAnswer{total: 1449, issues: 250}, "50 of its pages at place 0 are wrong: the first answered 250 issues of a total of 1449, not 250 of 1450"},
			"filtered-limited-priority":             {fakeAnswer{total: 1450, issues: 250}, "50 of its pages at place 0 are wrong: the first answered 250 issues of a total of 1450, not 250 of 550"},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			answers := map[string]fakeAnswer{}
			for group, wrong := range c.wrong {
				answers[group] = wrong.answer
			}
			verdict := *judgedContinuationRun(t, answers, nil).summary.Judge
			failed := map[string]string{}
			for _, failure := range verdict.failures() {
				group, why, _ := strings.Cut(failure, ": ")
				failed[group] = why
			}
			for _, group := range slices.Sorted(maps.Keys(c.wrong)) {
				if want := c.wrong[group].want; !strings.Contains(failed[group], want) {
					t.Errorf("the group %s fails with %q, want a failure naming %q", group, failed[group], want)
				}
			}
			if verdict.Passed != (len(c.wrong) == 0) || len(failed) != len(c.wrong) {
				t.Errorf("the run judges as passed=%t and fails %q, want passed=%t and %d groups failed", verdict.Passed, failed, len(c.wrong) == 0, len(c.wrong))
			}
		})
	}
}

// TestTheContinuationRunFailsAListThatIsWrongOnEachPage: a continued list whose every page is wrong
// has no whole walk, so no last page to time. The run ends there with a failed verdict that says so
// and names each group that read wrong pages before, in summary.json too. So it ends at a wrong page
// that no group times: one that plans or counts a group, or one whose reads are measured.
func TestTheContinuationRunFailsAListThatIsWrongOnEachPage(t *testing.T) {
	each := func(answer fakeAnswer) map[string]fakeAnswer {
		answers := map[string]fakeAnswer{}
		for _, form := range []string{"first-issues", "fresh-first-issues", "second-issues", "walk-issues", "last-issues"} {
			answers[form] = answer
		}
		return answers
	}
	untimed := func(form string, answer fakeAnswer) map[string]fakeAnswer { return map[string]fakeAnswer{form: answer} }
	read := []string{"first-issues", "fresh-first-issues", "second-issues"}
	for _, c := range []struct {
		name     string
		answers  map[string]fakeAnswer
		unlinked map[string]int
		why      string
		wrong    []string
	}{
		{"short pages", each(fakeAnswer{total: 1450, issues: 200}), nil, "page 1 of the walk (walk-issues): the page at place 0 answered 200 issues of a total of 1450, not 250 of 1450", read},
		{"another total", each(fakeAnswer{total: 1449, issues: 250}), nil, "page 1 of the walk (walk-issues): the page at place 0 answered 250 issues of a total of 1449, not 250 of 1450", read},
		{"no link", nil, map[string]int{"first-issues": continuationRequests}, "no first page of /api/v2/issues (first-issues) answered 200 with a rel=\"next\" link", nil},
		{"a preflight page with no issue", untimed("preflight-issues", fakeAnswer{total: 1450}), nil, "preflight-issues: the page at place 0 answered 0 issues of a total of 1450, not 250 of 1450", nil},
		{"a preflight page of another total", untimed("preflight-project", fakeAnswer{total: 549, issues: 250}), nil, "preflight-project: the page at place 0 answered 250 issues of a total of 549, not 250 of 550", nil},
		{"a short page that chooses a filter", untimed("choose-advances", fakeAnswer{total: 1450, issues: 249}), nil, "choose-advances: the page at place 0 answered 249 issues of a total of 1450, not 250 of 1450", nil},
		{"a count of the whole list as the limited caller's", untimed("limited-count", fakeAnswer{total: 550, issues: 250}), nil, "limited-count: the page at place 0 answered 250 issues of a total of 550, not 250 of 1450", nil},
		{"a count of the limited caller's list as the whole", untimed("limited-count", fakeAnswer{total: 1450, issues: 250}), nil, "limited-count: the page at place 0 answered 250 issues of a total of 1450, not 250 of 550", nil},
		{"a short page that counts a group", untimed("count-filtered-issues-status-label", fakeAnswer{total: 1450, issues: 1}), nil, "count-filtered-issues-status-label: the page at place 0 answered 1 issues of a total of 1450, not 250 of 1450", nil},
		{"a reversed list that counts fewer than the list", untimed("count-filtered-issues-rank-desc-unfiltered", fakeAnswer{total: 1449, issues: 250}), nil, "count-filtered-issues-rank-desc-unfiltered: the page at place 0 answered 250 issues of a total of 1449, not 250 of 1450", nil},
		{"every priority of fewer than the list", untimed("count-filtered-project-status-priority-every", fakeAnswer{total: 549, issues: 250}), nil, "count-filtered-project-status-priority-every: the page at place 0 answered 250 issues of a total of 549, not 250 of 550", nil},
		{"both kinds of advances of fewer than the list", untimed("count-filtered-issues-status-advances-every", fakeAnswer{total: 1449, issues: 250}), nil, "count-filtered-issues-status-advances-every: the page at place 0 answered 250 issues of a total of 1449, not 250 of 1450", nil},
		{"a short page of a group's plain total", untimed("total-filtered-issues-status-closed50", fakeAnswer{total: 1450, issues: 1}), nil, "total-filtered-issues-status-closed50: the page at place 0 answered 1 issues of a total of 1450, not 250 of 1450", nil},
		{"a wrong filtered group with a short page of its plain total", map[string]fakeAnswer{
			"filtered-issues-status-closed50":       {total: 1450, issues: 1},
			"total-filtered-issues-status-closed50": {total: 1450, issues: 1},
		}, nil, "total-filtered-issues-status-closed50: the page at place 0 answered 1 issues of a total of 1450, not 250 of 1450", []string{"filtered-issues-status-closed50"}},
		{"a measured second page with no issue", untimed("measure-second-issues", fakeAnswer{total: 1450}), nil, "measure-second-issues: the page at place 250 answered 0 issues of a total of 1450, not 250 of 1450", nil},
		{"a measured last page of another total", untimed("measure-last-project", fakeAnswer{total: 549, issues: 50}), nil, "measure-last-project: the page at place 500 answered 50 issues of a total of 549, not 50 of 550", nil},
		{"a measured page that breaks", untimed("measure-last-issues", fakeAnswer{status: http.StatusInternalServerError}), nil, "the measured request measure-last-issues answered 500", nil},
		{"a walk that a page breaks", map[string]fakeAnswer{"walk-issues": {status: http.StatusInternalServerError}}, nil, "page 1 of the walk (walk-issues) answered", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cost := judgedContinuationRun(t, c.answers, c.unlinked)
			var summary continuationCostSummary
			if err := json.Unmarshal(readCostOutput(t, cost, "summary.json"), &summary); err != nil {
				t.Fatal(err)
			}
			if summary.Judge == nil || summary.Judge.Passed {
				t.Fatalf("summary.json holds the verdict %+v, want a failed one", summary.Judge)
			}
			failures := summary.Judge.failures()
			if len(failures) != 1+len(c.wrong) || !strings.Contains(failures[0], c.why) {
				t.Fatalf("the verdict fails %q, want first %q and then %d groups", failures, c.why, len(c.wrong))
			}
			for i, group := range c.wrong {
				sent := continuationRequests
				if strings.HasPrefix(group, "filtered-") {
					sent = continuationFilteredRequests
				}
				if !strings.HasPrefix(failures[i+1], group+": "+strconv.Itoa(sent)+" of its pages") || summary.WrongPages[i].Form != group {
					t.Errorf("the verdict names %q and wrong_pages %+v, want the group %s", failures[i+1], summary.WrongPages[i], group)
				}
			}
		})
	}
}

// TestAContinuationWalkIsRefusedWhereItMissesOrRepeatsAKey holds each refusal of
// continuationWalk.complete, a walk of the right count that read one key twice among them.
func TestAContinuationWalkIsRefusedWhereItMissesOrRepeatsAKey(t *testing.T) {
	keys := make([]string, 600)
	for i := range keys {
		keys[i] = "K-" + strconv.Itoa(i)
	}
	whole := continuationWalk{Keys: keys, Pages: 3, Second: "second", Last: "last"}
	if err := whole.complete("walk-issues", 600); err != nil {
		t.Fatalf("a whole walk was refused: %v", err)
	}
	for _, c := range []struct {
		name, want string
		change     func(w *continuationWalk)
	}{
		{"a missing key", "599 keys of the expected 600", func(w *continuationWalk) { w.Keys = keys[:599] }},
		{"a repeated key", "read K-3 twice", func(w *continuationWalk) {
			w.Keys = slices.Clone(keys)
			w.Keys[599] = "K-3"
		}},
		{"a missing page", "2 pages of the expected 3", func(w *continuationWalk) { w.Pages = 2 }},
		{"no later page's target", "no second or last page target", func(w *continuationWalk) { w.Second = "" }},
		{"one target for two pages", "the same target", func(w *continuationWalk) { w.Last = "second" }},
	} {
		walk := whole
		c.change(&walk)
		if err := walk.complete("walk-issues", 600); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the walk's refusal is %v, want it to say %q", c.name, err, c.want)
		}
	}
}

// TestAWindowWhoseCountersDidNotMoveIsMeasuredAgain holds counterWindow.measure to a later page's
// reads: a window whose counters after the request equal those before it, and one whose counters
// moved for the header row alone or for the key rows alone, measured no page, so each is measured
// again and the growth judge refuses it.
func TestAWindowWhoseCountersDidNotMoveIsMeasuredAgain(t *testing.T) {
	for _, c := range []struct {
		name   string
		frozen []string
	}{
		{"every counter frozen", []string{headerTable, keysTable}},
		{"the header row alone read", []string{keysTable}},
		{"the key rows alone read", []string{headerTable}},
	} {
		window := cloneWindow(counterFixture(t)["second"])
		before := window.Before[len(window.Before)-1]
		for _, reading := range window.After {
			for _, name := range c.frozen {
				reading.Tables[name] = before.Tables[name]
			}
		}
		read, again, err := window.measure()
		if err != nil || !strings.Contains(again, "hold no row read of "+c.frozen[0]) || read != (pageRead{}) {
			t.Errorf("%s: measured %+v, again %q (%v), want it measured again for %s", c.name, read, again, err, c.frozen[0])
		}
		var windows []counterWindow
		for _, name := range []string{"measure-second-issues", "measure-last-issues", "measure-second-project", "measure-last-project"} {
			good := counterFixture(t)["second"]
			good.Name = name
			windows = append(windows, good)
		}
		if _, err := judgeContinuationGrowth(windows, 2600); err != nil {
			t.Fatalf("four windows that each read a page were refused: %v", err)
		}
		for i, good := range windows {
			frozen := window
			frozen.Name = good.Name
			windows[i] = frozen
			if growth, err := judgeContinuationGrowth(windows, 2600); err == nil || !strings.Contains(err.Error(), good.Name) {
				t.Errorf("%s in %s alone: the growth judge answered %+v (%v), want a refusal that names the window", c.name, good.Name, growth, err)
			}
			windows[i] = good
		}
	}
}
