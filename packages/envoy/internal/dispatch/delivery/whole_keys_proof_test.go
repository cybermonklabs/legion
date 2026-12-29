package delivery

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	takenBase  = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
	mergedBase = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
)

func serveCommitList(t *testing.T, fake *fakeGitHub, repo string, number int, listed func(read int32) []historyCommit) *atomic.Int32 {
	t.Helper()
	var reads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", repo, number), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") == "1" {
			mustEncode(t, w, commitsJSON(listed(reads.Load())[:1]))
			return
		}
		page := requestedPage(r)
		if page == 1 {
			reads.Add(1)
		}
		commits := listed(reads.Load())
		from := min((page-1)*100, len(commits))
		to := min(from+100, len(commits))
		if to < len(commits) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		mustEncode(t, w, commitsJSON(commits[from:to]))
	})
	return &reads
}

func serveComparisons(t *testing.T, fake *fakeGitHub, repo string, comparisons map[string][]historyCommit) {
	t.Helper()
	fake.handle(fmt.Sprintf("GET /repos/%s/compare/{basehead}", repo), func(w http.ResponseWriter, r *http.Request) {
		compared, served := comparisons[r.PathValue("basehead")]
		if !served {
			refuseRequest(t, w, "the comparison asked %s, which no answer here is of", r.PathValue("basehead"))
			return
		}
		size, err := strconv.Atoi(r.URL.Query().Get("per_page"))
		if err != nil {
			refuseRequest(t, w, "the comparison asked per_page=%q", r.URL.Query().Get("per_page"))
			return
		}
		page := requestedPage(r)
		from := min((page-1)*size, len(compared))
		to := min(from+size, len(compared))
		mustEncode(t, w, map[string]any{"status": "ahead", "total_commits": len(compared), "commits": commitsJSON(compared[from:to])})
	})
}

// TestAResultsMemoFilesNoWholeKeysFromAnEarlierOpenRead: two discoveries of #N in one results read
// share its memo. The first finds #N open at its older head, and GitHub lists its commits after a
// push of one more commit, the head #N then merges at once its base has taken its first commit,
// which names bystander. The second finds #N merged at that head, and the memo answers it with the
// list the first read: a list that ends at the merged head but was read while #N stood open, so it
// still holds the commit the base took. The merged write files no keys from it and leaves the row
// incomplete and unread, for a later read to decide.
func TestAResultsMemoFilesNoWholeKeysFromAnEarlierOpenRead(t *testing.T) {
	t.Parallel()
	const number = 8620
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	commits := historyOfLength(number, 4, func(i int) string {
		switch i {
		case 0:
			return "Land an early step\n\nDispatch: " + issues.bystander
		case 3:
			return "Do the last step\n\nDispatch: " + issues.own
		}
		return fmt.Sprintf("step %d", i+1)
	})
	seen := &servedHistory{repo: gadgetsRepo, number: number, base: takenBase, title: "feat: a few steps", history: commits[:3]}
	merged := &servedHistory{repo: gadgetsRepo, number: number, merged: true, base: mergedBase, title: seen.title, history: commits[1:]}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("sha") {
		case seen.headSHA():
			mustEncode(t, w, []any{seen.pullJSON(true)})
		case merged.headSHA():
			mustEncode(t, w, []any{merged.pullJSON(true)})
		default:
			refuseRequest(t, w, "the read asked the pull requests of %s", r.PathValue("sha"))
		}
	})
	lists := serveCommitList(t, fake, gadgetsRepo, number, func(read int32) []historyCommit {
		if read <= 1 {
			return commits
		}
		return merged.history
	})
	serveComparisons(t, fake, gadgetsRepo, map[string][]historyCommit{"main..." + seen.headSHA(): seen.history})
	client := fake.newTestClient()

	memo, attributor := &CommitMessageReads{}, NewAttributor()
	var second PullRequestHead
	for _, sha := range []string{seen.headSHA(), merged.headSHA()} {
		pulls, err := attributor.ReadCommitPulls(ctx, pool, client, memo, gadgetsRepo, sha, time.Now())
		if err != nil || len(pulls.Heads) != 1 {
			t.Fatalf("the results read of %s answered %+v, %v; want #%d", sha, pulls.Heads, err, number)
		}
		if _, err := StoreCommitPulls(ctx, pool, events.NewBroker(), pulls); err != nil {
			t.Fatalf("store the results read of %s: %v", sha, err)
		}
		second = pulls.Heads[0]
	}
	if reads := lists.Load(); reads != 1 {
		t.Errorf("the results read listed #%d's commits %d times, want once: the memo answers the second discovery", number, reads)
	}
	if second.State != "merged" || second.AttributionComplete {
		t.Errorf("the second discovery answers #%d %s, complete %t; want merged and incomplete: its list was read while #%d stood open",
			number, second.State, second.AttributionComplete, number)
	}
	if keys := historyKeysOf(t, ctx, pool, gadgetsRepo, number); keys.head != nil && *keys.head == merged.headSHA() {
		t.Errorf("#%d's stored keys are %v, at its merged head from the list read while it stood open; want none there", number, keys)
	}
	if head := headReadOf(t, ctx, pool, gadgetsRepo, number); head.complete || head.read {
		t.Errorf("#%d's merged head row is complete %t and read %t; want incomplete and unread, for a later read to decide", number, head.complete, head.read)
	}
}

