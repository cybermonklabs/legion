package delivery

import (
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

type longHead struct {
	*everyMove
	number int
	pull   *firstSourcePull
	reads  atomic.Int32
}

func serveLongHead(t *testing.T, number, commits int) *longHead {
	t.Helper()
	h := &longHead{everyMove: newEveryMove(t), number: number}
	h.pull = &firstSourcePull{title: "feat: the work", body: "Works on it.", branch: "topic", commits: make([]string, commits)}
	for i := range h.pull.commits {
		h.pull.commits[i] = fmt.Sprintf("Step %d", i+1)
	}
	h.pull.commits[commits-150] += "\n\nDispatch: " + h.issues.own
	page := func(r *http.Request, from, most, size int) (int, int, int) {
		asked, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil {
			asked = 1
		}
		start := min(from+(asked-1)*size, most)
		return asked, start, min(start+size, most)
	}
	path := "/repos/acme/gadgets/pulls/" + strconv.Itoa(number)
	h.fake.handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		h.reads.Add(1)
		answer := firstSourcePullJSON(number, *h.pull)
		answer["commits"] = commits
		answer["base"].(map[string]any)["sha"] = fmt.Sprintf("%040x", 0xba5e)
		answer["head"].(map[string]any)["repo"].(map[string]any)["id"] = testRepositoryID("acme/gadgets")
		mustEncode(t, w, answer)
	})
	h.fake.handle("GET "+path+"/commits", func(w http.ResponseWriter, r *http.Request) {
		h.reads.Add(1)
		asked, from, to := page(r, commits-250, commits, 100)
		if to < commits {
			githubtest.LinkNextPage(w, r, asked+1)
		}
		mustEncode(t, w, firstSourceCommitsJSON(number, *h.pull)[from:to])
	})
	h.fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		h.reads.Add(1)
		_, from, to := page(r, 0, commits, 250)
		mustEncode(t, w, map[string]any{
			"status": "ahead", "total_commits": commits, "commits": firstSourceCommitsJSON(number, *h.pull)[from:to],
		})
	})
	opened := firstSourceMerged.Add(-time.Hour)
	if err := UpsertPullRequestHead(h.ctx, h.pool, h.broker, withTestHeadIDs(PullRequestHead{
		Repo: "acme/gadgets", Number: number, HeadSHA: fmt.Sprintf("%040x", 1), HeadRef: "topic", BaseRef: "main",
		State: "open", AttributionSource: string(sourceNone), URL: firstSourceURL(number), EventAt: &opened,
	})); err != nil {
		t.Fatalf("store the open head of #%d: %v", number, err)
	}
	h.pull.merged = true
	return h
}

func (h *longHead) wantCredited(step string) {
	h.t.Helper()
	if n := count(h.t, h.ctx, h.pool, `select count(*) from pull_request_heads
		where repo = 'acme/gadgets' and number = $1 and state = 'merged' and issue_key = $2 and attribution_source = $3
			and attribution_complete and checked_at is not null`, h.number, h.issues.own, string(sourceCommitMessage)); n != 1 {
		h.t.Errorf("after %s %d merged heads of #%d are read and credited to %s, want 1", step, n, h.number, h.issues.own)
	}
	if got, want := h.moves(), (map[string]int{h.issues.own: 1}); !sameCounts(got, want) {
		h.t.Errorf("after %s the issues carry %v attribution events, want %v", step, got, want)
	}
}

func TestALongMergedHeadIsCreditedAfterItsRepositoryWasRenamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		number         int
		commits        int
		renamed, again bool
	}{
		{"control: 300 commits, the name kept", 2411, 300, false, false},
		{"control: 300 commits, the name kept, read again", 2412, 300, false, true},
		{"250 commits, renamed before its merge is read", 2413, 250, true, false},
		{"300 commits, renamed before its merge is read", 2414, 300, true, false},
		{"300 commits, renamed before it is read again", 2415, 300, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := serveLongHead(t, tc.number, tc.commits)
			if tc.again {
				h.heads()
				h.wantCredited("the read before the rename")
				if err := NewAttributor().LeaveLinkedHeadsUnread(h.ctx, h.pool, []string{firstSourceURL(tc.number)}); err != nil {
					t.Fatalf("leave the head of #%d unread: %v", tc.number, err)
				}
			}
			if tc.renamed {
				h.pull.baseRepo, h.pull.headRepo = "acme-corp/gadgets", "acme-corp/gadgets"
			}
			h.heads()
			h.wantCredited("the head pass")
			before := h.reads.Load()
			h.heads()
			if got := h.reads.Load() - before; got != 0 {
				t.Errorf("the next head pass made %d reads of #%d, want none", got, tc.number)
			}
		})
	}
}

func TestALongRenamedHeadThatHoldsAnotherPullRequestIsNotCredited(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number int
		store  func(*longHead)
	}{
		{"another pull request id", 2416, func(h *longHead) {
			if tag, err := h.pool.Exec(h.ctx, `update pull_request_heads set pull_request_id = pull_request_id + 1
				where repo = 'acme/gadgets' and number = $1`, h.number); err != nil || tag.RowsAffected() != 1 {
				h.t.Fatalf("store the head of #%d as another pull request: %d rows, %v", h.number, tag.RowsAffected(), err)
			}
		}},
		{"no ids and another head commit", 2417, func(h *longHead) { h.forgetOldName(false, firstSourceHead(h.number+1)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := serveLongHead(t, tc.number, 300)
			tc.store(h)
			h.pull.baseRepo, h.pull.headRepo = "acme-corp/gadgets", "acme-corp/gadgets"
			h.heads()
			if n := count(t, h.ctx, h.pool, `select count(*) from pull_request_heads
				where repo = 'acme/gadgets' and number = $1 and issue_key is not null`, h.number); n != 0 {
				t.Errorf("%d heads of #%d are credited from another pull request's commits, want none", n, h.number)
			}
			if got := h.moves(); !sameCounts(got, map[string]int{}) {
				t.Errorf("the issues carry %v attribution events, want none", got)
			}
		})
	}
}
