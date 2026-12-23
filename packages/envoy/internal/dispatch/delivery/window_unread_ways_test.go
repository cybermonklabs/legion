package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

type windowUnreadWay struct {
	name        string
	number      int
	checkMode   bool
	prepare     func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI)
	read        func(t *testing.T, r *WindowReconcile) error
	facts       map[string]string
	stored      map[string]string
	again       func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI, id string) map[string]string
	againStored map[string]string
	answer      func(fake *windowTestGitHub, ci *windowTestCI)
}

const windowTestRequestID = "C0C0:1A2B:3C4D5E:6F7A8B:65A1B2C3"

func windowInternalAnswer(id string) string {
	return "Something went wrong while executing your query. Please include `" + id + "` when reporting this issue."
}

const windowInternalStored = "Something went wrong while executing your query."

func windowUnapproved(number int) map[string]any {
	pull := windowTestPull(number, "main")
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
	return pull
}

func withReviewPage(pull map[string]any, page map[string]any) map[string]any {
	pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = page
	return pull
}

func windowMorePages() map[string]any {
	return map[string]any{"hasNextPage": true, "endCursor": "page-0"}
}

func queueEntryOf(number int, group string) map[string]any {
	if number == 0 {
		return map[string]any{"headCommit": map[string]any{"oid": group}, "position": 1, "state": "AWAITING_CHECKS"}
	}
	return queueEntryAt(number, fmt.Sprintf("head-%d", number), group)
}

func queueEntryAt(number int, head, group string) map[string]any {
	return map[string]any{"headCommit": map[string]any{"oid": group}, "position": 1, "state": "AWAITING_CHECKS",
		"pullRequest": map[string]any{"number": number, "headRefOid": head}}
}

func windowCheckOnlyPull(number int, head, commit string, run int64) map[string]any {
	pull := windowUnapproved(number)
	pull["headRefOid"] = head
	if run == 0 {
		pull["approvalCheck"] = approvalCheckAnswer(commit)
		return pull
	}
	pull["approvalCheck"] = approvalCheckAnswer(commit, approvalCheckSuite(windowTestApprovalCheck.AppID, commit, approvalCheckRun(run, "success")))
	return pull
}

func windowApprovalCheckPull(commit string, run int64, conclusion string) map[string]any {
	pull := windowTestPull(7, "main")
	if run == 0 {
		pull["approvalCheck"] = approvalCheckAnswer(commit)
		return pull
	}
	pull["approvalCheck"] = approvalCheckAnswer(commit, approvalCheckSuite(windowTestApprovalCheck.AppID, commit, approvalCheckRun(run, conclusion)))
	return pull
}

func windowNodeRefusedAgain(number int, field string) func(*testing.T, *WindowReconcile, *windowTestGitHub, *windowTestCI, string) map[string]string {
	return func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, id string) map[string]string {
		fake.nodeRefused, fake.refuseInternal, fake.requestID = map[int]string{number: field}, true, id
		answer := "GitHub answered INTERNAL: " + windowInternalAnswer(id)
		return map[string]string{mergewindow.UnreadState: answer, mergewindow.UnreadReviews: answer}
	}
}

var windowNodeRefusedStored = map[string]string{
	mergewindow.UnreadState:   "GitHub answered INTERNAL: " + windowInternalStored,
	mergewindow.UnreadReviews: "GitHub answered INTERNAL: " + windowInternalStored,
}

func windowListNodeRefusedWay() windowUnreadWay {
	const refused = "GitHub answered FORBIDDEN: Resource not accessible by integration"
	return windowUnreadWay{name: "a node of the list GitHub refuses a part of", number: 26,
		prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 26, "main")
			fake.pulls = append(fake.pulls, windowTestPull(26, "main"))
			fake.mu.Unlock()
			err := r.Pass(t.Context())
			fake.mu.Lock()
			if err != nil {
				t.Fatalf("the pass that reads #26: %v", err)
			}
			fake.nodeRefused = map[int]string{26: "latestOpinionatedReviews"}
		},
		facts:       map[string]string{mergewindow.UnreadState: refused, mergewindow.UnreadReviews: refused},
		again:       windowNodeRefusedAgain(26, "latestOpinionatedReviews"),
		againStored: windowNodeRefusedStored,
		answer:      func(fake *windowTestGitHub, _ *windowTestCI) { fake.nodeRefused = nil }}
}

