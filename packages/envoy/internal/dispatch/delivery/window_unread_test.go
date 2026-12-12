package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

// windowUnreadWay is one way a read of the window reconcile leaves facts of acme/widgets#number
// unread. prepare sets GitHub, the CI record and the store up for it, and runs any read it needs
// first; read runs the read that leaves the facts unread, a complete pass where it is nil; facts is
// each fact that read leaves unread with the whole answer that leaves it so, and stored, where it is
// set, the answer as the facts row keeps it; answer has GitHub and the CI record answer every read.
type windowUnreadWay struct {
	name      string
	number    int
	checkMode bool
	prepare   func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI)
	read      func(t *testing.T, r *WindowReconcile) error
	facts     map[string]string
	stored    map[string]string
	answer    func(fake *windowTestGitHub, ci *windowTestCI)
}

// windowTestRequestID is the request id the fake's INTERNAL refusals quote where a way sets it.
const windowTestRequestID = "C0C0:1A2B:3C4D5E:6F7A8B:65A1B2C3"

// windowUnapproved is windowTestPull with no review at all.
func windowUnapproved(number int) map[string]any {
	pull := windowTestPull(number, "main")
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
	return pull
}

// withReviewPage is pull with page as the page info of the first page of its reviews.
func withReviewPage(pull map[string]any, page map[string]any) map[string]any {
	pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = page
	return pull
}

// queueEntryOf is an entry of the merge queue at group naming pull request number at its head,
// or naming no pull request where number is 0.
func queueEntryOf(number int, group string) map[string]any {
	entry := map[string]any{"headCommit": map[string]any{"oid": group}, "position": 1, "state": "AWAITING_CHECKS"}
	if number != 0 {
		entry["pullRequest"] = map[string]any{"number": number, "headRefOid": fmt.Sprintf("head-%d", number)}
	}
	return entry
}

// windowApprovalCheckPull is #7 approved at head-7, whose head branch's last commit is commit, with
// a run of the approval check by its App there where run is not 0.
func windowApprovalCheckPull(commit string, run int64, conclusion string) map[string]any {
	pull := windowTestPull(7, "main")
	if run == 0 {
		pull["approvalCheck"] = approvalCheckAnswer(commit)
		return pull
	}
	pull["approvalCheck"] = approvalCheckAnswer(commit, approvalCheckSuite(windowTestApprovalCheck.AppID, commit, approvalCheckRun(run, conclusion)))
	return pull
}

