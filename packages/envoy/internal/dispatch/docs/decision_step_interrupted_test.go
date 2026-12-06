package docs

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// interruptedAsks is how many asks TestAnInterruptedAsksPassReportsWhatItCommittedAndNoUncountedRemaining
// seeds naming no node: more than two of graphcensus's batches of 200, so the asks pass commits
// its first batch, fails its second, and leaves a third.
const interruptedAsks = 450

// failSecondAskMark is a trigger of the test's own that fails the second statement that writes
// asks rows once it is installed and lets every other one through. The asks pass marks each batch
// in one statement, so its first batch commits and its second fails; a sequence moves whatever the
// transaction that draws from it does, so the failure does not come back on a later pass.
const failSecondAskMark = `
	create sequence fail_second_ask_mark;
	create function fail_second_ask_mark() returns trigger language plpgsql as $$
	begin
		if nextval('fail_second_ask_mark') = 2 then
			raise exception 'the second mark of a batch of asks fails';
		end if;
		return null;
	end $$;
	create trigger fail_second_ask_mark before update on asks
		for each statement execute function fail_second_ask_mark();`

// A boot whose asks pass an error stops reports the rows the pass's committed batches stated, and
// no count of the rows it left, which it never read: a first boot cancelled at its bound logged
// `remaining=0` over thousands of asks it had not reached. Every batch it committed stays, and the
// boot answers the error. The boot after it states the rest and reports the count it read.
//
// The release before writes interruptedAsks asks naming no node, and the second batch's mark of
// its rows fails once (failSecondAskMark). The first boot answers that failure; its line for the
// asks pass names as many rows as the asks rows that name their node, which are more than none and
// fewer than all, and names a remaining count only where it is the count of the rows still naming
// none. The second boot answers nil, marks every ask, and its line names the rows it stated and a
// remaining count of zero.
func TestAnInterruptedAsksPassReportsWhatItCommittedAndNoUncountedRemaining(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	_, issue := seedUnmarkedAsk(t, database, "HALT")
	if _, err := database.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question)
		select $1, '{"kind":"user","id":"alice"}', 'Ship it, ' || i || '?' from generate_series(2, $2::int) i
	`, issue, interruptedAsks); err != nil {
		t.Fatalf("seed the asks of %s naming no node: %v", issue, err)
	}
	if _, err := database.Pool.Exec(ctx, failSecondAskMark); err != nil {
		t.Fatalf("install the trigger that fails the second mark of a batch of asks: %v", err)
	}

	interrupted := &logtest.Recorder{}
	err := NewDecisionStep(database, catchUpCommit, slog.New(interrupted)).Boot(testwait.Context(t))
	if failure := (*pgconn.PgError)(nil); !errors.As(err, &failure) || failure.Code != "P0001" {
		t.Fatalf("the boot whose second ask batch fails answered %v, want that batch's failure", err)
	}
	marked, owed := countAskMarks(t, database)
	if marked == 0 || owed == 0 {
		t.Fatalf("%d asks name their node and %d name none after the interrupted boot, want the first batch's marks kept and the rest owed", marked, owed)
	}
	line := asksPassLine(t, interrupted)
	if rows, ok := line["rows"]; !ok || rows.Int64() != marked {
		t.Errorf("the interrupted boot reports rows %v for the asks pass, want %d, the asks it marked: %v", rows, marked, line)
	}
	if remaining, ok := line["remaining"]; ok && remaining.Int64() != owed {
		t.Errorf("the interrupted boot reports remaining %d for the asks pass, which counted nothing, while %d asks name no node: %v",
			remaining.Int64(), owed, line)
	}

	finished := &logtest.Recorder{}
	if err := NewDecisionStep(database, catchUpCommit, slog.New(finished)).Boot(testwait.Context(t)); err != nil {
		t.Fatalf("the boot after the interrupted one answered %v, want nil", err)
	}
	if after, left := countAskMarks(t, database); after != interruptedAsks || left != 0 {
		t.Fatalf("%d asks name their node and %d name none after the second boot, want all %d marked", after, left, interruptedAsks)
	}
	if stillOwed, err := graphcensus.AsksOwed(ctx, database); err != nil || stillOwed {
		t.Fatalf("phase 1 owes a row %t (%v) after the second boot, want nothing owed", stillOwed, err)
	}
	line = asksPassLine(t, finished)
	if rows, ok := line["rows"]; !ok || rows.Int64() != owed {
		t.Errorf("the second boot reports rows %v for the asks pass, want %d, the asks the first left: %v", rows, owed, line)
	}
	if remaining, ok := line["remaining"]; !ok || remaining.Int64() != 0 {
		t.Errorf("the second boot reports remaining %v for the asks pass, want the zero it counted: %v", remaining, line)
	}
}

// countAskMarks counts the asks rows that name their node and those that name none.
func countAskMarks(t *testing.T, database *store.Store) (marked, owed int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where node_kind is not null), count(*) filter (where node_kind is null) from asks
	`).Scan(&marked, &owed); err != nil {
		t.Fatalf("count the asks naming their node: %v", err)
	}
	return marked, owed
}

// asksPassLine is the attributes of the one line records holds for the asks pass, the line whose
// kind is "asks" (graphcensus's backfillAsks), keyed by name.
func asksPassLine(t *testing.T, records *logtest.Recorder) map[string]slog.Value {
	t.Helper()
	var lines []map[string]slog.Value
	for _, record := range records.Records() {
		attributes := map[string]slog.Value{}
		record.Attrs(func(attribute slog.Attr) bool {
			attributes[attribute.Key] = attribute.Value.Resolve()
			return true
		})
		if kind, ok := attributes["kind"]; ok && kind.String() == "asks" {
			lines = append(lines, attributes)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the boot logged %d lines for the asks pass, want one: %v", len(lines), lines)
	}
	return lines[0]
}
