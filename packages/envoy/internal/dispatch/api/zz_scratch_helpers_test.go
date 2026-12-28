package api

// SCRATCH (INFRA-9347 NearestItemsFail): proofs that v3's two helper cuts build, for every caller,
// what main's helpers build. Never delivered: it lives only on a scratch branch.
//
// Each proof clones the state a caller has just before the helper (a template), and runs on its own
// clone each of: main's helper, main's helper again (what two runs of the same code differ in by
// themselves), the head's helper, and a planted helper. It compares, table by table, a digest of
// every row of every table (count and md5 of the sorted md5s of each row's text, every column), and
// every index definition. It fails when the head's helper differs from main's in a table or an
// index where main's two runs agree, or when the planted helper differs from main's in none.

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The functions below are main's (15d364c4d77f15aa276b3d6786e445871b44853c) verbatim, renamed; main's finish takes its lookup as an argument.
var scratchMainMigrationBodies = sync.OnceValues(func() ([][]byte, error) {
	files, err := filepath.Glob(filepath.Join("..", "store", "migrations", "*.up.sql"))
	if err != nil {
		return nil, fmt.Errorf("list the migrations: %w", err)
	}
	slices.Sort(files)
	comment := regexp.MustCompile(`--[^\n]*`)
	bodies := make([][]byte, 0, len(files))
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		if pgmigrate.IsBaselineText(string(body)) {
			continue
		}
		bodies = append(bodies, comment.ReplaceAll(body, nil))
	}
	return bodies, nil
})

func scratchMainMigrationIndex(t *testing.T, name string) string {
	t.Helper()
	bodies, err := scratchMainMigrationBodies()
	if err != nil {
		t.Fatal(err)
	}
	creates := regexp.MustCompile(`(?is)create index (?:concurrently )?(?:if not exists )?` + regexp.QuoteMeta(name) + `\s.*?;`)
	statement := ""
	for _, body := range bodies {
		if found := creates.Find(body); found != nil {
			statement = string(found)
		}
	}
	if statement == "" {
		t.Fatalf("no migration under ../store/migrations creates the index %s", name)
	}
	return statement
}

func scratchMainSyntheticFinish(t *testing.T, database *store.Store, memory string, workers int, lookup func(*testing.T, string) string) []string {
	t.Helper()
	ctx := t.Context()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the builds of the vector indexes: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select set_config('maintenance_work_mem', $1, false), set_config('max_parallel_maintenance_workers', $2, false)`,
		memory, strconv.Itoa(workers)); err != nil {
		t.Fatalf("set the memory and the workers of the builds of the vector indexes: %v", err)
	}
	before := storetest.StatementTimeoutIn(t, conn, "before the synthetic vector index builds")
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(cleanup, `select set_config('statement_timeout', $1, false)`,
			strconv.FormatInt(before.Milliseconds(), 10)); err != nil {
			t.Errorf("restore statement_timeout after the synthetic vector index builds: %v", err)
			_ = conn.Conn().Close(cleanup)
		}
	}()
	if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
		t.Fatalf("turn off statement_timeout for the synthetic vector index builds: %v", err)
	}
	var steps []string
	for _, index := range asOfSyntheticVectorIndexes {
		var present bool
		if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, index).Scan(&present); err != nil {
			t.Fatalf("read whether %s exists: %v", index, err)
		}
		if present {
			continue
		}
		statement := lookup(t, index)
		started := time.Now()
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("build %s: %v", index, err)
		}
		steps = append(steps, fmt.Sprintf("%s build %v (maintenance_work_mem %s, %d parallel maintenance workers)",
			index, time.Since(started).Round(time.Millisecond), memory, workers))
	}
	if _, err := conn.Exec(ctx, `reset maintenance_work_mem; reset max_parallel_maintenance_workers`); err != nil {
		t.Fatalf("reset the settings of the builds of the vector indexes: %v", err)
	}
	started := time.Now()
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.embeddings`); err != nil {
		t.Fatalf("vacuum embeddings: %v", err)
	}
	return append(steps, fmt.Sprintf("vacuum of embeddings %v", time.Since(started).Round(time.Millisecond)))
}

