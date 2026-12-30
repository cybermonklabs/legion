package delivery

import (
	"context"
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCILaneEvidenceAlgebra replays 300 scenarios from fixed seeds, each of up to 12 observations
// over stream epochs 1 and 2 and sequences 1..16, work rows and count points, in its own rolled-back
// transaction of one database, against a model over integer sets that shares no code or SQL with the
// functions. After every count point it compares with the model: whether InsertCIGap stored each
// observation (design 2.3; I3), every evidence column and counted_at of every row (I1, I9), the rows
// countCIGaps reports and the copies each adds (I2 with a #13897 baseline counted before the first
// count, I3), ci_gap_copies of each row, ci_lane_lost with ci_copy_count, ci_lane_proved,
// ci_lane_unproved and ci_lane_covered of each epoch, ci_gap_released of each unmeasured row and
// ci_lane_gap_to() (I4; a fetch_ledger_unverified row is opaque and holds, POLL decision 2), and
// ci_loss_proved of each work row and, at the end, of every range of an epoch with a proof (I5).
// Controls run first: the generator must produce each case a mutant below needs, or the test fails
// with "the generator produced no case of ...".
// Mutants (alpha-mutants/model.json): added copies counted by row length; the hold at the latest
// gap_to of every row with an uncovered copy; an alarm counted at its anchor (in the count, and in
// ci_lane_lost); an alarm located by a metadata or null-reason prefix, or by any measured row; an
// unverified-ledger row released; ci_loss_proved by exact key; a guarded replacement released only
// inside one covered work row; the window frame including the current row; the baseline left out of
// the count; every epoch counted; an empty replacement held; an alarm released by coverage alone; an
// equal repeat stored again.
func TestTheCILaneEvidenceAlgebra(t *testing.T) {
	t.Parallel()
	scenarios := make([][]algebraStep, algebraScenarioCount)
	for i := range scenarios {
		scenarios[i] = algebraScenario(i)
	}
	algebraControls(t, scenarios)
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	cieventstest.ActivateLongAgo(t, pool)
	if err := algebraCoverControl(ctx, pool); err != nil {
		t.Fatalf("control: %v", err)
	}
	failed := 0
	for i, steps := range scenarios {
		if err := algebraReplay(ctx, pool, steps); err != nil {
			t.Errorf("scenario %d of seed %d:\n%s%v", i, algebraSeed, algebraSteps(steps), err)
			if failed++; failed == 5 {
				t.Fatalf("stopped after %d failing scenarios", failed)
			}
		}
	}
}

const (
	algebraScenarioCount            = 300
	algebraMaxObservations          = 12
	algebraSeed              uint64 = 14165
	algebraRetentionPrefix          = "retention_prefix"
	algebraFetchedNotApplied        = "fetched_not_applied"
	algebraLedgerUnverified         = "fetch_ledger_unverified"
)

// Noise rows end before two hours; featured rows start at three hours. A held feature ends at
// algebraHeldTop and a released feature at six hours and later, so a feature decides the hold.
var (
	algebraBase    = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	algebraTighter = algebraBase.Add(4 * time.Hour)
	algebraHeldTop = algebraBase.Add(5 * time.Hour)
)

type algebraStepKind int

const (
	algebraObserve algebraStepKind = iota // cievents.InsertCIGap
	algebraLegacy                         // a #13897-shaped row with no reason, stored by statement
	algebraWork                           // a ci_loss_recovery row
	algebraCount                          // countCIGaps over epochs at now
)

type algebraWorkRow struct {
	epoch, first, last int64
	covered            bool
}

type algebraStep struct {
	kind algebraStepKind
	// gap is the observation; a legacy row reads Epoch, First, Last, From, To, Unmeasured and
	// UnappliedFrom, and stores no reason.
	gap cievents.CIGapRow
	// counted is a legacy row's counted_at: a row a #13897 build counted before the first count.
	counted  *time.Time
	mayCount bool
	work     algebraWorkRow
	epochs   []int64
	now      time.Time
	// repeat names how the observation repeats an earlier one of the same extent.
	repeat string
}

// The cases the controls count, each needed by a mutant of the doc comment above.
const (
	algebraOverlap       = "overlapping known-extent rows of one epoch"
	algebraRepeat        = "repeated observations (tighter, equal, looser, same episode)"
	algebraEqual         = "equal repeats of a measured row or guarded replacement"
	algebraCovered       = "rows whose copies or guarded span the covered work holds"
	algebraProofAnchor   = "anchored alarms released by a covered proof at the anchor, ending after the hold"
	algebraPrefixAnchor  = "anchored alarms with only a covered metadata or null-reason prefix at the anchor, deciding the hold"
	algebraEmpty         = "empty replacements ending after the hold"
	algebraLedger        = "unverified-ledger rows deciding the hold"
	algebraSeveralProofs = "work rows contained only in several proofs"
	algebraLooser        = "known-extent rows whose uncovered copies all have a tighter bound, ending after the hold"
	algebraTightest      = "holds decided by a known-extent row's tightest bound"
	algebraUnion         = "guarded replacements covered only by several work rows, ending after the hold"
	algebraBaseline      = "baseline rows stored after a row they overlap, changing its count"
	algebraScope         = "count points that leave an uncounted row of another epoch"
)

var algebraCases = []struct {
	name string
	want int
}{
	{algebraOverlap, 100},
	{algebraRepeat, 50},
	{algebraEqual, 20},
	{algebraCovered, 50},
	{algebraProofAnchor, 30},
	{algebraPrefixAnchor, 30},
	{algebraEmpty, 20},
	{algebraLedger, 20},
	{algebraSeveralProofs, 20},
	{algebraLooser, 20},
	{algebraTightest, 20},
	{algebraUnion, 20},
	{algebraBaseline, 20},
	{algebraScope, 20},
}

// algebraSet is a set of sequences 0..63.
type algebraSet uint64

func algebraSpan(first, last int64) algebraSet {
	if first < 0 || first > last || last > 63 {
		return 0
	}
	return algebraSet(((uint64(1) << (last - first + 1)) - 1) << first)
}

func (s algebraSet) has(seq int64) bool { return seq >= 0 && seq < 64 && s&(algebraSet(1)<<seq) != 0 }

func (s algebraSet) size() int64 { return int64(bits.OnesCount64(uint64(s))) }

// text renders s as PostgreSQL renders an int8multirange: canonical [lower,upper) ranges.
func (s algebraSet) text() string {
	var ranges []string
	for seq := int64(0); seq < 64; seq++ {
		if !s.has(seq) || s.has(seq-1) {
			continue
		}
		end := seq
		for s.has(end + 1) {
			end++
		}
		ranges = append(ranges, fmt.Sprintf("[%d,%d)", seq, end+1))
	}
	return "{" + strings.Join(ranges, ",") + "}"
}

// algebraRow is the model's copy of one ci_event_gaps row.
type algebraRow struct {
	id          int64
	epoch       int64
	first, last int64
	from, to    time.Time
	closedAt    *time.Time
	unmeasured  bool
	anchor      int64
	operator    bool
	reason      string
	legacy      bool // reason is null
	proved      bool
	countedAt   *time.Time
	baseline    bool // counted before the first count point
}

func algebraRowOf(id int64, st algebraStep) *algebraRow {
	g := st.gap
	row := &algebraRow{id: id, epoch: g.Epoch, first: int64(g.First), last: int64(g.Last), from: g.From, to: g.To,
		unmeasured: g.Unmeasured, anchor: int64(g.UnappliedFrom)}
	if st.kind == algebraLegacy {
		row.legacy, row.countedAt, row.baseline = true, st.counted, st.counted != nil
		return row
	}
	row.closedAt, row.operator, row.reason, row.proved = g.ClosedAt, g.OperatorPurge, g.Reason, g.DurableProved
	return row
}

// copies is what the row counts: its extent when measured, else none (design 1, ruling 3').
func (r *algebraRow) copies() algebraSet {
	if r.unmeasured {
		return 0
	}
	return algebraSpan(r.first, r.last)
}

func (r *algebraRow) known() bool { return !r.unmeasured && r.first <= r.last }

type algebraModel struct {
	rows []*algebraRow
	work []algebraWorkRow
}

func (m *algebraModel) lost(epoch int64) algebraSet {
	var s algebraSet
	for _, r := range m.rows {
		if r.epoch == epoch {
			s |= r.copies()
		}
	}
	return s
}

func (m *algebraModel) proved(epoch int64) algebraSet {
	var s algebraSet
	for _, r := range m.rows {
		if r.epoch == epoch && r.proved {
			s |= r.copies()
		}
	}
	return s
}

func (m *algebraModel) covered(epoch int64) algebraSet {
	var s algebraSet
	for _, w := range m.work {
		if w.epoch == epoch && w.covered {
			s |= algebraSpan(w.first, w.last)
		}
	}
	return s
}

// released is I4's release of an unmeasured row: an anchored alarm when its anchor is in the covered
// work and the proofs of its epoch; a guarded replacement when its span is empty or in the covered
// work; any other row never (POLL decision 2: a fetch_ledger_unverified row is opaque).
func (m *algebraModel) released(r *algebraRow) bool {
	switch {
	case r.anchor != 0:
		return m.covered(r.epoch).has(r.anchor) && m.proved(r.epoch).has(r.anchor)
	case r.legacy || r.reason != cievents.CIGapConsumerRecreated:
		return false
	case r.first > r.last:
		return true
	default:
		return algebraSpan(r.first, r.last)&^m.covered(r.epoch) == 0
	}
}

// holdParts returns the new observations' hold and the independent legacy and unmeasured holds.
func (m *algebraModel) holdParts(except int64) (known, unmeasured *time.Time) {
	for _, epoch := range []int64{1, 2} {
		uncovered := m.lost(epoch) &^ m.covered(epoch)
		for seq := int64(0); seq < 64; seq++ {
			if !uncovered.has(seq) {
				continue
			}
			var tightest *algebraRow
			for _, r := range m.rows {
				if r.epoch == epoch && r.copies().has(seq) && (tightest == nil || r.to.Before(tightest.to)) {
					tightest = r
				}
			}
			if tightest != nil && !tightest.legacy {
				known = algebraLater(known, &tightest.to)
			}
		}
		for _, r := range m.rows {
			if r.epoch != epoch || r.id == except {
				continue
			}
			if r.legacy {
				if r.unmeasured || !m.oneCoveredRowHolds(epoch, r.first, r.last) {
					unmeasured = algebraLater(unmeasured, &r.to)
				}
			} else if r.unmeasured && !m.released(r) {
				unmeasured = algebraLater(unmeasured, &r.to)
			}
		}
	}
	return known, unmeasured
}

func (m *algebraModel) hold() *time.Time {
	known, unmeasured := m.holdParts(0)
	return algebraLater(known, unmeasured)
}

func algebraLater(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.After(*a)) {
		return b
	}
	return a
}

