//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type closeStore struct {
	reported, head, beside, later string
	worker                        *conflicts.Client
	fetches                       atomic.Int32
	mu                            sync.Mutex
	paths                         []string
}

func newCloseStore(t *testing.T, repos ...string) *closeStore {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	s := &closeStore{}
	s.reported = o.Commit(t, work, main, "the reported commit", map[string]string{"reported.txt": "reported\n"})
	s.head = o.Commit(t, work, s.reported, "the finalized head", map[string]string{"head.txt": "head\n"})
	s.beside = o.Commit(t, work, main, "a head beside the report", map[string]string{"beside.txt": "beside\n"})
	gitDir := t.TempDir()
	for _, repo := range repos {
		o.Git(t, gitDir, "clone", "--quiet", "--mirror", "--", o.Repository(), filepath.Join(gitDir, filepath.FromSlash(repo)))
	}
	s.later = o.Commit(t, work, s.head, "a head the store has not fetched", map[string]string{"later.txt": "later\n"})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fetches.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(origin.Close)
	server := httptest.NewServer(conflicts.NewHandler(gitDir, origin.URL, 1))
	t.Cleanup(server.Close)
	s.worker = conflicts.NewClient(server.URL, &http.Client{Transport: closeRoundTrip(func(r *http.Request) (*http.Response, error) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		return server.Client().Transport.RoundTrip(r)
	})})
	return s
}

type closeRoundTrip func(*http.Request) (*http.Response, error)

func (f closeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (s *closeStore) workerPaths(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.paths[n:])
}

