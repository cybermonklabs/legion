package delivery

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

// windowUnreadWay is one way a read of the window reconcile leaves facts of acme/widgets#number
// unread. prepare sets GitHub, the CI record and the store up for it, and runs any read it needs
// first; facts is each fact the pass leaves unread with the whole answer that leaves it so, and
// stored, where set, the answer as the facts row keeps it. answer lets the next pass read the fact.
//
// again has the way's read fail once more for another reason: it sets GitHub, the CI record and
// the store up for that failure, GitHub's answer quoting request id id where an answer of that
// failure quotes one, and answers each fact that read leaves unread with its whole answer.
// againStored is that answer as the facts row keeps it, whatever the id, where it is not the whole
// answer.
type windowUnreadWay struct {
	name        string
	number      int
	prepare     func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI)
	facts       map[string]string
	stored      map[string]string
	again       func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI, id string) map[string]string
	againStored map[string]string
	answer      func(fake *windowTestGitHub, ci *windowTestCI)
}

// windowTestRequestID is the request id the fake's INTERNAL refusals quote where a way sets it.
const windowTestRequestID = "C0C0:1A2B:3C4D5E:6F7A8B:65A1B2C3"

// windowInternalAnswer is GitHub's INTERNAL message quoting request id id, as the fake answers it
// (windowTestGitHub.internal).
func windowInternalAnswer(id string) string {
	return "Something went wrong while executing your query. Please include `" + id + "` when reporting this issue."
}

// windowInternalStored is GitHub's INTERNAL message as a facts row keeps it, with no request id.
const windowInternalStored = "Something went wrong while executing your query."

// windowUnapproved represents a pull request GitHub says needs a review.
func windowUnapproved(number int) map[string]any {
	pull := windowTestPull(number, "main")
	pull["reviewDecision"] = "REVIEW_REQUIRED"
	return pull
}

// queueEntryOf is an entry of the merge queue at group naming pull request number at its head,
// or naming no pull request where number is 0.
func queueEntryOf(number int, group string) map[string]any {
	if number == 0 {
		return map[string]any{"headCommit": map[string]any{"oid": group}, "position": 1, "state": "AWAITING_CHECKS"}
	}
	return queueEntryAt(number, fmt.Sprintf("head-%d", number), group)
}

// queueEntryAt is an entry of the merge queue at group naming pull request number at head.
func queueEntryAt(number int, head, group string) map[string]any {
	return map[string]any{"headCommit": map[string]any{"oid": group}, "position": 1, "state": "AWAITING_CHECKS",
		"pullRequest": map[string]any{"number": number, "headRefOid": head}}
}

// seedObservedWindowPulls records GitHub observations through the readiness reader. A conflict
// lets it report the review decision without needing check evidence. The fake is locked on entry.
func seedObservedWindowPulls(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, review any, numbers ...int) {
	t.Helper()
	pulls := make(map[int]map[string]any, len(numbers))
	for _, number := range numbers {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", number, "main")
		pull := windowTestPull(number, "main")
		pull["reviewDecision"], pull["mergeable"] = review, "CONFLICTING"
		pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
		pulls[number] = pull
	}
	prior := fake.direct
	fake.direct = pulls
	fake.readinessRepos = map[string]bool{"acme/widgets": true}
	fake.mu.Unlock()
	defer func() {
		fake.mu.Lock()
		fake.direct = prior
	}()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.readReadinessBatch(t.Context(), windowReadinessRepo{windowRepo: repo, trunk: "main"}, numbers, &windowPassCost{}); err != nil {
		t.Fatalf("read GitHub's review decisions of %v: %v", numbers, err)
	}
}

// windowNodeRefusedAgain has GitHub refuse a field and quote a new request ID.
func windowNodeRefusedAgain(number int, field string) func(*testing.T, *WindowReconcile, *windowTestGitHub, *windowTestCI, string) map[string]string {
	return func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI, id string) map[string]string {
		fake.nodeRefused, fake.refuseInternal, fake.requestID = map[int]string{number: field}, true, id
		answer := "GitHub answered INTERNAL: " + windowInternalAnswer(id)
		return map[string]string{mergewindow.UnreadState: answer}
	}
}

// windowNodeRefusedStored is what a facts row keeps of windowNodeRefusedAgain's answer.
var windowNodeRefusedStored = map[string]string{
	mergewindow.UnreadState: "GitHub answered INTERNAL: " + windowInternalStored,
}

