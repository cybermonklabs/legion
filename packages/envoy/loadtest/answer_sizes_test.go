package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// sizedAnswers answers each path's text, gzipped where the path starts with /gzip and the request
// takes gzip, with the status its ?status= names, and gives how many bytes it sent of a path.
func sizedAnswers(t *testing.T, texts map[string]string) (*api, func(path string) int64) {
	t.Helper()
	encoded := func(path, accept string) ([]byte, bool) {
		if !strings.HasPrefix(path, "/gzip") || accept != encodingGzip {
			return []byte(texts[path]), false
		}
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		if _, err := io.WriteString(w, texts[path]); err != nil {
			t.Error(err)
		}
		if err := w.Close(); err != nil {
			t.Error(err)
		}
		return b.Bytes(), true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := http.StatusOK
		if named := r.URL.Query().Get("status"); named != "" {
			status, _ = strconv.Atoi(named)
		}
		body, zipped := encoded(r.URL.Path, r.Header.Get("Accept-Encoding"))
		if zipped {
			w.Header().Set("Content-Encoding", encodingGzip)
		}
		w.WriteHeader(status)
		if status != http.StatusNotModified {
			_, _ = w.Write(body)
		}
	}))
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, "", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	return a, func(path string) int64 {
		body, _ := encoded(path, encodingGzip)
		return int64(len(body))
	}
}

// An answer's size is the bytes its server sent, as production's request line counts them: the
// gzipped bytes of an answer sent gzipped, whose body the caller still reads as text, the text's of
// one sent plain, and 0 of a 304, which carries none though it names an encoding.
func TestAnAnswersSizeIsTheBytesItsServerSent(t *testing.T) {
	t.Parallel()
	long := strings.Repeat(`{"title":"harbor"},`, 500)
	a, sent := sizedAnswers(t, map[string]string{"/gzip/list": long, "/plain/list": long, "/plain/empty": "[]\n"})
	for _, c := range []struct {
		path, body string
		status     int
		bytes      int64
	}{
		{"/gzip/list", long, http.StatusOK, sent("/gzip/list")},
		{"/plain/list", long, http.StatusOK, int64(len(long))},
		{"/plain/empty", "[]\n", http.StatusOK, 3},
		{"/gzip/list?status=304", "", http.StatusNotModified, 0},
		{"/gzip/list?status=404", long, http.StatusNotFound, sent("/gzip/list")},
	} {
		res := a.callMix(t.Context(), http.MethodGet, c.path, who{}, nil, sendOptions{})
		if res.err != nil || res.status != c.status || string(res.body) != c.body || res.bytes != c.bytes {
			t.Errorf("%s answered %d with %d bytes sent and a body of %d (%v), want %d, %d bytes and a body of %d",
				c.path, res.status, res.bytes, len(res.body), res.err, c.status, c.bytes, len(c.body))
		}
	}
	if gz := sent("/gzip/list"); gz >= int64(len(long))/2 {
		t.Fatalf("the gzipped list is %d bytes of %d, so the test tells no wire size from a text's", gz, len(long))
	}
}

// The mix record gives each route's median answer beside production's, over every answer of the
// route's entries but its 304s, which carry no body and are counted apart; a refusal is an answer,
// and a request with no answer is none.
func TestTheMixRecordGivesEachRoutesMedianAnswerBesideProductions(t *testing.T) {
	t.Parallel()
	const events = "/api/v1/issues/{key}/events"
	s := mixTestSetup(t, mixReplayOptions{only: "GET " + events, hour: "22"})
	entry := s.entries[0]
	form := *entry
	form.Name = entry.Name + "?limit=500"
	s.entries = append(s.entries, &form)
	for i := range s.doc.Routes {
		if r := &s.doc.Routes[i]; r.Method == http.MethodGet && r.Route == events {
			r.AnswerBytes = mixBytes{P50: 4000, P95: 9000}
		}
	}
	long := strings.Repeat(`{"title":"harbor"},`, 500)
	a, sent := sizedAnswers(t, map[string]string{"/gzip/long": long, "/plain/10": strings.Repeat("x", 10), "/plain/30": strings.Repeat("x", 30), "/plain/404": "gone"})
	mr := newMixRun(s, newLogger("test", io.Discard))
	load := &requestLoad{recs: newCollector[reqRec](4)}
	for _, r := range []struct {
		entry *mixEntry
		api   *api
		path  string
	}{
		{entry, a, "/plain/10"}, {entry, a, "/plain/404?status=404"}, {&form, a, "/plain/30"}, {&form, a, "/gzip/long"}, {&form, a, "/gzip/long"},
		{entry, a, "/gzip/long?status=304"}, {entry, a, "/gzip/long?status=304"}, {entry, a, "/gzip/long?status=304"},
		{entry, refusedTestDial(), "/plain/10"}, {entry, refusedTestDial(), "/plain/10"}, {entry, refusedTestDial(), "/plain/10"},
	} {
		mr.send(t.Context(), r.api, mixRequest{entry: r.entry, method: http.MethodGet, path: r.path}, true, load)
	}
	if gz := sent("/gzip/long"); gz <= 30 {
		t.Fatalf("the gzipped answer is %d bytes, not above the median's 30", gz)
	}
	got := mr.record(load.recs.snapshot(), nil, nil, mixSocketCounts{}).AnswerSizes
	want := []routeAnswerSize{{Method: http.MethodGet, Route: events, Answers: 8, NotModified: 3, Refused: 1, P50: 30, DecodedP50: 30, ProductionP50: 4000}}
	if !slices.Equal(got, want) {
		t.Errorf("the mix record's answer sizes are %#v, want %+v", got, want)
	}

	load = &requestLoad{recs: newCollector[reqRec](4)}
	mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodGet, path: "/gzip/long"}, true, load)
	got = mr.record(load.recs.snapshot(), nil, nil, mixSocketCounts{}).AnswerSizes
	want = []routeAnswerSize{{Method: http.MethodGet, Route: events, Answers: 1, P50: sent("/gzip/long"), DecodedP50: int64(len(long)), ProductionP50: 4000}}
	if !slices.Equal(got, want) {
		t.Errorf("over one gzipped answer the answer sizes are %#v, want %+v", got, want)
	}
}