// stores is the design's 2.3 over the model's rows, with the plan owner's ruling that a
// fetch_ledger_unverified row's identity includes its gap_to: InsertCIGap stores g unless a row of
// its epoch records it.
func (m *algebraModel) stores(g cievents.CIGapRow) bool {
	first, last, anchor := int64(g.First), int64(g.Last), int64(g.UnappliedFrom)
	for _, r := range m.rows {
		if r.epoch != g.Epoch {
			continue
		}
		sameReason := !r.legacy && r.reason == g.Reason
		switch {
		case (!g.Unmeasured || g.Reason == cievents.CIGapConsumerRecreated) && r.first == first && r.last == last &&
			r.unmeasured == g.Unmeasured && sameReason && r.proved == g.DurableProved &&
			!r.from.Before(g.From) && !r.to.After(g.To):
			return false
		case g.Reason == cievents.CIGapOldestUncommitted && r.unmeasured && r.from.Equal(g.From) && r.anchor == anchor &&
			(sameReason || (anchor != 0 && r.legacy)):
			return false
		case g.Unmeasured && g.Reason != cievents.CIGapOldestUncommitted && g.Reason != cievents.CIGapConsumerRecreated &&
			r.first == first && r.last == last && r.from.Equal(g.From) && sameReason &&
			(g.Reason != cievents.CIGapFetchLedgerUnverified || r.to.Equal(g.To)):
			return false
		}
	}
	return true
}

type algebraCounted struct {
	row     *algebraRow
	added   int64
	unknown bool
	reason  string
}

// count is the design's 2.4 over the model's rows: every uncounted row of epochs is counted; a row
// is reported with the copies it names that no row of its epoch counted before or with a lower id
// names, or with unknown extent when it names none.
func (m *algebraModel) count(epochs []int64, now time.Time, inserted map[int64]string) []algebraCounted {
	var marked []*algebraRow
	for _, r := range m.rows {
		if r.countedAt == nil && slices.Contains(epochs, r.epoch) {
			marked = append(marked, r)
		}
	}
	var reported []algebraCounted
	for _, r := range marked {
		var named algebraSet
		for _, o := range m.rows {
			if o.epoch == r.epoch && o.id != r.id && (o.countedAt != nil || o.id < r.id) {
				named |= o.copies()
			}
		}
		c := algebraCounted{row: r, added: (r.copies() &^ named).size(), unknown: r.copies() == 0, reason: ciGapRecordedOutside}
		if reason, ok := inserted[r.id]; ok {
			c.reason = reason
		}
		if c.added > 0 || c.unknown {
			reported = append(reported, c)
		}
	}
	for _, r := range marked {
		at := now
		r.countedAt = &at
	}
	return reported
}

// accounted is I2 over a scenario: the copies countCIGaps reported for an epoch are its counted
// copies less the baseline a #13897 build counted, and it reported one unknown-extent row for each
// row with no copies it counted.
func (m *algebraModel) accounted(copies, events map[int64]int64) error {
	for _, epoch := range []int64{1, 2} {
		var counted, baseline algebraSet
		var unknown int64
		for _, r := range m.rows {
			if r.epoch != epoch {
				continue
			}
			if r.countedAt != nil {
				counted |= r.copies()
			}
			if r.baseline {
				baseline |= r.copies()
			}
			if r.countedAt != nil && !r.baseline && r.copies() == 0 {
				unknown++
			}
		}
		if want := counted.size() - baseline.size(); copies[epoch] != want {
			return fmt.Errorf("I2: countCIGaps reported %d copies of epoch %d; want the %d counted copies less the %d of the baseline, %d",
				copies[epoch], epoch, counted.size(), baseline.size(), want)
		}
		if events[epoch] != unknown {
			return fmt.Errorf("I2: countCIGaps reported %d unknown-extent rows of epoch %d; want one for each of the %d counted rows with no copies",
				events[epoch], epoch, unknown)
		}
	}
	return nil
}