func (s *closeStore) compare(base, head string) (int, string) {
	if head == s.reported && (base == s.head || base == s.later) {
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

type closeRequests struct{ compares, lookups, mints, total int }

func (c closeRequests) others() int { return c.total - c.compares - c.lookups - c.mints }

func closeRequestsSince(counter *githubtest.Counter, n int) closeRequests {
	var counted closeRequests
	for _, r := range counter.Requests()[n:] {
		counted.total++
		switch {
		case strings.Contains(r.Path, "/compare/"):
			counted.compares++
		case strings.HasSuffix(r.Path, "/installation"):
			counted.lookups++
		case strings.HasSuffix(r.Path, "/access_tokens"):
			counted.mints++
		}
	}
	return counted
}

type closeSide struct {
	rig     *inclusionCloseRig
	counter *githubtest.Counter
}

func newCloseSide(t *testing.T, s *closeStore, worker *conflicts.Client) closeSide {
	t.Helper()
	rig, counter := newCountedInclusionCloseRig(t, worker, s.compare)
	return closeSide{rig: rig, counter: counter}
}

type closed struct {
	response *httptest.ResponseRecorder
	requests closeRequests
	paths    []string
}

func (side closeSide) close(t *testing.T, s *closeStore) closed {
	t.Helper()
	before, asked := len(side.counter.Requests()), len(s.workerPaths(0))
	response := side.rig.requestClose(t)
	return closed{response: response, requests: closeRequestsSince(side.counter, before), paths: s.workerPaths(asked)}
}

// TestAVerifiedCloseReadsInclusionFromTheMergeWindowStore runs each close twice over the same
// GitHub fake: on main's path, with no conflict worker, and on head's, with the merge window's
// store of apitest.CloseRepo. Where the store holds both commits, head answers as GitHub does with
// no compare and no token request; where it lacks one, or holds no store of the repository, head
// sends main's requests. No close of head sends more than main's same close. The worker never
// fetches, and Dispatch asks it nothing but the ancestry of the pair.
func TestAVerifiedCloseReadsInclusionFromTheMergeWindowStore(t *testing.T) {
	t.Parallel()
	s := newCloseStore(t, apitest.CloseRepo)
	main, head := newCloseSide(t, s, nil), newCloseSide(t, s, s.worker)
	var counted int
	for i, tc := range []struct {
		name, repo, head          string
		warm, closes, emptyTokens bool
	}{
		{"the store holds the report and the head", apitest.CloseRepo, s.head, true, true, false},
		{"the store holds a head beside the report", apitest.CloseRepo, s.beside, true, false, false},
		{"the store lacks the head", apitest.CloseRepo, s.later, false, true, false},
		{"the worker holds no store of the repository, and no token is cached for it", apitest.InclusionRepo, s.head, false, true, true},
	} {
		number := inclusionPull + i
		var attempts [2]string
		for j, one := range []closeSide{main, head} {
			attempts[j] = one.rig.setupReport(t, tc.repo, s.reported, tc.head, apitest.MergeCommit, number)
		}
		onMain, onHead := main.close(t, s), head.close(t, s)
		t.Logf("close %q: head %+v, main %+v", tc.name, onHead.requests, onMain.requests)
		counted += onMain.requests.total
		if tc.closes {
			testserver.WantClosed(t, onMain.response, core.CloseOutcomeClosedForTest)
			testserver.WantClosed(t, onHead.response, core.CloseOutcomeClosedForTest)
		} else {
			for _, response := range []*httptest.ResponseRecorder{onMain.response, onHead.response} {
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask,
					"not part of the history of finalized pull request head "+tc.head)
			}
		}
		main.rig.requireDelivered(t, attempts[0], tc.closes)
		head.rig.requireDelivered(t, attempts[1], tc.closes)
		if onMain.requests.compares != 1 {
			t.Errorf("%s: main sent %+v, want its one compare", tc.name, onMain.requests)
		}
		if tc.emptyTokens && onMain.requests.lookups+onMain.requests.mints == 0 {
			t.Errorf("%s: main sent %+v with no token request, so the close cannot show a token acquired as main acquires it", tc.name, onMain.requests)
		}
		want := onMain.requests
		if tc.warm {
			want = closeRequests{total: onMain.requests.others()}
		}
		if onHead.requests != want {
			t.Errorf("%s: head sent %+v and main %+v, want head's %+v", tc.name, onHead.requests, onMain.requests, want)
		}
		if onHead.requests.compares > onMain.requests.compares || onHead.requests.total > onMain.requests.total {
			t.Errorf("%s: head sent %+v, over main's same close %+v", tc.name, onHead.requests, onMain.requests)
		}
		if !slices.Equal(onHead.paths, []string{"/v1/ancestry"}) {
			t.Errorf("%s: head asked the worker %v, want one ancestry request", tc.name, onHead.paths)
		}
	}
	if counted == 0 {
		t.Error("main's closes sent no request the GitHub fake counted, so the bound shows nothing")
	}
	if got := s.fetches.Load(); got != 0 {
		t.Errorf("the worker fetched %d times, want none: a missing commit waits for the merge window's own fetch", got)
	}
}

// TestAVerifiedCloseAnswersAWarmPairWithNoTokenWhereNoneIsCached closes a pull request of a
// repository whose installation token no close has acquired yet. Main acquires it and sends the
// compare; head, whose worker's store holds both commits, sends neither.
func TestAVerifiedCloseAnswersAWarmPairWithNoTokenWhereNoneIsCached(t *testing.T) {
	t.Parallel()
	s := newCloseStore(t, apitest.InclusionRepo)
	main, head := newCloseSide(t, s, nil), newCloseSide(t, s, s.worker)
	var attempts [2]string
	for j, one := range []closeSide{main, head} {
		attempts[j] = one.rig.setupReport(t, apitest.InclusionRepo, s.reported, s.head, apitest.MergeCommit, inclusionPull)
	}
	onMain, onHead := main.close(t, s), head.close(t, s)
	t.Logf("close with no cached token: head %+v, main %+v", onHead.requests, onMain.requests)
	testserver.WantClosed(t, onMain.response, core.CloseOutcomeClosedForTest)
	testserver.WantClosed(t, onHead.response, core.CloseOutcomeClosedForTest)
	main.rig.requireDelivered(t, attempts[0], true)
	head.rig.requireDelivered(t, attempts[1], true)
	if onMain.requests.compares != 1 || onMain.requests.lookups+onMain.requests.mints == 0 {
		t.Fatalf("main sent %+v, want a compare and a token request, or the close cannot show head skipping them", onMain.requests)
	}
	if want := (closeRequests{total: onMain.requests.others()}); onHead.requests != want {
		t.Errorf("head sent %+v and main %+v, want head's %+v: no compare and no token request", onHead.requests, onMain.requests, want)
	}
	if !slices.Equal(onHead.paths, []string{"/v1/ancestry"}) || s.fetches.Load() != 0 {
		t.Errorf("head asked the worker %v and the worker fetched %d times, want one ancestry request and no fetch", onHead.paths, s.fetches.Load())
	}
}

// TestAVerifiedCloseSequenceMovesTheTokenRequestToTheFirstColdClose closes a warm pair and then a
// cold pair of a repository whose installation token no close has acquired yet. Main acquires the
// token on its first close and reuses it on its second. Head's warm close acquires none, so its
// cold close sends main's second close and the token requests of main's first: that one close
// sends more than main's same close, and the two together send fewer than main's two.
func TestAVerifiedCloseSequenceMovesTheTokenRequestToTheFirstColdClose(t *testing.T) {
	t.Parallel()
	s := newCloseStore(t, apitest.InclusionRepo)
	main, head := newCloseSide(t, s, nil), newCloseSide(t, s, s.worker)
	var onMain, onHead [2]closeRequests
	for i, pullHead := range []string{s.head, s.later} {
		var attempts [2]string
		for j, one := range []closeSide{main, head} {
			attempts[j] = one.rig.setupReport(t, apitest.InclusionRepo, s.reported, pullHead, apitest.MergeCommit, inclusionPull+i)
		}
		m, h := main.close(t, s), head.close(t, s)
		t.Logf("close %d of the sequence, a %s pair: head %+v, main %+v", i+1, []string{"warm", "cold"}[i], h.requests, m.requests)
		testserver.WantClosed(t, m.response, core.CloseOutcomeClosedForTest)
		testserver.WantClosed(t, h.response, core.CloseOutcomeClosedForTest)
		main.rig.requireDelivered(t, attempts[0], true)
		head.rig.requireDelivered(t, attempts[1], true)
		if !slices.Equal(h.paths, []string{"/v1/ancestry"}) {
			t.Errorf("close %d: head asked the worker %v, want one ancestry request", i+1, h.paths)
		}
		onMain[i], onHead[i] = m.requests, h.requests
	}
	first := onMain[0].lookups + onMain[0].mints
	if onMain[0].compares != 1 || first == 0 || onMain[1].compares != 1 || onMain[1].lookups+onMain[1].mints != 0 {
		t.Fatalf("main sent %+v then %+v, want its token acquired on its first close and reused on its second", onMain[0], onMain[1])
	}
	if want := (closeRequests{total: onMain[0].others()}); onHead[0] != want {
		t.Errorf("head's warm close sent %+v, want %+v", onHead[0], want)
	}
	moved := closeRequests{
		compares: onMain[1].compares,
		lookups:  onMain[1].lookups + onMain[0].lookups,
		mints:    onMain[1].mints + onMain[0].mints,
		total:    onMain[1].total + first,
	}
	if onHead[1] != moved {
		t.Errorf("head's cold close sent %+v, want main's second close and main's first token requests, %+v", onHead[1], moved)
	}
	if headTotal, mainTotal := onHead[0].total+onHead[1].total, onMain[0].total+onMain[1].total; headTotal >= mainTotal {
		t.Errorf("head's two closes sent %d requests and main's %d, want fewer on head", headTotal, mainTotal)
	}
	if got := s.fetches.Load(); got != 0 {
		t.Errorf("the worker fetched %d times, want none", got)
	}
}

func (rig *inclusionCloseRig) setupReports(t *testing.T, repo, reported, head, merge string, number, tasks int) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": rig.Project, "title": fmt.Sprintf("Deliver %d pull requests", tasks), "spec": "A spec\n", "force": true}, "alice")
	rig.Issue = apitest.DecodeBody[struct{ Key string }](t, apitest.WantStatus(t, "create the issue", response, http.StatusCreated)).Key
	apitest.SeedExec(t, rig.Database, "record the repository's default branch",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, repo)
	names, planned := make([]string, tasks), make([]any, tasks)
	for i := range tasks {
		names[i] = fmt.Sprintf("%s-%d", inclusionTask, i+1)
		planned[i] = apitest.CloseTask(names[i], map[string]any{"merges": true})
	}
	apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": planned}), http.StatusOK)
	attempts := make([]string, tasks)
	for i, name := range names {
		pull, receipt := number+i, uuid.NewString()
		attempts[i] = uuid.NewString()
		apitest.WriteHeadOnBase(t, rig.Database, repo, pull, reported, "open", rig.Issue, "main")
		rig.SeedAttempt(t, name, attempts[i], receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, repo, pull))
		apitest.SeedExec(t, rig.Database, "accept the exact earlier report before the pull request finalizes",
			`update workflow_run_reports set commit_id = $2 where id = $1`, receipt, reported)
		apitest.WriteKnownMergeOnBase(t, rig.Database, repo, pull, head, rig.Issue, "main", merge)
		apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	}
	rig.finalizedHead.Store(head)
	rig.setRepositoryID(t, repo, apitest.InclusionRepoID)
	return attempts
}