func windowStackRefusedWay() windowUnreadWay {
	return windowUnreadWay{name: "a stack GitHub refuses", number: 22,
		prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 22, "main")
			fake.pulls, fake.stackRefused = []map[string]any{windowTestPull(22, "main"), windowTestPull(7, "main")}, true
		},
		facts: map[string]string{mergewindow.UnreadStack: "GitHub answered FORBIDDEN: Resource not accessible by integration"},
		again: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, id string) map[string]string {
			fake.refuseInternal, fake.requestID = true, id
			return map[string]string{mergewindow.UnreadStack: "GitHub answered INTERNAL: " + windowInternalAnswer(id)}
		},
		againStored: map[string]string{mergewindow.UnreadStack: "GitHub answered INTERNAL: " + windowInternalStored},
		answer:      func(fake *windowTestGitHub, _ *windowTestCI) { fake.stackRefused = false }}
}

func windowDirectNotFoundWay(number int) windowUnreadWay {
	notFound := fmt.Sprintf("GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of %d.", number)
	return windowUnreadWay{name: "a direct read GitHub answers no pull request for", number: number,
		prepare: func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", number, "main")
			recordWindowApproval(t, r, "bob", number, number)
		},
		facts:       map[string]string{mergewindow.UnreadState: notFound, mergewindow.UnreadReviews: notFound},
		again:       windowNodeRefusedAgain(number, "mergeable"),
		againStored: windowNodeRefusedStored,
		answer: func(fake *windowTestGitHub, _ *windowTestCI) {
			fake.direct[number], fake.nodeRefused = windowTestPull(number, "main"), nil
		}}
}

func windowCIRecordWay(hasRow bool, readErr error) windowUnreadWay {
	rows := map[bool]string{false: "without a checks row", true: "with a checks row"}
	way := windowUnreadWay{name: "no CI record of the head " + rows[hasRow], number: 7,
		prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
			if hasRow {
				fake.mu.Unlock()
				err := r.Pass(t.Context())
				fake.mu.Lock()
				if err != nil {
					t.Fatalf("the pass that reads #7's CI record: %v", err)
				}
			}
			ci.set(cistore.State{}, false, readErr)
		},
		facts: map[string]string{mergewindow.UnreadChecks: "no CI record of the head"},
		again: func(_ *testing.T, _ *WindowReconcile, _ *windowTestGitHub, ci *windowTestCI, _ string) map[string]string {
			ci.set(cistore.State{}, false, errors.New("the CI record store did not answer"))
			return map[string]string{mergewindow.UnreadChecks: "the read of its head's CI record failed: the CI record store did not answer"}
		},
		answer: func(_ *windowTestGitHub, ci *windowTestCI) { ci.set(cistore.State{}, true, nil) }}
	if readErr != nil {
		way.name = "a CI record read that fails " + rows[hasRow]
		way.facts = map[string]string{mergewindow.UnreadChecks: "the read of its head's CI record failed: " + readErr.Error()}
		way.again = func(_ *testing.T, _ *WindowReconcile, _ *windowTestGitHub, ci *windowTestCI, _ string) map[string]string {
			ci.set(cistore.State{}, false, nil)
			return map[string]string{mergewindow.UnreadChecks: "no CI record of the head"}
		}
	}
	return way
}

var windowCIRecordUnread = errors.New("the CI record could not be read")

func windowRefreshStoppedWay() windowUnreadWay {
	stopped := func(t *testing.T) context.Context {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		return ctx
	}
	return windowUnreadWay{name: "a refresh that stopped before it read an approval", number: 30,
		prepare: func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 30, "main")
			recordWindowApproval(t, r, "bob", 30, 30)
		},
		read:  func(t *testing.T, r *WindowReconcile) error { return r.Refresh(stopped(t)) },
		facts: map[string]string{mergewindow.UnreadReviews: "the refresh stopped before it read them: context canceled"},
		again: func(_ *testing.T, _ *WindowReconcile, _ *windowTestGitHub, _ *windowTestCI, _ string) map[string]string {
			stopped = func(t *testing.T) context.Context {
				ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				t.Cleanup(cancel)
				return ctx
			}
			return map[string]string{mergewindow.UnreadReviews: "the refresh stopped before it read them: context deadline exceeded"}
		},
		answer: func(fake *windowTestGitHub, _ *windowTestCI) { fake.direct[30] = windowTestPull(30, "main") }}
}