// decides says the unmeasured row r holds the lane and the hold without it ends before r's gap_to.
func (m *algebraModel) decides(r *algebraRow) bool {
	if m.released(r) {
		return false
	}
	rest := algebraLater(m.holdParts(r.id))
	return rest == nil || r.to.After(*rest)
}

// prefixes is the copies of the metadata prefixes and #13897 null-reason prefixes of an epoch.
func (m *algebraModel) prefixes(epoch int64) algebraSet {
	var s algebraSet
	for _, r := range m.rows {
		if r.epoch == epoch && ((!r.legacy && r.reason == cievents.CIGapMetadataPrefix) || (r.legacy && !r.operator)) {
			s |= r.copies()
		}
	}
	return s
}

// tighterEverywhere says each copy of uncovered has a row of r's epoch naming it that ends before r.
func (m *algebraModel) tighterEverywhere(r *algebraRow, uncovered algebraSet) bool {
	for seq := int64(0); seq < 64; seq++ {
		if !uncovered.has(seq) {
			continue
		}
		tighter := false
		for _, o := range m.rows {
			if o.epoch == r.epoch && o.copies().has(seq) && o.to.Before(r.to) {
				tighter = true
			}
		}
		if !tighter {
			return false
		}
	}
	return true
}

func (m *algebraModel) oneCoveredRowHolds(epoch, first, last int64) bool {
	for _, w := range m.work {
		if w.epoch == epoch && w.covered && w.first <= first && w.last >= last {
			return true
		}
	}
	return false
}

// tallyCount counts, before a count point over epochs, the cases that depend on what it counts.
func (m *algebraModel) tallyCount(epochs []int64, got map[string]int) {
	for _, epoch := range []int64{1, 2} {
		if slices.Contains(epochs, epoch) {
			continue
		}
		if slices.ContainsFunc(m.rows, func(r *algebraRow) bool { return r.epoch == epoch && r.countedAt == nil }) {
			got[algebraScope]++
		}
	}
	for _, r := range m.rows {
		if r.countedAt != nil || !slices.Contains(epochs, r.epoch) {
			continue
		}
		var named, lower algebraSet
		for _, o := range m.rows {
			if o.epoch != r.epoch || o.id == r.id {
				continue
			}
			if o.countedAt != nil || o.id < r.id {
				named |= o.copies()
			}
			if o.id < r.id {
				lower |= o.copies()
			}
		}
		if (r.copies() &^ named).size() != (r.copies() &^ lower).size() {
			got[algebraBaseline]++
		}
	}
}

// tallyFinal counts the cases of a scenario's final rows.
func (m *algebraModel) tallyFinal(got map[string]int) {
	hold := m.hold()
	endsAfterHold := func(r *algebraRow) bool { return hold == nil || r.to.After(*hold) }
	if known, unmeasured := m.holdParts(0); known != nil && (unmeasured == nil || known.After(*unmeasured)) {
		got[algebraTightest]++
	}
	for i, r := range m.rows {
		covered, proved := m.covered(r.epoch), m.proved(r.epoch)
		for _, o := range m.rows[i+1:] {
			if o.epoch == r.epoch && r.copies()&o.copies() != 0 {
				got[algebraOverlap]++
			}
		}
		switch {
		case r.known():
			uncovered := r.copies() &^ covered
			if uncovered == 0 {
				got[algebraCovered]++
			}
			if !r.legacy && uncovered != 0 && m.tighterEverywhere(r, uncovered) && endsAfterHold(r) {
				got[algebraLooser]++
			}
		case !r.unmeasured:
		case r.anchor != 0:
			if !r.legacy && m.released(r) && endsAfterHold(r) {
				got[algebraProofAnchor]++
			}
			if covered.has(r.anchor) && !proved.has(r.anchor) && m.prefixes(r.epoch).has(r.anchor) && m.decides(r) {
				got[algebraPrefixAnchor]++
			}
		case r.legacy:
		case r.reason == cievents.CIGapConsumerRecreated && r.first > r.last:
			if endsAfterHold(r) {
				got[algebraEmpty]++
			}
		case r.reason == cievents.CIGapConsumerRecreated:
			if algebraSpan(r.first, r.last)&^covered == 0 {
				got[algebraCovered]++
				if !m.oneCoveredRowHolds(r.epoch, r.first, r.last) && endsAfterHold(r) {
					got[algebraUnion]++
				}
			}
		case r.reason == algebraLedgerUnverified:
			if m.decides(r) {
				got[algebraLedger]++
			}
		}
	}
	for _, w := range m.work {
		span := algebraSpan(w.first, w.last)
		if span&^m.proved(w.epoch) != 0 {
			continue
		}
		if !slices.ContainsFunc(m.rows, func(r *algebraRow) bool { return r.epoch == w.epoch && r.proved && r.copies()&span == span }) {
			got[algebraSeveralProofs]++
		}
	}
}

