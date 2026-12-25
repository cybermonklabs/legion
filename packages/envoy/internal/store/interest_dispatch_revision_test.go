package store

import (
	"slices"
	"testing"
)

func TestAppliedDispatchRemovalRequiresItsOriginalInterestRevision(t *testing.T) {
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	registry, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	const topic = "notifications.dispatch.issue.KEY-1.>"
	item := Interest{SessionID: "ses_pending_removal_revision", MachineID: "machine"}
	if _, err := registry.UpsertWithin(ctx, item, []string{topic}, nil); err != nil {
		t.Fatal(err)
	}
	generation, err := registry.BeginInterestScope(ctx, item.SessionID, nil)
	if err != nil || generation == "" {
		t.Fatalf("begin scope: generation %q, error %v", generation, err)
	}
	if err := registry.ArmInterestScope(ctx, item.SessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SettleInterestScope(ctx, item.SessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
	_, original, err := registry.RefreshAtLeader(ctx, item.SessionID)
	if err != nil || original == 0 {
		t.Fatalf("old interest revision = %d, error %v", original, err)
	}
	request := DispatchInterestRemoval{
		OperationID: 42, SessionID: item.SessionID, Topics: []string{topic}, ScopeRevision: "scope", InterestRevision: original,
	}
	if applied, err := registry.ApplyDispatchInterestRemoval(ctx, request, generation, nil); !applied || err != nil {
		t.Fatalf("initial removal: applied %t, error %v", applied, err)
	}
	if row, _, err := registry.RefreshAtLeader(ctx, item.SessionID); err != nil || len(row.Topics) != 0 {
		t.Fatalf("initial removal left topics %q, error %v", row.Topics, err)
	}
	if _, err := registry.UpsertWithin(ctx, item, []string{topic}, nil); err != nil {
		t.Fatal(err)
	}
	row, refollowed, err := registry.RefreshAtLeader(ctx, item.SessionID)
	if err != nil || refollowed <= original || !slices.Equal(row.Topics, []string{topic}) {
		t.Fatalf("refollow returned revision %d and topics %q, error %v", refollowed, row.Topics, err)
	}
	if applied, err := registry.ApplyDispatchInterestRemoval(ctx, request, generation, nil); !applied || err != nil {
		t.Fatalf("retry with original interest revision: applied %t, error %v", applied, err)
	}
	if row, revision, applied, err := registry.AppliedDispatchInterestRemoval(ctx, request, generation); !applied || err != nil ||
		revision != refollowed || !slices.Equal(row.Topics, []string{topic}) {
		t.Fatalf("original marker after refollow: applied %t, revision %d, topics %q, error %v", applied, revision, row.Topics, err)
	}

	withDifferentRevision := request
	withDifferentRevision.InterestRevision = refollowed
	if applied, err := registry.ApplyDispatchInterestRemoval(ctx, withDifferentRevision, generation, nil); applied || err != nil {
		t.Errorf("retry with current interest revision: applied %t, want false, error %v", applied, err)
	}
	if _, _, applied, err := registry.AppliedDispatchInterestRemoval(ctx, withDifferentRevision, generation); applied || err != nil {
		t.Errorf("read marker with current interest revision: applied %t, want false, error %v", applied, err)
	}
	if row, revision, err := registry.RefreshAtLeader(ctx, item.SessionID); err != nil || revision != refollowed || !slices.Equal(row.Topics, []string{topic}) {
		t.Fatalf("retry changed the refollow: revision %d, topics %q, error %v", revision, row.Topics, err)
	}
}
