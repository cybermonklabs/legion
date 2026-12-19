package embedqueue

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These are main's statements at 605c67fb, captured before replacing the window recount.
// They must not be updated to follow the new implementation. The coverage read and its settings
// are unchanged by the part ledger; requireMainsAnswer still compares all three report oracles.
//
//go:embed testdata/main_window_recount_statement.sql
var mainWindowRecountStatement string

//go:embed testdata/main_fold_statement.sql
var mainFoldStatement string

func quietCounts(database *store.Store) CountsDeps {
	return CountsDeps{Store: database, Logger: slog.New(&logtest.Recorder{})}
}

func TestTheFirstWindowRepairLogsOneSummaryAndNoWarningsForEmptyParts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, kind := range windowCoverageKinds {
		var bounds []string
		if err := database.Pool.QueryRow(ctx, `select search_coverage_part_bounds($1)`, kind).Scan(&bounds); err != nil {
			t.Fatal(err)
		}
		insertPartRows(t, database.Pool, kind, append([]string{""}, bounds...)...)
		embedRowAs(t, database.Pool, kind, bounds[1], configuredIdentity)
		updateRow(t, database.Pool, kind, bounds[2], `dead = true`)
	}
	// The migration creates an empty ledger beside existing windows.
	mustExec(t, database.Pool, `delete from search_coverage_window_parts`)
	records := &logtest.Recorder{}
	counts := CountsDeps{Store: database, Logger: slog.New(records)}
	if err := counts.recount(ctx); err != nil {
		t.Fatal(err)
	}
	const summaryMessage = "dispatch embedqueue: window coverage ledger repair summary"
	summaries := passRecords(records, slog.LevelInfo, summaryMessage)
	if len(summaries) != 1 {
		t.Fatalf("first pass logged %d summaries, want one", len(summaries))
	}
	attrs := attrsOf(summaries[0])
	if !attrs["complete"].Bool() || attrs["parts_with_drift"].Int64() != int64(windowParts) || attrs["empty_parts_with_drift"].Int64() != int64(windowParts) {
		t.Fatalf("first pass summary = %v, want all %d empty parts filled", attrs, windowParts)
	}
	totals := attrs["drift_by_class"].Any().([]windowDriftTotal)
	if len(totals) != 12 {
		t.Fatalf("summary has %d classes, want three per window kind: %+v", len(totals), totals)
	}
	for _, total := range totals {
		// Each part of a kind holds one row: one part the embedded row, one the dead row and every
		// other part an unembedded live row.
		want := int64(windowPartCounts[total.Kind] - 2)
		if total.Matched || total.Dead {
			want = 1
		}
		if total.DriftItems != want || total.AddedItems != want || total.RemovedItems != 0 || int64(total.Parts) != want {
			t.Errorf("first pass class = %+v, want %d added items in as many parts", total, want)
		}
	}
	for _, record := range records.Records() {
		if record.Level >= slog.LevelWarn {
			t.Errorf("first pass warned for an empty part: %s %v", record.Message, attrsOf(record))
		}
	}
	requireWindowLedger(t, database)

	// A later untriggered class move in a part that held ledger rows retains both per-class
	// warnings, and the summary retains both directions, not only their cancelling net.
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		updateRow(t, q, "document_block", "", `dead = true`)
	})
	records = &logtest.Recorder{}
	counts.Logger = slog.New(records)
	if err := counts.recount(ctx); err != nil {
		t.Fatal(err)
	}
	summaries = passRecords(records, slog.LevelInfo, summaryMessage)
	if len(summaries) != 1 {
		t.Fatalf("later pass logged %d summaries, want one", len(summaries))
	}
	attrs = attrsOf(summaries[0])
	if attrs["parts_with_drift"].Int64() != 1 || attrs["empty_parts_with_drift"].Int64() != 0 {
		t.Fatalf("later pass summary = %v, want one formerly filled part", attrs)
	}
	warnings := passRecords(records, slog.LevelWarn, "dispatch embedqueue: window coverage ledger repaired")
	if len(warnings) != 2 {
		t.Fatalf("later pass logged %d per-class warnings, want both sides of the move", len(warnings))
	}
	totals = attrs["drift_by_class"].Any().([]windowDriftTotal)
	var added, removed int64
	for _, total := range totals {
		added += total.AddedItems
		removed += total.RemovedItems
	}
	if added != 1 || removed != 1 {
		t.Fatalf("later pass totals = %+v, want one added and one removed item", totals)
	}
	requireWindowLedger(t, database)
}