func windowAskedAgain() func(*testing.T, *WindowReconcile, *windowTestGitHub, *windowTestCI, string) map[string]string {
	run := uint64(702)
	return func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI, id string) map[string]string {
		run++
		recordApprovalSettlement(t, t.Context(), r.pool, 7, "head-7", run, "failure")
		fake.directRefused = false
		facts := windowNodeRefusedAgain(7, "mergeable")(t, r, fake, ci, id)
		facts[mergewindow.UnreadApprovalCheck] = "the read of it failed: " + facts[mergewindow.UnreadReviews]
		return facts
	}
}

var windowAskedStored = map[string]string{
	mergewindow.UnreadState:         "GitHub answered INTERNAL: " + windowInternalStored,
	mergewindow.UnreadReviews:       "GitHub answered INTERNAL: " + windowInternalStored,
	mergewindow.UnreadApprovalCheck: "the read of it failed: GitHub answered INTERNAL: " + windowInternalStored,
}

func windowQueuedPass(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
	t.Helper()
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 25, "main")
	fake.direct[25] = windowUnapproved(25)
	fake.queue = []any{queueEntryOf(25, "group-25")}
	fake.mu.Unlock()
	defer fake.mu.Lock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass that reads #25 queued: %v", err)
	}
}

func windowDequeued(fake *windowTestGitHub, _ *windowTestCI) {
	fake.queue, fake.queueRefused = nil, false
}

func windowQueueRefusedWay() windowUnreadWay {
	return windowUnreadWay{name: "a read of the merge queue GitHub refuses", number: 25,
		prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			windowQueuedPass(t, r, fake)
			fake.queueRefused, fake.requestID = true, windowTestRequestID
		},
		facts:  map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: " + windowInternalAnswer(windowTestRequestID)},
		stored: map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: " + windowInternalStored},
		again: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, _ string) map[string]string {
			fake.queueRefused, fake.queue = false, []any{queueEntryOf(0, "group-unnamed")}
			return map[string]string{mergewindow.UnreadQueue: windowQueueEntryUnnamed}
		},
		answer: windowDequeued}
}

func windowApprovalCheckElsewhereWay() windowUnreadWay {
	return windowUnreadWay{name: "an approval check GitHub answers at another commit", number: 7, checkMode: true,
		prepare: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			fake.pulls = []map[string]any{windowApprovalCheckPull("other-7", 0, "")}
		},
		facts: map[string]string{mergewindow.UnreadApprovalCheck: "GitHub answered other-7 as the last commit of its head branch, not its head head-7"},
		again: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, id string) map[string]string {
			fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
			fake.approvalCheckRefused, fake.refuseInternal, fake.requestID = true, true, id
			return map[string]string{mergewindow.UnreadApprovalCheck: "GitHub answered INTERNAL: " + windowInternalAnswer(id)}
		},
		againStored: map[string]string{mergewindow.UnreadApprovalCheck: "GitHub answered INTERNAL: " + windowInternalStored},
		answer: func(fake *windowTestGitHub, _ *windowTestCI) {
			fake.pulls, fake.approvalCheckRefused = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}, false
		}}
}

