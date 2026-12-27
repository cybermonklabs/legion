package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func wantBacklinkParts(t *testing.T, q store.Queryer, issue string) map[string]int {
	t.Helper()
	return refstest.WantBacklinkParts(t, q, issue)
}

func loseBacklinkMarks(t *testing.T, database *store.Store, write func(tx pgx.Tx)) {
	t.Helper()
	before := lastMark(t, database.Pool)
	commitBacklinkWrite(t, database, write)
	if marks := markIDsAbove(t, database.Pool, before); len(marks) == 0 {
		t.Fatal("the write left no raw mark, so there is no mark for the check to lose")
	}
	if _, err := database.Pool.Exec(context.Background(), `delete from issue_backlink_marks where id > $1`, before); err != nil {
		t.Fatalf("lose the write's raw marks: %v", err)
	}
}

func backlinkSweepLines(t *testing.T, logs *logtest.Buffer, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestSweep holds the sweep to finding each kind of lost mark on an existing count, each over the
// correctness seed with every count stored and the fill ended, on a database of its own:
//
//   - lost-public-mark: a comment's mention of ACME-4, which every reader sees, so ACME-4's first
//     part is stored one below the count;
//   - lost-author-mark: a second block of the comment whose first block is reserved for alice,
//     reserved for alice too and citing ACME-2, so ACME-2's part of alice alone is one below;
//   - missing-part: a block of that comment reserved for alice that cites ACME-4, whose count had
//     no part of alice, so alice's part is counted and not stored;
//   - extra-part: the removal of the link of alice's block into ACME-2, so alice's part of ACME-2
//     is stored and no longer counted;
//   - missing-credential-part: an interaction of alice's session that cites ACME-4, which only that
//     credential reads, so the session's own part is counted and not stored.
//
// In each the write's raw marks are lost, the worker settles and leaves the stored count off Q;
// the sweep compares every issue, marks that one issue alone (op sweep) and logs exactly the part
// that differs with its stored and counted numbers, `none` for a part that is not there; and the
// worker, settled again, stores Q for every reader.
func TestSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	aliceBlock := func(seed markSeed, block, issue string) func(tx pgx.Tx) {
		return func(tx pgx.Tx) {
			item := seed.items[ItemComment][0]
			insertItemBlock(t, tx, ItemComment, item, block, 1)
			execFixture(t, tx, "reserve the block for alice", `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('comment_block', $1, 'paragraph', 'author', 'live', now(), $2, 0)
			`, itemBlockNodeID(ItemComment, item, block), backlinkAliceMadeBy)
			insertItemBlockRef(t, tx, ItemComment, item, block, "issue", issue)
		}
	}
	for _, c := range []struct {
		name, issue string
		part        func(t *testing.T, q store.Queryer) string
		write       func(t *testing.T, seed markSeed) func(tx pgx.Tx)
	}{
		{"lost-public-mark", "ACME-4", func(*testing.T, store.Queryer) string { return "" }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
			return func(tx pgx.Tx) {
				execFixture(t, tx, "cite ACME-4 from the seed's comment", `
					insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
				`, seed.comment)
			}
		}},
		{"lost-author-mark", "ACME-2", func(t *testing.T, q store.Queryer) string { return backlinkPartOf(t, q, backlinkAlice) }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
			return aliceBlock(seed, "b2", "ACME-2")
		}},
		{"missing-part", "ACME-4", func(t *testing.T, q store.Queryer) string { return backlinkPartOf(t, q, backlinkAlice) }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
			return aliceBlock(seed, "b2", "ACME-4")
		}},
		{"extra-part", "ACME-2", func(t *testing.T, q store.Queryer) string { return backlinkPartOf(t, q, backlinkAlice) }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
			return func(tx pgx.Tx) {
				tables, err := ItemComment.tables()
				if err != nil {
					t.Fatal(err)
				}
				execFixture(t, tx, "remove the link of alice's block into ACME-2", `
					delete from `+tables.refs+` where `+tables.item+` = $1::uuid and block_id = 'b1' and to_kind = 'issue' and to_id = 'ACME-2'
				`, seed.items[ItemComment][0])
			}
		}},
		{"missing-credential-part", "ACME-4", func(t *testing.T, q store.Queryer) string {
			_, credential := refstest.BacklinkReaderParts(t, q, VisibilityArg(backlinkAliceSession))
			return credential.Key
		}, func(t *testing.T, _ markSeed) func(tx pgx.Tx) {
			return func(tx pgx.Tx) { insertLinkedInteraction(t, tx, backlinkAliceSessionMadeBy, "ACME-4") }
		}},
	} {
		// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
		t.Run(c.name, func(t *testing.T) {
			database, seed, worker := backlinkSettledSeed(t, "definition")
			fillToTheEnd(t, worker)
			logs := &logtest.Buffer{}
			worker.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			part := c.part(t, database.Pool)
			stored := storedBacklinkParts(t, database.Pool, c.issue, worker.Definition)
			if want := wantBacklinkParts(t, database.Pool, c.issue); !maps.Equal(stored, want) {
				t.Fatalf("before the write %s stores %v, want %v", c.issue, stored, want)
			}
			loseBacklinkMarks(t, database, c.write(t, seed))
			settleBacklinks(t, database, worker)
			want := wantBacklinkParts(t, database.Pool, c.issue)
			if after := storedBacklinkParts(t, database.Pool, c.issue, worker.Definition); !maps.Equal(after, stored) || maps.Equal(after, want) {
				t.Fatalf("with the write's marks lost and the worker settled %s stores %v, want what it stored before, %v, and not the count now, %v", c.issue, after, stored, want)
			}
			wantDifference := func(parts map[string]int) any {
				if count, ok := parts[part]; ok {
					return fmt.Sprint(count)
				}
				return "none"
			}
			wantStored, wantCounted := wantDifference(stored), wantDifference(want)
			if wantStored == wantCounted {
				t.Fatalf("the write leaves %s's part %q at %v: the case loses no mark of that part", c.issue, part, wantStored)
			}

			before := lastMark(t, database.Pool)
			swept, err := worker.sweep(ctx)
			if err != nil {
				t.Fatalf("the sweep: %v", err)
			}
			if swept.compared != 5 || swept.marked != 1 {
				t.Errorf("the sweep compared %d issues and marked %d, want the seed's 5 compared and %s alone marked", swept.compared, swept.marked, c.issue)
			}
			requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{c.issue})})
			lines := backlinkSweepLines(t, logs, "dispatch: backlink count differs")
			if len(lines) != 1 || lines[0]["definition"] != worker.Definition || lines[0]["issue"] != c.issue || lines[0]["part"] != part ||
				fmt.Sprint(lines[0]["stored"]) != wantStored || fmt.Sprint(lines[0]["counted"]) != wantCounted || lines[0]["level"] != "WARN" {
				t.Errorf("the sweep logged %v, want one WARN line naming definition %s, issue %s, part %q, stored %v and counted %v",
					lines, worker.Definition, c.issue, part, wantStored, wantCounted)
			}

			settleBacklinks(t, database, worker)
			requireBacklinkCountsAreQ(t, database, worker.Definition, append(slices.Clone(backlinkReaders), backlinkAliceSession))
		})
	}
}

