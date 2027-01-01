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
