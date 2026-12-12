package embedqueue

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainDocumentVersionRecountStatement is main's absolute recount of the document versions at
// f6e96953, the statement an old build runs under the counts lock during a roll, with $1 the
// kind alone. It must not be updated to follow the part ledger.
//
//go:embed testdata/main_document_version_recount_statement.sql
var mainDocumentVersionRecountStatement string

// rowPartsSeed is what seedRowParts wrote: an issue, a second issue whose delete cascades to the
// results and handoffs written on it, and a project document whose versions and results the tests
// write.
type rowPartsSeed struct {
	issue, cascaded, document string
}

// seedRowParts writes project's two issues and its document.
func seedRowParts(t *testing.T, database *store.Store, project string) rowPartsSeed {
	t.Helper()
	seed := rowPartsSeed{issue: project + "-1", cascaded: project + "-2"}
	seedIssue(t, database, project, seed.issue, "An issue whose results and handoffs are counted by parts")
	seedIssue(t, database, project, seed.cascaded, "An issue whose delete cascades to its results and handoffs")
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
		values ($1, 'parts', 'parts.md', 'doc', '{"kind":"user","id":"alice"}', $1 || '/parts')
		returning id::text`, project).Scan(&seed.document); err != nil {
		t.Fatalf("seed the project document: %v", err)
	}
	return seed
}

// partUUID is the nth uuid of row part part: its first byte is part.
func partUUID(part, n int) string {
	return fmt.Sprintf("%02x%06x-0000-4000-8000-000000000000", part, n)
}

// insertVersions writes one version of document for each id, numbered after its last, in one
// statement.
func insertVersions(t *testing.T, q querier, document string, ids ...string) {
	t.Helper()
	mustExec(t, q, `insert into artifact_versions (id, artifact_id, number, markdown, authors)
		select v.id::uuid, $1::uuid, coalesce((select max(number) from artifact_versions where artifact_id = $1::uuid), 0) + v.n,
		       'A version in a fixed part', '[]'
		from unnest($2::text[]) with ordinality as v (id, n)`, document, ids)
}

// insertResults writes one result on issue of a check of document for each id, in one statement.
func insertResults(t *testing.T, q querier, issue, document string, ids ...string) {
	t.Helper()
	mustExec(t, q, `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor)
		select id::uuid, $1, $1, $2::uuid, 'k1', 1, 'a-check-sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}'::jsonb
		from unnest($3::text[]) id`, issue, document, ids)
}

// insertHandoffs writes one implement handoff on issue for each id, versioned after its last, in
// one statement.
func insertHandoffs(t *testing.T, q querier, issue string, ids ...string) {
	t.Helper()
	mustExec(t, q, `insert into handoffs (id, issue_key, phase, version, body, author)
		select h.id::uuid, $1, 'implement', coalesce((select max(version) from handoffs where issue_key = $1 and phase = 'implement'), 0) + h.n,
		       '{}', '{"kind":"user","id":"alice"}'::jsonb
		from unnest($2::text[]) with ordinality as h (id, n)`, issue, ids)
}

// requireRowLedger compares each part's row ledger with an independent count of the rows of its
// kind's table whose id's first two hex digits are the part. A part whose ledger sums to 0 needs
// no row. It is used only with no untriggered write pending.
func requireRowLedger(t *testing.T, database *store.Store) {
	t.Helper()
	var differences int
	err := database.Pool.QueryRow(context.Background(), `
		with actual as (
			select 'document_version' as kind, ('x' || left(id::text, 2))::bit(8)::int as part, count(*) as items
			from artifact_versions group by 2
			union all
			select 'result', ('x' || left(id::text, 2))::bit(8)::int, count(*) from check_results group by 2
			union all
			select 'handoff', ('x' || left(id::text, 2))::bit(8)::int, count(*) from handoffs group by 2),
		ledger as (select kind, part::int, sum(items)::bigint as items from search_coverage_row_parts group by 1, 2)
		select count(*) from actual full join ledger using (kind, part)
		where coalesce(actual.items, 0) <> coalesce(ledger.items, 0)`).Scan(&differences)
	if err != nil || differences != 0 {
		t.Fatalf("row ledger differs from %d exact parts (%v), want none", differences, err)
	}
}

// countsBase is every base row of the coverage counts, rendered and sorted.
func countsBase(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind || ' ' || model || ' ' || matched || ' ' || dead || ' ' || items from search_coverage_counts order by 1`)
	if err != nil {
		t.Fatalf("read the base: %v", err)
	}
	base, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the base: %v", err)
	}
	return base
}

