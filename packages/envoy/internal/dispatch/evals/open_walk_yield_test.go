package evals

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// open_walk_yield_test.go holds the checks of the days of the refresher's walks in the open, each
// of which yields to a person's write (walkBatch, watchedBatch, flip_yield.go), and of the refold
// of a pass that yielded to one, which begins no batch (refoldStaleCuts).

// openWalkBatch is the days each pass of these checks walks of each walk: more than the delivery
// history holds through today, so a database's first pass walks the whole delivery history.
const openWalkBatch = 10

// openWalkTables is what a day of a walk in the open that a person's write rolled back leaves as
// the write found it: the day rows and members, those of the days committed before it among them.
var openWalkTables = []string{"eval_days", "eval_day_members"}

// deliveryWalk is the key of the delivery walk in the open, the walk whose days these checks hold
// back and roll back.
var deliveryWalk = walkKey{family: walkDelivery}

// walkDayPoint is one step of a day of the delivery walk in the open a person's write arrives at
// (writeArrival): once arm has matched a statement (from the first, where arm is nil), the first
// statement at matches, or, where after is set, the moment it has answered. statement is the step
// the line of the rollback names (writeWatch.sending).
type walkDayPoint struct {
	name, statement string
	arm, at         func(pgx.TraceQueryStartData) bool
	after           bool
}

// recordsWalk matches a write of family's walk record past a day (recordWalkIn): in the transaction
// of a day of the walk, or the batch's record after its days.
func recordsWalk(family string) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "insert into eval_days_walks (family, project_key, built_by, next_day, updated_at)") &&
			strings.Contains(data.SQL, "values ($1, $2, $3, $4, $5)") && len(data.Args) > 0 && data.Args[0] == family
	}
}

// movesServing matches the move of family's serving record past a day (recordWalkIn), the last
// statement of the transaction of a day of the walk.
func movesServing(family string) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "insert into eval_days_serving (family, project_key, built_by, next_day, updated_at) values") &&
			len(data.Args) > 0 && data.Args[0] == family
	}
}

// readsDayPullRequests matches a delivery day's read of its pull requests
// (delivery.ListPullRequestsOnDays), the read of a day the walk builds, of day, or of any one day
// where day is zero.
func readsDayPullRequests(day time.Time) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		if !strings.Contains(data.SQL, "from delivery_pull_requests") || !strings.Contains(data.SQL, "merged_at >= d.from_at") ||
			len(data.Args) < 4 || data.Args[3] != "" {
			return false
		}
		from, ok := data.Args[0].([]time.Time)
		return ok && len(from) == 1 && (day.IsZero() || from[0].Equal(day))
	}
}

// readsDeliveryHeldDays matches the read of the days that hold rows of the delivery family with
// which a batch of the delivery walk begins (beginBatch, heldDays), and keeps the batch's first day
// in first.
func readsDeliveryHeldDays(first *time.Time) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		if !strings.Contains(data.SQL, "select distinct project_key, day from eval_days") || len(data.Args) < 4 {
			return false
		}
		if slugs, ok := data.Args[3].([]string); !ok || !slices.Equal(slugs, deliveryDaySlugs) {
			return false
		}
		if from, ok := data.Args[1].(time.Time); ok {
			*first = from
		}
		return true
	}
}

// readsApplyRuns matches a read of a repository's deploy runs from a day on, with no bound
// (delivery.ReadApplyRows): the delivery walk's read at the first day of a batch, of the whole
// history where the batch begins the walk (deliveryWalkDay).
func readsApplyRuns(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "from delivery_runs r") && strings.Contains(data.SQL, "limit $5") &&
		len(data.Args) == 5 && data.Args[1] == string(delivery.DeliveryRunKindDeploy)
}

// walkNextIn is the first day the record of the walk key in the open says it has not built, read
// on pool: nil where the walk is to begin or has no record.
func walkNextIn(ctx context.Context, pool *store.Pool, key walkKey) (*time.Time, error) {
	var next *time.Time
	err := pool.QueryRow(ctx, `select (select next_day from eval_days_walks where family = $1 and project_key = $2)`, key.family, key.project).Scan(&next)
	return next, err
}

