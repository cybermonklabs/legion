package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	// laneEvidenceVersion is the CI lane evidence model's migration (20261230053321_ci_lane_evidence).
	laneEvidenceVersion = 20261230053321
	// laneEvidencePredecessor is the newest migration before it, the last of the release before it.
	laneEvidencePredecessor = 20261229230807
)

// The gap statements of the release before the evidence model (the base 722b0eac), copied as that
// release sends them, so a test can run them on the evidence model's schema as a rolled-back image
// does.
const (
	// storeCIGaps' check for a retention prefix an operator row records
	// (internal/dispatch/delivery/ci_event_intake_gaps.go@722b0eac:298-299).
	lastReleasePurgeCovered = `select exists (select 1 from ci_event_gaps
				where stream_epoch = $1 and operator_purge and first_seq <= $2 and last_seq >= $3)`
	// storeCIGaps' merge into the newest open row of the same kind (ci_event_intake_gaps.go@722b0eac:318-330).
	lastReleaseMerge = `with prior as materialized (
			select id from ci_event_gaps where stream_epoch = $1 and closed_at is null and unmeasured = $7
				and ($7 or (first_seq <= $3::bigint + 1 and last_seq + 1 >= $2::bigint))
				and (not $7 or unapplied_from is not distinct from $8::bigint)
			order by id desc limit 1 for update
		), extended as (
			update ci_event_gaps set
				first_seq = least(first_seq, $2), last_seq = greatest(last_seq, $3),
				gap_from = least(gap_from, $4), gap_to = greatest(gap_to, $5)
			where id = (select id from prior) and (not $6 or first_seq > $2 or last_seq < $3)
			returning id
		)
		select id, exists (select 1 from extended) from prior`
	// storeCIGaps' insert where no row merges (ci_event_intake_gaps.go@722b0eac:335-336).
	lastReleaseInsert = `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, unapplied_from)
				values ($1, $2, $3, $4, $5, $6, $7) returning id`
	// storeCIGaps' promotion of an age alarm a retention prefix holds (ci_event_intake_gaps.go@722b0eac:351-352).
	lastReleasePromotion = `update ci_event_gaps set unmeasured = false, first_seq = unapplied_from, last_seq = unapplied_from
				where stream_epoch = $1 and unmeasured and unapplied_from between $2 and $3`
	// countCIGaps (ci_event_intake_gaps.go@722b0eac:365-367).
	lastReleaseCount = `update ci_event_gaps set counted_at = $1 where counted_at is null
		and ($2::bigint[] is null or stream_epoch = any($2))
		returning id, stream_epoch, first_seq, last_seq, gap_from, gap_to`
	// The watch's bind of a new position (ci_event_intake_gaps.go@722b0eac:252-254).
	lastReleasePositionBind = `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since)
			values ($1, 0, $2, $3, now(), $2, $4, $5, $6)`
	// The watch's update of a stored position (ci_event_intake_gaps.go@722b0eac:258-264).
	lastReleasePositionUpdate = `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6,
			last_applied_published_at = case when $8 or $9 then $7 else last_applied_published_at end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 or $9 then $7 else last_commit_at end
			where durable = $1 and worker = 0`
	// CaptureCILoss (internal/dispatch/cievents/repair_loss.go@722b0eac:107-119).
	lastReleaseCaptureLoss = `with previous as materialized (
		select id from ci_loss_recovery
		where $7 = 'unknown' and stream_epoch=$1 and first_seq=$2 and phase=$7 and unknown_reason=$8
		order by last_seq desc limit 1
	), extended as (
		update ci_loss_recovery set last_seq=$3, retained_through=greatest(retained_through,$4)
		where id=(select id from previous) and last_seq < $3
			and not exists (select 1 from ci_loss_recovery where (stream_epoch,first_seq,last_seq)=($1,$2,$3))
	)
	insert into ci_loss_recovery
		(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
	select $1,$2,$3,$4,$5,$6,$7,$8 where not exists (select 1 from previous)
	on conflict (stream_epoch, first_seq, last_seq) do nothing`
	// ci-purge's insert of its operator row (cmd/dispatch/ci_purge.go@722b0eac:83-84).
	lastReleasePurgeInsert = `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
			values ($1, $2, $3, $4, $5, $5, true, false)`
)

var laneEvidenceBase = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

func laneEvidenceAt(minute int) time.Time {
	return laneEvidenceBase.Add(time.Duration(minute) * time.Minute)
}

// laneEvidenceRow is one ci_event_gaps row of stream epoch 1 a fixture inserts.
type laneEvidenceRow struct {
	first, last int64
	from, to    time.Time
	closed      *time.Time
	counted     *time.Time
	unmeasured  bool
	anchor      *int64
	operator    bool
	reason      string
}