// TestRowPartBoundsHoldEachUUIDInTheOnePartTheTriggerNames holds the part statement's ranges
// (rowPartBounds) to the trigger's part (search_coverage_row_part): each part's first and last
// uuid, one between them and 2,000 others lie in exactly one range, the part the trigger names.
func TestRowPartBoundsHoldEachUUIDInTheOnePartTheTriggerNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	parts := make([]int, 256)
	firsts, lasts := make([]string, 256), make([]string, 256)
	var ids []string
	for part := range 256 {
		parts[part] = part
		firsts[part], lasts[part] = rowPartBounds(part)
		ids = append(ids, firsts[part], lasts[part], partUUID(part, 0x7f7f7f))
	}
	var wrong int
	if err := database.Pool.QueryRow(context.Background(), `
		with bounds as (select b.part, b.low::uuid as low, b.high::uuid as high
		                from unnest($1::int[], $2::text[], $3::text[]) as b (part, low, high)),
		ids as (select id::uuid as id from unnest($4::text[]) id
		        union all select md5(g::text)::uuid from generate_series(1, 2000) g)
		select count(*) from ids
		where (select count(*) from bounds where id between low and high) <> 1
		   or search_coverage_row_part(id) is distinct from (select part from bounds where id between low and high)`,
		parts, firsts, lasts, ids).Scan(&wrong); err != nil || wrong != 0 {
		t.Fatalf("%d ids lie in no part, in two, or in another than search_coverage_row_part names (%v)", wrong, err)
	}
}

// TestTheRowLedgerKeepsEveryVersionResultAndHandoffWrite holds the counting trigger of the three
// tables counted by parts to their ledger: after statements that write rows of several parts, a
// delete that cascades from an issue and a truncate, each part's ledger is its exact row count and
// each kind's ledger sums to its base and deltas, a component writes no ledger row, and a truncate
// leaves no ledger row, delta or base count of its kind.
func TestTheRowLedgerKeepsEveryVersionResultAndHandoffWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	q := database.Pool
	seed := seedRowParts(t, database, "RLED")
	check := func(stage string) {
		t.Helper()
		requireRowLedger(t, database)
		var differences int
		if err := q.QueryRow(ctx, `
			with ledger as (select kind, sum(items) as items from search_coverage_row_parts group by 1),
			kept as (select kind, sum(items) as items
			         from (select kind, items from search_coverage_counts union all select kind, items from search_coverage_deltas) k
			         where kind = any($1::text[]) group by 1)
			select count(*) from ledger full join kept using (kind)
			where coalesce(ledger.items, 0) <> coalesce(kept.items, 0)`, rowPartKinds).Scan(&differences); err != nil || differences != 0 {
			t.Fatalf("%s: the ledger and the base and deltas differ in %d kinds (%v)", stage, differences, err)
		}
	}
	insertVersions(t, q, seed.document, partUUID(0x00, 1), partUUID(0x00, 2), partUUID(0x7f, 1), "ffffffff-ffff-ffff-ffff-ffffffffffff")
	check("a statement's versions in three parts")
	mustExec(t, q, `delete from artifact_versions where id = any($1::text[]::uuid[])`, []string{partUUID(0x00, 1), partUUID(0x7f, 1)})
	check("a statement's deletes of versions in two parts")
	insertResults(t, q, seed.cascaded, seed.document, partUUID(0x10, 1), partUUID(0xf0, 1))
	insertResults(t, q, seed.issue, seed.document, partUUID(0x10, 2))
	insertHandoffs(t, q, seed.cascaded, partUUID(0x20, 1), partUUID(0xe0, 1))
	insertHandoffs(t, q, seed.issue, partUUID(0xff, 1))
	check("results and handoffs")
	mustExec(t, q, `delete from issues where key = $1`, seed.cascaded)
	check("an issue's delete, which cascades to its results and handoffs")
	seedComponentsArchitecture(t, q, "RLED", 908)
	insertComponent(t, q, "RLED", "a-component", 908)
	var foreign int
	if err := q.QueryRow(ctx, `select count(*) from search_coverage_row_parts where kind <> all($1::text[])`, rowPartKinds).Scan(&foreign); err != nil || foreign != 0 {
		t.Fatalf("the ledger holds %d rows of other kinds (%v), want none: a component's count stays absolute", foreign, err)
	}

	fillCounts(t, database)
	mustExec(t, q, `truncate handoffs`)
	var ledgerRows, deltaRows int
	var base int64
	if err := q.QueryRow(ctx, `select (select count(*) from search_coverage_row_parts where kind = 'handoff'),
		(select count(*) from search_coverage_deltas where kind = 'handoff'),
		(select coalesce(sum(items), 0) from search_coverage_counts where kind = 'handoff')`).Scan(&ledgerRows, &deltaRows, &base); err != nil {
		t.Fatal(err)
	}
	if ledgerRows != 0 || deltaRows != 0 || base != 0 {
		t.Fatalf("a truncate of handoffs left %d ledger rows, %d delta rows and a base of %d, want none", ledgerRows, deltaRows, base)
	}
	check("a truncate")
	requireMainsAnswer(t, database, "after a truncate of handoffs")
}

