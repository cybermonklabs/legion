//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// In a repository whose rules require the approval check, the window takes approval from GitHub's
// check run of the configured App at the pull request's head, which the reconcile reads in the
// fields of the pull request's reviews, stores with its other facts, and the evaluator's snapshot
// loads. #7 carries alice's approving review in every row, which in check mode is no approval.
// The fake GitHub answers each read's filters as GitHub does (windowApprovalCheckNodes): it
// selects suites by their App and by GitHub's own name of the suite, which is not the check's, and
// runs by their name. The runs of the check's name reach the head's checks as the CI intake writes
// them: a check_run delivery on the CI lane applied to Dispatch's CI record, and the window's view
// of the committed record (deliverApprovalRun, CIWindow.RecordHead), which asks the direct reads.
//
//   - The selection: with no approval check configured the reconcile asks the plain selection
//     alone (windowPullSelection), and with one the runs' filter names the check as a GraphQL
//     string, however it is spelled.
//   - The trusted App's success at the head counts, and #7 is ready on it; a run of another name
//     in the same suite, with a greater id, is no run of the check.
//   - A run of another name in the trusted App's suite with a greater id, the window's own
//     merge-window, which GitHub answers although the read's run filter names the check, counts
//     for nothing: #7 has no run of the approval check.
//   - A run of the same name by another App, which GitHub answers although the read's filter names
//     the trusted App, counts for nothing: #7 has no run of the approval check.
//   - A run whose commit is an older head counts for nothing either.
//   - A pull request whose only approval is the check, #8, which the list of open pull requests
//     does not record, since no review approves it, is read because its head's checks name a run
//     of the check, and the snapshot holds it, ready.
//   - Another App's run that the head's checks named before the first complete read, when no
//     delivery asks a read, is unread only until one read: the read raises the ids answered past
//     it, and #7 is ready on the trusted App's run.
//   - The event: a delivery that says run 701 completed, where the stored read holds it still
//     running, leaves the check unread until the direct read the intake asks for, which makes #7
//     ready at that refresh; the same run delivered again asks none; a newer run id, another App's
//     that the filtered read never returns, asks one; and that one delivered again asks none.
//   - A run two reads stored running: while Dispatch's CI record holds the trusted App's run 701
//     in progress, two complete passes store it running, and the second finds the head's checks
//     naming it before it began; the delivery of 701's completion still asks a read, and the
//     refresh reads #7 directly once and makes it ready on 701.
//   - A newer run: after a read stored run 701's success, the trusted App's run 702 fails at the
//     same head. Its delivery leaves #7's check unread, not ready on 701, before any read; a
//     refresh whose direct read GitHub refuses ends the ask and leaves the check unread, and a
//     second refresh reads nothing; the complete pass's read of run 702 makes #7 not ready on its
//     failure.
//   - A changed conclusion: after a read stored run 801's success for #8, whose only approval is
//     the check, the trusted App changes run 801 to failure at the same head, as GitHub lets the
//     App that made a run change its conclusion. Once the CI record's read of the run settles the
//     failure, #8 is not ready, before any read of the window, and the complete pass reads run
//     801's failure.
//   - Another App's newer run of the check's name: after a read stored run 701's success, another
//     App's run 705 of that name is delivered at the same head, and the read it asks answers it.
//     The trusted App then changes run 701 to failure, which the head's checks, keeping the newest
//     run id of each name (cievents.WindowChecks.Runs), do not show: its delivery asks no read, a
//     refresh reads nothing and #7 stays ready on 701's success, and the next complete pass reads
//     the failure. The bound is that one complete pass.
//   - The same where the check is the only approval: #8, which has no approving review, so the
//     list of open pull requests does not read it, keeps run 801's success through another App's
//     run 805 and through a refresh after the trusted App changes 801 to failure, and the next
//     complete pass reads it for the run of the check's name the stored read does not hold
//     (readRetained) and reads the failure. The bound holds there too.
//   - Review mode: once the rules no longer require the check, the snapshot holds every pull
//     request as with no approval check configured, a mark of an unread approval check included,
//     and the window gives every head the same verdict.
//
// Negative control: a loader that takes the run's App from the setting rather than from GitHub's
// answer makes #7 ready on the other App's run, and one that takes the run's head from headRefOid
// rather than from the run's commit makes it ready on the run at the older head. A selection that
// filters the suites by the check's name, which GitHub reads as the suite's own name, finds no
// run of the check at all: #7 is not ready on the trusted App's success, and #8 is no subject. A
// read that takes a run of any name makes #7 ready on merge-window's run. A loader that takes the
// stored read whatever the head's checks name makes #7 ready on run 701 after run 702's delivery,
// and still running after the delivery that says run 701 completed; a refresh that ends the ask
// of a failed read without the unread mark leaves #7 ready on run 701; a read that leaves the mark
// keeps #7 unread after the read of run 702; a read that raises no answered id leaves #7 unread
// on the other App's run; a read that raises approval_check_asked, the asks' id, rather than
// approval_check_answered stops the ask of run 701's completion after two passes read it running:
// the refresh does not read #7; and a complete pass that skips another App's run a read has
// answered leaves #8 ready on run 801's success after the trusted App changed it to failure.
func TestWindowReadsTheApprovalCheckOfTheTrustedApp(t *testing.T) {
	t.Parallel()
	check := windowTestApprovalCheck
	noRun := mergewindow.Readiness{Reason: fmt.Sprintf("no run of the approval check %s by App %d at head-7", check.Name, check.AppID)}

	t.Run("the selection", func(t *testing.T) {
		t.Parallel()
		for name, selection := range map[string]string{
			"unconfigured": NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).selection,
			"empty":        NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(mergewindow.ApprovalCheck{}).selection,
		} {
			if strings.Contains(selection, "checkSuites") || strings.Contains(selection, "checkRuns") ||
				!strings.Contains(selection, "headRefOid") || !strings.Contains(selection, "latestOpinionatedReviews(") {
				t.Errorf("%s approval check selection = %s, want the head and reviews without approval-check queries", name, selection)
			}
		}
		odd := mergewindow.ApprovalCheck{Name: `legion "approval" \ check`, AppID: check.AppID}
		selection := NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(odd).selection
		if runs := windowTestQueryFilter(selection, "checkRuns("); !runs.named || runs.name != odd.Name {
			t.Errorf("the runs' filter of the selection with %q names %q, want that name as a GraphQL string: %s", odd.Name, runs.name, selection)
		}
	})

	for _, row := range []struct {
		name      string
		suite     map[string]any
		want      *mergewindow.ApprovalCheckRun
		readiness mergewindow.Readiness
	}{
		{
			name:  "the trusted App's success at the head counts",
			suite: approvalCheckSuite(check.AppID, "head-7", approvalCheckRun(701, "success"), namedCheckRun("lint", 799, "success")),
			want:  &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			readiness: mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-7",
				Since: windowTestApprovalCompleted},
		},
		{
			name:      "a run of another name the filter left in counts for nothing",
			suite:     approvalCheckSuite(check.AppID, "head-7", runIgnoringTheFilter(namedCheckRun(checknames.MergeWindowCheck, 799, "success"))),
			readiness: noRun,
		},
		{
			name:      "a run of another App the filter left in counts for nothing",
			suite:     approvalCheckSuiteIgnoringTheFilter(9999, "head-7", approvalCheckRun(702, "success")),
			readiness: noRun,
		},
		{
			name:      "a run at an older head counts for nothing",
			suite:     approvalCheckSuite(check.AppID, "head-6", approvalCheckRun(703, "success")),
			readiness: noRun,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newApprovalCheckReconcile(t)
			pull := windowTestPull(7, "main")
			pull["commits"] = approvalCheckAnswer("head-7", row.suite)
			fake.mu.Lock()
			fake.pulls = []map[string]any{pull}
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			requireApprovalCheck(t, "after the pass", r, 7, row.want, row.readiness)
		})
	}

	t.Run("a pull request whose only approval is the check", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "success")
		pull := windowTestPull(8, "main")
		pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		pull["commits"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, "success")))
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, pull
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted})
	})

	answer := func(run map[string]any) map[string]any {
		pull := windowTestPull(7, "main")
		pull["commits"] = approvalCheckAnswer("head-7", approvalCheckSuite(check.AppID, "head-7", run))
		return pull
	}
	passed := &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
	ready := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-7", Since: windowTestApprovalCompleted}
	unread := mergewindow.Readiness{Unread: "the approval check of #7 at head-7"}
	directReadsOf := func(fake *windowTestGitHub) int {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.directReads
	}
	requireFreshRepair := func(t *testing.T, r *WindowReconcile) {
		t.Helper()
		ctx := t.Context()
		before, complete := windowReadAt(t, ctx, r.pool)
		r.WithEventFeed(caughtUpFeed())
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("bounded repair: %v", err)
		}
		after, stillComplete := windowReadAt(t, ctx, r.pool)
		if !after.After(before) || !stillComplete.Equal(complete) {
			t.Errorf("bounded repair recorded read_at=%v complete_read_at=%v, want read_at after %v with complete_read_at still %v",
				after, stillComplete, before, complete)
		}
	}

	t.Run("a run of another App the head's checks named before the first read", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		deliverApprovalRun(t, r, 7, "head-7", 702, 9999, "success")
		pull := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{pull}, pull
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the pass", r, 7, passed, ready)
		requireFreshRepair(t, r)
	})

	t.Run("a settlement asks one direct read of each new run", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, ""))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "while run 701 is in progress", r, 7, &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701},
			mergewindow.Readiness{Reason: "the approval check legion-approval is still running at head-7"})

		done := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{done}, done
		fake.mu.Unlock()
		record := func(run, app int64) int {
			t.Helper()
			before := directReadsOf(fake)
			deliverApprovalRun(t, r, 7, "head-7", run, app, "success")
			return before
		}
		refresh := func(step string, before, reads int) {
			t.Helper()
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("%s: Refresh: %v", step, err)
			}
			if got := directReadsOf(fake) - before; got != reads {
				t.Fatalf("%s: the refresh read #7 directly %d times, want %d", step, got, reads)
			}
		}
		before := record(701, check.AppID)
		requireApprovalCheck(t, "after run 701's delivery, before the read", r, 7, nil, unread)
		refresh("run 701 is delivered completed", before, 1)
		requireApprovalCheck(t, "after run 701's delivery", r, 7, passed, ready)
		refresh("run 701 is delivered again", record(701, check.AppID), 0)
		refresh("run 702, another App's, is delivered", record(702, 9999), 1)
		requireApprovalCheck(t, "after run 702's delivery", r, 7, passed, ready)
		refresh("run 702 is delivered again", record(702, 9999), 0)
	})

	t.Run("the completion of a run two reads stored running asks a read", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		ci := r.ci.(*windowTestCI)
		ci.set(approvalRecord(2, 701, ""), true, nil)
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, ""))}
		fake.mu.Unlock()
		running := &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701}
		stillRunning := mergewindow.Readiness{Reason: "the approval check legion-approval is still running at head-7"}
		for _, step := range []string{"the first pass", "the second pass"} {
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("%s: Pass: %v", step, err)
			}
			requireApprovalCheck(t, "after "+step, r, 7, running, stillRunning)
		}

		done := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{done}, done
		fake.mu.Unlock()
		before := directReadsOf(fake)
		deliverApprovalRun(t, r, 7, "head-7", 701, check.AppID, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 701's completion read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after run 701's completion", r, 7, passed, ready)
	})

	t.Run("another App's newer run of the check's name hides the trusted App's change until the next complete pass", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		succeeded := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{succeeded}, succeeded
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 701", r, 7, passed, ready)

		before := directReadsOf(fake)
		deliverApprovalRun(t, r, 7, "head-7", 705, 9999, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 705's delivery: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 705's delivery read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the read of run 705", r, 7, passed, ready)

		deliverApprovalRun(t, r, 7, "head-7", 701, check.AppID, "failure")
		failed := answer(approvalCheckRun(701, "failure"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{failed}, failed
		fake.mu.Unlock()
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 701's change: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the refresh after run 701's change read #7 directly %d times, want none", got)
		}
		requireApprovalCheck(t, "after run 701's change, before the complete pass", r, 7, passed, ready)

		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the next complete pass: %v", err)
		}
		requireApprovalCheck(t, "after the next complete pass", r, 7,
			&mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-7"})
	})

	t.Run("where the check is the only approval, another App's newer run hides the trusted App's change until the next complete pass", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "success")
		only := func(conclusion string) map[string]any {
			pull := windowTestPull(8, "main")
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
			pull["commits"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, conclusion)))
			return pull
		}
		passed8 := &mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
		ready8 := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted}
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, only("success")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 801", r, 8, passed8, ready8)

		before := directReadsOf(fake)
		deliverApprovalRun(t, r, 8, "head-8", 805, 9999, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 805's delivery: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 805's delivery read #8 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the read of run 805", r, 8, passed8, ready8)

		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "failure")
		fake.mu.Lock()
		fake.direct[8] = only("failure")
		fake.mu.Unlock()
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 801's change: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the refresh after run 801's change read #8 directly %d times, want none", got)
		}
		requireApprovalCheck(t, "after run 801's change, before the complete pass", r, 8, passed8, ready8)

		before = directReadsOf(fake)
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the next complete pass: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the next complete pass read #8 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the next complete pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-8"})
	})

	t.Run("a newer run of the trusted App at the same head", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, "success"))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 701", r, 7, passed, ready)

		failed := answer(approvalCheckRun(702, "failure"))
		deliverApprovalRun(t, r, 7, "head-7", 702, check.AppID, "failure")
		requireApprovalCheck(t, "after run 702's delivery, before any read", r, 7, nil, unread)

		fake.mu.Lock()
		fake.pulls, fake.direct[7], fake.directRefused = []map[string]any{failed}, failed, true
		fake.mu.Unlock()
		before := directReadsOf(fake)
		if err := r.Refresh(ctx); err == nil {
			t.Fatal("a refresh whose direct read GitHub refused returned no error")
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the refused refresh", r, 7, nil, unread)
		var asked *time.Time
		if err := r.pool.QueryRow(ctx, `select approval_check_asked_at from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&asked); err != nil {
			t.Fatal(err)
		}
		if asked != nil {
			t.Fatalf("the refused refresh left the ask of #7 due, asked at %s: want it ended", asked)
		}
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the second refresh: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the second refresh read #7 directly %d times, want none: the complete pass reads it", got)
		}
		requireApprovalCheck(t, "after the second refresh", r, 7, nil, unread)

		fake.mu.Lock()
		fake.directRefused = false
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 702", r, 7,
			&mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 702, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-7"})
	})

	t.Run("the trusted App's run changes its conclusion at the same head", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "success")
		answer := func(conclusion string) map[string]any {
			pull := windowTestPull(8, "main")
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
			pull["commits"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, conclusion)))
			return pull
		}
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, answer("success")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 801's success", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted})

		fake.mu.Lock()
		fake.direct[8] = answer("failure")
		fake.mu.Unlock()
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "failure")
		settleApprovalRun(t, r, "head-8", 801, check.AppID, "failure")
		snapshot, p := approvalCheckPull(t, r, 8)
		if ready := mergewindow.Ready(p, snapshot.RequiredChecks, snapshot.ApprovalCheck); ready.Ready {
			t.Fatalf("after the read of run 801 settled its failure, before any read of the window: #8 is %+v, ready on the success its run no longer holds", ready)
		}
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the complete pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-8"})
	})

	t.Run("review mode reads none of it", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		r.WithApprovalCheck(check)
		cieventstest.ActivateLongAgo(t, r.pool)
		ctx := t.Context()
		pull := windowTestPull(7, "main")
		pull["commits"] = approvalCheckAnswer("head-7", approvalCheckSuite(check.AppID, "head-7", approvalCheckRun(701, "success")))
		fake.mu.Lock()
		fake.pulls = []map[string]any{pull}
		fake.direct[7] = windowTestPull(7, "main")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set unread = array_append(unread, $1) where repo = 'acme/widgets' and number = 7`,
			mergewindow.UnreadApprovalCheck); err != nil {
			t.Fatal(err)
		}
		without, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
		if err != nil {
			t.Fatal(err)
		}
		with, err := windowAttributor().WithApprovalCheck(check).LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(with.PullRequests, without.PullRequests) || len(with.PullRequests) != 1 {
			t.Fatalf("review mode with an approval check holds %+v, want what it holds with none, %+v", with.PullRequests, without.PullRequests)
		}
		requireVerdicts(t, "review mode with an approval check", windowVerdictsBy(t, ctx, r.pool, windowAttributor().WithApprovalCheck(check)),
			windowVerdictsBy(t, ctx, r.pool, windowAttributor()))
		requireFreshRepair(t, r)
	})
}