// TestAnAnswerThatIsNotTheMergeFilesNoWholeKeys: #N's merge, 300 commits, reaches the intake while
// GitHub still answers the pull request open at its head and at the base commit it had before its
// base took its first commit, which names bystander. The head write's read of the pull request is
// no merge, so it compares nothing from that base and files no keys, and the head row stays unread.
// When the merge is handled again GitHub answers the merge, and the delivery step files the keys of
// the comparison of the merged base and the head, which names own alone.
func TestAnAnswerThatIsNotTheMergeFilesNoWholeKeys(t *testing.T) {
	t.Parallel()
	const number = 8621
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issues := seedFirstSourceIssues(t, ctx, pool)
	history := historyOfLength(number, 300, func(i int) string {
		switch i {
		case 0:
			return "Land an early step\n\nDispatch: " + issues.bystander
		case 279:
			return "Do a late step\n\nDispatch: " + issues.own
		}
		return fmt.Sprintf("step %d", i+1)
	})
	snapshot := &servedHistory{repo: gadgetsRepo, number: number, base: takenBase, title: "feat: a long history", history: history}
	merge := &servedHistory{repo: gadgetsRepo, number: number, merged: true, base: mergedBase, title: snapshot.title, history: history[1:]}
	fake := newFakeGitHub(t)
	noRuns(t, fake)
	var pulls atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", gadgetsRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		if pulls.Add(1) == 1 {
			mustEncode(t, w, snapshot.pullJSON(false))
			return
		}
		mustEncode(t, w, merge.pullJSON(false))
	})
	serveCommitList(t, fake, gadgetsRepo, number, func(int32) []historyCommit { return merge.listed() })
	serveComparisons(t, fake, gadgetsRepo, map[string][]historyCommit{
		takenBase + "..." + merge.headSHA():  snapshot.history,
		mergedBase + "..." + merge.headSHA(): merge.history,
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())

	_, _ = intake.handlePullRequestEnvelope(withDeliveryID(ctx, "merge"), &settings, merge.envelope(t, "closed"))
	if pulls.Load() == 0 {
		t.Fatalf("the merge of #%d read no answer for the pull request", number)
	}
	if keys := historyKeysOf(t, ctx, pool, gadgetsRepo, number); slices.Contains(keys.trailers, issues.bystander) {
		t.Errorf("#%d's stored keys are %v, from the comparison of the base it had while it stood open; want no %s", number, keys, issues.bystander)
	}
	if head := headReadOf(t, ctx, pool, gadgetsRepo, number); head.read {
		t.Errorf("#%d's head row is read after an answer that is no merge, credited to %q; want it unread", number, head.issue)
	}

	if wrote, err := intake.handlePullRequestEnvelope(withDeliveryID(ctx, "merge"), &settings, merge.envelope(t, "closed")); err != nil || !wrote {
		t.Fatalf("handle #%d's merge again: stored a delivery row %t, %v; want true, nil", number, wrote, err)
	}
	if keys := historyKeysOf(t, ctx, pool, gadgetsRepo, number); !keys.filedAt(merge.headSHA(), []string{issues.own}) {
		t.Errorf("#%d's stored keys are %v after GitHub answered the merge; want the merged history's [%s] at its head and main", number, keys, issues.own)
	}
}

// TestAParentsMergedPullRequestFilesNoWholeKeysUnderTheFork: a result's commit in the fork is the
// head of the parent's #N, merged, and the App is installed on the parent, so the read-through
// keys the row under the fork and reads the commits of the parent's #N, whose last is the head.
// The fork's own #N has the same key, and its merge at the same head and base would take keys
// filed there, so the read files none of the parent's commits' keys under the fork. It still
// credits the row by the parent's commit trailer.
func TestAParentsMergedPullRequestFilesNoWholeKeysUnderTheFork(t *testing.T) {
	t.Parallel()
	const number = 22418
	const head = "2241822418224182241822418224182241822418"
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 13)
	fake := newFakeGitHub(t)
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(number, "Fix the popup", "popup-fix", head, "closed")
	pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = true, "2026-12-10T05:13:17Z", "2241822418224182241822418224182241800000"
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull})
	})
	var parentReads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		parentReads.Add(1)
		mustEncode(t, w, []any{
			map[string]any{"sha": "1111111111111111111111111111111111111111", "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}},
			map[string]any{"sha": head, "commit": map[string]any{"message": "Tidy the popup"}},
		})
	})

	written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), events.NewBroker(), forkRepo, head, time.Now())
	if err != nil || written != 1 {
		t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
	}
	if reads := parentReads.Load(); reads != 1 {
		t.Fatalf("the parent's commits of #%d were read %d times, want once", number, reads)
	}
	row, stored := readParentRow(t, ctx, pool, forkRepo, number)
	if !stored || row.state != "merged" || creditedTo(row.issueKey) != issue || !row.complete {
		t.Fatalf("(%s, %d) is %s, credited to %q, complete %t (stored %t); want merged, %s by its commit trailer, complete",
			forkRepo, number, row.state, creditedTo(row.issueKey), row.complete, stored, issue)
	}
	if keys := historyKeysOf(t, ctx, pool, forkRepo, number); keys.head != nil {
		t.Errorf("(%s, %d) holds the keys %v, read from the parent's #%d; want none under the fork", forkRepo, number, keys, number)
	}
}

