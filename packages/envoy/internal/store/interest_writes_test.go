package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// UpsertPlanned returns the failure of its preliminary bucket read rather than comparing the
// unread row's zero revision against the plan's revision and reporting ErrInterestPlanConflict,
// and it leaves the stored row unchanged.
func TestUpsertPlannedPreservesItsPreliminaryReadErrorAndWritesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)

	const (
		sessionID = "ses_upsert_planned_read_error"
		initial   = "notifications.dispatch.issue.KEY-1.>"
		added     = "notifications.dispatch.issue.KEY-2.>"
	)
	own := contracts.LegacyAgentSubject(sessionID)
	live := t.Context()

	seedPlan, err := reg.PlanInterest(live, sessionID, []string{own, initial})
	if err != nil {
		t.Fatalf("plan the initial registration: %v", err)
	}
	seeded, _, err := reg.UpsertPlanned(live, Interest{SessionID: sessionID, MachineID: "m1", Dir: "/work/seed"}, seedPlan, nil)
	if err != nil {
		t.Fatalf("seed the stored interest: %v", err)
	}

	before, beforeRev, err := reg.RefreshAt(live, sessionID)
	if err != nil {
		t.Fatalf("read seeded interest: %v", err)
	}
	if beforeRev == 0 {
		t.Fatalf("seeded interest revision = 0, want nonzero")
	}
	if !slices.Equal(before.Topics, seeded.Topics) {
		t.Fatalf("seeded stored topics = %v, want %v", before.Topics, seeded.Topics)
	}

	plan, err := reg.PlanInterest(live, sessionID, []string{own, added})
	if err != nil {
		t.Fatalf("plan the update: %v", err)
	}
	if plan.Revision != beforeRev {
		t.Fatalf("plan.Revision = %d, want seeded revision %d", plan.Revision, beforeRev)
	}
	if !slices.Contains(plan.Topics, added) {
		t.Fatalf("planned topics = %v, want new topic %s", plan.Topics, added)
	}

	canceled, cancel := context.WithCancel(live)
	cancel()

	_, _, err = reg.UpsertPlanned(canceled, Interest{SessionID: sessionID, MachineID: "m2", Dir: "/work/updated"}, plan, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInterestPlanConflict) {
		t.Fatalf("UpsertPlanned answered %v after its preliminary read failed, want context.Canceled and not ErrInterestPlanConflict", err)
	}

	after, afterRev, err := reg.RefreshAt(live, sessionID)
	if err != nil {
		t.Fatalf("read stored interest after failed UpsertPlanned: %v", err)
	}
	if afterRev != beforeRev || !reflect.DeepEqual(after, before) {
		t.Fatalf("stored interest after failed UpsertPlanned = %+v at revision %d, want unchanged %+v at revision %d", after, afterRev, before, beforeRev)
	}
}