// insertPriorLaneGap inserts row with the columns the schema at laneEvidencePredecessor has, as a
// writer of that release stores it; row.reason is not stored.
func insertPriorLaneGap(t *testing.T, ctx context.Context, database *Store, row laneEvidenceRow) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to,
			closed_at, counted_at, unmeasured, unapplied_from, operator_purge)
		values (1, $1, $2, $3, $4, $5, $6, $7, $8, $9) returning id`,
		row.first, row.last, row.from, row.to, row.closed, row.counted, row.unmeasured, row.anchor, row.operator).Scan(&id); err != nil {
		t.Fatalf("insert the gap row %d..%d: %v", row.first, row.last, err)
	}
	return id
}

// insertEvidenceGap inserts row as the evidence model's writer stores it (cievents.InsertCIGap): with
// its reason and no durable proof.
func insertEvidenceGap(t *testing.T, ctx context.Context, database *Store, row laneEvidenceRow) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to,
			closed_at, counted_at, unmeasured, unapplied_from, operator_purge, reason, durable_proved)
		values (1, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, false) returning id`,
		row.first, row.last, row.from, row.to, row.closed, row.counted, row.unmeasured, row.anchor, row.operator, row.reason).Scan(&id); err != nil {
		t.Fatalf("insert the %s gap row %d..%d: %v", row.reason, row.first, row.last, err)
	}
	return id
}

// activateLaneEvidenceCover records an activation of the CI lane, an hour before laneEvidenceBase
// and published an hour after migration 20261228151437, under which a work row whose earliest copy
// is at laneEvidenceBase or later can cover (ci_loss_range_covered).
func activateLaneEvidenceCover(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
	execFixture(t, ctx, database, "record an activation of the CI lane under which a work row can cover",
		`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, published_at)
		select f.generation + 1, 'activate', 'lane-evidence', 'test', $1::timestamptz, 1, 0, 'lane-control:lane-evidence', '{}',
			f.migrated_at + interval '1 hour'
		from ci_lane_receipt_first f`, laneEvidenceAt(-60))
}

// coverLaneEvidenceWork inserts the work row first..last of epoch with its receipt coverage proved
// after its observation, and stops the test unless ci_loss_range_covered reads it covered.
func coverLaneEvidenceWork(t *testing.T, ctx context.Context, database *Store, epoch, first, last int64) {
	t.Helper()
	execFixture(t, ctx, database, fmt.Sprintf("insert the covered work row %d..%d of epoch %d", first, last, epoch),
		`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
			receipt_covered_at, receipt_covered_epoch) values ($1, $2, $3, $3, $4, $5, 'ready', $6, $7)`,
		epoch, first, last, laneEvidenceAt(0), laneEvidenceAt(1), laneEvidenceAt(200), epoch+1)
	var covered bool
	if err := database.Pool.QueryRow(ctx, `select ci_loss_range_covered(l) from ci_loss_recovery l
		where l.stream_epoch = $1 and l.first_seq = $2 and l.last_seq = $3`, epoch, first, last).Scan(&covered); err != nil {
		t.Fatalf("read whether the work row %d..%d of epoch %d is covered: %v", first, last, epoch, err)
	}
	if !covered {
		t.Fatalf("control: the work row %d..%d of epoch %d is not covered, so the fixture proves nothing", first, last, epoch)
	}
}

func laneEvidenceHold(t *testing.T, ctx context.Context, database *Store) *time.Time {
	t.Helper()
	var hold *time.Time
	if err := database.Pool.QueryRow(ctx, `select ci_lane_gap_to()`).Scan(&hold); err != nil {
		t.Fatalf("read the lane hold: %v", err)
	}
	return hold
}

func laneEvidenceHoldText(hold *time.Time) string {
	if hold == nil {
		return "NULL"
	}
	return hold.UTC().Format(time.RFC3339)
}

// laneEvidenceText is *v as text, or NULL.
func laneEvidenceText[T any](v *T) string {
	if v == nil {
		return "NULL"
	}
	return fmt.Sprint(*v)
}

