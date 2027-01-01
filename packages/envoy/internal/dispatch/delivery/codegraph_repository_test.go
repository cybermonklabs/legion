package delivery

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// defaultBranchEdited is the envelope the normalizer makes of GitHub's `repository` `edited` event
// that moves acme/widgets' default branch from main to stable.
func defaultBranchEdited(t *testing.T, repositoryID int64) contracts.Envelope {
	t.Helper()
	delivery := testID(t)
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "repository", Delivery: delivery, EventID: "event-" + delivery, TraceID: "trace-" + delivery,
		Body: map[string]any{
			"action":       "edited",
			"changes":      map[string]any{"default_branch": map[string]any{"from": "main"}},
			"repository":   map[string]any{"id": float64(repositoryID), "name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}, "default_branch": "stable"},
			"installation": map[string]any{"id": float64(7)},
		}}, "@legion")
	if len(items) != 1 {
		t.Fatalf("the default-branch change of repository %d makes %d envelopes, want 1", repositoryID, len(items))
	}
	return items[0]
}

func (r *codegraphGapRig) defaultBranch(repositoryID int64) string {
	r.t.Helper()
	var branch string
	if err := r.pool.QueryRow(r.ctx, `select default_branch from codegraph_sources where test and repository_id = $1`, repositoryID).Scan(&branch); err != nil {
		r.t.Fatalf("read the default branch of repository %d: %v", repositoryID, err)
	}
	return branch
}

// defaultBranchHook is the hook cmd/dispatch wires (codegraphDefaultBranch); it fails its first
// failures calls as a write the database refused.
func (r *codegraphGapRig) defaultBranchHook(failures int64) (func(context.Context, CodegraphDefaultBranch) error, *atomic.Int64) {
	var calls atomic.Int64
	return func(ctx context.Context, change CodegraphDefaultBranch) error {
		if calls.Add(1) <= failures {
			return errors.New("the change's transaction failed")
		}
		_, err := r.admin.DefaultBranchChanged(ctx, change.RepositoryID, change.From, change.To)
		return err
	}, &calls
}

// GitHub's `repository` `edited` event that changes a CodeGraph source's default branch reaches the
// scheduler through the intake: the source moves to the new branch and its chain is marked due
// (ruling 213 item 5). It is no authority event: it ends no authority. The same event in an
// envelope GitHub did not send changes nothing.
//
// Fails where the intake hands a repository edited event nowhere: the source stays on main.
func TestARepositoryEditedEventMovesTheCodegraphSourcesDefaultBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	rig := newCodegraphGapRig(t, ctx, pool)
	logs := captureIntakeLogs(t)
	observer := intakeTestClient(t)
	in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	hook, calls := rig.defaultBranchHook(0)
	in.codegraphBranch = hook
	stop := runIntake(t, in)
	defer stop()
	awaitBoundDurable(t, observer)
	base := rig.due()

	agent := defaultBranchEdited(t, gapSourceID)
	agent.Source = "agent"
	if err := observer.Publish(agent); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, observer)
	if got := calls.Load(); got != 0 || rig.defaultBranch(gapSourceID) != "main" {
		t.Fatalf("control: an edited event GitHub did not send reached CodeGraph %d times and left the branch %q", got, rig.defaultBranch(gapSourceID))
	}
	if err := observer.Publish(defaultBranchEdited(t, gapSourceID)); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, observer)
	if branch := rig.defaultBranch(gapSourceID); branch != "stable" {
		t.Fatalf("the source's default branch is %q after GitHub's edited event, want stable", branch)
	}
	rig.awaitMarked(base, map[int64]int64{gapSourceID: 1, gapOtherSourceID: 0}, "the default-branch change")
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: applied a GitHub authority event" {
			t.Fatalf("the default-branch change was applied as an authority event: %v", record)
		}
	}
}

// A default-branch change whose CodeGraph write fails is not lost: the intake hands the event back
// and its redelivery changes the branch, as a failed push mark is.
//
// Fails where a failed change is acknowledged: the branch stays main.
func TestADefaultBranchChangeWhoseWriteFailedIsAppliedAtItsRedelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	rig := newCodegraphGapRig(t, ctx, pool)
	observer := intakeTestClient(t)
	in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	hook, calls := rig.defaultBranchHook(1)
	in.codegraphBranch = hook
	stop := runIntake(t, in)
	defer stop()
	awaitBoundDurable(t, observer)
	if err := observer.Publish(defaultBranchEdited(t, gapSourceID)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return calls.Load() >= 2 }, func() string {
		return "CodeGraph was handed the change " + strconv.FormatInt(calls.Load(), 10) + " times, want twice: once failed, and again at the redelivery"
	})
	awaitAcknowledged(t, observer)
	if branch := rig.defaultBranch(gapSourceID); branch != "stable" {
		t.Fatalf("the source's default branch is %q after the redelivery, want stable", branch)
	}
}