// TestTheSweepsOrderAndTheIssueItLeaves holds the order a sweep takes the issues in, that it reaches
// a stored count no issue holds, and that it leaves an issue the definition owes a count, over one
// correctness seed, filled and settled:
//
//   - most-linked-first: ACME-5 is cited three times and ACME-3 twice, more than ACME-2's once and
//     the others' none, so the order by links is not the order of the keys, and a part is planted
//     for ACME-0, a key no issue holds. The sweep claims the most linked issue first, issues of as
//     many links by their keys, and ACME-0, whose key comes before every other, last; it marks
//     ACME-0 alone; and the worker, settled again, leaves ACME-0 no part.
//   - mark-taken: a comment then cites ACME-4 and the definition takes the write's mark, so no raw
//     mark of ACME-4 is left and its stored count is off Q. The sweep compares the other issues and
//     marks and logs nothing of ACME-4, whose count the mark loop will make, and its release of
//     ACME-4's claim sends the one release notice of the sweep, since that mark waits on it. The
//     worker, settled, stores Q.
func TestTheSweepsOrderAndTheIssueItLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "cite ACME-5 three times and ACME-3 once more", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			values ('ask', 'first', 'issue', 'ACME-5', 'mentions'), ('ask', 'second', 'issue', 'ACME-5', 'mentions'),
			       ('ask', 'third', 'issue', 'ACME-5', 'mentions'), ('ask', 'first', 'issue', 'ACME-3', 'mentions')
		`)
	})
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)
	t.Run("most-linked-first", func(t *testing.T) {
		if _, err := database.Pool.Exec(ctx, `
			insert into issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
			values ('ACME-0', $1, '', 3, now(), now(), 1)
		`, worker.Definition); err != nil {
			t.Fatalf("plant a stored part of ACME-0: %v", err)
		}
		var claimed []string
		worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkSweepAfterClaim {
				claimed = append(claimed, issue)
			}
			return nil
		}
		before := lastMark(t, database.Pool)
		swept, err := worker.sweep(ctx)
		worker.at = nil
		if err != nil {
			t.Fatalf("the sweep: %v", err)
		}
		if want := []string{"ACME-5", "ACME-3", "ACME-2", "ACME-1", "ACME-4", "ACME-0"}; !slices.Equal(claimed, want) {
			t.Errorf("the sweep claimed %q, want %q: the most linked first, then by key, and the key no issue holds last", claimed, want)
		}
		if swept.compared != 6 || swept.marked != 1 {
			t.Errorf("the sweep compared %d issues and marked %d, want the seed's 5 and ACME-0 compared and ACME-0 alone marked", swept.compared, swept.marked)
		}
		requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{"ACME-0"})})
		settleBacklinks(t, database, worker)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-0", worker.Definition); len(parts) != 0 {
			t.Errorf("once the worker settled after the sweep ACME-0, which no issue holds, has the parts %v, want none", parts)
		}
	})
	t.Run("mark-taken", func(t *testing.T) {
		if _, err := database.Pool.Exec(ctx, `delete from issue_backlink_counts where issue_key = 'ACME-0'`); err != nil {
			t.Fatalf("leave no stored part of ACME-0: %v", err)
		}
		logs := &logtest.Buffer{}
		worker.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		citeFromTheComment(t, database, seed, "ACME-4")
		takeBacklinks(t, worker)
		if owing := backlinkIssuesOwing(t, database.Pool, worker.Definition); !slices.Equal(owing, []string{"ACME-4"}) {
			t.Fatalf("with the write's mark taken the definition owes %q a count, want ACME-4 alone", owing)
		}
		requireStoredOffQ(t, database.Pool, "ACME-4", worker.Definition, "with the write's mark taken and not counted")
		noticesBefore := backlinkNotices(t, database)
		before := lastMark(t, database.Pool)
		swept, err := worker.sweep(ctx)
		if err != nil {
			t.Fatalf("the sweep: %v", err)
		}
		if swept.compared != 4 || swept.marked != 0 {
			t.Errorf("the sweep compared %d issues and marked %d, want the seed's 4 besides ACME-4 compared and none marked", swept.compared, swept.marked)
		}
		requireMarks(t, readMarks(t, database.Pool, before), nil)
		if lines := backlinkSweepLines(t, logs, "dispatch: backlink count differs"); len(lines) != 0 {
			t.Errorf("the sweep logged %v, want no difference: ACME-4's count is owed and the others' are Q", lines)
		}
		if notices := noticesBefore("after the sweep"); !maps.Equal(notices, map[string]int{BacklinkClaimsChannel: 1}) {
			t.Errorf("the sweep sent the notices %v, want one on %s, of ACME-4's claim", notices, BacklinkClaimsChannel)
		}
		settleBacklinks(t, database, worker)
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
}

type backlinkSweepRecord struct {
	firstStarted, firstEnded, lastStarted, lastEnded time.Time
}

func (r backlinkSweepRecord) equal(other backlinkSweepRecord) bool {
	return r.firstStarted.Equal(other.firstStarted) && r.firstEnded.Equal(other.firstEnded) &&
		r.lastStarted.Equal(other.lastStarted) && r.lastEnded.Equal(other.lastEnded)
}

func readBacklinkSweepRecord(t *testing.T, q store.Queryer, definition string) backlinkSweepRecord {
	t.Helper()
	var record backlinkSweepRecord
	var firstStarted, firstEnded, lastStarted, lastEnded *time.Time
	if err := q.QueryRow(context.Background(), `
		select first_sweep_started_at, first_sweep_ended_at, last_sweep_started_at, last_sweep_ended_at
		from issue_backlink_count_definitions where id = $1
	`, definition).Scan(&firstStarted, &firstEnded, &lastStarted, &lastEnded); err != nil {
		t.Fatalf("read the sweep record of definition %s: %v", definition, err)
	}
	for _, field := range []struct {
		from *time.Time
		to   *time.Time
	}{{firstStarted, &record.firstStarted}, {firstEnded, &record.firstEnded}, {lastStarted, &record.lastStarted}, {lastEnded, &record.lastEnded}} {
		if field.from != nil {
			*field.to = *field.from
		}
	}
	return record
}

func requireTheSweepEndedLine(t *testing.T, logs *logtest.Buffer, n int, swept backlinkSwept, definition string) {
	t.Helper()
	lines := backlinkSweepLines(t, logs, "dispatch: backlink count sweep ended")
	if len(lines) <= n {
		t.Fatalf("the sweeps logged %d `sweep ended` lines, want line %d", len(lines), n+1)
	}
	line := lines[n]
	started, startErr := time.Parse(time.RFC3339Nano, fmt.Sprint(line["started_at"]))
	ended, endErr := time.Parse(time.RFC3339Nano, fmt.Sprint(line["ended_at"]))
	length, isLength := line["length"].(float64)
	if startErr != nil || endErr != nil || !isLength || !started.Equal(swept.started) || !ended.Equal(swept.ended) ||
		time.Duration(length) != swept.ended.Sub(swept.started) || line["definition"] != definition {
		t.Errorf("`sweep ended` line %d is %v, want definition %s, started_at %s, ended_at %s and length %s",
			n+1, line, definition, swept.started, swept.ended, swept.ended.Sub(swept.started))
	}
	if line["issues"] != float64(swept.compared) || line["parts"] != float64(swept.parts) || line["marked"] != float64(swept.marked) {
		t.Errorf("`sweep ended` line %d is %v, want issues %d, parts %d and marked %d",
			n+1, line, swept.compared, swept.parts, swept.marked)
	}
	if started := backlinkSweepLines(t, logs, "dispatch: backlink count sweep started"); len(started) <= n {
		t.Errorf("the sweeps logged %d `sweep started` lines, want one beside each `sweep ended` line", len(started))
	}
}

func TestTheSweepRecordsItsLength(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	logs := &logtest.Buffer{}
	identity := newBacklinkIdentity(database.Pool, "backlink-sweeper", slog.New(slog.NewJSONHandler(logs, nil)), thisBacklinkBuild())
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatalf("the process holds no definition; its lines:\n%s", logs.String())
	}
	worker := identity.worker(definition)
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)

	stopped := identity.worker(definition)
	stopped.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
		if point == backlinkCountAfterPublicPart {
			return errBacklinkStopped
		}
		return nil
	}
	if _, err := stopped.sweep(ctx); !errors.Is(err, errBacklinkStopped) {
		t.Fatalf("the sweep stopped in its first count answers %v, want the fault that stopped it", err)
	}
	interrupted := readBacklinkSweepRecord(t, database.Pool, definition.ID)
	if interrupted.firstStarted.IsZero() || !interrupted.firstEnded.IsZero() || !interrupted.lastStarted.Equal(interrupted.firstStarted) || !interrupted.lastEnded.IsZero() {
		t.Fatalf("after a sweep that stopped the record is %+v, want both starts its start and no end", interrupted)
	}

	serial := map[backlinkPoint]int{}
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
		if point != backlinkSweepRanked && point != backlinkSweepAfterClaim {
			return nil
		}
		var workers string
		if err := tx.QueryRow(ctx, `select pg_catalog.current_setting('max_parallel_workers_per_gather')`).Scan(&workers); err != nil {
			return fmt.Errorf("read the parallel workers of the sweep at %s of %q: %w", point, issue, err)
		}
		if workers != "0" {
			return fmt.Errorf("the sweep at %s of %q may plan %s parallel workers a gather, want 0", point, issue, workers)
		}
		serial[point]++
		return nil
	}
	first, err := worker.sweep(ctx)
	if err != nil {
		t.Fatalf("the first sweep: %v", err)
	}
	if serial[backlinkSweepRanked] != 1 || serial[backlinkSweepAfterClaim] == 0 {
		t.Errorf("the first sweep reached its rank %d times and its comparisons %d times with a serial plan, want its rank once and its comparisons",
			serial[backlinkSweepRanked], serial[backlinkSweepAfterClaim])
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_backlink_counts where definition_id = $1`, definition.ID).Scan(&stored); err != nil {
		t.Fatalf("count the parts the definition stores: %v", err)
	}
	if first.compared != 5 || first.parts != stored || first.marked != 0 {
		t.Errorf("the first sweep compared %d issues and %d parts of them and marked %d, want the seed's 5 compared, the %d parts their settled counts store, and none marked",
			first.compared, first.parts, first.marked, stored)
	}
	record := readBacklinkSweepRecord(t, database.Pool, definition.ID)
	if !first.started.After(interrupted.firstStarted) || !first.ended.After(first.started) ||
		!record.equal(backlinkSweepRecord{firstStarted: first.started, firstEnded: first.ended, lastStarted: first.started, lastEnded: first.ended}) {
		t.Errorf("after the first sweep that ended, from %s to %s, the record is %+v, want both pairs that sweep's, after the stopped one's start %s",
			first.started, first.ended, record, interrupted.firstStarted)
	}
	requireTheSweepEndedLine(t, logs, 0, first, definition.ID)

	second, err := worker.sweep(ctx)
	if err != nil {
		t.Fatalf("the second sweep: %v", err)
	}
	record = readBacklinkSweepRecord(t, database.Pool, definition.ID)
	if second.started.Before(first.ended) ||
		!record.equal(backlinkSweepRecord{firstStarted: first.started, firstEnded: first.ended, lastStarted: second.started, lastEnded: second.ended}) {
		t.Errorf("after the second sweep, from %s to %s, the record is %+v, want the first pair kept and the last that sweep's", second.started, second.ended, record)
	}
	requireTheSweepEndedLine(t, logs, 1, second, definition.ID)

	leased, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunBacklinkSweep(leased, identity, storetest.Leases(t, database.Pool))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	testwait.Eventually(t, "the sweep run under its lease to end", func() bool {
		return readBacklinkSweepRecord(t, database.Pool, definition.ID).lastEnded.After(second.ended)
	})
	cancel()
	testwait.Receive(t, "RunBacklinkSweep to return once its context ends", done)
	if record := readBacklinkSweepRecord(t, database.Pool, definition.ID); !record.firstStarted.Equal(first.started) || !record.firstEnded.Equal(first.ended) {
		t.Errorf("after the leased sweep the record is %+v, want the first pair kept, from %s to %s", record, first.started, first.ended)
	}
	var served int
	if err := database.Pool.QueryRow(ctx, `select count(*) from duty_passes where lease = $1`,
		fmt.Sprintf("%s/%d", backlinkSweepPeriodKey(definition.ID), BacklinkSweepPeriod.Nanoseconds())).Scan(&served); err != nil {
		t.Fatalf("read the sweep's record of the periods it served: %v", err)
	}
	if served != 1 {
		t.Errorf("duty_passes holds %d rows of the sweep's lease and period, want the one the leased sweep served", served)
	}
	if lines := backlinkSweepLines(t, logs, "dispatch: backlink count differs"); len(lines) != 0 {
		t.Errorf("sweeps over settled counts logged differences: %v", lines)
	}
	if strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Errorf("the sweeps logged an error:\n%s", logs.Lines(`"level":"ERROR"`))
	}
}

