package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func issuesJSON(keys ...string) string {
	issues := make([]string, len(keys))
	for i, key := range keys {
		issues[i] = fmt.Sprintf(`{"key":%q,"labels":["key"],"parent":{"key":"P01-1"}}`, key)
	}
	return "[" + strings.Join(issues, ",") + "]"
}

// TestTheLoadClientJudgesABodyToItsLastByte reads one body of each kind through the client a row
// that names whole sends by: a body that closes counts its issues (a page, its total), one that
// closes on something else than its list says what is wrong with it, and one the server cut, or that
// answers no 200, is judged no list at all. summary.json then counts each kind apart.
func TestTheLoadClientJudgesABodyToItsLastByte(t *testing.T) {
	t.Parallel()
	long := make([]string, 5000)
	for i := range long {
		long[i] = "P01-" + strconv.Itoa(i)
	}
	page := func(total, limit, offset int, keys ...string) string {
		return fmt.Sprintf(`{"issues":%s,"total":%d,"limit":%d,"offset":%d}`, issuesJSON(keys...), total, limit, offset)
	}
	for _, c := range []struct {
		name, query, body string
		cutAt             int
		status            int
		count             int64
		wrong             string
	}{
		{name: "a list", body: issuesJSON(long...) + "\n", count: 5000},
		{name: "an empty list", body: "[]\n"},
		{name: "a page", query: "?limit=2", body: page(164710, 2, 0, "P01-1", "P01-2"), count: 164710},
		{name: "a last page", query: "?limit=2&offset=2", body: page(3, 2, 2, "P01-3"), count: 3},
		{name: "a page past the end", query: "?limit=2&offset=4", body: page(3, 2, 4), count: 3},
		{name: "a page that lacks an issue", query: "?limit=2", body: page(3, 2, 0, "P01-1"), wrong: "the page holds 1 issues, and its total, limit and offset leave it 2"},
		{name: "a page with no total", query: "?limit=2", body: `{"issues":[],"limit":2,"offset":0}`, wrong: "the page lacks its issues, total, limit or offset"},
		{name: "a page in place of a list", body: page(2, 2, 0, "P01-1", "P01-2"), wrong: "the issues open with"},
		{name: "a list in place of a page", query: "?limit=2", body: issuesJSON("P01-1", "P01-2"), wrong: "the page opens with"},
		{name: "a page of another size", query: "?limit=2", body: page(9, 1, 0, "P01-1"), wrong: "the page states limit 1 where the request asks for 2"},
		{name: "a page of another place", query: "?limit=2&offset=2", body: page(9, 2, 0, "P01-1", "P01-2"), wrong: "the page states offset 0 where the request asks for 2"},
		{name: "a repeated key", body: issuesJSON("P01-1", "P01-2", "P01-1"), wrong: "it holds P01-1 twice"},
		{name: "an issue with no key", body: `[{"title":"x"}]`, wrong: "an issue has no key"},
		{name: "no list", body: `"P01-1"`, wrong: "the issues open with"},
		{name: "a list closed before its end", body: `[{"key":"P01-1"},`, wrong: "unexpected EOF"},
		{name: "two lists", body: `[][]`, wrong: "the body goes on after its end"},
		{name: "a cut list", body: issuesJSON(long...), cutAt: 100_000},
		{name: "a cut list with a repeated key before the cut", body: strings.Replace(issuesJSON(long...), "P01-2", "P01-1", 1), cutAt: 100_000},
		{name: "a refusal", body: `{"error":"x","code":"INTERNAL"}`, status: 500},
	} {
		for _, encoding := range []string{encodingIdentity, encodingGzip} {
			t.Run(c.name+" in "+encoding, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var out io.Writer = w
					if r.Header.Get("Accept-Encoding") == encodingGzip {
						w.Header().Set("Content-Encoding", encodingGzip)
						zw := gzip.NewWriter(w)
						defer func() {
							if c.cutAt == 0 {
								_ = zw.Close()
							}
						}()
						out = zw
					}
					if c.status != 0 {
						w.WriteHeader(c.status)
					}
					if c.cutAt == 0 {
						_, _ = io.WriteString(out, c.body)
						return
					}
					_, _ = io.WriteString(out, c.body[:c.cutAt])
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}))
				defer srv.Close()
				mix := mustMix(t, "1 v1-x token GET /api/v1/issues "+encoding+" whole")
				rt := &mix.Routes[0]
				res, _ := rt.send(context.Background(), newAPI(srv.URL, "token", 1), "/api/v1/issues"+c.query, who{person: "person-0"}, "")
				summary := summarizeRequests([]reqRec{requestRecord(rt, res, "")}, 0, nil, 0, 0).Routes[rt.Name]
				if c.cutAt > 0 || c.status != 0 {
					if res.cut != (c.cutAt > 0) || res.whole != nil || summary.Whole != nil || summary.EarlyEnds != len(summary.Status)-min(1, c.status) || summary.Failures != 1 {
						t.Fatalf("it reads as cut %t, a list %+v and %+v, want an early end %t and no list", res.cut, res.whole, summary, c.cutAt > 0)
					}
					return
				}
				if res.err != nil || res.cut || res.whole == nil {
					t.Fatalf("a body that closed reads as cut %t, %v and %+v", res.cut, res.err, res.whole)
				}
				if c.wrong != "" {
					if !strings.Contains(res.whole.wrong, c.wrong) || summary.Whole.Wrong[res.whole.wrong] != 1 || len(summary.Whole.Counts) != 0 {
						t.Fatalf("it reads as %+v and %+v, want it wrong: %s", res.whole, summary.Whole, c.wrong)
					}
					return
				}
				if res.whole.wrong != "" || res.whole.count != c.count || !maps.Equal(summary.Whole.Counts, map[int64]int{c.count: 1}) {
					t.Fatalf("it reads as %+v and %+v, want %d issues", res.whole, summary.Whole, c.count)
				}
			})
		}
	}
}