func hungWorker(t *testing.T) (*conflicts.Client, *atomic.Int32) {
	t.Helper()
	asked := new(atomic.Int32)
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(hung.Close)
	t.Cleanup(func() { close(release) })
	return conflicts.NewClient(hung.URL, hung.Client()), asked
}

// TestAVerifiedCloseOfSixInclusionsWaitsForAHungWorkerOnce closes six tasks whose reports each need
// an inclusion no close has read, past a worker that never answers. The first ask waits out the
// request's budget, so each later inclusion goes to GitHub at once. The close ends well inside
// Dispatch's 25 s request bound, with main's requests and main's answer: closed, each task
// delivered.
func TestAVerifiedCloseOfSixInclusionsWaitsForAHungWorkerOnce(t *testing.T) {
	t.Parallel()
	const tasks = 6
	s := newCloseStore(t)
	worker, asked := hungWorker(t)
	main, head := newCloseSide(t, s, nil), newCloseSide(t, s, worker)
	var attempts [2][]string
	for j, one := range []closeSide{main, head} {
		attempts[j] = one.rig.setupReports(t, apitest.CloseRepo, s.reported, s.head, apitest.MergeCommit, inclusionPull, tasks)
	}
	started := time.Now()
	onMain := main.close(t, s)
	mainTook := time.Since(started)
	started = time.Now()
	onHead := head.close(t, s)
	headTook := time.Since(started)
	t.Logf("a close of %d inclusions: head answered %d after %s past a hung worker and sent %+v, main answered %d after %s and sent %+v",
		tasks, onHead.response.Code, headTook.Round(time.Millisecond), onHead.requests, onMain.response.Code, mainTook.Round(time.Millisecond), onMain.requests)
	if onMain.requests.compares != tasks {
		t.Fatalf("main sent %+v, want a compare for each of the %d inclusions", onMain.requests, tasks)
	}
	testserver.WantClosed(t, onMain.response, core.CloseOutcomeClosedForTest)
	testserver.WantClosed(t, onHead.response, core.CloseOutcomeClosedForTest)
	for j, one := range []closeSide{main, head} {
		for _, attempt := range attempts[j] {
			one.rig.requireDelivered(t, attempt, true)
		}
	}
	if onHead.requests != onMain.requests {
		t.Errorf("head sent %+v past the hung worker, want main's %+v", onHead.requests, onMain.requests)
	}
	if got := asked.Load(); got != 1 {
		t.Errorf("head asked the hung worker %d times, want once: the first wait ends the request's budget", got)
	}
	if headTook >= 25*time.Second {
		t.Errorf("head's close took %s, want it inside Dispatch's 25s request bound", headTook)
	}
}