func scratchMainLoadCutReadsWindows(t *testing.T, database *store.Store, corpus *asOfSyntheticCorpus, identity string, compact bool) {
	t.Helper()
	ctx := t.Context()
	kinds := corpus.windowKinds()
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, cutReadsWindowStream))
	components := make([]float64, embed.Dimension-1)
	vector := make([]byte, 4+4*embed.Dimension)
	binary.BigEndian.PutUint16(vector, embed.Dimension)
	kind, index := 0, 0
	rows := pgx.CopyFromFunc(func() ([]any, error) {
		for kind < len(kinds) && index == kinds[kind].count {
			kind, index = kind+1, 0
		}
		if kind == len(kinds) {
			return nil, nil
		}
		of := kinds[kind]
		window := of.window(index%of.owners, index/of.owners+1, random)
		index++
		similarity := 0.3 + 0.65*random.Float64()
		asOfSyntheticUnit(random, components)
		binary.BigEndian.PutUint32(vector[4:], math.Float32bits(float32(similarity)))
		rest := math.Sqrt(1 - similarity*similarity)
		for component, value := range components {
			binary.BigEndian.PutUint32(vector[8+4*component:], math.Float32bits(float32(rest*value)))
		}
		return corpus.windowRow(random, of.kind, window, identity, vector), nil
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the load of the windows: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var before int
	if err := tx.QueryRow(ctx, `select count(*) from public.embeddings`).Scan(&before); err != nil {
		t.Fatalf("count the rows of embeddings before the load of the windows: %v", err)
	}
	if before != 0 {
		t.Fatalf("embeddings holds %d rows before the load of the windows, want none, so that truncating it drops nothing", before)
	}
	if !compact {
		if _, err := tx.Exec(ctx, `truncate public.embeddings`); err != nil {
			t.Fatalf("truncate embeddings before the load of the windows: %v", err)
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows); err != nil {
		t.Fatalf("load the windows: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the load of the windows: %v", err)
	}
	if !compact {
		if _, err := database.Pool.Exec(ctx, `vacuum full public.embeddings`); err != nil {
			t.Fatalf("rewrite embeddings after the load of the windows: %v", err)
		}
	}
}

// scratchPlantedMigrationIndex is main's lookup with a planted difference in what it gives for the
// issues' index: a WITH clause the migration does not hold.
func scratchPlantedMigrationIndex(t *testing.T, name string) string {
	statement := scratchMainMigrationIndex(t, name)
	if name != "embeddings_cosine_issue" {
		return statement
	}
	if strings.Count(statement, "vector_cosine_ops)") != 1 {
		t.Fatalf("SCRATCH PROOF: no place to plant in %q", statement)
	}
	return strings.Replace(statement, "vector_cosine_ops)", "vector_cosine_ops) with (m = 8)", 1)
}

// scratchPlantedLoadCutReadsWindows is the head's loader, then a planted difference in one row.
func scratchPlantedLoadCutReadsWindows(t *testing.T, database *store.Store, corpus *asOfSyntheticCorpus, identity string, compact bool) {
	loadCutReadsWindows(t, database, corpus, identity, compact)
	tag, err := database.Pool.Exec(t.Context(), `update public.embeddings set text_snapshot = text_snapshot || ' (planted)'
		where ctid = (select min(ctid) from public.embeddings)`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("SCRATCH PROOF: plant a row: %v (%d rows)", err, tag.RowsAffected())
	}
}

// scratchProofState is what one build holds: a digest of every row of every table (count and md5
// of the sorted md5s of each row's text, every column), every index definition, and, for each table
// main's two runs disagree on, a digest of every row over the columns they agree on (steady).
type scratchProofState struct {
	tables  map[string]string
	indexes map[string]string
	steady  map[string]string
}

// scratchProofNormalized gives, for a column whose values hold what differs from one run to the
// next, an expression of what is left without it. search_coverage_issue_inputs writes the
// embeddings row's xmin, a transaction id, as the third field of inputs.
var scratchProofNormalized = map[string]string{
	"public.search_coverage_issues.inputs": `regexp_replace(inputs, '^([^:]*:[^:]*):[0-9-]+:', '\1:xid:')`,
}

func scratchProofTables(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select format('%I.%I', n.nspname, c.relname) from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and n.nspname not in ('pg_catalog', 'information_schema', 'pg_toast') order by 1`)
	if err != nil {
		t.Fatalf("SCRATCH PROOF: list the tables: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func scratchProofRead(t *testing.T, database *store.Store) scratchProofState {
	t.Helper()
	ctx := t.Context()
	state := scratchProofState{tables: map[string]string{}, indexes: map[string]string{}, steady: map[string]string{}}
	for _, name := range scratchProofTables(t, database) {
		var count int64
		var digest string
		if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(md5(string_agg(md5(r::text), '' order by md5(r::text))), '') from `+name+` r`).Scan(&count, &digest); err != nil {
			t.Fatalf("SCRATCH PROOF: digest %s: %v", name, err)
		}
		state.tables[name] = fmt.Sprintf("%d rows, %s", count, digest)
	}
	indexes, err := database.Pool.Query(ctx, `select format('%I.%I', schemaname, indexname), indexdef from pg_indexes
		where schemaname not in ('pg_catalog', 'information_schema', 'pg_toast')`)
	if err != nil {
		t.Fatal(err)
	}
	defer indexes.Close()
	for indexes.Next() {
		var name, definition string
		if err := indexes.Scan(&name, &definition); err != nil {
			t.Fatal(err)
		}
		state.indexes[name] = definition
	}
	if err := indexes.Err(); err != nil {
		t.Fatal(err)
	}
	return state
}