// algebraControls runs the model over every scenario and fails unless the generator produced each
// case of algebraCases often enough.
func algebraControls(t *testing.T, scenarios [][]algebraStep) {
	t.Helper()
	got := map[string]int{}
	for _, steps := range scenarios {
		m := &algebraModel{}
		inserted := map[int64]string{}
		id := int64(0)
		for _, st := range steps {
			if st.repeat != "" {
				got[algebraRepeat]++
			}
			if st.repeat == "equal" {
				got[algebraEqual]++
			}
			switch st.kind {
			case algebraObserve:
				if m.stores(st.gap) {
					id++
					m.rows = append(m.rows, algebraRowOf(id, st))
					inserted[id] = "inserted " + st.gap.Reason
				}
			case algebraLegacy:
				id++
				m.rows = append(m.rows, algebraRowOf(id, st))
			case algebraWork:
				m.work = append(m.work, st.work)
			case algebraCount:
				m.tallyCount(st.epochs, got)
				m.count(st.epochs, st.now, inserted)
				clear(inserted)
			}
		}
		m.tallyFinal(got)
	}
	for _, c := range algebraCases {
		if got[c.name] < c.want {
			t.Errorf("the generator produced no case of %s: %d in %d scenarios, want at least %d", c.name, got[c.name], len(scenarios), c.want)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// algebraCoverControl checks the fixture: the store starts with no gap or work row, and a work row
// the test stores as covered is in ci_lane_covered while one it stores as waiting is not.
func algebraCoverControl(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var gaps, work int
	if err := tx.QueryRow(ctx, `select (select count(*) from ci_event_gaps), (select count(*) from ci_loss_recovery)`).Scan(&gaps, &work); err != nil {
		return err
	}
	if gaps != 0 || work != 0 {
		return fmt.Errorf("the fresh store holds %d gap rows and %d work rows, want none", gaps, work)
	}
	m := &algebraModel{}
	for _, w := range []algebraWorkRow{{1, 2, 3, true}, {1, 5, 6, false}} {
		if err := m.replay(ctx, tx, algebraStep{kind: algebraWork, work: w}, nil, nil, nil); err != nil {
			return err
		}
	}
	var covered string
	if err := tx.QueryRow(ctx, `select ci_lane_covered(1)::text`).Scan(&covered); err != nil {
		return err
	}
	if want := m.covered(1).text(); covered != want {
		return fmt.Errorf("ci_lane_covered(1) is %s with a covered work row 2..3 and a waiting one 5..6, want %s", covered, want)
	}
	return nil
}

// algebraReplay runs one scenario in a transaction it rolls back, and compares the store with the
// model at each count point.
func algebraReplay(ctx context.Context, pool *store.Pool, steps []algebraStep) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	m := &algebraModel{}
	inserted := map[int64]string{}
	copies, events := map[int64]int64{}, map[int64]int64{}
	for i, st := range steps {
		if err := m.replay(ctx, tx, st, inserted, copies, events); err != nil {
			return fmt.Errorf("step %d (%s): %w", i, st.describe(), err)
		}
		if st.kind != algebraCount {
			continue
		}
		if err := algebraCheck(ctx, tx, m, i == len(steps)-1); err != nil {
			return fmt.Errorf("after step %d (%s): %w", i, st.describe(), err)
		}
	}
	return m.accounted(copies, events)
}

// replay runs one step in tx and in the model; a count point also compares what countCIGaps reports
// with the model and adds it to copies and events.
func (m *algebraModel) replay(ctx context.Context, tx pgx.Tx, st algebraStep, inserted map[int64]string, copies, events map[int64]int64) error {
	switch st.kind {
	case algebraObserve:
		want := m.stores(st.gap)
		id, stored, err := cievents.InsertCIGap(ctx, tx, st.gap)
		if err != nil {
			return err
		}
		if stored != want {
			return fmt.Errorf("I3: InsertCIGap stored the observation: %t; the model (design 2.3) says %t", stored, want)
		}
		if stored {
			m.rows = append(m.rows, algebraRowOf(id, st))
			inserted[id] = "inserted " + st.gap.Reason
		}
	case algebraLegacy:
		var anchor *int64
		if st.gap.UnappliedFrom != 0 {
			at := int64(st.gap.UnappliedFrom)
			anchor = &at
		}
		var id int64
		if err := tx.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured,
				unapplied_from, counted_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8) returning id`,
			st.gap.Epoch, int64(st.gap.First), int64(st.gap.Last), st.gap.From, st.gap.To, st.gap.Unmeasured, anchor, st.counted).Scan(&id); err != nil {
			return err
		}
		m.rows = append(m.rows, algebraRowOf(id, st))
	case algebraWork:
		w := st.work
		phase, coveredAt, coveredEpoch := "waiting", (*time.Time)(nil), int64(0)
		if w.covered {
			at := algebraBase
			phase, coveredAt, coveredEpoch = "ready", &at, 2
			if w.last%2 == 0 {
				phase = "finished"
			}
		}
		if _, err := tx.Exec(ctx, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at,
				observed_at, phase, receipt_covered_at, receipt_covered_epoch)
			values ($1, $2, $3, $3, $4, $4, $5, $6, $7)`,
			w.epoch, w.first, w.last, algebraBase, phase, coveredAt, coveredEpoch); err != nil {
			return err
		}
		m.work = append(m.work, w)
	case algebraCount:
		want := m.count(st.epochs, st.now, inserted)
		got, err := countCIGaps(ctx, tx, st.now, inserted, st.epochs)
		clear(inserted)
		if err != nil {
			return err
		}
		var gotLines, wantLines []string
		for _, g := range got {
			gotLines = append(gotLines, algebraCountLine(g.epoch, int64(g.firstSeq), int64(g.lastSeq), int64(g.count),
				g.unknownExtent, g.proved, g.reason, g.from, g.to))
			copies[g.epoch] += int64(g.count)
			if g.unknownExtent {
				events[g.epoch]++
			}
		}
		for _, c := range want {
			wantLines = append(wantLines, algebraCountLine(c.row.epoch, c.row.first, c.row.last, c.added,
				c.unknown, c.row.proved, c.reason, c.row.from, c.row.to))
		}
		if !slices.Equal(gotLines, wantLines) {
			return fmt.Errorf("I2, I3: countCIGaps over epochs %v reported other rows than the model:\n%s", st.epochs, algebraDiff(gotLines, wantLines))
		}
	}
	return nil
}

// algebraReading is what a check reads, each part as lines in a fixed order.
type algebraReading struct {
	hold     *time.Time
	lanes    []string
	evidence []string
	copies   []string
	releases []string
	work     []string
	probes   []string
}

// algebraCheck reads the store's rows and every function under test in one batch, and compares
// them with the model. final adds ci_loss_proved of every range of each epoch with a proof.
func algebraCheck(ctx context.Context, tx pgx.Tx, m *algebraModel, final bool) error {
	epochs := []int64{1, 2}
	var probed []int64
	if final {
		for _, epoch := range epochs {
			if m.proved(epoch) != 0 {
				probed = append(probed, epoch)
			}
		}
	}
	batch := &pgx.Batch{}
	batch.Queue(`select ci_lane_gap_to()`)
	batch.Queue(`select e, ci_lane_lost(e)::text, ci_copy_count(ci_lane_lost(e)), ci_lane_proved(e)::text,
			ci_lane_unproved(e)::text, ci_lane_covered(e)::text
		from unnest($1::bigint[]) as e order by e`, epochs)
	batch.Queue(`select id, stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured, coalesce(unapplied_from, 0),
			operator_purge, reason, durable_proved, counted_at, ci_gap_copies(unmeasured, first_seq, last_seq)::text,
			ci_gap_released(first_seq, last_seq, unapplied_from, reason, ci_lane_covered(stream_epoch), ci_lane_proved(stream_epoch))
		from ci_event_gaps order by id`)
	batch.Queue(`select stream_epoch, first_seq, last_seq, ci_loss_proved(stream_epoch, first_seq, last_seq)
		from ci_loss_recovery order by id`)
	if len(probed) > 0 {
		batch.Queue(`select e, f, l, ci_loss_proved(e, f, l)
			from unnest($1::bigint[]) as e, generate_series(1::bigint, 16) as f, generate_series(f, 16) as l
			order by e, f, l`, probed)
	}
	results := tx.SendBatch(ctx, batch)
	got, err := algebraRead(results, len(probed) > 0)
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return got.compare(m.reading(probed))
}