// TestAVerifiedCloseAndItsCheckReadWaitForAHungWorkerOnce closes an issue whose one close request
// asks two readers for ancestry: the inclusion of the task's report in its merge, and the check
// read, whose after_merge pass stands at a later commit of main that must hold the merge. Past a
// worker that never answers, the request's one budget ends at the first wait, so the other reader
// goes to GitHub at once. Head sends main's requests and answers as main does. Main's hold compare
// is the control: it shows the check read asked a hold in the close.
func TestAVerifiedCloseAndItsCheckReadWaitForAHungWorkerOnce(t *testing.T) {
	t.Parallel()
	const (
		passed    = "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
		finalHead = "d093ac43495aed0f012614d6bc6462a6df7a01fc"
		squash    = "4e9a0da6ec134ccbb4fac2b2b2ef657c36b32a4a"
		later     = "5b1d4c0f2e8a7b6c9d3e1f0a2b4c6d8e0f1a3b5c"
		check     = "c-after-merge"
	)
	var mu sync.Mutex
	var compared [2][][2]string
	compare := func(side int) func(base, head string) (int, string) {
		return func(base, head string) (int, string) {
			mu.Lock()
			compared[side] = append(compared[side], [2]string{base, head})
			mu.Unlock()
			switch {
			case base == finalHead && head == passed, base == "main" && (head == squash || head == later), base == later && head == squash:
				return http.StatusOK, "behind"
			default:
				return http.StatusOK, "diverged"
			}
		}
	}
	worker, asked := hungWorker(t)
	var closes [2]closed
	var took [2]time.Duration
	var askedInClose int32
	for side, one := range []*conflicts.Client{nil, worker} {
		rig, counter := newCountedInclusionCloseRig(t, one, compare(side))
		rig.setupReport(t, apitest.CloseRepo, passed, finalHead, squash, inclusionPull)
		rig.ApproveVerification(t, apitest.CiCheckBlock(check, `when="after_merge"`))
		testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", later)
		mu.Lock()
		compared[side] = nil
		mu.Unlock()
		before, askedBefore, started := len(counter.Requests()), asked.Load(), time.Now()
		response := rig.requestClose(t)
		took[side] = time.Since(started)
		closes[side] = closed{response: response, requests: closeRequestsSince(counter, before)}
		askedInClose = asked.Load() - askedBefore
	}
	onMain, onHead := closes[0], closes[1]
	mu.Lock()
	mainCompared := slices.Clone(compared[0])
	mu.Unlock()
	t.Logf("a close and its check read: head answered %d after %s past a hung worker and sent %+v; main answered %d after %s, sent %+v and compared %v",
		onHead.response.Code, took[1].Round(time.Millisecond), onHead.requests, onMain.response.Code, took[0].Round(time.Millisecond), onMain.requests, mainCompared)
	if !slices.Contains(mainCompared, [2]string{finalHead, passed}) || !slices.Contains(mainCompared, [2]string{later, squash}) {
		t.Fatalf("main's close compared %v, want the inclusion and the check read's hold each compared in the one close", mainCompared)
	}
	if onHead.response.Code != onMain.response.Code {
		t.Errorf("head's close answered %d and main's %d, want main's answer:\n%s", onHead.response.Code, onMain.response.Code, onHead.response.Body)
	}
	if onHead.requests != onMain.requests {
		t.Errorf("head sent %+v past the hung worker, want main's %+v", onHead.requests, onMain.requests)
	}
	if askedInClose != 1 {
		t.Errorf("head's close asked the hung worker %d times, want once: the close's readers share the request's budget", askedInClose)
	}
	if took[1] >= 25*time.Second {
		t.Errorf("head's close took %s, want it inside Dispatch's 25s request bound", took[1])
	}
}