// rolledDay is what a pass left whose day of the delivery walk in the open a person's write rolled
// back: its report and its batch of the gap, where the walk's record stood as the write arrived and
// where it stands after the pass, and the pass's line of the rollback.
type rolledDay struct {
	report      refreshed
	batch       *gapBatch
	stood, next *time.Time
	line        map[string]slog.Value
}

// rollOpenDay makes passes of r, each with a batch of its own (gapBatch), until a person's write
// arrives in a day of r's delivery walk in the open at point, and checks that the write rolled the
// day back: the pass ends yielded with days left, a watch cancelled the statement the write arrived
// at, the day rows and members (openWalkTables) hold what they held as the write arrived, the days
// of the batch committed before it among them, and the pass logs one line of the rollback, naming
// the step and the times of the rollback (logRollback), and none of a day held back. It answers
// what the pass left.
func (r *refresherRig) rollOpenDay(t *testing.T, recorder *logtest.Recorder, point walkDayPoint) rolledDay {
	t.Helper()
	r.writes = NewPersonWrites()
	var before map[string]string
	var stood *time.Time
	var beforeErr error
	arrival := &writeArrival{writes: r.writes, arm: point.arm, at: point.at, after: point.after, guard: testwait.Context(t),
		before: func() {
			ctx := context.Background()
			if before, beforeErr = tablesText(ctx, r.database.Pool, openWalkTables); beforeErr == nil {
				stood, beforeErr = walkNextIn(ctx, r.database.Pool, deliveryWalk)
			}
		}}
	r.registry = r.tracedStore(t, arrival)
	var rolled rolledDay
	seen := 0
	for passes := 1; !arrival.fired(); passes++ {
		if passes > 100 {
			t.Fatalf("100 passes of the delivery walk reached no %s", point.name)
		}
		rolled.batch, seen = &gapBatch{}, len(recorder.Records())
		rolled.report = r.passOf(t, refresherPage, rolled.batch)
	}
	if beforeErr != nil || before == nil {
		t.Fatalf("read the day rows and the walk's record as the write arrived: %v", beforeErr)
	}
	after, err := tablesText(t.Context(), r.database.Pool, openWalkTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		t.Errorf("the day a person's write arrived in at %s ran on: %s", point.name, line)
	}
	if !rolled.report.yielded || !rolled.report.walksLeft {
		t.Errorf("the pass whose day a person's write arrived in at %s left yielded %t and work left %t; want both", point.name,
			rolled.report.yielded, rolled.report.walksLeft)
	}
	if cancels, unwatched, stuck := arrival.counts(); cancels != 1 || unwatched != 0 || len(stuck) > 0 {
		t.Errorf("at %s a watch cancelled %d statements, %d ran under no watch and %q waited for a cancel no watch made; want 1, 0 and none",
			point.name, cancels, unwatched, stuck)
	}
	rolled.stood = stood
	if rolled.next, err = walkNextIn(t.Context(), r.database.Pool, deliveryWalk); err != nil {
		t.Fatalf("read the delivery walk's record: %v", err)
	}
	records := recorder.Records()[seen:]
	held, lines := logLines(records, batchHeld), logLines(records, batchRolledBack)
	if len(held) != 0 || len(lines) != 1 {
		t.Fatalf("the pass whose day a person's write arrived in at %s logged %d lines of a batch held back and %d of one rolled back; want none and 1",
			point.name, len(held), len(lines))
	}
	rolled.line = lines[0]
	if statement := rolled.line["statement"].String(); statement != point.statement {
		t.Errorf("the rollback's line names the statement %q, want %q", statement, point.statement)
	}
	expectRollbackTimes(t, "the day's rollback", rolled.line)
	return rolled
}