// A route none of whose answers carried a body has a median of 0, not production's size.
func TestARouteThatAnsweredOnly304HasAMedianOfNothing(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", hour: "22"})
	entry := s.entries[0]
	recs := []reqRec{{route: entry.Name, status: http.StatusNotModified}, {route: entry.Name, status: http.StatusNotModified}}
	got := newMixRun(s, newLogger("test", io.Discard)).record(recs, nil, nil, mixSocketCounts{}).AnswerSizes
	if len(got) != 1 || got[0].Answers != 2 || got[0].NotModified != 2 || got[0].P50 != 0 || !got[0].small() {
		t.Errorf("the answer sizes are %#v, want one route of two 304s with a median of 0, a small one", got)
	}
}

func stepOfAnswerSizes(t *testing.T, sizes []routeAnswerSize) (measures []measure, rep report, markdown string) {
	t.Helper()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{
		MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Entries: []mixEntryRecord{issueReadPlanned}, AnswerSizes: sizes,
	}})
	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	measures = runJudgeMeasures(in)
	rep = judgeReport(in, run, measures)
	return measures, rep, renderReportMarkdown(rep)
}

const smallIssueRead = "the run's median answer is under half of production's: GET /api/v1/issues/{key} 499 bytes against 1000"

// A route whose median answer is under half of production's stands in the report's table with both
// medians, and each line of the route and of its family names it beside the limit; its state is
// still what the window measured. A route at half of production's size stands in no table, and no
// line names it.
func TestTheReportNamesARouteOfSmallAnswersBesideItsLimits(t *testing.T) {
	t.Parallel()
	small := routeAnswerSize{Method: http.MethodGet, Route: "/api/v1/issues/{key}", Answers: 97, NotModified: 7, Refused: 2, P50: 499, DecodedP50: 1200, ProductionP50: 1000}
	half := small
	half.P50 = 500
	other := routeAnswerSize{Method: http.MethodGet, Route: "/api/v1/projects", Answers: 5, P50: 4000, ProductionP50: 1606}

	named, rep, markdown := stepOfAnswerSizes(t, []routeAnswerSize{small, other})
	if rep.AnswerSizes == nil || rep.AnswerSizes.Compared != 2 || !slices.Equal(rep.AnswerSizes.Small, []routeAnswerSize{small}) {
		t.Errorf("the report's answer sizes are %#v, want the one small route of the two compared", rep.AnswerSizes)
	}
	if row := "| GET /api/v1/issues/{key} | 97 | 7 | 2 | 499 | 1200 | 1000 |"; !strings.Contains(markdown, row) {
		t.Errorf("the report has no row %q:\n%s", row, markdown)
	}

	unnamed, rep, markdown := stepOfAnswerSizes(t, []routeAnswerSize{half, other})
	if rep.AnswerSizes == nil || rep.AnswerSizes.Compared != 2 || len(rep.AnswerSizes.Small) != 0 {
		t.Errorf("at half of production's size the report's answer sizes are %#v, want two compared and none small", rep.AnswerSizes)
	}
	if !strings.Contains(markdown, "none of the 2 routes") {
		t.Errorf("the report does not say that none of the 2 routes is small:\n%s", markdown)
	}
	for _, m := range unnamed {
		if strings.Contains(m.Reason, "median answer") {
			t.Errorf("at half of production's size %s says %q", m.ID, m.Reason)
		}
	}
	for _, id := range []string{"family.issue-read.read.p95", "family.issue-read.read.p99", "family.issue-read.read.5xx_rate"} {
		m, control := measureByID(t, named, id), measureByID(t, unnamed, id)
		if m.State != control.State || m.Reason != joinReasons(smallIssueRead, control.Reason) {
			t.Errorf("%s is %s and says %q, want %s, as with an answer of production's size, and %q named first", id, m.State, m.Reason, control.State, smallIssueRead)
		}
	}
}

// A step whose summary holds no answer size says so: it is not a step with no small answer.
func TestAStepWithNoAnswerSizeSaysSo(t *testing.T) {
	t.Parallel()
	_, rep, markdown := stepOfAnswerSizes(t, nil)
	if rep.AnswerSizes != nil || !strings.Contains(markdown, "The run recorded no answer's size") || strings.Contains(markdown, "The median answer of none of the") {
		t.Errorf("the report's answer sizes are %#v, want none and a line that says the run recorded none:\n%s", rep.AnswerSizes, markdown)
	}
}

// The judge's own output names each small route, whatever the exit status its limits give.
func TestTheJudgeLogsEachRouteOfSmallAnswers(t *testing.T) {
	t.Parallel()
	small := routeAnswerSize{Method: http.MethodGet, Route: "/api/v1/agents", Answers: 9, P50: 3, DecodedP50: 3, ProductionP50: 145649}
	in := judgeInput{AnswerSizes: []routeAnswerSize{small, {Method: http.MethodGet, Route: "/api/v1/projects", Answers: 9, P50: 1606, ProductionP50: 1606}}}
	var out bytes.Buffer
	logSmallAnswers(newLogger("judge", &out), in.AnswerSizes)
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "SMALL ANSWERS GET /api/v1/agents 3 bytes against 145649") {
		t.Errorf("the judge logs %q, want one line of the small route", got)
	}
}