func everyVerdict(t *testing.T, r *WindowReconcile, n int) mergewindow.PullRequestVerdict {
	t.Helper()
	s, err := windowAttributor().LoadEveryWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.BotHeadChecks = true
	for _, head := range mergewindow.Evaluate(s, nil).Heads {
		for _, p := range head.PullRequests {
			if p.Number == n {
				return p
			}
		}
	}
	t.Fatalf("no verdict for #%d", n)
	return mergewindow.PullRequestVerdict{}
}

func TestAnUnreadPullRequestOnAnotherTrunkHoldsNothingOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 9, 0)
	r.ci = windowPerHeadCI{clock: r.clock.(*clocktest.Fake)}
	g.files[7] = []any{file("README.md", "")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`update pull_request_heads set checked_at = clock_timestamp() where number = 7`,
		`update pull_request_heads set base_ref = case number when 8 then 'release' else 'branch-8' end where number in (8, 9)`,
		`update pull_request_window_facts set stack_head = 'head-8', stack_base = 'release', stack_number = null, stack_base_ref = null where number = 8`,
		`update pull_request_window_facts set stack_head = 'head-9', stack_base = 'branch-8', stack_number = 33, stack_base_ref = 'main' where number = 9`,
		`delete from pull_request_reviews where number = 9`,
		`delete from pull_request_window_files where number in (8, 9)`,
	} {
		if _, err := r.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, picked, _, err := r.passFileHeads(t.Context(), "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(picked, func(h PullRequestHead) bool { return h.Number == 8 }) {
		t.Fatalf("a complete pass would read #8's files (%v); the case needs a layer only the every-pull-request snapshot sees", picked)
	}
	v := everyVerdict(t, r, 7)
	if slices.ContainsFunc(v.Unread, func(fact string) bool { return strings.Contains(fact, "#8") }) {
		t.Fatalf("#7, its files read, is %v on %v: #8 lands on release and holds nothing on main", v.Kind, v.Unread)
	}
}