// expectOpenDayLine checks that line, of a day held back or rolled back for a person's write, names
// a day of the delivery walk in the open, day, and no rebuild, and the write's channel and project.
func expectOpenDayLine(t *testing.T, what string, line map[string]slog.Value, day time.Time) {
	t.Helper()
	date := day.Format(time.DateOnly)
	if line["batch"].String() != batchOpenWalk || line["check_family"].String() != walkDelivery || line["check_walk"].String() != "" ||
		line["check_days"].Kind() != slog.KindInt64 || line["check_days"].Int64() != 1 || line["check_day"].String() != date ||
		line["channel"].String() != delivery.SettingsChannel || line["project"].String() != "" {
		t.Errorf("%s names the batch %q of family %q, walk %q, days %v and day %q, the channel %q and project %q; want %q, %q, none, 1, %q, %q and none",
			what, line["batch"], line["check_family"], line["check_walk"], line["check_days"], line["check_day"], line["channel"], line["project"],
			batchOpenWalk, walkDelivery, date, delivery.SettingsChannel)
	}
	if rebuild, ok := line["rebuild"]; ok {
		t.Errorf("%s names the rebuild %v, and a day of a walk in the open is of none", what, rebuild)
	}
}

// TestAPersonsWriteCancelsADayOfAnOpenWalkInFlight: a database's first pass builds its delivery
// walk in the open, the whole history one batch, and a person's write arrives in the walk's third
// day, once the two before it have committed, a case for each step: the day's read of its pull
// requests, a statement of its transaction (its write of the walk's record), and, once that
// transaction's last statement has answered (its move of the serving record), its check before
// the commit. The write cancels the day (rollOpenDay): its transaction rolls back whole, the days
// of the batch before it stand, the walk's record stands at the day rolled back, the pass spends
// the days before it alone of its batch, and one line logs the rollback, naming the day. The pass
// after it, with the same batch, builds the day rolled back, and the passes after that the rest of
// the walk, whose rows, members and stored figures end as a whole walk with no write writes them.
// Red where the day runs under no watch: it commits, and the write holds the next day back
// instead. Not parallel: it reads the default logger's records.
func TestAPersonsWriteCancelsADayOfAnOpenWalkInFlight(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	whole, _ := newSettingsRig(t, openWalkBatch)
	for _, point := range []walkDayPoint{
		{name: "the day's read of its pull requests", statement: "its day builds", at: readsDayPullRequests(time.Time{})},
		{name: "the day's transaction", statement: "its day's transaction", at: recordsWalk(walkDelivery)},
		{name: "the day's check before the commit", statement: "its day's transaction", at: movesServing(walkDelivery), after: true},
	} {
		t.Run(point.name, func(t *testing.T) {
			r, _ := newSettingsHistory(t, openWalkBatch)
			var first time.Time
			held, second := readsDeliveryHeldDays(&first), nth(2, movesServing(walkDelivery))
			point.arm = func(data pgx.TraceQueryStartData) bool {
				held(data)
				return second(data)
			}
			rolled := r.rollOpenDay(t, recorder, point)
			if first.IsZero() || rolled.stood == nil || !rolled.stood.After(first) {
				t.Fatalf("the write arrived with the walk at %s, its batch begun at %s; want it past the batch's first day, days committed before it",
					nextText(rolled.stood), first.Format(time.DateOnly))
			}
			if !sameMoment(rolled.next, rolled.stood) {
				t.Errorf("the day rolled back at %s left the walk at %s, and it stood at %s, the day rolled back", point.name, nextText(rolled.next), nextText(rolled.stood))
			}
			expectOpenDayLine(t, "the rollback's line", rolled.line, *rolled.stood)
			committed := int(rolled.stood.Sub(first) / (24 * time.Hour))
			if built := rolled.batch.built[deliveryWalk]; built != committed {
				t.Errorf("the pass whose day a person's write rolled back at %s spent %d days of its batch on the walk, and it committed %d", point.name, built, committed)
			}
			if t.Failed() {
				return
			}

			r.passOf(t, refresherPage, rolled.batch)
			if next, err := walkNextIn(t.Context(), r.database.Pool, deliveryWalk); err != nil || next == nil || !next.After(*rolled.stood) {
				t.Errorf("the pass after the cancel at %s, with the cancelled pass's batch, left the walk at %s (%v); want past %s", point.name,
					nextText(next), err, nextText(rolled.stood))
			}
			r.settle(t)
			r.expectSameAsWalk(t, "the walk after the cancel at "+point.name, whole)
			t.Logf("the rollback's line: %v", rolled.line)
		})
	}
}

