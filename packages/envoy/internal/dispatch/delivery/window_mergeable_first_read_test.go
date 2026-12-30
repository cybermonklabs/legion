package delivery

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	firstMergeableWidgets = "acme/widgets"
	firstMergeableOther   = "acme/other"
	firstMergeableUnread  = "read=false mergeable=/ conflict=/"
	firstMergeableUnknown = "read=true mergeable=/ conflict=/"
)

type firstMergeableRig struct {
	t       *testing.T
	r       *WindowReconcile
	g       *windowTestGitHub
	clock   *clocktest.Fake
	queries atomic.Int64
}

func newFirstMergeableRig(t *testing.T) *firstMergeableRig {
	t.Helper()
	f := &firstMergeableRig{t: t, clock: clocktest.New(windowTestStart)}
	f.r, f.g = newWindowTestReconcileWithClock(t, &windowTestCI{present: true}, f.clock, firstMergeableWidgets, firstMergeableOther)
	onInstallationTwo(t, f.r, f.g)
	f.g.direct[7] = windowTestPull(7, "main")
	f.g.beforeQuery = func() { f.queries.Add(1) }
	f.r.WithMergeableReadSince(windowSnapshotNow(t, t.Context(), f.r.pool), time.Hour)
	if err := f.r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass failed: %v", err)
	}
	return f
}

func (f *firstMergeableRig) answers(number int, mergeable any) {
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	f.g.rest[number]["mergeable"] = mergeable
	f.g.direct[number]["mergeable"] = map[any]string{nil: "UNKNOWN", true: "MERGEABLE", false: "CONFLICTING"}[mergeable]
}

func (f *firstMergeableRig) event(repo string, number int, fields string) {
	f.t.Helper()
	if _, err := RecordWindowEnvelope(f.t.Context(), f.r.pool, []string{repo}, fmt.Sprintf(
		`{"repo":%q,"number":"%d","head_sha":"head-%d",%s}`, repo, number, number, fields)); err != nil {
		f.t.Error(err)
	}
}

func (f *firstMergeableRig) open(repo string, number int, mergeable any) {
	f.t.Helper()
	seedWindowHead(f.t, f.t.Context(), f.r.pool, repo, number, "main")
	rest := linkTestPull(number, "a change")
	rest["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": repo}}
	f.g.mu.Lock()
	f.g.rest[number], f.g.direct[number] = rest, windowTestPull(number, "main")
	f.g.mu.Unlock()
	f.answers(number, mergeable)
	f.event(repo, number, `"kind":"pr","action":"opened","base_ref":"main","draft":"false","state":"open"`)
	f.row("the opening", repo, number, firstMergeableUnread)
}

func (f *firstMergeableRig) counts() (reads, queries int) {
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	return f.g.restReadCount(), int(f.queries.Load())
}

func (f *firstMergeableRig) refresh(step string, wantReads, wantQueries int) error {
	f.t.Helper()
	readsBefore, queriesBefore := f.counts()
	requests := f.g.requests.Load()
	err := f.r.Refresh(f.t.Context())
	reads, queries := f.counts()
	reads, queries = reads-readsBefore, queries-queriesBefore
	if reads != wantReads || queries != wantQueries {
		f.t.Errorf("%s: GitHub was asked by %d REST reads and %d GraphQL queries, want %d and %d", step, reads, queries, wantReads, wantQueries)
	}
	if all := int(f.g.requests.Load() - requests); all != reads+queries {
		f.t.Errorf("%s: GitHub was sent %d requests, of which %d are the reads and the queries", step, all, reads+queries)
	}
	return err
}

func (f *firstMergeableRig) refreshed(step string, wantReads, wantQueries int) {
	f.t.Helper()
	if err := f.refresh(step, wantReads, wantQueries); err != nil {
		f.t.Errorf("%s: the refresh failed: %v", step, err)
	}
}

func (f *firstMergeableRig) row(step, repo string, number int, want string) {
	f.t.Helper()
	var got string
	if err := f.r.pool.QueryRow(f.t.Context(), `
		select format('read=%s mergeable=%s/%s conflict=%s/%s', (mergeable_read_at is not null)::text, mergeable_head, mergeable_base_ref,
			conflicting_head, conflicting_base_ref)
		from pull_request_window_facts where repo = $1 and number = $2`, repo, number).Scan(&got); err != nil {
		f.t.Fatalf("%s: read the facts of %s#%d: %v", step, repo, number, err)
	}
	if got != want {
		f.t.Errorf("%s: the facts of %s#%d are %s, want %s", step, repo, number, got, want)
	}
}