func sameLaneHold(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// laneEvidenceGapRows is every ci_event_gaps row with the columns the schema at
// laneEvidencePredecessor has, in id order.
func laneEvidenceGapRows(t *testing.T, ctx context.Context, database *Store) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(format('%s: epoch %s %s..%s from %s to %s detected %s closed %s counted %s operator %s unmeasured %s anchor %s',
			id, stream_epoch, first_seq, last_seq, extract(epoch from gap_from), extract(epoch from gap_to), extract(epoch from detected_at),
			extract(epoch from closed_at), extract(epoch from counted_at), operator_purge, unmeasured, unapplied_from), '; ' order by id), '')
		from ci_event_gaps`).Scan(&rows); err != nil {
		t.Fatalf("read the gap rows: %v", err)
	}
	return rows
}

// X-0 (design §4.6, D-1): the release before the evidence model, run as a rolled-back image on the
// schema of 20261230053321, against rows the evidence model wrote. Every one of its gap statements
// (storeCIGaps' prefix check, merge, insert and promotion, countCIGaps, the watch's position bind and
// update, CaptureCILoss and ci-purge's insert, their text copied from 722b0eac) runs, and each row it
// writes or changes reads as section 5.4 says: a row it inserts has no reason and no durable proof;
// a merge keeps the earlier gap_from and the later gap_to (of a known row and of a guarded
// replacement alike); a promoted alarm becomes a known extent at its anchor; a row it marks counted
// is left out of the evidence model's count (counted_at is no longer null) and its copies are the
// counting baseline; a position it binds has no publish provenance, and one it moves keeps the
// provenance it had while the stored publish time moves away from it.
// Red on the base: migration 20261230053321 is absent, so the fixtures name columns that do not
// exist. Mutants: durable_proved added without a default (the old inserts fail), reason added with a
// default (the old rows carry a reason), and treating null-reason rows as new observations when
// reading the lane hold (the legacy row 16..18 stops holding at its own bound).
func TestTheLastReleasesGapStatementsRunOnTheLaneEvidenceSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, laneEvidenceVersion)
	at := laneEvidenceAt
	activateLaneEvidenceCover(t, ctx, database)
	prefix := insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 6, last: 8, from: at(10), to: at(20), counted: new(at(20)), reason: "metadata_prefix"})
	replacement := insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 6, last: 30, from: at(12), to: at(22), counted: new(at(22)),
		unmeasured: true, reason: "consumer_recreated"})
	alarm := insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 16, last: 16, from: at(30), to: at(40), counted: new(at(40)),
		unmeasured: true, anchor: new(int64(16)), reason: "oldest_uncommitted"})
	purge := insertEvidenceGap(t, ctx, database, laneEvidenceRow{first: 26, last: 28, from: at(50), to: at(60), closed: new(at(60)),
		operator: true, reason: "operator_purge"})
	execFixture(t, ctx, database, "insert the copy position as the evidence model leaves it after an apply", `insert into ci_event_positions
			(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created,
				behind_since, last_applied_published_epoch, last_applied_published_bound)
		values ('dispatch-ci-copies', 0, 5, $1, $1, 5, 1, 7, $1, 1, $1)`, at(9))
	execFixture(t, ctx, database, "insert a work row as the evidence model captures it under an unknown publish bound", `insert into ci_loss_recovery
			(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
		values (1, 6, 8, 40, $1, $2, 'unknown', 'publish_bound_unknown')`, at(10), at(20))

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	purgeCovered := func(first, last int64) bool {
		t.Helper()
		var covered bool
		if err := tx.QueryRow(ctx, lastReleasePurgeCovered, int64(1), first, last).Scan(&covered); err != nil {
			t.Fatalf("the last release's prefix check for %d..%d: %v", first, last, err)
		}
		return covered
	}
	if purgeCovered(6, 10) {
		t.Errorf("the last release's prefix check reads 6..10 recorded by an operator row; only 26..28 is")
	}
	if !purgeCovered(26, 27) {
		t.Errorf("the last release's prefix check does not read 26..27 inside the evidence model's operator row 26..28")
	}
	merge := func(first, last int64, from, to time.Time, retention, unmeasured bool) (id int64, extended, found bool) {
		t.Helper()
		err := tx.QueryRow(ctx, lastReleaseMerge, int64(1), first, last, from, to, retention, unmeasured, (*int64)(nil)).Scan(&id, &extended)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, false
		}
		if err != nil {
			t.Fatalf("the last release's merge of %d..%d: %v", first, last, err)
		}
		return id, extended, true
	}
	insert := func(first, last int64, from, to time.Time) int64 {
		t.Helper()
		var id int64
		if err := tx.QueryRow(ctx, lastReleaseInsert, int64(1), first, last, from, to, false, (*int64)(nil)).Scan(&id); err != nil {
			t.Fatalf("the last release's insert of %d..%d: %v", first, last, err)
		}
		return id
	}
	if id, extended, found := merge(6, 10, at(5), at(25), true, false); !found || id != prefix || !extended {
		t.Errorf("the last release's merge of the retention prefix 6..10 answered row %d (found %t, extended %t), want the metadata prefix %d extended",
			id, found, extended, prefix)
	}
	if id, extended, found := merge(31, 31, at(15), at(27), false, true); !found || id != replacement || !extended {
		t.Errorf("the last release's merge of a consumer re-creation at 31 answered row %d (found %t, extended %t), want the guarded replacement %d extended",
			id, found, extended, replacement)
	}
	if id, _, found := merge(36, 38, at(70), at(80), true, false); found {
		t.Errorf("the last release's merge of the retention prefix 36..38 found row %d, want none", id)
	}
	inserted := insert(36, 38, at(70), at(80))
	if id, _, found := merge(16, 18, at(35), at(45), true, false); found {
		t.Errorf("the last release's merge of the retention prefix 16..18 found row %d, want none", id)
	}
	holding := insert(16, 18, at(35), at(45))
	if tag, err := tx.Exec(ctx, lastReleasePromotion, int64(1), int64(16), int64(18)); err != nil {
		t.Fatalf("the last release's promotion under 16..18: %v", err)
	} else if tag.RowsAffected() != 1 {
		t.Errorf("the last release's promotion under 16..18 changed %d rows, want the alarm at 16 alone", tag.RowsAffected())
	}
	rows, err := tx.Query(ctx, lastReleaseCount, at(90), []int64{1})
	if err != nil {
		t.Fatalf("the last release's count: %v", err)
	}
	counted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (int64, error) {
		var id, epoch, first, last int64
		var from, to time.Time
		err := row.Scan(&id, &epoch, &first, &last, &from, &to)
		return id, err
	})
	if err != nil {
		t.Fatalf("the last release's count: %v", err)
	}
	slices.Sort(counted)
	if want := []int64{purge, inserted, holding}; !slices.Equal(counted, want) {
		t.Errorf("the last release's count marked rows %v, want %v: the evidence model's uncounted operator row and its own two inserts", counted, want)
	}
	if _, err := tx.Exec(ctx, lastReleasePositionUpdate, "dispatch-ci-copies", int64(1), int64(8), int64(8), int64(7), at(85), at(84), false, true); err != nil {
		t.Fatalf("the last release's position update: %v", err)
	}
	if _, err := tx.Exec(ctx, lastReleasePositionBind, "dispatch-ci", int64(5), at(9), int64(1), int64(7), at(9)); err != nil {
		t.Fatalf("the last release's position bind: %v", err)
	}
	if tag, err := tx.Exec(ctx, lastReleaseCaptureLoss, int64(1), int64(6), int64(10), int64(40), at(5), at(90), "waiting", ""); err != nil {
		t.Fatalf("the last release's CaptureCILoss: %v", err)
	} else if tag.RowsAffected() != 1 {
		t.Errorf("the last release's CaptureCILoss of 6..10 wrote %d rows, want 1", tag.RowsAffected())
	}
	if _, err := tx.Exec(ctx, lastReleasePurgeInsert, int64(1), int64(46), int64(48), at(95), at(100)); err != nil {
		t.Fatalf("the last release's ci-purge insert: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the last release's statements: %v", err)
	}

	var purged int64
	if err := database.Pool.QueryRow(ctx, `select id from ci_event_gaps where stream_epoch = 1 and first_seq = 46 and last_seq = 48`).Scan(&purged); err != nil {
		t.Fatalf("read the last release's operator row 46..48: %v", err)
	}
	type gapState struct {
		first, last int64
		from, to    time.Time
		unmeasured  bool
		anchor      *int64
		reason      *string
		proved      bool
		counted     *time.Time
	}
	read := func(id int64) gapState {
		t.Helper()
		var g gapState
		if err := database.Pool.QueryRow(ctx, `select first_seq, last_seq, gap_from, gap_to, unmeasured, unapplied_from, reason, durable_proved, counted_at
			from ci_event_gaps where id = $1`, id).Scan(&g.first, &g.last, &g.from, &g.to, &g.unmeasured, &g.anchor, &g.reason, &g.proved, &g.counted); err != nil {
			t.Fatalf("read the gap row %d: %v", id, err)
		}
		return g
	}
	for _, row := range []struct {
		name string
		id   int64
	}{{"retention prefix 36..38", inserted}, {"retention prefix 16..18", holding}, {"operator row 46..48", purged}} {
		if g := read(row.id); g.reason != nil || g.proved {
			t.Errorf("the last release's %s reads reason %v and durable_proved %t, want no reason and no proof", row.name, laneEvidenceText(g.reason), g.proved)
		}
	}
	if g := read(prefix); g.first != 6 || g.last != 10 || !g.from.Equal(at(5)) || !g.to.Equal(at(25)) ||
		g.reason == nil || *g.reason != "metadata_prefix" || g.counted == nil || !g.counted.Equal(at(20)) {
		t.Errorf("the merged metadata prefix reads %d..%d from %v to %v, reason %v, counted %v; want 6..10 from %v to %v (the earlier start, the later end), metadata_prefix, counted at %v",
			g.first, g.last, g.from, g.to, laneEvidenceText(g.reason), laneEvidenceText(g.counted), at(5), at(25), at(20))
	}
	if g := read(replacement); g.first != 6 || g.last != 31 || !g.from.Equal(at(12)) || !g.to.Equal(at(27)) || !g.unmeasured ||
		g.reason == nil || *g.reason != "consumer_recreated" {
		t.Errorf("the merged guarded replacement reads %d..%d from %v to %v, unmeasured %t, reason %v; want 6..31 from %v to %v, unmeasured, consumer_recreated",
			g.first, g.last, g.from, g.to, g.unmeasured, laneEvidenceText(g.reason), at(12), at(27))
	}
	if g := read(alarm); g.first != 16 || g.last != 16 || g.unmeasured || g.anchor == nil || *g.anchor != 16 {
		t.Errorf("the promoted alarm reads %d..%d, unmeasured %t, anchor %v; want the known extent 16..16 at its anchor 16", g.first, g.last, g.unmeasured, laneEvidenceText(g.anchor))
	}
	var uncounted []int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(id order by id), '{}') from ci_event_gaps where counted_at is null`).Scan(&uncounted); err != nil {
		t.Fatal(err)
	}
	if want := []int64{purged}; !slices.Equal(uncounted, want) {
		t.Errorf("rows %v are left for the evidence model's count, want %v alone: every row the last release counted is out of it", uncounted, want)
	}
	var baseline, lost int64
	if err := database.Pool.QueryRow(ctx, `select
			(select ci_copy_count(coalesce(range_agg(int8range(first_seq, last_seq, '[]')), '{}')) from ci_event_gaps
				where stream_epoch = 1 and counted_at is not null and not unmeasured and first_seq <= last_seq),
			ci_copy_count(ci_lane_lost(1))`).Scan(&baseline, &lost); err != nil {
		t.Fatal(err)
	}
	if baseline != 14 {
		t.Errorf("the counted known copies of epoch 1 number %d, want 14 (6..10, 16..18, 26..28, 36..38): the counting baseline", baseline)
	}
	if lost != 17 {
		t.Errorf("ci_lane_lost(1) holds %d copies, want 17: every row the last release wrote or changed into a measured row is a known extent", lost)
	}
	position := func(durable string) (epoch *int64, bound *time.Time, published time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select last_applied_published_epoch, last_applied_published_bound, last_applied_published_at
			from ci_event_positions where durable = $1 and worker = 0`, durable).Scan(&epoch, &bound, &published); err != nil {
			t.Fatalf("read the position %s: %v", durable, err)
		}
		return epoch, bound, published
	}
	if epoch, bound, published := position("dispatch-ci-copies"); epoch == nil || *epoch != 1 || bound == nil || !bound.Equal(at(9)) ||
		!published.Equal(at(84)) {
		t.Errorf("the copy position the last release moved reads provenance epoch %v bound %v and publish time %v; want epoch 1 and bound %v kept, publish time %v",
			laneEvidenceText(epoch), laneEvidenceText(bound), published, at(9), at(84))
	}
	if epoch, bound, _ := position("dispatch-ci"); epoch != nil || bound != nil {
		t.Errorf("the position the last release bound reads provenance epoch %v bound %v, want none", laneEvidenceText(epoch), laneEvidenceText(bound))
	}
	work := func(first, last int64) (phase, reason string, earliest, observed time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select phase, unknown_reason, earliest_at, observed_at from ci_loss_recovery
			where stream_epoch = 1 and first_seq = $1 and last_seq = $2`, first, last).Scan(&phase, &reason, &earliest, &observed); err != nil {
			t.Fatalf("read the work row %d..%d: %v", first, last, err)
		}
		return phase, reason, earliest, observed
	}
	if phase, reason, earliest, _ := work(6, 8); phase != "unknown" || reason != "publish_bound_unknown" || !earliest.Equal(at(10)) {
		t.Errorf("the evidence model's work row 6..8 reads %s/%s earliest %v after the last release's capture, want it unchanged", phase, reason, earliest)
	}
	if phase, reason, earliest, observed := work(6, 10); phase != "waiting" || reason != "" || !earliest.Equal(at(5)) || !observed.Equal(at(90)) {
		t.Errorf("the last release's work row 6..10 reads %s/%q earliest %v observed %v, want waiting earliest %v observed %v",
			phase, reason, earliest, observed, at(5), at(90))
	}
	if got, want := laneEvidenceHold(t, ctx, database), new(at(100)); !sameLaneHold(got, want) {
		t.Errorf("control: with no covered work row the hold reads %s, want %s, the operator row 46..48's end", laneEvidenceHoldText(got), laneEvidenceHoldText(want))
	}
	coverLaneEvidenceWork(t, ctx, database, 1, 6, 11)
	coverLaneEvidenceWork(t, ctx, database, 1, 17, 18)
	coverLaneEvidenceWork(t, ctx, database, 1, 26, 48)
	if got, want := laneEvidenceHold(t, ctx, database), new(at(45)); !sameLaneHold(got, want) {
		t.Errorf("with receipts for copies 17..18 but none for 16 the hold reads %s, want %s for the legacy row 16..18", laneEvidenceHoldText(got), laneEvidenceHoldText(want))
	}
	coverLaneEvidenceWork(t, ctx, database, 1, 16, 18)
	if got, want := laneEvidenceHold(t, ctx, database), new(at(27)); !sameLaneHold(got, want) {
		t.Errorf("with receipts for copies 16..18 the hold reads %s, want %s for the still-uncovered guarded replacement", laneEvidenceHoldText(got), laneEvidenceHoldText(want))
	}
}

