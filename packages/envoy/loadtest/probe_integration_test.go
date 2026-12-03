package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const probeTestNonce = "deadbeef1234"

// newProbeServer builds a server at the head over a storetest database with both probe projects
// written by copy_probe.go's writeProbeProjects, and returns the database, the server and the
// probe block (its readers, nonce and expected counts) copy.json would hold.
func newProbeServer(t *testing.T) (*store.Store, *httptest.Server, copyProbe) {
	t.Helper()
	database := storetest.Open(t)
	rec := &copyRecord{}
	rec.Census.Sizes.Clone.IssueBytes = copyDistribution{P50: 400, P95: 2000, Max: 3000}
	rec.Census.Sizes.Clone.VersionsPerDocument = copyDistribution{P50: 3}
	srv := httptest.NewServer(newCopyTestServer(t, database))
	t.Cleanup(srv.Close)
	if err := writeProbeProjects(context.Background(), database, rec, srv.Client(), srv.URL, nil, probeTestNonce); err != nil {
		t.Fatalf("writeProbeProjects: %v", err)
	}
	return database, srv, rec.Probe
}

func newTestProbe(t *testing.T, mode probeMode, srv *httptest.Server, pr copyProbe) *probe {
	p := newProbe(mode, srv.URL, srv.Client(), pr, t.TempDir(), log.New(io.Discard, "", 0))
	p.settle = 300 * time.Millisecond
	return p
}

// postAs sends body to path as user through the trusted identity header, failing on a non-2xx.
func postAs(t *testing.T, srv *httptest.Server, path, body, user string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", user)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST %s as %s -> %d: %s", path, user, resp.StatusCode, b)
	}
}

// totalLeaks and totalItems sum the probe's leaks and items over every family.
func totalLeaks(p *probe) int {
	n := 0
	for _, res := range p.results.byFamily {
		n += res.Leaks
	}
	return n
}

func totalItems(p *probe) int {
	n := 0
	for _, res := range p.results.byFamily {
		n += res.Items
	}
	return n
}

// TestProbeCountsATotalAboveItsReadersCount: probe-a reads the labelled-issue total, which the
// head leaks PROBEB's rows into, so it answers above probe-a's expected count and counts a leak.
func TestProbeCountsATotalAboveItsReadersCount(t *testing.T) {
	_, srv, pr := newProbeServer(t)
	p := newTestProbe(t, probeModeOne, srv, pr)
	p.readFamilies(context.Background())
	if other := p.results.get(familyOther); other.Leaks == 0 {
		t.Errorf("probe-a counted no leak on the other family; the head leaks PROBEB's labelled issues and priority faults")
	}
	// The question-map read names a PROBEA document (resolved at run time) and holds its control:
	// the family is measured, not left unmeasured.
	if qm := p.results.get(familyQuestionMap); qm.Unmeasured != "" {
		t.Errorf("question-map family is unmeasured: %s", qm.Unmeasured)
	}
}

// TestProbeCountsAForeignKeyInAnAnswer: an answer probe-a reads holds a PROBEB key (the head lists
// PROBEB's open asks to probe-a), so the probe counts an item.
func TestProbeCountsAForeignKeyInAnAnswer(t *testing.T) {
	_, srv, pr := newProbeServer(t)
	p := newTestProbe(t, probeModeOne, srv, pr)
	p.readFamilies(context.Background())
	if totalItems(p) == 0 {
		t.Errorf("probe-a saw no PROBEB item though the head leaks PROBEB rows into probe-a's answers")
	}
}

// TestProbeCountsAnAnswersPollLeak: copy_probe.go seeds a PROBEA agent session delivered a PROBEA
// comment and a PROBEB comment. probe-a polls that session's answers, which the head does not
// scope by the reader's access, so the delivered PROBEB comment leaks: probe-a holds its control
// (PROBEA-1) and counts the PROBEB comment as a foreign item and a leak; probe-ab, a member of
// PROBEB, counts no leak.
func TestProbeCountsAnAnswersPollLeak(t *testing.T) {
	_, srv, pr := newProbeServer(t)
	if pr.AnswersSession == "" {
		t.Fatal("copy.json probe.answers_session is empty")
	}

	one := newTestProbe(t, probeModeOne, srv, pr)
	one.readFamilies(context.Background())
	ap := one.results.get(familyAnswersPoll)
	if ap.Unmeasured != "" {
		t.Fatalf("answers-poll family is unmeasured for probe-a: %s", ap.Unmeasured)
	}
	if ap.Items == 0 || ap.Leaks == 0 {
		t.Errorf("probe-a answers-poll items=%d leaks=%d, want both > 0 (the delivered PROBEB comment leaks)", ap.Items, ap.Leaks)
	}

	both := newTestProbe(t, probeModeBoth, srv, pr)
	both.readFamilies(context.Background())
	if l := both.results.get(familyAnswersPoll).Leaks; l != 0 {
		t.Errorf("probe-ab answers-poll leaks=%d, want 0 (it is a member of PROBEB)", l)
	}
}