func algebraRead(results pgx.BatchResults, probe bool) (algebraReading, error) {
	var got algebraReading
	if err := results.QueryRow().Scan(&got.hold); err != nil {
		return got, fmt.Errorf("read ci_lane_gap_to(): %w", err)
	}
	var id, epoch, first, last, size, anchor int64
	var lost, proved, unproved, covered, copies string
	var from, to time.Time
	var closed, counted *time.Time
	var unmeasured, purge, durable, workProved bool
	var reason *string
	var released *bool
	read := func(what string, scans []any, line func()) error {
		rows, err := results.Query()
		if err == nil {
			_, err = pgx.ForEachRow(rows, scans, func() error {
				line()
				return nil
			})
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", what, err)
		}
		return nil
	}
	if err := read("the lane functions", []any{&epoch, &lost, &size, &proved, &unproved, &covered}, func() {
		got.lanes = append(got.lanes, algebraLaneLine(epoch, lost, size, proved, unproved, covered))
	}); err != nil {
		return got, err
	}
	if err := read("the gap rows", []any{&id, &epoch, &first, &last, &from, &to, &closed, &unmeasured, &anchor, &purge,
		&reason, &durable, &counted, &copies, &released}, func() {
		got.evidence = append(got.evidence, algebraEvidenceLine(id, epoch, first, last, from, to, closed, unmeasured, anchor,
			purge, reason, durable, counted))
		got.copies = append(got.copies, algebraCopiesLine(id, copies))
		if unmeasured {
			got.releases = append(got.releases, algebraReleaseLine(id, released))
		}
	}); err != nil {
		return got, err
	}
	if err := read("ci_loss_proved of the work rows", []any{&epoch, &first, &last, &workProved}, func() {
		got.work = append(got.work, algebraProvedLine("work row", epoch, first, last, workProved))
	}); err != nil {
		return got, err
	}
	if probe {
		if err := read("ci_loss_proved of every range", []any{&epoch, &first, &last, &workProved}, func() {
			got.probes = append(got.probes, algebraProvedLine("range", epoch, first, last, workProved))
		}); err != nil {
			return got, err
		}
	}
	return got, nil
}

// reading is what the model says a check reads.
func (m *algebraModel) reading(probed []int64) algebraReading {
	want := algebraReading{hold: m.hold()}
	for _, epoch := range []int64{1, 2} {
		lost, proved := m.lost(epoch), m.proved(epoch)
		want.lanes = append(want.lanes, algebraLaneLine(epoch, lost.text(), lost.size(), proved.text(), (lost&^proved).text(),
			m.covered(epoch).text()))
	}
	for _, r := range m.rows {
		reason := &r.reason
		if r.legacy {
			reason = nil
		}
		want.evidence = append(want.evidence, algebraEvidenceLine(r.id, r.epoch, r.first, r.last, r.from, r.to, r.closedAt,
			r.unmeasured, r.anchor, r.operator, reason, r.proved, r.countedAt))
		want.copies = append(want.copies, algebraCopiesLine(r.id, r.copies().text()))
		if r.unmeasured {
			released := m.released(r)
			want.releases = append(want.releases, algebraReleaseLine(r.id, &released))
		}
	}
	for _, w := range m.work {
		want.work = append(want.work, algebraProvedLine("work row", w.epoch, w.first, w.last,
			algebraSpan(w.first, w.last)&^m.proved(w.epoch) == 0))
	}
	for _, epoch := range probed {
		for first := int64(1); first <= 16; first++ {
			for last := first; last <= 16; last++ {
				want.probes = append(want.probes, algebraProvedLine("range", epoch, first, last,
					algebraSpan(first, last)&^m.proved(epoch) == 0))
			}
		}
	}
	return want
}

func (got algebraReading) compare(want algebraReading) error {
	type part struct {
		name      string
		got, want []string
	}
	for _, p := range []part{
		{"I1, I9: the stored rows' evidence columns and counted_at", got.evidence, want.evidence},
		{"ci_gap_copies of each row", got.copies, want.copies},
		{"ci_lane_lost, ci_copy_count, ci_lane_proved, ci_lane_unproved and ci_lane_covered", got.lanes, want.lanes},
		{"I4: ci_gap_released of each unmeasured row", got.releases, want.releases},
	} {
		if !slices.Equal(p.got, p.want) {
			return fmt.Errorf("%s differ from the model's:\n%s", p.name, algebraDiff(p.got, p.want))
		}
	}
	if !algebraSameTime(got.hold, want.hold) {
		return fmt.Errorf("I4: ci_lane_gap_to() is %s; the model's hold is %s", algebraTime(got.hold), algebraTime(want.hold))
	}
	for _, p := range []part{
		{"I5: ci_loss_proved of each work row", got.work, want.work},
		{"I5: ci_loss_proved of each range", got.probes, want.probes},
	} {
		if !slices.Equal(p.got, p.want) {
			return fmt.Errorf("%s differs from the model's:\n%s", p.name, algebraDiff(p.got, p.want))
		}
	}
	return nil
}

func algebraSameTime(a, b *time.Time) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && a.Equal(*b))
}