// TestAParentsCutListIsNotJudgedByTheForksWholeKeys: the fork's own #N merged at a head and base
// name, and its whole history's keys, which name the fork's issue, stand on the row keyed under
// the fork. The parent's #N, merged at the same head and base name with 300 commits, is read under
// that row, from GitHub's list of the parent's 250, whose first commit names the parent's issue:
// by the read-through of a result's commit, and by a results writer's refresh of the row, whose
// url names the parent's pull request. Each credits the row from the parent's list, and neither
// judges that credit again from the fork's keys, which are another pull request's history.
func TestAParentsCutListIsNotJudgedByTheForksWholeKeys(t *testing.T) {
	t.Parallel()
	const number = 22419
	const head = "2241922419224192241922419224192241922419"
	for _, write := range []string{"the read-through of a result's commit", "a results writer's refresh"} {
		t.Run(write, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			forkIssue, parentIssue := seedHeadIssue(t, ctx, pool, 14), seedHeadIssue(t, ctx, pool, 15)
			url := fmt.Sprintf("https://github.com/%s/pull/%d", forkRepo, number)
			if write == "a results writer's refresh" {
				url = parentURL(number)
			}
			forkHistory := []string{"Draw the popup here\n\nDispatch: " + forkIssue}
			at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: forkRepo, Number: number, HeadSHA: head, HeadRef: "popup-fix", BaseRef: "main", State: "merged",
				IssueKey: &forkIssue, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
				Title: "Fix the popup", URL: url, EventAt: &at, CheckedAt: &at, MergedAt: &at,
				commitKeys: &headCommitKeys{head: head, base: "main", commitKeys: commitKeys{
					keys: attributiontext.Keys(forkHistory...), trailerKeys: commitTrailerKeys(forkHistory)}},
			}); err != nil {
				t.Fatalf("store the fork's own #%d with its whole history's keys: %v", number, err)
			}
			if keys := historyKeysOf(t, ctx, pool, forkRepo, number); !keys.filedAt(head, []string{forkIssue}) {
				t.Fatalf("premise: (%s, %d) holds the keys %v; want the fork's whole history's [%s] at the head and main", forkRepo, number, keys, forkIssue)
			}
			fake := newFakeGitHub(t)
			serveForkOf(t, fake, forkRepo, parentRepo)
			pull := parentPullJSON(number, "Fix the popup", "popup-fix", head, "closed")
			pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = true, "2026-12-10T05:13:17Z", "2241922419224192241922419224192241900000"
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})
			full := maps.Clone(pull)
			full["commits"], full["base"] = 300, map[string]any{"ref": "main", "sha": mergedBase, "repo": map[string]any{"full_name": parentRepo}}
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, full)
			})
			listed := historyOfLength(number, pullRequestCommitListCap, func(i int) string {
				if i == 0 {
					return "Draw the popup\n\nDispatch: " + parentIssue
				}
				return fmt.Sprintf("step %d", i+1)
			})
			lists := serveCommitList(t, fake, parentRepo, number, func(int32) []historyCommit { return listed })
			client := fake.newTestClient()

			switch write {
			case "the read-through of a result's commit":
				if written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, events.NewBroker(), forkRepo, head, time.Now()); err != nil || written != 1 {
					t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
				}
			case "a results writer's refresh":
				if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, events.NewBroker(), &CommitMessageReads{}, forkRepo, number, time.Now()); err != nil {
					t.Fatalf("refresh (%s, %d): %v", forkRepo, number, err)
				}
			}
			if reads := lists.Load(); reads != 1 {
				t.Fatalf("%s listed the parent's commits of #%d %d times, want once", write, number, reads)
			}
			row, _ := readParentRow(t, ctx, pool, forkRepo, number)
			if creditedTo(row.issueKey) != parentIssue || !row.complete {
				t.Errorf("after %s (%s, %d) is credited to %q, complete %t; want %s from the parent's list, not %s from the fork's own keys",
					write, forkRepo, number, creditedTo(row.issueKey), row.complete, parentIssue, forkIssue)
			}
		})
	}
}