// TestAPassesFirstOpenWalkDayTakesAPersonsWriteThatWaits: over the settled delivery history, the
// delivery walk set back two days, a person's write arrives once a test's pass has read the walks'
// records (holdOpenWalk), where no wake is owed and the pass has made no write, so no rule of an
// owed wake stops the walk (yields). The walk's first day takes the write and begins nothing: the
// pass ends yielded with days left and no day built, the day rows, members and walk records as
// they were, none of its batch spent on the walk, and it logs one line that it held the day back,
// naming the open walk, its family and day, the write's channel and how long the write had
// waited, and none that it rolled one back. The next pass, with no write waiting, builds the days.
// Red where a day of a walk in the open takes no write and runs under no watch, the yields rule
// alone: it builds its days, and the pass logs no line that it held one. Not parallel: it reads
// the default logger's records.
func TestAPassesFirstOpenWalkDayTakesAPersonsWriteThatWaits(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r, _ := newSettingsRig(t, 2)
	from := refresherToday.AddDate(0, 0, -2)
	tables := []string{"eval_days", "eval_day_members", "eval_days_walks"}
	report, batch, before, records := r.holdOpenWalk(t, recorder, from, tables)
	held, rolledBack := logLines(records, batchHeld), logLines(records, batchRolledBack)
	if len(held) != 1 || len(rolledBack) != 0 {
		t.Fatalf("the pass whose first day of the walk met a person's write waiting logged %d lines of a batch held back and %d of one rolled back; want 1 and none",
			len(held), len(rolledBack))
	}
	expectOpenDayLine(t, "the line of the day held back", held[0], from)
	if known, ok := held[0]["known_ms"]; !ok || known.Kind() != slog.KindFloat64 || known.Float64() < 0 {
		t.Errorf("the line of the day held back states known_ms %v (held %t), want how long the write had waited", known, ok)
	}
	if !report.yielded || !report.walksLeft || len(report.days) != 0 {
		t.Errorf("the pass that held its first day back left yielded %t and work left %t, and built the days %v; want true, true and none",
			report.yielded, report.walksLeft, report.sorted())
	}
	if built := batch.built[deliveryWalk]; built != 0 {
		t.Errorf("the pass that held its first day back spent %d days of its batch on the walk, and it built none", built)
	}
	after, err := tablesText(t.Context(), r.database.Pool, tables)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		t.Errorf("the pass that held its first day back wrote: %s", line)
	}
	r.passOf(t, refresherPage, &gapBatch{})
	if next, err := walkNextIn(t.Context(), r.database.Pool, deliveryWalk); err != nil || next == nil || !next.After(from) {
		t.Errorf("the pass after the one held back left the walk at %s (%v); want past %s", nextText(next), err, from.Format(time.DateOnly))
	}
	t.Logf("the line of the day held back: %v", held[0])
}

// holdOpenWalk sets r's delivery walk back to from, so the pass's walks in the open have days to
// build and its pages nothing, and makes one pass, with a batch of its own, into which a person's
// write arrives once the pass has read the walks' records (readWalks), before the walk's first day
// begins: a statement no watch runs (writeArrival), so the write waits on the pass's signal. It
// answers the pass's report and batch, what tables held as the write arrived, and the lines the
// pass logged.
func (r *refresherRig) holdOpenWalk(t *testing.T, recorder *logtest.Recorder, from time.Time, tables []string) (refreshed, *gapBatch, map[string]string, []slog.Record) {
	t.Helper()
	r.exec(t, "set the delivery walk back", `update eval_days_walks set next_day = $1 where family = $2 and project_key = ''`, from, walkDelivery)
	r.writes = NewPersonWrites()
	var before map[string]string
	var beforeErr error
	arrival := &writeArrival{writes: r.writes, at: sqlHolds("select family, project_key, next_day from eval_days_walks"), after: true,
		guard: testwait.Context(t), before: func() { before, beforeErr = tablesText(context.Background(), r.database.Pool, tables) }}
	r.registry = r.tracedStore(t, arrival)
	seen := len(recorder.Records())
	batch := &gapBatch{}
	report := r.passOf(t, refresherPage, batch)
	if !arrival.fired() || beforeErr != nil || before == nil {
		t.Fatalf("the pass read the walks' records with a write arriving %t: %v", arrival.fired(), beforeErr)
	}
	if cancels, unwatched, _ := arrival.counts(); cancels != 0 || unwatched != 1 {
		t.Errorf("the write arrived at %d statements a watch cancelled and %d no watch ran; want none and 1, the read of the walks' records", cancels, unwatched)
	}
	return report, batch, before, recorder.Records()[seen:]
}