// X-1 (design §4.6): rows the release before the evidence model stored keep their release state
// across migration 20261230053321. (a) A promoted alarm (measured 6..6 at its anchor) and a
// measured prefix 6..8 under a covered work row 6..8 are known extents: released before and after.
// (b) An alarm at 16 with a null-reason measured prefix 16..18 stored before it (never promoted),
// covered: held before (151437 holds every unmeasured row) and still held after (item 7: a
// null-reason prefix does not locate the anchor). (c) An alarm at 26 over a covered null-reason
// operator row 26..28: held before and after. The migration changes no stored row's columns, and
// gives each row no reason and no durable proof.
// Red on the base: migrate through 20261230053321 fails, no such migration.
// Mutants: proofs read as every measured row (ci_lane_gap_to's proved column from ci_lane_lost; (b)
// and (c) release), and a promoted alarm read as an anchored alarm (the unmeasured branch also
// takes rows with an anchor; (a) holds at the alarm's end).
func TestTheLaneEvidenceMigrationMovesNoStoredRowBetweenReleasedAndHeld(t *testing.T) {
	t.Parallel()
	at := laneEvidenceAt
	for _, tc := range []struct {
		name        string
		rows        []laneEvidenceRow
		first, last int64
		uncovered   *time.Time
		want        *time.Time
	}{
		{
			name: "a promoted alarm and a measured prefix",
			rows: []laneEvidenceRow{
				{first: 6, last: 6, from: at(10), to: at(20), anchor: new(int64(6))},
				{first: 6, last: 8, from: at(5), to: at(25)},
			},
			first: 6, last: 8, uncovered: new(at(25)), want: nil,
		},
		{
			name: "an alarm a null-reason prefix stored before it does not locate",
			rows: []laneEvidenceRow{
				{first: 16, last: 18, from: at(28), to: at(35)},
				{first: 16, last: 16, from: at(30), to: at(40), unmeasured: true, anchor: new(int64(16))},
			},
			first: 16, last: 18, uncovered: new(at(40)), want: new(at(40)),
		},
		{
			name: "an alarm over a null-reason operator row",
			rows: []laneEvidenceRow{
				{first: 26, last: 26, from: at(50), to: at(60), unmeasured: true, anchor: new(int64(26))},
				{first: 26, last: 28, from: at(45), to: at(55), closed: new(at(55)), operator: true},
			},
			first: 26, last: 28, uncovered: new(at(60)), want: new(at(60)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openMigratedTestStore(t, laneEvidencePredecessor)
			activateLaneEvidenceCover(t, ctx, database)
			for _, row := range tc.rows {
				insertPriorLaneGap(t, ctx, database, row)
			}
			if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, tc.uncovered) {
				t.Errorf("control: with no covered work row the hold at %d reads %s, want %s", laneEvidencePredecessor,
					laneEvidenceHoldText(got), laneEvidenceHoldText(tc.uncovered))
			}
			coverLaneEvidenceWork(t, ctx, database, 1, tc.first, tc.last)
			if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, tc.want) {
				t.Errorf("before the migration the hold reads %s, want %s", laneEvidenceHoldText(got), laneEvidenceHoldText(tc.want))
			}
			before := laneEvidenceGapRows(t, ctx, database)
			if err := database.MigrateThrough(ctx, laneEvidenceVersion); err != nil {
				t.Fatalf("migrate through %d: %v", laneEvidenceVersion, err)
			}
			if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, tc.want) {
				t.Errorf("after the migration the hold reads %s, want %s: no stored row changes release state",
					laneEvidenceHoldText(got), laneEvidenceHoldText(tc.want))
			}
			if after := laneEvidenceGapRows(t, ctx, database); after != before {
				t.Errorf("the migration changed stored gap rows:\nbefore %s\nafter  %s", before, after)
			}
			var marked int64
			if err := database.Pool.QueryRow(ctx, `select count(*) from ci_event_gaps where reason is not null or durable_proved`).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			if marked != 0 {
				t.Errorf("after the migration %d stored rows carry a reason or a durable proof, want none", marked)
			}
		})
	}
}