// windowUnreadWays is each way a read of the window reconcile leaves a fact of a pull request
// unread: the pull request holds an approval or a queue place, and is left out of GitHub's list
// where the way is a direct read's.
func windowUnreadWays() []windowUnreadWay {
	listed := func(pull map[string]any) func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
		return func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 20, "main")
			fake.pulls = append(fake.pulls, pull)
		}
	}
	answered := func(fake *windowTestGitHub, _ *windowTestCI) {
		fake.reviewsPastBound, fake.reviewsRefused, fake.reviewsGone = false, false, false
		fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(20, "main")}
	}
	morePages := map[string]any{"hasNextPage": true, "endCursor": "page-0"}
	queued := func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 25, "main")
		fake.direct[25] = windowUnapproved(25)
		fake.queue = []any{queueEntryOf(25, "group-25")}
		fake.mu.Unlock()
		defer fake.mu.Lock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("the pass that reads #25 queued: %v", err)
		}
	}
	dequeued := func(fake *windowTestGitHub, _ *windowTestCI) { fake.queue, fake.queueRefused = nil, false }
	return []windowUnreadWay{
		{name: "a page of its reviews past the bound", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), morePages))(t, r, fake, ci)
				fake.reviewsPastBound = true
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "GitHub answered more than 10 pages of its reviews, the most one read takes"},
			answer: answered},
		{name: "a page of its reviews GitHub refuses", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), morePages))(t, r, fake, ci)
				fake.reviewsRefused = true
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "the read of page 2 of its reviews failed: window GraphQL FORBIDDEN: Resource not accessible by integration"},
			answer: answered},
		{name: "a page of its reviews GitHub answers no pull request for", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), morePages))(t, r, fake, ci)
				fake.reviewsGone = true
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "GitHub answered no pull request for page 2 of its reviews"},
			answer: answered},
		{name: "a page of its reviews whose cursor does not advance", number: 20,
			prepare: listed(withReviewPage(windowTestPull(20, "main"), map[string]any{"hasNextPage": true})),
			facts:   map[string]string{mergewindow.UnreadReviews: "GitHub answered page 1 of its reviews: a page cursor did not advance"},
			answer:  answered},
		{name: "a direct read GitHub answers no pull request for", number: 21,
			prepare: func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 21, "main")
				recordWindowApproval(t, r, "bob", 21, 21)
			},
			facts: map[string]string{
				mergewindow.UnreadState:   "GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of 21.",
				mergewindow.UnreadReviews: "GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of 21.",
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.direct[21] = windowTestPull(21, "main") }},
		{name: "a stack GitHub refuses", number: 22,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 22, "main")
				fake.pulls, fake.stackRefused = []map[string]any{windowTestPull(22, "main"), windowTestPull(7, "main")}, true
			},
			facts:  map[string]string{mergewindow.UnreadStack: "GitHub answered FORBIDDEN: Resource not accessible by integration"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.stackRefused = false }},
		{name: "a stack with no trunk", number: 22,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 22, "main")
				pull := windowTestPull(22, "main")
				pull["stack"] = map[string]any{"number": 3}
				fake.pulls = append(fake.pulls, pull)
			},
			facts: map[string]string{mergewindow.UnreadStack: "GitHub answered a stack with no number or trunk"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(22, "main")}
			}},
		{name: "an approval check GitHub answers at another commit", number: 7, checkMode: true,
			prepare: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowApprovalCheckPull("other-7", 0, "")}
			},
			facts: map[string]string{mergewindow.UnreadApprovalCheck: "GitHub answered other-7 as the last commit of its head branch, not its head head-7"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
			}},
		{name: "a read of the merge queue GitHub refuses", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				queued(t, r, fake)
				fake.queueRefused, fake.requestID = true, windowTestRequestID
			},
			facts: map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: Something went wrong while executing your query. " +
				"Please include `" + windowTestRequestID + "` when reporting this issue."},
			stored: map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: Something went wrong while executing your query."},
			answer: dequeued},
		{name: "an entry of the merge queue that names no pull request", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				queued(t, r, fake)
				fake.queue = []any{queueEntryOf(0, "group-unnamed")}
			},
			facts:  map[string]string{mergewindow.UnreadQueue: "GitHub answered an entry of the merge queue with no pull request"},
			answer: dequeued},
		{name: "a read of its head's CI record that fails", number: 7,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				fake.mu.Unlock()
				defer fake.mu.Lock()
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("the pass that reads #7's CI record: %v", err)
				}
				ci.set(cistore.State{}, false, errors.New("the CI record could not be read"))
			},
			facts:  map[string]string{mergewindow.UnreadChecks: "the read of its head's CI record failed: the CI record could not be read"},
			answer: func(_ *windowTestGitHub, ci *windowTestCI) { ci.set(cistore.State{}, true, nil) }},
		{name: "a refresh that stopped before it read an approval", number: 30,
			prepare: func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 30, "main")
				recordWindowApproval(t, r, "bob", 30, 30)
			},
			read: func(t *testing.T, r *WindowReconcile) error {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				return r.Refresh(ctx)
			},
			facts:  map[string]string{mergewindow.UnreadReviews: "the refresh stopped before it read them: context canceled"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.direct[30] = windowTestPull(30, "main") }},
		{name: "a refresh's read of an approval check a settlement asked for that fails", number: 7, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
				fake.mu.Unlock()
				defer fake.mu.Lock()
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("the pass that reads run 701: %v", err)
				}
				recordApprovalSettlement(t, t.Context(), r.pool, 7, "head-7", 702, "failure")
				fake.mu.Lock()
				fake.direct[7], fake.directRefused = windowApprovalCheckPull("head-7", 702, "failure"), true
				fake.mu.Unlock()
			},
			read: func(t *testing.T, r *WindowReconcile) error { return r.Refresh(t.Context()) },
			facts: map[string]string{
				mergewindow.UnreadReviews:       "window GraphQL INTERNAL: Something went wrong while executing your query.",
				mergewindow.UnreadApprovalCheck: "the read of it failed: window GraphQL INTERNAL: Something went wrong while executing your query.",
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.directRefused = false
				fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 702, "failure")}
			}},
	}
}