// If this test fails because it is brittle, delete it.
func TestWindowIssueFromExternalLink(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qURL     = "https://github.com/acme/widgets/pull/20"
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	qFirst := map[string]string{q: windowFree(20), p: "failure Held by #20"}
	pFirst := map[string]string{q: "failure Held by #30", p: windowFree(30)}
	notJudged := map[string]string{q: qPending, p: pPending}
	type link struct{ issue, url string }
	for _, row := range []struct {
		name       string
		attributed string
		links      []link
		unread     bool
		rank       string
		want       map[string]string
	}{
		{name: "an issue of another repository links it", links: []link{{"GDGT-1", qURL}}, rank: "GDGT-1", want: qFirst},
		{name: "the link spells the URL in another case", links: []link{{"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}}, rank: "GDGT-1", want: qFirst},
		{name: "two issues link it under two spellings", links: []link{{"GDGT-2", qURL}, {"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}},
			rank: "GDGT-1", want: qFirst},
		{name: "its attribution names another issue that links it", attributed: "LINK-3",
			links: []link{{"LINK-3", qURL}, {"GDGT-1", "https://github.com/Acme/Widgets/pull/20"}}, rank: "LINK-3", want: pFirst},
		{name: "no issue links it", rank: "no issue", want: pFirst},
		{name: "no read has decided its attribution", links: []link{{"GDGT-1", qURL}}, unread: true, rank: "not read", want: notJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedIssueLinkWindow(t, ctx, pool, row.attributed)
			for _, l := range row.links {
				if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, l.issue, l.url); err != nil {
					t.Fatalf("link %s from %s: %v", l.url, l.issue, err)
				}
			}
			if row.unread {
				if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 20`); err != nil {
					t.Fatal(err)
				}
			}
			a := windowAttributor()
			if got := windowRankBy(t, ctx, pool, a, 20); got != row.rank {
				t.Fatalf("#20 ranks by %s, want %s", got, row.rank)
			}
			requireVerdicts(t, row.name, windowVerdictsBy(t, ctx, pool, a), row.want)
		})
	}

	t.Run("a link added and then removed", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx, pool := t.Context(), r.pool
		seedIssueLinkWindow(t, ctx, pool, "")
		fake.mu.Lock()
		fake.rest[20] = linkTestPull(20, "the work")
		fake.mu.Unlock()
		a := windowAttributor()
		require := func(step, rank string, want map[string]string) {
			t.Helper()
			if got := windowRankBy(t, ctx, pool, a, 20); got != rank {
				t.Fatalf("%s: #20 ranks by %s, want %s", step, got, rank)
			}
			requireVerdicts(t, step, windowVerdictsBy(t, ctx, pool, a), want)
		}
		refresh := func(step string) {
			t.Helper()
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			got, owed := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), linkReadOwed(t, ctx, pool, "acme/widgets", 20)
			if got != "no issue, read" || owed {
				t.Fatalf("%s: #20 is %s with its link's read owed %v, want no issue, read, and no read owed", step, got, owed)
			}
		}
		require("before the link", "no issue", pFirst)

		linkPull(t, ctx, pool, "GDGT-1", qURL)
		seedReadHead(t, ctx, pool, "acme/widgets", 20, "open", "")
		if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "no issue, read" || !linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
			t.Fatalf("setup: #20 after the link and a head write = %s, want no issue, read, with its link's read owed", got)
		}
		require("while the read GDGT-1's link owes is pending", "not read", notJudged)

		refresh("the read GDGT-1's link owes")
		require("once a read answers GDGT-1's link", "GDGT-1", qFirst)

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = 'GDGT-1' and url = $1`, qURL); err != nil {
			t.Fatal(err)
		}
		commitLinkChange(t, ctx, pool, tx, a, []string{qURL})
		require("while the read the link's removal owes is pending", "not read", notJudged)

		refresh("the read the link's removal owes")
		require("once a read answers the link's removal", "no issue", pFirst)
	})
}

func TestAHeadDoesNotSurpassAnUncommittedLink(t *testing.T) {
	t.Parallel()
	t.Run("first", func(t *testing.T) { testHeadAndUncommittedLink(t, false) })
	t.Run("reopened", func(t *testing.T) { testHeadAndUncommittedLink(t, true) })
}

func testHeadAndUncommittedLink(t *testing.T, reopen bool) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 3)
	seedWindowSubject(t, ctx, r.pool, 41, "LINK-2", "main", "head-41")
	if reopen {
		seedReadHead(t, ctx, r.pool, "acme/widgets", 40, "closed", "LINK-3")
		seedReadHead(t, ctx, r.pool, "acme/widgets", 99, "closed", "")
	}
	linkPull(t, ctx, r.pool, "LINK-1", "https://github.com/acme/widgets/pull/99")
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 99) || windowRESTReads(fake)["acme/widgets#99"] != 0 {
		t.Fatal("a link without an open head must remain pending without a GitHub read")
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(40, "main"), windowTestPull(41, "main")}
	fake.rest[40] = windowRESTPullAt(40, "LINK-3: the work", "main", "head-40")
	fake.mu.Unlock()

	const url = "https://github.com/acme/widgets/pull/40"
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ('LINK-1', $1, 'url')`, url); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		r.attributor.QueueLinkedReads(b, []string{url})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 40)); got != "LINK-3, read" {
		t.Fatalf("open head while the link transaction is open: %q", got)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "action_required Not judged: #41 waits for whether #40 holds it; the Dispatch issue of #40"; got != want {
		t.Fatalf("#41 after the attribution changed: %q, want %q", got, want)
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Held by #40"; got != want {
		t.Fatalf("#41 after reconciling the committed link: %q, want %q", got, want)
	}
	if linkReadOwed(t, ctx, r.pool, "acme/widgets", 40) {
		t.Fatal("#40 still owes attribution after the link was read")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOlderEventCannotReplaceACompletedLinkRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		broker *events.Broker
	}{
		{"with attribution events", events.NewBroker()},
		{"without an event broker", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx, pool := t.Context(), r.pool
			seedWindowRepository(t, ctx, pool)
			seedLinkIssues(t, ctx, pool, 3)
			seedReadyPull(t, ctx, pool, 20, "LINK-3")
			seedReadyPull(t, ctx, pool, 30, "LINK-2")
			const updated = "2026-03-01T00:00:00Z"
			payload := withTestIDs(map[string]string{
				"kind": "pr", "action": "edited", "repo": "acme/widgets", "number": "20",
				"title": "LINK-3: the work", "body": "", "head_ref": "branch-20",
				"head_repo": "acme/widgets", "head_sha": "head-20", "base_ref": "main",
				"state": "open", "merged": "false", "url": "https://github.com/acme/widgets/pull/20",
				"updated_at": updated,
			}, "acme/widgets", 20)
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, payload["title"])
			fake.rest[20]["updated_at"] = updated
			fake.mu.Unlock()
			requireVerdicts(t, "the title's LINK-3 attribution before the link", windowVerdicts(t, ctx, pool),
				map[string]string{"head-20": "failure Held by #30", "head-30": windowFree(30)})

			tracer := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(tracer.release) })
			t.Cleanup(release)
			traced := storetest.Traced(t, pool, tracer, nil)
			intake := newIntake(tuningFor(t), nil, traced, nil, r.github, row.broker, nil, r.attributor)
			done := make(chan error, 1)
			go func() {
				_, err := intake.recordPullRequestHead(ctx, payload, 20)
				done <- err
			}()
			testwait.Receive(t, "the older event's attribution of #20 before publication", tracer.paused)

			linkPull(t, ctx, pool, "LINK-1", payload["url"])
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the link's targeted refresh: %v", err)
			}
			if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-1, read" {
				t.Fatalf("#20 after the completed link refresh = %s, want LINK-1, read", got)
			}
			if linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
				t.Fatal("setup: the completed link refresh still owes #20 a read")
			}
			var eventAt time.Time
			if err := pool.QueryRow(ctx, `select event_at from pull_request_heads where repo = 'acme/widgets' and number = 20`).Scan(&eventAt); err != nil {
				t.Fatal(err)
			}
			if !eventAt.Equal(*envelopeTime(updated)) {
				t.Fatalf("setup: the link refresh's GitHub updated_at = %s, want the event's %s", eventAt, updated)
			}
			requireVerdicts(t, "the link's LINK-1 attribution before the older event resumes", windowVerdicts(t, ctx, pool),
				map[string]string{"head-20": windowFree(20), "head-30": "failure Held by #20"})

			release()
			if err := testwait.Receive(t, "the older event's publication", done); err != nil {
				t.Fatalf("the older event: %v", err)
			}
			head := readHead(t, ctx, pool, "acme/widgets", 20)
			if head.IssueKey == nil || *head.IssueKey != "LINK-1" {
				t.Errorf("#20 after releasing the older event = %s, want the completed LINK-1 attribution to survive", headIssue(head))
			}
			if got := windowVerdicts(t, ctx, pool)["head-30"]; strings.HasPrefix(got, "success ") {
				t.Errorf("the conflicting #30 got a new success from the older event's LINK-3 attribution: %s", got)
			}
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the next targeted refresh: %v", err)
			}
			if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-1, read" {
				t.Fatalf("#20 after the next targeted refresh = %s, want LINK-1, read", got)
			}
			requireVerdicts(t, "after the older event and any exact retry", windowVerdicts(t, ctx, pool),
				map[string]string{"head-20": windowFree(20), "head-30": "failure Held by #20"})
			reads := windowRESTReads(fake)
			if len(reads) != 1 || reads["acme/widgets#20"] < 1 || reads["acme/widgets#20"] > 2 {
				t.Fatalf("REST reads = %v, want only #20, once for its link and at most once for its overtaken event", reads)
			}
		})
	}
}

func windowVerdicts(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	return windowVerdictsBy(t, ctx, pool, windowAttributor())
}

func windowVerdictsBy(t *testing.T, ctx context.Context, pool *store.Pool, a *Attributor) map[string]string {
	t.Helper()
	s, err := a.LoadWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
	}
	verdicts := map[string]string{}
	for _, v := range mergewindow.Evaluate(s, answers).Heads {
		verdicts[v.Head] = v.Conclusion + " " + v.Title
	}
	return verdicts
}

// If this test fails because it is brittle, delete it.
func TestAStaleRankFromAnOvertakenReadGivesNoNewSuccess(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qURL     = "https://github.com/acme/widgets/pull/20"
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	for _, row := range []struct {
		name              string
		stored, overtaken string
		before            map[string]string
	}{
		{"a stale lower rank", "LINK-1", "LINK-3", map[string]string{q: windowFree(20), p: "failure Held by #20"}},
		{"a stale higher rank", "LINK-3", "LINK-1", map[string]string{q: "failure Held by #30", p: windowFree(30)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			pool := r.pool
			seedWindowRepository(t, ctx, pool)
			seedLinkIssues(t, ctx, pool, 3)
			seedReadyPull(t, ctx, pool, 20, row.stored)
			seedReadyPull(t, ctx, pool, 30, "LINK-2")
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, "the work")
			fake.mu.Unlock()
			requireVerdicts(t, "before the links", windowVerdicts(t, ctx, pool), row.before)

			linkPull(t, ctx, pool, row.overtaken, qURL)
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the refresh that applies the overtaken link: %v", err)
			}
			if got, want := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), row.overtaken+", read"; got != want {
				t.Fatalf("setup: #20 after its first link = %s, want %s", got, want)
			}
			markLinks(t, ctx, pool, windowAttributor(), qURL)
			tracer := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(tracer.release) })
			t.Cleanup(release)
			r.pool = storetest.Traced(t, pool, tracer, nil)
			done := make(chan error, 1)
			go func() { done <- r.Refresh(ctx) }()
			testwait.Receive(t, "the window read's attribution of #20", tracer.paused)
			linkPull(t, ctx, pool, row.stored, qURL)
			release()
			if err := testwait.Receive(t, "the refresh", done); err != nil {
				t.Fatalf("the refresh: %v", err)
			}
			r.pool = pool
			if got, want := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), row.overtaken+", unread"; got != want {
				t.Fatalf("setup: #20 after the overtaken read = %s, want %s", got, want)
			}
			if !linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
				t.Fatal("setup: #20 owes the window no read after a read its link overtook")
			}
			requireVerdicts(t, "while the read #20's links owe is pending, #20's row naming the overtaken "+row.overtaken,
				windowVerdicts(t, ctx, pool), map[string]string{q: qPending, p: pPending})

			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the next refresh: %v", err)
			}
			if got, want := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)), row.stored+", read"; got != want {
				t.Fatalf("#20 after the next refresh = %s, want %s", got, want)
			}
			if linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
				t.Fatal("#20 still owes the window a read after a read answered its links")
			}
			requireVerdicts(t, "once a read applies #20's links", windowVerdicts(t, ctx, pool), row.before)
			if got := windowRESTReads(fake)["acme/widgets#20"]; got != 3 {
				t.Fatalf("the refreshes read #20 over REST %d times, want 3", got)
			}
		})
	}
}

func TestAQueuedPullRequestKeepsItsVerdictWhileItsLinkReadIsOwed(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 3)
	seedReadyPull(t, ctx, r.pool, 20, "LINK-1")
	seedReadyPull(t, ctx, r.pool, 30, "LINK-2")
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set queued = true, queue_head = 'head-20' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	queued := "success In the merge queue: #20 lands"
	requireVerdicts(t, "with #20 queued", windowVerdicts(t, ctx, r.pool), map[string]string{"head-20": queued, "head-30": "failure Held by #20"})
	linkPull(t, ctx, r.pool, "LINK-3", "https://github.com/acme/widgets/pull/20")
	requireVerdicts(t, "with #20 queued and its link's read owed", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-20": queued, "head-30": "failure Held by #20"})
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set queued = false, queue_head = '' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	requireVerdicts(t, "with #20 dequeued and its link's read still owed", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-20": "action_required Not judged: #20 waits for its Dispatch issue",
			"head-30": "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"})
}

// If this test fails because it is brittle, delete it.
func TestAStampOnlyAnswerLeavesTheLinkReadOwed(t *testing.T) {
	t.Parallel()
	const (
		q, p     = "head-20", "head-30"
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	for _, row := range []struct {
		name    string
		refuse  func(*windowTestGitHub)
		restore func(*windowTestGitHub)
		reads   int
		noToken bool
	}{
		{"a 403 that is no rate limit", func(g *windowTestGitHub) { g.restForbidden = true }, func(g *windowTestGitHub) { g.restForbidden = false }, 1, false},
		{"no installation", func(g *windowTestGitHub) { g.app.answerInstallation("acme/widgets", http.StatusNotFound) },
			func(g *windowTestGitHub) { g.app.answerInstallation("acme/widgets", 0) }, 0, true},
		{"no pull request", func(g *windowTestGitHub) { delete(g.rest, 20) }, func(g *windowTestGitHub) { g.rest[20] = linkTestPull(20, "the work") }, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedWindowRepository(t, ctx, r.pool)
			seedLinkIssues(t, ctx, r.pool, 3)
			seedReadyPull(t, ctx, r.pool, 20, "LINK-1")
			seedReadyPull(t, ctx, r.pool, 30, "LINK-2")
			fake.mu.Lock()
			fake.rest[20] = linkTestPull(20, "the work")
			row.refuse(fake)
			fake.mu.Unlock()
			requireVerdicts(t, "before the link", windowVerdicts(t, ctx, r.pool), map[string]string{q: windowFree(20), p: "failure Held by #20"})

			linkPull(t, ctx, r.pool, "LINK-3", "https://github.com/acme/widgets/pull/20")
			for range 2 {
				if err := r.Refresh(ctx); err != nil {
					t.Fatalf("a refresh GitHub answers with %s: %v", row.name, err)
				}
			}
			if got := windowRESTReads(fake)["acme/widgets#20"]; got != row.reads {
				t.Fatalf("two refreshes answered with %s read #20 over REST %d times, want %d", row.name, got, row.reads)
			}
			if mints := fake.app.tokenMints.Load(); row.noToken && mints != 0 {
				t.Fatalf("%d installation tokens were minted while the installation lookup answered 404: the fixture's installation is not missing", mints)
			}
			if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
				t.Fatalf("after GitHub answered the read of #20 with %s, the window owes no read of #20: an answer with nothing to attribute ended the read the link owes", row.name)
			}
			requireVerdicts(t, "while GitHub answers the read of #20 with "+row.name, windowVerdicts(t, ctx, r.pool), map[string]string{q: qPending, p: pPending})

			fake.mu.Lock()
			row.restore(fake)
			fake.mu.Unlock()
			if _, err := r.pool.Exec(ctx, `
				update pull_request_link_reads set due_at = clock_timestamp() - interval '1 second'
				where repo = 'acme/widgets' and number = 20`); err != nil {
				t.Fatal(err)
			}
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the refresh once GitHub answers: %v", err)
			}
			if got := headIssue(readHead(t, ctx, r.pool, "acme/widgets", 20)); got != "LINK-3, read" {
				t.Fatalf("#20 after the refresh once GitHub answers = %s, want LINK-3, read", got)
			}
			if linkReadOwed(t, ctx, r.pool, "acme/widgets", 20) {
				t.Fatal("#20 still owes the window a read after a read attributed it")
			}
			requireVerdicts(t, "once a read applies #20's link", windowVerdicts(t, ctx, r.pool), map[string]string{q: "failure Held by #30", p: windowFree(30)})
			if got := windowRESTReads(fake)["acme/widgets#20"]; got != row.reads+1 {
				t.Fatalf("the refreshes read #20 over REST %d times, want %d", got, row.reads+1)
			}
		})
	}
}

func TestARefusedHeadStampDoesNotDecideAnUnknownIssue(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	seedReadyPull(t, ctx, r.pool, 20, "")
	seedReadyPull(t, ctx, r.pool, 30, "LINK-1")
	if _, err := r.pool.Exec(ctx, `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.restForbidden = true
	fake.mu.Unlock()

	const want = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	if got := windowVerdicts(t, ctx, r.pool)["head-30"]; got != want {
		t.Fatalf("before any read of #20: %q, want %q", got, want)
	}
	if err := r.attributor.RefreshPullRequestHead(ctx, r.pool, r.github, r.broker, nil, "acme/widgets", 20, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := windowRESTReads(fake)["acme/widgets#20"]; got != 1 {
		t.Fatalf("the App read #20 %d times, want one refused request", got)
	}
	if got := windowVerdicts(t, ctx, r.pool)["head-30"]; got != want {
		t.Fatalf("after a refused read of #20: %q, want %q", got, want)
	}
}

func TestARefusedCommitReadDoesNotSettleARemovedLink(t *testing.T) {
	t.Parallel()
	const (
		url = "https://github.com/acme/widgets/pull/20"
		q   = "head-20"
		p   = "head-30"
	)
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 3)
	setIssueRank(t, ctx, r.pool, "LINK-1", "c")
	setIssueRank(t, ctx, r.pool, "LINK-2", "b")
	setIssueRank(t, ctx, r.pool, "LINK-3", "a")
	seedReadyPull(t, ctx, r.pool, 20, "LINK-1")
	seedReadyPull(t, ctx, r.pool, 30, "LINK-2")
	fake.rest[20] = linkTestPull(20, "the work")
	var refused atomic.Bool
	var commitReads atomic.Int32
	fake.app.handle("GET /repos/acme/widgets/pulls/20/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		if refused.Load() {
			w.WriteHeader(http.StatusBadGateway)
			mustEncode(t, w, map[string]string{"message": "Server Error"})
			return
		}
		mustEncode(t, w, []any{map[string]any{"sha": "head-20", "commit": map[string]string{"message": "LINK-3: the work"}}})
	})
	retries := []time.Duration{time.Second, 2 * time.Second}
	refresh := func(spans ...time.Duration) {
		t.Helper()
		if err := callPastPageRetries(t, r, func() error { return r.Refresh(ctx) }, spans...); err != nil {
			t.Fatal(err)
		}
	}
	linkPull(t, ctx, r.pool, "LINK-1", url)
	refresh()
	requireVerdicts(t, "with #20 linked to the lowest issue", windowVerdicts(t, ctx, r.pool), map[string]string{q: "failure Held by #30", p: windowFree(30)})

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = 'LINK-1' and url = $1`, url); err != nil {
		t.Fatal(err)
	}
	commitLinkChange(t, ctx, r.pool, tx, windowAttributor(), []string{url})
	refused.Store(true)
	refresh(retries...)
	if reads := commitReads.Load(); reads != 3 {
		t.Fatalf("#20's commit messages were requested %d times, want three attempts for the one refused page", reads)
	}
	const (
		qPending = "action_required Not judged: #20 waits for its Dispatch issue"
		pPending = "action_required Not judged: #30 waits for whether #20 holds it; the Dispatch issue of #20"
	)
	requireVerdicts(t, "when the only remaining attribution read is refused", windowVerdicts(t, ctx, r.pool), map[string]string{q: qPending, p: pPending})

	refused.Store(false)
	if _, err := r.pool.Exec(ctx, `update pull_request_link_reads set due_at = now() - interval '1 second' where repo = 'acme/widgets' and number = 20`); err != nil {
		t.Fatal(err)
	}
	refresh()
	requireVerdicts(t, "when #20's commit names the highest issue", windowVerdicts(t, ctx, r.pool), map[string]string{q: windowFree(20), p: "failure Held by #20"})
}

// If this test fails because it is brittle, delete it.
func TestWindowReconcilePassReadsAnotherInstallationPastARateLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		rules bool
		scope string
	}{
		{"a GraphQL limit at the queue read", false, "graphql:installation:1"},
		{"a REST limit at the rules read", true, githubapp.InstallationScope(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
			onInstallationTwo(t, r, fake)
			fake.mu.Lock()
			fake.limitedInstallation, fake.limitRules = 1, row.rules
			fake.mu.Unlock()

			err := r.Pass(t.Context())
			if _, limited := githubapp.AsRateLimit(err); !limited || !strings.Contains(err.Error(), "merge window acme/widgets: ") || strings.Contains(err.Error(), "acme/other") {
				t.Fatalf("the pass = %v, want a rate limit naming acme/widgets alone", err)
			}
			var read []string
			if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg(repo order by repo), '{}') from merge_window_repositories`).Scan(&read); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(read, []string{"acme/other"}) {
				t.Fatalf("the repositories with a complete read = %v, want acme/other alone", read)
			}
			other, err := ReadWindow(t.Context(), r.pool, "acme/other")
			if err != nil {
				t.Fatal(err)
			}
			if other.Repository == nil || other.Repository.DefaultBranch != "main" || other.Repository.BaseSHA != "base" || !slices.Equal(other.Repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) {
				t.Fatalf("acme/other's queue and rules read = %+v, want main at base requiring CodeQL and ci-ok", other.Repository)
			}
			if len(other.PullRequests) != 1 || len(other.PullRequests[0].Reviews) != 1 || other.PullRequests[0].Reviews[0].Reviewer != "alice" || other.PullRequests[0].Facts == nil {
				t.Fatalf("acme/other's pull requests = %+v, want #7 with its facts and alice's approval, which ReadWindow answers once a writers-only read returned it", other.PullRequests)
			}
			snapshot := func(repo string) mergewindow.Snapshot {
				t.Helper()
				s, err := r.attributor.LoadWindowSnapshot(t.Context(), r.pool, repo, time.Now())
				if err != nil {
					t.Fatalf("load %s's snapshot: %v", repo, err)
				}
				return s
			}
			if s := snapshot("acme/widgets"); s.Unread != "GitHub not read yet" {
				t.Errorf("acme/widgets' snapshot reads GitHub as %q, want it not read yet", s.Unread)
			}
			s := snapshot("acme/other")
			if verdicts := mergewindow.Evaluate(s, nil).Heads; s.Unread != "" || len(verdicts) != 1 || verdicts[0].Head != "head-7" || verdicts[0].PullRequests[0].Kind != mergewindow.Free {
				t.Fatalf("acme/other's snapshot reads GitHub as %q, its verdicts %+v; want it read and #7 judged free from that read", s.Unread, verdicts)
			}
			requireOnlyLimit(t, r, row.scope)
		})
	}
}

func TestAPushNoEventReachedRepairsTheHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 40, 41, "main")
	requireVerdicts(t, "before the push", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-40": windowFree(40), "head-41": "failure Held by #40"})
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(40, "main", "head-40b"), windowTestPull(41, "main")}
	fake.rest[40] = windowRESTPullAt(40, "LINK-1: the work", "main", "head-40b")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 40); got.HeadSHA != "head-40b" || got.BaseRef != "main" || headIssue(got) != "LINK-1, read" {
		t.Fatalf("#40's head row after the pass = %s on %s, %s; want head-40b on main, LINK-1, read", got.HeadSHA, got.BaseRef, headIssue(got))
	}
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-40b": windowFree(40), "head-41": "failure Held by #40"})
	if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#40": 1}; !maps.Equal(got, want) {
		t.Fatalf("the pass read %v over REST, want %v: the head it found stale and no other", got, want)
	}
}

func TestAnIncompleteHeadRepairDoesNotFreeTheWindow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 41, "LINK-2", "main", "head-41")
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(40, "main"), windowTestPull(41, "main")}
	fake.rest[40] = windowRESTPullAt(40, "the work", "main", "head-40")
	fake.mu.Unlock()
	commitReads, commitsReadable := 0, false
	fake.app.handle("GET /repos/acme/widgets/pulls/40/commits", func(w http.ResponseWriter, _ *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		commitReads++
		if commitsReadable {
			mustEncode(t, w, []any{map[string]any{"sha": "head-40", "commit": map[string]any{"message": "LINK-1: the work"}}})
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		mustEncode(t, w, map[string]any{"message": "commit messages unavailable"})
	})

	var retries []time.Duration
	for try := 1; try < githubPageAttempts; try++ {
		retries = append(retries, time.Duration(try)*githubPageRetryWait)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Pass(ctx) }, retries...); err != nil {
		t.Fatalf("read the newly discovered pull request: %v", err)
	}
	fake.mu.Lock()
	reads := commitReads
	fake.mu.Unlock()
	if reads == 0 {
		t.Fatal("#40's commit message read was not attempted")
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "action_required Not judged: #41 waits for whether #40 holds it; the Dispatch issue of #40"; got != want {
		t.Fatalf("#41 while #40's commit messages are unread: %q, want %q", got, want)
	}
	if got := windowRESTReads(fake)["acme/widgets#40"]; got != 1 {
		t.Fatalf("the failed pass read #40 %d times, want once", got)
	}
	fake.mu.Lock()
	commitsReadable = true
	fake.mu.Unlock()
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("refresh before the retry is due: %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#40"]; got != 1 {
		t.Fatalf("the refresh retried #40 before it was due: %d reads", got)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete pass after recovery: %v", err)
	}
	if got, want := windowVerdicts(t, ctx, r.pool)["head-41"], "failure Held by #40"; got != want {
		t.Fatalf("#41 after #40's attribution was read: %q, want %q", got, want)
	}
	if got := windowRESTReads(fake)["acme/widgets#40"]; got != 2 {
		t.Fatalf("the two passes and one refresh read #40 %d times, want twice", got)
	}
}

func TestARetargetNoEventReachedRepairsTheHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 42, 43, "release")
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(42, "main"), windowTestPull(43, "main")}
	fake.rest[42] = windowRESTPullAt(42, "LINK-1: the work", "main", "head-42")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 42); got.HeadSHA != "head-42" || got.BaseRef != "main" || headIssue(got) != "LINK-1, read" {
		t.Fatalf("#42's head row after the pass = %s on %s, %s; want head-42 on main, LINK-1, read", got.HeadSHA, got.BaseRef, headIssue(got))
	}
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-42": windowFree(42), "head-43": "failure Held by #42"})
	if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#42": 1}; !maps.Equal(got, want) {
		t.Fatalf("the pass read %v over REST, want %v: the retargeted head and no other", got, want)
	}
}

func TestAHeadRepairThatDoesNotAnswerLeavesTheStateUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		set     func(*windowTestGitHub)
		head    string
		limited bool
	}{
		{"GitHub refuses the read", func(g *windowTestGitHub) { g.restForbidden = true }, "head-44", false},
		{"GitHub has no such pull request", func(g *windowTestGitHub) { delete(g.rest, 44) }, "head-44", false},
		{"GitHub has moved the head again", func(g *windowTestGitHub) {
			g.rest[44] = windowRESTPullAt(44, "LINK-1: the work", "main", "head-44c")
		}, "head-44c", false},
		{"GitHub has no REST budget", func(g *windowTestGitHub) { g.restRateLimited = true }, "head-44", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedRankedWindowPair(t, ctx, r.pool, 44, 45, "main")
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
			fake.rest[44] = windowRESTPullAt(44, "LINK-1: the work", "main", "head-44b")
			row.set(fake)
			fake.mu.Unlock()
			err := r.Pass(ctx)
			if row.limited {
				if got, ok := githubapp.AsRateLimit(err); !ok || got.Wait != time.Minute {
					t.Fatalf("Pass: %v, want GitHub's one-minute rate limit", err)
				}
			} else if err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := readHead(t, ctx, r.pool, "acme/widgets", 44); got.HeadSHA != row.head {
				t.Fatalf("#44's head row after the repair = %s, want %s", got.HeadSHA, row.head)
			}
			requireVerdicts(t, "after a repair "+row.name, windowVerdicts(t, ctx, r.pool),
				map[string]string{row.head: "action_required Not judged: #44 waits for its state at " + row.head[:7], "head-45": "action_required Not judged: #45 waits for whether #44 holds it; the state of #44 at " + row.head[:7]})
			if got := windowRESTReads(fake)["acme/widgets#44"]; got != 1 {
				t.Fatalf("the pass read #44 over REST %d times, want once: a read GitHub did not answer is no busy retry", got)
			}
		})
	}
}