func TestTheLaneEvidenceMigrationPreservesHistoricalRequestWindows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, laneEvidencePredecessor)
	at := laneEvidenceAt
	insertPriorLaneGap(t, ctx, database, laneEvidenceRow{first: 5, last: 9, from: at(1), to: at(30)})
	insertPriorLaneGap(t, ctx, database, laneEvidenceRow{first: 15, last: 19, from: at(10), to: at(30), closed: new(at(30)), operator: true})
	for _, first := range []int64{6, 16} {
		execFixture(t, ctx, database, "capture the exact checkpoint span with the previous release", lastReleaseCaptureLoss,
			int64(1), first, first+2, first+6, at(20), at(30), "waiting", "")
	}
	execFixture(t, ctx, database, "record the old ready and terminal ranges", `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,receipt_covered_at,receipt_covered_epoch)
		values (1,26,28,32,$1,$2,'ready',$3,900), (1,36,38,42,$1,$2,'finished',$3,900),
			(1,46,48,52,$1,$2,'unknown',$3,900), (1,56,58,62,$1,$2,'ready',null,0)`, at(20), at(30), at(40))
	if err := database.MigrateThrough(ctx, laneEvidenceVersion); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		first   int64
		phase   string
		covered bool
	}{{6, "waiting", false}, {16, "waiting", false}, {26, "ready", true}, {36, "finished", true},
		{46, "unknown", true}, {56, "waiting", false}} {
		var watermark, receiptEpoch int64
		var earliest time.Time
		var covered *time.Time
		var phase string
		if err := database.Pool.QueryRow(ctx, `select request_retained_through, request_earliest_at,
			request_receipt_covered_at, request_receipt_covered_epoch, request_phase from ci_loss_recovery where first_seq=$1`,
			want.first).Scan(&watermark, &earliest, &covered, &receiptEpoch, &phase); err != nil {
			t.Fatal(err)
		}
		if watermark != want.first+6 || !earliest.Equal(at(20)) || phase != want.phase {
			t.Errorf("work at %d has request watermark %d, bound %v and phase %s, want %d, %v and %s",
				want.first, watermark, earliest, phase, want.first+6, at(20), want.phase)
		}
		if want.covered {
			if covered == nil || !covered.Equal(at(40)) || receiptEpoch != 900 {
				t.Errorf("work at %d has coverage %v in epoch %d, want %v in epoch 900", want.first, covered, receiptEpoch, at(40))
			}
		} else if covered != nil || receiptEpoch != 0 {
			t.Errorf("work at %d has coverage %v in epoch %d, want no coverage", want.first, covered, receiptEpoch)
		}
	}
}