// TestTheReadersTakeTheirBodySlowlyUntilTheWindowEnds runs a row of three readers beside no other
// load: each reads one body after another at its own pace, from five minutes before the window's end
// or from its start where that is later, and reads the body under way at the window's end to its
// end. The row is no scheduled request.
//
//nolint:paralleltest // its window is `500 * time.Millisecond` of the real clock
func TestTheReadersTakeTheirBodySlowlyUntilTheWindowEnds(t *testing.T) {
	body := issuesJSON("P01-1") + strings.Repeat(" ", 300_000)
	var mu sync.Mutex
	agents, sent := map[string]int{}, map[uint64]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		_, seq, tag, _ := requestAgentParts(r.Header.Get("User-Agent"))
		agents[tag+" "+r.Header.Get("Accept-Encoding")]++
		sent[seq] = true
		mu.Unlock()
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	mix := mustMix(t, "1 v1-all token GET /api/v1/issues identity whole\n0 v1-slow-readers person GET /api/v1/issues?project={il_big_project} identity whole readers=3")
	if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if rt := mix.nextInTurn(); rt.Caller != "v1-all" {
			t.Fatalf("the schedule sends %s, which its readers alone read", rt.Name)
		}
	}
	cfg := runConfig{sessions: 1, duration: 500 * time.Millisecond, routes: mix}
	st := newStep(cfg, planFixtureSeed(1), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Now())
	load := &requestLoad{recs: newCollector[reqRec](16)}
	var wg sync.WaitGroup
	st.startSlowReaders(context.Background(), newAPI(srv.URL, "token", 4), st.pops[0], load, "loadgen/1 v1 ", &wg)
	wg.Wait()
	recs := load.recs.snapshot()
	last := 0
	for _, r := range recs {
		if r.route != mix.Routes[1].Name || r.whole == nil || r.whole.count != 1 || r.latency < 295*time.Millisecond || r.at < st.winStart.UnixNano() || r.at >= st.winEnd.UnixNano() {
			t.Errorf("a reader's read is %+v, want 300 KB whole over 0.3 s or more, begun in the window", r)
		}
		if !sent[r.seq] {
			t.Errorf("a reader's read has the number %d, which no request carried", r.seq)
		}
		if r.at+int64(r.latency) >= st.winEnd.UnixNano() {
			last++
		}
	}
	if last != 3 {
		t.Errorf("%d of %d reads end past the window's end, want the last one of each of the three readers", last, len(recs))
	}
	if !maps.Equal(agents, map[string]int{formAgent("v1-slow-readers") + " ": len(recs)}) {
		t.Errorf("the server saw %v, want the readers' own agent with no Accept-Encoding", agents)
	}
}

// TestTheRouteMixRefusesAMisplacedWholeOrReadersMarker: whole is read of GET /api/v1/issues alone,
// with no value cycle, no paging placeholder and no group; readers=<n> marks a row that names it, at
// weight 0, which no other row has.
func TestTheRouteMixRefusesAMisplacedWholeOrReadersMarker(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"1 a token GET /api/v2/issues identity whole":                                       "GET /api/v1/issues alone",
		"1 a token GET /api/v1/issues?offset={il_page_offset} identity whole":               "no paging placeholder",
		"1 a token GET /api/v1/issues?priority=0 identity cycle-priority whole":             "names no value cycle",
		"1 a token GET /api/v1/issues identity whole group=1":                               "none is in a group",
		"0 a token GET /api/v1/issues identity readers=4":                                   "marks a row that names whole",
		"1 a token GET /api/v1/issues identity whole readers=4":                             "is not a positive number, or 0 on a row of readers=<n>",
		"0 a token GET /api/v1/issues identity whole":                                       "is not a positive number, or 0 on a row of readers=<n>",
		"0 a token GET /api/v1/issues identity whole readers=0":                             "n a whole number from 1",
		"0 a token GET /api/v1/issues identity whole readers=4\n# no row that is scheduled": "has no routes",
	} {
		if _, err := parseRouteMix("test", line); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q was refused with %v, want %q", line, err, want)
		}
	}
}