// TestAPassThatYieldedToAPersonsWriteBeginsNoRefoldBatch: over the settled delivery history, the
// main project's own cut marked stale with its first paint owed, a pass's first day of its delivery
// walk in the open, set back two days, is held back for a person's write (holdOpenWalk). The
// pass's refold, whose first batch would fold that first paint, begins none: the mark stands as it
// stood as the write arrived, its first paint still owed, so the write waits for no fold. The next
// pass, with no write waiting, folds it. Red where the refold folds its first batch whatever the
// pass yielded to: the pass folds the first paint. Not parallel: it reads the default logger's
// records.
func TestAPassThatYieldedToAPersonsWriteBeginsNoRefoldBatch(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r, deliveries := newSettingsRig(t, 2)
	project := deliveries.Project
	r.exec(t, "mark the main project's own cut stale for every eval, its first paint owed", `
		insert into eval_figure_cuts_stale (project_key, repo, generation) values ($1, '', 1)`, project)
	owed := `select count(*) from eval_figure_cuts_stale where project_key = $1 and repo = '' and ready_through is null`
	report, _, before, records := r.holdOpenWalk(t, recorder, refresherToday.AddDate(0, 0, -2), []string{"eval_figure_cuts_stale"})
	if held := logLines(records, batchHeld); !report.yielded || len(held) != 1 {
		t.Fatalf("the pass left yielded %t and logged %d lines of a batch held back; the check needs it yielded to the write, with 1", report.yielded, len(held))
	}
	after, err := tablesText(t.Context(), r.database.Pool, []string{"eval_figure_cuts_stale"})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range tablesDiffer(after, before) {
		t.Errorf("the pass that yielded to a person's write folded a batch of the refold: %s", line)
	}
	if n := r.count(t, owed, project); n != 1 {
		t.Errorf("after the pass that yielded to a person's write %d marks of %s's own cut owe their first paint, want 1", n, project)
	}
	r.passOf(t, refresherPage, &gapBatch{})
	if n := r.count(t, owed, project); n != 0 {
		t.Errorf("after the pass with no write waiting %d marks of %s's own cut owe their first paint, want none", n, project)
	}
}

// TestAPersonsWriteCancelsTheFirstDayOfAWholeOpenWalk: the delivery walk's first day of a batch
// that begins the walk, a database's first whole build or a settled walk begun again, reads the
// deploy runs of every kept repository from its first day on, the whole history
// (deliveryWalkDay); a person's write arrives in that day, a case for each walk and step: the
// batch's opening read of the days that hold its rows (beginBatch), and the day's read of the
// deploy runs. The write cancels the read (rollOpenDay): the day rolls back, the pass ends yielded
// with days left, the walk still to begin and none of its batch spent on it, and one line logs the
// rollback of that first day. The passes after it build the walk, whose rows, members and stored
// figures end as a whole walk with no write writes them. Red where the first day runs under no
// watch: it commits, and the write holds the second day back instead. Not parallel: it reads the
// default logger's records.
func TestAPersonsWriteCancelsTheFirstDayOfAWholeOpenWalk(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	whole, _ := newSettingsRig(t, openWalkBatch)
	walks := []struct {
		name  string
		begin func(t *testing.T) *refresherRig
	}{
		{name: "a first whole build", begin: func(t *testing.T) *refresherRig {
			r, _ := newSettingsHistory(t, openWalkBatch)
			return r
		}},
		{name: "a walk begun again", begin: func(t *testing.T) *refresherRig {
			r, _ := newSettingsRig(t, openWalkBatch)
			r.exec(t, "begin the delivery walk again in the open", `update eval_days_walks set next_day = null where family = $1 and project_key = ''`, walkDelivery)
			return r
		}},
	}
	steps := []struct {
		name  string
		point func(first *time.Time) walkDayPoint
	}{
		{name: "the batch's opening read", point: func(first *time.Time) walkDayPoint {
			return walkDayPoint{statement: "its reads", at: readsDeliveryHeldDays(first)}
		}},
		{name: "the day's read of the deploy runs", point: func(first *time.Time) walkDayPoint {
			return walkDayPoint{statement: "its day builds", arm: readsDeliveryHeldDays(first), at: readsApplyRuns}
		}},
	}
	for _, walk := range walks {
		for _, step := range steps {
			name := walk.name + ", " + step.name
			t.Run(name, func(t *testing.T) {
				r := walk.begin(t)
				var first time.Time
				point := step.point(&first)
				point.name = name
				rolled := r.rollOpenDay(t, recorder, point)
				if rolled.stood != nil || rolled.next != nil {
					t.Errorf("the first day rolled back at %s left the walk at %s, and it stood at %s; want it still to begin", name, nextText(rolled.next), nextText(rolled.stood))
				}
				if first.IsZero() {
					t.Fatal("the pass read no day of the walk's batch")
				}
				expectOpenDayLine(t, "the rollback's line", rolled.line, first)
				if built := rolled.batch.built[deliveryWalk]; built != 0 {
					t.Errorf("the pass whose first day a person's write rolled back at %s spent %d days of its batch on the walk, and it committed none", name, built)
				}
				if t.Failed() {
					return
				}

				r.settle(t)
				r.expectSameAsWalk(t, "the walk after the cancel at "+name, whole)
				t.Logf("the rollback's line: %v", rolled.line)
			})
		}
	}
}

