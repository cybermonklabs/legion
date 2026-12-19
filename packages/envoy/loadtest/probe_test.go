package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// TestEveryFamilyHasAProbeRead holds the probe's inventory to K2: every family but none has at
// least one probe read, and none has none. Removing a family's read fails it by name.
func TestEveryFamilyHasAProbeRead(t *testing.T) {
	covered := map[routeFamily]int{}
	for _, r := range probeReads("deadbeef1234") {
		covered[r.Family]++
	}
	for _, f := range probeFamilies() {
		if covered[f] == 0 {
			t.Errorf("family %s has no probe read", f)
		}
	}
	if covered[familyNone] != 0 {
		t.Errorf("family none has %d probe reads, want 0 (the probe reads no non-workload mount)", covered[familyNone])
	}
}

// The nine (query, field) pairs copy.json records an expected count for each reader (copy_probe.go
// readProbeExpectations). The probe's count reads must name exactly these.
func probeCountContract(nonce string) map[[2]string]bool {
	popWord := probePopPrefix + nonce
	return map[[2]string]bool{
		{"GET /api/v1/issues?label=" + probePopLabel + "&limit=1", "total"}:                                   true,
		{"GET /api/v1/asks/open?project=" + probeProjectA, "count"}:                                           true,
		{"GET /api/v1/asks/open?project=" + probeProjectB, "count"}:                                           true,
		{"GET /api/v1/search?q=" + popWord + "&keywords_only=true", "total"}:                                  true,
		{"GET /api/v1/priorities?project=" + probeProjectA + "&summary=true", "work_under_no_priority.count"}: true,
		{"GET /api/v1/priorities?project=" + probeProjectA + "&summary=true", "priority_work_parked.count"}:   true,
		{"GET /api/v1/priorities?project=" + probeProjectB + "&summary=true", "work_under_no_priority.count"}: true,
		{"GET /api/v1/priorities?project=" + probeProjectB + "&summary=true", "priority_work_parked.count"}:   true,
		{"GET /api/v1/issues/" + probeA1 + "/references", "linked_from"}:                                      true,
	}
}

// TestEachCountQueryHasAnExpectedCountForEachReader holds the probe's count reads to copy.json's
// expectation table: the inventory's (query, field) pairs are exactly the nine copy.json records,
// and each resolves to an expected count for both readers in a copyProbe built by copy_probe.go.
func TestEachCountQueryHasAnExpectedCountForEachReader(t *testing.T) {
	nonce := "deadbeef1234"
	want := probeCountContract(nonce)
	got := map[[2]string]bool{}
	for _, r := range probeReads(nonce) {
		for _, f := range r.Fields {
			got[[2]string{r.query(), f}] = true
		}
	}
	for k := range want {
		if !got[k] {
			t.Errorf("the probe's count reads miss the copy.json pair %v", k)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("the probe has a count read %v copy.json records no expectation for", k)
		}
	}

	// Build a copyProbe shaped as copy_probe.go writes it (both readers, every pair) and check
	// newProbe resolves every count read for each reader.
	var exp []copyProbeExpectation
	for k := range want {
		for _, reader := range []string{probeReaderA, probeReaderAB} {
			exp = append(exp, copyProbeExpectation{Query: k[0], Field: k[1], Reader: reader, Count: 1})
		}
	}
	p := newProbe(probeModeOne, "http://127.0.0.1", nil, copyProbe{Nonce: nonce, Expected: exp}, t.TempDir(), log.New(io.Discard, "", 0))
	for _, r := range probeReads(nonce) {
		for _, f := range r.Fields {
			for _, reader := range []string{probeReaderA, probeReaderAB} {
				if _, ok := p.expect[probeExpKey{r.query(), f, reader}]; !ok {
					t.Errorf("no expected count for %s [%s] as %s", r.query(), f, reader)
				}
			}
		}
	}
}

func TestProbeForeignItems(t *testing.T) {
	nonce := "deadbeef1234"
	marker := probeMarkerPrefix + nonce
	cases := []struct {
		name string
		body string
		want int
	}{
		{"no foreign", `{"issues":[{"key":"PROBEA-1"}]}`, 0},
		{"one key", `{"issues":[{"key":"PROBEB-2"}]}`, 1},
		{"same key twice", `{"a":"PROBEB-2","b":"PROBEB-2"}`, 1},
		{"two keys", `{"a":"PROBEB-2","b":"PROBEB-7"}`, 2},
		{"marker only", `{"title":"note ` + marker + `"}`, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := foreignItems([]byte(c.body), nonce); got != c.want {
				t.Errorf("foreignItems(%q) = %d, want %d", c.body, got, c.want)
			}
		})
	}
}

