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
	if res := a.callMix(t.Context(), http.MethodGet, "/gzip/list", who{}, nil, sendOptions{plain: true}); res.err != nil || string(res.body) != long || res.bytes != int64(len(long)) {
		t.Errorf("a read without gzip got %d bytes and a body of %d (%v), want the text's %d", res.bytes, len(res.body), res.err, len(long))
	}
	if gz := sent("/gzip/list"); gz >= int64(len(long))/2 {
		t.Fatalf("the gzipped list is %d bytes of %d, so the test tells no wire size from a text's", gz, len(long))
	}
}

// The mix record gives each route's median answer beside production's, over every answer of the
// route's entries but its 304s, which carry no body and are counted apart; a refusal is an answer,
// and a request with no answer is none. The sizes of the answers with success stand beside it alone.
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
	gzipped, text := sent("/gzip/long"), int64(len(long))
	want := []routeAnswerSize{{Method: http.MethodGet, Route: events, Answers: 8, NotModified: 3, Refused: 1, P50: 30, DecodedP50: 30, ProductionP50: 4000,
		Succeeded: succeededSizes{Answers: 4, P50: 30, P90: gzipped, P95: gzipped, DecodedP50: 30, DecodedP90: text, DecodedP95: text}}}
	if !slices.Equal(got, want) {
		t.Errorf("the mix record's answer sizes are %#v, want %+v", got, want)
	}

	load = &requestLoad{recs: newCollector[reqRec](4)}
	mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodGet, path: "/gzip/long"}, true, load)
	got = mr.record(load.recs.snapshot(), nil, nil, mixSocketCounts{}).AnswerSizes
	want = []routeAnswerSize{{Method: http.MethodGet, Route: events, Answers: 1, P50: gzipped, DecodedP50: text, ProductionP50: 4000,
		Succeeded: succeededSizes{Answers: 1, P50: gzipped, P90: gzipped, P95: gzipped, DecodedP50: text, DecodedP90: text, DecodedP95: text}}}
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
	if len(got) != 1 || got[0].Answers != 2 || got[0].NotModified != 2 || got[0].P50 != 0 || got[0].Succeeded != (succeededSizes{}) {
		t.Fatalf("the answer sizes are %#v, want one route of two 304s with a median of 0", got)
	}
	if r := (judgeInput{AnswerSizes: got}).comparedAnswers()[0]; !r.outside() || !strings.HasPrefix(r.sizes(), "no answer with success against a median of ") {
		t.Errorf("the route compares as %+v, want one that is not of production's size, for want of an answer with success", r)
	}
}

