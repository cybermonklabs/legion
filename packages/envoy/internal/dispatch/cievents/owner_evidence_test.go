package cievents

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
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
	hideCIEvidenceRows(t, pool, "ci_lane_head_holds")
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
		lane, err := laneAt(ctx, q, sha)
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
	if _, err := laneAt(store.WithOwnerRules(viewer, t.Name(), nil), request, sha); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared lane read = %v; want owner-rule refusal", err)
	}
	other, err := laneAt(ctx, request, headSHA(10023))
	if err != nil || other.covered || other.heldRow || other.heldByCheck {
		t.Fatalf("another head inherited lane evidence: %+v, %v", other, err)
	}
}

func laneAt(ctx context.Context, q store.Queryer, sha string) (laneState, error) {
	lanes, err := lanesOf(ctx, q, askHeads([]HeadRef{{Repo: testRepo, SHA: sha}}))
	if err != nil {
		return laneState{}, err
	}
	return lanes[0], nil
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
	request := storetest.Request(t, database).Pool
	viewer := store.WithViewer(ctx, store.Viewer{Open: true})
	ctx = store.WithOwnerRules(viewer, t.Name(), []store.OwnerRule{store.OwnerReadsCIReceiptGaps})
	asked := askHeads([]HeadRef{{Repo: testRepo, SHA: sha}})
	assertGaps := func(want bool) {
		t.Helper()
		records := make([]headRecord, 1)
		if err := readReceiptGaps(ctx, request, asked, records); err != nil {
			t.Fatal(err)
		}
		expected := []Gap(nil)
		if want {
			expected = []Gap{{Name: "ci/required", FromStatus: true, Reason: GapCICopyNotApplied}}
		}
		if !slices.Equal(records[0].Missing, expected) {
			t.Fatalf("receipt gaps = %+v; want %+v", records[0].Missing, expected)
		}
		if _, err := request.Exec(ctx, `select from ci_receipt_uncovered`); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("a raw read of the uncovered receipts answers %v; want SQLSTATE 42501", err)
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
	records := make([]headRecord, 1)
	if err := readReceiptGaps(store.WithOwnerRules(viewer, t.Name(), nil), request, asked, records); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared receipt read = %v; want owner-rule refusal", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := readReceiptGaps(canceled, request, asked, records); !errors.Is(err, context.Canceled) {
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
	hideCIEvidenceRows(t, pool, "ci_commit_statuses", "ci_lane_head_holds")
	request := storetest.Request(t, database).Pool
	ctx = store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Open: true}), t.Name(), []store.OwnerRule{
		store.OwnerReadsCILaneEvidence, store.OwnerReadsCIReceiptGaps,
	})
	head, err := Read(ctx, request, testRepo, sha)
	if err != nil || head.Known || len(head.Statuses) != 0 || len(head.Runs) != 0 {
		t.Fatalf("CI record leaked hidden content: %+v, %v", head, err)
	}
	if lane, err := laneAt(ctx, request, sha); err != nil || lane.op != contracts.LaneActivate {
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