// TestAShortMergedListThatDoesNotEndAtTheHeadFilesNoWholeKeys: GitHub lists #N, merged with three
// commits, as two commits on one page with no page after it, and the last of them is not its head;
// the first names bystander. The intake's head write files no keys from that list and leaves the
// head row unread, crediting nobody from it.
func TestAShortMergedListThatDoesNotEndAtTheHeadFilesNoWholeKeys(t *testing.T) {
	t.Parallel()
	const number = 8623
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issues := seedFirstSourceIssues(t, ctx, pool)
	history := historyOfLength(number, 3, func(i int) string { return fmt.Sprintf("step %d", i+1) })
	h := &servedHistory{repo: gadgetsRepo, number: number, merged: true, base: wholeHistoryBase, title: "feat: a few steps", history: history,
		list: []historyCommit{{sha: fmt.Sprintf("%08x%032x", number, 99), message: "Land a step of another head\n\nDispatch: " + issues.bystander}, history[0]}}
	fake := newFakeGitHub(t)
	noRuns(t, fake)
	calls := serveHistory(t, fake, h)
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())

	_, _ = intake.handlePullRequestEnvelope(withDeliveryID(ctx, "merge"), &settings, h.envelope(t, "closed"))
	if calls.list.Load() == 0 {
		t.Fatalf("the merge of #%d listed none of its commits (%s)", number, calls)
	}
	if keys := historyKeysOf(t, ctx, pool, gadgetsRepo, number); keys.head != nil {
		t.Errorf("#%d's stored keys are %v, from a list that does not end at its head; want none", number, keys)
	}
	if head := headReadOf(t, ctx, pool, gadgetsRepo, number); head.issue == issues.bystander || head.read {
		t.Errorf("#%d's head row is credited to %q, read %t; want nobody from that list, and unread", number, head.issue, head.read)
	}
}

// TestTheBackfillFilesNoWholeKeysFromAnOpenAnswer: #N's head row stands merged at its head and
// main, and its delivery row was never read. The backfill's read of the pull request finds it open
// at that head, an answer GitHub gave before it saw the merge, with three commits whose first names
// bystander. The backfill reads them as the row's inputs, but files no whole-history keys from an
// answer that is no merge.
func TestTheBackfillFilesNoWholeKeysFromAnOpenAnswer(t *testing.T) {
	t.Parallel()
	const number = 8624
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	h := &servedHistory{repo: gadgetsRepo, number: number, base: wholeHistoryBase, title: "feat: a few steps",
		history: historyOfLength(number, 3, func(i int) string {
			if i == 0 {
				return "Land an early step\n\nDispatch: " + issues.bystander
			}
			return fmt.Sprintf("step %d", i+1)
		})}
	fake := newFakeGitHub(t)
	calls := serveHistory(t, fake, h)
	at, read := firstSourceMerged, time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: number, HeadSHA: h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "merged",
		AttributionSource: string(sourceNone), AttributionComplete: true, Title: h.title, URL: h.url(),
		EventAt: &at, CheckedAt: &read, MergedAt: &at, MergeCommitSHA: fmt.Sprintf("%040x", number),
	}); err != nil {
		t.Fatalf("store #%d's head row: %v", number, err)
	}
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: number, Title: h.title, URL: h.url(), Author: "octocat", CreatedAt: &at, MergedAt: &at,
	}); err != nil {
		t.Fatalf("store #%d's delivery row: %v", number, err)
	}

	if err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the attribution inputs: %v", err)
	}
	if calls.pull.Load() != 1 || calls.list.Load() == 0 {
		t.Fatalf("the backfill made %s; want its read of #%d and its list", calls, number)
	}
	if keys := historyKeysOf(t, ctx, pool, gadgetsRepo, number); keys.head != nil {
		t.Errorf("#%d's stored keys are %v, filed from an answer that says it is open; want none", number, keys)
	}
}

// TestAPlanReadOfAMergedPullRequestTakesItsWholeHistoryKeys: a plan's read of the pull request a
// task names (ReadOriginalTaskPull) finds #N merged with 300 commits: GitHub's list of 250 names
// bystander, and its whole history names own first. Where the merge's intake filed the whole
// history's keys at the merged head and main, the read credits own from them. Where no read filed
// them, it credits from the list, as a results read does: it reads no page of the history, and
// the head it hands the plan's write (RecordObservedTaskPullHead) files no keys from that list.
func TestAPlanReadOfAMergedPullRequestTakesItsWholeHistoryKeys(t *testing.T) {
	t.Parallel()
	for _, filed := range []bool{true, false} {
		t.Run(fmt.Sprintf("whole keys filed %t", filed), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22560, true)
			want := r.issues.bystander
			if filed {
				r.closed(t, "merge")
				if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedAt(r.h.headSHA(), r.wholeTrailers(true)) {
					t.Fatalf("premise: #%d's stored keys are %v; want the whole history's at its head and main", r.h.number, keys)
				}
				want = r.issues.own
			}
			compares := r.calls.compare.Load()
			head, err := NewAttributor().ReadOriginalTaskPull(r.ctx, r.pool, r.client, gadgetsRepo, r.h.number, time.Now())
			if err != nil {
				t.Fatalf("read #%d for the plan: %v", r.h.number, err)
			}
			if got := r.calls.compare.Load() - compares; got != 0 {
				t.Errorf("the plan's read asked %d pages of #%d's comparison, want none", got, r.h.number)
			}
			if creditedTo(head.IssueKey) != want {
				t.Errorf("the plan's read credits #%d to %q, want %s", r.h.number, creditedTo(head.IssueKey), want)
			}
			if head.commitKeys != nil {
				t.Errorf("the plan's read carries keys %+v for #%d's head row, want none", *head.commitKeys, r.h.number)
			}
			if filed {
				return
			}
			tx, err := r.pool.Begin(r.ctx)
			if err != nil {
				t.Fatalf("begin the plan's write: %v", err)
			}
			defer func() { _ = tx.Rollback(r.ctx) }()
			if err := RecordObservedTaskPullHead(r.ctx, tx, head); err != nil {
				t.Fatalf("store #%d's observed head: %v", r.h.number, err)
			}
			if err := tx.Commit(r.ctx); err != nil {
				t.Fatalf("commit the plan's write: %v", err)
			}
			if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); keys.head != nil {
				t.Errorf("#%d's stored keys are %v, from GitHub's list of 250; want none", r.h.number, keys)
			}
		})
	}
}