// scratchProofColumns gives the expression of each column of table (by name), and, for each column
// scratchProofNormalized names, its normalized expression under the name column+" normalized".
func scratchProofColumns(t *testing.T, database *store.Store, table string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select a.attname from pg_attribute a
		where a.attrelid = $1::regclass and a.attnum > 0 and not a.attisdropped order by a.attnum`, table)
	if err != nil {
		t.Fatalf("SCRATCH PROOF: list the columns of %s: %v", table, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	columns := make(map[string]string, len(names))
	for _, name := range names {
		columns[name] = pgx.Identifier{name}.Sanitize()
		if normalized, found := scratchProofNormalized[table+"."+name]; found {
			columns[name+" normalized"] = normalized
		}
	}
	return columns
}

// scratchProofColumnDigests digests each column of table on its own: md5 of its sorted values.
func scratchProofColumnDigests(t *testing.T, database *store.Store, table string, columns map[string]string) map[string]string {
	t.Helper()
	digests := make(map[string]string, len(columns))
	for name, expression := range columns {
		var digest string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(md5(string_agg(coalesce(v, '<null>'), ',' order by v)), '')
			from (select md5((`+expression+`)::text) as v from `+table+`) s`).Scan(&digest); err != nil {
			t.Fatalf("SCRATCH PROOF: digest %s.%s: %v", table, name, err)
		}
		digests[name] = digest
	}
	return digests
}