func algebraTime(at *time.Time) string {
	if at == nil {
		return "null"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func algebraLaneLine(epoch int64, lost string, size int64, proved, unproved, covered string) string {
	return fmt.Sprintf("epoch %d lost %s (%d copies) proved %s unproved %s covered %s", epoch, lost, size, proved, unproved, covered)
}

func algebraEvidenceLine(id, epoch, first, last int64, from, to time.Time, closed *time.Time, unmeasured bool, anchor int64,
	purge bool, reason *string, proved bool, counted *time.Time) string {
	stored := "null"
	if reason != nil {
		stored = strconv.Quote(*reason)
	}
	return fmt.Sprintf("row %d epoch %d %d..%d from %s to %s closed %s unmeasured %t anchor %d purge %t reason %s proved %t counted %s",
		id, epoch, first, last, algebraTime(&from), algebraTime(&to), algebraTime(closed), unmeasured, anchor, purge, stored, proved,
		algebraTime(counted))
}

func algebraCopiesLine(id int64, copies string) string {
	return fmt.Sprintf("row %d copies %s", id, copies)
}

func algebraReleaseLine(id int64, released *bool) string {
	if released == nil {
		return fmt.Sprintf("row %d released null", id)
	}
	return fmt.Sprintf("row %d released %t", id, *released)
}

func algebraProvedLine(what string, epoch, first, last int64, proved bool) string {
	return fmt.Sprintf("%s epoch %d %d..%d proved %t", what, epoch, first, last, proved)
}

func algebraCountLine(epoch, first, last, copies int64, unknown, proved bool, reason string, from, to time.Time) string {
	return fmt.Sprintf("epoch %d %d..%d copies %d unknown extent %t proved %t reason %s from %s to %s",
		epoch, first, last, copies, unknown, proved, reason, algebraTime(&from), algebraTime(&to))
}

// algebraDiff lists the lines that differ, or both lists when their lengths differ.
func algebraDiff(got, want []string) string {
	var b strings.Builder
	if len(got) != len(want) {
		fmt.Fprintf(&b, " the store, %d lines:\n  %s\n the model, %d lines:\n  %s\n", len(got), strings.Join(got, "\n  "),
			len(want), strings.Join(want, "\n  "))
		return b.String()
	}
	for i := range got {
		if got[i] != want[i] {
			fmt.Fprintf(&b, " store %s\n model %s\n", got[i], want[i])
		}
	}
	return b.String()
}

func algebraSteps(steps []algebraStep) string {
	var b strings.Builder
	for i, st := range steps {
		fmt.Fprintf(&b, "  %d: %s\n", i, st.describe())
	}
	return b.String()
}

func (st algebraStep) describe() string {
	since := func(at time.Time) string { return at.Sub(algebraBase).String() }
	switch st.kind {
	case algebraWork:
		return fmt.Sprintf("work row epoch %d %d..%d covered %t", st.work.epoch, st.work.first, st.work.last, st.work.covered)
	case algebraCount:
		return fmt.Sprintf("count epochs %v at %s", st.epochs, since(st.now))
	}
	g := st.gap
	s := fmt.Sprintf("epoch %d %d..%d from %s to %s", g.Epoch, g.First, g.Last, since(g.From), since(g.To))
	if st.kind == algebraLegacy {
		s = "#13897 row with no reason, " + s
		if st.counted != nil {
			s += ", counted before the first count"
		}
	} else {
		s = fmt.Sprintf("InsertCIGap %q, %s", g.Reason, s)
	}
	if g.Unmeasured {
		s += ", unmeasured"
	}
	if g.UnappliedFrom != 0 {
		s += fmt.Sprintf(", anchor %d", g.UnappliedFrom)
	}
	if g.OperatorPurge {
		s += ", operator purge"
	}
	if g.DurableProved {
		s += ", durable proof"
	}
	if st.repeat != "" {
		s += " (" + st.repeat + " repeat)"
	}
	return s
}

// algebraGen generates one scenario: noise observations and work rows first, then features, each a
// group of steps that makes one case of algebraCases, chosen after the rows it must avoid.
type algebraGen struct {
	rng      *rand.Rand
	all      []algebraStep     // every observation and legacy row generated so far
	work     map[[3]int64]bool // work keys (epoch, first, last) and whether covered
	featured int               // featured groups so far, for distinct times
}

// algebraScenario generates scenario index. Every scenario has a held feature (index%3: an anchored
// alarm over only a covered prefix, an unverified-ledger row, an uncovered known row), two released
// features (an anchored alarm over a covered proof and an empty replacement, or a guarded
// replacement covered by two work rows and a looser repeat), every fifth a work row contained only
// in two proofs, and every sixth a baseline row stored after a row it overlaps.
func algebraScenario(index int) []algebraStep {
	g := &algebraGen{rng: rand.New(rand.NewPCG(algebraSeed, uint64(index))), work: map[[3]int64]bool{}}
	held := index % 3
	released := []int{index % 4, (index + 2) % 4}
	severalProofs, baseline := index%5 == 0, index%6 == 1
	planned := []int{2, 1, 1}[held]
	for _, kind := range released {
		planned += []int{2, 1, 1, 2}[kind]
	}
	if severalProofs {
		planned += 2
	}
	if baseline {
		planned += 2
	}
	var observations []algebraStep
	for range max(0, algebraMaxObservations-planned-g.rng.IntN(3)) {
		observations = append(observations, g.noise(observations))
	}
	g.all = append(g.all, observations...)
	var work []algebraStep
	for range g.rng.IntN(4) {
		work = append(work, g.noiseWork()...)
	}
	steps := algebraMerge(g.rng, observations, work)
	var groups [][]algebraStep
	for kind := range 4 {
		if slices.Contains(released, kind) {
			groups = append(groups, g.releasedFeature(kind))
		}
	}
	if severalProofs {
		groups = append(groups, g.severalProofs())
	}
	var front []algebraStep
	if baseline {
		front = g.baselineAfterOverlap()
	}
	groups = append(groups, g.heldFeature(held))
	for _, group := range groups {
		steps = algebraMerge(g.rng, steps, group)
	}
	for range g.rng.IntN(4) {
		epochs := [][]int64{{1}, {2}, {1, 2}}[g.rng.IntN(3)]
		steps = algebraMerge(g.rng, steps, []algebraStep{{kind: algebraCount, epochs: epochs}})
	}
	steps = append(front, steps...)
	counting := false
	for i := range steps {
		switch {
		case steps[i].kind == algebraCount:
			counting = true
		case !counting && steps[i].mayCount && g.rng.IntN(2) == 0:
			at := algebraBase.Add(-time.Hour)
			steps[i].counted = &at
		}
	}
	steps = append(steps, algebraStep{kind: algebraCount, epochs: []int64{1, 2}})
	counts := 0
	for i := range steps {
		if steps[i].kind == algebraCount {
			steps[i].now = algebraBase.Add(10*time.Hour + time.Duration(counts)*time.Minute)
			counts++
		}
	}
	return steps
}

// algebraMerge inserts group into steps at random places, keeping the order of each.
func algebraMerge(rng *rand.Rand, steps, group []algebraStep) []algebraStep {
	at := make([]int, len(group))
	for i := range at {
		at[i] = rng.IntN(len(steps) + 1)
	}
	slices.Sort(at)
	merged := make([]algebraStep, 0, len(steps)+len(group))
	next := 0
	for i := 0; i <= len(steps); i++ {
		for next < len(group) && at[next] == i {
			merged = append(merged, group[next])
			next++
		}
		if i < len(steps) {
			merged = append(merged, steps[i])
		}
	}
	return merged
}

func (g *algebraGen) epoch() int64 { return int64(1 + g.rng.IntN(2)) }

func (g *algebraGen) extent() (first, last uint64) {
	first = uint64(1 + g.rng.IntN(16))
	return first, min(16, first+uint64(g.rng.IntN(4)))
}

func (g *algebraGen) noiseTimes() (from, to time.Time) {
	from = algebraBase.Add(time.Duration(g.rng.IntN(60)) * time.Minute)
	return from, from.Add(time.Duration(1+g.rng.IntN(60)) * time.Minute)
}

// nextFeature is a featured group's gap_from and, for a released feature, its gap_to.
func (g *algebraGen) nextFeature() (from, top time.Time) {
	k := time.Duration(g.featured) * 2 * time.Minute
	g.featured++
	return algebraBase.Add(3*time.Hour + k), algebraBase.Add(6*time.Hour + k)
}

func (g *algebraGen) keep(group []algebraStep) []algebraStep {
	g.all = append(g.all, group...)
	return group
}

func (g *algebraGen) proofReason() string {
	if g.rng.IntN(2) == 0 {
		return algebraRetentionPrefix
	}
	return algebraFetchedNotApplied
}

// noise is one observation of any kind, or a repeat of one of prior.
func (g *algebraGen) noise(prior []algebraStep) algebraStep {
	kind := g.rng.IntN(18)
	if kind >= 15 {
		if st, ok := g.repeat(prior); ok {
			return st
		}
		kind = 0
	}
	epoch := g.epoch()
	first, last := g.extent()
	from, to := g.noiseTimes()
	fetched := uint64(1 + g.rng.IntN(16))
	st := algebraStep{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: first, Last: last, From: from, To: to}}
	gap := &st.gap
	switch kind {
	case 0, 1, 2:
		gap.Reason = cievents.CIGapMetadataPrefix
	case 3:
		closed := to
		gap.ClosedAt, gap.OperatorPurge, gap.Reason = &closed, true, cievents.CIGapOperatorPurge
	case 4:
		gap.DurableProved, gap.Reason = true, g.proofReason()
	case 5, 6:
		gap.First, gap.Last, gap.Unmeasured, gap.Reason = fetched, fetched, true, cievents.CIGapOldestUncommitted
		if kind == 5 {
			gap.UnappliedFrom = uint64(1 + g.rng.IntN(16))
		}
	case 7:
		st.kind = algebraLegacy
		gap.First, gap.Last, gap.Unmeasured = fetched, fetched, true
		if g.rng.IntN(3) != 0 {
			gap.UnappliedFrom = uint64(1 + g.rng.IntN(16))
		}
	case 8:
		gap.Unmeasured, gap.Reason = true, cievents.CIGapConsumerRecreated
	case 9:
		gap.First, gap.Last, gap.Unmeasured, gap.Reason = fetched+1, fetched, true, cievents.CIGapConsumerRecreated
	case 10:
		gap.First, gap.Last, gap.Unmeasured, gap.Reason = fetched, fetched, true, cievents.CIGapConsumerRecreatedUnguarded
	case 11:
		gap.First, gap.Last, gap.Unmeasured, gap.Reason = fetched, fetched, true, cievents.CIGapStreamRecreated
	case 12:
		gap.Unmeasured, gap.Reason = true, algebraLedgerUnverified
	default:
		st.kind, st.mayCount = algebraLegacy, true
	}
	return st
}

// repeat observes again what one of prior observed: the same episode of an alarm (a #13897 alarm
// included), the same extent of a measured row or guarded replacement with tighter, equal or looser
// bounds, a #13897 prefix as a metadata prefix, or the identical observation of an opaque row.
func (g *algebraGen) repeat(prior []algebraStep) (algebraStep, bool) {
	if len(prior) == 0 {
		return algebraStep{}, false
	}
	of := prior[g.rng.IntN(len(prior))]
	st := algebraStep{kind: algebraObserve, gap: of.gap}
	gap := &st.gap
	guess := uint64(1 + g.rng.IntN(16))
	switch {
	case of.kind == algebraLegacy && of.gap.Unmeasured:
		gap.First, gap.Last, gap.Reason, st.repeat = guess, guess, cievents.CIGapOldestUncommitted, "episode"
	case of.kind == algebraLegacy:
		gap.Reason, st.repeat = cievents.CIGapMetadataPrefix, "across releases"
	case gap.Reason == cievents.CIGapOldestUncommitted:
		gap.First, gap.Last, st.repeat = guess, guess, "episode"
		gap.To = gap.To.Add(time.Duration(g.rng.IntN(3)) * time.Minute)
	case !gap.Unmeasured || gap.Reason == cievents.CIGapConsumerRecreated:
		switch g.rng.IntN(4) {
		case 0, 1:
			st.repeat = "equal"
		case 2:
			st.repeat = "tighter"
			if g.rng.IntN(2) == 0 {
				gap.From = gap.From.Add(time.Minute)
			} else {
				gap.To = gap.To.Add(-time.Minute)
			}
		default:
			st.repeat = "looser"
			if g.rng.IntN(2) == 0 {
				gap.From = gap.From.Add(-time.Minute)
			} else {
				gap.To = gap.To.Add(time.Minute)
			}
		}
	default:
		st.repeat = "identical"
		gap.To = gap.To.Add(time.Duration(g.rng.IntN(3)) * time.Minute)
	}
	return st, true
}

func (g *algebraGen) noiseWork() []algebraStep {
	epoch := g.epoch()
	first := int64(2 + g.rng.IntN(15))
	last := min(16, first+int64(g.rng.IntN(6)))
	covered := g.rng.IntN(3) != 0
	if !g.workFree(epoch, first, last, covered) {
		return nil
	}
	return g.addWork(epoch, first, last, covered)
}

// workFree says a work row of the key may be added: none is stored, or one of the same coverage.
func (g *algebraGen) workFree(epoch, first, last int64, covered bool) bool {
	stored, ok := g.work[[3]int64{epoch, first, last}]
	return !ok || stored == covered
}

// addWork adds a work row unless one of its key is stored.
func (g *algebraGen) addWork(epoch, first, last int64, covered bool) []algebraStep {
	key := [3]int64{epoch, first, last}
	if _, ok := g.work[key]; ok {
		return nil
	}
	g.work[key] = covered
	return []algebraStep{{kind: algebraWork, work: algebraWorkRow{epoch: epoch, first: first, last: last, covered: covered}}}
}

func (g *algebraGen) coveredSet(epoch int64) algebraSet {
	var s algebraSet
	for key, covered := range g.work {
		if covered && key[0] == epoch {
			s |= algebraSpan(key[1], key[2])
		}
	}
	return s
}

func (g *algebraGen) coveredWhole(epoch, first, last int64) bool {
	for key, covered := range g.work {
		if covered && key[0] == epoch && key[1] <= first && key[2] >= last {
			return true
		}
	}
	return false
}

// names says a measured row generated so far names the copy; proves, a durable proof does.
func (g *algebraGen) names(epoch, seq int64, proof bool) bool {
	for _, st := range g.all {
		gap := st.gap
		if (st.kind == algebraObserve || (st.kind == algebraLegacy && !proof)) && (gap.DurableProved || !proof) &&
			!gap.Unmeasured && gap.Epoch == epoch && int64(gap.First) <= seq && seq <= int64(gap.Last) {
			return true
		}
	}
	return false
}

func (g *algebraGen) proofOver(epoch, first, last int64) algebraStep {
	from, to := g.noiseTimes()
	return algebraStep{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: uint64(first), Last: uint64(last),
		From: from, To: to, Reason: g.proofReason(), DurableProved: true}}
}