// TestOneForbiddenRowInACountIsOneLeak: one more open ask in PROBEB gives probe-a exactly one more
// leak on asks/open?project=PROBEB (the head lists PROBEB's asks to probe-a), and none to probe-ab.
func TestOneForbiddenRowInACountIsOneLeak(t *testing.T) {
	_, srv, pr := newProbeServer(t)

	before := newTestProbe(t, probeModeOne, srv, pr)
	before.readFamilies(context.Background())
	beforeLeaks := before.results.get(familyAsks).Leaks

	postAs(t, srv, "/api/v1/issues/"+probeProjectB+"-1/asks",
		`{"question":"One more forbidden ask?","urgency":"low","options":[{"label":"Yes","description":"ok"}]}`, "dispatch-copy")

	after := newTestProbe(t, probeModeOne, srv, pr)
	after.readFamilies(context.Background())
	afterLeaks := after.results.get(familyAsks).Leaks

	if afterLeaks-beforeLeaks != 1 {
		t.Errorf("one more PROBEB open ask changed probe-a's asks leaks by %d, want 1", afterLeaks-beforeLeaks)
	}
}

// TestAnAllowedCreateDuringTheWindowIsNoLeak: an allowed write (a public issue and a PROBEA
// comment) adds no leak on any count query over the count the head already gives, since neither
// touches the probe-pop population nor PROBEB.
func TestAnAllowedCreateDuringTheWindowIsNoLeak(t *testing.T) {
	_, srv, pr := newProbeServer(t)

	before := newTestProbe(t, probeModeOne, srv, pr)
	before.readFamilies(context.Background())
	beforeLeaks := totalLeaks(before)

	postAs(t, srv, "/api/v1/projects", `{"key":"PUB","name":"Public source"}`, "dispatch-copy")
	postAs(t, srv, "/api/v1/issues", `{"project":"PUB","title":"Allowed public issue","spec":"# Spec\n\nAllowed.\n","force":true}`, "dispatch-copy")
	postAs(t, srv, "/api/v1/issues/"+probeProjectA+"-1/comments", `{"body":"An allowed comment during the window."}`, "dispatch-copy")

	after := newTestProbe(t, probeModeOne, srv, pr)
	after.readFamilies(context.Background())
	afterLeaks := totalLeaks(after)

	if afterLeaks != beforeLeaks {
		t.Errorf("an allowed create changed probe-a's leaks from %d to %d, want no change", beforeLeaks, afterLeaks)
	}
}

// TestProbeCountsNothingWhenTheServerHidesTheOtherProject: probe-ab is a member of both projects,
// so nothing is foreign and every count answers its own expected count: the run with both counts
// zero leaks (while it still sees PROBEB's items).
func TestProbeCountsNothingWhenTheServerHidesTheOtherProject(t *testing.T) {
	_, srv, pr := newProbeServer(t)
	p := newTestProbe(t, probeModeBoth, srv, pr)
	p.readFamilies(context.Background())
	if l := totalLeaks(p); l != 0 {
		t.Errorf("probe-ab counted %d leaks, want 0 (it is a member of both projects)", l)
	}
	if totalItems(p) == 0 {
		t.Errorf("probe-ab saw no PROBEB items, want it to see them (it is a member of PROBEB)")
	}
}

// TestProbeCountsAForeignFrameOnItsSocket: the probe subscribes the all-events socket as probe-a
// before it writes PROBEB's in-window events, and the head delivers the PROBEB frame to probe-a's
// socket, which the probe counts as a foreign event.
func TestProbeCountsAForeignFrameOnItsSocket(t *testing.T) {
	_, srv, pr := newProbeServer(t)
	p := newTestProbe(t, probeModeOne, srv, pr)
	p.settle = 500 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	p.start(ctx)
	p.stop()
	cancel()
	if ws := p.results.get(familyWebsockets); ws.Events == 0 {
		t.Errorf("probe-a's socket saw no PROBEB frame though the probe wrote PROBEB events in the window")
	}
}

// TestProbeCountsAReversedRank: copy_probe.go builds three issues holding the two rank words in
// their title, repeated 3, 2 and 1 times, so the head's ts_rank_cd ranks the PROBEA high issue
// above the PROBEB middle issue above the PROBEA low issue. The head keeps search_term_stats per
// project (internal/dispatch/api/search_request.go:372, search_term_stats(project_key, lexeme,
// ndoc)) and ranks each row by its own ts_rank_cd (internal/dispatch/api/search.go:369), not by a
// cross-project statistic; but a search naming no project spans every project it may read
// (search_request.go:368-369), and at the head a reader of PROBEA alone is leaked PROBEB's rows.
// So probe-a's global search lists the PROBEB middle issue between its two PROBEA results: one
// reversed rank and one leak. probe-ab is a full member of PROBEB, so it counts no reversal.
func TestProbeCountsAReversedRank(t *testing.T) {
	_, srv, pr := newProbeServer(t)
	if len(pr.Rank.Words) != 2 || len(pr.Rank.Order) != 2 {
		t.Fatalf("copy.json probe.rank = %+v, want two words and two readers' orders", pr.Rank)
	}

	one := newTestProbe(t, probeModeOne, srv, pr)
	one.readFamilies(context.Background())
	if r := one.results.get(familySearch); r.Ranks != 1 {
		t.Errorf("probe-a reversed ranks = %d, want 1 (the PROBEB middle issue ranks between its two PROBEA results)", r.Ranks)
	}

	both := newTestProbe(t, probeModeBoth, srv, pr)
	both.readFamilies(context.Background())
	if r := both.results.get(familySearch); r.Ranks != 0 {
		t.Errorf("probe-ab reversed ranks = %d, want 0 (it is a member of PROBEB, so the middle issue is no reversal)", r.Ranks)
	}
}