var backlinkSweepStart = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

type backlinkSweepPool struct {
	BacklinkPool
	begin       func() error
	beforeQuery func(context.Context, string, []any) error
}

func (p *backlinkSweepPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.begin(); err != nil {
		return nil, err
	}
	tx, err := p.BacklinkPool.BeginTx(ctx, options)
	if err != nil || p.beforeQuery == nil {
		return tx, err
	}
	return &backlinkSweepQueryTx{Tx: tx, before: p.beforeQuery}, nil
}

type backlinkSweepQueryTx struct {
	pgx.Tx
	before func(context.Context, string, []any) error
}

func (tx *backlinkSweepQueryTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := tx.before(ctx, sql, args); err != nil {
		return nil, err
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func sweepingBacklinkProcess(t *testing.T, begin func() error) (*store.Store, markSeed, *backlinkProcess, *BacklinkWorker) {
	t.Helper()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	logs := &logtest.Buffer{}
	pool := &backlinkSweepPool{BacklinkPool: database.Pool, begin: begin}
	process := &backlinkProcess{identity: newBacklinkIdentity(pool, "backlink-sweeper", slog.New(slog.NewJSONHandler(logs, nil)), thisBacklinkBuild()), logs: logs}
	process.refresh(t)
	return database, seed, process, process.fill(t, database)
}

func loseACME4sMark(t *testing.T, database *store.Store, seed markSeed, worker *BacklinkWorker) {
	t.Helper()
	loseBacklinkMarks(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "cite ACME-4 from the seed's comment", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
		`, seed.comment)
	})
	settleBacklinks(t, database, worker)
	if stored, want := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition), wantBacklinkParts(t, database.Pool, "ACME-4"); maps.Equal(stored, want) {
		t.Fatalf("with the write's marks lost and the worker settled ACME-4 stores %v, its count now: the write loses no mark", stored)
	}
}

func startBacklinkSweep(t *testing.T, database *store.Store, identity *BacklinkIdentity, start time.Time) *clocktest.Fake {
	t.Helper()
	fake := clocktest.New(start)
	leases := storetest.Leases(t, database.Pool)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBacklinkSweepOn(ctx, fake, identity, leases)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the sweep loop to return once its context ends", done)
	})
	return fake
}

func backlinkSweepServedDays(t *testing.T, q store.Queryer, definition string) []time.Time {
	t.Helper()
	rows, err := q.Query(context.Background(), `select boundary from duty_passes where lease = $1`,
		fmt.Sprintf("%s/%d", backlinkSweepPeriodKey(definition), BacklinkSweepPeriod.Nanoseconds()))
	if err != nil {
		t.Fatalf("read the days the sweep's lease served: %v", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		t.Fatalf("read the days the sweep's lease served: %v", err)
	}
	return days
}

// TestTheSweepWaitsForTheFillsEnd holds the sweep to the definition's fill. Over the correctness
// seed, its raw marks dropped so that the fill alone counts it, a process registers its definition
// and starts its sweep loop on a fake clock before any fill has run:
//
//   - unfilled: the loop's first attempt records no start, opens no transaction, so it ranks
//     nothing, logs that the fill holds it, serves no day, and waits backlinkSweepRetry to try
//     again;
//   - woken: the process's fill loop then fills the definition, and the fill's end wakes the sweep
//     loop with its clock not moved: its sweep starts after the fill ended, ends and serves the
//     day, and the loop waits out the day;
//   - every-issue: that sweep compared every issue, each of which the fill stored, and marked none.
func TestTheSweepWaitsForTheFillsEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	dropBacklinkMarks(t, database)
	var armed atomic.Bool
	var begins atomic.Int32
	logs := &logtest.Buffer{}
	pool := &backlinkSweepPool{BacklinkPool: database.Pool, begin: func() error {
		if armed.Load() {
			begins.Add(1)
		}
		return nil
	}}
	process := &backlinkProcess{identity: newBacklinkIdentity(pool, "backlink-sweeper", slog.New(slog.NewJSONHandler(logs, nil)), thisBacklinkBuild()), logs: logs}
	process.refresh(t)
	definition := process.current(t)
	var issues int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues`).Scan(&issues); err != nil {
		t.Fatalf("count the seed's issues: %v", err)
	}

	armed.Store(true)
	fake := startBacklinkSweep(t, database, process.identity, backlinkSweepStart)
	retryAt := backlinkSweepStart.Add(backlinkSweepRetry)
	if waits := fake.AwaitArmed(t, "the sweep loop to wait after its first attempt", 1); !waits[0].Equal(retryAt) {
		t.Errorf("after its first attempt, before any fill ran, the sweep loop waits until %v, want %s: backlinkSweepRetry, to try again in the day it did not serve", waits, retryAt)
	}
	armed.Store(false)
	if record := readBacklinkSweepRecord(t, database.Pool, definition.ID); !record.equal(backlinkSweepRecord{}) {
		t.Errorf("the attempt before any fill ran left the sweep record %+v, want no start", record)
	}
	if n := begins.Load(); n != 0 {
		t.Errorf("the attempt before any fill ran opened %d transactions, want none: it ranks nothing", n)
	}
	if days := backlinkSweepServedDays(t, database.Pool, definition.ID); len(days) != 0 {
		t.Errorf("the attempt before any fill ran served the days %v, want none", days)
	}
	if lines := backlinkSweepLines(t, logs, "dispatch: backlink count sweep held: the fill has not ended"); len(lines) != 1 || lines[0]["definition"] != definition.ID {
		t.Errorf("the attempt before any fill ran logged %v, want one line that the fill holds the sweep of definition %s", lines, definition.ID)
	}

	startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, process.identity, 1) })
	filled := testwait.Until(t, "the definition's fill to end", func() (time.Time, bool) {
		_, ended := fillTimes(t, database, definition.ID)
		return ended, !ended.IsZero()
	})
	fake.AwaitArmedAt(t, "the sweep loop, woken by the fill's end with its clock not moved, to wait out the day its sweep served", backlinkSweepStart.Add(BacklinkSweepPeriod))
	if record := readBacklinkSweepRecord(t, database.Pool, definition.ID); record.lastEnded.IsZero() || !record.lastStarted.After(filled) {
		t.Errorf("after the fill's end the sweep record is %+v, want a sweep that started after the fill ended at %s, and ended", record, filled)
	}
	if days := backlinkSweepServedDays(t, database.Pool, definition.ID); len(days) != 1 || !days[0].Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("after the fill's end duty_passes records the days %v served, want 2026-12-08 alone", days)
	}
	if ended := backlinkSweepLines(t, logs, "dispatch: backlink count sweep ended"); len(ended) != 1 || ended[0]["issues"] != float64(issues) || ended[0]["marked"] != float64(0) {
		t.Errorf("the sweeps logged the ends %v, want one, after the fill, that compared all %d issues and marked none", ended, issues)
	}
}

