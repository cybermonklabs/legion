//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// closeStore is an origin with a reported commit, a finalized head whose history holds it, and a
// head beside it, mirrored into a conflict worker's store of apitest.CloseRepo as the merge
// window's own fetches leave it; later is a head on the finalized head made after the mirror, so
// the store lacks it. The worker's origin answers every fetch 404 and counts it, and the worker
// keeps the path of each request Dispatch sends it.
type closeStore struct {
	reported, head, beside, later string
	worker                        *conflicts.Client
	fetches                       atomic.Int32
	mu                            sync.Mutex
	paths                         []string
}

func newCloseStore(t *testing.T) *closeStore {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	s := &closeStore{}
	s.reported = o.Commit(t, work, main, "the reported commit", map[string]string{"reported.txt": "reported\n"})
	s.head = o.Commit(t, work, s.reported, "the finalized head", map[string]string{"head.txt": "head\n"})
	s.beside = o.Commit(t, work, main, "a head beside the report", map[string]string{"beside.txt": "beside\n"})
	gitDir := t.TempDir()
	o.Git(t, gitDir, "clone", "--quiet", "--mirror", "--", o.Repository(), filepath.Join(gitDir, filepath.FromSlash(apitest.CloseRepo)))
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

// workerPaths are the paths of the requests the worker took after the first n.
func (s *closeStore) workerPaths(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.paths[n:])
}

// compare answers GitHub's compare of head...reported as the origin's graph does.
func (s *closeStore) compare(base, head string) (int, string) {
	if head == s.reported && (base == s.head || base == s.later) {
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

// closeRequests are the GitHub requests one close sent: the compares, the token acquisitions
// (installation lookups and token mints), and every request.
type closeRequests struct{ compares, tokens, total int }

func (c closeRequests) plus(d closeRequests) closeRequests {
	return closeRequests{compares: c.compares + d.compares, tokens: c.tokens + d.tokens, total: c.total + d.total}
}

// others are the requests that are neither a compare nor a token acquisition.
func (c closeRequests) others() int { return c.total - c.compares - c.tokens }

func closeRequestsSince(counter *githubtest.Counter, n int) closeRequests {
	var counted closeRequests
	for _, r := range counter.Requests()[n:] {
		counted.total++
		switch {
		case strings.Contains(r.Path, "/compare/"):
			counted.compares++
		case strings.HasSuffix(r.Path, "/installation"), strings.HasSuffix(r.Path, "/access_tokens"):
			counted.tokens++
		}
	}
	return counted
}

// closeSide is one close rig: main's, with no conflict worker, or head's, over the store's.
type closeSide struct {
	rig     *inclusionCloseRig
	counter *githubtest.Counter
}

// closed is one close of a side: its answer, the GitHub requests it sent, and the worker's paths.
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
// store. Where the store holds both commits, head answers as GitHub does with no compare; where it
// lacks one, or holds no store of the repository, head sends main's compare. Each close sends main's
// other requests, and head's running total stays at or under main's: a token acquisition head
// skipped in a warm close can come in a later cold one. The worker never fetches, and Dispatch
// asks it nothing but the ancestry of the pair.
func TestAVerifiedCloseReadsInclusionFromTheMergeWindowStore(t *testing.T) {
	t.Parallel()
	s := newCloseStore(t)
	side := func(worker *conflicts.Client) closeSide {
		rig, counter := newCountedInclusionCloseRig(t, worker, s.compare)
		return closeSide{rig: rig, counter: counter}
	}
	main, head := side(nil), side(s.worker)
	var mainSum, headSum closeRequests
	for i, tc := range []struct {
		name, repo, head string
		warm, closes     bool
	}{
		{"the store holds the report and the head", apitest.CloseRepo, s.head, true, true},
		{"the store holds a head beside the report", apitest.CloseRepo, s.beside, true, false},
		{"the store lacks the head", apitest.CloseRepo, s.later, false, true},
		{"the worker holds no store of the repository", apitest.InclusionRepo, s.head, false, true},
	} {
		number := inclusionPull + i
		var attempts [2]string
		for j, one := range []closeSide{main, head} {
			attempts[j] = one.rig.setupReport(t, tc.repo, s.reported, tc.head, apitest.MergeCommit, number)
		}
		onMain, onHead := main.close(t, s), head.close(t, s)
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
		wantCompares := 1
		if tc.warm {
			wantCompares = 0
		}
		if onMain.requests.compares != 1 || onHead.requests.compares != wantCompares {
			t.Errorf("%s: head sent %d compares and main %d, want %d and 1", tc.name, onHead.requests.compares, onMain.requests.compares, wantCompares)
		}
		if onHead.requests.others() != onMain.requests.others() {
			t.Errorf("%s: head sent %+v and main %+v, want main's requests besides the compare and the token", tc.name, onHead.requests, onMain.requests)
		}
		t.Logf("close %q: head %+v, main %+v", tc.name, onHead.requests, onMain.requests)
		if onHead.requests.total > onMain.requests.total {
			t.Logf("close %q: head sent %d requests over main's same close, token acquisitions %d to main's %d", tc.name, onHead.requests.total-onMain.requests.total, onHead.requests.tokens, onMain.requests.tokens)
		}
		mainSum, headSum = mainSum.plus(onMain.requests), headSum.plus(onHead.requests)
		if headSum.compares > mainSum.compares || headSum.total > mainSum.total {
			t.Errorf("%s: head has sent %+v, over main's %+v", tc.name, headSum, mainSum)
		}
		if !slices.Equal(onHead.paths, []string{"/v1/ancestry"}) {
			t.Errorf("%s: head asked the worker %v, want one ancestry request", tc.name, onHead.paths)
		}
	}
	if mainSum.compares == 0 || mainSum.total == 0 {
		t.Errorf("main sent %+v: the GitHub fake counted nothing, so the bound shows nothing", mainSum)
	}
	if got := s.fetches.Load(); got != 0 {
		t.Errorf("the worker fetched %d times, want none: a missing commit waits for the merge window's own fetch", got)
	}
}

// TestAVerifiedCloseAsksTheStoreOnceForAnInclusion: a close that records an inclusion and is
// refused for another reason leaves the answer stored, so the next close asks neither GitHub nor
// the worker for it, on head as on main.
func TestAVerifiedCloseAsksTheStoreOnceForAnInclusion(t *testing.T) {
	t.Parallel()
	s := newCloseStore(t)
	rig, counter := newCountedInclusionCloseRig(t, s.worker, s.compare)
	head := closeSide{rig: rig, counter: counter}
	attempt := rig.setupReport(t, apitest.CloseRepo, s.reported, s.head, apitest.MergeCommit, inclusionPull)
	child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child spec\n")
	first := head.close(t, s)
	testserver.WantCloseRefused(t, first.response, apicode.CloseChildOpen, child.Key)
	rig.requireDelivered(t, attempt, true)
	if first.requests.compares != 0 || !slices.Equal(first.paths, []string{"/v1/ancestry"}) {
		t.Errorf("the first close sent %+v and asked the worker %v, want no compare and one ancestry request", first.requests, first.paths)
	}
	apitest.CloseIssue(t, rig.Handler, child.Key)
	second := head.close(t, s)
	testserver.WantClosed(t, second.response, core.CloseOutcomeClosedForTest)
	if second.requests.compares != 0 || len(second.paths) != 0 {
		t.Errorf("the second close sent %+v and asked the worker %v, want neither", second.requests, second.paths)
	}
	if got := s.fetches.Load(); got != 0 {
		t.Errorf("the worker fetched %d times, want none", got)
	}
}
