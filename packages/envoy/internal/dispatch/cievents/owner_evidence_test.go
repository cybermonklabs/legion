package cievents

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCILaneEvidenceReadsHiddenCoversAndHoldsInTheRequestSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	activatedLongAgo(t, pool)
	sha := headSHA(10022)
	if _, err := pool.Exec(ctx, `insert into ci_lane_head_holds
		(generation, repo, head_sha, held_at, cause_kind, cause_delivery)
		values (1, $1, $2, now(), 'check_run', 'hidden-hold')`, testRepo, sha); err != nil {
		t.Fatal(err)
	}
	hideCIEvidenceRows(t, pool, "ci_lane_covers", "ci_lane_head_holds")
	request := storetest.Request(t, database).Pool
	viewer := store.WithViewer(ctx, store.Viewer{Open: true})
	ctx = store.WithOwnerRules(viewer, t.Name(), []store.OwnerRule{store.OwnerReadsCILaneEvidence})
	tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	assertLane := func(q store.Queryer, covered bool) {
		t.Helper()
		lane, err := laneOf(ctx, q, testRepo, sha)
		if err != nil || lane.covered != covered || !lane.heldRow || !lane.heldByCheck || lane.activation != 1 {
			t.Fatalf("lane = %+v, %v; want covered=%t with the check hold and activation 1", lane, err, covered)
		}
		var role string
		var raw int
		if err := q.QueryRow(ctx, `select current_user::text, (select count(*) from ci_lane_head_holds)`).Scan(&role, &raw); err != nil || role != store.RequestRole || raw != 0 {
			t.Fatalf("after lane read role=%s raw holds=%d, %v; want dispatch_app and no raw holds", role, raw, err)
		}
	}
	assertLane(tx, false)
	if _, err := pool.Exec(ctx, `insert into ci_lane_covers
		(generation, repo, head_sha, covered_at, covered_delivery) values (1, $1, $2, now(), 'hidden-cover')`, testRepo, sha); err != nil {
		t.Fatal(err)
	}
	assertLane(tx, false)
	assertLane(request, true)
	if _, err := laneOf(store.WithOwnerRules(viewer, t.Name(), nil), request, testRepo, sha); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared lane read = %v; want owner-rule refusal", err)
	}
	other, err := laneOf(ctx, request, testRepo, headSHA(10023))
	if err != nil || other.covered || other.heldRow || other.heldByCheck {
		t.Fatalf("another head inherited lane evidence: %+v, %v", other, err)
	}
}

func TestCIReceiptGapsReadOnlyTheRequestedHeadAndKeepCoverageRules(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	activatedLongAgo(t, pool)
	sha := headSHA(10022)
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
		values ($1, 1, $2, 'status', 0, 'ci/required', 0, 'missing-status', $3, 10, now()),
			($1, 1, $4, 'check_run', 1, 'another-head', 0, 'other-head', $3, 10, now()),
			('another/repo', 1, $2, 'check_run', 2, 'another-repo', 0, 'other-repo', $3, 10, now())`, testRepo, sha, testEpoch, headSHA(10023)); err != nil {
		t.Fatal(err)
	}
	hideCIEvidenceRows(t, pool, "ci_receipt_debts", "ci_lane_covers")
	request := storetest.Request(t, database).Pool
	viewer := store.WithViewer(ctx, store.Viewer{Open: true})
	ctx = store.WithOwnerRules(viewer, t.Name(), []store.OwnerRule{store.OwnerReadsCIReceiptGaps})
	assertGaps := func(want bool) {
		t.Helper()
		var head Head
		if err := head.readReceiptGaps(ctx, request, testRepo, sha); err != nil {
			t.Fatal(err)
		}
		expected := []Gap(nil)
		if want {
			expected = []Gap{{Name: "ci/required", FromStatus: true, Reason: GapCICopyNotApplied}}
		}
		if !slices.Equal(head.Missing, expected) {
			t.Fatalf("receipt gaps = %+v; want %+v", head.Missing, expected)
		}
		var raw int
		if err := request.QueryRow(ctx, `select count(*) from ci_receipt_uncovered`).Scan(&raw); err != nil || raw != 0 {
			t.Fatalf("raw uncovered receipts=%d, %v; want none", raw, err)
		}
	}
	assertGaps(true)
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ('missing-status', 'ci_status');
		insert into ci_event_held (delivery_id, effect) values ('missing-status', 'ci_status')`); err != nil {
		t.Fatal(err)
	}
	assertGaps(true)
	if _, err := pool.Exec(ctx, `delete from ci_event_held where delivery_id = 'missing-status'`); err != nil {
		t.Fatal(err)
	}
	assertGaps(false)
	if _, err := pool.Exec(ctx, `delete from applied_deliveries where delivery_id = 'missing-status';
		update ci_lane_controls set stream_seq = 20`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_lane_covers (generation, repo, head_sha, covered_at, covered_delivery)
		values (1, $1, $2, now(), 'receipt-cover')`, testRepo, sha); err != nil {
		t.Fatal(err)
	}
	assertGaps(false)
	if _, err := pool.Exec(ctx, `update ci_receipt_debts set raw_stream = 'ENVOY_CI_COPIES' where delivery_guid = 'missing-status'`); err != nil {
		t.Fatal(err)
	}
	assertGaps(true)
	var head Head
	if err := head.readReceiptGaps(store.WithOwnerRules(viewer, t.Name(), nil), request, testRepo, sha); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared receipt read = %v; want owner-rule refusal", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := head.readReceiptGaps(canceled, request, testRepo, sha); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled receipt read = %v; want cancellation", err)
	}
}

func TestCIRecordOwnerEvidenceDoesNotElevateItsContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	activatedLongAgo(t, pool)
	sha := headSHA(10022)
	statusAt(t, pool, sha, "ci/private", 10022, time.Now(), 1)
	hideCIEvidenceRows(t, pool, "ci_commit_statuses", "ci_lane_covers", "ci_lane_head_holds", "ci_receipt_debts")
	request := storetest.Request(t, database).Pool
	ctx = store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Open: true}), t.Name(), []store.OwnerRule{
		store.OwnerReadsCILaneEvidence, store.OwnerReadsCIReceiptGaps,
	})
	head, err := Read(ctx, request, testRepo, sha)
	if err != nil || head.Known || len(head.Statuses) != 0 || len(head.Runs) != 0 {
		t.Fatalf("CI record leaked hidden content: %+v, %v", head, err)
	}
	if lane, err := laneOf(ctx, request, testRepo, sha); err != nil || lane.op != contracts.LaneActivate {
		t.Fatalf("the permitted operational lane read failed: %+v, %v", lane, err)
	}
}

func hideCIEvidenceRows(t *testing.T, pool *store.Pool, relations ...string) {
	t.Helper()
	for _, relation := range relations {
		if _, err := pool.Exec(t.Context(), `alter table `+pgx.Identifier{"public", relation}.Sanitize()+` enable row level security;
			create policy ci_evidence_probe on `+pgx.Identifier{"public", relation}.Sanitize()+` as restrictive to dispatch_app
			using (false) with check (false)`); err != nil {
			t.Fatal(err)
		}
	}
}
