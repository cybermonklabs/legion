package replay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// replayed runs rec on a fresh database and fails the test on any error of the run.
func replayed(t *testing.T, rec *Record) *Result {
	t.Helper()
	return replayedWith(t, rec, Options{})
}

// replayedWith is replayed with opt.
func replayedWith(t *testing.T, rec *Record, opt Options) *Result {
	t.Helper()
	res, err := Run(t.Context(), storetest.Open(t), rec, opt)
	if err != nil {
		t.Fatalf("replay the record: %v", err)
	}
	return res
}

// postLines is each post as the determinism rule compares them: its time, head, conclusion,
// title and summary.
func postLines(res *Result) []string {
	lines := make([]string, len(res.Posts))
	for i, p := range res.Posts {
		lines[i] = fmt.Sprintf("%s %s %s %q %q", stamp(p.At), p.Head, p.Conclusion, p.Title, p.Summary)
	}
	return lines
}

// Two runs of one record, each on a database of its own, post the same check runs at the same
// replay times, and the record exercises the window: a pull request is held, one is free and one
// is queued.
func TestReplayPostsTheSameVerdictsTwice(t *testing.T) {
	requireDatabaseInCI(t)
	rec := fixture(t)
	first, second := replayed(t, rec), replayed(t, rec)
	a, b := postLines(first), postLines(second)
	if !slices.Equal(a, b) {
		t.Fatalf("two runs of one record posted differently:\nfirst:\n%s\nsecond:\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
	kinds := map[mergewindow.VerdictKind]bool{}
	for _, post := range first.Posts {
		if post.Verdict == nil {
			t.Fatalf("the %s at %s at %s carries no verdict", post.Method, post.Head, stamp(post.At))
		}
		for _, v := range post.Verdict.PullRequests {
			kinds[v.Kind] = true
		}
	}
	for kind, name := range map[mergewindow.VerdictKind]string{mergewindow.Held: "held", mergewindow.Free: "free", mergewindow.Queued: "queued"} {
		if !kinds[kind] {
			t.Errorf("no post holds a %s verdict:\n%s", name, strings.Join(a, "\n"))
		}
	}
	if first.Unanswered != 0 {
		t.Errorf("the record answered every question but %d", first.Unanswered)
	}
}

// loopbackGuard is http.DefaultTransport for a test: it passes a request to a loopback address
// on to base, keeping its host, and refuses, without sending it, and keeps a request to any other
// host. dials keeps every address base dialled.
type loopbackGuard struct {
	base http.RoundTripper

	mu              sync.Mutex
	passed, refused []string
	dials           []string
}

func (g *loopbackGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	ip := net.ParseIP(r.URL.Hostname())
	g.mu.Lock()
	if ip == nil || !ip.IsLoopback() {
		g.refused = append(g.refused, r.URL.Host)
		g.mu.Unlock()
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, errors.New("the test sends no request off the machine: " + r.URL.Host)
	}
	g.passed = append(g.passed, r.URL.Host)
	g.mu.Unlock()
	return g.base.RoundTrip(r)
}

// read is what the guard has kept so far.
func (g *loopbackGuard) read() (passed, refused, dials []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.passed), slices.Clone(g.refused), slices.Clone(g.dials)
}

// A run sends no request to GitHub, nor to any host but its fake GitHub and its fake worker,
// which serve the reconcile's reads, the evaluator's token mints and check runs, and the conflict
// questions. The guard that shows it refuses a request to api.github.com without dialling.
func TestReplaySendsNoRequestToGitHub(t *testing.T) {
	requireDatabaseInCI(t)
	rec := fixture(t)
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	guard := &loopbackGuard{base: transport}
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		guard.mu.Lock()
		guard.dials = append(guard.dials, address)
		guard.mu.Unlock()
		return dial(ctx, network, address)
	}
	http.DefaultTransport = guard
	t.Cleanup(func() { http.DefaultTransport = original })

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.github.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := http.DefaultTransport.RoundTrip(request); err == nil {
		_ = response.Body.Close()
		t.Fatal("the guard sent a request to api.github.com")
	}
	if _, refused, dials := guard.read(); !slices.Equal(refused, []string{"api.github.com"}) || len(dials) != 0 {
		t.Fatalf("the guard's own check: refused %v and dialled %v, want api.github.com refused and nothing dialled", refused, dials)
	}

	res := replayed(t, rec)
	passed, refused, dials := guard.read()
	if !slices.Equal(refused, []string{"api.github.com"}) {
		t.Errorf("the run sent requests off the machine: %v", refused[1:])
	}
	if len(res.Foreign) > 0 {
		t.Errorf("the run's clients asked for hosts other than the fakes: %+v", res.Foreign)
	}
	fakes := map[string]bool{}
	for _, r := range slices.Concat(res.GitHub, res.Worker) {
		fakes[r.Host] = true
	}
	for _, host := range slices.Concat(passed, dials) {
		if !fakes[host] {
			t.Errorf("the run reached %s, which is neither the fake GitHub nor the fake worker (%v)", host, fakes)
		}
	}
	if len(res.Unexpected) > 0 {
		t.Errorf("the fake GitHub was asked what it does not know: %+v", res.Unexpected)
	}

	served := func(requests []Request, method, path, query string) bool {
		return slices.ContainsFunc(requests, func(r Request) bool {
			return r.Method == method && strings.HasSuffix(r.Path, path) && r.Query == query
		})
	}
	for _, want := range []struct{ what, method, path, query string }{
		{"the reconcile's read of the merge queue", http.MethodPost, "/graphql", queryQueue},
		{"the reconcile's search of approved pull requests", http.MethodPost, "/graphql", querySearch},
		{"the reconcile's direct read of pull requests", http.MethodPost, "/graphql", queryDirect},
		{"the reconcile's read of the branch rules", http.MethodGet, "/rules/branches/main", ""},
		{"the App's installation lookup", http.MethodGet, "/repos/" + rec.Repo + "/installation", ""},
		{"the evaluator's mint of a check-writing token", http.MethodPost, "/access_tokens", ""},
		{"the evaluator's check runs", http.MethodPost, "/repos/" + rec.Repo + "/check-runs", ""},
	} {
		if !served(res.GitHub, want.method, want.path, want.query) {
			t.Errorf("the fake GitHub never served %s (%s %s %s)", want.what, want.method, want.path, want.query)
		}
	}
	if !served(res.Worker, http.MethodPost, "/v1/conflicts", "") {
		t.Errorf("the fake worker never served a conflict question: %+v", res.Worker)
	}
	if res.Unanswered != 0 {
		t.Errorf("the record answered every question but %d", res.Unanswered)
	}
	if len(res.Posts) == 0 {
		t.Error("the run posted no check run")
	}
}