const (
	issueListV1TenfoldMixName = "routes-INFRA-7548-v1-tenfold.txt"
	v1TenfoldCountsName       = "routes-INFRA-7548-v1-tenfold.counts.sql"
)

func declaredV1ListKeys(t *testing.T) []string {
	t.Helper()
	files, err := dispatchapi.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(files, func(file dispatchapi.OpenAPIFile) bool { return file.Version == 1 })
	if at < 0 {
		t.Fatal("no OpenAPI document of /api/v1")
	}
	var document struct {
		Paths map[string]map[string]struct {
			Parameters []struct{ Name, In string } `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(files[at].Bytes, &document); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, parameter := range document.Paths["/api/v1/issues"]["get"].Parameters {
		if parameter.In == "query" && parameter.Name != "session" {
			keys = append(keys, parameter.Name)
		}
	}
	if len(keys) == 0 {
		t.Fatal("GET /api/v1/issues declares no query key")
	}
	return keys
}

// TestARowTakenInTurnGoesRoundItsValues: a mix with a list read whole takes its rows in turn, and a
// row that goes round the priorities sends the next one each time it is taken.
func TestARowTakenInTurnGoesRoundItsValues(t *testing.T) {
	t.Parallel()
	mix := mustMix(t, "1 v1-all token GET /api/v1/issues identity whole\n1 v2-priority token GET /api/v2/issues?priority=0&limit=2&offset={il_page_offset} identity cycle-priority")
	if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
		t.Fatal(err)
	}
	st := newStep(runConfig{sessions: 1, duration: time.Second, routes: mix}, planFixtureSeed(1), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Now())
	r := rand.New(rand.NewPCG(1, 1))
	sent := map[string]bool{}
	for range 2 * len(mix.Routes[1].cycle.order) {
		if rt, _ := st.requestPath(st.pops[0], r, 0); rt.Caller != "v1-all" {
			sent[rt.value] = true
		}
	}
	if len(sent) != len(mix.Routes[1].cycle.routes) || len(sent) < 2 {
		t.Fatalf("one round of the priority row sends the values %v, want each of its %d", sent, len(mix.Routes[1].cycle.routes))
	}
}

// TestTheV1TenfoldMixReadsEveryFilterPagedAndWhole holds the mix to the query keys that
// GET /api/v1/issues declares: each filter, and the order, in a page and in a whole list, and no key
// the route does not declare. limit, offset and after place a page, and as_of reads a past cut, so
// none of them is a filter. A mix that lacks one filter's list fails naming it.
func TestTheV1TenfoldMixReadsEveryFilterPagedAndWhole(t *testing.T) {
	t.Parallel()
	mix := checkIssueListMix(t, issueListV1TenfoldMixName)
	declared := declaredV1ListKeys(t)
	missing := func(routes []route) []string {
		read := map[string]bool{}
		for _, rt := range routes {
			_, query, _ := strings.Cut(rt.Template, "?")
			values, err := url.ParseQuery(query)
			if err != nil {
				t.Fatal(err)
			}
			kind := "whole"
			if values.Has("limit") {
				kind = "paged"
			}
			for key := range values {
				if !slices.Contains(declared, key) {
					t.Errorf("%s reads %s, which the route does not declare", rt.Caller, key)
				}
				read[key+" "+kind] = true
			}
		}
		var out []string
		for _, key := range declared {
			for _, kind := range []string{"paged", "whole"} {
				if !slices.Contains([]string{"limit", "offset", "after", "as_of"}, key) && !read[key+" "+kind] {
					out = append(out, key+" "+kind)
				}
			}
		}
		return out
	}
	if lacks := missing(mix.Routes); len(lacks) > 0 {
		t.Errorf("the mix has no form of %v", lacks)
	}
	without := slices.DeleteFunc(slices.Clone(mix.Routes), func(rt route) bool { return rt.Caller == "v1-moved" })
	if lacks := missing(without); !slices.Equal(lacks, []string{"moved whole"}) {
		t.Errorf("a mix without the whole list of moved=true lacks %v", lacks)
	}
}

// TestTheV1TenfoldMixReadsEachListAsOftenAsItsSizeAsks draws the requests of a 5-minute warm-up and
// a 30-minute window as the step sends them, a Poisson arrival at a time, and holds the starts to the
// judge's own rule of the load, over Tenfold's sizes. Its control is the same arrivals with each row
// drawn by its weight at random, which leaves a row unread for longer than the rule allows.
func TestTheV1TenfoldMixReadsEachListAsOftenAsItsSizeAsks(t *testing.T) {
	t.Parallel()
	counts := map[string]int64{"v1-parent": 20, "v1-pinned": 40, "v1-route-unknown": 0, "v1-route-no-holder": 400, "v1-smallest-project": 9, "v1-project-todo": 4931,
		"v1-one-priority-5": 3741, "v1-one-priority-6": 3274, "v1-one-priority-7": 2806, "v1-one-priority-8": 2619, "v1-one-priority-9": 2338,
		"v1-one-priority-10": 1871, "v1-one-priority-11": 1487, "v1-one-priority-12": 935}
	loadRule := func(inTurn bool) []string {
		mix := checkIssueListMix(t, issueListV1TenfoldMixName)
		mix.inTurn = inTurn
		cfg := runConfig{sessions: 1, requests: mix.total, warmup: 5 * time.Minute, duration: 30 * time.Minute, routes: mix, rngSeed: 1}
		st := newStep(cfg, planFixtureSeed(1), log.New(io.Discard, "", 0), 0)
		st.openWindow(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
		picker := st.newRequestPicker(st.pops[0])
		var lines []accessLine
		sent := map[string]summaryReads{}
		openLoopPlan(cfg.rngSeed, requestStream, st.requestPlan(st.pops[0]), st.winStart, st.winEnd, func(r *rand.Rand, at time.Time, in bool) bool {
			rt, _, _ := picker.pick(r, at)
			if in {
				lines = append(lines, accessLine{At: at, Method: http.MethodGet, Route: "/api/v1/issues", UserAgent: taggedAgent("loadgen/1 v1 1", formAgent(rt.Caller)), Status: http.StatusOK})
				sent[rt.Name] = summaryReads{Count: sent[rt.Name].Count + 1}
			}
			return true
		})
		of := map[string]int64{}
		for _, rt := range mix.Routes {
			of[rt.Caller] = largeListIssues + 1
			if n, small := counts[rt.Caller]; small {
				of[rt.Caller] = n
			}
		}
		rep, err := v1FormsReportOf(lines, &mix, sent, of, st.winStart, st.winEnd)
		if err != nil {
			t.Fatal(err)
		}
		return rep.rules[len(rep.rules)-1].fails
	}
	if fails := loadRule(true); len(fails) > 0 {
		t.Errorf("the mix taken in turn fails its load: %v", fails)
	}
	if fails := loadRule(false); len(fails) == 0 {
		t.Error("the mix drawn at random holds the load's rule, so the rule tells nothing")
	}
}

// TestTheV1TenfoldCountsCountWhatTheFormsList runs routes-INFRA-7548-v1-tenfold.counts.sql over
// Tenth's corpus, its variables as the Job's v1_counts sets them. It answers one row for each form
// of the mix and no other but its checks, which are 0; and a Dispatch built from this tree, read by
// the load client as the load reads it, answers each form whole with as many issues. Its listener
// lists one session, which one open issue is routed to. It is none of the corpus's sessions, since a
// session that acted in the private project is hidden from a person's own token, and it acted in a
// public project, so each reader of the mix sees it. One project is private, as in Tenfold's seed
// (writePrivateProject), and one of its open issues is routed to a role nobody holds: a person's own
// token does not see it, so the count of a form read with a token leaves its issues out, and one that
// does not is too high. The label and the priority the mix writes out are those of Tenfold's corpus,
// whose run checks them. Each check fails once another value matches more issues.
func TestTheV1TenfoldCountsCountWhatTheFormsList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, db.Pool, issuelistseed.Tenth)
	if err != nil {
		t.Fatal(err)
	}
	private, err := writePrivateProject(ctx, db.Pool, corpus)
	if err != nil {
		t.Fatal(err)
	}
	reached := issuelistseed.ID("reached session", 0)
	for _, routed := range []struct{ route, private string }{{"session:" + reached, "<>"}, {"role:held-by-nobody", "="}} {
		tag, err := db.Pool.Exec(ctx, "update issues set route = $1 where key = (select key from issues where closed_at is null and project_key "+
			routed.private+" $2 order by key limit 1)", routed.route, private.Key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("route an issue to %s: %v, %d rows", routed.route, err, tag.RowsAffected())
		}
	}
	if _, err := db.Pool.Exec(ctx, "insert into session_projects (session_id, project_key) values ($1, $2)", reached, corpus.LargestProject); err != nil {
		t.Fatal(err)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]listenerwire.SessionInfo{{SessionID: reached, State: listenerwire.SessionLive, LastSeen: time.Now().UnixMilli()}})
	}))
	t.Cleanup(listener.Close)
	mix, err := loadRouteMix(issueListV1TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	if err := bindIssueList(corpus, "test", mix); err != nil {
		t.Fatal(err)
	}
	var tokenForms []string
	for _, rt := range mix.Routes {
		if rt.Identity == identityToken {
			tokenForms = append(tokenForms, rt.Caller)
		}
	}
	text, err := os.ReadFile(v1TenfoldCountsName)
	if err != nil {
		t.Fatal(err)
	}
	var priorities []string
	for _, p := range corpus.Priorities {
		priorities = append(priorities, p.ID)
	}
	variables := map[string]string{"big_project": corpus.LargestProject, "smallest_project": restrictedReaderProject(corpus).Key, "parent": corpus.ParentOf20,
		"pinned_by": corpus.PinnedBy, "priorities": "{" + strings.Join(priorities, ",") + "}", "reached_sessions": "{" + reached + "}", "held_roles": "{}",
		"private_project": private.Key, "token_forms": "{" + strings.Join(tokenForms, ",") + "}"}
	count := func(variables map[string]string) map[string]int64 {
		t.Helper()
		statements := regexp.MustCompile(`:'([a-z_]+)'`).ReplaceAllStringFunc(string(text), func(variable string) string {
			value, known := variables[strings.Trim(variable, ":'")]
			if !known {
				t.Fatalf("%s uses %s, which v1_counts does not set", v1TenfoldCountsName, variable)
			}
			return "'" + value + "'"
		})
		out := map[string]int64{}
		for _, statement := range strings.Split(statements, ";\n") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			rows, err := db.Pool.Query(ctx, statement)
			if err != nil {
				t.Fatalf("%v\n%s", err, statement)
			}
			for rows.Next() {
				var form string
				var total int64
				if err := rows.Scan(&form, &total); err != nil {
					t.Fatal(err)
				}
				if _, twice := out[form]; twice {
					t.Errorf("%s counts %s twice", v1TenfoldCountsName, form)
				}
				out[form] = total
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("%v\n%s", err, statement)
			}
		}
		return out
	}
	counts := count(variables)
	everyReader := maps.Clone(variables)
	everyReader["token_forms"] = "{}"
	all := count(everyReader)
	if shown := counts["v1-page-50"]; shown != all["v1-page-50"]-int64(private.Issues) {
		t.Errorf("v1-page-50, read with a token, counts %d of %d issues, want the %d of %s left out", shown, all["v1-page-50"], private.Issues, private.Key)
	}
	nobodyReached := maps.Clone(variables)
	nobodyReached["reached_sessions"] = "{}"
	if shown, unreached := counts["v1-route-no-holder"], count(nobodyReached)["v1-route-no-holder"]; shown >= all["v1-route-no-holder"] || shown >= unreached {
		t.Errorf("v1-route-no-holder, read with a token, counts %d issues, want fewer than the %d every reader sees and the %d with no session listed",
			shown, all["v1-route-no-holder"], unreached)
	}
	var checks []string
	for form, total := range counts {
		if !strings.HasPrefix(form, "check:") {
			continue
		}
		checks = append(checks, form)
		if total != 0 && form != "check:most-issues-carry-the-label-api" && form != "check:most-issues-resolve-priority-3" {
			t.Errorf("%s is %d, want 0", form, total)
		}
	}

	a := newAPI(startIssueListDispatch(t, db.Pool.Config().ConnString(), "ENVOY_URL="+listener.URL), issueListAgentToken, 4)
	tokens, err := mintTokens(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	for i := range mix.Routes {
		rt := &mix.Routes[i]
		want, counted := counts[rt.Caller]
		delete(counts, rt.Caller)
		if !counted {
			t.Errorf("%s counts no form %s", v1TenfoldCountsName, rt.Caller)
			continue
		}
		rt.form.perSecond = 0
		as := who{person: rt.person}
		if rt.Identity == identityToken {
			as = who{token: tokens[issuelistseed.Login(0)]}
		}
		res, _ := rt.send(ctx, a, rt.render(seedIssue{}, "", nil, ""), as, "")
		if res.whole == nil || res.whole.wrong != "" || res.whole.count != want || (want == 0) != strings.Contains(rt.Template, "route_status=unknown") {
			t.Errorf("%s answers %d, %v and %+v, want its %d issues whole", rt.Caller, res.status, res.err, res.whole, want)
		}
	}
	for form := range counts {
		if !strings.HasPrefix(form, "check:") {
			t.Errorf("%s counts %s, which the mix does not name", v1TenfoldCountsName, form)
		}
	}

	for _, change := range []string{
		"update issues set priority = 0, labels = array['perf'], updated_at = '2026-05-01T00:00:00Z'",
		"update issues set parent_key = '" + corpus.Leaf + "' where key in (select key from issues where parent_key is null and key <> '" + corpus.Leaf + "' order by key limit 60)",
	} {
		if _, err := db.Pool.Exec(ctx, change); err != nil {
			t.Fatalf("%s: %v", change, err)
		}
	}
	slices.Reverse(priorities)
	variables["big_project"], variables["smallest_project"] = variables["smallest_project"], variables["big_project"]
	variables["priorities"] = "{" + strings.Join(priorities, ",") + "}"
	spoiled := count(variables)
	for _, check := range checks {
		if spoiled[check] == 0 {
			t.Errorf("%s stays 0 where another value matches more issues", check)
		}
	}
}

// TestTheV1TenfoldRenderRefusesAPartItsSideDoesNotRun holds job/issue-list-run.sh render to a refusal
// (exit 2) of a part that is none of v1-tenfold's three, of a profile that is not one of its two, of
// either given to another mode, and of the base side without part 1, since parts 2 and 3 build the
// head's server; the head's parts and the base's part 1 it does not refuse.
func TestTheV1TenfoldRenderRefusesAPartItsSideDoesNotRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ mode, side, part, profile, refusal string }{
		{"v1-tenfold", "head", "", "", ""},
		{"v1-tenfold", "head", "3", "", ""},
		{"v1-tenfold", "base", "1", "", ""},
		{"v1-tenfold", "head", "1", "tenth", ""},
		{"v1-tenfold", "head", "4", "", "is none of 1, 2, 3 and empty"},
		{"v1-tenfold", "base", "", "", "runs v1-tenfold's part 1 alone"},
		{"v1-tenfold", "base", "2", "", "runs v1-tenfold's part 1 alone"},
		{"v1-tenfold", "head", "1", "half", "is neither tenfold nor tenth"},
		{"load", "head", "1", "", "is v1-tenfold's alone"},
		{"load", "head", "", "tenth", "ISSUE_LIST_PROFILE is v1-tenfold's alone"},
	} {
		t.Run(c.mode+" "+c.side+" "+c.part+" "+c.profile, func(t *testing.T) {
			cmd := renderIssueListJob(c.mode, c.side, "ISSUE_LIST_V1_PART="+c.part, "ISSUE_LIST_PROFILE="+c.profile)
			output, _ := cmd.CombinedOutput()
			refused := strings.Contains(string(output), "issue-list-run: render: ISSUE_LIST_") && cmd.ProcessState.ExitCode() == 2
			if refused != (c.refusal != "") || !strings.Contains(string(output), c.refusal) {
				t.Fatalf("render exited %d saying %.300q, want the refusal %q", cmd.ProcessState.ExitCode(), output, c.refusal)
			}
		})
	}
}

func TestTheV1CountsTakeThePrivateProjectAndTheTokenForms(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(heapOnlyScript)
	if err != nil {
		t.Fatal(err)
	}
	definitions, _, found := strings.Cut(string(source), "# ---- main ")
	if !found {
		t.Fatal("cannot load the harness functions")
	}
	const (
		forms = `{"form":"v1-page-50","identity":"token"}` + "\n" + `{"form":"v1-all","identity":"app:person-0"}` + "\n" + `{"form":"v1-done","identity":"token"}`
		corps = `{"largest_project":"P01","projects":[{"key":"P01","issues":9},{"key":"P02","issues":1},{"key":"P03","issues":0}],"parent_of_20":"P01-5","pinned_by":"person-0","priorities":[{"id":"a"},{"id":"b"}]%s}`
	)
	private := fmt.Sprintf(corps, `,"private_project":"P02"`)
	for _, c := range []struct {
		name, side, profile, corpus, forms string
		given, refused, after              string
	}{
		{"the head", "head", "tenfold", private, forms, "private_project=P02\ntoken_forms={v1-page-50,v1-done}\n", "", "5"},
		{"the base, which shows every project", "base", "tenfold", private, forms, "private_project=P02\ntoken_forms={}\n", "", "5"},
		{"the small corpus, which has no private project", "head", "tenth", fmt.Sprintf(corps, ""), forms, "private_project=\ntoken_forms={v1-page-50,v1-done}\n", "", "5"},
		{"a whole corpus with no private project", "head", "tenfold", fmt.Sprintf(corps, ""), forms, "", "names no private project", "5"},
		{"a mix with no form that carries a token", "head", "tenfold", private, `{"form":"v1-all","identity":"app:person-0"}`, "", "no form that carries a token", "5"},
		{"a step that moves a count", "head", "tenfold", private, forms, "", "the step's writes moved the count of v1-route-no-holder, so", "3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			work := t.TempDir()
			for name, body := range map[string]string{
				"issue-list-corpus.json": c.corpus, "forms.jsonl": c.forms, "stack.json": `{"ports":{"listener":1}}`,
				"run.sh": definitions + `
mode=v1-tenfold profile=$TEST_PROFILE side=$TEST_SIDE out=$LOADTEST_ROOT/out lt=$LOADTEST_ROOT
stack_json=$LOADTEST_ROOT/stack.json scheduled_forms=$LOADTEST_ROOT/forms.jsonl
v2_listener_roster() { echo '{"reached":[],"held":[]}' >"$out/totals/roster-$1.json"; }
upload() { :; }
stop_test_pg() { :; }
copy_logs() { :; }
stack_psql() {
  printf '%s\n' "$@" >"$LOADTEST_ROOT/given-$1"
  local total=5
  [ "$1" = dispatch_seed ] || total=$TEST_AFTER
  printf 'v1-all\t9\nv1-route-no-holder\t%s\n' "$total"
}
v1_counts
`,
			} {
				if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", filepath.Join(work, "run.sh"))
			cmd.Env = append(os.Environ(), "LOADTEST_ROOT="+work, "TEST_PROFILE="+c.profile, "TEST_SIDE="+c.side, "TEST_AFTER="+c.after)
			output, err := cmd.CombinedOutput()
			if c.refused != "" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 4 || !strings.Contains(string(output), c.refused) {
					t.Fatalf("v1_counts ended with %v, want exit 4 naming %q:\n%s", err, c.refused, output)
				}
				return
			}
			if err != nil {
				t.Fatalf("v1_counts: %v\n%s", err, output)
			}
			for _, database := range []string{"dispatch_seed", "dispatch"} {
				given, err := os.ReadFile(filepath.Join(work, "given-"+database))
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.ReplaceAll(string(given), "-v\n", ""); !strings.Contains(got, "\n"+c.given) {
					t.Errorf("the counts of %s were given\n%s\nwant among them\n%s", database, got, c.given)
				}
			}
		})
	}
}

// TestTheV1TenfoldModeRunsItsPartsAloneOrInTurn runs the mode with its stack, its compiler, its
// PostgreSQL and its test binaries stood in for: a part given alone runs alone, and none given runs
// the three, the later ones after a load that failed too. Each test runs against servers built with
// the test hooks, and a test of Tenfold's corpus with room for its locks. The mode exits 0 where
// every part holds, 3 where a rule or a test fails, and 4 where the judge gives no verdict or a test
// none.
func TestTheV1TenfoldModeRunsItsPartsAloneOrInTurn(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(heapOnlyScript)
	if err != nil {
		t.Fatal(err)
	}
	definitions, _, found := strings.Cut(string(source), "# ---- main ")
	if !found {
		t.Fatal("cannot load the harness functions")
	}
	const (
		holds  = "PASS: every one of 8 rules of the /api/v1 issue list holds."
		broken = "FAIL: 2 of 8 rules of the /api/v1 issue list fail."
	)
	const (
		load       = "load at 51;"
		head       = "./cmd/dispatch of src/packages/envoy with testhooks"
		both       = head + ", ./cmd/dispatch of base-tree/packages/envoy with testhooks, ./loadtest of src/packages/envoy"
		pairs      = "part-3 at 64 locks: " + both + ";"
		statistics = "part-2 at 256 locks: " + head + ";"
		tenfold    = "part-3-tenfold at 256 locks: " + both + ";"
	)
	for _, c := range []struct {
		name, part, report, verdict string
		status                      int
		ran, said                   string
		aside                       string
	}{
		{"the three parts", "", holds, "PASS", 0, load + pairs + statistics + tenfold, "v1-tenfold pass", ""},
		{"part 1 alone", "1", holds, "PASS", 0, load, "v1-tenfold pass", ""},
		{"part 2 alone", "2", holds, "PASS", 0, statistics, "v1-tenfold pass", ""},
		{"part 3 alone", "3", holds, "PASS", 0, pairs + tenfold, "v1-tenfold pass", ""},
		{"a load that fails its rules", "", broken, "PASS", 3, load + pairs + statistics + tenfold, "part 1 (2 of 8 rules of the /api/v1 issue list fail, report.md) failed", ""},
		{"a load with no verdict", "1", "panic", "PASS", 4, load, "gave no verdict", ""},
		{"a test that fails", "3", holds, "FAIL", 3, pairs + tenfold, "TestNoV1ListTakesMoreDatabaseTimeThanTheBase TestNoV1TenfoldListTakesMoreDatabaseTimeThanTheBase failed", ""},
		{"a test that skips", "2", holds, "SKIP", 4, statistics, "TestEachV1ListEndsWholeWithNoStatistics SKIP", ""},
		{name: "a base set aside that fails its rules", part: "1", report: broken, verdict: "PASS", status: 3, ran: load, said: "part 1 (2 of 8 rules of the /api/v1 issue list fail, report.md) failed", aside: "STEP issue-lists IS SET ASIDE"},
		{name: "a base set aside on which every rule holds", part: "1", report: holds, verdict: "PASS", status: 4, ran: load, said: "no rule failed, so it is no control", aside: "STEP issue-lists IS SET ASIDE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			work := t.TempDir()
			script := definitions + `
mode=v1-tenfold v1_part=$TEST_PART profile=tenfold work=$TEST_WORK out=$TEST_WORK/out bucket=gs://fixture/run
src=$TEST_WORK/src lt=$TEST_WORK/lt step=$TEST_WORK/step mix=mix base_commit=base
test_pgdata=$TEST_WORK/testpg/data test_pg_options='-c fsync=off' test_db=postgres://fixture pg_bin=$TEST_WORK/pg
mkdir -p "$out" "$step" "$pg_bin" "$src/packages/envoy" "$work/base-tree/packages/envoy"
cat >"$pg_bin/pg_ctl" <<'BASH'
#!/usr/bin/env bash
[ "${!#}" = restart ] || exit 9
locks=$(sed -n 's/.*max_locks_per_transaction=\([0-9]*\).*/\1/p' <<<"$*")
echo "${locks:-64}" >"$TEST_WORK/locks"
BASH
printf '#!/usr/bin/env bash\ncat "$TEST_WORK/locks"\n' >"$pg_bin/psql"
chmod +x "$pg_bin/pg_ctl" "$pg_bin/psql"
printf '{"window_start":"2026-12-28T09:00:00Z","window_end":"2026-12-28T09:30:00Z"}' >"$step/meta.json"
echo fixture >"$out/cgroup-start.txt"; echo fixture >"$out/cgroup-end.txt"
ran=
load_setup() { [ "$*" = "routes-INFRA-7548-v1-tenfold.txt tenfold" ] || exit 9; }
load_step() { ran="${ran}load at $(sed -n 's/^DISPATCH_POOL_SIZE_SHARED=//p' "$LOADTEST_DISPATCH_ENV");" step_set_aside=$TEST_ASIDE; }
stack_psql() { echo 163710; }
logged() { [ "$1" != report ] || { printf '%s\n' "$TEST_REPORT" >"$out/report.log"; [[ $TEST_REPORT == PASS* ]]; }; }
run_tests() {
  local program programs=
  for program in "$DISPATCH_V1_TENFOLD_HEAD_SERVER" "${DISPATCH_V1_TENFOLD_BASE_SERVER:-}" "${DISPATCH_V1_TENFOLD_LOADGEN:-}"; do
    [ -z "$program" ] || programs="${programs:+$programs, }$(<"$program")"
  done
  ran="$ran$3 at $(<"$TEST_WORK/locks") locks: $programs;"
  printf '%s\t%s\t%s\n' "$3" "$4" "$TEST_VERDICT" >>"$verdicts"
}
for stub in fills_done v1_counts report_head disk_report upload build_test_binary fetch_commit export_base copy_logs; do eval "$stub() { :; }"; done
start_test_pg() { echo 64 >"$TEST_WORK/locks"; }
go() {
  [ "$1 $2" = "build -o" ] || exit 9
  local program=$3 tags=
  shift 3
  [ "$1" != -tags ] || { tags=" with $2"; shift 2; }
  printf '%s of %s%s' "$1" "${PWD#"$TEST_WORK/"}" "$tags" >"$program"
}
stop_test_pg() { echo "ran: $ran"; }
run_v1_tenfold
`
			scriptPath := work + "/run.sh"
			if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", scriptPath)
			cmd.Env = append(os.Environ(), "TEST_WORK="+work, "TEST_PART="+c.part, "TEST_REPORT="+c.report, "TEST_VERDICT="+c.verdict, "TEST_ASIDE="+c.aside)
			output, _ := cmd.CombinedOutput()
			if status := cmd.ProcessState.ExitCode(); status != c.status || !strings.Contains(string(output), "\nran: "+c.ran+"\n") && !strings.HasPrefix(string(output), "ran: "+c.ran+"\n") || !strings.Contains(string(output), c.said) {
				t.Fatalf("the mode exited %d, want %d, having run %q and said %q:\n%s", status, c.status, c.ran, c.said, output)
			}
		})
	}
}