// scratchProofSteady digests every row of table over the expressions of steady, in their order.
func scratchProofSteady(t *testing.T, database *store.Store, table string, columns map[string]string, steady []string) string {
	t.Helper()
	expressions := make([]string, 0, len(steady))
	for _, name := range steady {
		expressions = append(expressions, "("+columns[name]+")")
	}
	var count int64
	var digest string
	row := "row(" + strings.Join(expressions, ", ") + ")::text"
	if len(steady) == 0 {
		row = "''"
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*), coalesce(md5(string_agg(md5(r), '' order by md5(r))), '')
		from (select `+row+` as r from `+table+`) s`).Scan(&count, &digest); err != nil {
		t.Fatalf("SCRATCH PROOF: steady digest of %s: %v", table, err)
	}
	return fmt.Sprintf("%d rows, %s over %v", count, digest, steady)
}

// scratchProofDiff names each table and index whose digest or definition differs, a table main's
// two runs disagree on by its steady digest.
func scratchProofDiff(a, b scratchProofState) map[string]string {
	out := map[string]string{}
	for _, pair := range []struct {
		kind string
		a, b map[string]string
	}{{"table", a.tables, b.tables}, {"index", a.indexes, b.indexes}, {"steady table", a.steady, b.steady}} {
		for name, x := range pair.a {
			if y, found := pair.b[name]; !found {
				out[pair.kind+" "+name] = fmt.Sprintf("%q against absent", x)
			} else if x != y {
				out[pair.kind+" "+name] = fmt.Sprintf("%q against %q", x, y)
			}
		}
		for name, y := range pair.b {
			if _, found := pair.a[name]; !found {
				out[pair.kind+" "+name] = fmt.Sprintf("absent against %q", y)
			}
		}
	}
	return out
}

func scratchProofNames(diff map[string]string) []string {
	names := make([]string, 0, len(diff))
	for name := range diff {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// scratchProve builds main's helper twice, on two copies of pre at once, and finds the tables the
// two disagree on and, in each, the columns they disagree on; it then digests each such table over
// the columns the two agree on. It builds the head's helper and the planted one, each on its own
// copy, and compares each with main's: every table main's two runs agree on by its whole rows, every
// other by its steady columns, every index by its definition.
func scratchProve(t *testing.T, label string, pre storetest.Filled, helper func(which string) func(t *testing.T, database *store.Store)) {
	t.Helper()
	states := map[string]scratchProofState{}
	steadyColumns := map[string][]string{}
	var unresolved []string
	build := func(t *testing.T, which string) (*store.Store, scratchProofState) {
		database := storetest.OpenFilled(t, pre)
		started := time.Now()
		helper(which)(t, database)
		built := time.Since(started)
		state := scratchProofRead(t, database)
		t.Logf("SCRATCH PROOF %s: %s built in %v; %d tables, %d indexes read", label, which, built.Round(time.Millisecond),
			len(state.tables), len(state.indexes))
		return database, state
	}
	t.Run("main_twice", func(t *testing.T) {
		mainDB, mainState := build(t, "main")
		againDB, againState := build(t, "main again")
		for _, name := range scratchProofNames(scratchProofDiff(mainState, againState)) {
			table, isTable := strings.CutPrefix(name, "table ")
			if !isTable {
				unresolved = append(unresolved, name)
				continue
			}
			columns := scratchProofColumns(t, mainDB, table)
			a, b := scratchProofColumnDigests(t, mainDB, table, columns), scratchProofColumnDigests(t, againDB, table, columns)
			var steady, varying []string
			for column := range columns {
				if a[column] == b[column] {
					steady = append(steady, column)
				} else {
					varying = append(varying, column)
				}
			}
			sort.Strings(steady)
			sort.Strings(varying)
			x, y := scratchProofSteady(t, mainDB, table, columns, steady), scratchProofSteady(t, againDB, table, columns, steady)
			if x != y {
				t.Logf("SCRATCH PROOF %s: main's two runs disagree on %s even over the columns each holds alike (%v): %s against %s", label, table, steady, x, y)
				unresolved = append(unresolved, name)
				continue
			}
			t.Logf("SCRATCH PROOF %s: main's two runs disagree on %s only in the columns %v; it is compared over the other %d", label, table, varying, len(steady))
			steadyColumns[table] = steady
			mainState.steady[table], againState.steady[table] = x, y
		}
		states["main"], states["main again"] = mainState, againState
	})
	if len(states) != 2 {
		t.Fatalf("SCRATCH PROOF %s: UNKNOWN, main's builds did not finish", label)
	}
	for _, which := range []string{"head", "planted"} {
		t.Run(which, func(t *testing.T) {
			database, state := build(t, which)
			for table, steady := range steadyColumns {
				state.steady[table] = scratchProofSteady(t, database, table, scratchProofColumns(t, database, table), steady)
			}
			states[which] = state
		})
	}
	if len(states) != 4 {
		t.Fatalf("SCRATCH PROOF %s: UNKNOWN, %d of 4 builds read", label, len(states))
	}
	noise := map[string]bool{}
	for _, name := range unresolved {
		noise[name] = true
	}
	for table := range steadyColumns {
		noise["table "+table] = true // compared by its steady digest instead
	}
	t.Logf("SCRATCH PROOF %s: %d tables and %d indexes read; main against main again differs, over the columns each holds alike, in %v",
		label, len(states["main"].tables), len(states["main"].indexes), unresolved)
	var headBeyond, plantedBeyond []string
	for _, which := range []string{"head", "planted"} {
		diff := scratchProofDiff(states["main"], states[which])
		var beyond []string
		for _, name := range scratchProofNames(diff) {
			if !noise[name] {
				beyond = append(beyond, name)
			}
		}
		t.Logf("SCRATCH PROOF %s: %s against main differs in %v; of those, outside what main's two runs disagree on: %v", label, which, scratchProofNames(diff), beyond)
		if which == "head" {
			for _, name := range beyond {
				headBeyond = append(headBeyond, name+": "+diff[name])
			}
		} else {
			plantedBeyond = beyond
		}
	}
	if len(headBeyond) > 0 {
		t.Errorf("SCRATCH PROOF %s: RESULT the head's helper builds what main's does not: %v", label, headBeyond)
	} else {
		t.Logf("SCRATCH PROOF %s: RESULT the head's helper builds what main's builds in every table, column and index where main's two runs agree", label)
	}
	if len(plantedBeyond) == 0 {
		t.Errorf("SCRATCH PROOF %s: RESULT the comparison did not catch the planted difference", label)
	} else {
		t.Logf("SCRATCH PROOF %s: RESULT the comparison caught the planted difference in %v", label, plantedBeyond)
	}
}

// --- The loader's callers: buildCutReadsCorpus under each corpus and compactness its callers ask for.

func scratchScenarioCounts() asOfSyntheticCounts {
	whole := cutScenarioCounts()
	counts := whole.scaled(0.25)
	counts.projects, counts.messageWindows, counts.askWindows = whole.projects, whole.messageWindows, whole.askWindows
	return counts
}

func scratchCrossingCounts() asOfSyntheticCounts {
	counts := cutScenarioCounts().scaled(0.15)
	counts.projects = cutReadsCounts.projects
	return counts
}

// scratchBeforeLoad is buildCutReadsCorpus up to its call of loadCutReadsWindows.
func scratchBeforeLoad(t *testing.T, label string, counts asOfSyntheticCounts, compact bool) storetest.Filled {
	return storetest.Filled{Key: "scratch proof: buildCutReadsCorpus before loadCutReadsWindows, " + label,
		Fill: func(_ context.Context, database *store.Store) error {
			database.TextVersionsReachMargin = asOfReachMargin
			corpus := newAsOfSyntheticCorpus(t, counts.scaled(1))
			corpus.copyEvents(t, database)
			if derived, _ := deriveAsOfCorpus(t, database); !derived {
				t.Fatalf("derived no present table from corpus.events")
			}
			if !compact {
				dropAsOfSyntheticVectorIndexes(t, database)
			}
			setEmbeddingsTriggers(t, t.Context(), database, "disable", cutReadsMirrorTriggers...)
			return nil
		}}
}

func TestZZScratchProofLoaderBuildsWhatMainsBuilds(t *testing.T) {
	t.Parallel()
	identity := (&fakeEmbedder{}).Identity()
	for _, caller := range []struct {
		name, label string
		counts      asOfSyntheticCounts
		compact     bool
	}{
		{"cutReadsCounts", "cutReadsCounts (newCutReadsCorpus)", cutReadsCounts, false},
		{"cutReadsSharedIssuesCounts", "cutReadsSharedIssuesCounts (newUnsharedCutReadsCorpus)", cutReadsSharedIssuesCounts, false},
		{"scenario", "a quarter of cutScenarioCounts (cutScenarioFilled)", scratchScenarioCounts(), false},
		{"crossing", "0.15 of cutScenarioCounts, compact (holdCrossingCut)", scratchCrossingCounts(), true},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			scratchProve(t, "loader "+caller.label, scratchBeforeLoad(t, caller.label, caller.counts, caller.compact),
				func(which string) func(t *testing.T, database *store.Store) {
					return func(t *testing.T, database *store.Store) {
						corpus := newAsOfSyntheticCorpus(t, caller.counts.scaled(1))
						switch which {
						case "head":
							loadCutReadsWindows(t, database, corpus, identity, caller.compact)
						case "planted":
							scratchPlantedLoadCutReadsWindows(t, database, corpus, identity, caller.compact)
						default:
							scratchMainLoadCutReadsWindows(t, database, corpus, identity, caller.compact)
						}
					}
				})
		})
	}
}

// --- The finish's callers: buildCutReadsCorpus, cutScenarioFilled and buildAsOfSyntheticCorpus.

func scratchScenarioBeforeFinish(t *testing.T) storetest.Filled {
	corpus := cutReadsCorpusFilled(t, scratchScenarioCounts(), cutReadsCorpusOptions{ties: true, unindexed: true})
	return storetest.Filled{Key: corpus.Key + ", scratch proof: cutScenarioFilled before asOfSyntheticFinish",
		Fill: func(ctx context.Context, database *store.Store) error {
			if err := corpus.Fill(ctx, database); err != nil {
				return err
			}
			fillCutScenario(t, database, false, 0)
			return nil
		}}
}

// scratchSyntheticBeforeFinish is TestASearchAtACutReadsEachArmOnceAtSmallScale's
// buildAsOfSyntheticCorpus up to its call of asOfSyntheticFinish.
func scratchSyntheticBeforeFinish(t *testing.T) storetest.Filled {
	return storetest.Filled{Key: "scratch proof: buildAsOfSyntheticCorpus of asOfProductionCounts.scaled(0.01) before asOfSyntheticFinish",
		Fill: func(ctx context.Context, database *store.Store) error {
			database.TextVersionsReachMargin = asOfReachMargin
			corpus := newAsOfSyntheticCorpus(t, asOfProductionCounts.scaled(0.01))
			corpus.copyEvents(t, database)
			if derived, _ := deriveAsOfCorpus(t, database); !derived {
				t.Fatalf("derived no present table from corpus.events")
			}
			if _, err := database.Pool.Exec(ctx, `
				update public.events e
				   set published_destinations = array[$1 || (a.author->>'id')]
				  from public.asks a
				 where e.type = 'ask.answered' and e.payload->>'id' = a.id::text and a.author->>'kind' = 'session'`,
				contracts.LegacyAgentSubject("")); err != nil {
				t.Fatalf("record the destinations of the answers: %v", err)
			}
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.events`); err != nil {
				t.Fatalf("vacuum the events: %v", err)
			}
			fillTextVersionsPast(t, database, asof.CutAt(time.UnixMicro(corpus.newest)))
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.search_text_versions`); err != nil {
				t.Fatalf("vacuum the keyword table: %v", err)
			}
			dropAsOfSyntheticVectorIndexes(t, database)
			withMeaningVectorsFilledAfter(t, ctx, database, func() { corpus.loadEmbeddings(t, database) })
			return nil
		}}
}

func TestZZScratchProofFinishBuildsWhatMainsBuilds(t *testing.T) {
	t.Parallel()
	// The copy of main's lookup must give, for every index, what the head's gives: else the proof
	// below compares the head against a copy that is not main's.
	for _, index := range asOfSyntheticVectorIndexes {
		head, main := asOfMigrationIndex(t, index), scratchMainMigrationIndex(t, index)
		if head != main {
			t.Errorf("SCRATCH PROOF finish lookup %s: RESULT the head's statement %q, main's %q", index, head, main)
		} else {
			t.Logf("SCRATCH PROOF finish lookup %s: RESULT the head's statement is main's: %q", index, head)
		}
		if planted := scratchPlantedMigrationIndex(t, index); index == "embeddings_cosine_issue" && planted == main {
			t.Errorf("SCRATCH PROOF finish lookup %s: RESULT the plant changed nothing", index)
		}
	}
	for _, caller := range []struct {
		name, label string
		pre         func(t *testing.T) storetest.Filled
	}{
		{"cutReadsCounts", "buildCutReadsCorpus of cutReadsCounts", func(t *testing.T) storetest.Filled {
			return cutReadsCorpusFilled(t, cutReadsCounts, cutReadsCorpusOptions{unindexed: true})
		}},
		{"cutReadsSharedIssuesCounts", "buildCutReadsCorpus of cutReadsSharedIssuesCounts", func(t *testing.T) storetest.Filled {
			return cutReadsCorpusFilled(t, cutReadsSharedIssuesCounts, cutReadsCorpusOptions{unindexed: true})
		}},
		{"scenario", "cutScenarioFilled", scratchScenarioBeforeFinish},
		{"synthetic", "buildAsOfSyntheticCorpus of asOfProductionCounts.scaled(0.01)", scratchSyntheticBeforeFinish},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			scratchProve(t, "finish "+caller.label, caller.pre(t), func(which string) func(t *testing.T, database *store.Store) {
				return func(t *testing.T, database *store.Store) {
					switch which {
					case "head":
						asOfSyntheticFinish(t, database, "128MB", 0)
					case "planted":
						scratchMainSyntheticFinish(t, database, "128MB", 0, scratchPlantedMigrationIndex)
					default:
						scratchMainSyntheticFinish(t, database, "128MB", 0, scratchMainMigrationIndex)
					}
				}
			})
		})
	}
}

var _ = []any{binary.BigEndian, math.Pi, rand.New, os.ReadFile, filepath.Glob, regexp.MustCompile, slices.Sort[[]string], sync.OnceValues[int, error], embed.Dimension, pgmigrate.IsBaselineText}