// TestASweepThatFailedAtAnIssueIsTriedAgainInTheSameDayUntilItEnds holds the sweep's daily period
// to a sweep that ended. Over the correctness seed, filled and settled, with a mark lost on ACME-4,
// which the sweep ranks after ACME-2, the first attempt of RunBacklinkSweep's loop fails at
// ACME-2's transaction: it compares and marks nothing, records no end, and leaves the day
// unserved in duty_passes. The loop waits to try again, and once the fault is gone its retry,
// inside the same day, compares every issue, marks ACME-4 alone, records the sweep's end, and only
// then records the day. A second process whose attempt falls later in that day finds it served and
// runs no sweep, and the worker, settled, stores Q.
func TestASweepThatFailedAtAnIssueIsTriedAgainInTheSameDayUntilItEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var armed atomic.Bool
	var begins atomic.Int32
	database, seed, process, worker := sweepingBacklinkProcess(t, func() error {
		if armed.Load() && begins.Add(1) == 2 {
			return errBacklinkStopped
		}
		return nil
	})
	definition := process.current(t)
	loseACME4sMark(t, database, seed, worker)
	rows, err := database.Pool.Query(ctx, backlinkSweepRankSQL, definition.ID)
	if err != nil {
		t.Fatalf("rank the issues the sweep compares: %v", err)
	}
	if ranked, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(ranked) < 2 || ranked[0] == "ACME-4" {
		t.Fatalf("the sweep ranks the issues %v (%v), want ACME-4, whose mark is lost, after the first issue, whose transaction the check fails", ranked, err)
	}
	before := lastMark(t, database.Pool)

	armed.Store(true)
	fake := startBacklinkSweep(t, database, process.identity, backlinkSweepStart)
	retryAt := backlinkSweepStart.Add(backlinkSweepRetry)
	fake.AwaitArmedAt(t, "the sweep loop to wait to try again after its first issue failed", retryAt)

	failed := readBacklinkSweepRecord(t, database.Pool, definition.ID)
	if failed.lastStarted.IsZero() || !failed.lastEnded.IsZero() || !failed.firstEnded.IsZero() {
		t.Errorf("after the attempt whose first issue failed the record is %+v, want a start and no end", failed)
	}
	if days := backlinkSweepServedDays(t, database.Pool, definition.ID); len(days) != 0 {
		t.Errorf("after the attempt whose first issue failed duty_passes records the days %v served, want the day left unserved", days)
	}
	if marks := readMarks(t, database.Pool, before); len(marks) != 0 {
		t.Errorf("the attempt whose first issue failed marked %v, want no mark: it compared no issue", marks)
	}
	if lines := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep"); len(lines) != 1 || lines[0]["level"] != "ERROR" ||
		!strings.Contains(fmt.Sprint(lines[0]["error"]), errBacklinkStopped.Error()) {
		t.Errorf("the attempt whose first issue failed logged %v, want one ERROR line naming the fault", lines)
	}
	if lines := backlinkSweepLines(t, process.logs, "dispatch duty: leased pass incomplete; its period is left unserved"); len(lines) != 1 {
		t.Errorf("the attempt whose first issue failed logged %d lines that its period was left unserved, want one:\n%s", len(lines), process.logs.String())
	}

	fake.Advance(backlinkSweepRetry)
	fake.AwaitArmedAt(t, "the sweep loop to wait out the day its retry served", retryAt.Add(BacklinkSweepPeriod))

	record := readBacklinkSweepRecord(t, database.Pool, definition.ID)
	if record.lastEnded.IsZero() || !record.lastStarted.After(failed.lastStarted) ||
		!record.equal(backlinkSweepRecord{firstStarted: record.lastStarted, firstEnded: record.lastEnded, lastStarted: record.lastStarted, lastEnded: record.lastEnded}) {
		t.Errorf("after the retry the record is %+v, want the retry's start and end as both the first and the last sweep's, after the failed attempt's start %s", record, failed.lastStarted)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"})})
	if lines := backlinkSweepLines(t, process.logs, "dispatch: backlink count differs"); len(lines) != 1 || lines[0]["issue"] != "ACME-4" || lines[0]["definition"] != definition.ID {
		t.Errorf("the retry logged %v, want one line naming ACME-4's difference", lines)
	}
	started := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep started")
	ended := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep ended")
	if len(started) != 2 || len(ended) != 1 {
		t.Errorf("the two attempts logged %d `sweep started` lines and %d `sweep ended` lines, want 2 and 1", len(started), len(ended))
	}
	if days := backlinkSweepServedDays(t, database.Pool, definition.ID); len(days) != 1 || !days[0].Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("after the retry duty_passes records the days %v served, want 2026-12-08 alone", days)
	}

	if got := duty.ExclusiveAttemptForPeriod(ctx, nil, storetest.Leases(t, database.Pool), BacklinkSweepLease, backlinkSweepPeriodKey(definition.ID), retryAt.Add(time.Hour), BacklinkSweepPeriod, func(context.Context) bool {
		t.Error("a second process's attempt later in the day ran a sweep of its own")
		return true
	}); got != duty.AlreadyServed {
		t.Errorf("a second process's attempt later in the day came to %v, want AlreadyServed", got)
	}

	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
}

