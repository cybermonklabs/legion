package mergewindow_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// A repository never read whole takes its give-way moment from its stored watched_at, never from a
// zero time, also when the read of its posted verdicts fails after the snapshot loaded. Here that
// read fails two seconds before the bound and the database recovers: the next pass comes no later
// than just past the bound, never before now, and posts the give-way there. Negative controls: a
// one-minute retry that ignores watched_at answers the next pass 58 seconds past the bound, and a
// moment computed from the zero time answers one in year 1; either fails the test.
func TestEvaluatorGivesWayAtTheBoundAfterAPublishedReadFailsBeforeAnyCompleteRead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, 0)
	h := g.h
	h.Evaluator.QueueCaps = mergewindow.QueueCaps{mergewindowtest.Repo: 1}
	// The window's rules come from Load here, which makes the window check required, as a queue
	// cap needs: no rules read replaces them (Evaluator.Rules).
	h.Evaluator.Rules = nil
	base := h.Origin.SHA("main")
	h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: repo, DefaultBranch: "main", BaseSHA: base,
			RequiredChecks: []string{"ci-ok", checknames.MergeWindowCheck}, PullRequests: snapshotPullsAt(base, g.prs)}, now), nil
	}
	h.Pass()
	requireHeads(t, "the first pass of a repository never read", g.w, g.held+" action_required")
	g.recordEarlierSuccess(t)
	bound := g.start.Add(15*time.Minute + time.Nanosecond)
	h.Clock.Set(bound.Add(-2 * time.Second))
	g.prs[0].Unread = []string{mergewindow.UnreadQueue}
	release := refuseVerdictReads(t, h, mergewindowtest.Repo)
	logged := logJSON(h.Evaluator)
	now := h.Clock.Now()
	next := h.Pass()
	release()
	if !strings.Contains(logged.String(), "read the runs published at heads whose queue move waits") {
		t.Fatalf("the pass did not reach the injected published-run read failure:\n%s", logged.String())
	}
	requireHeads(t, "the pass whose published-run read failed", g.w)
	if !next.After(now) {
		t.Fatalf("the pass at %s whose posted-verdict read failed answers its next pass at %s, not after now: a moment from a zero time", now.Format(time.RFC3339Nano), next.Format(time.RFC3339Nano))
	}
	if next.After(bound) {
		t.Fatalf("a repository never read whole: the pass at %s whose posted-verdict read failed answers its next pass at %s, after the give-way bound %s of its stored watched_at", now.Format(time.RFC3339Nano), next.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
	}
	h.Clock.Set(bound)
	h.Pass()
	requireReadGapWrites(t, g.w, "the recovered pass at the bound", http.MethodPost, g.start, g.held)
}