func windowUnreadWays() []windowUnreadWay {
	listed := func(pull map[string]any) func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
		return func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 20, "main")
			fake.pulls = append(fake.pulls, pull)
		}
	}
	pageRefused := func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, id string) map[string]string {
		fake.reviewsPastBound, fake.reviewsGone = false, false
		fake.reviewsRefused, fake.refuseInternal, fake.requestID = true, true, id
		fake.pulls = []map[string]any{windowTestPull(7, "main"), withReviewPage(windowTestPull(20, "main"), windowMorePages())}
		return map[string]string{mergewindow.UnreadReviews: "the read of page 2 of its reviews failed: window GraphQL INTERNAL: " + windowInternalAnswer(id)}
	}
	pageRefusedStored := map[string]string{mergewindow.UnreadReviews: "the read of page 2 of its reviews failed: window GraphQL INTERNAL: " + windowInternalStored}
	answered := func(fake *windowTestGitHub, _ *windowTestCI) {
		fake.reviewsPastBound, fake.reviewsRefused, fake.reviewsGone = false, false, false
		fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(20, "main")}
	}
	checkRead := func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
		fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}
		fake.mu.Unlock()
		defer fake.mu.Lock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("the pass that reads run 701: %v", err)
		}
		recordApprovalSettlement(t, t.Context(), r.pool, 7, "head-7", 702, "failure")
	}
	checkAnswered := func(fake *windowTestGitHub, _ *windowTestCI) {
		fake.directRefused, fake.reviewsRefused, fake.nodeRefused = false, false, nil
		fake.pulls = []map[string]any{windowApprovalCheckPull("head-7", 702, "failure")}
		pull19 := windowTestPull(19, "main")
		pull19["approvalCheck"] = approvalCheckAnswer("head-19")
		fake.direct[19] = pull19
	}
	notFound7 := "GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of 7."
	return []windowUnreadWay{
		{name: "a page of its reviews past the bound", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), windowMorePages()))(t, r, fake, ci)
				fake.reviewsPastBound = true
			},
			facts: map[string]string{mergewindow.UnreadReviews: "GitHub answered more than 10 pages of its reviews, the most one read takes"},
			again: pageRefused, againStored: pageRefusedStored, answer: answered},
		{name: "a page of its reviews GitHub refuses", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), windowMorePages()))(t, r, fake, ci)
				fake.reviewsRefused = true
			},
			facts: map[string]string{mergewindow.UnreadReviews: "the read of page 2 of its reviews failed: window GraphQL FORBIDDEN: Resource not accessible by integration"},
			again: pageRefused, againStored: pageRefusedStored, answer: answered},
		{name: "a page of its reviews GitHub answers no pull request for", number: 20,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				listed(withReviewPage(windowTestPull(20, "main"), windowMorePages()))(t, r, fake, ci)
				fake.reviewsGone = true
			},
			facts: map[string]string{mergewindow.UnreadReviews: "GitHub answered no pull request for page 2 of its reviews"},
			again: pageRefused, againStored: pageRefusedStored, answer: answered},
		{name: "a page of its reviews whose cursor does not advance", number: 20,
			prepare: listed(withReviewPage(windowTestPull(20, "main"), map[string]any{"hasNextPage": true})),
			facts:   map[string]string{mergewindow.UnreadReviews: "GitHub answered page 1 of its reviews: a page cursor did not advance"},
			again:   pageRefused, againStored: pageRefusedStored, answer: answered},
		windowDirectNotFoundWay(21),
		windowListNodeRefusedWay(),
		{name: "a direct read GitHub answers null for with no error", number: 23,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 23, "main")
				recordWindowApproval(t, r, "bob", 23, 23)
				fake.direct[23] = nil
			},
			facts: map[string]string{
				mergewindow.UnreadState:   "GitHub answered no pull request",
				mergewindow.UnreadReviews: "GitHub answered no pull request",
			},
			again: windowNodeRefusedAgain(23, "mergeable"), againStored: windowNodeRefusedStored,
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.direct[23], fake.nodeRefused = windowTestPull(23, "main"), nil
			}},
		windowStackRefusedWay(),
		{name: "a stack with no trunk", number: 22,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 22, "main")
				pull := windowTestPull(22, "main")
				pull["stack"] = map[string]any{"number": 3}
				fake.pulls = append(fake.pulls, pull)
			},
			facts: map[string]string{mergewindow.UnreadStack: "GitHub answered a stack with no number or trunk"},
			again: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, _ string) map[string]string {
				fake.pulls, fake.stackRefused = []map[string]any{windowTestPull(22, "main"), windowTestPull(7, "main")}, true
				return map[string]string{mergewindow.UnreadStack: "GitHub answered FORBIDDEN: Resource not accessible by integration"}
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls, fake.stackRefused = []map[string]any{windowTestPull(7, "main"), windowTestPull(22, "main")}, false
			}},
		windowApprovalCheckElsewhereWay(),
		{name: "a part of its approval check GitHub refuses", number: 7, checkMode: true,
			prepare: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls, fake.approvalCheckRefused = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}, true
			},
			facts: map[string]string{mergewindow.UnreadApprovalCheck: "GitHub answered FORBIDDEN: Resource not accessible by integration"},
			again: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, _ string) map[string]string {
				fake.pulls, fake.approvalCheckRefused = []map[string]any{windowApprovalCheckPull("other-7", 0, "")}, false
				return map[string]string{mergewindow.UnreadApprovalCheck: "GitHub answered other-7 as the last commit of its head branch, not its head head-7"}
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.pulls, fake.approvalCheckRefused = []map[string]any{windowApprovalCheckPull("head-7", 701, "success")}, false
			}},
		windowQueueRefusedWay(),
		{name: "an entry of the merge queue that names no pull request", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				windowQueuedPass(t, r, fake)
				fake.queue = []any{queueEntryOf(0, "group-unnamed")}
			},
			facts: map[string]string{mergewindow.UnreadQueue: windowQueueEntryUnnamed},
			again: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, id string) map[string]string {
				fake.queueRefused, fake.requestID = true, id
				return map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: " + windowInternalAnswer(id)}
			},
			againStored: map[string]string{mergewindow.UnreadQueue: "the read of the merge queue failed: window GraphQL INTERNAL: " + windowInternalStored},
			answer:      windowDequeued},
		{name: "a refused repair while the head row and facts disagree", number: 44,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedRankedWindowPair(t, t.Context(), r.pool, 44, 45, "main")
				fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
				fake.restForbidden = true
			},
			facts: map[string]string{mergewindow.UnreadState: "the read of its head row failed: fetch acme/widgets PR #44: the GitHub App cannot read the repository: acme/widgets: status 403: {\"message\":\"Resource not accessible by integration\"}\n"},
			again: func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, _ string) map[string]string {
				fake.restForbidden = false
				delete(fake.rest, 44)
				return map[string]string{mergewindow.UnreadState: "the read of its head row failed: fetch acme/widgets PR #44: pull request not found or gone: status 404: {\"message\":\"Not Found\"}\n"}
			},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.restForbidden = false
				fake.rest[44] = windowRESTPullAt(44, "LINK-1: the work", "main", "head-44b")
			}},
		windowCIRecordWay(false, nil),
		windowCIRecordWay(true, nil),
		windowCIRecordWay(false, windowCIRecordUnread),
		windowCIRecordWay(true, windowCIRecordUnread),
		windowRefreshStoppedWay(),
		{name: "a refresh's read of an approval check a settlement asked for that fails", number: 7, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				checkRead(t, r, fake)
				fake.direct[7], fake.directRefused = windowApprovalCheckPull("head-7", 702, "failure"), true
			},
			read: func(t *testing.T, r *WindowReconcile) error { return r.Refresh(t.Context()) },
			facts: map[string]string{
				mergewindow.UnreadReviews:       "window GraphQL INTERNAL: " + windowInternalStored,
				mergewindow.UnreadApprovalCheck: "the read of it failed: window GraphQL INTERNAL: " + windowInternalStored,
			},
			again: windowAskedAgain(), againStored: windowAskedStored, answer: checkAnswered},
		{name: "a refresh's read of an approval check a settlement asked for, beside a pull request whose read fails", number: 7, checkMode: true,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				checkRead(t, r, fake)
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 19, "main")
				recordWindowApproval(t, r, "bob", 19, 19)
				delete(fake.direct, 7)
				fake.direct[19], fake.reviewsRefused = withReviewPage(windowTestPull(19, "main"), windowMorePages()), true
			},
			read: func(t *testing.T, r *WindowReconcile) error { return r.Refresh(t.Context()) },
			facts: map[string]string{
				mergewindow.UnreadState:         notFound7,
				mergewindow.UnreadReviews:       notFound7,
				mergewindow.UnreadApprovalCheck: "the read of it failed: " + notFound7,
			},
			again: windowAskedAgain(), againStored: windowAskedStored, answer: checkAnswered},
	}
}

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