func TestASweepComesBackToAnIssueAfterAPassingConflict(t *testing.T) {
	t.Parallel()
	database, seed, process, worker := sweepingBacklinkProcess(t, func() error { return nil })
	definition := process.current(t)
	loseACME4sMark(t, database, seed, worker)
	before := lastMark(t, database.Pool)
	var reads atomic.Int32
	process.identity.pool = &backlinkSweepPool{
		BacklinkPool: database.Pool,
		begin:        func() error { return nil },
		beforeQuery: func(_ context.Context, _ string, args []any) error {
			if len(args) > 0 && args[0] == "ACME-4" && reads.Add(1) == 1 {
				return &pgconn.PgError{Code: "40001", Message: "could not serialize access"}
			}
			return nil
		},
	}

	fake := startBacklinkSweep(t, database, process.identity, backlinkSweepStart)
	retryAt := backlinkSweepStart.Add(backlinkSweepRetry)
	fake.AwaitArmedAt(t, "the sweep to wait to come back to ACME-4, whose comparison met a conflict", retryAt)
	first := readBacklinkSweepRecord(t, database.Pool, definition.ID)
	if first.lastStarted.IsZero() || !first.lastEnded.IsZero() {
		t.Errorf("after the conflict the record is %+v, want a start and no end", first)
	}
	requireMarks(t, readMarks(t, database.Pool, before), nil)

	fake.Advance(backlinkSweepRetry)
	fake.AwaitArmedAt(t, "the sweep to wait out the day it served once it compared ACME-4", retryAt.Add(BacklinkSweepPeriod))
	if record := readBacklinkSweepRecord(t, database.Pool, definition.ID); record.lastEnded.IsZero() || !record.lastStarted.Equal(first.lastStarted) {
		t.Errorf("after the retry the record is %+v, want the end of the sweep that started at %s", record, first.lastStarted)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"})})
	if ended := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep ended"); len(ended) != 1 || ended[0]["issues"] != float64(5) {
		t.Errorf("the sweep logged the ends %v, want one that counts all 5 issues over both attempts", ended)
	}
}

