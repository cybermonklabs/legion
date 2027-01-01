package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	searchP95ID     = "route.GET /api/v1/search.p95"
	searchP99ID     = "route.GET /api/v1/search.p99"
	searchMissingID = "route.GET /api/v1/search.lines_missing"
)

type searchRun struct {
	requests int
	slow     int
	lines    []string
	series   map[string]float64
}

func judgedSearchRun(t *testing.T, run searchRun) (judgeInput, []measure) {
	t.Helper()
	dir := judgeInputFixture(t)
	first, last := map[string]float64{}, map[string]float64{}
	httpObs(last, "GET", "/api/v1/search", "2xx", slices.Repeat([]float64{0.04}, run.requests-run.slow)...)
	httpObs(last, "GET", "/api/v1/search", "2xx", slices.Repeat([]float64{9}, run.slow)...)
	for key, v := range run.series {
		first[key], last[key] = 0, v
	}
	writeJudgeStepJSON(t, dir, judgeProcessesFile, judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{
		{At: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), Series: last}}})
	n := int64(run.requests)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: "mixsha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Entries: []mixEntryRecord{{Name: "GET /api/v1/search", Method: "GET", Route: "/api/v1/search", Family: familySearch, Kind: kindRead,
			PerSecond: 1, RequestsPerDay: 86400, Offered: n, Sent: n, Answered: n}}}})
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"), []byte(strings.Join(run.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	return in, runJudgeMeasures(in)
}

func driverSearches(n int, at time.Time, marks string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = driverLine(requestLineAt(at.Add(time.Duration(i)*time.Millisecond), "GET", "/api/v1/search", 200, 40)) + marks
	}
	return out
}

// A search whose request line never reached the log may have been a degraded answer, which counts
// above every limit, so the judge counts each as one: 5 of 1,000 leave the route's p95 and p99
// passing, and 15 leave its p99, which allows 10, unmeasured, never a pass and never a miss, while
// its p95 still passes. Another caller's lines hide none of them, and a line written once the
// window has ended is its request's all the same.
func TestJudgeCountsASearchWithNoLineAsSlowerThanTheLimit(t *testing.T) {
	inWindow := winStart.Add(time.Minute)
	const plain = ` search_degraded=""`
	probes := searchAnswers(inWindow, 200, plain)
	for _, c := range []struct {
		name     string
		run      searchRun
		p95, p99 measureState
		missing  float64
	}{
		{"every line kept", searchRun{requests: 1000, lines: driverSearches(1000, inWindow, plain)}, measurePass, measurePass, 0},
		{"a few lines missing", searchRun{requests: 1000, lines: driverSearches(995, inWindow, plain)}, measurePass, measurePass, 5},
		{"more missing than the p99 allows", searchRun{requests: 1000, lines: driverSearches(985, inWindow, plain)}, measurePass, measureUnmeasured, 15},
		{"another caller's lines beside them", searchRun{requests: 1000, lines: slices.Concat(driverSearches(985, inWindow, plain), probes)}, measurePass, measureUnmeasured, 15},
		{"the last lines written after the window's end", searchRun{requests: 1000, lines: slices.Concat(driverSearches(980, inWindow, plain),
			driverSearches(20, winStart.Add(30*time.Minute+time.Second), plain))}, measurePass, measurePass, 0},
		{"a miss without them", searchRun{requests: 1000, slow: 20, lines: driverSearches(985, inWindow, plain)}, measurePass, measureFail, 15},
		{"no line at all", searchRun{requests: 1000, lines: []string{requestLineAt(inWindow, "GET", "/api/v1/issues/{key}", 200, 10)}}, measureUnmeasured, measureUnmeasured, 1000},
	} {
		for form, lines := range map[string][]string{"text": c.run.lines, "JSON": jsonForms(t, c.run.lines)} {
			t.Run(c.name+", "+form, func(t *testing.T) {
				run := c.run
				run.lines = lines
				_, ms := judgedSearchRun(t, run)
				for id, want := range map[string]measureState{searchP95ID: c.p95, searchP99ID: c.p99, "family.search.read.p95": c.p95, "family.search.read.p99": c.p99} {
					if m := measureByID(t, ms, id); m.State != want || !m.Gated || (want == measureUnmeasured) != (m.Value == nil) {
						t.Errorf("%s is %+v (value %v), want it gated and %s", id, m, shown(m.Value), want)
					}
				}
				ungatedValue(t, ms, searchMissingID, c.missing)
			})
		}
	}
}

