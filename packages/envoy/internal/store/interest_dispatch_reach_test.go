package store

import (
	"errors"
	"slices"
	"testing"
)

func TestPendingInterestScopeBlocksAnotherWriterAndStaleRemoval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	first, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	second, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	const (
		sessionID = "ses_dispatch_guard_race"
		legacy    = "notifications.dispatch.issue.KEY-1.>"
		canonical = "notifications.dispatch.issue.KEY.KEY-1.>"
		other     = "notifications.dispatch.issue.KEY-2.>"
	)
	if _, err := first.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "old-machine"}, []string{legacy, canonical, other}, nil); err != nil {
		t.Fatal(err)
	}
	original, err := first.BeginInterestScope(ctx, sessionID, nil)
	if err != nil || original == "" {
		t.Fatalf("begin initial scope: generation %q, error %v", original, err)
	}
	if err := first.SettleInterestScope(ctx, sessionID, original, nil); err != nil {
		t.Fatal(err)
	}

	changing, err := first.BeginInterestScope(ctx, sessionID, nil)
	if err != nil || changing == "" || changing == original {
		t.Fatalf("begin replacement scope: generation %q, error %v", changing, err)
	}
	if generation, err := second.BeginInterestScope(ctx, sessionID, nil); generation != "" || !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("begin another replacement while the first can still write: generation %q, error %v", generation, err)
	}
	if err := second.SettleInterestScope(ctx, sessionID, original, nil); !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("settle using old scope: %v", err)
	}
	row, revision, err := second.RefreshAtLeader(ctx, sessionID)
	if err != nil || revision == 0 {
		t.Fatalf("read pending row: revision %d, error %v", revision, err)
	}
	if generation, ready := row.ReachScope(); generation != changing || ready {
		t.Fatalf("scope after the competing writer: generation %q, ready %v", generation, ready)
	}
	removal := DispatchInterestRemoval{OperationID: 42, SessionID: sessionID, Topics: []string{legacy}, ScopeRevision: "previous-scope", InterestRevision: revision}
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, original, nil); applied || err != nil {
		t.Fatalf("remove with stale authority and the current interest revision: applied %v, error %v", applied, err)
	}
	if _, err := first.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "new-machine"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := first.SettleInterestScope(ctx, sessionID, changing, nil); err != nil {
		t.Fatal(err)
	}
	row, revision, err = second.RefreshAtLeader(ctx, sessionID)
	if err != nil || row.MachineID != "new-machine" || !slices.Contains(row.Topics, legacy) || !slices.Contains(row.Topics, canonical) {
		t.Fatalf("settled replacement row = %+v, error %v", row, err)
	}
	removal.InterestRevision = revision
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, original, nil); applied || err != nil {
		t.Fatalf("remove with stale authority after the replacement settles: applied %v, error %v", applied, err)
	}

	removal.ScopeRevision = "replacement-scope"
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, changing, nil); !applied || err != nil {
		t.Fatalf("remove with the new scope and same row revision: applied %v, error %v", applied, err)
	}
	row, _, err = first.RefreshAtLeader(ctx, sessionID)
	if err != nil || !slices.Equal(row.Topics, []string{other}) {
		t.Fatalf("stored subscriptions = %q, want only %q, error %v", row.Topics, other, err)
	}

	if _, err := first.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "new-machine"}, []string{legacy}, nil); err != nil {
		t.Fatal(err)
	}
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, changing, nil); !applied || err != nil {
		t.Fatalf("replay the applied operation after refollowing the topic: applied %v, error %v", applied, err)
	}
	row, _, err = first.RefreshAtLeader(ctx, sessionID)
	if err != nil || !slices.Equal(row.Topics, []string{legacy, other}) {
		t.Fatalf("the replay changed the refollowed subscriptions: topics %q, error %v", row.Topics, err)
	}
	removal.Topics = []string{other}
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, changing, nil); applied || err != nil {
		t.Fatalf("replay the same operation with other topics: applied %v, error %v", applied, err)
	}
	row, _, err = first.RefreshAtLeader(ctx, sessionID)
	if err != nil || !slices.Equal(row.Topics, []string{legacy, other}) {
		t.Fatalf("the mismatched replay changed subscriptions: topics %q, error %v", row.Topics, err)
	}
}