// TestAnUnheadedWholeHistoryKeepsTheReadRepositoryIdentity checks the identity gate before a head row exists.
func TestAnUnheadedWholeHistoryKeepsTheReadRepositoryIdentity(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("repository recorded %t", recorded), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22561, true)
			if !recorded {
				if _, err := r.pool.Exec(r.ctx, `update project_repository_ids set repository_id = repository_id + 1
					where project = 'GDGT' and repo = $1`, gadgetsRepo); err != nil {
					t.Fatal(err)
				}
			}
			storeListedDelivery(t, r, &r.issues.bystander)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			a := NewAttributor()
			if err := NewReconcile(r.pool, r.client, events.NewBroker(), a).reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			for pass := range 2 {
				if _, err := a.AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				want := ""
				if recorded {
					want = r.issues.own
				}
				if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != want {
					t.Errorf("pass %d credits the unheaded delivery row to %q, want %q", pass+1, row.issue, want)
				}
			}
			if n := count(t, r.ctx, r.pool, `select count(*) from pull_request_heads where lower(repo) = lower($1) and number = $2`,
				gadgetsRepo, r.h.number); n != 0 {
				t.Errorf("the delivery read created %d head rows, want none", n)
			}
		})
	}
}

// TestAHeadIdentityWinsOverAnUnheadedWholeRead checks that delivery evidence never fills a head's missing ids.
func TestAHeadIdentityWinsOverAnUnheadedWholeRead(t *testing.T) {
	t.Parallel()
	for _, headKind := range []string{"none", "missing ids", "disagreeing ids"} {
		t.Run(headKind, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22562, true)
			storeListedDelivery(t, r, nil)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			a := NewAttributor()
			if err := NewReconcile(r.pool, r.client, events.NewBroker(), a).reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set issue_key = null
				where repo = $1 and number = $2`, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != "" || row.stale || !deliveryKeysMarkedAt(t, r, r.h.headSHA()) {
				t.Fatalf("before the head write the delivery is %+v, whole keys %t; want nobody with current, proven inputs",
					row, deliveryKeysMarkedAt(t, r, r.h.headSHA()))
			}
			if headKind != "none" {
				repositoryID, pullID := int64(0), int64(0)
				if headKind == "disagreeing ids" {
					repositoryID, pullID = testRepositoryID(gadgetsRepo)+1, testPullRequestID(gadgetsRepo, r.h.number)
				}
				if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
					Repo: strings.ToUpper(gadgetsRepo), Number: r.h.number, HeadSHA: r.h.headSHA(), BaseRef: "main", State: "merged",
					MergeCommitSHA: firstSourceMerge(r.h.number), AttributionComplete: true, AttributionSource: string(sourceNone),
					PullRepositoryID: repositoryID, PullRequestID: pullID,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.stale {
				t.Fatal("the precedence witness became unread before the walk")
			}
			for range 2 {
				if _, err := a.AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				want := ""
				if headKind == "none" {
					want = r.issues.own
				}
				if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != want || row.stale {
					t.Errorf("the stored walk left delivery %+v, want %q and current inputs", row, want)
				}
				if headKind != "none" {
					if head := headReadOf(t, r.ctx, r.pool, strings.ToUpper(gadgetsRepo), r.h.number); head.issue != "" {
						t.Errorf("the stored walk borrowed the delivery's identity and credited its head to %q, want nobody", head.issue)
					}
				}
			}
		})
	}
}

// TestAnUnprovedWriteClearsTheWholeReadIdentity checks older writers and row-key changes.
func TestAnUnprovedWriteClearsTheWholeReadIdentity(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name, set string
		moves     bool
	}{
		{"commit keys", "attribution_commit_keys = array['unproved']", false},
		{"same commit keys", "attribution_commit_keys = attribution_commit_keys", false},
		{"trailer keys", "attribution_commit_trailer_keys = array['unproved']", false},
		{"same trailer keys", "attribution_commit_trailer_keys = attribution_commit_trailer_keys", false},
		{"body trailer keys", "attribution_body_trailer_keys = array['unproved']", false},
		{"same body trailer keys", "attribution_body_trailer_keys = attribution_body_trailer_keys", false},
		{"title keys", "attribution_title_keys = attribution_title_keys", false},
		{"cited issues", "attribution_cited_issues = attribution_cited_issues", false},
		{"branch keys", "attribution_branch_keys = attribution_branch_keys", false},
		{"title-only keys", "attribution_title_only_keys = attribution_title_only_keys", false},
		{"head repository", "attribution_head_repo = attribution_head_repo", false},
		{"head", "attribution_keys_head = repeat('d', 40)", false},
		{"base", "attribution_keys_base = 'another-base'", false},
		{"version", "attribution_keys_version = 1", false},
		{"repository", "repo = 'acme/another-repository'", true},
		{"number", "number = number + 100000", true},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22563, true)
			storeListedDelivery(t, r, &r.issues.bystander)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			a := NewAttributor()
			if err := NewReconcile(r.pool, r.client, events.NewBroker(), a).reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := a.AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
				t.Fatal(err)
			}
			if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != r.issues.own {
				t.Fatalf("premise: the whole read credits %q, want %s", row.issue, r.issues.own)
			}
			var cleared bool
			if err := r.pool.QueryRow(r.ctx, `update delivery_pull_requests set `+change.set+`
				where repo = $1 and number = $2 returning attribution_keys_repository_id is null
					and attribution_keys_pull_request_id is null and attribution_keys_held_repository_id is null`,
				gadgetsRepo, r.h.number).Scan(&cleared); err != nil {
				t.Fatal(err)
			}
			if !cleared {
				t.Fatal("the unproved write kept the whole read's identity")
			}
			if !change.moves {
				for _, stored := range []struct{ step, issue string }{
					{"with the stored issue", r.issues.own},
					{"with no stored issue", ""},
				} {
					if stored.issue == "" {
						if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set issue_key = null where repo = $1 and number = $2`,
							gadgetsRepo, r.h.number); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := a.AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
						t.Fatal(err)
					}
					if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != stored.issue {
						t.Errorf("after invalidation the walk over the row %s credits %q, want %q", stored.step, row.issue, stored.issue)
					}
				}
			}
		})
	}
}