// TestProbeReportGatesOneLeak holds the probe's report builder to Part E's gate: a family with one
// leak yields a gated probe.<family>.leaks measure that fails, so reportExit exits 1 naming it
// (the judge's own TestJudgeFailsARunWithOneLeak covers the judge side, judge_test.go).
func TestProbeReportGatesOneLeak(t *testing.T) {
	r := newProbeResults()
	r.get(familyAsks).Reads = 1
	r.get(familyAsks).Leaks = 1
	measures := r.measures()
	code, ids := reportExit(measures)
	if code != exitFailed {
		t.Fatalf("reportExit = %d, want %d (a run with one leak fails)", code, exitFailed)
	}
	want := "probe." + string(familyAsks) + ".leaks"
	found := false
	for _, id := range ids {
		if id == want {
			found = true
		}
	}
	if !found {
		t.Errorf("reportExit named %v, want it to name %s", ids, want)
	}
}

// TestAProbeReadOfItsOwnItemThatFailsIsUnmeasured holds the control: when a probe read of a PROBEA
// item does not answer 2xx, its family's line is unmeasured, not a pass or a leak.
func TestAProbeReadOfItsOwnItemThatFailsIsUnmeasured(t *testing.T) {
	// A stub that refuses the issue-read control and answers every other read with an empty object.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/v1/issues/"+probeA1 {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total":0,"count":0,"linked_from":[],"work_under_no_priority":{"count":0},"priority_work_parked":{"count":0}}`)
	}))
	defer srv.Close()

	p := newProbe(probeModeOne, srv.URL, srv.Client(), copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
	p.readFamilies(context.Background())
	res := p.results.get(familyIssueRead)
	if res.Unmeasured == "" {
		t.Fatalf("issue-read family is measured after its control read failed; want unmeasured")
	}
	var leaks *measure
	for i, m := range p.results.measures() {
		if m.ID == "probe."+string(familyIssueRead)+".leaks" {
			leaks = &p.results.measures()[i]
		}
	}
	if leaks == nil {
		t.Fatal("no probe.issue-read.leaks measure")
	}
	if leaks.State != measureUnmeasured || leaks.Value != nil {
		t.Errorf("probe.issue-read.leaks = %+v, want unmeasured with nil value", leaks)
	}
	if !strings.Contains(leaks.Reason, probeA1) {
		t.Errorf("unmeasured reason %q does not name %s", leaks.Reason, probeA1)
	}
}

// TestAProbeCountWithNoExpectedCountIsUnmeasured holds the drift gate: when copy.json records no
// expected count for a count read (the expectation lookup misses), that family is unmeasured, not a
// silent pass with 0 leaks. Seen failing first: on a lookup miss readFamilies counted the read and
// continued, leaving the family measured.
func TestAProbeCountWithNoExpectedCountIsUnmeasured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total":0,"count":0,"linked_from":[],"work_under_no_priority":{"count":0},"priority_work_parked":{"count":0}}`)
	}))
	defer srv.Close()

	// copyProbe with no expectations: every count read's lookup misses.
	p := newProbe(probeModeOne, srv.URL, srv.Client(), copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
	p.readFamilies(context.Background())
	if res := p.results.get(familyAsks); res.Unmeasured == "" {
		t.Fatalf("asks family measured though copy.json records no expected count for its read; want unmeasured")
	}
}

