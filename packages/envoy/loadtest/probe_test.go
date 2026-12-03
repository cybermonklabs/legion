package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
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