func TestAStaleHeadAnIssueLinkOwesIsReadOnce(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 46, "LINK-1", "main", "head-46")
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(46, "main", "head-46b")}
	fake.rest[46] = windowRESTPullAt(46, "the work", "main", "head-46b")
	fake.mu.Unlock()
	linkPull(t, ctx, r.pool, "LINK-2", "https://github.com/acme/widgets/pull/46")
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#46"]; got != 1 {
		t.Fatalf("the pass read #46 over REST %d times, want once: the read its link owes writes the head row", got)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 46); got.HeadSHA != "head-46b" || headIssue(got) != "LINK-2, read" {
		t.Fatalf("#46's head row after the pass = %s, %s; want head-46b, LINK-2, read", got.HeadSHA, headIssue(got))
	}
	if linkReadOwed(t, ctx, r.pool, "acme/widgets", 46) {
		t.Fatal("#46 still owes the window a read after the pass read it")
	}
	requireVerdicts(t, "after the pass", windowVerdicts(t, ctx, r.pool), map[string]string{"head-46b": windowFree(46)})
}

func seedStackedLayers(t *testing.T) (*WindowReconcile, *windowTestGitHub, map[string]any) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 50, "LINK-1", "main", "head-50")
	seedWindowSubject(t, ctx, r.pool, 51, "LINK-2", "branch-50", "head-51")
	upper := windowTestPull(51, "branch-50")
	upper["stack"] = map[string]any{"number": 3, "baseRefName": "main", "size": 2}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(50, "main"), upper}
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the pass before #50 closed: %v", err)
	}
	requireVerdicts(t, "before #50 closed", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-50": windowFree(50), "head-51": windowFree(51)})
	return r, fake, upper
}