// TestAVerifiedCloseAsksTheStoreOnceForAnInclusion: a close that records an inclusion and is
// refused for another reason leaves the answer stored, so the next close asks neither GitHub nor
// the worker for it.
func TestAVerifiedCloseAsksTheStoreOnceForAnInclusion(t *testing.T) {
	t.Parallel()
	s := newCloseStore(t, apitest.CloseRepo)
	head := newCloseSide(t, s, s.worker)
	rig := head.rig
	attempt := rig.setupReport(t, apitest.CloseRepo, s.reported, s.head, apitest.MergeCommit, inclusionPull)
	child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child spec\n")
	first := head.close(t, s)
	testserver.WantCloseRefused(t, first.response, apicode.CloseChildOpen, child.Key)
	rig.requireDelivered(t, attempt, true)
	if first.requests.compares+first.requests.lookups+first.requests.mints != 0 || !slices.Equal(first.paths, []string{"/v1/ancestry"}) {
		t.Errorf("the first close sent %+v and asked the worker %v, want no compare, no token request and one ancestry request", first.requests, first.paths)
	}
	apitest.CloseIssue(t, rig.Handler, child.Key)
	second := head.close(t, s)
	testserver.WantClosed(t, second.response, core.CloseOutcomeClosedForTest)
	if second.requests != (closeRequests{}) || len(second.paths) != 0 {
		t.Errorf("the second close sent %+v and asked the worker %v, want no request and no ancestry request", second.requests, second.paths)
	}
	if got := s.fetches.Load(); got != 0 {
		t.Errorf("the worker fetched %d times, want none", got)
	}
}