func TestTheReportNamesTheMinutesOfAJoinBesideASearchLineThatMissesOnlyInThem(t *testing.T) {
	t.Parallel()
	slow := make([]string, 60)
	for i := range slow {
		slow[i] = driverLine(requestLineAt(winStart.Add(5*time.Minute+time.Duration(i)*time.Second), "GET", "/api/v1/search", 200, 9000)) + ` search_degraded=""`
	}
	run := searchRun{requests: 1000, slow: 60, lines: slices.Concat(driverSearches(940, winStart.Add(time.Minute), ` search_degraded=""`), slow)}
	in, without := judgedSearchRun(t, run)
	if md, want := renderReportMarkdown(reportOf(in, reportRun{}, without)), "- `"+searchP95ID+"` misses its limit: no join over 5 s in the log; shorter ones are not logged."; !strings.Contains(md, want) {
		t.Errorf("REPORT.md of a run with no join lacks %q:\n%s", want, md)
	}
	run.lines = append(run.lines, `time=`+winStart.Add(6*time.Minute+10*time.Second).Format(time.RFC3339Nano)+
		` level=INFO msg="dispatch: joined segments of a search index" index=search_items_bm25 took=1m5s levels_before="[8 1]" levels="[0 2]" cut=false`)
	in, with := judgedSearchRun(t, run)
	if !reflect.DeepEqual(with, without) {
		t.Errorf("a join changed the judge's lines from %+v to %+v", without, with)
	}
	want := "- `" + searchP95ID + "` misses its limit only in the minutes in which a join of the keyword index ran (" + clockTime(winStart.Add(5*time.Minute)) + " to " +
		clockTime(winStart.Add(7*time.Minute)) + "): 940 of 1000 searches meet it, and 940 of 940 without those minutes."
	if md := renderReportMarkdown(reportOf(in, reportRun{}, with)); !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}
	in, whole := judgedSearchRun(t, searchRun{requests: 60, slow: 60, lines: run.lines[940:]})
	if md, want := renderReportMarkdown(reportOf(in, reportRun{}, whole)), "- `"+searchP95ID+"` misses its limit: a join of the keyword index ran in each minute that holds one of its searches ("; !strings.Contains(md, want) {
		t.Errorf("REPORT.md of a run with a join beside every search lacks %q:\n%s", want, md)
	}
}

func TestAVoidSearchPercentileNamesItsRouteBothCountsAndTheShare(t *testing.T) {
	_, ms := judgedSearchRun(t, searchRun{requests: 1000, lines: driverSearches(985, winStart.Add(time.Minute), ` search_degraded=""`)})
	m := measureByID(t, ms, searchP99ID)
	for _, want := range []string{"GET /api/v1/search", "1000", "985", "1.5%"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("the void p99's reason does not name %s: %s", want, m.Reason)
		}
	}
}

// A search sent in the window and answered after its end is the window's, so its degraded mark
// counts though its line's own time is past the window.
func TestJudgeCountsTheDegradedMarkOfASearchAnsweredAfterTheWindow(t *testing.T) {
	lines := slices.Concat(driverSearches(985, winStart.Add(time.Minute), ` search_degraded=""`), driverSearches(15, winStart.Add(30*time.Minute+time.Second), markBusy))
	_, ms := judgedSearchRun(t, searchRun{requests: 1000, lines: lines})
	if m := measureByID(t, ms, searchP99ID); m.State != measureFail {
		t.Errorf("15 degraded answers just after the window's end leave the p99 %+v, want a miss", m)
	}
}

// A window with no request line measures nothing: the search lines and each family's agreement are
// unmeasured, naming the log, whatever lines the log holds of other times.
func TestJudgeReadsNothingFromALogWithNoLineInTheWindow(t *testing.T) {
	before := driverSearches(1000, winStart.Add(-time.Minute), ` search_degraded=""`)
	_, ms := judgedSearchRun(t, searchRun{requests: 1000, lines: before})
	for _, id := range []string{searchP95ID, searchP99ID, "family.search.read.p99", "void.search.cold_graph", "search.degraded", "series.agreement.search.p95"} {
		if m := measureByID(t, ms, id); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "final-metrics-pod.log") {
			t.Errorf("%s is %+v, want it unmeasured, naming the pod's log", id, m)
		}
	}
}

func TestAJudgeInputWithNoCountOfLinesLeavesTheSearchUnmeasured(t *testing.T) {
	in, _ := judgedSearchRun(t, searchRun{requests: 1000, lines: driverSearches(1000, winStart.Add(time.Minute), ` search_degraded=""`)})
	in.RequestLines = nil
	if m := measureByID(t, runJudgeMeasures(in), searchP99ID); m.State != measureUnmeasured || !strings.Contains(m.Reason, judgeInputFile) {
		t.Errorf("a judge input that counts no line gives the p99 %+v, want it unmeasured, naming %s", m, judgeInputFile)
	}
}