// alarm is an age alarm anchored at anchor: a PR-α oldest_uncommitted row or a #13897 row with no
// reason, at a guessed sequence.
func (g *algebraGen) alarm(epoch, anchor int64, from, to time.Time) algebraStep {
	guess := uint64(1 + g.rng.IntN(16))
	st := algebraStep{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: guess, Last: guess, From: from, To: to,
		Unmeasured: true, UnappliedFrom: uint64(anchor), Reason: cievents.CIGapOldestUncommitted}}
	if g.rng.IntN(2) == 0 {
		st.kind, st.gap.Reason = algebraLegacy, ""
	}
	return st
}

func (g *algebraGen) releasedFeature(kind int) []algebraStep {
	switch kind {
	case 0:
		return g.alarmReleasedByProof()
	case 1:
		return g.replacementCoveredByUnion()
	case 2:
		return g.emptyReplacement()
	default:
		return g.looserRepeat()
	}
}

func (g *algebraGen) heldFeature(kind int) []algebraStep {
	switch kind {
	case 0:
		return g.alarmOverOnlyAPrefix()
	case 1:
		return g.ledgerUnverified()
	default:
		return g.knownDecides()
	}
}

// alarmReleasedByProof: a proof and a covered work row at the anchor of an alarm ending after the
// hold.
func (g *algebraGen) alarmReleasedByProof() []algebraStep {
	for range 20 {
		epoch, anchor := g.epoch(), int64(2+g.rng.IntN(15))
		if !g.workFree(epoch, anchor, anchor, true) {
			continue
		}
		first := max(1, anchor-int64(g.rng.IntN(3)))
		last := min(16, anchor+int64(g.rng.IntN(3)))
		from, top := g.nextFeature()
		group := append([]algebraStep{g.proofOver(epoch, first, last)}, g.addWork(epoch, anchor, anchor, true)...)
		return g.keep(append(group, g.alarm(epoch, anchor, from, top)))
	}
	return nil
}