// apply wakes the evaluator only where Dispatch's intake wrote a fact of the window: a COMMENTED
// review (which delivery drops) wakes none, nor a check completion whose head's checks are unread,
// still in progress or already settled with the same runs; a recorded review and a head's first
// settled checks do.
func TestReplayWakesOnlyWhenIntakeWrites(t *testing.T) {
	requireDatabaseInCI(t)
	head := strings.Repeat("b", 40)
	base := strings.Repeat("a", 40)
	opened := at(-time.Hour)
	comment := Review{ID: 1, Author: "carol", State: "COMMENTED", Commit: head, SubmittedAt: at(time.Minute)}
	requestChanges := Review{ID: 2, Author: "bob", State: "CHANGES_REQUESTED", Commit: head, SubmittedAt: at(2 * time.Minute), WriteAccess: true}
	rec := &Record{
		Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main", RequiredChecks: []string{"ci", "lint"},
		Main: []MainAt{{At: at(-2 * time.Hour), SHA: base}},
		Pulls: []Pull{{
			Number: 1, HeadRef: "b1", Opened: opened,
			States:  []StateAt{{At: opened, State: "open"}},
			Heads:   []HeadAt{{At: opened, SHA: head}},
			Bases:   []BaseAt{{At: opened, Ref: "main"}},
			Reviews: []Review{comment, requestChanges},
			Checks: []CheckRun{
				{Head: head, Name: "ci", ID: 10, Status: "completed", Conclusion: "success", StartedAt: at(3 * time.Minute), CompletedAt: atPtr(4 * time.Minute)},
				{Head: head, Name: "lint", ID: 11, Status: "completed", Conclusion: "success", StartedAt: at(3 * time.Minute), CompletedAt: atPtr(6 * time.Minute)},
			},
		}},
		Unread: []Unread{{Fact: "the checks of #1 at " + short(head), Pull: 1, Head: head, Kind: UnreadChecks, From: at(5 * time.Minute), To: at(6 * time.Minute)}},
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("the record: %v", err)
	}
	st := storetest.Open(t)
	rp := &replay{rec: rec, pool: st.Pool, clock: clocktest.New(rec.From), attributed: map[int]*string{}, issues: map[string]bool{}}
	check := func(name string, e event, want bool) {
		t.Helper()
		rp.clock.Set(e.at)
		got, err := rp.apply(t.Context(), e)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want {
			t.Errorf("%s: wakes = %v, want %v", name, got, want)
		}
	}
	check("COMMENTED review", event{at: comment.SubmittedAt, kind: kindReview, number: 1, review: &comment}, false)
	check("CHANGES_REQUESTED review", event{at: requestChanges.SubmittedAt, kind: kindReview, number: 1, review: &requestChanges}, true)
	check("check completes while another is still in progress", event{at: at(4 * time.Minute), kind: kindCheck, number: 1, head: head}, false)
	check("check event while checks are unread", event{at: at(5 * time.Minute), kind: kindCheck, number: 1, head: head}, false)
	check("last check settles the head", event{at: at(6 * time.Minute), kind: kindCheck, number: 1, head: head}, true)
	check("repeat settle of the same checks", event{at: at(7 * time.Minute), kind: kindCheck, number: 1, head: head}, false)
}