func TestAVerifiedHistoryNamesOnlyItsPayloadPull(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22564, true)
	for _, row := range []struct {
		repo   string
		number int
		want   bool
	}{
		{gadgetsRepo, r.h.number, true},
		{strings.ToUpper(gadgetsRepo), r.h.number, true},
		{"acme/another-repository", r.h.number, false},
		{gadgetsRepo, r.h.number + 1, false},
	} {
		payload := r.payload(t)
		read, err := newVerifiedHistory(row.repo, row.number, payloadCommitHead(payload), heldIdentity(row.repo, row.repo, payload),
			&payload, messagesOfCommits(r.h.history), nil, historyList, headCredit{})
		if (err == nil) != row.want {
			t.Errorf("verified history for %s#%d accepted %t, want %t: %v", row.repo, row.number, err == nil, row.want, err)
		}
		if err == nil && (!read.matches(row.repo, row.number, payload) ||
			read.ids.repositoryID != payload.Base.Repo.ID || read.ids.pullID != payload.ID ||
			read.at.sha != payload.Head.SHA || read.at.base != payload.Base.Ref) {
			t.Errorf("the verified history lost its payload's identity or coordinates: %+v", read)
		}
	}
	payload := r.payload(t)
	payload.Merged, payload.MergedAt = false, nil
	if _, err := newVerifiedHistory(gadgetsRepo, r.h.number, payloadCommitHead(payload), heldIdentity(gadgetsRepo, gadgetsRepo, payload),
		&payload, messagesOfCommits(r.h.history), nil, historyList, headCredit{}); err == nil {
		t.Error("an open payload certified a merged history")
	}
}

func TestAStaleAttributionReadMarksNoEqualKeyProof(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{false, true} {
		t.Run(fmt.Sprintf("superseded %t", superseded), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22602, true)
			storeListedDelivery(t, r, nil)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			rows, err := ListUnreadAttributionPullRequests(r.ctx, r.pool, attributionBackfillRows)
			if err != nil || len(rows) != 1 {
				t.Fatalf("list the unread delivery: %v, %v", rows, err)
			}
			var replaced atomic.Bool
			if superseded {
				r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
					if what == "compare" && page == 2 && replaced.CompareAndSwap(false, true) {
						facts := heldFacts(gadgetsRepo, gadgetsRepo, r.payload(t))
						facts.Title, facts.CommitMessages = r.issues.bystander+": newer metadata", messagesOfCommits(r.h.history)
						inputs := attributionInputsFrom(facts)
						headRepo := gadgetsRepo
						inputs.HeadRepo = &headRepo
						if err := StoreAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number, rows[0].UpdatedAt, inputs, nil); err != nil {
							t.Errorf("store the newer unproved inputs: %v", err)
						}
					}
					return false
				}
			}
			a := NewAttributor()
			if err := NewReconcile(r.pool, r.client, events.NewBroker(), a).reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			if superseded && !replaced.Load() {
				t.Fatal("the read never reached the superseding write")
			}
			if marked := deliveryKeysMarkedAt(t, r, r.h.headSHA()); marked == superseded {
				t.Errorf("whole-history proof present %t after superseded %t read; a skipped input write certifies nothing", marked, superseded)
			}
			for range 2 {
				if _, err := a.AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				want := r.issues.own
				if superseded {
					want = ""
				}
				if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != want {
					t.Errorf("the stored walk credits %q, want %q; a losing read must not qualify newer inputs", row.issue, want)
				}
			}
		})
	}
}