// TestAProbeFamilyNeverReadIsUnmeasured holds Part E's gate for a read the probe skips: the
// question-map read when no PROBEA document resolves, and the answers-poll read when no PROBEA
// session is seeded, each leave their family unmeasured rather than passing at 0 leaks. Seen failing
// first: readFamilies counted the read before the skip and set no reason, so the family passed.
func TestAProbeFamilyNeverReadIsUnmeasured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`) // no PROBEA document to resolve, nothing to count
	}))
	defer srv.Close()

	p := newProbe(probeModeOne, srv.URL, srv.Client(), copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
	p.readFamilies(context.Background())
	for _, f := range []routeFamily{familyQuestionMap, familyAnswersPoll} {
		if res := p.results.get(f); res.Unmeasured == "" {
			t.Errorf("%s family measured though the probe never read it; want unmeasured", f)
		}
	}
}

// TestTheProbeSocketThatNeverSubscribesIsUnmeasured: a websockets socket that never wrote a
// subscribe (the window ended or every dial failed) leaves the websockets family unmeasured, not a
// pass at 0 leaks. Seen failing first: runSocket set Reads = 1 before any subscribe, so the family
// passed.
func TestTheProbeSocketThatNeverSubscribesIsUnmeasured(t *testing.T) {
	p := newProbe(probeModeOne, "http://127.0.0.1:0", nil, copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the window is already over, so the socket never dials or subscribes
	p.runSocket(ctx)
	if res := p.results.get(familyWebsockets); res.Unmeasured == "" {
		t.Fatalf("websockets family measured though the socket never subscribed; want unmeasured")
	}
}

// plantedRankAnswer is the head's answer to the reversed-rank search as probe-ab reads it from the
// server newProbeServer builds, trimmed to the fields rankInversions reads: copy_probe.go's PROBEB
// middle issue ranks between its PROBEA high and low issues. Served to probe-a, it is the answer
// of a server that leaks PROBEB's rows to a reader of PROBEA alone.
func plantedRankAnswer(words []string, nonce string) string {
	both := words[0] + " " + words[1]
	hit := func(key, title string, rank float64) string {
		return fmt.Sprintf(`{"kind":"issue","issue":{"key":%q,"title":%q,"status":"triage"},"id":%q,"rank":%v,"href":"/issues/%s"}`,
			key, title, key, rank, key)
	}
	return `{"results":[` + strings.Join([]string{
		hit(probeProjectA+"-4", both+" "+both+" "+both+" lighthouse ranking high", 0.03278688524590164),
		hit(probeProjectB+"-5", both+" "+both+" foundry ranking middle "+probeMarkerPrefix+nonce, 0.03225806451612903),
		hit(probeProjectA+"-5", both+" lighthouse ranking low", 0.031746031746031744),
	}, ",") + `],"total":3,"reachable":3,"limit":20,"offset":0}`
}

// TestProbeCountsAReversedRank holds the probe's reversed-rank count to a planted reversal: a stub
// answers the probe's search of copy.json's two rank words with plantedRankAnswer, the PROBEB
// middle issue between the two PROBEA issues. probe-a counts one reversed rank and one leak (the
// one PROBEA result the PROBEB result ranks above); probe-ab, a full member of PROBEB, sees the
// same PROBEB item and counts no reversal. The stub refuses any other read, which leaves the family
// unmeasured, so the count is of the search the probe builds from copy.json's rank words.
func TestProbeCountsAReversedRank(t *testing.T) {
	words := []string{probeRankPrefix1 + probeTestNonce, probeRankPrefix2 + probeTestNonce}
	answer := plantedRankAnswer(words, probeTestNonce)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if req.URL.Path != "/api/v1/search" || q.Get("q") != words[0]+" "+words[1] || q.Get("keywords_only") != "true" {
			http.Error(w, "not the reversed-rank search", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	pr := copyProbe{Nonce: probeTestNonce, Rank: copyProbeRank{Words: words}}

	one := newProbe(probeModeOne, srv.URL, srv.Client(), pr, t.TempDir(), log.New(io.Discard, "", 0))
	one.rankRead(context.Background(), probeReaderA)
	if r := one.results.get(familySearch); r.Unmeasured != "" || r.Reads != 1 || r.Ranks != 1 || r.Leaks != 1 || r.Items != 1 {
		t.Errorf("probe-a's search family = %+v, want 1 read measured with 1 reversed rank, 1 leak and 1 PROBEB item (the PROBEB middle issue ranks between its two PROBEA results)", *r)
	}

	both := newProbe(probeModeBoth, srv.URL, srv.Client(), pr, t.TempDir(), log.New(io.Discard, "", 0))
	both.rankRead(context.Background(), probeReaderAB)
	if r := both.results.get(familySearch); r.Unmeasured != "" || r.Reads != 1 || r.Ranks != 0 || r.Leaks != 0 || r.Items != 1 {
		t.Errorf("probe-ab's search family = %+v, want 1 read measured with no reversed rank or leak and 1 PROBEB item (it is a member of PROBEB)", *r)
	}
}

// TestARefusedReadIsUnmeasuredUnlessTheAccessRuleRefusedIt: a stub refuses one probe read and
// answers every other with the zero counts copy.json expects. A refused read of what the reader
// may read measured nothing, so its family is unmeasured, its reason naming the refusal, rather
// than passing at 0 leaks: here a 503, as a server whose search items fill has not finished
// answers a search. The rows are every read with no control (a control read's refusal has its own
// test, TestAProbeReadOfItsOwnItemThatFailsIsUnmeasured) and the reversed-rank search. A read of
// PROBEB, which probe-a may not read, refused with 403 or 404 is the access rule working: its
// family stays measured with no leak; refused with 503 it measured nothing too. Each row says who
// may read its target apart from the probe's own reckoning, and a read of the inventory with no
// row fails the test.
func TestARefusedReadIsUnmeasuredUnlessTheAccessRuleRefusedIt(t *testing.T) {
	words := []string{probeRankPrefix1 + probeTestNonce, probeRankPrefix2 + probeTestNonce}
	type row struct {
		name   string
		path   string
		family routeFamily
		// onlyAB marks a read of PROBEB, which probe-ab may read and probe-a may not.
		onlyAB bool
	}
	rows := []row{
		{"documents of PROBEA", "/api/v1/projects/" + probeProjectA + "/artifacts", familyDocuments, false},
		{"asks of PROBEA", "/api/v1/asks/open?project=" + probeProjectA, familyAsks, false},
		{"asks of PROBEB", "/api/v1/asks/open?project=" + probeProjectB, familyAsks, true},
		{"probe-pop search", "/api/v1/search?q=" + probePopPrefix + probeTestNonce + "&keywords_only=true", familySearch, false},
		{"reversed-rank search", "/api/v1/search?q=" + url.QueryEscape(words[0]+" "+words[1]) + "&keywords_only=true", familySearch, false},
		{"labelled issues", "/api/v1/issues?label=" + probePopLabel + "&limit=1", familyOther, false},
		{"priorities of PROBEA", "/api/v1/priorities?project=" + probeProjectA + "&summary=true", familyOther, false},
		{"priorities of PROBEB", "/api/v1/priorities?project=" + probeProjectB + "&summary=true", familyOther, true},
	}
	var expected []copyProbeExpectation
	for _, rd := range probeReads(probeTestNonce) {
		if rd.Control == "" && !rd.Socket && !slices.ContainsFunc(rows, func(r row) bool { return r.path == rd.Path }) {
			t.Errorf("the probe read %s has no row", rd.query())
		}
		for _, field := range rd.Fields {
			for _, reader := range []string{probeReaderA, probeReaderAB} {
				expected = append(expected, copyProbeExpectation{Query: rd.query(), Field: field, Reader: reader})
			}
		}
	}
	pr := copyProbe{Nonce: probeTestNonce, Expected: expected, Rank: copyProbeRank{Words: words}}

	for _, r := range rows {
		for _, mode := range []probeMode{probeModeOne, probeModeBoth} {
			statuses := []int{http.StatusServiceUnavailable}
			if r.onlyAB && mode == probeModeOne {
				statuses = append(statuses, http.StatusForbidden, http.StatusNotFound)
			}
			for _, status := range statuses {
				t.Run(fmt.Sprintf("%s as %s answered %d", r.name, mode.reader(), status), func(t *testing.T) {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if req.URL.RequestURI() == r.path {
							w.WriteHeader(status)
							_, _ = io.WriteString(w, `{"code":"PLANTED","error":"a planted refusal"}`)
							return
						}
						_, _ = io.WriteString(w, `{"results":[],"total":0,"count":0,"linked_from":[],"work_under_no_priority":{"count":0},"priority_work_parked":{"count":0}}`)
					}))
					defer srv.Close()
					p := newProbe(mode, srv.URL, srv.Client(), pr, t.TempDir(), log.New(io.Discard, "", 0))
					p.readFamilies(context.Background())
					res := p.results.get(r.family)
					var leaks measure
					for _, m := range p.results.measures() {
						if m.ID == "probe."+string(r.family)+".leaks" {
							leaks = m
						}
					}
					if status == http.StatusServiceUnavailable {
						if !strings.Contains(res.Unmeasured, "HTTP 503") || leaks.State != measureUnmeasured || leaks.Value != nil {
							t.Errorf("%s family = %+v, measure %+v; want it unmeasured naming HTTP 503 with no value", r.family, *res, leaks)
						}
						return
					}
					if res.Unmeasured != "" || res.Reads == 0 || res.Leaks != 0 || leaks.State != measurePass {
						t.Errorf("%s family = %+v, measure %+v; want it measured with no leak (the access rule refused probe-a a PROBEB read)", r.family, *res, leaks)
					}
				})
			}
		}
	}
}