func TestTheLaneEvidenceMigrationPreservesOverlappingUncoveredLegacyHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, laneEvidencePredecessor)
	activateLaneEvidenceCover(t, ctx, database)
	at := laneEvidenceAt
	insertPriorLaneGap(t, ctx, database, laneEvidenceRow{first: 6, last: 8, from: at(5), to: at(20)})
	insertPriorLaneGap(t, ctx, database, laneEvidenceRow{first: 6, last: 8, from: at(5), to: at(25)})
	want := new(at(25))
	if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, want) {
		t.Fatalf("before migration without receipt coverage: hold = %s, want %s", laneEvidenceHoldText(got), laneEvidenceHoldText(want))
	}
	before := laneEvidenceGapRows(t, ctx, database)
	if err := database.MigrateThrough(ctx, laneEvidenceVersion); err != nil {
		t.Fatalf("migrate through %d: %v", laneEvidenceVersion, err)
	}
	if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, want) {
		t.Errorf("after migration without receipt coverage: hold = %s, want %s", laneEvidenceHoldText(got), laneEvidenceHoldText(want))
	}
	coverLaneEvidenceWork(t, ctx, database, 1, 6, 7)
	coverLaneEvidenceWork(t, ctx, database, 1, 8, 8)
	if got := laneEvidenceHold(t, ctx, database); !sameLaneHold(got, want) {
		t.Errorf("after split receipt coverage for copies 6..8: hold = %s, want %s", laneEvidenceHoldText(got), laneEvidenceHoldText(want))
	}
	coverLaneEvidenceWork(t, ctx, database, 1, 6, 8)
	if got := laneEvidenceHold(t, ctx, database); got != nil {
		t.Errorf("after receipt coverage for copies 6..8: hold = %s, want NULL", laneEvidenceHoldText(got))
	}
	if after := laneEvidenceGapRows(t, ctx, database); after != before {
		t.Errorf("stored gap rows changed:\nbefore %s\nafter  %s", before, after)
	}
}