func TestUnprovedHeadCreditWritesInvalidateWholeCertification(t *testing.T) {
	t.Parallel()
	for _, change := range []string{
		"issue_key = issue_key",
		"attribution_source = attribution_source",
		"read_inputs_digest = read_inputs_digest",
		"title = title",
		"commit_keys = commit_keys",
		"pull_repository_id = pull_repository_id",
		"read_via = read_via",
	} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22604, true)
			r.closed(t, "merge")
			var before, after *int16
			if err := r.pool.QueryRow(r.ctx, `select credit_origin from pull_request_heads where repo = $1 and number = $2`,
				gadgetsRepo, r.h.number).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if before == nil || creditOrigin(*before) != creditWhole {
				t.Fatalf("the accepted whole read has certificate %v, want whole-history credit", before)
			}
			if err := r.pool.QueryRow(r.ctx, `update pull_request_heads set `+change+`
				where repo = $1 and number = $2 returning credit_origin`, gadgetsRepo, r.h.number).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != nil {
				t.Fatalf("an unproved same-value write retained certificate %d", *after)
			}
			for range 2 {
				if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				r.wantBothRows(t, "after the unproved write and stored walk", r.issues.own)
			}
		})
	}
}

func TestPartialHistoryCompletionDoesNotReplaceAChangedOrDeletedRow(t *testing.T) {
	t.Parallel()
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted %t", deleted), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22605, true)
			merged := firstSourceMerged
			if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
				Repo: gadgetsRepo, Number: r.h.number, Title: "partial", URL: r.h.url(), Author: "octocat",
				CreatedAt: &merged, MergedAt: &merged, Partial: true,
			}); err != nil {
				t.Fatal(err)
			}
			var changed atomic.Bool
			r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
				if what == "compare" && page == 2 && changed.CompareAndSwap(false, true) {
					if deleted {
						if left, err := DeletePullRequest(r.ctx, r.pool, r.settings, gadgetsRepo, r.h.number, time.Now().Add(time.Hour)); err != nil || left {
							t.Errorf("delete the row during completion: left %t, %v", left, err)
						}
					} else if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
						Repo: gadgetsRepo, Number: r.h.number, Title: "newer complete row", URL: r.h.url(), Author: "octocat",
						CreatedAt: &merged, MergedAt: &merged, IssueKey: &r.issues.bystander,
					}); err != nil {
						t.Error(err)
					}
				}
				return false
			}
			if err := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).reconcilePartialPullRequests(r.ctx); err != nil {
				t.Fatal(err)
			}
			if !changed.Load() {
				t.Fatal("completion did not reach the concurrent row change")
			}
			if deliveryKeysMarkedAt(t, r, r.h.headSHA()) {
				t.Error("a superseded partial completion certified delivery proof")
			}
			n := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.h.number)
			if deleted {
				if n != 0 {
					t.Error("completion recreated the deleted population row")
				}
			} else {
				row, err := ScanPullRequest(r.pool.QueryRow(r.ctx, `select `+PullRequestColumns+`
					from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.h.number))
				if err != nil {
					t.Fatal(err)
				}
				if row.Title != "newer complete row" || creditedTo(row.IssueKey) != r.issues.bystander || row.Partial {
					t.Errorf("completion replaced the newer row: %+v", row)
				}
			}
			if n := count(t, r.ctx, r.pool, `select count(*) from events where type = $1 and payload->>'number' = $2`,
				AttributionEventType, strconv.Itoa(r.h.number)); n != 0 {
				t.Errorf("a superseded completion appended %d attribution events", n)
			}
		})
	}
}

func TestAHistoryApplicationLeavesAnUnidentifiedExistingHeadDue(t *testing.T) {
	t.Parallel()
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("mismatch %t", mismatch), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22606, true)
			seedHistoryHead(t, r, false)
			repositoryID, pullID := int64(0), int64(0)
			if mismatch {
				repositoryID, pullID = testRepositoryID(gadgetsRepo)+1, testPullRequestID(gadgetsRepo, r.h.number)
			}
			if _, err := r.pool.Exec(r.ctx, `update pull_request_heads
				set pull_repository_id = nullif($3::bigint, 0), pull_request_id = nullif($4::bigint, 0)
				where repo = $1 and number = $2`, gadgetsRepo, r.h.number, repositoryID, pullID); err != nil {
				t.Fatal(err)
			}
			storeListedDelivery(t, r, &r.issues.bystander)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			a := NewAttributor()
			if err := NewReconcile(r.pool, r.client, events.NewBroker(), a).reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.read {
				t.Error("the unidentified existing head remained stamped read")
			}
			if deliveryKeysMarkedAt(t, r, r.h.headSHA()) {
				t.Error("an unidentified existing head allowed delivery proof")
			}
			if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != r.issues.bystander || !row.stale {
				t.Errorf("the rejected application changed delivery credit: %+v", row)
			}
			if n := count(t, r.ctx, r.pool, `select count(*) from events where type = $1 and payload->>'number' = $2`,
				AttributionEventType, strconv.Itoa(r.h.number)); n != 0 {
				t.Errorf("the rejected application appended %d attribution events", n)
			}
			if mismatch {
				return
			}
			r.refresh(t)
			if err := NewReconcile(r.pool, r.client, events.NewBroker(), a).reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.wantBothRows(t, "after the authenticated identity refresh", r.issues.own)
		})
	}
}

func TestANewerShortBackfillCorrectsTheHeadUnderMainEventOrdering(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22607, false)
	r.h.history = historyOfLength(r.h.number, 30, func(i int) string {
		if i == 0 {
			return "Work for " + r.issues.own
		}
		return fmt.Sprintf("step %d", i+1)
	})
	r.h.setUpdated("2026-11-28T13:00:00Z")
	r.mainCredit(t, true)
	storeListedDelivery(t, r, &r.issues.own)
	r.h.body = "Dispatch: " + r.issues.bystander
	r.h.setUpdated("2026-11-28T13:30:00Z")
	if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
		t.Fatal(err)
	}
	a := NewAttributor()
	if err := NewReconcile(r.pool, r.client, events.NewBroker(), a).reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := a.AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
			t.Fatal(err)
		}
		r.wantBothRows(t, "after the newer short backfill", r.issues.bystander)
	}
}

func TestANoHeadWholeHistoryMoveIsRecordedOnlyOnce(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22608, true)
	storeListedDelivery(t, r, &r.issues.bystander)
	if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
		t.Fatal(err)
	}
	a, broker := NewAttributor(), events.NewBroker()
	if err := NewReconcile(r.pool, r.client, broker, a).reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatal(err)
	}
	for pass := range 3 {
		if pass > 0 {
			if _, err := a.AttributePullRequests(r.ctx, r.pool, broker, AttributionResolveBatch); err != nil {
				t.Fatal(err)
			}
		}
		if n := count(t, r.ctx, r.pool, `select count(*) from events where type = $1 and payload->>'number' = $2
			and payload->>'from' = $3 and payload->>'to' = $4`,
			AttributionEventType, strconv.Itoa(r.h.number), r.issues.bystander, r.issues.own); n != 2 {
			t.Errorf("pass %d has %d owner-move events, want exactly one on each issue", pass, n)
		}
	}
}

func TestAWholeCertificateUsesTheHeadCoordinatesTheWriteAccepted(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22609, true)
	payload := r.payload(t)
	now := time.Now()
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: r.h.number, HeadSHA: r.h.headSHA(), HeadRef: "topic", BaseRef: "release",
		State:   "open",
		EventAt: payload.UpdatedAt, CheckedAt: &now, AttributionComplete: true, AttributionSource: string(sourceNone),
		PullRepositoryID: payload.Base.Repo.ID, PullRequestID: payload.ID,
	}); err != nil {
		t.Fatal(err)
	}
	read, err := newVerifiedHistory(gadgetsRepo, r.h.number, payloadCommitHead(payload), heldIdentity(gadgetsRepo, gadgetsRepo, payload),
		&payload, messagesOfCommits(r.h.history), nil, historyList, headCredit{})
	if err != nil {
		t.Fatal(err)
	}
	attributed := headAttributionResult{source: string(sourceCommitMessage), issueKey: &r.issues.own,
		complete: true, messages: read.messages, history: read}
	head := headRow(gadgetsRepo, "", payload, attributed, &now)
	head.FromEvent = true
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, head); err != nil {
		t.Fatal(err)
	}
	var base string
	var origin *int16
	if err := r.pool.QueryRow(r.ctx, `select base_ref, credit_origin from pull_request_heads where repo = $1 and number = $2`,
		gadgetsRepo, r.h.number).Scan(&base, &origin); err != nil {
		t.Fatal(err)
	}
	if base != "release" || origin != nil {
		t.Errorf("the ambiguous write stored base %q and certificate %v; want release and no certificate", base, origin)
	}
}

func TestACutCreditReplacementCannotUseAnotherPullsIdentity(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22610, true)
	r.h.setUpdated("2026-11-28T13:00:00Z")
	r.wantCutListStamp(t)
	payload := r.payload(t)
	attributed := headAttributionResult{source: string(sourceCommitMessage), issueKey: &r.issues.own,
		complete: true, messages: messagesOfCommits(r.h.history)}
	now := time.Now()
	head := headRow(gadgetsRepo, "", payload, attributed, &now)
	head.PullRepositoryID++
	head.PullRequestID++
	head.EventAt = new(time.Date(2026, 11, 28, 12, 30, 0, 0, time.UTC))
	written, err := upsertPullRequestHead(r.ctx, r.pool, nil, head)
	if err != nil {
		t.Fatal(err)
	}
	if written.applied {
		t.Error("an older whole-credit write with another immutable identity reported applied")
	}
	if held := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); held.issue != r.issues.bystander {
		t.Errorf("the mismatched whole-credit write replaced the stored owner with %q", held.issue)
	}
}

func TestASameIssueRefreshInvalidatesDeliveryInputsItNoLongerRead(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22611, true)
	const cited = "https://github.com/acme/gadgets/issues/22611"
	r.h.body = "Fixes " + cited
	r.closed(t, "merge")
	r.h.body = ""
	r.h.setUpdated("2026-11-28T13:30:00Z")
	r.refresh(t)
	if _, err := r.pool.Exec(r.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`,
		r.issues.bystander, cited); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
			t.Fatal(err)
		}
		r.wantBothRows(t, "after the removed citation was linked and the stored walk", r.issues.own)
	}
}
