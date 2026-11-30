package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sweep's checks hold R5's "a daily sweep finds a lost mark on an existing count: it compares
// each stored part of each issue with the base statement ... and marks and logs each part that
// differs", and decision 10's record of its length. A lost mark is one a check deletes after its
// write committed and before the worker took it, so the worker, settled, leaves the stored count
// of that write's issue off Q; the sweep then finds the part that differs, marks the issue alone
// and logs the part, and the worker, settled again, stores Q.

// wantBacklinkParts is every part issue's stored count must hold now, read through q from the
// oracle as refstest.RequireBacklinkCountsAreQ reads it: the first part Q(NULL), and for each
// author of a node reserved for its author, Q(a) − Q(NULL) where that is not 0.
func wantBacklinkParts(t *testing.T, q Queryer, issue string) map[string]int {
	t.Helper()
	author := graphstore.AuthorSQL("made_by")
	rows, err := q.Query(context.Background(), `
		select distinct (`+author+`)::text from graph_nodes where visibility = 'author' and (`+author+`) is not null order by 1`)
	if err != nil {
		t.Fatalf("read the authors of the nodes reserved for their author: %v", err)
	}
	authors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the authors of the nodes reserved for their author: %v", err)
	}
	public := baseBacklinkCount(t, q, issue, nil)
	parts := map[string]int{"": public}
	for _, author := range authors {
		if part := baseBacklinkCount(t, q, issue, author) - public; part != 0 {
			parts[author] = part
		}
	}
	return parts
}

// loseBacklinkMarks commits write alone in its transaction and then deletes every raw mark it
// left, before any worker takes one: a mark lost after its write committed. It fails t where the
// write left no mark, which would make the loss no loss.
func loseBacklinkMarks(t *testing.T, database *store.Store, write func(tx pgx.Tx)) {
	t.Helper()
	before := lastMark(t, database.Pool)
	commitBacklinkWrite(t, database, write)
	if marks := markIDsAbove(t, database.Pool, before); len(marks) == 0 {
		t.Fatal("the write left no raw mark, so there is no mark for the check to lose")
	}
	if _, err := database.Pool.Exec(context.Background(), `delete from backlink_marks where id > $1`, before); err != nil {
		t.Fatalf("lose the write's raw marks: %v", err)
	}
}

// backlinkSweepLines is every line logs holds whose msg is msg, each as its attributes.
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
// correctness seed with every count stored, on a database of its own:
//
//   - lost-public-mark: a comment's mention of ACME-4, which every reader sees, so ACME-4's first
//     part is stored one below the count;
//   - lost-author-mark: a second block of the comment whose first block is reserved for alice,
//     reserved for alice too and citing ACME-2, so ACME-2's part of alice alone is one below;
//   - missing-part: a block of that comment reserved for alice that cites ACME-4, whose count had
//     no part of alice, so alice's part is counted and not stored;
//   - extra-part: the removal of the link of alice's block into ACME-2, so alice's part of ACME-2
//     is stored and no longer counted.
//
// In each the write's raw marks are lost, the worker settles and leaves the stored count off Q;
// the sweep compares every issue, marks that one issue alone (op sweep) and logs exactly the part
// that differs with its stored and counted numbers, `none` for a part that is not there; and the
// worker, settled again, stores Q for every reader.
func TestSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// aliceBlock is a block b of the seed's comment whose first block is reserved for alice, itself
	// reserved for alice, citing issue.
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
		// part is the reader whose part differs, nobody for the first part.
		part  func(t *testing.T, q Queryer) string
		write func(t *testing.T, seed markSeed) func(tx pgx.Tx)
	}{
		{"lost-public-mark", "ACME-4", func(*testing.T, Queryer) string { return "" }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
			return func(tx pgx.Tx) {
				execFixture(t, tx, "cite ACME-4 from the seed's comment", `
					insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
				`, seed.comment)
			}
		}},
		{"lost-author-mark", "ACME-2", func(t *testing.T, q Queryer) string { return backlinkPartOf(t, q, backlinkAlice) }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
			return aliceBlock(seed, "b2", "ACME-2")
		}},
		{"missing-part", "ACME-4", func(t *testing.T, q Queryer) string { return backlinkPartOf(t, q, backlinkAlice) }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
			return aliceBlock(seed, "b2", "ACME-4")
		}},
		{"extra-part", "ACME-2", func(t *testing.T, q Queryer) string { return backlinkPartOf(t, q, backlinkAlice) }, func(t *testing.T, seed markSeed) func(tx pgx.Tx) {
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
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database, seed, worker := backlinkSettledSeed(t, "definition")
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
			requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
		})
	}
}

// backlinkSweepRecord is the sweep's record in a definition's row: the first sweep that ended,
// and the last, each start and end zero where unset.
type backlinkSweepRecord struct {
	firstStarted, firstEnded, lastStarted, lastEnded time.Time
}

// equal says r and other hold the same four instants.
func (r backlinkSweepRecord) equal(other backlinkSweepRecord) bool {
	return r.firstStarted.Equal(other.firstStarted) && r.firstEnded.Equal(other.firstEnded) &&
		r.lastStarted.Equal(other.lastStarted) && r.lastEnded.Equal(other.lastEnded)
}

// readBacklinkSweepRecord is definition's sweep record, read through q.
func readBacklinkSweepRecord(t *testing.T, q Queryer, definition string) backlinkSweepRecord {
	t.Helper()
	var record backlinkSweepRecord
	var firstStarted, firstEnded, lastStarted, lastEnded *time.Time
	if err := q.QueryRow(context.Background(), `
		select first_sweep_started_at, first_sweep_ended_at, last_sweep_started_at, last_sweep_ended_at
		from backlink_count_definitions where id = $1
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

// requireTheSweepEndedLine holds the nth `sweep ended` line logs holds to swept: its start, its
// end and its length, the end less the start, to the nanosecond.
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
	if started := backlinkSweepLines(t, logs, "dispatch: backlink count sweep started"); len(started) <= n {
		t.Errorf("the sweeps logged %d `sweep started` lines, want one beside each `sweep ended` line", len(started))
	}
}

// TestTheSweepRecordsItsLength holds decision 10's record of the sweep: over the correctness seed,
// filled and settled by the process's own definition, a sweep stopped by a fault in its first
// count records its start and no end, and leaves the first sweep's pair without an end; the next
// sweep, which ends, records its own start and end as both the first and the last sweep's, and
// logs both with its length; a second sweep moves the last pair alone, the first kept; and the
// sweep RunBacklinkSweep runs under its lease, from a tick at its start, moves the last pair again
// and records the period it served in duty_passes.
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

	first, err := worker.sweep(ctx)
	if err != nil {
		t.Fatalf("the first sweep: %v", err)
	}
	if first.compared != 5 || first.marked != 0 {
		t.Errorf("the first sweep compared %d issues and marked %d, want the seed's 5 compared and none marked", first.compared, first.marked)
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
		fmt.Sprintf("%s/%d", BacklinkSweepLease, BacklinkSweepPeriod.Nanoseconds())).Scan(&served); err != nil {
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