// BND-3 (design §4.8, item 6), through the SQL functions with literal arguments, which the planner
// folds as constants: ci_gap_copies of an empty span is empty, measured or not, and raises nothing;
// a guarded replacement (consumer_recreated) with an empty span is released at once; a singleton is
// released only when covered; 6..30 only when the covered union holds every copy of it, two covered
// ranges that meet included; an unguarded replacement is never released.
// Red on the base: the functions do not exist. Mutants: r7's OR form of ci_gap_released, which
// builds the empty span's range and raises "range lower bound must be less than or equal to range
// upper bound"; ci_gap_copies building the range of an empty span (raises the same); the empty span
// not its own branch (6..5 is held); a replacement released when coverage overlaps its span.
func TestTheLaneEvidenceFunctionsTakeEmptySingletonAndWideSpansAsLiterals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, laneEvidenceVersion)
	for _, c := range []struct{ query, want string }{
		{`select ci_gap_copies(true, 6, 5)::text`, "{}"},
		{`select ci_gap_copies(false, 6, 5)::text`, "{}"},
		{`select ci_copy_count(ci_gap_copies(false, 6, 5))::text`, "0"},
		{`select ci_gap_copies(false, 6, 6)::text`, "{[6,7)}"},
		{`select ci_gap_copies(false, 6, 30)::text`, "{[6,31)}"},
		{`select ci_gap_copies(true, 6, 30)::text`, "{}"},
		{`select ci_gap_released(6, 5, null, 'consumer_recreated', '{}', '{}')::text`, "true"},
		{`select ci_gap_released(6, 6, null, 'consumer_recreated', '{[6,7)}', '{}')::text`, "true"},
		{`select ci_gap_released(6, 6, null, 'consumer_recreated', '{}', '{}')::text`, "false"},
		{`select ci_gap_released(6, 30, null, 'consumer_recreated', '{[6,31)}', '{}')::text`, "true"},
		{`select ci_gap_released(6, 30, null, 'consumer_recreated', '{[6,9),[9,31)}', '{}')::text`, "true"},
		{`select ci_gap_released(6, 30, null, 'consumer_recreated', '{[6,9),[10,31)}', '{}')::text`, "false"},
		{`select ci_gap_released(6, 30, null, 'consumer_recreated', '{[6,30)}', '{}')::text`, "false"},
		{`select ci_gap_released(6, 30, null, 'consumer_recreated', '{}', '{}')::text`, "false"},
		{`select ci_gap_released(6, 5, null, 'consumer_recreated_unguarded', '{}', '{}')::text`, "false"},
		{`select ci_gap_released(6, 6, null, 'consumer_recreated_unguarded', '{[6,7)}', '{}')::text`, "false"},
	} {
		var got string
		if err := database.Pool.QueryRow(ctx, c.query).Scan(&got); err != nil {
			t.Errorf("%s: %v", c.query, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s = %s, want %s", c.query, got, c.want)
		}
	}
}