// TestARowPartPassStaysExactBesideVersionWritesBetweenItsParts holds a recount of the document
// versions by parts to the count of artifact_versions. The fill runs over versions its ledger
// holds nothing of, as the migration finds production; then, with versions written and deleted
// with their triggers off, the recount's 256 version parts run with writes between them: commits
// in parts already repaired and parts not yet repaired, a writer open across the repairs of 96
// parts whose delete falls in a part repaired while it is open, an old build's absolute recount
// and fold under the counts lock, and a writer open from part 0xf0 across the reconciliation.
// After the pass the base alone counts every version that writer leaves out, with no delta of the
// kind left, and once it commits each part's ledger and the report's three sides are exact, and
// stay exact through an old build's recount and fold.
func TestARowPartPassStaysExactBesideVersionWritesBetweenItsParts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := seedRowParts(t, database, "RPAS")
	var seeded []string
	for _, part := range []int{0x00, 0x01, 0x10, 0x40, 0x7f, 0x80, 0xc0, 0xfe, 0xff} {
		seeded = append(seeded, partUUID(part, 1), partUUID(part, 2))
	}
	insertVersions(t, database.Pool, seed.document, append(seeded, "00000000-0000-0000-0000-000000000000", "ffffffff-ffff-ffff-ffff-ffffffffffff")...)
	insertResults(t, database.Pool, seed.issue, seed.document, partUUID(0x33, 1), partUUID(0xcc, 1))
	insertHandoffs(t, database.Pool, seed.issue, partUUID(0x44, 1), partUUID(0xbb, 1))
	// The migration creates an empty ledger beside every row its tables already hold.
	mustExec(t, database.Pool, `delete from search_coverage_row_parts`)
	fillCounts(t, database)
	requireRowLedger(t, database)
	requireMainsAnswer(t, database, "after the fill over an empty ledger")
	// Only a pass follows writes made with their table's triggers off.
	withTableTriggersOff(t, database, "artifact_versions", func(q querier) {
		insertVersions(t, q, seed.document, partUUID(0x20, 1))
		mustExec(t, q, `delete from artifact_versions where id = $1::uuid`, partUUID(0xc0, 1))
	})

	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	var across, spanning pgx.Tx
	var ran []string
	counts := quietCounts(database)
	counts.partRepaired = func(kind string, part int) {
		if kind != "document_version" {
			return
		}
		switch part {
		case 0x30:
			// Writes committed between two part transactions, behind the pass and ahead of it.
			insertVersions(t, database.Pool, seed.document, partUUID(0x10, 3), partUUID(0xa0, 1))
			mustExec(t, database.Pool, `delete from artifact_versions where id = any($1::text[]::uuid[])`, []string{partUUID(0x01, 1), partUUID(0xfe, 1)})
			// A writer open across the repairs of the parts after 0x30 up to 0x90: it inserts a
			// version behind the pass and one ahead of it, and deletes one in part 0x80, which
			// the pass repairs while the delete is not yet visible.
			across = begin()
			insertVersions(t, across, seed.document, partUUID(0x20, 2), partUUID(0xd0, 1))
			mustExec(t, across, `delete from artifact_versions where id = $1::uuid`, partUUID(0x80, 1))
			ran = append(ran, "writes")
		case 0x40, 0xc0:
			// An old build's absolute recount and its fold, each under the counts lock.
			runOldCountsStatement(t, database, mainDocumentVersionRecountStatement, []string{"document_version"})
			runOldCountsStatement(t, database, mainFoldStatement)
			ran = append(ran, "old build")
		case 0x90:
			if err := across.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			ran = append(ran, "commit")
		case 0xf0:
			// A writer that commits only after the reconciliation.
			spanning = begin()
			insertVersions(t, spanning, seed.document, partUUID(0x05, 1))
			mustExec(t, spanning, `delete from artifact_versions where id = $1::uuid`, partUUID(0xff, 1))
			ran = append(ran, "open")
		}
	}
	if err := counts.recount(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"writes", "old build", "commit", "old build", "open"}; !slices.Equal(ran, want) {
		t.Fatalf("the steps between parts ran %v, want %v", ran, want)
	}
	// The reconciliation left the base itself exact, for every version the open writer leaves out,
	// and no delta of the kind behind.
	var base, deltas, versions int64
	if err := database.Pool.QueryRow(ctx, `select
		(select coalesce(sum(items), 0) from search_coverage_counts where kind = 'document_version'),
		(select count(*) from search_coverage_deltas where kind = 'document_version'),
		(select count(*) from artifact_versions)`).Scan(&base, &deltas, &versions); err != nil {
		t.Fatal(err)
	}
	if base != versions || deltas != 0 {
		t.Fatalf("after the pass the base counts %d versions with %d deltas left, want %d and none", base, deltas, versions)
	}
	if err := spanning.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireRowLedger(t, database)
	requireMainsAnswer(t, database, "after a pass beside version writes between its parts and across its reconciliation")
	runOldCountsStatement(t, database, mainDocumentVersionRecountStatement, []string{"document_version"})
	runOldCountsStatement(t, database, mainFoldStatement)
	requireMainsAnswer(t, database, "after an old build's recount and fold that follow the pass")
}