// start is the way's reconcile after prepare, with its log in logs from then on.
func (w windowUnreadWay) start(t *testing.T) (*WindowReconcile, *windowTestGitHub, *windowTestCI, *logtest.Buffer) {
	t.Helper()
	var r *WindowReconcile
	var fake *windowTestGitHub
	var ci *windowTestCI
	if w.checkMode {
		r, fake = newApprovalCheckReconcile(t)
		ci = r.ci.(*windowTestCI)
	} else {
		ci = &windowTestCI{present: true}
		r, fake = newWindowTestReconcile(t, ci)
	}
	fake.mu.Lock()
	w.prepare(t, r, fake, ci)
	fake.mu.Unlock()
	logs := &logtest.Buffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return r, fake, ci, logs
}

// leave runs the way's read, which leaves its facts unread; a read that fails is one of the ways.
func (w windowUnreadWay) leave(t *testing.T, r *WindowReconcile) {
	t.Helper()
	read := w.read
	if read == nil {
		read = func(t *testing.T, r *WindowReconcile) error { return r.Pass(t.Context()) }
	}
	_ = read(t, r)
}

// windowOpenFactsOf is the facts of open pull request #n of acme/widgets, whether or not it is a
// subject of the window: a dequeued pull request with no approval is read and answered, and then
// is none.
func windowOpenFactsOf(t *testing.T, r *WindowReconcile, n int) *WindowFacts {
	t.Helper()
	all, err := readWindowPullRequests(t.Context(), r.pool, windowPullRequests, "acme/widgets")
	if err != nil {
		t.Fatalf("read the open pull requests: %v", err)
	}
	for _, p := range all {
		if p.Head.Number == n {
			return p.Facts
		}
	}
	t.Fatalf("acme/widgets has no open #%d", n)
	return nil
}

// windowGitHubFacts is every fact of a pull request a complete pass reads from GitHub.
var windowGitHubFacts = []string{mergewindow.UnreadState, mergewindow.UnreadReviews, mergewindow.UnreadStack,
	mergewindow.UnreadQueue, mergewindow.UnreadApprovalCheck}

// Each way a read of the reconcile leaves a fact of a pull request unread records the answer that
// left it so with the name of the fact, where the loader gives it to the window beside the fact,
// and writes one WARN line for the pull request with the repository, the number and, under unread,
// each fact with the whole answer. The facts row keeps an answer without the request id GitHub asks
// to be quoted, so one failure at each pass stores one text. The next complete pass, whose reads
// GitHub answers, takes each fact and its answer away. Negative controls: a mark written with no
// answer, as main writes each, fails its row at the stored answer; an answer stored against another
// fact fails it at that fact; a mark with no WARN line fails it at the log.
func TestWindowReconcileRecordsAndLogsEachUnreadCause(t *testing.T) {
	t.Parallel()
	for _, way := range windowUnreadWays() {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			r, fake, ci, logs := way.start(t)
			way.leave(t, r)
			facts := windowOpenFactsOf(t, r, way.number)
			if facts == nil {
				t.Fatalf("#%d has no facts after the read", way.number)
			}
			for fact, answer := range way.facts {
				stored := answer
				if s, ok := way.stored[fact]; ok {
					stored = s
				}
				if !slices.Contains(facts.Unread, fact) || facts.UnreadCauses[fact] != stored {
					t.Errorf("#%d's %s after the read: unread %v, answer %q; want it unread for %q", way.number, fact, facts.Unread, facts.UnreadCauses[fact], stored)
				}
			}
			for fact := range facts.UnreadCauses {
				if _, ok := way.facts[fact]; !ok {
					t.Errorf("#%d holds an answer for %s, which the read did not leave unread: %v", way.number, fact, facts.UnreadCauses)
				}
			}
			var lines []map[string]any
			for _, line := range logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
				if line["level"] == "WARN" && line["repo"] == "acme/widgets" && line["number"] == float64(way.number) {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 {
				t.Fatalf("the read logged #%d %d times, want once: %s", way.number, len(lines), logs.String())
			}
			unread, _ := lines[0]["unread"].(map[string]any)
			for fact, answer := range way.facts {
				if unread[fact] != answer {
					t.Errorf("the log's answer for #%d's %s = %v, want %q", way.number, fact, unread[fact], answer)
				}
			}

			fake.mu.Lock()
			way.answer(fake, ci)
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the pass whose reads GitHub answers: %v", err)
			}
			after := windowOpenFactsOf(t, r, way.number)
			for fact := range way.facts {
				if slices.Contains(after.Unread, fact) || after.UnreadCauses[fact] != "" {
					t.Errorf("#%d's %s after the pass that answers it: unread %v, answers %v; want it read with no answer", way.number, fact, after.Unread, after.UnreadCauses)
				}
			}
		})
	}
}