func TestALowerLayerGitHubAnswersClosedLeavesTheChain(t *testing.T) {
	t.Parallel()
	merged := func(g *windowTestGitHub) {
		pull := windowTestPull(50, "main")
		pull["state"] = "MERGED"
		g.direct[50] = pull
		rest := windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
		rest["state"], rest["merged"], rest["merged_at"], rest["merge_commit_sha"] = "closed", true, "2026-03-01T00:00:00Z", "merge-50"
		g.rest[50] = rest
	}
	for _, row := range []struct {
		name  string
		set   func(*testing.T, *WindowReconcile, *windowTestGitHub)
		state string
		reads map[string]int
	}{
		{"merged", func(_ *testing.T, _ *WindowReconcile, g *windowTestGitHub) { merged(g) }, "merged", map[string]int{"acme/widgets#50": 1}},
		{"closed", func(_ *testing.T, _ *WindowReconcile, g *windowTestGitHub) {
			pull := windowTestPull(50, "main")
			pull["state"] = "CLOSED"
			g.direct[50] = pull
			rest := windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
			rest["state"] = "closed"
			g.rest[50] = rest
		}, "closed", map[string]int{"acme/widgets#50": 1}},
		{"merged, with a read its issue link owes", func(t *testing.T, r *WindowReconcile, g *windowTestGitHub) {
			merged(g)
			linkPull(t, t.Context(), r.pool, "LINK-1", "https://github.com/acme/widgets/pull/50")
		}, "merged", map[string]int{"acme/widgets#50": 1}},
		{"merged, with its close event during the read", func(t *testing.T, r *WindowReconcile, g *windowTestGitHub) {
			merged(g)
			ctx := t.Context()
			g.beforeDirect = sync.OnceFunc(func() {
				if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
					`{"kind":"pr","action":"closed","repo":"acme/widgets","number":"50","head_sha":"head-50","base_ref":"main","draft":"false"}`); err != nil {
					t.Error(err)
				}
				at := time.Now()
				if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
					Repo: "acme/widgets", Number: 50, HeadSHA: "head-50", HeadRef: "branch-50", BaseRef: "main", State: "merged",
					MergeCommitSHA: "merge-50", MergedAt: &at, FromEvent: true, EventAt: &at,
				}); err != nil {
					t.Error(err)
				}
			})
		}, "merged", map[string]int{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, upper := seedStackedLayers(t)
			ctx := t.Context()

			fake.mu.Lock()
			fake.pulls = []map[string]any{upper}
			row.set(t, r, fake)
			fake.mu.Unlock()
			for pass := range 2 {
				step := fmt.Sprintf("pass %d after #50 closed", pass+1)
				if err := r.Pass(ctx); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				want := map[string]string{"head-51": "action_required Not judged: #51 waits for its stack"}
				if got := windowVerdicts(t, ctx, r.pool); !maps.Equal(got, want) {
					t.Errorf("%s: the window judges %v, want %v", step, got, want)
				}
				if got := windowSelection(t, ctx, r.pool); !slices.Equal(got, []int{51}) {
					t.Errorf("%s: ReadWindow answers %v, want #51 alone: #50 is no layer once it closed", step, got)
				}
				if got := readHead(t, ctx, r.pool, "acme/widgets", 50); got.State != row.state {
					t.Errorf("%s: #50's head row is %s, want %s as GitHub answered", step, got.State, row.state)
				}
				if got := windowRESTReads(fake); !maps.Equal(got, row.reads) {
					t.Errorf("%s: the passes read %v over REST, want %v", step, got, row.reads)
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}

func TestAClosedLayerWhoseRepairDoesNotSettleGivesNoNewSuccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		set  func(*windowTestGitHub)
	}{
		{"a 403 that is no rate limit", func(g *windowTestGitHub) { g.restForbidden = true }},
		{"no such pull request", func(g *windowTestGitHub) { delete(g.rest, 50) }},
		{"a server error", func(g *windowTestGitHub) { g.restRefused = true }},
		{"an answer that it is open", func(g *windowTestGitHub) {
			g.rest[50] = windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, upper := seedStackedLayers(t)
			ctx := t.Context()
			merged := windowTestPull(50, "main")
			merged["state"], merged["updatedAt"] = "MERGED", "2026-03-01T00:00:00Z"
			rest := windowRESTPullAt(50, "LINK-1: the work", "main", "head-50")
			rest["state"], rest["merged"], rest["merged_at"], rest["merge_commit_sha"] = "closed", true, "2026-03-01T00:00:00Z", "merge-50"
			fake.mu.Lock()
			fake.pulls, fake.direct[50], fake.rest[50] = []map[string]any{upper}, merged, rest
			row.set(fake)
			fake.mu.Unlock()
			judge := func(step string, verdicts map[string]string, selection []int) {
				t.Helper()
				if got := windowVerdicts(t, ctx, r.pool); !maps.Equal(got, verdicts) {
					t.Errorf("%s: the window judges %v, want %v", step, got, verdicts)
				}
				if got := windowSelection(t, ctx, r.pool); !slices.Equal(got, selection) {
					t.Errorf("%s: ReadWindow answers %v, want %v", step, got, selection)
				}
				if got := readHead(t, ctx, r.pool, "acme/widgets", 50); got.State != "open" {
					t.Errorf("%s: #50's head row is %s, want open: no read of GitHub settled it", step, got.State)
				}
				if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#50": 1}; !maps.Equal(got, want) {
					t.Errorf("%s: the window read %v over REST, want %v: one read, no retry", step, got, want)
				}
				if t.Failed() {
					t.FailNow()
				}
			}
			unjudged := map[string]string{"head-51": "action_required Not judged: #51 waits for its stack"}
			for pass := range 2 {
				step := fmt.Sprintf("pass %d after #50 merged", pass+1)
				if err := r.Pass(ctx); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				judge(step, unjudged, []int{51})
			}
			for _, kept := range []struct {
				step    string
				payload map[string]any
			}{
				{"after a late event older than the read that says #50 is open", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "open", "updated_at": "2026-02-01T00:00:00Z"}},
				{"after an event newer than the read that says #50 is closed", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "closed", "updated_at": "2026-03-01T12:00:00Z"}},
				{"after an open event tied with the latest closed event", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "open", "updated_at": "2026-03-01T12:00:00Z"}},
				{"after an event with no time that says #50 is open", map[string]any{"kind": "pr", "action": "labeled",
					"number": "50", "head_sha": "head-50", "base_ref": "main", "state": "open"}},
			} {
				recordWindowPayload(t, ctx, r.pool, kept.payload)
				judge(kept.step, unjudged, []int{51})
			}
			recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "reopened", "number": "50",
				"head_sha": "head-50", "base_ref": "main", "state": "open", "draft": "false", "updated_at": "2026-03-02T00:00:00Z"})
			judge("after an event newer than the read that says #50 is open again", map[string]string{"head-51": windowFree(51)}, []int{50, 51})
		})
	}
}