// The read role dispatch_reader, which exists on the test server, can read the columns and the
// table migration 20261230053321 adds and call each function it creates, as the migration grants
// when the role exists (design §5.2). Controls: a withheld credential column reads as not granted,
// and with select (reason) or select (durable_proved) on ci_event_gaps, or select (holder) on
// ci_lane_writers, revoked in a child transaction, the same read fails with insufficient_privilege.
// Red on the base: the table, columns and functions do not exist. Mutants: the grant on
// ci_event_gaps without reason; the grant on ci_lane_writers without holder.
func TestTheReadRoleReadsTheLaneEvidenceColumnsAndCallsItsFunctions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openMigratedTestStore(t, laneEvidenceVersion)
	var exists bool
	if err := st.Pool.QueryRow(ctx, `select to_regrole('dispatch_reader') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("dispatch_reader does not exist on the test server, so the migration's grant was not exercised")
	}
	for _, table := range []struct {
		name    string
		columns []string
	}{
		{"ci_lane_writers", []string{"lane", "generation", "writer", "holder", "hold_name", "taken_at"}},
		{"ci_event_positions", []string{"last_applied_published_epoch", "last_applied_published_bound"}},
		{"ci_event_gaps", []string{"reason", "durable_proved"}},
		{"ci_loss_recovery", []string{"request_retained_through", "request_earliest_at", "request_receipt_covered_at",
			"request_receipt_covered_epoch", "request_phase"}},
	} {
		for _, column := range table.columns {
			var granted bool
			if err := st.Pool.QueryRow(ctx, `select has_column_privilege('dispatch_reader', 'public.' || $1::text, $2::text, 'SELECT')`,
				table.name, column).Scan(&granted); err != nil {
				t.Fatalf("read the grant of %s.%s: %v", table.name, column, err)
			}
			if !granted {
				t.Errorf("dispatch_reader cannot select %s.%s", table.name, column)
			}
		}
	}
	var withheld bool
	if err := st.Pool.QueryRow(ctx, `select has_column_privilege('dispatch_reader', 'public.agent_tokens', 'token_hash', 'SELECT')`).Scan(&withheld); err != nil {
		t.Fatal(err)
	}
	if withheld {
		t.Error("control: the probe reads the withheld agent_tokens.token_hash as granted, so a grant it reads proves nothing")
	}
	for _, function := range []string{
		"ci_gap_copies(boolean, bigint, bigint)",
		"ci_copy_count(int8multirange)",
		"ci_lane_lost(bigint)",
		"ci_lane_proved(bigint)",
		"ci_lane_unproved(bigint)",
		"ci_lane_covered(bigint)",
		"ci_gap_released(bigint, bigint, bigint, text, int8multirange, int8multirange)",
		"ci_lane_gap_to()",
		"ci_loss_proved(bigint, bigint, bigint)",
		"ci_loss_bound(bigint, bigint, bigint, timestamptz)",
	} {
		var granted bool
		if err := st.Pool.QueryRow(ctx, `select has_function_privilege('dispatch_reader', 'public.' || $1::text, 'EXECUTE')`, function).Scan(&granted); err != nil {
			t.Fatalf("read the execute grant of %s: %v", function, err)
		}
		if !granted {
			t.Errorf("dispatch_reader cannot execute %s", function)
		}
	}
	activateLaneEvidenceCover(t, ctx, st)
	insertEvidenceGap(t, ctx, st, laneEvidenceRow{first: 6, last: 8, from: laneEvidenceAt(10), to: laneEvidenceAt(20), reason: "metadata_prefix"})
	coverLaneEvidenceWork(t, ctx, st, 1, 6, 8)
	execFixture(t, ctx, st, "insert the copy lane's writer record", `insert into ci_lane_writers (lane, generation, writer, taken_at)
		values ('dispatch-ci-copies', 1, 'intake', now())`)
	execFixture(t, ctx, st, "insert the copy position", `insert into ci_event_positions
			(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch,
				last_applied_published_epoch, last_applied_published_bound)
		values ('dispatch-ci-copies', 0, 5, $1, $1, 1, 1, $1)`, laneEvidenceAt(9))
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	const (
		writers   = "select lane, generation, writer, holder, hold_name, taken_at from public.ci_lane_writers"
		positions = "select last_applied_published_epoch, last_applied_published_bound from public.ci_event_positions"
		gaps      = "select reason, durable_proved from public.ci_event_gaps"
		hold      = "select ci_lane_gap_to()"
		work      = "select ci_loss_range_covered(l) from public.ci_loss_recovery l"
		functions = `select ci_copy_count(ci_lane_lost(1)), ci_lane_proved(1), ci_lane_unproved(1), ci_lane_covered(1),
			ci_loss_proved(1, 6, 8), ci_loss_bound(1, 6, 8, now()), ci_gap_released(6, 8, 6, 'oldest_uncommitted', '{}', '{}'),
			ci_gap_copies(false, 6, 8)`
	)
	for _, query := range []string{writers, positions, gaps, hold, work, functions} {
		if err := readAs(t, tx, role, query); err != nil {
			t.Errorf("%s as a member of dispatch_reader: %v", query, err)
		}
	}
	for _, control := range []struct{ revoke, query string }{
		{"revoke select (reason) on public.ci_event_gaps from dispatch_reader", hold},
		{"revoke select (durable_proved) on public.ci_event_gaps from dispatch_reader", hold},
		{"revoke select (holder) on public.ci_lane_writers from dispatch_reader", writers},
		{"revoke select (request_phase) on public.ci_loss_recovery from dispatch_reader", work},
	} {
		child, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readerSQL(t, child, control.revoke)
		if err := readAs(t, child, role, control.query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("control: after %s, %s as a member of dispatch_reader: %v, want permission denied", control.revoke, control.query, err)
		}
		if err := child.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// Migration 20261230053321 has no down file (POLL ruling F: no down migration that clears
// durable_proved; design §5.1). TestEveryDownFileRestoresTheSchemaBeforeItsUp walks only the
// migrations that have one, and its inventory compares the down files it ran with the
// *.down.sql files of the directory, so this migration needs none. Control: the gap cover migration,
// which has one, reads as having it.
// Red on the base: no embedded migration carries the version. No mutant: a mutant cannot add a file.
func TestTheLaneEvidenceMigrationHasNoDownFile(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	down := map[int]string{}
	for _, migration := range migrations {
		if migration.Version == laneEvidenceVersion || migration.Version == gapCoverVersion {
			down[migration.Version] = migration.DownName
		}
	}
	name, found := down[laneEvidenceVersion]
	if !found {
		t.Fatalf("no embedded migration carries version %d", laneEvidenceVersion)
	}
	if want := "20261228151437_ci_lane_gap_cover.down.sql"; down[gapCoverVersion] != want {
		t.Fatalf("control: the gap cover migration reads down file %q, want %q", down[gapCoverVersion], want)
	}
	if name != "" {
		t.Errorf("migration %d has the down file %s, want none", laneEvidenceVersion, name)
	}
}