// A complete pass whose reads GitHub answers reads again each fact of an open pull request that an
// earlier read left unread, with no event between, so no open pull request holds such a fact after
// it. Each row starts with one way's mark (windowUnreadWays) on a pull request that holds an
// approval or a queue place, left out of GitHub's list where the way is a direct read's. Beside
// them: the unread reviews of a pull request that holds neither, which the retained reads take
// by that mark alone; and a pull request whose list read, or whose direct read in the same batch,
// fails in that pass, which leaves the others to be read. Negative controls: dropping the arm of
// unread reviews from the retained reads fails the row of a pull request with neither; a pass that
// returns at a listed read's failure, or a direct read that stops at one pull request's failure,
// fails its neighbour's row.
func TestWindowReconcilePassReadsEachUnreadFactAgain(t *testing.T) {
	t.Parallel()
	type row struct {
		windowUnreadWay
		failing int // a pull request whose read fails in the pass that answers the others
	}
	var rows []row
	for _, way := range windowUnreadWays() {
		rows = append(rows, row{windowUnreadWay: way})
	}
	ways := windowUnreadWays()
	direct := ways[slices.IndexFunc(ways, func(w windowUnreadWay) bool { return w.name == "a direct read GitHub answers no pull request for" })]
	rows = append(rows,
		row{windowUnreadWay: windowUnreadWay{name: "the unread reviews of a pull request with no approval and no queue place", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 20, "main")
				fake.pulls = append(fake.pulls, withReviewPage(windowUnapproved(20), map[string]any{"hasNextPage": true, "endCursor": "page-0"}))
				fake.reviewsRefused = true
			},
			facts: map[string]string{mergewindow.UnreadReviews: ""},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.reviewsRefused = false
				fake.pulls, fake.direct[20] = []map[string]any{windowTestPull(7, "main")}, windowUnapproved(20)
			}}},
		row{windowUnreadWay: windowUnreadWay{name: "a direct read's pull request beside a listed one whose read fails", number: 21,
			prepare: direct.prepare, facts: direct.facts,
			answer: func(fake *windowTestGitHub, ci *windowTestCI) {
				direct.answer(fake, ci)
				fake.pulls = append(fake.pulls, withReviewPage(windowTestPull(26, "main"), map[string]any{"hasNextPage": true, "endCursor": "page-0"}))
				fake.reviewsRefused = true
			}}, failing: 26},
		row{windowUnreadWay: windowUnreadWay{name: "a direct read's pull request after one in its batch whose read fails", number: 21,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				direct.prepare(t, r, fake, ci)
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 19, "main")
				recordWindowApproval(t, r, "bob", 19, 19)
			},
			facts: direct.facts,
			answer: func(fake *windowTestGitHub, ci *windowTestCI) {
				direct.answer(fake, ci)
				fake.direct[19] = withReviewPage(windowTestPull(19, "main"), map[string]any{"hasNextPage": true, "endCursor": "page-0"})
				fake.reviewsRefused = true
			}}, failing: 19},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, ci, _ := row.start(t)
			row.leave(t, r)
			if before := windowFactsOf(t, r, row.number).Facts; before == nil || !slices.ContainsFunc(slices.Collect(maps.Keys(row.facts)), func(fact string) bool {
				return slices.Contains(before.Unread, fact)
			}) {
				t.Fatalf("#%d before the pass = %+v, want its facts %v unread", row.number, before, slices.Collect(maps.Keys(row.facts)))
			}
			fake.mu.Lock()
			row.answer(fake, ci)
			fake.mu.Unlock()
			err := r.Pass(t.Context())
			if (err != nil) != (row.failing != 0) {
				t.Fatalf("the pass whose reads GitHub answers = %v; want an error only for #%d's read", err, row.failing)
			}
			read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range read.PullRequests {
				if p.Head.Number == row.failing || p.Facts == nil {
					continue
				}
				if unread := slices.DeleteFunc(slices.Clone(p.Facts.Unread), func(fact string) bool {
					return !slices.Contains(windowGitHubFacts, fact)
				}); len(unread) > 0 {
					t.Errorf("#%d after the pass that answers every read = %v unread (%v), want none", p.Head.Number, unread, p.Facts.UnreadCauses)
				}
			}
		})
	}
}