// requireWindowLedger compares each part's ledger with an independent count of its current rows.
// Zero-sum ledger classes need no matching row. It is used only with no untriggered write pending.
func requireWindowLedger(t *testing.T, database *store.Store) {
	t.Helper()
	var differences int
	err := database.Pool.QueryRow(context.Background(), `
		with actual as (
			select kind, search_coverage_part(kind, id) as part,
			       case when embedding is not null and embedded_hash = content_hash then coalesce(model, '') else '' end as model,
			       coalesce(embedding is not null and embedded_hash = content_hash, false) as matched,
			       dead, count(*) as items
			from embeddings where kind = any($1::text[]) and text_snapshot ~ '[^[:space:]]'
			group by 1, 2, 3, 4, 5),
		ledger as (
			select kind, part, model, matched, dead, sum(items)::bigint as items
			from search_coverage_window_parts group by 1, 2, 3, 4, 5)
		select count(*) from actual full join ledger using (kind, part, model, matched, dead)
		where coalesce(actual.items, 0) <> coalesce(ledger.items, 0)`, windowCoverageKinds).Scan(&differences)
	if err != nil || differences != 0 {
		t.Fatalf("window ledger differs from %d exact part classes (%v), want none", differences, err)
	}
}

func insertPartRows(t *testing.T, q querier, kind string, ids ...string) {
	t.Helper()
	mustExec(t, q, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select $1, id, 'A window in a fixed range', 'range-text' from unnest($2::text[]) id`, kind, ids)
}

func TestWindowLedgerKeepsEveryClassAndPartMove(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	check := func() {
		t.Helper()
		requireWindowLedger(t, database)
		var differences int
		err := database.Pool.QueryRow(ctx, `
			with ledger as (select kind, model, matched, dead, sum(items) as items
			                from search_coverage_window_parts group by 1, 2, 3, 4),
			deltas as (select kind, model, matched, dead, sum(items) as items
			           from search_coverage_deltas where kind = any($1::text[]) group by 1, 2, 3, 4)
			select count(*) from ledger full join deltas using (kind, model, matched, dead)
			where coalesce(ledger.items, 0) <> coalesce(deltas.items, 0)`, windowCoverageKinds).Scan(&differences)
		if err != nil || differences != 0 {
			t.Fatalf("ledger and deltas differ in %d window classes (%v)", differences, err)
		}
	}
	seedWindowStates(t, database.Pool)
	check()
	// "001" and "fff" are document_block's first and last bounds; "7ff#one" lies in a middle part.
	insertPartRows(t, database.Pool, "document_block", "", "001", "7ff#one", "fff", "日本語#one")
	check()
	embedRowAs(t, database.Pool, "document_block", "001", configuredIdentity)
	check()
	updateRow(t, database.Pool, "document_block", "001", `id = 'fff#move', dead = true`)
	check()
	updateRow(t, database.Pool, "document_block", "fff#move", `kind = 'ask_part', id = 'ask/80#move', model = $3`, foreignIdentity)
	check()
	updateRow(t, database.Pool, "ask_part", "ask/80#move", `embedded_hash = 'stale', text_snapshot = E' \t'`)
	check()
	updateRow(t, database.Pool, "ask_part", "ask/80#move", `text_snapshot = 'Text again', embedded_hash = content_hash, model = null`)
	check()
	mustExec(t, database.Pool, `delete from embeddings where id in ('', 'fff', 'ask/80#move')`)
	check()
	var before, after int
	mustScan := func(into *int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_coverage_window_parts`).Scan(into); err != nil {
			t.Fatal(err)
		}
	}
	mustScan(&before)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = now()`)
	mustScan(&after)
	if after != before {
		t.Fatalf("claims inserted %d ledger rows, want none", after-before)
	}
	mustExec(t, database.Pool, `truncate embeddings`)
	check()
	mustScan(&after)
	if after != 0 {
		t.Fatalf("truncate left %d ledger rows", after)
	}
}

func TestWindowPartBoundsMatchEveryCollatedRange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	collations := []string{"default", "C"}
	rows, err := database.Pool.Query(ctx, `select collname::text from pg_collation
		where collname in ('en_US', 'en_US.utf8', 'en-US-x-icu') order by collname`)
	if err != nil {
		t.Fatal(err)
	}
	collations, err = pgx.AppendRows(collations, rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range windowCoverageKinds {
		prefix := map[string]string{"document_block": "", "comment_block": "comment/", "message_block": "message/", "ask_part": "ask/"}[kind]
		parts := windowPartCounts[kind]
		var bounds []string
		if err := database.Pool.QueryRow(ctx, `select search_coverage_part_bounds($1)`, kind).Scan(&bounds); err != nil {
			t.Fatal(err)
		}
		// The bounds are hex prefixes at one step: as many digits as the kind's parts need, two up
		// to 256 parts and three up to 4,096, each part that many prefixes wide.
		digits := 2
		if parts > 256 {
			digits = 3
		}
		step := (1 << (4 * digits)) / parts
		want := make([]string, parts-1)
		for i := range want {
			want[i] = fmt.Sprintf("%s%0*x", prefix, digits, (i+1)*step)
		}
		if !slices.Equal(bounds, want) {
			t.Fatalf("%s bounds differ from the fixed hex ranges of its %d parts", kind, parts)
		}
		// A window id led by a uuid at each part's lower bound, in part order.
		led := make([]string, parts)
		for part := range led {
			led[part] = fmt.Sprintf("%s%0*x%s-0000-4000-8000-000000000000#b1", prefix, digits, part*step, strings.Repeat("0", 8-digits))
		}
		ids := append(slices.Clone(want), "", "!", " ", "0", "日本語", "é", "Z", "document_block/oracle#current", "comment/oracle#current",
			prefix, prefix+"0", prefix+"f", prefix+"g", prefix+"1-0", prefix+"A0")
		ids = append(ids, led...)
		// An id just after each bound and the bound one character short, just before it, so every
		// bound, the coarse and the leaf ones of search_coverage_part among them, has an id on each side.
		for _, bound := range want {
			ids = append(ids, bound+"#x", bound[:len(bound)-1])
		}
		for _, collation := range collations {
			collate := pgx.Identifier{collation}.Sanitize()
			var wrong int
			query := `with bounds as (select search_coverage_part_bounds($1) as b),
				ids as (select id from unnest($2::text[]) id)
				select count(*) from ids, bounds
				where search_coverage_part($1, id collate ` + collate + `) is distinct from (
					select count(*)::smallint from unnest(b) bound where id collate ` + collate + ` >= bound collate ` + collate + `)`
			if err := database.Pool.QueryRow(ctx, query, kind, ids).Scan(&wrong); err != nil || wrong != 0 {
				t.Fatalf("%s under %s: %d ids bucketed outside their range (%v)", kind, collation, wrong, err)
			}
			query = `select count(*) from unnest($2::text[]) with ordinality as led (id, n)
				where search_coverage_part($1, id collate ` + collate + `) <> n - 1`
			if err := database.Pool.QueryRow(ctx, query, kind, led).Scan(&wrong); err != nil || wrong != 0 {
				t.Fatalf("%s under %s: %d uuid-led ids outside the part their first digits name (%v)", kind, collation, wrong, err)
			}
			query = `select count(*) from generate_series(1, $2::int) n
				where (search_coverage_part_bounds($1))[n] collate ` + collate + ` >= (search_coverage_part_bounds($1))[n+1] collate ` + collate
			if err := database.Pool.QueryRow(ctx, query, kind, parts-2).Scan(&wrong); err != nil || wrong != 0 {
				t.Fatalf("%s under %s: %d bounds are not sorted (%v)", kind, collation, wrong, err)
			}
		}
	}
}

func TestWindowRepairFollowsDisabledTriggersAtBothEdgesAndBounds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedWindowStates(t, database.Pool)
	fillCounts(t, database)
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		for _, kind := range windowCoverageKinds {
			var bounds []string
			if err := q.QueryRow(ctx, `select search_coverage_part_bounds($1)`, kind).Scan(&bounds); err != nil {
				t.Fatal(err)
			}
			insertPartRows(t, q, kind, "", bounds[0], bounds[len(bounds)/2], bounds[len(bounds)-1], "日本語#edge")
			updateRow(t, q, kind, kind+"/oracle#current", `dead = true, embedded_hash = 'a restored older hash'`)
			mustExec(t, q, `delete from embeddings where kind = $1 and id = $2`, kind, kind+"/oracle#foreign")
		}
	})
	if err := quietCounts(database).recount(ctx); err != nil {
		t.Fatal(err)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after repairing boundaries and class moves without triggers")
}

func TestWindowRepairSnapshotsKeepCrossPartWritesAndOldBuildFolds(t *testing.T) {
	t.Parallel()
	for _, commitAt := range []string{"before both", "between parts", "after both"} {
		t.Run(commitAt, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			// document_block's parts 0x400 and 0xc00.
			insertPartRows(t, database.Pool, "document_block", "40000000#delete", "c0000000#embed")
			fillCounts(t, database)
			writer, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(ctx)
			// One statement moves classes in two different parts in the same transaction.
			mustExec(t, writer, `update embeddings set dead = true where kind = 'document_block'`)
			committed, folded := false, 0
			counts := quietCounts(database)
			parts := windowPartCounts["document_block"]
			counts.partRepaired = func(kind string, part int) {
				if kind != "document_block" {
					return
				}
				at := map[string]int{"before both": 0, "between parts": parts / 2, "after both": parts - 1}[commitAt]
				if !committed && part == at {
					if err := writer.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					committed = true
				}
				if part%(parts/16) == 0 {
					runOldCountsStatement(t, database, mainFoldStatement)
					folded++
				}
			}
			if err := counts.recount(ctx); err != nil {
				t.Fatal(err)
			}
			if !committed || folded == 0 {
				t.Fatal("the ordered write or old-build folds never ran")
			}
			requireWindowLedger(t, database)
			requireMainsAnswer(t, database, "after a cross-part writer committed "+commitAt)
		})
	}
}

func runOldCountsStatement(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	mustExec(t, tx, countsLock)
	mustExec(t, tx, mainRouteCoverageSettings)
	mustExec(t, tx, statement, args...)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestWindowRepairWorksBesideAnOldBuildRecountAndAnotherPass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedEveryCoverageState(t, database)
	fillCounts(t, database)
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		insertPartRows(t, q, "document_block", "01000000#restored", "ff000000#restored")
	})
	counts := quietCounts(database)
	oldRuns := 0
	parts := windowPartCounts["document_block"]
	counts.partRepaired = func(kind string, part int) {
		if kind == "document_block" && (part == 0 || part == parts/2 || part == parts-1) {
			runOldCountsStatement(t, database, mainWindowRecountStatement, windowCoverageKinds)
			runOldCountsStatement(t, database, mainFoldStatement)
			oldRuns++
		}
	}
	// The pass whose repairs call runOldCountsStatement, which can fail the test, runs on the test's
	// own goroutine; the other pass runs beside it, both let go together.
	ended := make(chan error, 1)
	var start sync.WaitGroup
	start.Add(2)
	go func() {
		start.Done()
		start.Wait()
		ended <- quietCounts(database).recount(ctx)
	}()
	start.Done()
	start.Wait()
	if err := counts.recount(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the other recount pass", ended); err != nil {
		t.Fatal(err)
	}
	if oldRuns != 3 {
		t.Fatalf("old recount ran %d times, want three", oldRuns)
	}
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after two passes and old-build recounts")
	// Old code remains valid after reconciliation as well as during repair.
	runOldCountsStatement(t, database, mainWindowRecountStatement, windowCoverageKinds)
	runOldCountsStatement(t, database, mainFoldStatement)
	requireMainsAnswer(t, database, "after the old build recounts after reconciliation")
}

func TestAnIncompleteWindowPassNeverReconcilesOrMarksFilled(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	// document_block's first part and its last, the one that refuses its repair.
	insertPartRows(t, database.Pool, "document_block", "00000000#one", "fff00000#two")
	// A permanent per-part failure after several parts have committed. Two attempts both fail.
	mustExec(t, database.Pool, fmt.Sprintf(`alter table search_coverage_window_parts add constraint refuse_repair
		check (kind <> 'document_block' or part <> %d) not valid`, windowPartCounts["document_block"]-1))
	counts := quietCounts(database)
	if err := counts.fill(ctx); err == nil {
		t.Fatal("fill succeeded despite a part that cannot be repaired")
	}
	var filled bool
	var baseRows int
	if err := database.Pool.QueryRow(ctx, `select exists(select 1 from search_coverage_filled),
		(select count(*) from search_coverage_counts where kind = any($1::text[]))`, windowCoverageKinds).Scan(&filled, &baseRows); err != nil {
		t.Fatal(err)
	}
	if filled || baseRows != 0 {
		t.Fatalf("partial pass left filled=%t and %d window base rows, want neither", filled, baseRows)
	}
	mustExec(t, database.Pool, `alter table search_coverage_window_parts drop constraint refuse_repair`)
	if err := counts.fill(ctx); err != nil {
		t.Fatal(err)
	}
	requireMainsAnswer(t, database, "after a fresh complete pass following failure")
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	counts.partRepaired = func(string, int) { cancel() }
	if err := counts.recount(cancelled); err == nil {
		t.Fatal("cancelled partial recount succeeded")
	}
	requireMainsAnswer(t, database, "after cancellation leaves completed counts intact")
}

// TestAFillsNextAttemptLeavesOutThePartsAnEarlierAttemptRepaired holds the attempts of one fill in
// one process, which share the parts they repaired (CountsDeps.fillRepaired, as fillUnlessFilled
// sets it). An attempt cut off once document_block's part 100 has committed records that kind's
// parts 0 to 100 and no other, leaves the counts not filled and logs an incomplete summary. The
// next attempt repairs every other part once and none of those, logs a complete summary and marks
// the fill, and the counts follow a window written with its triggers on, between the two attempts,
// in a part the first one repaired.
func TestAFillsNextAttemptLeavesOutThePartsAnEarlierAttemptRepaired(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const summaryMessage = "dispatch embedqueue: window coverage ledger repair summary"
	requireFilled := func(stage string, want bool) {
		t.Helper()
		var filled bool
		if err := database.Pool.QueryRow(ctx, countsFilled).Scan(&filled); err != nil {
			t.Fatalf("%s: read whether the counts are filled: %v", stage, err)
		}
		if filled != want {
			t.Fatalf("%s: the counts are filled=%t, want %t", stage, filled, want)
		}
	}
	// document_block's parts 0x010 and 0x800.
	insertPartRows(t, database.Pool, "document_block", "01000000#first", "80000000#second")
	records := &logtest.Recorder{}
	counts := CountsDeps{Store: database, Logger: slog.New(records), fillRepaired: repairedParts{}}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	counts.partRepaired = func(kind string, part int) {
		if kind == "document_block" && part == 100 {
			cancel()
		}
	}
	if err := counts.fill(cancelled); err == nil {
		t.Fatal("a fill cut off once document_block's part 100 committed succeeded")
	}
	requireFilled("after the cut-off attempt", false)
	if len(counts.fillRepaired) != 101 || !counts.fillRepaired.has(windowPartsLedger, "document_block", 100) ||
		counts.fillRepaired.has(windowPartsLedger, "document_block", 101) {
		t.Fatalf("the cut-off attempt recorded %d parts, want document_block's parts 0 to 100", len(counts.fillRepaired))
	}
	if summaries := passRecords(records, slog.LevelInfo, summaryMessage); len(summaries) != 1 || attrsOf(summaries[0])["complete"].Bool() {
		t.Fatalf("the cut-off attempt logged %d summaries, want one that is not complete", len(summaries))
	}

	// document_block's part 0x020, which the first attempt repaired.
	insertPartRows(t, database.Pool, "document_block", "02000000#between")
	repaired := map[repairedPart]int{}
	counts.partRepaired = func(kind string, part int) {
		ledger := rowPartsLedger
		if slices.Contains(windowCoverageKinds, kind) {
			ledger = windowPartsLedger
		}
		repaired[repairedPart{ledger, kind, part}]++
	}
	records = &logtest.Recorder{}
	counts.Logger = slog.New(records)
	if err := counts.fill(ctx); err != nil {
		t.Fatalf("the next attempt: %v", err)
	}
	if want := windowParts - 101 + 256*len(rowPartKinds); len(repaired) != want {
		t.Errorf("the next attempt repaired %d parts, want the %d the first attempt left", len(repaired), want)
	}
	for part, times := range repaired {
		if times != 1 || part.kind == "document_block" && part.part <= 100 {
			t.Errorf("the next attempt repaired %+v %d times, want each part the first attempt left once and none it repaired", part, times)
		}
	}
	if summaries := passRecords(records, slog.LevelInfo, summaryMessage); len(summaries) != 1 || !attrsOf(summaries[0])["complete"].Bool() {
		t.Fatalf("the next attempt logged %d summaries, want one that is complete", len(summaries))
	}
	requireFilled("after the next attempt", true)
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after a fill's next attempt left out the parts the one before repaired")
}

func TestWindowPartPlansKeepTheirPrimaryKeyBounds(t *testing.T) {
	t.Parallel()
	database := openSmallCoverageCorpus(t)
	ctx := context.Background()
	for _, state := range scaleStates {
		if state.changeEmbedder {
			var dropped int64
			for _, kind := range coverageKinds {
				if err := (coverStep{&dropped, dropForeignVectors, []any{kind, state.identity}, coverageStatementRows}).run(ctx, Deps{Store: database}, kind); err != nil {
					t.Fatal(err)
				}
			}
			if dropped == 0 {
				t.Fatal("embedder-change plan state dropped no vectors")
			}
		}
		for _, prepare := range state.prepare {
			mustExec(t, database.Pool, prepare)
		}
		last := windowPartCounts["document_block"] - 1
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			for _, part := range []int{0, 1, last / 2, last - 1, last} {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				mustExec(t, tx, partSettings)
				plan := explaintest.ExplainBuffered(t, ctx, tx, explaintest.Statement{
					SQL: statementForWindowPart("document_block", part), Args: []any{"document_block", part},
				}, mode, "json")
				_ = tx.Rollback(ctx)
				found := false
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Relation != "embeddings" {
						continue
					}
					found = true
					cond := node.IndexCond
					if node.Type != "Index Scan" || node.Index != "embeddings_pkey" || !strings.Contains(cond, "kind =") ||
						(part != 0 && !strings.Contains(cond, "id >=")) || (part != last && !strings.Contains(cond, "id <")) {
						t.Fatalf("%s, %s, part %d: repair lost its primary-key range:\n%s", state.name, mode, part, plan)
					}
				}
				if !found {
					t.Fatalf("%s, %s, part %d: plan reads no embeddings", state.name, mode, part)
				}
			}
		}
	}
}

func TestCountsTransactionsBoundTheWholeWorkAndClientStalls(t *testing.T) {
	// Not parallel: these real-time bounds must not race other tests' load.
	database := storetest.Open(t)
	// Give this test's pool an explicit whole-transaction timer to cover a client that ignores
	// its context. The serving process does not set one; countsTransaction must not change it.
	database = &store.Store{Pool: storetest.Traced(t, database.Pool, nil, map[string]string{"transaction_timeout": "4s"})}
	ctx := context.Background()
	for _, stall := range []bool{false, true} {
		started := time.Now()
		var pid uint32
		err := countsTransaction(ctx, clock.Real(), started.Add(time.Minute), database, countsLocking{key: countsKey}, func(work context.Context, tx pgx.Tx) error {
			pid = tx.Conn().PgConn().PID()
			var statement, transaction string
			if err := tx.QueryRow(work, `select current_setting('statement_timeout'), current_setting('transaction_timeout')`).Scan(&statement, &transaction); err != nil {
				return err
			}
			statementBound, statementErr := time.ParseDuration(statement)
			if transaction != "4s" || statementErr != nil || statementBound <= 0 || statementBound >= countsWorkTimeout {
				return fmt.Errorf("counts timeouts: statement=%s, transaction=%s; want statement below 3.5s and startup transaction 4s", statement, transaction)
			}
			if stall {
				// Ignore the Go work context: only the server timer ends an idle client.
				testwait.Span(t, 4*time.Second+100*time.Millisecond,
					"the client stalls past the 4 s transaction_timeout, the stimulus the server's own timer ends; nothing reports a stall that goes on")
				_, err := tx.Exec(context.Background(), `select 1`)
				return err
			}
			for range 3 {
				if _, err := tx.Exec(work, `select pg_sleep(1.5)`); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			t.Fatalf("stall=%t: transaction succeeded past its whole-work budget", stall)
		}
		// The client's give-up closes its connection; the backend ends the transaction once it sees
		// that, which can come a moment after countsTransaction returns. The bound is the 5 s.
		testwait.Until(t, fmt.Sprintf("stall=%t: the backend to end the transaction", stall), func() (string, bool) {
			var stillOpen bool
			if err := database.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where pid = $1 and xact_start is not null)`, pid).Scan(&stillOpen); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(started); elapsed >= 5*time.Second {
				t.Fatalf("stall=%t: transaction still open=%t after %v", stall, stillOpen, elapsed)
			}
			return fmt.Sprintf("open=%t", stillOpen), !stillOpen
		})
	}
}