// TestASweepStoppedByAMovedCatalogIsTriedAgainOverTheNewDefinition holds the same rule to a sweep
// that stops where the catalog moves under it. Over the correctness seed, filled and settled, the
// loop's first attempt compares ACME-2 and stands at the transaction of the next issue while the
// check commits a migration that changes a column the count reads. The attempt stops there with
// ErrBacklinkCatalogMoved, registers the definition over the new catalog, records no end and
// leaves the day unserved. The check then fills that definition and loses a mark on ACME-4 under
// it, and the retry, inside the same day, compares every issue under the new definition, marks
// ACME-4 alone, records the end of the new definition's sweep, and only then records the day. The
// first definition's sweep never ends.
func TestASweepStoppedByAMovedCatalogIsTriedAgainOverTheNewDefinition(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	var begins atomic.Int32
	moved := newBacklinkHold()
	database, seed, process, _ := sweepingBacklinkProcess(t, func() error {
		if armed.Load() && begins.Add(1) == 3 {
			moved.stand()
		}
		return nil
	})
	definition := process.current(t)

	armed.Store(true)
	fake := startBacklinkSweep(t, database, process.identity, backlinkSweepStart)
	t.Cleanup(moved.release)
	testwait.Receive(t, "the sweep to stand at its second issue's transaction", moved.standing)
	applyBacklinkTestMigration(t, database, newestMigration(t, database)+1, countedColumnTypeMigration)
	moved.release()
	retryAt := backlinkSweepStart.Add(backlinkSweepRetry)
	fake.AwaitArmedAt(t, "the sweep loop to wait to try again after the catalog moved under it", retryAt)

	next := process.current(t)
	if next.ID == definition.ID || next.Catalog == definition.Catalog {
		t.Fatalf("after the attempt the process holds %+v, want the definition over the new catalog and not %+v", next, definition)
	}
	stopped := readBacklinkSweepRecord(t, database.Pool, definition.ID)
	if stopped.lastStarted.IsZero() || !stopped.lastEnded.IsZero() || !stopped.firstEnded.IsZero() {
		t.Errorf("after the attempt the record of the first definition is %+v, want a start and no end", stopped)
	}
	if days := backlinkSweepServedDays(t, database.Pool, definition.ID); len(days) != 0 {
		t.Errorf("after the attempt the catalog moved under duty_passes records the days %v served, want the day left unserved", days)
	}
	if lines := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep"); len(lines) != 1 || lines[0]["level"] != "ERROR" ||
		!strings.Contains(fmt.Sprint(lines[0]["error"]), ErrBacklinkCatalogMoved.Error()) {
		t.Errorf("the attempt logged %v, want one ERROR line naming the moved catalog", lines)
	}

	refilled := process.fill(t, database)
	loseACME4sMark(t, database, seed, refilled)
	before := lastMark(t, database.Pool)
	fake.Advance(backlinkSweepRetry)
	fake.AwaitArmedAt(t, "the sweep loop to wait out the day its retry served", retryAt.Add(BacklinkSweepPeriod))

	if record := readBacklinkSweepRecord(t, database.Pool, next.ID); record.lastEnded.IsZero() || !record.lastStarted.After(stopped.lastStarted) {
		t.Errorf("after the retry the record of the new definition is %+v, want a sweep that ended, started after the first definition's %s", record, stopped.lastStarted)
	}
	if record := readBacklinkSweepRecord(t, database.Pool, definition.ID); !record.equal(stopped) {
		t.Errorf("after the retry the record of the first definition is %+v, want what the stopped attempt left, %+v", record, stopped)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"})})
	if lines := backlinkSweepLines(t, process.logs, "dispatch: backlink count differs"); len(lines) != 1 || lines[0]["issue"] != "ACME-4" || lines[0]["definition"] != next.ID {
		t.Errorf("the retry logged %v, want one line naming ACME-4's difference under definition %s", lines, next.ID)
	}
	if days := backlinkSweepServedDays(t, database.Pool, next.ID); len(days) != 1 || !days[0].Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("after the retry duty_passes records the days %v served, want 2026-12-08 alone", days)
	}

	settleBacklinks(t, database, refilled)
	requireBacklinkCountsAreQ(t, database, next.ID, backlinkReaders)
}