func (f *firstMergeableRig) decision(step, repo string, number int, want string) {
	f.t.Helper()
	s, err := windowAttributor().LoadEveryWindowSnapshot(f.t.Context(), f.r.pool, repo, windowSnapshotNow(f.t, f.t.Context(), f.r.pool))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, p := range s.PullRequests {
		if p.Number == number {
			if p.Mergeable != want {
				f.t.Errorf("%s: the merge bot loads %s#%d as %q, want %q", step, repo, number, p.Mergeable, want)
			}
			return
		}
	}
	f.t.Errorf("%s: the merge bot loads no %s#%d", step, repo, number)
}

func (f *firstMergeableRig) endLimits() {
	f.t.Helper()
	if _, err := f.r.pool.Exec(f.t.Context(), `delete from github_rate_limits`); err != nil {
		f.t.Fatal(err)
	}
	f.clock.Advance(time.Hour)
}

// TestAJustOpenedPullRequestIsAskedByREST opens pull requests in two repositories, and compares the
// requests of each refresh with the facts that it stores. A refresh asks about the pull requests that
// GitHub never answered, so the number of open ones changes neither.
func TestAJustOpenedPullRequestIsAskedByREST(t *testing.T) {
	t.Parallel()

	t.Run("one_opened", func(t *testing.T) {
		t.Parallel()
		f := newFirstMergeableRig(t)
		number := 20
		for _, answer := range []struct {
			mergeable any
			row, bot  string
		}{
			{nil, firstMergeableUnknown, mergewindow.MergeableUnknown},
			{true, "read=true mergeable=head-%d/main conflict=/", mergewindow.MergeableYes},
			{false, "read=true mergeable=/ conflict=head-%d/main", mergewindow.MergeableConflicting},
		} {
			opened := func(step string, wantReads, wantQueries int) {
				t.Helper()
				step = fmt.Sprintf("GitHub's answer %v, %s", answer.mergeable, step)
				f.refreshed(step, wantReads, wantQueries)
				f.row(step, firstMergeableWidgets, number, strings.Replace(answer.row, "%d", fmt.Sprint(number), 1))
				f.decision(step, firstMergeableWidgets, number, answer.bot)
				number++
			}
			f.open(firstMergeableWidgets, number, answer.mergeable)
			opened("a read that GitHub answers", 1, 0)

			f.open(firstMergeableWidgets, number, answer.mergeable)
			f.g.mu.Lock()
			delete(f.g.rest, number)
			f.g.mu.Unlock()
			opened("a read that GitHub answers with 404", 1, 1)

			f.open(firstMergeableWidgets, number, answer.mergeable)
			f.g.mu.Lock()
			f.g.restRetry = true
			f.g.mu.Unlock()
			opened("a read that GitHub answers with 502", 1, 1)

			f.open(firstMergeableWidgets, number, answer.mergeable)
			f.g.mu.Lock()
			f.g.restRetry, f.g.restRateLimited = false, true
			f.g.mu.Unlock()
			opened("a read that meets the primary limit of REST", 1, 1)
			f.g.mu.Lock()
			f.g.restRateLimited = false
			f.g.mu.Unlock()
			f.open(firstMergeableWidgets, number, answer.mergeable)
			opened("the primary limit of REST still in force", 0, 1)
			f.endLimits()
		}
	})

	t.Run("an_approval_after_the_answer_was_computed", func(t *testing.T) {
		t.Parallel()
		f := newFirstMergeableRig(t)
		f.open(firstMergeableOther, 20, nil)
		f.refreshed("the opening", 1, 0)
		f.row("the opening", firstMergeableOther, 20, firstMergeableUnknown)
		f.decision("the opening", firstMergeableOther, 20, mergewindow.MergeableUnknown)

		f.g.mu.Lock()
		asked := f.g.restRead[firstMergeableOther+"#20"] + f.g.initialReads[20]
		f.g.mu.Unlock()
		if asked > 0 {
			f.answers(20, true)
		}
		f.event(firstMergeableOther, 20, `"kind":"review","action":"submitted","author":"alice","state":"approved","review_id":"20",
			"commit_id":"head-20","submitted_at":"2026-01-01T00:00:00Z"`)
		f.refreshed("the approval", 0, 1)
		f.decision("the approval", firstMergeableOther, 20, mergewindow.MergeableYes)
	})

	t.Run("the_facts_change_during_the_read", func(t *testing.T) {
		t.Parallel()
		f := newFirstMergeableRig(t)
		changed := sync.OnceFunc(func() {
			f.event(firstMergeableWidgets, 20, `"kind":"pr","action":"labeled","base_ref":"main","draft":"false","state":"open"`)
		})
		var validators atomic.Int64
		f.g.app.handle("GET /repos/acme/widgets/pulls/20", func(w http.ResponseWriter, req *http.Request) {
			f.g.mu.Lock()
			f.g.restRead[firstMergeableWidgets+"#20"]++
			f.g.mu.Unlock()
			if req.Header.Get("If-None-Match") != "" {
				validators.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			changed()
			f.g.mu.Lock()
			defer f.g.mu.Unlock()
			w.Header().Set("ETag", `"first"`)
			mustEncode(t, w, f.g.rest[20])
		})
		f.g.mu.Lock()
		f.g.beforeDirect = changed
		f.g.mu.Unlock()
		f.open(firstMergeableWidgets, 20, nil)
		f.refreshed("a change between the read and its answer", 1, 0)
		f.row("a change between the read and its answer", firstMergeableWidgets, 20, firstMergeableUnread)

		f.answers(20, true)
		f.refreshed("the next refresh", 1, 0)
		if n := validators.Load(); n != 0 {
			t.Errorf("GitHub was sent %d reads with If-None-Match, want none", n)
		}
		f.row("the next refresh", firstMergeableWidgets, 20, "read=true mergeable=head-20/main conflict=/")
	})

	t.Run("five_and_six_opened", func(t *testing.T) {
		t.Parallel()
		f := newFirstMergeableRig(t)
		for number := 20; number < 25; number++ {
			f.open(firstMergeableWidgets, number, nil)
		}
		for number := 30; number < 36; number++ {
			f.open(firstMergeableOther, number, nil)
		}
		f.refreshed("five opened in one repository and six in the other", 5, 1)
		for number := 20; number < 25; number++ {
			f.row("the refresh of five", firstMergeableWidgets, number, firstMergeableUnknown)
		}
		for number := 30; number < 36; number++ {
			f.row("the refresh of six", firstMergeableOther, number, firstMergeableUnknown)
		}
	})

	t.Run("one_opened_before_a_process_start", func(t *testing.T) {
		t.Parallel()
		f := newFirstMergeableRig(t)
		f.open(firstMergeableWidgets, 20, nil)
		f.refreshed("the opening", 1, 0)

		f.open(firstMergeableWidgets, 21, true)
		f.answers(20, true)
		started := windowSnapshotNow(t, t.Context(), f.r.pool)
		f.r.WithMergeableReadSince(started, time.Hour)
		f.refreshed("the process start", 0, 2)
		for _, number := range []int{20, 21} {
			f.row("the process start", firstMergeableWidgets, number, fmt.Sprintf("read=true mergeable=head-%d/main conflict=/", number))
		}
		var stale int
		if err := f.r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts
			where mergeable_read_at is null or mergeable_read_at < $1`, started).Scan(&stale); err != nil {
			t.Fatal(err)
		}
		if stale != 0 {
			t.Errorf("%d answers are older than the process start, want none", stale)
		}
	})

	t.Run("a_secondary_limit", func(t *testing.T) {
		t.Parallel()
		f := newFirstMergeableRig(t)
		f.open(firstMergeableWidgets, 20, true)
		f.g.mu.Lock()
		f.g.reply = func(w http.ResponseWriter, path, _ string) bool {
			if path != "/graphql" {
				f.g.restRead[path]++
			}
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."})
			return true
		}
		f.g.mu.Unlock()
		if err := f.refresh("a read that meets a secondary limit", 1, 0); err == nil {
			t.Error("the refresh that met a secondary limit reported no failure")
		}
		f.row("the secondary limit", firstMergeableWidgets, 20, firstMergeableUnread)
		f.decision("the secondary limit", firstMergeableWidgets, 20, mergewindow.MergeableUnknown)

		f.g.mu.Lock()
		f.g.reply = nil
		f.g.mu.Unlock()
		f.endLimits()
		f.refreshed("the refresh after the secondary limit", 1, 0)
		f.decision("the refresh after the secondary limit", firstMergeableWidgets, 20, mergewindow.MergeableYes)
	})
}