// TestAnIncompleteRowPassLeavesTheBaseAsItWasAndTheFillUnmarked holds a pass that ends before
// its reconciliation to changing no base: a fill cancelled between two version parts and a fill
// one handoff part of which fails both its attempts leave no base row of the kinds counted by
// parts and the counts not filled (ErrCoverageNotFilled), and a recount cancelled after it has
// repaired the parts of versions written with their triggers off leaves every base row as it
// was. A complete pass after each answers what main's statements answer.
func TestAnIncompleteRowPassLeavesTheBaseAsItWasAndTheFillUnmarked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := seedRowParts(t, database, "RPCN")
	var versions, results, handoffs []string
	for part := 0; part < 256; part += 0x11 {
		versions = append(versions, partUUID(part, 1))
		results = append(results, partUUID(part, 2))
		handoffs = append(handoffs, partUUID(part, 3))
	}
	insertVersions(t, database.Pool, seed.document, versions...)
	insertResults(t, database.Pool, seed.issue, seed.document, results...)
	insertHandoffs(t, database.Pool, seed.issue, handoffs...)
	mustExec(t, database.Pool, `delete from search_coverage_row_parts`)
	counts := quietCounts(database)
	requireUnfilled := func(stage string) {
		t.Helper()
		var filled bool
		var baseRows int
		if err := database.Pool.QueryRow(ctx, `select exists(select 1 from search_coverage_filled),
			(select count(*) from search_coverage_counts where kind = any($1::text[]))`, rowPartKinds).Scan(&filled, &baseRows); err != nil {
			t.Fatal(err)
		}
		if filled || baseRows != 0 {
			t.Fatalf("%s left filled=%t and %d base rows of the kinds counted by parts, want neither", stage, filled, baseRows)
		}
		if _, err := Coverage(ctx, database, ""); !errors.Is(err, ErrCoverageNotFilled) {
			t.Fatalf("%s: Coverage answers %v, want ErrCoverageNotFilled", stage, err)
		}
	}

	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	counts.partRepaired = func(kind string, part int) {
		if kind == "document_version" && part == 100 {
			cancel()
		}
	}
	if err := counts.fill(cancelled); err == nil {
		t.Fatal("a fill cancelled between two part transactions succeeded")
	}
	requireUnfilled("a fill cancelled at part 100 of the versions")
	var behind, ahead int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where part <= 100), count(*) filter (where part > 100)
		from search_coverage_row_parts where kind = 'document_version'`).Scan(&behind, &ahead); err != nil {
		t.Fatal(err)
	}
	if behind == 0 || ahead != 0 {
		t.Fatalf("the cancelled fill repaired %d ledger rows up to part 100 and %d after it, want some and none", behind, ahead)
	}

	// A part that cannot be repaired fails both its attempts.
	mustExec(t, database.Pool, `alter table search_coverage_row_parts add constraint refuse_repair
		check (kind <> 'handoff' or part <> 255) not valid`)
	counts.partRepaired = nil
	if err := counts.fill(ctx); err == nil {
		t.Fatal("a fill succeeded despite a part that cannot be repaired")
	}
	requireUnfilled("a fill one part of which failed twice")
	mustExec(t, database.Pool, `alter table search_coverage_row_parts drop constraint refuse_repair`)
	if err := counts.fill(ctx); err != nil {
		t.Fatal(err)
	}
	requireMainsAnswer(t, database, "after a complete fill following the incomplete ones")

	// Versions written with their triggers off are in parts a cancelled recount repairs, and still
	// the base stays as it was: only a complete pass reconciles.
	withTableTriggersOff(t, database, "artifact_versions", func(q querier) {
		insertVersions(t, q, seed.document, partUUID(0x05, 1), partUUID(0x06, 1))
	})
	before := countsBase(t, database)
	cancelled, cancel = context.WithCancel(ctx)
	defer cancel()
	counts.partRepaired = func(kind string, part int) {
		if kind == "document_version" && part == 200 {
			cancel()
		}
	}
	if err := counts.recount(cancelled); err == nil {
		t.Fatal("a recount cancelled between two part transactions succeeded")
	}
	if after := countsBase(t, database); !slices.Equal(after, before) {
		t.Fatalf("a cancelled recount changed the base:\nbefore %v\nafter  %v", before, after)
	}
	counts.partRepaired = nil
	if err := counts.recount(ctx); err != nil {
		t.Fatal(err)
	}
	requireMainsAnswer(t, database, "after a complete recount following the cancelled one")
}

// TestEachRowPartStatementReadsItsPartAloneThroughThePrimaryKey holds each part statement's
// plan, custom and generic, at the first, second, middle and last two parts, to one index range
// scan of its table's primary key that examines exactly the part's rows, where other parts hold
// more, and to no sequential scan of the ledger. As its control, main's absolute recount of the
// versions, under the same settings, fails the same check of part 0's rows.
func TestEachRowPartStatementReadsItsPartAloneThroughThePrimaryKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := seedRowParts(t, database, "RPLN")
	probed := []int{0, 1, 127, 254, 255}
	// Each probed part holds rows of its own, and parts between them hold more, so a read of a
	// whole table, or of a part beside it, reads more rows than the part holds.
	want := map[int]float64{}
	var ids []string
	for _, part := range append(slices.Clone(probed), 2, 50, 128, 200, 253) {
		rows := 3 + part%4
		if !slices.Contains(probed, part) {
			rows = 20
		}
		want[part] = float64(rows)
		for n := range rows {
			ids = append(ids, partUUID(part, n))
		}
	}
	insertVersions(t, database.Pool, seed.document, ids...)
	insertResults(t, database.Pool, seed.issue, seed.document, ids...)
	insertHandoffs(t, database.Pool, seed.issue, ids...)
	explain := func(statement explaintest.Statement, mode string) json.RawMessage {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		mustExec(t, tx, partSettings)
		return explaintest.ExplainBuffered(t, ctx, tx, statement, mode, "json")
	}
	// requirePartRead fails tb unless plan reads table once, through primaryKey, examining rows.
	requirePartRead := func(tb testing.TB, plan json.RawMessage, subject, table, primaryKey string, rows float64) {
		tb.Helper()
		var reads []explaintest.ScanRead
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation == table {
				reads = append(reads, read)
			}
		}
		if len(reads) != 1 || reads[0].Node.Index != primaryKey || reads[0].Node.Loops != 1 ||
			(reads[0].Node.Type != "Index Only Scan" && reads[0].Node.Type != "Index Scan") || reads[0].RowsRead != rows {
			tb.Errorf("%s: want one read of %s through %s examining the part's %.0f rows, got %v:\n%s",
				subject, table, primaryKey, rows, reads, explaintest.Outline(t, plan))
		}
	}
	for i, kind := range rowPartKinds {
		table := notIndexedKinds[notIndexedPositions[kind]].table
		var primaryKey string
		if err := database.Pool.QueryRow(ctx, `select indexrelid::regclass::text from pg_index where indrelid = $1::regclass and indisprimary`,
			table).Scan(&primaryKey); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			for _, part := range probed {
				first, last := rowPartBounds(part)
				subject := fmt.Sprintf("%s, %s, part %d", kind, mode, part)
				plan := explain(explaintest.Statement{SQL: rowPartStatements[i], Args: []any{kind, part, first, last}}, mode)
				requirePartRead(t, plan, subject, table, primaryKey, want[part])
				if explaintest.SeqScansRelation(t, plan, "search_coverage_row_parts") {
					t.Errorf("%s: the part's ledger is read whole:\n%s", subject, explaintest.Outline(t, plan))
				}
			}
		}
		if kind == "document_version" {
			plan := explain(explaintest.Statement{SQL: mainDocumentVersionRecountStatement, Args: []any{[]string{kind}}}, "force_custom_plan")
			explaintest.RequireControlFails(t, "main's absolute recount of the versions", "the control",
				"a read of one part from a read of the whole table", plan, func(tb testing.TB) {
					requirePartRead(tb, plan, "main's absolute recount", table, primaryKey, want[0])
				})
		}
	}
}