func TestEachDefinitionSweepsItsOwnDailyCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	a := newBacklinkProcess(t, database, "sweep-a", backlinkTestBuild("sweep-a"))
	b := newBacklinkProcess(t, database, "sweep-b", backlinkTestBuild("sweep-b"))
	workerA, workerB := a.fill(t, database), b.fill(t, database)
	settleBacklinks(t, database, workerA, workerB)
	definitionA, definitionB := a.current(t), b.current(t)
	if tag, err := database.Pool.Exec(ctx, `
		update issue_backlink_counts set count = count + 7
		where issue_key = 'ACME-4' and definition_id = $1 and part = ''
	`, definitionB.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("corrupt B's public count: %v (%d rows)", err, tag.RowsAffected())
	}
	requireBacklinkCountsAreQ(t, database, definitionA.ID, backlinkReaders, "ACME-4")
	requireStoredOffQ(t, database.Pool, "ACME-4", definitionB.ID, "before B's daily sweep")
	before := lastMark(t, database.Pool)

	fakeA := startBacklinkSweep(t, database, a.identity, backlinkSweepStart)
	fakeA.AwaitArmed(t, "A's daily sweep to finish its first attempt", 1)
	if record := readBacklinkSweepRecord(t, database.Pool, definitionA.ID); record.lastEnded.IsZero() {
		t.Fatalf("A's correct counts left its daily sweep incomplete: %+v", record)
	}
	requireMarks(t, readMarks(t, database.Pool, before), nil)

	startB := backlinkSweepStart.Add(time.Minute)
	fakeB := startBacklinkSweep(t, database, b.identity, startB)
	fakeB.AwaitArmed(t, "B's daily sweep to finish its first attempt in A's period", 1)
	recordB := readBacklinkSweepRecord(t, database.Pool, definitionB.ID)
	if recordB.lastStarted.IsZero() || recordB.lastEnded.IsZero() {
		t.Fatalf("A served B's daily comparison: B's record is %+v", recordB)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{
		newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"}),
	})

	again := startBacklinkSweep(t, database, b.identity, startB.Add(time.Minute))
	again.AwaitArmed(t, "another B loop to find B's own period already complete", 1)
	if record := readBacklinkSweepRecord(t, database.Pool, definitionB.ID); !record.equal(recordB) {
		t.Errorf("a second B loop swept an already completed period: %+v, want %+v", record, recordB)
	}
	settleBacklinks(t, database, workerA, workerB)
	requireBacklinkCountsAreQ(t, database, definitionA.ID, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, definitionB.ID, backlinkReaders)
}

func TestTheSweepRetriesOnlyUnfinishedHeldKeysAndStartsANewPeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	process, pool := newBacklinkCutProcess(t, database)
	worker := process.fill(t, database)
	definition := worker.Definition
	loseACME4sMark(t, database, seed, worker)
	release := holdBacklinkClaim(t, database, "ACME-4")
	var compared filledInOrder
	pool.counting = compared.record
	boundary := duty.PeriodEnd(backlinkSweepStart, BacklinkSweepPeriod)
	start := boundary.Add(-2 * time.Minute)
	before := lastMark(t, database.Pool)

	fake := startBacklinkSweep(t, database, process.identity, start)
	armed := fake.AwaitArmed(t, "the sweep to wait after skipping ACME-4's held claim", 1)
	first := compared.read()
	if got := slices.Compact(slices.Sorted(slices.Values(first))); !slices.Equal(got, []string{"ACME-1", "ACME-2", "ACME-3", "ACME-5"}) {
		t.Fatalf("the first attempt compared %v, want every issue except held ACME-4", got)
	}
	if record := readBacklinkSweepRecord(t, database.Pool, definition); record.lastStarted.IsZero() || !record.lastEnded.IsZero() {
		t.Fatalf("the sweep with an unchecked, unowed key recorded %+v, want a start and no end", record)
	}
	if len(armed) != 1 || !armed[0].After(start) || !armed[0].Before(boundary) {
		t.Fatalf("the unfinished sweep is armed at %v, want a retry before %s", armed, boundary)
	}
	requireMarks(t, readMarks(t, database.Pool, before), nil)

	fake.Set(armed[0])
	armed = fake.AwaitArmed(t, "the still-held key to leave the sweep waiting at period end", 1)
	if got := compared.read(); !slices.Equal(got, first) {
		t.Fatalf("the retry redid completed comparisons: %v, want %v unchanged while ACME-4 stays held", got, first)
	}
	if record := readBacklinkSweepRecord(t, database.Pool, definition); !record.lastEnded.IsZero() {
		t.Fatalf("the retry recorded an end while ACME-4 remained unchecked: %+v", record)
	}
	if len(armed) != 1 || !armed[0].Equal(boundary) {
		t.Fatalf("the unfinished period waits until %v, want its boundary %s", armed, boundary)
	}

	fake.Set(boundary)
	armed = fake.AwaitArmed(t, "the next period's full sweep to leave only ACME-4 unfinished", 1)
	got := compared.read()
	if len(got) != 2*len(first) || !slices.Equal(got[:len(first)], first) || !slices.Equal(got[len(first):], first) {
		t.Fatalf("comparisons across the period boundary = %v, want the completed prefix %v once in each period", got, first)
	}
	incomplete := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep incomplete")
	if len(incomplete) != 1 || incomplete[0]["level"] != "WARN" || incomplete[0]["definition"] != definition ||
		fmt.Sprint(incomplete[0]["unfinished"]) != "[ACME-4]" {
		t.Errorf("the expired period reported %v, want its definition and ACME-4 as its only unfinished key", incomplete)
	}
	if record := readBacklinkSweepRecord(t, database.Pool, definition); !record.lastEnded.IsZero() {
		t.Fatalf("an incomplete period recorded an end after the next period started: %+v", record)
	}
	if len(armed) != 1 || !armed[0].After(boundary) || !armed[0].Before(boundary.Add(BacklinkSweepPeriod)) {
		t.Fatalf("the new period's unfinished key is armed at %v, want a retry inside that period", armed)
	}

	release()
	retryFrom := len(got)
	fake.Set(armed[0])
	fake.AwaitArmed(t, "the new period's sweep to finish after ACME-4 becomes free", 1)
	if got := slices.Compact(slices.Sorted(slices.Values(compared.read()[retryFrom:]))); !slices.Equal(got, []string{"ACME-4"}) {
		t.Errorf("the retry after release compared %v, want only unfinished ACME-4", got)
	}
	if record := readBacklinkSweepRecord(t, database.Pool, definition); record.lastEnded.IsZero() {
		t.Errorf("the next period did not complete after its last unchecked key became free: %+v", record)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{
		newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"}),
	})
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, definition, backlinkReaders)
}