func (w windowUnreadWay) leave(t *testing.T, r *WindowReconcile) {
	t.Helper()
	read := w.read
	if read == nil {
		read = func(t *testing.T, r *WindowReconcile) error { return r.Pass(t.Context()) }
	}
	_ = read(t, r)
}

func windowOpenPullOf(t *testing.T, r *WindowReconcile, n int) WindowPullRequest {
	t.Helper()
	all, err := readWindowPullRequests(t.Context(), r.pool, windowPullRequests, "acme/widgets")
	if err != nil {
		t.Fatalf("read the open pull requests: %v", err)
	}
	for _, p := range all {
		if p.Head.Number == n {
			return p
		}
	}
	t.Fatalf("acme/widgets has no open #%d", n)
	return WindowPullRequest{}
}

func windowOpenFactsOf(t *testing.T, r *WindowReconcile, n int) *WindowFacts {
	t.Helper()
	return windowOpenPullOf(t, r, n).Facts
}

var windowGitHubFacts = []string{mergewindow.UnreadState, mergewindow.UnreadReviews, mergewindow.UnreadStack,
	mergewindow.UnreadQueue, mergewindow.UnreadApprovalCheck}

func windowReadinessOf(t *testing.T, r *WindowReconcile, number int) mergewindow.Readiness {
	t.Helper()
	return mergewindow.Ready(windowPullRequest(windowFactsOf(t, r, number)), nil, mergewindow.ApprovalCheck{})
}