func approvalCheckSuiteIgnoringTheFilter(app int64, commit string, runs ...any) map[string]any {
	suite := approvalCheckSuite(app, commit, runs...)
	suite["filterIgnored"] = true
	return suite
}

func runIgnoringTheFilter(run map[string]any) map[string]any {
	run["filterIgnored"] = true
	return run
}

func windowSelection(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	numbers := make([]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		numbers[i] = p.Head.Number
	}
	return numbers
}

func seedIssueLinkWindow(t *testing.T, ctx context.Context, pool *store.Pool, attributed string) {
	t.Helper()
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 3)
	seedGadgetsIssue(t, ctx, pool, 1)
	seedGadgetsIssue(t, ctx, pool, 2)
	for key, rank := range map[string]string{"LINK-1": "0010", "LINK-2": "0020", "LINK-3": "0030", "GDGT-1": "0010", "GDGT-2": "0030"} {
		setIssueRank(t, ctx, pool, key, rank)
	}
	seedReadyPull(t, ctx, pool, 20, attributed)
	seedReadyPull(t, ctx, pool, 30, "LINK-2")
}

func windowRankBy(t *testing.T, ctx context.Context, pool *store.Pool, a *Attributor, number int) string {
	t.Helper()
	s, err := a.LoadWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	for _, pr := range s.PullRequests {
		switch {
		case pr.Number != number:
			continue
		case !pr.Rank.Known:
			return "not read"
		case !pr.Rank.HasIssue:
			return "no issue"
		}
		return pr.Rank.IssueKey
	}
	t.Fatalf("#%d is not in the window's snapshot", number)
	return ""
}

func setIssueRank(t *testing.T, ctx context.Context, pool *store.Pool, key, rank string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update issues set rank = $2 where key = $1`, key, rank); err != nil {
		t.Fatalf("give %s the board rank %s: %v", key, rank, err)
	}
}

func requireVerdicts(t *testing.T, step string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the window judges %v, want %v", step, got, want)
	}
}

func windowFree(n int) string {
	return fmt.Sprintf("success No ready pull request of higher delivery rank conflicts with #%d", n)
}