func TestAnActiveSweepCrossesMidnightByItsCompletion(t *testing.T) {
	t.Parallel()
	for _, incomplete := range []bool{false, true} {
		name := "completed"
		if incomplete {
			name = "incomplete"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			seed := newBacklinkSeed(t, database)
			process, pool := newBacklinkCutProcess(t, database)
			worker := process.fill(t, database)
			loseACME4sMark(t, database, seed, worker)
			releaseClaim := holdBacklinkClaim(t, database, "ACME-4")
			var compared filledInOrder
			pool.counting = compared.record
			var ranks atomic.Int32
			var crossing atomic.Bool
			inside := make(chan context.Context, 1)
			gate := newBacklinkHold()
			process.identity.pool = &backlinkSweepPool{
				BacklinkPool: pool,
				begin:        func() error { return nil },
				beforeQuery: func(ctx context.Context, sql string, args []any) error {
					if sql == backlinkSweepRankSQL {
						ranks.Add(1)
					}
					if sql != pool.statement || len(args) == 0 || args[0] != "ACME-4" || !crossing.CompareAndSwap(true, false) {
						return nil
					}
					inside <- ctx
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-gate.freed:
					}
					if incomplete {
						return errBacklinkStopped
					}
					return nil
				},
			}
			boundary := duty.PeriodEnd(backlinkSweepStart, BacklinkSweepPeriod)
			start := boundary.Add(-2 * time.Minute)
			retryAt := start.Add(backlinkSweepRetry)
			fake := startBacklinkSweep(t, database, process.identity, start)
			t.Cleanup(gate.release)
			fake.AwaitArmedAt(t, "the last held key's retry", retryAt)
			first := compared.read()
			if got := slices.Compact(slices.Sorted(slices.Values(first))); !slices.Equal(got, []string{"ACME-1", "ACME-2", "ACME-3", "ACME-5"}) {
				t.Fatalf("initial comparisons = %v, want every issue except held ACME-4", got)
			}
			releaseClaim()
			crossing.Store(true)
			fake.Set(retryAt)
			active := testwait.Receive(t, "ACME-4's active comparison before midnight", inside)
			after := boundary.Add(time.Second)
			fake.Set(after)
			if err := active.Err(); err != nil {
				t.Fatalf("midnight canceled the active comparison: %v", err)
			}
			if held, err := duty.LeaseHeld(ctx, database.Pool, BacklinkSweepLease); err != nil || !held {
				t.Fatalf("active comparison holds the shared lease = %t, %v; want true", held, err)
			}
			if record := readBacklinkSweepRecord(t, database.Pool, worker.Definition); !record.lastEnded.IsZero() {
				t.Fatalf("the unfinished active comparison recorded an end: %+v", record)
			}
			if days := backlinkSweepServedDays(t, database.Pool, worker.Definition); len(days) != 0 {
				t.Fatalf("the unfinished active comparison served %v, want none", days)
			}
			gate.release()
			next, served := retryAt.Add(BacklinkSweepPeriod), boundary.Add(-BacklinkSweepPeriod)
			wantRanks := int32(1)
			wantIssues := []string{"ACME-4"}
			if incomplete {
				next, served = after.Add(BacklinkSweepPeriod), boundary
				wantRanks = 2
				wantIssues = []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5"}
			}
			fake.AwaitArmedAt(t, "the completed period's next scheduled sweep", next)
			got := compared.read()
			if len(got) < len(first) || !slices.Equal(got[:len(first)], first) {
				t.Fatalf("the completed prefix changed from %v to %v", first, got)
			}
			if suffix := slices.Compact(slices.Sorted(slices.Values(got[len(first):]))); !slices.Equal(suffix, wantIssues) {
				t.Errorf("comparisons after midnight = %v, want %v", suffix, wantIssues)
			}
			if got := ranks.Load(); got != wantRanks {
				t.Errorf("full sweep ranks = %d, want %d", got, wantRanks)
			}
			if days := backlinkSweepServedDays(t, database.Pool, worker.Definition); len(days) != 1 || !days[0].Equal(served) {
				t.Errorf("served periods = %v, want %s alone", days, served)
			}
			if record := readBacklinkSweepRecord(t, database.Pool, worker.Definition); record.lastEnded.IsZero() {
				t.Errorf("completed comparisons recorded no end: %+v", record)
			}
			warnings := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep incomplete")
			if incomplete {
				if len(warnings) != 1 || warnings[0]["definition"] != worker.Definition || fmt.Sprint(warnings[0]["unfinished"]) != "[ACME-4]" ||
					warnings[0]["period_end"] != boundary.Format(time.RFC3339Nano) {
					t.Errorf("expired incomplete period warnings = %v, want ACME-4 at %s", warnings, boundary)
				}
			} else if len(warnings) != 0 {
				t.Errorf("successful crossing reported an incomplete period: %v", warnings)
			}
			settleBacklinks(t, database, worker)
			requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
		})
	}
}