// TestACancelledOpenWalkDayLeavesTheWalkPastTheDaysBeforeIt: over the settled delivery history, the
// delivery walk set back to thirty days before today, where no day holds input, a pass walks a
// batch of days the first two of which write nothing, and a person's write arrives in the third, at
// its read of its pull requests. The write rolls the day back (rollOpenDay), and the walk's record
// stands at that day: past the two days before it, which committed nothing and which the next pass
// does not build again, and no further, so the next pass builds the day rolled back; the pass spends
// those two days alone of its batch. The passes after it build the rest, and the rows end as they
// stood. Red where the batch records the walk past its last day whatever it built: the record
// passes days not built. Red where the batch records nothing once a day rolls back: the record
// stands at the batch's first day. Not parallel: it reads the default logger's records.
func TestACancelledOpenWalkDayLeavesTheWalkPastTheDaysBeforeIt(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r, _ := newSettingsRig(t, openWalkBatch)
	settled := r.valuesOf(t, deliveryCut)
	early := refresherToday.AddDate(0, 0, -30)
	third := early.AddDate(0, 0, 2)
	r.exec(t, "set the delivery walk back to a day no input reaches", `update eval_days_walks set next_day = $1 where family = $2 and project_key = ''`, early, walkDelivery)
	rolled := r.rollOpenDay(t, recorder, walkDayPoint{name: "the third day's read of its pull requests", statement: "its day builds", at: readsDayPullRequests(third)})
	if !sameMoment(rolled.stood, &early) {
		t.Fatalf("the write arrived with the walk at %s; the check needs it at the batch's first day, %s, the days before the third committing nothing",
			nextText(rolled.stood), early.Format(time.DateOnly))
	}
	if !sameMoment(rolled.next, &third) {
		t.Errorf("the batch whose third day a person's write rolled back left the walk at %s; want %s, past its second day and no further", nextText(rolled.next), third.Format(time.DateOnly))
	}
	expectOpenDayLine(t, "the rollback's line", rolled.line, third)
	if built := rolled.batch.built[deliveryWalk]; built != 2 {
		t.Errorf("the pass whose third day a person's write rolled back spent %d days of its batch on the walk, want 2", built)
	}
	if t.Failed() {
		return
	}

	r.passOf(t, refresherPage, rolled.batch)
	if next, err := walkNextIn(t.Context(), r.database.Pool, deliveryWalk); err != nil || next == nil || !next.After(third) {
		t.Errorf("the pass after the cancel, with the cancelled pass's batch, left the walk at %s (%v); want past %s", nextText(next), err, third.Format(time.DateOnly))
	}
	r.settle(t)
	if differ := sameValues(r.valuesOf(t, deliveryCut), settled, rowFacts); len(differ) > 0 {
		t.Errorf("the walk after the cancel left day rows that differ from the settled ones, first ones:\n\t%s", strings.Join(differ, "\n\t"))
	}
}