// A missing line may be of an answer without a warm meaning graph, of which the run allows none, so
// with a line missing the server's own count of those answers decides.
func TestAMissingLineLeavesTheColdGraphAnswersToTheServersCount(t *testing.T) {
	served := func(cold float64) map[string]float64 {
		of := func(cause string) string {
			return metricKey(searchDegradedMetric, map[string]string{"reason": searchDegradedMeaningPartial, "cause": cause})
		}
		return map[string]float64{of("graph_cold"): cold, of("graph_missing"): 0}
	}
	lines := driverSearches(995, winStart.Add(time.Minute), ` search_degraded=""`)
	for _, c := range []struct {
		name   string
		series map[string]float64
		lines  []string
		state  measureState
	}{
		{"the server counted none", served(0), lines, measurePass},
		{"the server counted one", served(1), lines, measureFail},
		{"the server counts none of them", nil, lines, measureUnmeasured},
		{"no line is missing", nil, append(slices.Clone(lines), driverSearches(5, winStart.Add(2*time.Minute), ` search_degraded=""`)...), measurePass},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, ms := judgedSearchRun(t, searchRun{requests: 1000, lines: c.lines, series: c.series})
			if m := measureByID(t, ms, "void.search.cold_graph"); m.State != c.state {
				t.Errorf("void.search.cold_graph is %+v (value %v), want %s", m, shown(m.Value), c.state)
			}
		})
	}
}

// The server's own count of the lines it dropped stands beside the comparison, and a build that
// exports none leaves it unmeasured, never 0.
func TestJudgePostsTheLinesTheServerCountedAsDropped(t *testing.T) {
	lines := driverSearches(1000, winStart.Add(time.Minute), ` search_degraded=""`)
	series := map[string]float64{}
	for outcome, n := range map[string]float64{"written": 990, "dropped": 7, "failed": 0, "abandoned": 3} {
		series[metricKey(accessLinesMetric, map[string]string{"outcome": outcome})] = n
	}
	_, counted := judgedSearchRun(t, searchRun{requests: 1000, lines: lines, series: series})
	ungatedValue(t, counted, "request_lines.dropped", 7)
	ungatedValue(t, counted, "request_lines.failed", 0)
	ungatedValue(t, counted, "request_lines.abandoned", 3)
	_, none := judgedSearchRun(t, searchRun{requests: 1000, lines: lines})
	ungatedUnmeasured(t, none, "request_lines.dropped", accessLinesMetric)
}

// The driver marks each search it counts in the window, so the lines of a server count them exactly:
// a warm-up search, and a search of another run on the same pod, are none of them.
func TestTheServersLinesCountTheSearchesTheDriverCounts(t *testing.T) {
	for form, handler := range map[string]func(w io.Writer) slog.Handler{
		"text": func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) },
		"JSON": logging.NewCloudHandler,
	} {
		t.Run(form, func(t *testing.T) {
			var log bytes.Buffer
			srv := httptest.NewServer(accesslog.HandlerOn("/api/v1/search", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"results":[]}`)
			}), nil, slog.New(handler(&log)), nil))
			search := &mixEntry{Name: "GET /api/v1/search", Method: "GET", Route: "/api/v1/search", Family: familySearch, source: &mixRoute{}}
			a := newAPI(srv.URL, "", 1)
			send := func(nonce string, in bool, n int) *mixRecord {
				mr := newMixRun(&mixSetup{entries: []*mixEntry{search}}, newLogger("test", io.Discard))
				mr.windowAgent = mixWindowAgent(nonce)
				recs := newCollector[reqRec](16)
				for range n {
					mr.send(context.Background(), a, mixRequest{entry: search, method: "GET", path: "/api/v1/search"}, in, recs)
				}
				return mr.record(recs.snapshot(), nil, nil, mixSocketCounts{})
			}
			send("000000007", true, 4)
			send("000000042", false, 2)
			rec := send("000000042", true, 3)
			a.client.CloseIdleConnections()
			srv.Close()
			rl := requestLines{byFamily: map[routeFamily][]int64{}, agent: mixWindowAgent("000000042")}
			if err := rl.read(bytes.NewReader(log.Bytes())); err != nil {
				t.Fatal(err)
			}
			want := []requestLineCount{{Method: "GET", Route: "/api/v1/search", Requests: 3, Lines: 3}}
			if got := rl.counts(rec); !slices.Equal(got, want) {
				b, _ := json.Marshal(got)
				t.Errorf("the lines count %s, want the driver's 3 of the window", b)
			}
		})
	}
}
