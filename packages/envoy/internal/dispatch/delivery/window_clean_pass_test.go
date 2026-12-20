package delivery

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A complete pass whose reads GitHub answers reads again each fact of an open pull request that an
// earlier read left unread, with no event between, so no open pull request holds such a fact after
// it. Each row starts with one way's mark (windowUnreadWays) on a pull request that holds an
// approval or a queue place, left out of GitHub's list where the way is a direct read's. Beside
// them: the unread reviews of a pull request that holds neither, which the retained reads take
// by that mark alone; three pull requests with no approving review that one other arm of the
// retained reads alone reaches (a queued one, and in check mode a dequeued one whose approval
// check a read left unread, and one whose stored read of it a push left behind); and pull requests
// whose read fails in that pass beside a direct read's pull request, which leaves it to be read: a
// listed one whose page of reviews GitHub refuses, or whose node of the list GitHub refuses a part
// of or answers null, and in the direct read one whose page of reviews or node GitHub refuses, and
// a batch GitHub refuses whole before the batch that holds it. The pass reads each pull request
// once, from the list or directly (windowTestGitHub.initialReads): a listed one whose read fails,
// which leaves its reviews unread and so retained, gets no direct read; a further page of its
// reviews and the REST read that repairs a head row are no second read; and a node of the list
// GitHub answers null names no number, so its pull request's direct read is its first. Negative
// controls: dropping one arm of the retained reads fails the row of the pull request only that arm
// reaches; a pass that returns at a listed read's failure or at a refused node of the list, a
// direct read that stops at one pull request's failure or at a refused batch, or one that refuses
// the batch whole for one node GitHub refuses, fails its neighbour's row; a list that leaves a pull
// request whose read failed out of the numbers it read fails the row of #26 by its count, since
// GitHub answers its direct read as its list did.
func TestWindowReconcilePassReadsEachUnreadFactAgain(t *testing.T) {
	t.Parallel()
	priorReadAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedPriorReadAt := func(t *testing.T, r *WindowReconcile) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/widgets', 'main', 'base', '{CodeQL,ci-ok}', $1)
			on conflict (repo) do update set read_at = excluded.read_at`, priorReadAt); err != nil {
			t.Fatalf("seed the prior complete-read timestamp: %v", err)
		}
	}
	type row struct {
		windowUnreadWay
		failing []int // the pull requests whose reads fail in the pass that answers the others
		// marked, where set, says whether the row's fact is unread, read from the loader rather than
		// from the facts the window's subjects hold, for a pull request that is no subject once the
		// pass answers it, or whose fact the loader marks.
		marked func(t *testing.T, r *WindowReconcile) bool
	}
	var rows []row
	for _, way := range windowUnreadWays() {
		rows = append(rows, row{windowUnreadWay: way})
	}
	// beside is a direct read's pull request, #number, marked by GitHub's answer of no pull request,
	// with prepare run after its own; then answer has GitHub answer it, and run its own.
	beside := func(number int, name string, prepare func(*testing.T, *WindowReconcile, *windowTestGitHub, *windowTestCI),
		answer func(*windowTestGitHub, *windowTestCI)) windowUnreadWay {
		direct := windowDirectNotFoundWay(number)
		direct.name = name
		directPrepare, directAnswer := direct.prepare, direct.answer
		direct.prepare = func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
			directPrepare(t, r, fake, ci)
			if prepare != nil {
				prepare(t, r, fake, ci)
			}
		}
		direct.answer = func(fake *windowTestGitHub, ci *windowTestCI) {
			directAnswer(fake, ci)
			answer(fake, ci)
		}
		return direct
	}
	// approved26 lists #26 approved at the pass before the answering one, so it holds facts and an
	// approval, as a pull request whose node of the list GitHub later refuses does.
	approved26 := func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 26, "main")
		fake.pulls, fake.direct[26] = append(fake.pulls, windowTestPull(26, "main")), windowTestPull(26, "main")
	}
	var batch []int
	for n := 100; n <= 119; n++ {
		batch = append(batch, n)
	}
	rows = append(rows,
		row{windowUnreadWay: windowUnreadWay{name: "the unread reviews of a pull request with no approval and no queue place", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 20, "main")
				fake.pulls = append(fake.pulls, withReviewPage(windowUnapproved(20), windowMorePages()))
				fake.reviewsRefused = true
			},
			facts: map[string]string{mergewindow.UnreadReviews: ""},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.reviewsRefused = false
				fake.pulls, fake.direct[20] = []map[string]any{windowTestPull(7, "main")}, windowUnapproved(20)
			}}},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside a listed one whose read fails", nil,
			func(fake *windowTestGitHub, _ *windowTestCI) {
				listed := withReviewPage(windowTestPull(26, "main"), windowMorePages())
				fake.pulls, fake.direct[26] = append(fake.pulls, listed), listed
				fake.reviewsRefused = true
			}), failing: []int{26}},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside a listed one whose reviews GitHub refuses in the list's node", approved26,
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{26: "latestOpinionatedReviews"}
			}), failing: []int{26}},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside a listed one whose node GitHub answers null", approved26,
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{26: "mergeable"}
			}), failing: []int{26}},
		row{windowUnreadWay: beside(21, "a direct read's pull request after one in its batch whose read fails",
			func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 19, "main")
				recordWindowApproval(t, r, "bob", 19, 19)
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.direct[19] = withReviewPage(windowTestPull(19, "main"), windowMorePages())
				fake.reviewsRefused = true
			}), failing: []int{19}},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside one in its batch whose node GitHub refuses",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 19, "main")
				recordWindowApproval(t, r, "bob", 19, 19)
				fake.direct[19] = windowTestPull(19, "main")
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{19: "mergeable"}
			}), failing: []int{19}},
		// GitHub refuses #19 at its alias, as a whole and with no NOT_FOUND: a failed read, not an
		// answer that no such pull request exists.
		row{windowUnreadWay: beside(21, "a direct read's pull request beside one in its batch GitHub refuses whole",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 19, "main")
				recordWindowApproval(t, r, "bob", 19, 19)
				fake.direct[19] = windowTestPull(19, "main")
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{19: "."}
			}), failing: []int{19}},
		// #121 is the second batch's: the twenty retained pull requests before it fill the first.
		row{windowUnreadWay: beside(121, "a direct read's pull request in the batch after one GitHub refuses whole",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				for _, n := range batch {
					seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
					recordWindowApproval(t, r, "bob", n, n)
					fake.direct[n] = windowTestPull(n, "main")
				}
			},
			func(fake *windowTestGitHub, _ *windowTestCI) { fake.refuseDirectReads = 1 }), failing: batch},
		// A queued pull request with no approval, which the list does not record, whose head row
		// a refused repair leaves behind its facts: only the arm of queued pull requests reaches it.
		row{windowUnreadWay: windowUnreadWay{name: "a refused repair of a queued pull request with no approval", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 25, "main")
				pull := windowUnapproved(25)
				pull["headRefOid"] = "head-25b"
				fake.direct[25], fake.queue, fake.restForbidden = pull, []any{queueEntryAt(25, "head-25b", "group-25")}, true
			},
			facts: map[string]string{mergewindow.UnreadState: ""},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.restForbidden = false
				fake.rest[25] = windowRESTPullAt(25, "the work", "main", "head-25b")
			}},
			marked: func(t *testing.T, r *WindowReconcile) bool {
				return slices.Contains(windowOpenFactsOf(t, r, 25).Unread, mergewindow.UnreadState)
			}},
		// In check mode, a pull request with no approving review whose approval check a read left
		// unread while it was queued, and which left the queue since: only the arm of unread approval
		// checks reaches it.
		row{windowUnreadWay: windowUnreadWay{name: "an approval check GitHub answers at another commit, of a dequeued pull request with no review", number: 27, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 27, "main")
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
				fake.direct[27], fake.queue = windowCheckOnlyPull(27, "head-27", "other-27", 0), []any{queueEntryOf(27, "group-27")}
			},
			facts: map[string]string{mergewindow.UnreadApprovalCheck: ""},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.direct[27], fake.queue = windowCheckOnlyPull(27, "head-27", "head-27", 727), nil
			}},
			marked: func(t *testing.T, r *WindowReconcile) bool {
				return slices.Contains(windowOpenFactsOf(t, r, 27).Unread, mergewindow.UnreadApprovalCheck)
			}},
		// In check mode, a pull request with no approving review whose approval check a read held
		// while it was queued, at a head a push then left behind: the loader takes the check as
		// unread, and only the arm of a run the stored read does not hold reaches it.
		row{windowUnreadWay: windowUnreadWay{name: "an approval check read at a head a push left behind, of a dequeued pull request with no review", number: 28, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 28, "main")
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
				fake.direct[28], fake.queue = windowCheckOnlyPull(28, "head-28", "head-28", 728), []any{queueEntryOf(28, "group-28")}
			},
			read: func(t *testing.T, r *WindowReconcile) error {
				err := r.Pass(t.Context())
				if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
					Repo: "acme/widgets", Number: 28, HeadSHA: "head-28b", HeadRef: "branch-28", BaseRef: "main", State: "open",
				}); err != nil {
					t.Fatal(err)
				}
				return err
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.direct[28], fake.queue = windowCheckOnlyPull(28, "head-28b", "head-28b", 729), nil
			}},
			marked: func(t *testing.T, r *WindowReconcile) bool {
				_, unread := windowApprovalCheck(windowOpenPullOf(t, r, 28), windowTestApprovalCheck)
				return unread
			}},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, ci, _ := row.start(t)
			row.leave(t, r)
			if row.marked != nil {
				if !row.marked(t, r) {
					t.Fatalf("#%d's fact is read before the pass, want it unread", row.number)
				}
			} else if before := windowFactsOf(t, r, row.number).Facts; before == nil || !slices.ContainsFunc(slices.Collect(maps.Keys(row.facts)), func(fact string) bool {
				return slices.Contains(before.Unread, fact)
			}) {
				t.Fatalf("#%d before the pass = %+v, want its facts %v unread", row.number, before, slices.Collect(maps.Keys(row.facts)))
			}
			fake.mu.Lock()
			row.answer(fake, ci)
			clear(fake.initialReads)
			fake.mu.Unlock()
			seedPriorReadAt(t, r)
			err := r.Pass(t.Context())
			if (err != nil) != (len(row.failing) > 0) {
				t.Fatalf("the pass whose reads GitHub answers = %v; want an error only for the reads of %v", err, row.failing)
			}
			fake.mu.Lock()
			reads := maps.Clone(fake.initialReads)
			fake.mu.Unlock()
			for number, n := range reads {
				if n > 1 {
					t.Errorf("the pass read #%d %d times from the list and directly, want once", number, n)
				}
			}
			for _, number := range row.failing {
				if reads[number] != 1 {
					t.Errorf("the pass read #%d, whose read fails, %d times from the list and directly, want once", number, reads[number])
				}
			}
			read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if read.Repository == nil {
				t.Fatal("the repository lost its prior complete-read record")
			}
			if len(row.failing) > 0 {
				if !read.Repository.ReadAt.Equal(priorReadAt) {
					t.Errorf("the pass with the failed reads of %v advanced read_at to %s, want %s", row.failing, read.Repository.ReadAt, priorReadAt)
				}
			} else if !read.Repository.ReadAt.After(priorReadAt) {
				t.Errorf("the clean answering pass left read_at at %s, want it after %s", read.Repository.ReadAt, priorReadAt)
			}
			for _, p := range read.PullRequests {
				if slices.Contains(row.failing, p.Head.Number) || p.Facts == nil {
					continue
				}
				if unread := slices.DeleteFunc(slices.Clone(p.Facts.Unread), func(fact string) bool {
					return !slices.Contains(windowGitHubFacts, fact)
				}); len(unread) > 0 {
					t.Errorf("#%d after the pass that answers every read = %v unread (%v), want none", p.Head.Number, unread, p.Facts.UnreadCauses)
				}
			}
			if row.marked != nil && row.marked(t, r) {
				t.Errorf("#%d's fact after the pass that answers every read is unread, want it read", row.number)
			}
		})
	}
	t.Run("a rate-limited listed neighbour starts no retained read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		seedRankedWindowPair(t, ctx, r.pool, 44, 45, "main")
		seedWindowSubject(t, ctx, r.pool, 21, "LINK-2", "main", "head-21")
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
		fake.direct[21] = windowTestPull(21, "main")
		fake.restRateLimited = true
		fake.mu.Unlock()
		seedPriorReadAt(t, r)
		if err := r.Pass(ctx); err == nil {
			t.Fatal("the rate-limited repository read succeeded")
		} else if _, limited := githubapp.AsRateLimit(err); !limited {
			t.Fatalf("the repository read failed without GitHub's rate limit: %v", err)
		}
		read, err := ReadWindow(ctx, r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if read.Repository == nil {
			t.Fatal("the rate-limited pass lost the prior complete-read record")
		}
		if !read.Repository.ReadAt.Equal(priorReadAt) {
			t.Errorf("the rate-limited pass advanced read_at to %s, want %s", read.Repository.ReadAt, priorReadAt)
		}
		fake.mu.Lock()
		directReads := fake.directReads
		fake.mu.Unlock()
		if directReads != 0 {
			t.Errorf("the rate-limited repository started %d retained direct reads, want none", directReads)
		}
		if facts := windowFactsOf(t, r, 21).Facts; len(facts.Unread) != 0 || len(facts.UnreadCauses) != 0 {
			t.Errorf("the rate-limited neighbour changed #21's facts: %+v", facts)
		}
	})
}