// windowListNodeRefusedWay refuses #26's nullable reviewDecision field. The remaining node still
// names #26, so the list should mark its state unread and not send it to the retained read.
func windowListNodeRefusedWay() windowUnreadWay {
	const refused = "GitHub answered FORBIDDEN: Resource not accessible by integration"
	return windowUnreadWay{name: "a node of the list GitHub refuses a part of", number: 26,
		prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			seedObservedWindowPulls(t, r, fake, "APPROVED", 26)
			fake.pulls = append(fake.pulls, windowTestPull(26, "main"))
			fake.mu.Unlock()
			err := r.Pass(t.Context())
			fake.mu.Lock()
			if err != nil {
				t.Fatalf("the pass that reads #26: %v", err)
			}
			fake.nodeRefused = map[int]string{26: "reviewDecision"}
		},
		facts:       map[string]string{mergewindow.UnreadState: refused},
		again:       windowNodeRefusedAgain(26, "reviewDecision"),
		againStored: windowNodeRefusedStored,
		answer:      func(fake *windowTestGitHub, _ *windowTestCI) { fake.nodeRefused = nil }}
}

// windowStackRefusedWay is the way the list leaves #22's stack unread where GitHub refuses its
// stack fields.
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

// windowDirectNotFoundWay leaves #number's state unread when GitHub answers NOT_FOUND.
// A prior GitHub review observation retains it even though the list omits it.
func windowDirectNotFoundWay(number int) windowUnreadWay {
	notFound := fmt.Sprintf("GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of %d.", number)
	return windowUnreadWay{name: "a direct read GitHub answers no pull request for", number: number,
		prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
			seedObservedWindowPulls(t, r, fake, "APPROVED", number)
		},
		facts:       map[string]string{mergewindow.UnreadState: notFound},
		again:       windowNodeRefusedAgain(number, "mergeable"),
		againStored: windowNodeRefusedStored,
		answer: func(fake *windowTestGitHub, _ *windowTestCI) {
			fake.direct[number], fake.nodeRefused = windowTestPull(number, "main"), nil
		}}
}

// windowCIRecordWay is the way a read of #7's CI record leaves its checks unread: no record of
// its head where readErr is nil, else the read failing with readErr, for a head with no checks row
// or, where hasRow, one an earlier pass wrote.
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

// windowCIRecordUnread is the failure of a read of #7's CI record that windowCIRecordWay's failing
// ways meet.
var windowCIRecordUnread = errors.New("the CI record could not be read")

// windowQueuedPass is a pass that reads #25 queued, with no approval, in the merge queue's
// group-25. The caller holds the fake's lock, which the pass releases while it reads.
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

// windowDequeued has GitHub answer the merge queue with no entry.
func windowDequeued(fake *windowTestGitHub, _ *windowTestCI) {
	fake.queue, fake.queueRefused = nil, false
}

// windowQueueRefusedWay is the way a read of the merge queue that GitHub refuses leaves the queue
// place of #25, queued, unread.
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

// windowUnreadWays is each failure that leaves an ordinary fact or a CI settlement unread.
func windowUnreadWays() []windowUnreadWay {
	return []windowUnreadWay{
		windowDirectNotFoundWay(21),
		windowListNodeRefusedWay(),
		{name: "a direct read GitHub answers null for with no error", number: 23,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedObservedWindowPulls(t, r, fake, "APPROVED", 23)
				fake.direct[23] = nil
			},
			facts: map[string]string{mergewindow.UnreadState: "GitHub answered no pull request"},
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
	}
}

// start is the way's reconcile after prepare, with its log in logs from then on.
func (w windowUnreadWay) start(t *testing.T) (*WindowReconcile, *windowTestGitHub, *windowTestCI, *logtest.Buffer) {
	t.Helper()
	ci := &windowTestCI{present: true}
	r, fake := newWindowTestReconcile(t, ci)
	fake.mu.Lock()
	w.prepare(t, r, fake, ci)
	fake.mu.Unlock()
	logs := &logtest.Buffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return r, fake, ci, logs
}

// leave runs the failing pass. Some failures leave a fact unread without failing the pass.
func (w windowUnreadWay) leave(t *testing.T, r *WindowReconcile) {
	t.Helper()
	_ = r.Pass(t.Context())
}

// windowOpenPullOf reads an open head even when no review observation or queue place retains it.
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

// windowOpenFactsOf is the facts of windowOpenPullOf.
func windowOpenFactsOf(t *testing.T, r *WindowReconcile, n int) *WindowFacts {
	t.Helper()
	return windowOpenPullOf(t, r, n).Facts
}

// windowGitHubFacts lists the ordinary facts a complete pass reads from GitHub.
var windowGitHubFacts = []string{mergewindow.UnreadState, mergewindow.UnreadStack, mergewindow.UnreadQueue}

func storedUnreadCause(t *testing.T, r *WindowReconcile, number int, key string) *string {
	t.Helper()
	var cause *string
	if err := r.pool.QueryRow(t.Context(), `
		select unread_causes->>$2 from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number, key).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	return cause
}

// failedWindowChecksRead is the reason a read of head-7's CI record stores when the record could
// not be read.
const failedWindowChecksRead = "the read of its head's CI record failed: the CI record could not be read"

// windowValue is *p, or "none" for nil, for a failure's message.
func windowValue[T any](p *T) any {
	if p == nil {
		return "none"
	}
	return *p
}

// windowUnreadLines is the log's WARN lines for acme/widgets#number of facts a read left unread,
// in the order they were written.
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