// replacementCoveredByUnion: a guarded replacement ending after the hold whose span two covered work
// rows hold together and no one covered work row holds alone.
func (g *algebraGen) replacementCoveredByUnion() []algebraStep {
	for range 20 {
		epoch := g.epoch()
		first := int64(2 + g.rng.IntN(14))
		last := min(16, first+1+int64(g.rng.IntN(5)))
		split := first + int64(g.rng.IntN(int(last-first)))
		if g.coveredWhole(epoch, first, last) || !g.workFree(epoch, first, split, true) || !g.workFree(epoch, split+1, last, true) {
			continue
		}
		from, top := g.nextFeature()
		group := append(g.addWork(epoch, first, split, true), g.addWork(epoch, split+1, last, true)...)
		return g.keep(append(group, algebraStep{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: uint64(first),
			Last: uint64(last), From: from, To: top, Unmeasured: true, Reason: cievents.CIGapConsumerRecreated}}))
	}
	return nil
}

// emptyReplacement: a replacement of an empty span (fetched+1..fetched) ending after the hold.
func (g *algebraGen) emptyReplacement() []algebraStep {
	epoch, fetched := g.epoch(), uint64(1+g.rng.IntN(15))
	from, top := g.nextFeature()
	return g.keep([]algebraStep{{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: fetched + 1, Last: fetched,
		From: from, To: top, Unmeasured: true, Reason: cievents.CIGapConsumerRecreated}}})
}

// looserRepeat: a metadata prefix ending after the hold with an uncovered copy, then a tighter
// observation of the same extent, so the looser row is the tightest bound of no copy.
func (g *algebraGen) looserRepeat() []algebraStep {
	for range 20 {
		epoch := g.epoch()
		first := int64(1 + g.rng.IntN(15))
		last := min(16, first+1+int64(g.rng.IntN(3)))
		if algebraSpan(first, last)&^g.coveredSet(epoch) == 0 {
			continue
		}
		from, top := g.nextFeature()
		loose := cievents.CIGapRow{Epoch: epoch, First: uint64(first), Last: uint64(last), From: from, To: top,
			Reason: cievents.CIGapMetadataPrefix}
		tight := loose
		tight.From, tight.To = from.Add(time.Minute), algebraTighter
		return g.keep([]algebraStep{{kind: algebraObserve, gap: loose}, {kind: algebraObserve, gap: tight, repeat: "tighter"}})
	}
	return nil
}

// severalProofs: two proofs that meet or overlap and an uncovered work row inside their union and
// inside neither.
func (g *algebraGen) severalProofs() []algebraStep {
	for range 20 {
		epoch := g.epoch()
		a := int64(1 + g.rng.IntN(12))
		b := a + int64(g.rng.IntN(3))
		start := a + 1 + int64(g.rng.IntN(int(b-a+1)))
		c := min(16, b+1+int64(g.rng.IntN(3)))
		x := a + int64(g.rng.IntN(int(start-a)))
		y := b + 1 + int64(g.rng.IntN(int(c-b)))
		if !g.workFree(epoch, x, y, false) {
			continue
		}
		group := []algebraStep{g.proofOver(epoch, a, b), g.proofOver(epoch, start, c)}
		return g.keep(append(group, g.addWork(epoch, x, y, false)...))
	}
	return nil
}

// baselineAfterOverlap: a metadata prefix, then a #13897 row counted before the first count that
// overlaps it; the test puts both before every other step.
func (g *algebraGen) baselineAfterOverlap() []algebraStep {
	epoch := g.epoch()
	first := int64(1 + g.rng.IntN(14))
	last := min(16, first+int64(g.rng.IntN(4)))
	over := first + int64(g.rng.IntN(int(last-first+1)))
	before := max(1, over-int64(g.rng.IntN(3)))
	after := min(16, over+int64(g.rng.IntN(3)))
	prefixFrom, prefixTo := g.noiseTimes()
	rowFrom, rowTo := g.noiseTimes()
	counted := algebraBase.Add(-time.Hour)
	return g.keep([]algebraStep{
		{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: uint64(first), Last: uint64(last), From: prefixFrom,
			To: prefixTo, Reason: cievents.CIGapMetadataPrefix}},
		{kind: algebraLegacy, gap: cievents.CIGapRow{Epoch: epoch, First: uint64(before), Last: uint64(after), From: rowFrom,
			To: rowTo}, counted: &counted},
	})
}

// alarmOverOnlyAPrefix: a metadata prefix or a #13897 prefix and a covered work row at the anchor of
// an alarm ending at algebraHeldTop, where no proof names the anchor.
func (g *algebraGen) alarmOverOnlyAPrefix() []algebraStep {
	for range 40 {
		epoch, anchor := g.epoch(), int64(2+g.rng.IntN(15))
		if g.names(epoch, anchor, true) || !g.workFree(epoch, anchor, anchor, true) {
			continue
		}
		from, _ := g.nextFeature()
		first := max(1, anchor-int64(g.rng.IntN(3)))
		last := min(16, anchor+int64(g.rng.IntN(3)))
		prefixFrom, prefixTo := g.noiseTimes()
		prefix := algebraStep{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: uint64(first), Last: uint64(last),
			From: prefixFrom, To: prefixTo, Reason: cievents.CIGapMetadataPrefix}}
		if g.rng.IntN(2) == 0 {
			prefix.kind, prefix.gap.Reason = algebraLegacy, ""
		}
		group := append([]algebraStep{prefix}, g.addWork(epoch, anchor, anchor, true)...)
		return g.keep(append(group, g.alarm(epoch, anchor, from, algebraHeldTop)))
	}
	return nil
}

// ledgerUnverified: a fetch_ledger_unverified row ending at algebraHeldTop.
func (g *algebraGen) ledgerUnverified() []algebraStep {
	epoch := g.epoch()
	first, last := g.extent()
	from, _ := g.nextFeature()
	return g.keep([]algebraStep{{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: epoch, First: first, Last: last,
		From: from, To: algebraHeldTop, Unmeasured: true, Reason: algebraLedgerUnverified}}})
}

// knownDecides: a metadata prefix ending at algebraHeldTop at a copy no other measured row names and
// no covered work row holds.
func (g *algebraGen) knownDecides() []algebraStep {
	var free [][2]int64
	for epoch := int64(1); epoch <= 2; epoch++ {
		covered := g.coveredSet(epoch)
		for seq := int64(1); seq <= 16; seq++ {
			if !g.names(epoch, seq, false) && !covered.has(seq) {
				free = append(free, [2]int64{epoch, seq})
			}
		}
	}
	if len(free) == 0 {
		return nil
	}
	pick := free[g.rng.IntN(len(free))]
	from, _ := g.nextFeature()
	return g.keep([]algebraStep{{kind: algebraObserve, gap: cievents.CIGapRow{Epoch: pick[0], First: uint64(pick[1]),
		Last: uint64(pick[1]), From: from, To: algebraHeldTop, Reason: cievents.CIGapMetadataPrefix}}})
}