func TestTheMixRecordGivesTheSizesOfARouteThatTheMixHasNone(t *testing.T) {
	t.Parallel()
	const events = "/api/v1/issues/{key}/events"
	s := mixTestSetup(t, mixReplayOptions{only: "GET " + events, hour: "22"})
	for i := range s.doc.Routes {
		s.doc.Routes[i].AnswerBytes = mixBytes{}
	}
	recs := []reqRec{{route: s.entries[0].Name, status: http.StatusOK, answerBytes: 7, decodedBytes: 9}}
	got := newMixRun(s, newLogger("test", io.Discard)).record(recs, nil, nil, mixSocketCounts{}).AnswerSizes
	if len(got) != 1 || got[0].Answers != 1 || got[0].P50 != 7 || got[0].ProductionP50 != 0 {
		t.Errorf("the answer sizes are %#v, want the route's one answer of 7 bytes and no size of production's", got)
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

var (
	shortIssueRead = routeAnswerSize{Method: http.MethodGet, Route: "/api/v1/issues/{key}", Answers: 97, NotModified: 7, Refused: 2, P50: 499, DecodedP50: 1200, ProductionP50: 1000,
		Succeeded: succeededSizes{Answers: 88, P50: 499, P90: 900, P95: 950, DecodedP50: 1200, DecodedP90: 2000, DecodedP95: 2100}}
	evenProjects = routeAnswerSize{Method: http.MethodGet, Route: "/api/v1/projects", Answers: 5, P50: 3000, ProductionP50: 1606,
		Succeeded: succeededSizes{Answers: 5, P50: 3000, P90: 3000, P95: 3000, DecodedP50: 9000, DecodedP90: 9000, DecodedP95: 9000}}
)

const shortIssueReadNamed = "GET /api/v1/issues/{key}, 95.1% of the requests: median 499 bytes against 1000; no reason given"

// A route whose median answer is under half of production's stands in the report's first lines and in
// its table with both medians, and each line of the route and of its family names it beside the
// limit; its state is still what the window measured. A route at half of production's size is named
// in no line.
func TestTheReportNamesARouteOfAnotherAnswerSizeBesideItsLimits(t *testing.T) {
	t.Parallel()
	named, rep, markdown := stepOfAnswerSizes(t, []routeAnswerSize{shortIssueRead, evenProjects})
	if s := rep.AnswerSizes; s == nil || s.Compared != 2 || s.Inside != 1 || s.Large != 2 || s.LargeInside != 1 || len(s.Routes) != 2 {
		t.Errorf("the report's answer sizes are %+v, want one of the two routes inside", s)
	}
	first := "# Load test report\n\n**The run does not answer 1 route with production's size**, each with more than 1% of its requests (bytes as sent, the run's against production's):\n\n- " + shortIssueReadNamed + "\n\n"
	if !strings.HasPrefix(markdown, first) {
		t.Errorf("the report does not begin with\n%s\nit is\n%s", first, markdown)
	}
	if row := "| GET /api/v1/issues/{key} | 95.1% | 97 | 7 | 2 | 499 / 1200 / 1000 | p95 950 / 2100 / — | the day's sample | **no** | no reason given |"; !strings.Contains(markdown, row) {
		t.Errorf("the report has no row %q:\n%s", row, markdown)
	}

	half := shortIssueRead
	half.Succeeded.P50 = 500
	unnamed, rep, markdown := stepOfAnswerSizes(t, []routeAnswerSize{half, evenProjects})
	if s := rep.AnswerSizes; s == nil || s.Inside != 2 || len(s.MetLimits) != 0 || strings.Contains(markdown, "does not answer") {
		t.Errorf("at half of production's size the report's answer sizes are %+v, want both routes inside:\n%s", s, markdown)
	}
	for _, m := range unnamed {
		if strings.Contains(m.Reason, anotherAnswerSize) {
			t.Errorf("at half of production's size %s says %q", m.ID, m.Reason)
		}
	}
	for _, id := range []string{"family.issue-read.read.p95", "family.issue-read.read.p99", "family.issue-read.read.5xx_rate"} {
		m, control := measureByID(t, named, id), measureByID(t, unnamed, id)
		if m.State != control.State || m.Reason != joinReasons(anotherAnswerSize+shortIssueReadNamed, control.Reason) {
			t.Errorf("%s is %s and says %q, want %s, as with an answer of production's size, and %q named first", id, m.State, m.Reason, control.State, shortIssueReadNamed)
		}
	}
}

// A step whose summary holds no answer size says so: it is not a step with no small answer.
func TestAStepWithNoAnswerSizeSaysSo(t *testing.T) {
	t.Parallel()
	_, rep, markdown := stepOfAnswerSizes(t, nil)
	if rep.AnswerSizes != nil || !strings.Contains(markdown, "The run recorded no answer's size") || strings.Contains(markdown, "routes compared") {
		t.Errorf("the report's answer sizes are %#v, want none and a line that says the run recorded none:\n%s", rep.AnswerSizes, markdown)
	}
}

// The judge's own output names each route of another answer size, whatever the exit status its limits give.
func TestTheJudgeLogsEachRouteOfAnotherAnswerSize(t *testing.T) {
	t.Parallel()
	in := judgeInput{AnswerSizes: []routeAnswerSize{shortIssueRead, evenProjects}}
	var out bytes.Buffer
	logAnswerSizes(newLogger("judge", &out), in.answerSizesReport(nil))
	got := out.String()
	if strings.Count(got, "\n") != 2 || !strings.Contains(got, "ANSWERS OF ANOTHER SIZE "+shortIssueReadNamed+"\n") || !strings.Contains(got, "answer sizes: 1 of the 2 routes compared, with 4.9% of the run's requests, ") {
		t.Errorf("the judge logs %q, want one line of the route and one with the sum", got)
	}
}