func storedUnreadCause(t *testing.T, r *WindowReconcile, number int, key string) *string {
	t.Helper()
	var cause *string
	if err := r.pool.QueryRow(t.Context(), `
		select unread_causes->>$2 from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number, key).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	return cause
}

// storeWindowCause stores cause as the answer of pull request number's fact, which is unread, as a
// build before this one could have stored GitHub's text.
func storeWindowCause(t *testing.T, r *WindowReconcile, number int, fact, cause string) {
	t.Helper()
	tag, err := r.pool.Exec(t.Context(), `
		update pull_request_window_facts set unread_causes = jsonb_set(coalesce(unread_causes, '{}'), array[$2::text], to_jsonb($3::text))
		where repo = 'acme/widgets' and number = $1 and $2::text = any(unread)`, number, fact, cause)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the answer of #%d's %s: %d rows, %v", number, fact, tag.RowsAffected(), err)
	}
}

// windowSnapshotOf is acme/widgets as the evaluator loads it now (Attributor.LoadWindowSnapshot).
func windowSnapshotOf(t *testing.T, r *WindowReconcile) mergewindow.Snapshot {
	t.Helper()
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool))
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	return s
}

// requireWindowInput fails t unless after, a snapshot the evaluator loaded, is before with the
// answer of pull request number's fact set to cause, or before itself where cause is "". The
// evaluator judges a repository again only where the input it hashes, the snapshot's JSON
// (fingerprintOf), changes.
func requireWindowInput(t *testing.T, step string, before, after mergewindow.Snapshot, number int, fact, cause string) {
	t.Helper()
	if cause != "" {
		before.PullRequests = slices.Clone(before.PullRequests)
		for i := range before.PullRequests {
			if p := &before.PullRequests[i]; p.Number == number {
				p.UnreadCauses = maps.Clone(p.UnreadCauses)
				if p.UnreadCauses == nil {
					p.UnreadCauses = map[string]string{}
				}
				p.UnreadCauses[fact] = cause
			}
		}
	}
	want, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("%s: the evaluator loads %s, want %s", step, got, want)
	}
}

// requireJudgedOn fails t unless the evaluator judges pull request number Not judged on an unread
// fact whose words begin with fact, with cause as the answer of the read that left it unread
// (PullRequestVerdict.Causes; the check run's line prints a cause with each line break a space).
func requireJudgedOn(t *testing.T, r *WindowReconcile, number int, fact, cause string) {
	t.Helper()
	for _, v := range windowEvaluationBy(t, t.Context(), r.pool, windowAttributor()).Heads {
		for _, p := range v.PullRequests {
			if p.Number != number {
				continue
			}
			if p.Kind != mergewindow.NotJudged || !slices.ContainsFunc(p.Unread, func(named string) bool {
				return strings.HasPrefix(named, fact) && p.Causes[named] == cause
			}) {
				t.Errorf("the window judges #%d as kind %d, unread %q for %q; want it Not judged on %s for %q", number, p.Kind, p.Unread, p.Causes, fact, cause)
			}
			return
		}
	}
	t.Errorf("the window judges no head of #%d", number)
}

const failedWindowChecksRead = "the read of its head's CI record failed: the CI record could not be read"

func windowValue[T any](p *T) any {
	if p == nil {
		return "none"
	}
	return *p
}

func windowUnreadLines(t *testing.T, logs *logtest.Buffer, number int) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
		if line["level"] == "WARN" && line["repo"] == "acme/widgets" && line["number"] == float64(number) {
			lines = append(lines, line)
		}
	}
	return lines
}
