package store

import (
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

type applyOrderPair struct {
	added, base pgmigrate.Migration
}

func applyOrderPairs(base, head []pgmigrate.Migration) (pairs []applyOrderPair, added []pgmigrate.Migration, err error) {
	inBase := make(map[int]bool, len(base))
	for _, migration := range base {
		inBase[migration.Version] = true
	}
	inHead := make(map[int]bool, len(head))
	for _, migration := range head {
		inHead[migration.Version] = true
	}
	var lacked []string
	for _, migration := range base {
		if !inHead[migration.Version] {
			lacked = append(lacked, migration.Name)
		}
	}
	if len(lacked) > 0 {
		return nil, nil, fmt.Errorf("the head lacks %s, which the base holds: a run's tree holds every migration of the base it lands onto", strings.Join(lacked, ", "))
	}
	for _, migration := range head {
		if inBase[migration.Version] {
			continue
		}
		added = append(added, migration)
		for _, merged := range base {
			if merged.Version > migration.Version {
				pairs = append(pairs, applyOrderPair{added: migration, base: merged})
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b applyOrderPair) int { return cmp.Compare(b.base.Version, a.base.Version) })
	return pairs, added, nil
}

type applyOrderResult struct {
	pairs   []applyOrderPair
	varying runVaryingColumns
	// replay replays one pair as the comparison does after a whole-set difference in rows, not in
	// the schemas (replayApplyOrderPair with schemaMismatch false), with the whole set's
	// run-varying columns and tables; nil where the comparison found no pair.
	replay     func(context.Context, applyOrderPair) (applyOrderEvidence, error)
	difference string
}

type afterApply func(ctx context.Context, order string, store *Store) error

func compareApplyOrders(t *testing.T, ctx context.Context, base, head fs.FS, seed func(context.Context, *pgx.Conn) error, hook afterApply) applyOrderResult {
	t.Helper()
	baseSet, err := pgmigrate.LoadBuilt(base, "migrations")
	if err != nil {
		t.Fatalf("load the base's set: %v", err)
	}
	headSet, err := pgmigrate.LoadBuilt(head, "migrations")
	if err != nil {
		t.Fatalf("load the head's set: %v", err)
	}
	pairs, added, err := applyOrderPairs(baseSet, headSet)
	if err != nil {
		t.Fatal(err)
	}
	if len(baseSet) > 0 {
		t.Logf("apply order: the base holds %d forward migrations, %s to %s", len(baseSet), baseSet[0].Name, baseSet[len(baseSet)-1].Name)
	} else {
		t.Log("apply order: the base holds no forward migration")
	}
	if len(added) == 0 {
		t.Log("apply order: the head adds no forward migration to it")
	} else {
		addedNames := make([]string, 0, len(added))
		for _, migration := range added {
			addedNames = append(addedNames, migration.Name)
		}
		t.Logf("apply order: the head adds to it %d forward migration(s): %s", len(added), strings.Join(addedNames, ", "))
	}
	t.Logf("apply order: %d reordered pairs", len(pairs))
	for i, pair := range pairs {
		t.Logf("apply order: pair %d: %s, which the head adds, and %s, which the base holds", i+1, pair.added.Name, pair.base.Name)
	}
	result := applyOrderResult{pairs: pairs}
	if len(pairs) == 0 {
		return result
	}

	admin := adminDatabaseURL(t)
	lowestAdded := added[0].Version
	seeded := seededDatabase(t, ctx, migrationSubset(t, base, func(version int) bool { return version < lowestAdded }), seed)
	deployed := [2]*Store{openTemplateCopy(t, admin, seeded), openTemplateCopy(t, admin, seeded)}
	fresh := openTemplateCopy(t, admin, seeded)
	for _, store := range deployed {
		if err := store.migrate(ctx, base); err != nil {
			t.Fatalf("apply the base's set in the deployed order: %v", err)
		}
		if err := store.migrate(ctx, head); err != nil {
			t.Fatalf("apply the head's set over the base's in the deployed order: %v", err)
		}
	}
	if err := fresh.migrate(ctx, head); err != nil {
		t.Fatalf("apply the head's set in the fresh order: %v", err)
	}
	if hook != nil {
		for order, stores := range map[string][]*Store{"deployed": deployed[:], "fresh": {fresh}} {
			for _, store := range stores {
				if err := hook(ctx, order, store); err != nil {
					t.Fatalf("the hook on a clone of the %s order: %v", order, err)
				}
			}
		}
	}

	deployedFiles, freshFiles := map[int]appliedFile{}, map[int]appliedFile{}
	for _, migration := range baseSet {
		deployedFiles[migration.Version] = appliedFileOf(t, base, migration)
		if migration.Version < lowestAdded {
			freshFiles[migration.Version] = deployedFiles[migration.Version]
		}
	}
	for _, migration := range headSet {
		if migration.Version >= lowestAdded {
			freshFiles[migration.Version] = appliedFileOf(t, head, migration)
		}
	}
	for _, migration := range added {
		deployedFiles[migration.Version] = freshFiles[migration.Version]
	}
	for version, pinned := range pinnedByThePrefix(baseSet, lowestAdded) {
		deployedFiles[version], freshFiles[version] = pinned, pinned
	}
	var differences []string
	for i, store := range deployed {
		differences = append(differences, appliedChecksumMismatches(t, ctx, store, fmt.Sprintf("the deployed order's clone %d", i+1), deployedFiles)...)
	}
	differences = append(differences, appliedChecksumMismatches(t, ctx, fresh, "the fresh order's clone", freshFiles)...)

	wholeTables, err := comparedTableNames(ctx, deployed[0].Pool)
	if err != nil {
		t.Fatalf("list the tables to read run-varying columns from: %v", err)
	}
	if result.varying, err = runVaryingOf(ctx, deployed[0], deployed[1], wholeTables); err != nil {
		t.Fatal(err)
	}
	for _, table := range slices.Sorted(maps.Keys(result.varying)) {
		for _, column := range slices.Sorted(maps.Keys(result.varying[table])) {
			t.Logf("apply order: run-varying column %s.%s, compared on whether each value is null", table, column)
		}
	}
	result.replay = func(ctx context.Context, pair applyOrderPair) (applyOrderEvidence, error) {
		return replayApplyOrderPair(t, ctx, admin, seeded, head, pair, result.varying, wholeTables, false)
	}
	if difference := applyOrderDifference(t, ctx, deployed[0], fresh, result.varying); difference.summary != "" {
		t.Logf("apply order: whole-set difference: %s", difference.summary)
		schemaMismatch := difference.schemas != [2]string{}
		report := divergentPair(t, ctx, pairs, difference, func(ctx context.Context, pair applyOrderPair) (applyOrderEvidence, error) {
			return replayApplyOrderPair(t, ctx, admin, seeded, head, pair, result.varying, wholeTables, schemaMismatch)
		})
		differences = append(differences, report)
	}
	result.difference = strings.Join(differences, "\n")
	return result
}

type appliedFile struct {
	name, checksum, baseline string
}

func (f appliedFile) clause() string {
	if f.baseline != "" {
		return fmt.Sprintf("the baseline it started from, %s, pins the checksum %s for %s", f.baseline, f.checksum, f.name)
	}
	return fmt.Sprintf("the file it applied, %s, has the checksum %s", f.name, f.checksum)
}

func appliedFileOf(t *testing.T, fsys fs.FS, migration pgmigrate.Migration) appliedFile {
	t.Helper()
	text, err := fs.ReadFile(fsys, "migrations/"+migration.Name)
	if err != nil {
		t.Fatalf("read %s: %v", migration.Name, err)
	}
	return appliedFile{name: migration.Name, checksum: pgmigrate.Checksum(text)}
}

func pinnedByThePrefix(baseSet []pgmigrate.Migration, lowestAdded int) map[int]appliedFile {
	var prefix []pgmigrate.Migration
	for _, migration := range baseSet {
		if migration.Version < lowestAdded {
			prefix = append(prefix, migration)
		}
	}
	pinned := map[int]appliedFile{}
	baseline := pgmigrate.PlanRun(prefix, nil, pgmigrate.Through(math.MaxInt)).Baseline
	if baseline == nil {
		return pinned
	}
	for _, covered := range baseline.Baseline.Covers {
		pinned[covered.Version] = appliedFile{name: covered.Identity.Name, checksum: covered.Applied, baseline: baseline.Name}
	}
	return pinned
}

func appliedChecksumMismatches(t *testing.T, ctx context.Context, store *Store, which string, applied map[int]appliedFile) []string {
	t.Helper()
	read, err := store.Pool.Query(ctx, "select version, applied_checksum from schema_migrations order by version")
	if err != nil {
		t.Fatalf("read the applied checksums of %s: %v", which, err)
	}
	var mismatches []string
	var version int
	var checksum *string
	if _, err := pgx.ForEachRow(read, []any{&version, &checksum}, func() error {
		file, ok := applied[version]
		switch {
		case !ok:
			mismatches = append(mismatches, fmt.Sprintf("%s records version %d, and it applied no file of that version", which, version))
		case checksum == nil:
			mismatches = append(mismatches, fmt.Sprintf("%s records version %d with no applied_checksum, and %s", which, version, file.clause()))
		case *checksum != file.checksum:
			mismatches = append(mismatches, fmt.Sprintf("%s records version %d with the applied_checksum %s, and %s", which, version, *checksum, file.clause()))
		}
		return nil
	}); err != nil {
		t.Fatalf("read the applied checksums of %s: %v", which, err)
	}
	return mismatches
}

func seededDatabase(t *testing.T, ctx context.Context, prefix fstest.MapFS, seed func(context.Context, *pgx.Conn) error) string {
	t.Helper()
	store := openEmptyTestStore(t)
	if len(prefix) > 0 {
		if err := store.migrate(ctx, prefix); err != nil {
			t.Fatalf("migrate the database to seed through the prefix: %v", err)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to seed the database: %v", err)
	}
	seeded := seed(ctx, conn)
	_ = conn.Close(ctx)
	if seeded != nil {
		t.Fatalf("seed the database migrated through the prefix: %v", seeded)
	}
	digests, tables, err := rowDigests(ctx, store.Pool, nil)
	if err != nil {
		t.Fatalf("count the seeded rows: %v", err)
	}
	for _, table := range tables {
		t.Logf("apply order: the seeded database holds %d rows in %s", digests[table].rows, table)
	}
	name := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	return name
}

func migrationSubset(t *testing.T, fsys fs.FS, keep func(version int) bool) fstest.MapFS {
	t.Helper()
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		t.Fatalf("list the set's migrations: %v", err)
	}
	subset := fstest.MapFS{}
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s does not begin with a version: %v", entry.Name(), err)
		}
		if !keep(version) {
			continue
		}
		data, err := fs.ReadFile(fsys, "migrations/"+entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		subset["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	return subset
}

func migrateSubset(t *testing.T, ctx context.Context, store *Store, fsys fs.FS, keep func(version int) bool) error {
	t.Helper()
	subset := migrationSubset(t, fsys, keep)
	if len(subset) == 0 {
		return nil
	}
	return store.migrate(ctx, subset)
}

// runVaryingOf names, among tables, the columns whose values differ between first and second, two
// databases one order built from one seeded database (runVaryingColumns).
func runVaryingOf(ctx context.Context, first, second *Store, tables []string) (runVaryingColumns, error) {
	multisets := func(store *Store, table string) (map[string]string, error) {
		rows, err := comparedRows(ctx, store.Pool, table, nil)
		if err != nil {
			return nil, fmt.Errorf("read the columns of %s: %w", table, err)
		}
		read, err := store.Pool.Query(ctx, `select e.key, md5(string_agg(e.value::text, E'\n' order by e.value::text collate "C"))
			from (`+rows+`) r cross join lateral jsonb_each(to_jsonb(r)) e group by e.key`)
		if err != nil {
			return nil, fmt.Errorf("read the values of each column of %s: %w", table, err)
		}
		values := map[string]string{}
		var column, digest string
		if _, err := pgx.ForEachRow(read, []any{&column, &digest}, func() error {
			values[column] = digest
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the values of each column of %s: %w", table, err)
		}
		return values, nil
	}
	varying := runVaryingColumns{}
	for _, table := range tables {
		if table == versionTable {
			continue
		}
		one, err := multisets(first, table)
		if err != nil {
			return nil, err
		}
		other, err := multisets(second, table)
		if err != nil {
			return nil, err
		}
		columns := maps.Clone(one)
		maps.Copy(columns, other)
		for column := range columns {
			if table == "graph_tuples" && column == "seq" {
				continue
			}
			if one[column] != other[column] {
				if varying[table] == nil {
					varying[table] = map[string]bool{}
				}
				varying[table][column] = true
			}
		}
	}
	return varying, nil
}

type applyOrderEvidence struct {
	summary string
	schemas [2]string
	tables  map[string][2]rowDigest
	// learned is, of a replay, the run-varying columns of the tables its databases hold and the
	// whole set's do not, read from a second database in the deployed order (replayApplyOrderPair).
	learned runVaryingColumns
}

func applyOrderSchemaDifference(ctx context.Context, deployed, fresh *Store) (applyOrderEvidence, error) {
	deployedSchema, err := dbcompare.SchemaDump(ctx, deployed.Pool.Config().ConnString())
	if err != nil {
		return applyOrderEvidence{}, err
	}
	freshSchema, err := dbcompare.SchemaDump(ctx, fresh.Pool.Config().ConnString())
	if err != nil {
		return applyOrderEvidence{}, err
	}
	if diff := dbcompare.SchemaDiff(deployedSchema, freshSchema); diff != "" {
		return applyOrderEvidence{
			summary: "the schemas differ; the deployed order's dump (-, before) against the fresh order's (+, after):\n" + diff,
			schemas: [2]string{deployedSchema, freshSchema},
		}, nil
	}
	return applyOrderEvidence{}, nil
}

func applyOrderDifference(t *testing.T, ctx context.Context, deployed, fresh *Store, varying runVaryingColumns) applyOrderEvidence {
	t.Helper()
	evidence, err := readApplyOrderDifference(ctx, deployed, fresh, varying)
	if _, missing := errors.AsType[*exec.Error](err); missing {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH, and the schema comparisons dump each schema with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	if err != nil {
		t.Fatal(err)
	}
	return evidence
}

func readApplyOrderDifference(ctx context.Context, deployed, fresh *Store, varying runVaryingColumns) (applyOrderEvidence, error) {
	if evidence, err := applyOrderSchemaDifference(ctx, deployed, fresh); err != nil || evidence.summary != "" {
		return evidence, err
	}
	deployedRows, deployedTables, err := rowDigests(ctx, deployed.Pool, varying)
	if err != nil {
		return applyOrderEvidence{}, fmt.Errorf("digest the rows of the deployed order: %w", err)
	}
	if err := checkEveryTable(ctx, deployed.Pool, deployedTables); err != nil {
		return applyOrderEvidence{}, err
	}
	freshRows, freshTables, err := rowDigests(ctx, fresh.Pool, varying)
	if err != nil {
		return applyOrderEvidence{}, fmt.Errorf("digest the rows of the fresh order: %w", err)
	}
	if err := checkEveryTable(ctx, fresh.Pool, freshTables); err != nil {
		return applyOrderEvidence{}, err
	}
	evidence := applyOrderEvidence{}
	var summaries []string
	for _, table := range deployedTables {
		left, right := deployedRows[table], freshRows[table]
		if left == right {
			continue
		}
		if evidence.tables == nil {
			evidence.tables = make(map[string][2]rowDigest)
		}
		summaries = append(summaries, fmt.Sprintf("the rows of %s differ: %d in the deployed order and %d in the fresh order; %s",
			table, left.rows, right.rows, firstRowDifference(ctx, deployed.Pool, fresh.Pool, table, varying)))
		evidence.tables[table] = [2]rowDigest{left, right}
	}
	evidence.summary = strings.Join(summaries, "\n")
	return evidence, nil
}

func divergentPair(t *testing.T, ctx context.Context, pairs []applyOrderPair, whole applyOrderEvidence, replay func(context.Context, applyOrderPair) (applyOrderEvidence, error)) string {
	t.Helper()
	const replayBudget = 2 * time.Minute
	deadline := time.Now().Add(replayBudget)
	if givingUpAt, bounded := testwait.MainGiveUpAt(); bounded && givingUpAt.Before(deadline) {
		deadline = givingUpAt
	}
	replayCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	attempted := 0
	for _, pair := range pairs {
		if replayCtx.Err() != nil {
			break
		}
		attempted++
		difference, err := replay(replayCtx, pair)
		if err != nil {
			t.Logf("apply order: could not replay %s and %s: %v", pair.added.Name, pair.base.Name, err)
			continue
		}
		t.Logf("apply order: replay of %s and %s: %s",
			pair.added.Name, pair.base.Name, cmp.Or(difference.summary, "orders agree"))
		if difference.schemas == whole.schemas && maps.Equal(difference.tables, whole.tables) {
			return fmt.Sprintf("the pair %s and %s reproduces the whole-set difference: %s",
				pair.added.Name, pair.base.Name, whole.summary)
		}
	}
	if err := replayCtx.Err(); err != nil {
		return fmt.Sprintf("Pair replay stopped after attempting %d of %d pairs (%v). Whole-set difference: %s",
			attempted, len(pairs), err, whole.summary)
	}
	return "The whole set differs and no pair reproduced the whole orders' difference: " + whole.summary
}

// replayApplyOrderPair applies to two copies of the seeded database the migrations below pair's
// base file and then the pair, in the deployed order and in the fresh one. With schemaMismatch,
// it compares their schemas alone, and where those differ it applies the remaining migrations to
// both and compares the schemas again. Otherwise it compares them as the whole set's databases are
// compared, each column of varying, the whole set's run-varying columns, read on whether it is
// null. A table the whole set's databases do not hold, as one a later migration drops, has no
// column in varying, though a migration can fill it with now() as it fills one the whole set
// holds: where the replay's deployed-order database holds such a table, a third copy, migrated in
// the deployed order, names its run-varying columns (runVaryingOf), as the whole set's second
// deployed clone names those of the tables it holds. A column of a table the whole set holds is
// still read as the whole set reads it: a clock column a later migration drops or rewrites is
// read by value.
func replayApplyOrderPair(t *testing.T, ctx context.Context, admin url.URL, seeded string, head fs.FS, pair applyOrderPair, varying runVaryingColumns, wholeTables []string, schemaMismatch bool) (applyOrderEvidence, error) {
	t.Helper()
	added, merged := pair.added.Version, pair.base.Version
	below := func(version int) bool { return version < merged && version != added }
	throughAdded := func(version int) bool { return below(version) || version == added }
	throughMerged := func(version int) bool { return below(version) || version == merged }
	throughBoth := func(version int) bool { return throughMerged(version) || version == added }
	type replayCopy struct {
		name  string
		store *Store
	}
	var copies []replayCopy
	defer func() {
		for _, copy := range copies {
			if err := dropApplyOrderReplayCopy(admin, copy.name, copy.store); err != nil {
				t.Logf("apply order: drop replay database %s: %v", copy.name, err)
				t.Cleanup(func() {
					if err := dropApplyOrderReplayCopy(admin, copy.name, nil); err != nil {
						t.Errorf("retry drop of replay database %s: %v", copy.name, err)
					}
				})
			}
		}
	}()
	open := func() (*Store, error) {
		name, err := testdb.NewDatabaseName("dispatch_test")
		if err != nil {
			return nil, err
		}
		copies = append(copies, replayCopy{name: name})
		if err := execOnReplayAdmin(ctx, admin, name,
			"create database "+pgx.Identifier{name}.Sanitize()+" template "+pgx.Identifier{seeded}.Sanitize()+" strategy file_copy",
			testdb.WithoutJIT(name)); err != nil {
			return nil, fmt.Errorf("create replay database: %w", err)
		}
		store, err := Open(ctx, testdb.DatabaseURL(admin, name))
		if err != nil {
			return nil, fmt.Errorf("open replay database: %w", err)
		}
		copies[len(copies)-1].store = withTestDeadline(t, store)
		return copies[len(copies)-1].store, nil
	}
	deployed, err := open()
	if err != nil {
		return applyOrderEvidence{}, err
	}
	fresh, err := open()
	if err != nil {
		return applyOrderEvidence{}, err
	}
	for _, step := range []struct {
		store *Store
		keep  func(int) bool
	}{
		{deployed, below},
		{fresh, below},
		{deployed, throughMerged},
		{deployed, throughBoth},
		{fresh, throughAdded},
		{fresh, throughBoth},
	} {
		if err := migrateSubset(t, ctx, step.store, head, step.keep); err != nil {
			return applyOrderEvidence{}, err
		}
	}
	if schemaMismatch {
		prefix, err := applyOrderSchemaDifference(ctx, deployed, fresh)
		if err != nil || prefix.summary == "" {
			return prefix, err
		}
		for _, store := range []*Store{deployed, fresh} {
			if err := store.migrate(ctx, head); err != nil {
				return applyOrderEvidence{}, fmt.Errorf("apply the remaining migrations: %w", err)
			}
		}
		return applyOrderSchemaDifference(ctx, deployed, fresh)
	}
	held, err := varyingIn(ctx, deployed, varying)
	if err != nil {
		return applyOrderEvidence{}, err
	}
	tables, err := comparedTableNames(ctx, deployed.Pool)
	if err != nil {
		return applyOrderEvidence{}, fmt.Errorf("list the replay's tables: %w", err)
	}
	unheld := slices.DeleteFunc(tables, func(table string) bool { return slices.Contains(wholeTables, table) })
	var learned runVaryingColumns
	if len(unheld) > 0 {
		again, err := open()
		if err != nil {
			return applyOrderEvidence{}, err
		}
		for _, keep := range []func(int) bool{below, throughMerged, throughBoth} {
			if err := migrateSubset(t, ctx, again, head, keep); err != nil {
				return applyOrderEvidence{}, err
			}
		}
		if learned, err = runVaryingOf(ctx, deployed, again, unheld); err != nil {
			return applyOrderEvidence{}, err
		}
		for _, table := range slices.Sorted(maps.Keys(learned)) {
			for _, column := range slices.Sorted(maps.Keys(learned[table])) {
				t.Logf("apply order: replay of %s and %s: run-varying column %s.%s, of a table the whole set does not hold, compared on whether each value is null",
					pair.added.Name, pair.base.Name, table, column)
			}
		}
		maps.Copy(held, learned)
	}
	evidence, err := readApplyOrderDifference(ctx, deployed, fresh, held)
	evidence.learned = learned
	return evidence, err
}

const lockReplayCopySQL = "select pg_advisory_lock(hashtextextended('apply order replay:' || $1, 0))"

func execOnReplayAdmin(ctx context.Context, admin url.URL, name string, statements ...string) error {
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		return fmt.Errorf("connect to the Postgres server at %s: %w", admin.Host, err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, lockReplayCopySQL, name); err != nil {
		return fmt.Errorf("lock replay database name: %w", err)
	}
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func dropApplyOrderReplayCopy(admin url.URL, name string, store *Store) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var closed chan struct{}
	if store != nil {
		closed = make(chan struct{})
		go func() {
			store.Pool.Close()
			close(closed)
		}()
	}
	err := execOnReplayAdmin(ctx, admin, name, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)")
	if closed != nil {
		select {
		case <-closed:
		case <-ctx.Done():
			err = errors.Join(err, fmt.Errorf("close replay pool: %w", ctx.Err()))
		}
	}
	return err
}

func varyingIn(ctx context.Context, store *Store, varying runVaryingColumns) (runVaryingColumns, error) {
	held := runVaryingColumns{}
	for table, columns := range varying {
		read, err := store.Pool.Query(ctx, `select a.attname::text from pg_attribute a
			where a.attrelid = to_regclass($1) and a.attnum > 0 and not a.attisdropped`, table)
		if err != nil {
			return nil, fmt.Errorf("read the columns of %s: %w", table, err)
		}
		names, err := pgx.CollectRows(read, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read the columns of %s: %w", table, err)
		}
		for column := range columns {
			if slices.Contains(names, column) {
				if held[table] == nil {
					held[table] = map[string]bool{}
				}
				held[table][column] = true
			}
		}
	}
	return held, nil
}

type applyOrderSeedEntry struct {
	meets   string
	rows    []map[string]string
	literal string
}

const seedCommitSHA = "'0123456789abcdef0123456789abcdef01234567'"

var applyOrderSeedValues = map[string]applyOrderSeedEntry{
	"access_groups": {
		meets: "access_groups_name_check, a lower-case name, unique as the key",
		rows:  []map[string]string{{"name": "'seed-group-1'"}, {"name": "'seed-group-2'"}},
	},
	"agent_read_tokens.scopes": {meets: "agent_read_tokens_scopes_check", literal: "'{read}'"},
	"artifact_version_forms": {
		meets: "artifact_version_forms_shape, a whole version's row, which records its schema version, and a delta row",
		rows: []map[string]string{
			{"text_form": "null", "delta_base": "null", "delta": "null", "text_sha256": "null", "text_length": "null", "schema_version": "1"},
			{"text_form": "2", "delta_base": "2", "delta": "'[[0, 1]]'", "text_sha256": "sha256(''::bytea)", "text_length": "1", "schema_version": "1"},
		},
	},
	"artifacts": {
		meets: "artifacts_kind_check; artifacts_one_owner, a project's document with no session; artifacts_role_check and " +
			"artifacts_role_is_an_issue_document, an issue's plan; the second row's project named here since the seed leaves its nullable columns null",
		rows: []map[string]string{
			{"kind": "'doc'", "session_id": "null", "role": "'plan'"},
			{"kind": "'doc'", "project_key": "(select max(key) from projects)"},
		},
	},
	"ask_blocks": {
		meets: "ask_blocks_check, a block at a position and a block removed; backlink_mark_ask_blocks, which refuses a row whose node id is not " +
			"ask/<ask_id>#<block_id>, by each node id the ask the seed's key gives its row (parentKeys: the asks by id text, the first for row 1 and the second, " +
			"where there is one, for row 2), which leaves ask_id to that key so the table comes after asks",
		rows: []map[string]string{
			{"removed_at": "null", "block_id": "'seed-1'",
				"node_id": "'ask/' || (select id::text from asks order by id::text limit 1) || '#seed-1'"},
			{"removed_at": "'2026-01-03 00:00:00+00'", "block_id": "'seed-2'",
				"node_id": "'ask/' || coalesce((select id::text from asks order by id::text offset 1 limit 1), (select id::text from asks order by id::text limit 1)) || '#seed-2'"},
		},
	},
	"ask_rewrites": {
		meets: "ask_rewrites_state_check and ask_rewrites_finished, a finished run and one still rewriting",
		rows: []map[string]string{
			{"state": "'failed'"},
			{"state": "'rewriting'"},
		},
	},
	"asks": {
		meets: "the cycle of asks_handed_back_reply_id_fkey and comments_ask_id_fkey, closed by a null handed_back_reply_id, " +
			"which asks_handed_back_reply_approval allows a question ask alone; asks_one_owner, by an issue's ask with no artifact, " +
			"the second row's issue named here since the seed leaves its nullable columns null; asks_answer_state_check, " +
			"asks_resolution_state_check and asks_approval_kind_check, by an open question with none of them",
		rows: []map[string]string{
			{"handed_back_reply_id": "null", "artifact_id": "null", "answer": "null", "resolution": "null", "approval": "null"},
			{"handed_back_reply_id": "null", "artifact_id": "null", "issue_key": "(select max(key) from issues)"},
		},
	},
	"check_result_supersessions": {
		meets: "the two result references identify different measurements",
		rows: []map[string]string{{
			"created_at":        "'2026-01-04 00:00:00+00'",
			"earlier_result_id": "(select id from check_results order by created_at, id limit 1)",
			"later_result_id":   "(select id from check_results order by created_at desc, id desc limit 1)",
		}},
	},
	"check_results": {
		meets: "supersession's two source rows have different recorded times",
		rows: []map[string]string{
			{"id": "'00000000-0000-4000-8000-000000000001'", "created_at": "'2026-01-01 00:00:00+00'"},
			{"id": "'00000000-0000-4000-8000-000000000002'", "created_at": "'2026-01-02 00:00:00+00'"},
		},
	},
	"check_results.commit_sha":       {meets: "check_results_commit_sha_check", literal: seedCommitSHA},
	"check_results.role":             {meets: "check_results_role_check", literal: "'tester'"},
	"check_state_sets.head_sha":      {meets: "check_state_sets_head_sha_check", literal: seedCommitSHA},
	"check_state_serials.basis_owed": {meets: "the transaction that made an issue owe Verification repair", literal: "'1'::xid8"},
	"check_state_serials.parent_verification_owed": {
		meets:   "the transaction that made an issue owe the parent Verification repair",
		literal: "'1'::xid8",
	},
	"check_states.head_sha":  {meets: "check_states_head_sha_check", literal: seedCommitSHA},
	"ci_event_parked.reason": {meets: "ci_event_parked_reason_check", literal: "'no_handler'"},
	"ci_reconcile_passes": {
		meets: "ci_reconcile_passes_outcome_check and ci_reconcile_passes_ended_with_an_outcome: an ended pass with its outcome, and one still running",
		rows:  []map[string]string{{"outcome": "'complete'"}, {}},
	},
	"comment_blocks": {
		meets: "comment_blocks_check, a block at a position and a block removed",
		rows:  []map[string]string{{"removed_at": "null"}, {"removed_at": "'2026-01-03 00:00:00+00'"}},
	},
	"comment_deliveries.state": {meets: "comment_deliveries_state_check", literal: "'sent'"},
	"comment_fallback_copies": {
		meets: "comment_fallback_copies_check, a session's copy or a target's, never both",
		rows:  []map[string]string{{"target": "null"}, {"session_id": "'seed-session'"}},
	},
	"comments": {
		meets: "comments_one_owner, an issue's comment and an artifact's; comments_turn_value, a turn on a comment of an ask",
		rows: []map[string]string{
			{"artifact_id": "null", "turn": "'human'"},
			{"artifact_id": "(select id from artifacts order by id limit 1)"},
		},
	},
	"component_depends": {
		meets: "component_depends_kind_check: a build edge, and an edge with a null kind, as every edge stored before the kinds holds",
		rows:  []map[string]string{{"kind": "'build'"}, {}},
	},
	"dashboard_builds.owner_lock_protocol": {meets: "dashboard_builds_owner_lock_legacy_arrival, which refuses protocol 0 from 20261221082654_owner_lock_gate_retired", literal: "1"},
	"definitions": {
		meets: "definitions_one_subject, document subjects; the second row's artifact named here since the seed leaves nullable columns null",
		rows: []map[string]string{
			{"ask_id": "null"},
			{"artifact_id": "(select id from artifacts order by id limit 1)"},
		},
	},
	"delivery_run_jobs.conclusion": {meets: "delivery_run_jobs_conclusion_check", literal: "'success'"},
	"delivery_runs.conclusion":     {meets: "delivery_runs_conclusion_check", literal: "'success'"},
	"delivery_settings": {
		meets: "delivery_settings_singleton_check, one row; delivery_settings_production_job_names_check, at least one job",
		rows:  []map[string]string{{"production_job_names": "'{deploy}'"}},
	},
	"deploys.commit_sha":   {meets: "deploys_commit_sha_check", literal: seedCommitSHA},
	"deploys.image_digest": {meets: "deploys_image_digest_check", literal: "'sha256:' || repeat('0', 64)"},
	"deploys.program":      {meets: "deploys_program_check", literal: "'dispatch'"},
	"deploys.source":       {meets: "deploys_source_check", literal: "'route'"},
	"design_gates.step":    {meets: "design_gates_step_check", literal: "'spec'"},
	"doc_room_state": {
		meets: "doc_room_state_check, removed exactly where removed_at is set: a live document's row and a removed one's",
		rows: []map[string]string{
			{"removed": "false", "removed_at": "null"},
			{"removed": "true", "removed_at": "'2026-01-03 00:00:00+00'"},
		},
	},
	"events": {
		meets: "events_one_owner, an issue's event and an event of no owner",
		rows:  []map[string]string{{"artifact_id": "null", "project_key": "null"}, {}},
	},
	"file_text.state": {meets: "file_text_state_check and file_text_text_in_state_text, a row in state text with the text the seed writes", literal: "'text'"},
	"github_connections": {
		meets: "github_connections_state_check, github_connections_access_token_check, github_connections_refresh_token_check and " +
			"the check that a connected row holds its user, its login and its access token: a connected row with its tokens and an unlinked one with none",
		rows: []map[string]string{
			{"state": "'connected'", "access_token": "'gh1:seed-access'", "refresh_token": "'gh1:seed-refresh'"},
			{"state": "'unlinked'"},
		},
	},
	"github_read_attempts": {
		meets: "github_read_attempts_read_check, each read once as the key; github_read_attempts_cause_when_failed, a success with no cause and a failure with one",
		rows: []map[string]string{
			{"read": "'webhook_redelivery'", "cause": "null"},
			{"read": "'ci_reconcile'", "cause": "'seed cause'"},
		},
	},
	"github_repository_observations": {
		meets: "github_repository_observations_source_check and observation_shape keep delivery pairs separate from REST query evidence; observation_times orders each fact's first and last reads",
		rows: []map[string]string{
			{"source": "'github_delivery'", "source_key": "'seed-delivery'", "repository_id": "3130",
				"repository": "'example/new'", "previous_repository": "'example/old'", "queried_repository": "''",
				"action": "'renamed'", "visibility": "''",
				"observed_at": "'2026-01-01 00:00:00+00'", "last_observed_at": "'2026-01-01 00:00:00+00'"},
			{"source": "'repository_authority_rest'", "source_key": "'seed-rest'", "repository_id": "3131",
				"repository": "''", "previous_repository": "''", "queried_repository": "'example/query'",
				"action": "''", "visibility": "'PUBLIC'",
				"observed_at": "'2026-01-02 00:00:00+00'", "last_observed_at": "'2026-01-03 00:00:00+00'"},
		},
	},
	"github_repository_visibility.visibility": {meets: "github_repository_visibility_visibility_check", literal: "'PUBLIC'"},
	"going_plans": {
		meets: "going_plans_approver_check, a sign-in approver with the generation and expiry the seed writes, and a plan with no approver",
		rows:  []map[string]string{{"approver_kind": "'sign_in'"}, {}},
	},
	"going_request_posts": {
		meets: "going_request_posts_one_post, a comment's post and a message's",
		rows: []map[string]string{
			{"message_id": "null"},
			{"message_id": "'00000000-0000-4000-8000-000000000002'"},
		},
	},
	"going_run_grants.kind": {meets: "going_run_grants_kind_check", literal: "'header'"},
	"going_runs.kind":       {meets: "going_runs_kind_check", literal: "'new_issue'"},
	"going_runs.level":      {meets: "going_runs_level_check", literal: "'fast'"},
	"going_runs.line":       {meets: "going_runs_line_check", literal: "'ask'"},
	"going_runs.mode":       {meets: "going_runs_mode_check", literal: "'ask'"},
	"going_runs.state":      {meets: "going_runs_state_check", literal: "'queued'"},
	"handoffs.phase":        {meets: "handoffs_phase_check", literal: "'implement'"},
	"issue_links": {
		meets: "issue_links_check, an issue blocked by another",
		rows: []map[string]string{
			{"target_key": "(select max(key) from issues)"},
			{"target_key": "(select min(key) from issues)"},
		},
	},
	"issue_role_holders.role": {meets: "issue_role_holders_role_check", literal: "'implementer'"},
	"issues": {
		meets: "issues_key_has_project_prefix, a key that begins with the key of the project the seed's key gives its row",
		rows:  []map[string]string{{"key": "'SEEDA-1'"}, {"key": "'SEEDB-2'"}},
	},
	"item_person_mentions": {
		meets: "item_person_mentions_check, a comment's mention and a message's",
		rows: []map[string]string{
			{"ask_id": "null", "message_id": "null"},
			{"message_id": "(select id from messages order by id limit 1)"},
		},
	},
	"legion_reads": {
		meets: "legion_reads_check, a read that succeeded with no error and one that failed with its error",
		rows:  []map[string]string{{"error": "null"}, {"error": "'seed error'"}},
	},

	"merge_bot_marks": {
		meets: "merge_bot_marks_kind_check and judgement/claim checks, each marker kind with its own fields",
		rows: []map[string]string{
			{"repo": "'seed-merge-mark'", "kind": "'judgement'", "judgement": "1", "claimed_at": "null", "half_cursor_at": "null", "half_cursor_id": "null", "half_cursor_ordinal": "null"},
			{"repo": "'seed-merge-mark'", "kind": "'outcome'", "judgement": "null", "claimed_at": "'2026-01-03 00:00:00+00'", "half_cursor_at": "null", "half_cursor_id": "null", "half_cursor_ordinal": "null"},
			{"repo": "'seed-merge-mark'", "kind": "'staging'", "judgement": "null", "claimed_at": "'2026-01-03 00:00:00+00'", "half_cursor_at": "'2026-01-02 00:00:00+00'", "half_cursor_id": "'00000000-0000-4000-8000-000000000001'", "half_cursor_ordinal": "1"},
		},
	},
	"merge_bot_merges.refused_kind":                {meets: "merge_bot_merges_refused_kind_check", literal: "'github_refused'"},
	"merge_bot_pull_request_claims.body_issue_key": {meets: "merge_bot_pull_request_claims_body_issue_key_check", literal: "'ACME-1'"},

	"merge_bot_run_causes.verdict": {meets: "merge_bot_run_causes_verdict_check", literal: "'leaves'"},
	"merge_bot_stagings.members":   {meets: "merge_bot_index_staging_prefixes, whose trigger reads the members as an array", literal: `'[{"number": 1, "head": "0123456789abcdef0123456789abcdef01234567"}]'`},
	"merge_group_cancel_calls": {
		meets: "merge_group_cancel_calls_state_check, merge_group_cancel_calls_check, " +
			"merge_group_cancel_calls_check1 and merge_group_cancel_calls_check2, an answered call and one still attempting",
		rows: []map[string]string{
			{"state": "'answered'"},
			{"state": "'attempting'"},
		},
	},
	"merge_group_cancel_events": {
		meets: "merge_group_cancel_events_action_check, merge_group_cancel_events_check4 and " +
			"merge_group_cancel_events_check5, an owned event and a decided event",
		rows: []map[string]string{
			{"action": "'checks_requested'", "decided_at": "null", "outcome": "null"},
			{"action": "'destroyed'", "decided_at": "'2026-01-03 00:00:00+00'", "outcome": "'seed outcome'"},
		},
	},
	"merge_window_decisions": {
		meets: "merge_window_decisions_verdict_check, a verdict of held, free or unread",
		rows:  []map[string]string{{"verdict": "'held'"}, {"verdict": "'free'"}},
	},
	"merge_bot_queue_reads.entries": {meets: "merge_window_queue_groups, whose compatibility trigger reads entries as an array", literal: "'[]'::jsonb"},
	"merge_window_queues.entries":   {meets: "merge_window_queue_groups, whose compatibility trigger reads entries as an array", literal: "'[]'::jsonb"},
	"merge_window_stack_lending": {
		meets: "merge_window_stack_lending_check, whose lower layer and lender are different pull requests, " +
			"where the seed gives every integer column of a row the row's own number",
		rows: []map[string]string{
			{"lender_pr": "101"},
			{"lender_pr": "102"},
		},
	},
	"message_blocks": {
		meets: "message_blocks_check, a block at a position and a block removed",
		rows:  []map[string]string{{"removed_at": "null"}, {"removed_at": "'2026-01-03 00:00:00+00'"}},
	},
	"message_deliveries": {
		meets: "message_deliveries_accepted_as_check and message_deliveries_accepted_check, an accepted delivery and one not accepted; " +
			"message_deliveries_urgency_check and message_deliveries_connected_only_check; " +
			"message_deliveries_command_outcome_check",
		rows: []map[string]string{
			{"accepted_as": "'user_turn'", "urgency": "'med'", "connected_only": "'connected_only'", "command_outcome": "'ran'"},
			{},
		},
	},
	"message_deliveries.state": {meets: "message_deliveries_state_check", literal: "'sent'"},
	"messages": {
		meets: "messages_issue_or_target, an issue's message and a target's",
		rows:  []map[string]string{{}, {"target": "'seed-target'"}},
	},
	"near_copy_checks": {
		meets: "near_copy_checks_check, near_copy_checks_check1 and near_copy_checks_check2, a check that passed and made its issue, and one refused " +
			"with its spec; near_copy_checks_check3 and near_copy_checks_read_stage_check, a read time with its stage",
		rows: []map[string]string{
			{"outcome": "'passed'", "reason": "null", "spec": "null", "read_stage": "'connect'"},
			{"outcome": "'refused'", "spec": "'near_copy_checks.spec 2'"},
		},
	},
	"outbox_role_copy_expiries": {
		meets: "outbox_role_copy_expiries_outcome_check and outbox_role_copy_expiries_check: a settled copy with its outcome, and one unsettled",
		rows:  []map[string]string{{"outcome": "'kept'"}, {}},
	},
	"outbox_role_undelivered_notes": {
		meets: "outbox_role_undelivered_notes_check, notes not yet posted",
		rows:  []map[string]string{{"message_id": "null", "posted_at": "null"}, {"message_id": "null", "posted_at": "null"}},
	},
	"post_body_history": {
		meets: "post_body_history_one_owner, a comment's history and a message's",
		rows: []map[string]string{
			{"message_id": "null"},
			{"message_id": "(select id from messages order by id limit 1)"},
		},
	},
	"priority_members": {
		meets: "priority_members_check, one own row and one inherited row",
		rows: []map[string]string{
			{"own": "true", "inherited": "false"},
			{"own": "false", "inherited": "true"},
		},
	},
	"project_privacy_preparations.revision": {meets: "project_privacy_preparations_revision_check", literal: "1"},
	"project_rank_orders.rank_order":        {meets: "project_rank_orders_rank_order_check", literal: "'priority_first'"},
	"projects": {
		meets: "projects_key_check, a key of capitals, unique as the key",
		rows:  []map[string]string{{"key": "'SEEDA'"}, {"key": "'SEEDB'"}},
	},
	"pull_request_closes": {
		meets: "pull_request_closes_check, a done entry with no idle_since and an idle one with no entry_event; " +
			"pull_request_closes_check2, the first row closed and not dropped; pull_request_closes_rule_check",
		rows: []map[string]string{
			{"rule": "'done'", "idle_since": "null", "dropped_at": "null"},
			{"rule": "'idle'", "idle_since": "'2026-01-03 00:00:00+00'"},
		},
	},
	"question_owner_revisions": {
		meets: "question_owner_revisions_one_owner, an issue's revision and an artifact's",
		rows: []map[string]string{
			{"artifact_id": "null"},
			{"issue_key": "null", "artifact_id": "(select id from artifacts order by id limit 1)"},
		},
	},
	"related_checks": {
		meets: "related_checks_check, an issue's check; related_checks_check1 and related_checks_check2, of no ask and no block; " +
			"related_checks_check3 and related_checks_search_check, one made with its search and one not made with its reason",
		rows: []map[string]string{
			{"source_kind": "'issue'", "source_artifact_id": "null", "source_ask_id": "null", "source_block_id": "null",
				"outcome": "'found'", "search": "'keywords_only'", "reason": "null"},
			{"source_kind": "'issue'", "source_issue_key": "(select max(key) from issues)", "outcome": "'not_made'", "reason": "'blank_text'"},
		},
	},
	"request_keys": {
		meets: "request_keys_check, a finished request holds no lease, and an unfinished one holds no response (request_keys_check1)",
		rows:  []map[string]string{{"leased_at": "null"}, {}},
	},
	"route_roster": {
		meets: "route_roster_id_check, one row; route_roster_session_projects_sync reads its sessions as an array",
		rows:  []map[string]string{{"sessions": "'[]'"}},
	},
	"search_records.fallback_reason":       {meets: "search_records_fallback_reason_check", literal: "'no_embedder'"},
	"search_term_totals.snapshot":          {meets: "the type pg_snapshot, which the seed has no rule for", literal: "pg_current_snapshot()"},
	"search_text_versions.body_from":       {meets: "search_text_versions_body_from_check", literal: "'row'"},
	"server_processes.owner_lock_protocol": {meets: "server_processes_owner_lock_legacy_arrival, which refuses protocol 0 from 20261221082654_owner_lock_gate_retired", literal: "1"},
	"spec_check_results.commit_sha":        {meets: "spec_check_results_commit_sha_check", literal: seedCommitSHA},
	"spec_check_run_reads": {
		meets: "spec_check_run_reads_outcome_check; spec_check_run_reads_reason, a refused read with its reason and no " +
			"results, and a recorded one with neither",
		rows: []map[string]string{
			{"outcome": "'refused'", "reason_code": "'SEED_REFUSED'", "reason": "'seed'", "results": "0"},
			{"outcome": "'recorded'"},
		},
	},
	"spec_check_run_reads.head_sha": {meets: "spec_check_run_reads_head_sha_check", literal: seedCommitSHA},
	"text_trees.version": {meets: "text_trees' partitions, of which only text_trees_legacy covers a version on a database no boot ensured, every version below its bound H, " +
		"which is 1 on a database whose text_trees and text_tree_builds held no row when 20261221081300 ran", literal: "0"},
	"text_trees_legacy.version": {meets: "text_trees_legacy_versions, version below H, and text_trees_legacy's bound as a partition", literal: "0"},
	"user_threads.kind":         {meets: "user_threads_kind_check", literal: "'comment'"},
	"word_questions": {
		meets: "word_questions_source_check, word_questions_verdict_check, word_questions_event and word_questions_verdict, a done event record and a pending Define record",
		rows: []map[string]string{
			{"source": "'event'", "state": "'done'", "verdict": "'asks_word_meaning'"},
			{"source": "'define'"},
		},
	},
	"workflow_nodes.kind":                 {meets: "the fixed plan kind of workflow_plan_cancellation_answers_plan_kind_plan_id_fkey", literal: "'plan'"},
	"workflow_run_report_refusals.status": {meets: "workflow_run_report_refusals_status_check", literal: "409"},
	"workflow_run_reports": {
		meets: "workflow_run_reports_state_check and the return reason check",
		rows:  []map[string]string{{"state": "'accepted'", "reason": "''"}, {"state": "'returned'", "reason": "'seed refusal'"}},
	},
	"write_suggestions": {
		meets: "write_suggestions_check, an issue's suggestion with no artifact; write_suggestions_check1, an issue's with no ask; write_suggestions_check2, the second row's issue",
		rows: []map[string]string{
			{"source_artifact_id": "null", "source_ask_id": "null"},
			{"source_issue_key": "(select max(key) from issues)"},
		},
	},
	"writing_check_events.outcome": {meets: "writing_check_events_outcome_check", literal: "'rewrite_requested'"},
	"graph_nodes.kind":             {meets: "a person node with no missing projected parent", literal: "'person'"},
	"graph_nodes.supertag":         {meets: "the person node's kind", literal: "'person'"},
	"graph_nodes.visibility":       {meets: "graph node visibility", literal: "'project'"},
	"graph_nodes.state":            {meets: "graph node state", literal: "'live'"},
	"graph_nodes.made_by":          {meets: "a recorded writer", literal: `'{"kind":"user","id":"alice"}'`},
	"graph_nodes.project_key":      {meets: "a person node has no semantic project", literal: "null"},
	"graph_tuples.from_kind":       {meets: "an existing source node", literal: "(select kind from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.from_id":         {meets: "an existing source node", literal: "(select id from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.to_kind":         {meets: "an existing target node", literal: "(select kind from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.to_id":           {meets: "an existing target node", literal: "(select id from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.kind":            {meets: "a live reference relation", literal: "'mentions'"},
	"graph_tuples.who":             {meets: "a recorded writer", literal: `'{"kind":"user","id":"alice"}'`},
	"workflow_nodes.supertag":      {meets: "the workflow plan's kind", literal: "'plan'"},
	"workflow_nodes.visibility":    {meets: "workflow node visibility", literal: "'project'"},
	"workflow_nodes.state":         {meets: "workflow node state", literal: "'live'"},
	"workflow_nodes.made_by":       {meets: "the unplaced workflow node's owner", literal: `'{"kind":"user","id":"alice"}'`},
	"workflow_tuples.from_kind":    {meets: "an existing workflow source", literal: "'step'"},
	"workflow_tuples.from_id":      {meets: "an existing workflow source", literal: "(select id from workflow_nodes order by kind, id limit 1)"},
	"workflow_tuples.to_kind":      {meets: "a workflow attribute", literal: "'value'"},
	"workflow_tuples.to_id":        {meets: "a workflow role value", literal: "'implementer'"},
	"workflow_tuples.kind":         {meets: "a workflow role attribute", literal: "'role'"},
	"workflow_tuples.who":          {meets: "a recorded writer", literal: `'{"kind":"user","id":"alice"}'`},
	"priority_nodes.kind":          {meets: "a strategic priority", literal: "'priority'"},
	"priority_nodes.supertag":      {meets: "the priority node's kind", literal: "'priority'"},
	"priority_nodes.visibility":    {meets: "priority node visibility", literal: "'project'"},
	"priority_nodes.state":         {meets: "priority node state", literal: "'live'"},
	"priority_nodes.made_by":       {meets: "a recorded writer", literal: `'{"kind":"user","id":"alice"}'`},
	"priority_tuples.from_kind":    {meets: "an existing priority", literal: "'priority'"},
	"priority_tuples.from_id":      {meets: "a priority before or after the node stamp is installed", literal: "coalesce((select id from priority_nodes order by id limit 1), 'seed-priority')"},
	"priority_tuples.to_kind":      {meets: "a priority attribute", literal: "'value'"},
	"priority_tuples.to_id":        {meets: "a priority title", literal: "'Seed priority title'"},
	"priority_tuples.kind":         {meets: "a priority title attribute", literal: "'title'"},
	"priority_tuples.who":          {meets: "a recorded writer", literal: `'{"kind":"user","id":"alice"}'`},
	"refs.from_kind":               {meets: "a projected reference source", literal: "'comment'"},
	"refs.from_id":                 {meets: "an existing projected reference source", literal: "(select id::text from comments order by id limit 1)"},
	"refs.to_kind":                 {meets: "a projected reference target", literal: "'issue'"},
	"refs.to_id":                   {meets: "an existing projected reference target", literal: "(select key from issues order by key limit 1)"},
	"block_refs.to_kind":           {meets: "a projected reference target", literal: "'issue'"},
	"block_refs.to_id":             {meets: "an existing projected reference target", literal: "(select key from issues order by key limit 1)"},
	"ask_block_refs.to_kind":       {meets: "a projected reference target", literal: "'issue'"},
	"ask_block_refs.to_id":         {meets: "an existing projected reference target", literal: "(select key from issues order by key limit 1)"},
	"comment_block_refs.to_kind":   {meets: "a projected reference target", literal: "'issue'"},
	"comment_block_refs.to_id":     {meets: "an existing projected reference target", literal: "(select key from issues order by key limit 1)"},
	"message_block_refs.to_kind":   {meets: "a projected reference target", literal: "'issue'"},
	"message_block_refs.to_id":     {meets: "an existing projected reference target", literal: "(select key from issues order by key limit 1)"},
}

type seedTable struct {
	name, schema, relname string
	columns               []seedColumn
	keys                  []seedForeignKey
	triggered             bool
}

type seedColumn struct {
	name               string
	notNull            bool
	filled             bool
	typeName, category string
	sqlType            string
	maxLength, typmod  int
	listed             []string
}

type seedForeignKey struct {
	name, parent           string
	columns, parentColumns []string
}

var seedEpoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func seedEveryTable(logf func(format string, args ...any)) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		tables, err := seedTables(ctx, conn)
		if err != nil {
			return err
		}
		order, err := seedOrder(tables)
		if err != nil {
			return err
		}
		refusals := map[string]error{}
		for _, table := range order {
			if err := seedRows(ctx, conn, table, logf); err != nil {
				logf("seed: %v; the table is judged on its rows once every table is written", err)
				refusals[table.name] = err
			}
		}
		var empty []error
		for _, name := range slices.Sorted(maps.Keys(tables)) {
			var holds bool
			if err := conn.QueryRow(ctx, "select exists (select from "+name+")").Scan(&holds); err != nil {
				return fmt.Errorf("read whether %s holds a row after the seed: %w", name, err)
			}
			switch {
			case holds:
			case refusals[name] != nil:
				empty = append(empty, fmt.Errorf("%s holds no row after the seed: %w", name, refusals[name]))
			default:
				empty = append(empty, fmt.Errorf("%s holds no row after the seed", name))
			}
		}
		return errors.Join(empty...)
	}
}

func seedTables(ctx context.Context, conn *pgx.Conn) (map[string]*seedTable, error) {
	read, err := conn.Query(ctx, `select c.oid::regclass::text, n.nspname::text, c.relname::text, a.attname::text, a.attnotnull,
			a.atthasdef or a.attidentity <> '' or a.attgenerated <> '',
			t.typname::text, t.typcategory::text, format_type(a.atttypid, a.atttypmod),
			coalesce(i.character_maximum_length::int, 0), a.atttypmod
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		join pg_type t on t.oid = a.atttypid
		left join information_schema.columns i
			on i.table_schema = n.nspname and i.table_name = c.relname and i.column_name = a.attname
		where `+dbcompare.ComparedRelations()+`
		order by c.oid::regclass::text, a.attnum`)
	if err != nil {
		return nil, fmt.Errorf("read the columns of the tables to seed: %w", err)
	}
	tables := map[string]*seedTable{}
	var table, schema, relname string
	var column seedColumn
	if _, err := pgx.ForEachRow(read, []any{&table, &schema, &relname, &column.name, &column.notNull, &column.filled,
		&column.typeName, &column.category, &column.sqlType, &column.maxLength, &column.typmod}, func() error {
		if table == versionTable {
			return nil
		}
		if tables[table] == nil {
			tables[table] = &seedTable{name: table, schema: schema, relname: relname}
		}
		tables[table].columns = append(tables[table].columns, column)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the columns of the tables to seed: %w", err)
	}
	keys, err := conn.Query(ctx, `select c.conname::text, c.conrelid::regclass::text, c.confrelid::regclass::text,
			array(select a.attname::text from unnest(c.conkey) with ordinality k(attnum, at)
				join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.attnum order by k.at),
			array(select a.attname::text from unnest(c.confkey) with ordinality k(attnum, at)
				join pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.attnum order by k.at)
		from pg_constraint c where c.contype = 'f'
		order by c.conname`)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys of the tables to seed: %w", err)
	}
	var key seedForeignKey
	if _, err := pgx.ForEachRow(keys, []any{&key.name, &table, &key.parent, &key.columns, &key.parentColumns}, func() error {
		if tables[table] != nil {
			tables[table].keys = append(tables[table].keys, key)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the foreign keys of the tables to seed: %w", err)
	}
	triggers, err := conn.Query(ctx, `select distinct tgrelid::regclass::text from pg_trigger
		where not tgisinternal and tgtype::int & 4 <> 0`)
	if err != nil {
		return nil, fmt.Errorf("read the insert triggers of the tables to seed: %w", err)
	}
	if _, err := pgx.ForEachRow(triggers, []any{&table}, func() error {
		if tables[table] != nil {
			tables[table].triggered = true
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the insert triggers of the tables to seed: %w", err)
	}
	checks, err := conn.Query(ctx, `select c.conrelid::regclass::text, a.attname::text, quote_ident(a.attname), pg_get_expr(c.conbin, c.conrelid)
		from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
		where c.contype = 'c' and cardinality(c.conkey) = 1
		order by c.conname`)
	if err != nil {
		return nil, fmt.Errorf("read the check constraints of the tables to seed: %w", err)
	}
	var name, quoted, expression string
	if _, err := pgx.ForEachRow(checks, []any{&table, &name, &quoted, &expression}, func() error {
		listed, ok := checkListed(quoted, expression)
		if !ok || tables[table] == nil {
			return nil
		}
		for i := range tables[table].columns {
			column := &tables[table].columns[i]
			if column.name != name || (column.typeName != "text" && column.typeName != "varchar") {
				continue
			}
			if column.maxLength > 0 {
				listed = slices.DeleteFunc(listed, func(value string) bool { return len([]rune(value)) > column.maxLength })
			}
			if column.listed == nil {
				column.listed = listed
			} else {
				column.listed = slices.DeleteFunc(column.listed, func(value string) bool { return !slices.Contains(listed, value) })
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the check constraints of the tables to seed: %w", err)
	}
	return tables, nil
}

func checkListed(column, expression string) ([]string, bool) {
	const literal = `'(?:[^']|'')*'::(?:text|character varying(?:\(\d+\))?)`
	list := literal + `(?:, ` + literal + `)*`
	subject := `(?:` + regexp.QuoteMeta(column) + `|\(` + regexp.QuoteMeta(column) + `\)::text)`
	form := regexp.MustCompile(`^\(` + subject + ` = (` + literal + `|ANY \((?:ARRAY\[` + list + `\]|\(ARRAY\[` + list + `\]\)::text\[\])\))\)$`)
	match := form.FindStringSubmatch(expression)
	if match == nil {
		return nil, false
	}
	var listed []string
	for _, quotedValue := range regexp.MustCompile(`'((?:[^']|'')*)'`).FindAllStringSubmatch(match[1], -1) {
		listed = append(listed, strings.ReplaceAll(quotedValue[1], "''", "'"))
	}
	return listed, true
}

func seedEntryRows(table string) ([]map[string]string, bool) {
	entry, ok := applyOrderSeedValues[table]
	if !ok || entry.rows == nil {
		return nil, false
	}
	return entry.rows, true
}

func seedEntryValue(table, column string, row map[string]string) (string, bool) {
	if literal, ok := row[column]; ok {
		return literal, true
	}
	if entry, ok := applyOrderSeedValues[table+"."+column]; ok && entry.rows == nil {
		return entry.literal, true
	}
	return "", false
}

func seedWritesKey(table *seedTable, key seedForeignKey) bool {
	rows, ok := seedEntryRows(table.name)
	if !ok {
		rows = []map[string]string{nil}
	}
	for _, row := range rows {
		for _, column := range key.columns {
			if _, given := seedEntryValue(table.name, column, row); !given {
				return true
			}
		}
	}
	return false
}

var seedLiteralReads = regexp.MustCompile(`\bfrom (\w+)\b`)

func seedReads(table string) []string {
	var reads []string
	for name, entry := range applyOrderSeedValues {
		if owner, _, _ := strings.Cut(name, "."); owner != table {
			continue
		}
		for _, row := range append([]map[string]string{{"": entry.literal}}, entry.rows...) {
			for _, literal := range row {
				for _, read := range seedLiteralReads.FindAllStringSubmatch(literal, -1) {
					reads = append(reads, read[1])
				}
			}
		}
	}
	return reads
}

func seedOrder(tables map[string]*seedTable) ([]*seedTable, error) {
	parents := map[string][]string{}
	for name, table := range tables {
		for _, read := range seedReads(name) {
			if read != name && tables[read] != nil {
				parents[name] = append(parents[name], read)
			}
		}
		for _, key := range table.keys {
			if key.parent != name && tables[key.parent] != nil && seedWritesKey(table, key) {
				parents[name] = append(parents[name], key.parent)
			}
		}
	}
	needed := map[string]bool{}
	var next []string
	for name, table := range tables {
		if table.triggered {
			next = append(next, parents[name]...)
		}
	}
	for len(next) > 0 {
		name := next[len(next)-1]
		next = next[:len(next)-1]
		if !needed[name] {
			needed[name] = true
			next = append(next, parents[name]...)
		}
	}
	tier := func(name string) int {
		switch {
		case tables[name].triggered:
			return 0
		case needed[name]:
			return 1
		default:
			return 2
		}
	}
	placed := map[string]bool{}
	var order []*seedTable
	for len(order) < len(tables) {
		ready := ""
		for _, name := range slices.Sorted(maps.Keys(tables)) {
			if placed[name] || slices.ContainsFunc(parents[name], func(parent string) bool { return !placed[parent] }) {
				continue
			}
			if ready == "" || tier(name) < tier(ready) {
				ready = name
			}
		}
		if ready == "" {
			var cycle []string
			for _, name := range slices.Sorted(maps.Keys(tables)) {
				if !placed[name] && reachesItself(name, parents, placed) {
					cycle = append(cycle, name)
				}
			}
			return nil, fmt.Errorf("the foreign keys of %s, or the tables their seed reads, form a cycle, so no one of them can be written first: give one of them a table entry in applyOrderSeedValues whose rows set the key that closes the cycle",
				strings.Join(cycle, ", "))
		}
		placed[ready] = true
		order = append(order, tables[ready])
	}
	return order, nil
}

func reachesItself(table string, parents map[string][]string, placed map[string]bool) bool {
	seen := map[string]bool{}
	next := slices.Clone(parents[table])
	for len(next) > 0 {
		parent := next[len(next)-1]
		next = next[:len(next)-1]
		if parent == table {
			return true
		}
		if placed[parent] || seen[parent] {
			continue
		}
		seen[parent] = true
		next = append(next, parents[parent]...)
	}
	return false
}

func seedRows(ctx context.Context, conn *pgx.Conn, table *seedTable, logf func(format string, args ...any)) error {
	var held int
	if err := conn.QueryRow(ctx, "select count(*) from "+table.name).Scan(&held); err != nil {
		return fmt.Errorf("seed %s: count the rows it holds: %w", table.name, err)
	}
	if held > 0 {
		logf("seed: %s already holds %d row(s), which its migration or a trigger wrote: the seed writes it none", table.name, held)
		return nil
	}
	rows, ok := seedEntryRows(table.name)
	if !ok {
		rows = []map[string]string{nil, nil}
	}
	parentRows := map[string][][]string{}
	for _, key := range table.keys {
		if key.parent == table.name || !seedWritesKey(table, key) {
			continue
		}
		read, err := parentKeys(ctx, conn, key)
		if err != nil {
			return fmt.Errorf("seed %s: read the rows of %s its key %s refers to: %w", table.name, key.parent, key.name, err)
		}
		parentRows[key.name] = read
	}
	ordinal, landed := 0, 0
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for i, row := range rows {
			ordinal = i + 1
			statement, args, err := seedInsert(table, row, ordinal, parentRows)
			if err != nil {
				return err
			}
			err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
				_, err := savepoint.Exec(ctx, statement, args...)
				return err
			})
			state := ReadSQLState(err)
			if refusal := state.PgError(); landed > 0 && state.Is(pgerrcode.UniqueViolation, pgerrcode.CheckViolation) &&
				refusal.ConstraintName != "" && refusal.SchemaName == table.schema && refusal.TableName == table.relname {
				logf("seed: %s drops its row %d, which the constraint %s refuses once an earlier row of the table has landed: %v",
					table.name, ordinal, refusal.ConstraintName, err)
				continue
			}
			if err != nil {
				return err
			}
			landed++
		}
		ordinal = 0
		return nil
	})
	if err == nil {
		if landed == 1 {
			logf("seed: %s is left with the one row the seed wrote into it: it is compared on that row alone, with no null row for its nullable columns", table.name)
		}
		return nil
	}
	at := "at its commit"
	if ordinal > 0 {
		at = fmt.Sprintf("in its row %d", ordinal)
	}
	var refusal *pgconn.PgError
	if errors.As(err, &refusal) {
		named := ""
		if refusal.ConstraintName != "" {
			named += "; the constraint is " + refusal.ConstraintName
		}
		if refusal.Where != "" {
			named += "; where: " + strings.ReplaceAll(refusal.Where, "\n", "; ")
		}
		return fmt.Errorf("%s refuses the seed %s: %w%s", table.name, at, err, named)
	}
	return fmt.Errorf("%s refuses the seed %s: %w", table.name, at, err)
}

func parentKeys(ctx context.Context, conn *pgx.Conn, key seedForeignKey) ([][]string, error) {
	texts := make([]string, len(key.parentColumns))
	set := make([]string, len(key.parentColumns))
	for i, column := range key.parentColumns {
		quoted := pgx.Identifier{column}.Sanitize()
		texts[i] = quoted + "::text"
		set[i] = quoted + " is not null"
	}
	read, err := conn.Query(ctx, "select array["+strings.Join(texts, ", ")+"] from "+key.parent+
		" where "+strings.Join(set, " and ")+" order by 1 limit 2")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(read, pgx.RowTo[[]string])
}

func seedInsert(table *seedTable, row map[string]string, ordinal int, parentRows map[string][][]string) (string, []any, error) {
	var columns, values []string
	var args []any
	value := func(column seedColumn, text string) {
		args = append(args, text)
		columns = append(columns, pgx.Identifier{column.name}.Sanitize())
		values = append(values, fmt.Sprintf("$%d::text::%s", len(args), column.sqlType))
	}
	for _, column := range table.columns {
		if literal, ok := seedEntryValue(table.name, column.name, row); ok {
			columns = append(columns, pgx.Identifier{column.name}.Sanitize())
			values = append(values, literal)
			continue
		}
		if column.filled || (!column.notNull && ordinal > 1) {
			continue
		}
		key, ok := seedKeyOf(table, column.name)
		if ok && key.parent == table.name {
			if column.notNull {
				return "", nil, fmt.Errorf("its key %s refers to the table itself through the NOT NULL column %s: give the table an entry in applyOrderSeedValues whose rows set it",
					key.name, column.name)
			}
			continue
		}
		if ok {
			parents := parentRows[key.name]
			if len(parents) == 0 {
				if column.notNull {
					return "", nil, fmt.Errorf("its key %s needs a row of %s, which holds none", key.name, key.parent)
				}
				continue
			}
			value(column, parents[min(ordinal, len(parents))-1][slices.Index(key.columns, column.name)])
			continue
		}
		if len(column.listed) > 0 {
			value(column, column.listed[0])
			continue
		}
		text, err := seedTypeValue(table.name, column, ordinal)
		if err != nil {
			return "", nil, err
		}
		value(column, text)
	}
	if len(columns) == 0 {
		return "insert into " + table.name + " default values", nil, nil
	}
	return "insert into " + table.name + " (" + strings.Join(columns, ", ") + ") values (" + strings.Join(values, ", ") + ")", args, nil
}

func seedKeyOf(table *seedTable, column string) (seedForeignKey, bool) {
	for _, key := range table.keys {
		if slices.Contains(key.columns, column) {
			return key, true
		}
	}
	return seedForeignKey{}, false
}

func seedTypeValue(table string, column seedColumn, ordinal int) (string, error) {
	text := fmt.Sprintf("%s.%s %d", table, column.name, ordinal)
	if column.category == "A" {
		return "{}", nil
	}
	switch column.typeName {
	case "int2", "int4", "int8", "numeric", "float4", "float8":
		return strconv.Itoa(ordinal), nil
	case "text", "varchar", "bpchar", "bytea", "tsvector":
		if runes := []rune(text); column.maxLength > 0 && len(runes) > column.maxLength {
			text = string(runes[:column.maxLength])
		}
		return text, nil
	case "bool":
		return strconv.FormatBool(ordinal%2 == 1), nil
	case "uuid":
		sum := md5.Sum([]byte(text))
		return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16]), nil
	case "timestamptz", "timestamp":
		return seedEpoch.AddDate(0, 0, ordinal).Format("2006-01-02 15:04:05-07:00"), nil
	case "date":
		return seedEpoch.AddDate(0, 0, ordinal).Format(time.DateOnly), nil
	case "jsonb", "json":
		return fmt.Sprintf(`{"seed": %d}`, ordinal), nil
	case "vector", "halfvec":
		if column.typmod <= 0 {
			return "", fmt.Errorf("%s.%s is a vector with no width, which the seed cannot fill with zeros: give it an entry in applyOrderSeedValues", table, column.name)
		}
		return "[" + strings.TrimSuffix(strings.Repeat("0,", column.typmod), ",") + "]", nil
	}
	return "", fmt.Errorf("%s.%s is of type %s, which the seed has no value for: give the column an entry in applyOrderSeedValues", table, column.name, column.sqlType)
}

func seedStatements(statements ...string) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error { return applyStatements(ctx, conn, statements) }
}

func craftedSet(files map[string]string, more ...map[string]string) fstest.MapFS {
	set := fstest.MapFS{}
	for _, group := range append([]map[string]string{files}, more...) {
		for name, text := range group {
			set["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
		}
	}
	return set
}

func requirePairs(t *testing.T, result applyOrderResult, want ...[2]string) {
	t.Helper()
	var got [][2]string
	for _, pair := range result.pairs {
		got = append(got, [2]string{pair.added.Name, pair.base.Name})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the comparison found the pairs %q, want %q", got, want)
	}
}

func requireDifferenceNames(t *testing.T, result applyOrderResult, want ...string) {
	t.Helper()
	if result.difference == "" {
		t.Fatal("the comparison found no difference between the two orders, want one")
	}
	t.Logf("the comparison's difference: %s", result.difference)
	for _, text := range want {
		if !strings.Contains(result.difference, text) {
			t.Errorf("the difference does not name %q:\n%s", text, result.difference)
		}
	}
}

func seedProbe(t *testing.T, statements ...string) (*Store, []string, error) {
	t.Helper()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to seed the database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := applyStatements(ctx, conn, statements); err != nil {
		t.Fatalf("create the crafted tables: %v", err)
	}
	var lines []string
	seeded := seedEveryTable(func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		lines = append(lines, line)
		t.Log(line)
	})(ctx, conn)
	return store, lines, seeded
}

func requireSeedRows(t *testing.T, store *Store, want map[string]int) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(want)) {
		var rows int
		if err := store.Pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		if rows != want[table] {
			t.Errorf("%s holds %d rows, want %d", table, rows, want[table])
		}
	}
}

func requireSeedError(t *testing.T, seeded error, want ...string) {
	t.Helper()
	if seeded == nil {
		t.Errorf("the seed answers no error, want one that names %q", want)
		return
	}
	t.Logf("the seed's error: %v", seeded)
	for _, text := range want {
		if !strings.Contains(seeded.Error(), text) {
			t.Errorf("the seed's error does not name %q:\n%v", text, seeded)
		}
	}
}

func requireSeedLine(t *testing.T, lines []string, want ...string) {
	t.Helper()
	for _, line := range lines {
		if !slices.ContainsFunc(want, func(text string) bool { return !strings.Contains(line, text) }) {
			return
		}
	}
	t.Errorf("no line of the seed's log holds each of %q; it logged:\n%s", want, strings.Join(lines, "\n"))
}

func requireNoSeedLine(t *testing.T, lines []string, text string) {
	t.Helper()
	for _, line := range lines {
		if strings.Contains(line, text) {
			t.Errorf("the seed's log names %q: %s", text, line)
		}
	}
}

// The seed of the real set writes at least one row into every table of the head's schema but
// schema_migrations, so a reordered migration of a pull request meets rows in each table it reads
// or writes: an empty table hides an order difference, an `insert … select` from it among them.
// The test fails naming each table the seed leaves with no row, with the constraint, trigger or
// type that refused it. A table that already holds rows when the seed reaches it, rows its
// migration or a trigger wrote, needs no entry in applyOrderSeedValues, nor does a text column
// whose own check lists the values it allows, which the seed reads (checkListed), nor a later row that
// the table's own unique or check constraint refuses, which the seed drops; a pull request whose
// table, constraint, trigger or column type refuses any other row, and so leaves a table with no
// row, adds its entry (seedEveryTable, seedRows). The crafted rows hold the seed to its
// rules on tables of their own, each in an empty database and named by no entry, so each refusal
// comes from the crafted tables themselves.
func TestTheApplyOrderSeedWritesRowsIntoEveryTable(t *testing.T) {
	t.Parallel()
	t.Run("the real set", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openMigratedTestStore(t, latestVersion)
		conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect to seed the database: %v", err)
		}
		seeded := seedEveryTable(t.Logf)(ctx, conn)
		_ = conn.Close(ctx)
		if seeded != nil {
			t.Errorf("the seed refuses:\n%v", seeded)
		}
		digests, tables, err := rowDigests(ctx, store.Pool, nil)
		if err != nil {
			t.Fatalf("count the rows of each table: %v", err)
		}
		requireEveryTable(t, ctx, store.Pool, tables)
		var empty []string
		for _, table := range tables {
			if table != versionTable && digests[table].rows == 0 {
				empty = append(empty, table)
			}
		}
		if len(empty) > 0 {
			t.Errorf("the seed leaves %d of the %d tables but %s with no row: %s", len(empty), len(tables)-1, versionTable, strings.Join(empty, ", "))
		}
		t.Logf("the seed wrote rows into %d tables", len(tables)-1-len(empty))
	})

	t.Run("a table its migration fills passes with no entry", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_filled (singleton boolean primary key default true check (singleton), migration_xid xid8 not null)",
			"insert into seed_probe_filled (migration_xid) values (pg_current_xact_id())")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_filled": 1})
		requireSeedLine(t, lines, "seed: seed_probe_filled already holds 1 row(s)", "the seed writes it none")
	})

	t.Run("a second row that a unique constraint refuses is dropped", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_singleton (singleton boolean primary key default true check (singleton), note text not null)")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_singleton": 1})
		requireSeedLine(t, lines, "seed: seed_probe_singleton drops its row 2,", "the constraint seed_probe_singleton_pkey", "(SQLSTATE "+pgerrcode.UniqueViolation+")")
		requireSeedLine(t, lines, "seed: seed_probe_singleton is left with the one row the seed wrote into it",
			"compared on that row alone, with no null row for its nullable columns")
	})

	t.Run("a second row that a check constraint refuses is dropped", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t, "create table seed_probe_check (id smallint primary key check (id = 1), note text not null)")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_check": 1})
		requireSeedLine(t, lines, "seed: seed_probe_check drops its row 2,", "the constraint seed_probe_check_id_check", "(SQLSTATE "+pgerrcode.CheckViolation+")")
		requireSeedLine(t, lines, "seed: seed_probe_check is left with the one row the seed wrote into it")
	})

	t.Run("a first row that a check constraint refuses fails the table naming the constraint", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t, "create table seed_probe_first_check (n integer not null check (n < 0))")
		requireSeedError(t, seeded, "seed_probe_first_check holds no row after the seed: seed_probe_first_check refuses the seed in its row 1: ",
			"the constraint is seed_probe_first_check_n_check")
		requireSeedRows(t, store, map[string]int{"seed_probe_first_check": 0})
		requireNoSeedLine(t, lines, "seed_probe_first_check drops")
	})

	t.Run("a text column whose check lists its values takes the first of them with no entry", func(t *testing.T) {
		t.Parallel()
		store, _, seeded := seedProbe(t, `create table seed_probe_listed (
			state text not null check (state in ('waiting', 'done')),
			kind varchar(16) not null check (kind in ('short', 'long')),
			width varchar(4) not null check (width in ('impossible', 'seed')),
			mode text not null check (mode = 'only'),
			"rate'code'raw" text not null check ("rate'code'raw" in ('good')),
			level text not null check (level in ('low', 'mid', 'high')) check (level in ('top', 'high', 'mid')),
			note text not null check (note in ('it''s', 'its')))`)
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		read, err := store.Pool.Query(context.Background(), `select array[state, kind, width, mode, "rate'code'raw", level, note] from seed_probe_listed`)
		if err != nil {
			t.Fatalf("read the seeded rows: %v", err)
		}
		rows, err := pgx.CollectRows(read, pgx.RowTo[[]string])
		if err != nil {
			t.Fatalf("read the seeded rows: %v", err)
		}
		want := []string{"waiting", "short", "seed", "only", "good", "mid", "it's"}
		if len(rows) != 2 || !slices.Equal(rows[0], want) || !slices.Equal(rows[1], want) {
			t.Errorf("the seed wrote %q, want two rows of %q", rows, want)
		}
	})

	t.Run("a list check on a column that is not text is not read", func(t *testing.T) {
		t.Parallel()
		store, _, seeded := seedProbe(t, "create table seed_probe_listed_numeric (code numeric(2,0) not null check (code::text in ('2', '1.00')))")
		requireSeedError(t, seeded, "seed_probe_listed_numeric refuses the seed in its row 1: ", "the constraint is seed_probe_listed_numeric_code_check")
		requireSeedRows(t, store, map[string]int{"seed_probe_listed_numeric": 0})
	})

	for _, refused := range []struct {
		reason, table string
		statements    []string
		rows          map[string]int
		refusal       []string
	}{
		{
			reason: "a null in a NOT NULL column", table: "seed_probe_null",
			statements: []string{
				"create sequence seed_probe_null_n",
				"create table seed_probe_null (n integer not null default nullif(nextval('seed_probe_null_n'), 2), note text not null)",
			},
			rows:    map[string]int{"seed_probe_null": 0},
			refusal: []string{`null value in column "n"`, "(SQLSTATE " + pgerrcode.NotNullViolation + ")"},
		},
		{
			reason: "a foreign key", table: "seed_probe_fk_child",
			statements: []string{
				"create table seed_probe_fk_parent (id integer primary key)",
				"create sequence seed_probe_fk_child_parent_id increment by 2",
				"create table seed_probe_fk_child (parent_id integer not null default nextval('seed_probe_fk_child_parent_id') references seed_probe_fk_parent (id))",
			},
			rows:    map[string]int{"seed_probe_fk_parent": 2, "seed_probe_fk_child": 0},
			refusal: []string{"(SQLSTATE " + pgerrcode.ForeignKeyViolation + ")", "the constraint is seed_probe_fk_child_parent_id_fkey"},
		},
		{
			reason: "a trigger that raises", table: "seed_probe_raise",
			statements: []string{
				"create table seed_probe_raise (n integer not null)",
				`create function seed_probe_raise_one_row() returns trigger language plpgsql as $$
				begin
					if exists (select from seed_probe_raise) then
						raise exception 'seed_probe_raise takes one row';
					end if;
					return new;
				end
				$$`,
				"create trigger seed_probe_raise_one_row before insert on seed_probe_raise for each row execute function seed_probe_raise_one_row()",
			},
			rows:    map[string]int{"seed_probe_raise": 0},
			refusal: []string{"seed_probe_raise takes one row (SQLSTATE " + pgerrcode.RaiseException + ")"},
		},
		{
			reason: "a trigger that raises a check violation", table: "seed_probe_raise_check",
			statements: []string{
				"create table seed_probe_raise_check (n integer not null)",
				`create function seed_probe_raise_check_one_row() returns trigger language plpgsql as $$
				begin
					if exists (select from seed_probe_raise_check) then
						raise exception 'seed_probe_raise_check takes one row' using errcode = 'check_violation';
					end if;
					return new;
				end
				$$`,
				"create trigger seed_probe_raise_check_one_row before insert on seed_probe_raise_check for each row execute function seed_probe_raise_check_one_row()",
			},
			rows:    map[string]int{"seed_probe_raise_check": 0},
			refusal: []string{"seed_probe_raise_check takes one row (SQLSTATE " + pgerrcode.CheckViolation + ")"},
		},
		{
			reason: "a trigger's insert that another table's key refuses", table: "seed_probe_other_b_source",
			statements: []string{
				"create table seed_probe_other_a_target (id integer primary key)",
				"create table seed_probe_other_b_source (n integer not null)",
				`create function seed_probe_other_b_source_fills_a() returns trigger language plpgsql as $$
				begin
					insert into seed_probe_other_a_target (id) values (1);
					return new;
				end
				$$`,
				"create trigger seed_probe_other_b_source_fills_a after insert on seed_probe_other_b_source for each row execute function seed_probe_other_b_source_fills_a()",
			},
			rows:    map[string]int{"seed_probe_other_b_source": 0, "seed_probe_other_a_target": 2},
			refusal: []string{"(SQLSTATE " + pgerrcode.UniqueViolation + ")", "the constraint is seed_probe_other_a_target_pkey"},
		},
		{
			reason: "a trigger's insert that the key of a table of its name in another schema refuses", table: "seed_probe_twin",
			statements: []string{
				"create schema seed_probe_twin_other",
				"create table seed_probe_twin_other.seed_probe_twin (id integer primary key)",
				"create table seed_probe_twin (n integer not null)",
				`create function seed_probe_twin_fills_other() returns trigger language plpgsql as $$
				begin
					insert into seed_probe_twin_other.seed_probe_twin (id) values (1);
					return new;
				end
				$$`,
				"create trigger seed_probe_twin_fills_other after insert on seed_probe_twin for each row execute function seed_probe_twin_fills_other()",
			},
			rows:    map[string]int{"seed_probe_twin": 0, "seed_probe_twin_other.seed_probe_twin": 2},
			refusal: []string{"(SQLSTATE " + pgerrcode.UniqueViolation + ")", "the constraint is seed_probe_twin_pkey"},
		},
	} {
		t.Run("a second row refused by "+refused.reason+" fails the table", func(t *testing.T) {
			t.Parallel()
			store, lines, seeded := seedProbe(t, refused.statements...)
			requireSeedError(t, seeded, append([]string{refused.table + " holds no row after the seed: " + refused.table + " refuses the seed in its row 2: "},
				refused.refusal...)...)
			requireSeedRows(t, store, refused.rows)
			requireSeedLine(t, lines, "seed: "+refused.table+" refuses the seed in its row 2: ")
			requireNoSeedLine(t, lines, refused.table+" drops")
		})
	}

	t.Run("a trigger's raise that names its own table but no constraint is not dropped", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_named_raise (n integer not null)",
			`create function seed_probe_named_raise_one_row() returns trigger language plpgsql as $$
			begin
				if exists (select from seed_probe_named_raise) then
					raise exception 'seed_probe_named_raise takes one row'
						using errcode = 'unique_violation', schema = TG_TABLE_SCHEMA, table = TG_TABLE_NAME;
				end if;
				return new;
			end
			$$`,
			"create trigger seed_probe_named_raise_one_row before insert on seed_probe_named_raise for each row execute function seed_probe_named_raise_one_row()")
		requireSeedError(t, seeded, "seed_probe_named_raise holds no row after the seed: seed_probe_named_raise refuses the seed in its row 2: ",
			"seed_probe_named_raise takes one row (SQLSTATE "+pgerrcode.UniqueViolation+")")
		requireSeedRows(t, store, map[string]int{"seed_probe_named_raise": 0})
		requireNoSeedLine(t, lines, "seed_probe_named_raise drops")
	})

	t.Run("a deferred constraint trigger's refusal is not dropped", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_deferred (n integer not null)",
			`create function seed_probe_deferred_one_row() returns trigger language plpgsql as $$
			begin
				if (select count(*) from seed_probe_deferred) > 1 then
					raise exception 'seed_probe_deferred takes one row' using errcode = 'unique_violation';
				end if;
				return null;
			end
			$$`,
			"create constraint trigger seed_probe_deferred_one_row after insert on seed_probe_deferred deferrable initially deferred for each row execute function seed_probe_deferred_one_row()")
		requireSeedError(t, seeded, "seed_probe_deferred holds no row after the seed: seed_probe_deferred refuses the seed at its commit", "(SQLSTATE "+pgerrcode.UniqueViolation+")")
		requireSeedRows(t, store, map[string]int{"seed_probe_deferred": 0})
		requireNoSeedLine(t, lines, "seed_probe_deferred drops")
	})

	t.Run("an empty table with a column of a type the seed does not know still fails", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t, "create table seed_probe_unknown (at point not null)")
		requireSeedError(t, seeded, "seed_probe_unknown holds no row after the seed: seed_probe_unknown refuses the seed in its row 1: ",
			"seed_probe_unknown.at is of type point")
		requireSeedRows(t, store, map[string]int{"seed_probe_unknown": 0})
		requireSeedLine(t, lines, "seed: seed_probe_unknown refuses the seed in its row 1: ", "of type point")
	})

	t.Run("a trigger's table and the parent it needs are written before the table its trigger fills", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_order_a_filled (n integer not null)",
			"create table seed_probe_order_b_parent (id integer primary key)",
			"create table seed_probe_order_c_source (parent_id integer not null references seed_probe_order_b_parent (id))",
			`create function seed_probe_order_c_source_fills_a() returns trigger language plpgsql as $$
			begin
				insert into seed_probe_order_a_filled (n) values (new.parent_id);
				return new;
			end
			$$`,
			"create trigger seed_probe_order_c_source_fills_a after insert on seed_probe_order_c_source for each row execute function seed_probe_order_c_source_fills_a()")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_order_a_filled": 2, "seed_probe_order_b_parent": 2, "seed_probe_order_c_source": 2})
		requireSeedLine(t, lines, "seed: seed_probe_order_a_filled already holds 2 row(s)")
	})

	t.Run("a filled table's internal foreign-key trigger does not move it first", func(t *testing.T) {
		t.Parallel()
		store, _, seeded := seedProbe(t,
			"create table seed_probe_it_a_parent (id integer primary key)",
			"create table seed_probe_it_b_filled (parent_id integer not null references seed_probe_it_a_parent (id))",
			"create table seed_probe_it_c_source (parent_id integer not null references seed_probe_it_a_parent (id))",
			`create function seed_probe_it_c_source_fills_b() returns trigger language plpgsql as $$
			begin
				insert into seed_probe_it_b_filled (parent_id) values (new.parent_id);
				return new;
			end
			$$`,
			"create trigger seed_probe_it_c_source_fills_b after insert on seed_probe_it_c_source for each row execute function seed_probe_it_c_source_fills_b()")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_it_a_parent": 2, "seed_probe_it_b_filled": 2, "seed_probe_it_c_source": 2})
	})

	t.Run("a ready trigger's table is written before a table another trigger's table needs", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_tier_a_filled (id integer primary key)",
			"create table seed_probe_tier_b_source (n integer not null)",
			`create function seed_probe_tier_b_source_fills_a() returns trigger language plpgsql as $$
			begin
				insert into seed_probe_tier_a_filled (id) values (new.n + 10);
				return new;
			end
			$$`,
			"create trigger seed_probe_tier_b_source_fills_a after insert on seed_probe_tier_b_source for each row execute function seed_probe_tier_b_source_fills_a()",
			"create table seed_probe_tier_c_child (filled_id integer not null references seed_probe_tier_a_filled (id))",
			`create function seed_probe_tier_c_child_keep() returns trigger language plpgsql as $$
			begin
				return new;
			end
			$$`,
			"create trigger seed_probe_tier_c_child_keep before insert on seed_probe_tier_c_child for each row execute function seed_probe_tier_c_child_keep()")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_tier_a_filled": 2, "seed_probe_tier_b_source": 2, "seed_probe_tier_c_child": 2})
		requireSeedLine(t, lines, "seed: seed_probe_tier_a_filled already holds 2 row(s)")
	})

	t.Run("a filled table's update trigger does not move it first", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_upd_a_filled (n integer not null)",
			`create function seed_probe_upd_a_filled_keep() returns trigger language plpgsql as $$
			begin
				return new;
			end
			$$`,
			"create trigger seed_probe_upd_a_filled_keep before update on seed_probe_upd_a_filled for each row execute function seed_probe_upd_a_filled_keep()",
			"create table seed_probe_upd_b_source (n integer not null)",
			`create function seed_probe_upd_b_source_fills_a() returns trigger language plpgsql as $$
			begin
				insert into seed_probe_upd_a_filled (n) values (new.n);
				return new;
			end
			$$`,
			"create trigger seed_probe_upd_b_source_fills_a after insert on seed_probe_upd_b_source for each row execute function seed_probe_upd_b_source_fills_a()")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_upd_a_filled": 2, "seed_probe_upd_b_source": 2})
		requireSeedLine(t, lines, "seed: seed_probe_upd_a_filled already holds 2 row(s)")
	})

	t.Run("a table refused when the seed reaches it and filled by a later table's trigger passes", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t,
			"create table seed_probe_late_a_filled (migration_xid xid8 not null)",
			`create function seed_probe_late_a_filled_keep() returns trigger language plpgsql as $$
			begin
				return new;
			end
			$$`,
			"create trigger seed_probe_late_a_filled_keep before insert on seed_probe_late_a_filled for each row execute function seed_probe_late_a_filled_keep()",
			"create table seed_probe_late_b_source (n integer not null)",
			`create function seed_probe_late_b_source_fills_a() returns trigger language plpgsql as $$
			begin
				insert into seed_probe_late_a_filled (migration_xid) values (pg_current_xact_id());
				return new;
			end
			$$`,
			"create trigger seed_probe_late_b_source_fills_a after insert on seed_probe_late_b_source for each row execute function seed_probe_late_b_source_fills_a()")
		if seeded != nil {
			t.Errorf("the seed refuses: %v", seeded)
		}
		requireSeedRows(t, store, map[string]int{"seed_probe_late_a_filled": 2, "seed_probe_late_b_source": 2})
		requireSeedLine(t, lines, "seed: seed_probe_late_a_filled refuses the seed in its row 1: ", "of type xid8",
			"judged on its rows once every table is written")
	})
}

// The base the run's tree lands onto and the run's head agree in both orders over the seed's rows.
// The base is DISPATCH_MIGRATION_BASE where a caller sets it, else the change base's migrations
// that @dispatch_migrations_base holds (changeBaseMigrations). The head is DISPATCH_MIGRATION_HEAD
// where set, else the migrations this binary embeds, the tree the run tests. A commit either
// variable names is read with git from the real checkout, not Bazel's runfiles tree. Bazel passes
// neither, so its run reads declared inputs alone and its key holds the two sets, not the base's
// commit id.
func TestTheAddedAndMergedMigrationsAgreeInBothOrders(t *testing.T) {
	t.Parallel()
	migrationsAt := func(which, revision string, historical bool) (fs.FS, string) {
		root := testbaseline.Git(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
		commit := testbaseline.Git(t, root, "rev-parse", "--verify", revision+"^{commit}")
		files, err := gitfs.Read(root, commit, applyOrderPackage+"/migrations")
		if err != nil {
			t.Fatalf("read the %s's migrations: %v", which, err)
		}
		if historical {
			dropCensusCompanions(files)
		}
		set, err := fs.Sub(files, applyOrderPackage)
		if err != nil {
			t.Fatalf("serve the %s's migrations as migrations/: %v", which, err)
		}
		return set, commit + ", read with git"
	}
	var baseSet fs.FS
	var base string
	if revision := os.Getenv("DISPATCH_MIGRATION_BASE"); revision != "" {
		baseSet, base = migrationsAt("base", revision, true)
	} else {
		baseSet, base = changeBaseMigrations(t)
	}
	headSet, head := fs.FS(migrationFiles), "the migrations this binary embeds"
	if revision := os.Getenv("DISPATCH_MIGRATION_HEAD"); revision != "" {
		headSet, head = migrationsAt("head", revision, false)
	}
	t.Logf("apply order: base %s (%s); head %s (%s)", base, migrationSetDigest(t, baseSet), head, migrationSetDigest(t, headSet))
	result := compareApplyOrders(t, context.Background(), baseSet, headSet, seedEveryTable(t.Logf), nil)
	if result.difference != "" {
		t.Error(result.difference)
	}
}

const applyOrderPackage = "packages/envoy/internal/dispatch/store"

func migrationSetDigest(t *testing.T, set fs.FS) string {
	t.Helper()
	entries, err := fs.ReadDir(set, "migrations")
	if err != nil {
		t.Fatalf("list the migrations whose digest the log names: %v", err)
	}
	var lines strings.Builder
	for _, entry := range entries {
		data, err := fs.ReadFile(set, "migrations/"+entry.Name())
		if err != nil {
			t.Fatalf("read migration %s for its digest: %v", entry.Name(), err)
		}
		fmt.Fprintf(&lines, "%x  %s\n", sha256.Sum256(data), entry.Name())
	}
	return fmt.Sprintf("%d files, sha256 %x", len(entries), sha256.Sum256([]byte(lines.String())))
}

func dropCensusCompanions(files fstest.MapFS) {
	for name := range files {
		if strings.HasSuffix(name, ".census.sql") {
			delete(files, name)
		}
	}
}

func changeBaseMigrations(t *testing.T) (fs.FS, string) {
	t.Helper()
	const noBase = "the run names no change base: give bazel test LEGION_BASE_SHA=<commit>, or go test DISPATCH_MIGRATION_BASE=<commit>, the base the run's tree lands onto (in a checkout, git merge-base HEAD origin/main)"
	rel, root := os.Getenv("DISPATCH_MIGRATION_BASE_STATE"), cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case rel == "":
		testdb.SkipOutsideCI(t, "DISPATCH_MIGRATION_BASE_STATE is unset: %s", noBase)
	case !filepath.IsLocal(filepath.FromSlash(rel)):
		t.Fatalf("DISPATCH_MIGRATION_BASE_STATE must name a relative path inside the test's runfiles, got %q", rel)
	case root == "":
		t.Fatalf("DISPATCH_MIGRATION_BASE_STATE is set, but neither RUNFILES_DIR nor TEST_SRCDIR is set")
	}
	stateFile := filepath.Join(root, filepath.FromSlash(rel))
	text, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read @dispatch_migrations_base's state: %v", err)
	}
	switch state := strings.TrimSpace(string(text)); state {
	case "base":
	case "none", "unset":
		testdb.SkipOutsideCI(t, "@dispatch_migrations_base's state is %s: %s", state, noBase)
	default:
		t.Fatalf("@dispatch_migrations_base's state is %q, none of base, none and unset", state)
	}
	dir := filepath.Join(filepath.Dir(stateFile), "files", filepath.FromSlash(applyOrderPackage), "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the change base's migrations: %v", err)
	}
	files := fstest.MapFS{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read the change base's migration %s: %v", entry.Name(), err)
		}
		files["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	dropCensusCompanions(files)
	return files, "the change base's migrations in @dispatch_migrations_base"
}

// TestTheApplyOrderTestPrioritizesNewerMergedMigrations checks the order across multiple additions.
func TestTheApplyOrderTestPrioritizesNewerMergedMigrations(t *testing.T) {
	t.Parallel()
	base := []pgmigrate.Migration{{Version: 3, Name: "older"}, {Version: 5, Name: "newer"}}
	head := []pgmigrate.Migration{{Version: 1, Name: "first"}, {Version: 2, Name: "second"}, base[0], base[1]}
	pairs, _, err := applyOrderPairs(base, head)
	if err != nil {
		t.Fatal(err)
	}
	requirePairs(t, applyOrderResult{pairs: pairs},
		[2]string{"first", "newer"}, [2]string{"second", "newer"},
		[2]string{"first", "older"}, [2]string{"second", "older"})
}

// The divergent pair of the spec: the base creates t (n) and doubles n at a higher version, and
// the head adds n + 1 at a lower one, over the seeded row n = 1. A deployed database doubles first
// and leaves 3, a fresh one adds first and leaves 4. The comparison finds the one pair, and its
// difference names both files, the table and both rows. The table is created empty and the row
// is the seed's own, so a comparison that skipped the seed would find both orders empty.
func TestTheApplyOrderTestFindsADivergentPair(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":      "create table t (n integer not null)",
		"0003_double.up.sql": "update t set n = 2 * n",
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_increment.up.sql": "update t set n = n + 1"}),
		seedStatements("insert into t (n) values (1)"), nil)
	requirePairs(t, result, [2]string{"0002_increment.up.sql", "0003_double.up.sql"})
	requireDifferenceNames(t, result, "0002_increment.up.sql", "0003_double.up.sql",
		"t: row 1 of its rows in the order of their text is (3) in the deployed order and (4) in the fresh order")
}

// A commuting pair, n + 1 added below the base's n + 2, leaves 4 in both orders: the comparison
// finds the one pair and no difference.
func TestTheApplyOrderTestPassesACommutingPair(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":   "create table t (n integer not null)",
		"0003_two.up.sql": "update t set n = n + 2",
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_one.up.sql": "update t set n = n + 1"}),
		seedStatements("insert into t (n) values (1)"), nil)
	requirePairs(t, result, [2]string{"0002_one.up.sql", "0003_two.up.sql"})
	if result.difference != "" {
		t.Errorf("the commuting pair differs in its two orders: %s", result.difference)
	}
}

// What the runner records of each migration is left out: one order applied to two clones of one
// seeded database records each migration at another time (applied_at), and PostgreSQL 18's pg_dump
// with no --restrict-key draws another key for each dump, yet the comparison finds the two
// databases equal. The control reads both differences, so the test shows the comparison leaves
// them out rather than finding none to leave.
func TestTheApplyOrderTestLeavesOutTheBookkeeping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := craftedSet(map[string]string{
		"0001_t.up.sql":   "create table t (n integer not null)",
		"0002_one.up.sql": "update t set n = n + 1",
	})
	admin := adminDatabaseURL(t)
	seeded := seededDatabase(t, ctx, migrationSubset(t, set, func(version int) bool { return version < 2 }),
		seedStatements("insert into t (n) values (1)"))
	first := openTemplateCopy(t, admin, seeded)
	second := openTemplateCopy(t, admin, seeded)
	for _, store := range []*Store{first, second} {
		if err := store.migrate(ctx, set); err != nil {
			t.Fatalf("apply the set: %v", err)
		}
	}

	appliedAt := func(store *Store) time.Time {
		var at time.Time
		if err := store.Pool.QueryRow(ctx, "select applied_at from schema_migrations where version = 2").Scan(&at); err != nil {
			t.Fatalf("read when 0002 was applied: %v", err)
		}
		return at
	}
	if one, other := appliedAt(first), appliedAt(second); one.Equal(other) {
		t.Fatalf("both clones recorded 0002 at %s, so the test shows no applied_at left out", one)
	}
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH, and this test dumps each schema with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	unrestricted := func(store *Store) string {
		dump, err := dbcompare.Client(ctx, dbcompare.Command{
			Program:     "pg_dump",
			Shown:       "--schema-only with no --restrict-key",
			DatabaseURL: store.Pool.Config().ConnString(),
			Args:        []string{"--schema-only"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return dump
	}
	if unrestricted(first) == unrestricted(second) {
		t.Fatal("pg_dump with no --restrict-key wrote two equal dumps, so the test shows no restrict key left out")
	}

	if difference := applyOrderDifference(t, ctx, first, second, nil); difference.summary != "" {
		t.Errorf("one order applied twice differs: %s", difference.summary)
	}
}

// Each order's applied_checksum is held to the text that order applied, not to the other order's.
// The head adds 0002 below the base's 0003 and holds a prose-only edit of 0003, a changed comment
// with its replaces line naming the base's file, as the pre-merge check's statement rule allows: a
// deployed database applied the base's text of 0003 and a fresh one applies the head's, so the two
// record one identity and two applied checksums, each its own text's, and the comparison passes. A
// wrong applied_checksum written into the clones of one order once they are migrated fails the
// comparison, naming that order, the version, the file and both checksums, and not the other
// order.
func TestTheApplyOrderTestChecksEachAppliedChecksumAgainstItsOwnText(t *testing.T) {
	t.Parallel()
	const baseText = "-- Adds two to each n.\nupdate t set n = n + 2"
	base := map[string]string{
		"0001_t.up.sql":   "create table t (n integer not null)",
		"0003_two.up.sql": baseText,
	}
	baseChecksum := pgmigrate.Checksum([]byte(baseText))
	headText := "-- Adds two to each n, after 0002 has added one.\n-- replaces: 0003_two.up.sql sha256:" + baseChecksum + "\nupdate t set n = n + 2"
	headChecksum := pgmigrate.Checksum([]byte(headText))
	head := map[string]string{"0002_one.up.sql": "update t set n = n + 1", "0003_two.up.sql": headText}
	compare := func(t *testing.T, hook afterApply) applyOrderResult {
		t.Helper()
		result := compareApplyOrders(t, context.Background(), craftedSet(base), craftedSet(base, head),
			seedStatements("insert into t (n) values (1)"), hook)
		requirePairs(t, result, [2]string{"0002_one.up.sql", "0003_two.up.sql"})
		return result
	}

	t.Run("each order's own text passes", func(t *testing.T) {
		t.Parallel()
		recorded := map[string][]string{}
		result := compare(t, func(ctx context.Context, order string, store *Store) error {
			var checksum string
			if err := store.Pool.QueryRow(ctx, "select applied_checksum from schema_migrations where version = 3").Scan(&checksum); err != nil {
				return err
			}
			recorded[order] = append(recorded[order], checksum)
			return nil
		})
		if want := (map[string][]string{"deployed": {baseChecksum, baseChecksum}, "fresh": {headChecksum}}); !maps.EqualFunc(recorded, want, slices.Equal) {
			t.Errorf("the clones record the applied checksums %v for 0003, want the base's text's (%s) in the deployed order and the head's (%s) in the fresh one",
				recorded, baseChecksum, headChecksum)
		}
		if result.difference != "" {
			t.Errorf("the two orders of a prose-only edit differ: %s", result.difference)
		}
	})
	wrong := strings.Repeat("0", 64)
	for order, right := range map[string]string{"deployed": baseChecksum, "fresh": headChecksum} {
		t.Run("a wrong applied_checksum in the "+order+" order fails", func(t *testing.T) {
			t.Parallel()
			result := compare(t, func(ctx context.Context, applied string, store *Store) error {
				if applied != order {
					return nil
				}
				_, err := store.Pool.Exec(ctx, "update schema_migrations set applied_checksum = $1 where version = 3", wrong)
				return err
			})
			requireDifferenceNames(t, result, "the "+order+" order's clone",
				"records version 3 with the applied_checksum "+wrong+", and the file it applied, 0003_two.up.sql, has the checksum "+right)
			for other := range map[string]bool{"deployed": true, "fresh": true} {
				if other != order && strings.Contains(result.difference, "the "+other+" order's clone") {
					t.Errorf("the difference names the %s order, whose applied checksums are its texts':\n%s", other, result.difference)
				}
			}
		})
	}
}

// A column a migration fills with now() differs between two runs of one order, so the comparison
// reads it on whether it is null: the head adds n + 1 below the base's added column
// seen_at timestamptz not null default now(), both orders leave n = 2 and a seen_at that is set,
// and the comparison logs t.seen_at as run-varying and finds no difference.
func TestTheApplyOrderTestPassesACommutingRunVaryingPair(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":       "create table t (n integer not null)",
		"0003_seen_at.up.sql": "alter table t add column seen_at timestamptz not null default now()",
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_one.up.sql": "update t set n = n + 1"}),
		seedStatements("insert into t (n) values (1)"), nil)
	requirePairs(t, result, [2]string{"0002_one.up.sql", "0003_seen_at.up.sql"})
	if want := (runVaryingColumns{"t": {"seen_at": true}}); !maps.EqualFunc(result.varying, want, maps.Equal) {
		t.Errorf("the run-varying columns are %v, want %v", result.varying, want)
	}
	if result.difference != "" {
		t.Errorf("the commuting pair differs in its two orders: %s", result.difference)
	}
}

// A run-varying column is still compared on whether each value is null. Over the rows n = 1 and
// n = 2 with a null seen_at, the head adds `set n = 3 where n = 1` below the base's
// `set seen_at = now() where n = 1`: the deployed order sets seen_at on the row that becomes 3,
// the fresh order on no row. t.seen_at is run-varying, and the difference names both files, the
// table and the row 3, set in the deployed order and null in the fresh one.
func TestTheApplyOrderTestComparesARunVaryingColumnOnNull(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":       "create table t (n integer, seen_at timestamptz)",
		"0003_seen_at.up.sql": "update t set seen_at = now() where n = 1",
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_three.up.sql": "update t set n = 3 where n = 1"}),
		seedStatements("insert into t (n, seen_at) values (1, null), (2, null)"), nil)
	requirePairs(t, result, [2]string{"0002_three.up.sql", "0003_seen_at.up.sql"})
	if want := (runVaryingColumns{"t": {"seen_at": true}}); !maps.EqualFunc(result.varying, want, maps.Equal) {
		t.Errorf("the run-varying columns are %v, want %v", result.varying, want)
	}
	requireDifferenceNames(t, result, "0002_three.up.sql", "0003_seen_at.up.sql",
		"t: row 2 of its rows in the order of their text is (3,f) in the deployed order and (3,t) in the fresh order")
}

// The pairs come from the base, not from the migrations merged since the pull request's
// divergence point. A branch that adds 20261130120828_issues_due_date can diverge from main after
// 20261201075933_graph_supertags_plan_role merged: no migration merges after it diverges, yet
// every deployed database applied the later version first. Here the base is that divergence
// point, and the comparison finds the pair.
func TestTheApplyOrderTestFindsAPairTheDivergencePointAlreadyHeld(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"20261120000000_issues.up.sql":                    "create table issues (key text primary key)",
		"20261201075933_graph_supertags_plan_role.up.sql": "create table supertags (role text not null)",
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"20261130120828_issues_due_date.up.sql": "alter table issues add column due_date date"}),
		seedStatements("insert into issues (key) values ('CORE-1')"), nil)
	requirePairs(t, result, [2]string{"20261130120828_issues_due_date.up.sql", "20261201075933_graph_supertags_plan_role.up.sql"})
	if result.difference != "" {
		t.Errorf("the pair differs in its two orders: %s", result.difference)
	}
}

// A pair whose orders leave the same rows and different schemas fails on the schema: the head
// sets t.c's default to 1 below the base's default 2, so a deployed database ends with 1 and a
// fresh one with 2, while the seeded row keeps its c. A comparison of the rows alone passes this
// pair; the difference names each side's line of the dump.
func TestTheApplyOrderTestFindsAPairWhoseOrdersLeaveDifferentSchemas(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":         "create table t (c integer)",
		"0003_default_2.up.sql": "alter table t alter column c set default 2",
		"0004_later.up.sql":     "create table later (x integer)",
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_default_1.up.sql": "alter table t alter column c set default 1"}),
		seedStatements("insert into t (c) values (0)"), nil)
	requirePairs(t, result, [2]string{"0002_default_1.up.sql", "0004_later.up.sql"},
		[2]string{"0002_default_1.up.sql", "0003_default_2.up.sql"})
	requireDifferenceNames(t, result, "the pair 0002_default_1.up.sql and 0003_default_2.up.sql",
		"\n-    c integer DEFAULT 1\n", "\n+    c integer DEFAULT 2\n")
}

// TestTheApplyOrderTestKeepsSchemaObjectIdentity distinguishes the same edit on two tables.
func TestTheApplyOrderTestKeepsSchemaObjectIdentity(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_tables.up.sql":    "create table t (c integer); create table u (c integer)",
		"0003_default_t.up.sql": "alter table t alter column c set default 2",
		"0004_default_u.up.sql": "alter table u alter column c set default 2",
	}
	head := craftedSet(base, map[string]string{
		"0002_default_both.up.sql": "alter table t alter column c set default 1; alter table u alter column c set default 1",
	})
	result := compareApplyOrders(t, t.Context(), craftedSet(base), head, seedStatements(), nil)
	requireDifferenceNames(t, result, "no pair reproduced the whole orders' difference",
		"CREATE TABLE public.t", "CREATE TABLE public.u")
}

// Where the head adds two migrations, the pair-by-pair search names the pair that diverges and
// not the one that commutes: 0002 adds to u, a table of its own, and 0003 adds to t below the
// base's 0004, which doubles t. Both pairs are found, and the difference names 0003 and 0004
// alone.
func TestTheApplyOrderTestNamesTheDivergentPairAmongTwo(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":      "create table t (n integer not null); create table u (m integer not null)",
		"0004_double.up.sql": "update t set n = 2 * n",
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{
			"0002_u.up.sql":         "update u set m = m + 1",
			"0003_increment.up.sql": "update t set n = n + 1",
		}),
		seedStatements("insert into t (n) values (1)", "insert into u (m) values (1)"), nil)
	requirePairs(t, result, [2]string{"0002_u.up.sql", "0004_double.up.sql"}, [2]string{"0003_increment.up.sql", "0004_double.up.sql"})
	requireDifferenceNames(t, result, "the pair 0003_increment.up.sql and 0004_double.up.sql",
		"t: row 1 of its rows in the order of their text is (3) in the deployed order and (4) in the fresh order")
	if strings.Contains(result.difference, "0002_u.up.sql") {
		t.Errorf("the difference names 0002_u.up.sql, which commutes:\n%s", result.difference)
	}
}

// TestTheApplyOrderTestComparesGraphFactHistory checks order within and across predicates.
func TestTheApplyOrderTestComparesGraphFactHistory(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		baseNode string
		differs  bool
	}{
		{name: "independent predicates commute", baseNode: "node-b"},
		{name: "the order of values for one predicate matters", baseNode: "node-a", differs: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			base := map[string]string{
				"0001_graph.up.sql": `create table graph_tuples (
					seq bigserial primary key, from_kind text not null, from_id text not null,
					kind text not null, to_id text not null,
					to_kind text not null default 'value', source_event bigint not null default 0
				)`,
				"0003_base_fact.up.sql": fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_id)
					values ('attribute', '%s', 'version', 'base')`, test.baseNode),
			}
			head := craftedSet(base, map[string]string{
				"0002_added_fact.up.sql": `insert into graph_tuples (from_kind, from_id, kind, to_id)
					values ('attribute', 'node-a', 'version', 'added')`,
			})
			result := compareApplyOrders(t, t.Context(), craftedSet(base), head, seedStatements(), nil)
			requirePairs(t, result, [2]string{"0002_added_fact.up.sql", "0003_base_fact.up.sql"})
			if test.differs {
				requireDifferenceNames(t, result, "the pair 0002_added_fact.up.sql and 0003_base_fact.up.sql", "the rows of graph_tuples differ")
			} else if result.difference != "" {
				t.Errorf("independent facts differ across the two orders: %s", result.difference)
			}
		})
	}
}

// TestTheApplyOrderTestLimitsGraphSequenceNormalization isolates each condition of the projection.
func TestTheApplyOrderTestLimitsGraphSequenceNormalization(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		baseRows string
		headRow  string
		differs  bool
	}{
		{"two predicates of the same subject", "('attribute', 'a', 'status', 'value', 'base', 0)",
			"('attribute', 'a', 'version', 'value', 'head', 0)", false},
		{"supertag value histories", "('supertag', 'a', 'version', 'value', 'base', 0)",
			"('supertag', 'b', 'version', 'value', 'head', 0)", false},
		{"different node kinds with the same ID", "('attribute', 'a', 'version', 'value', 'base', 0)",
			"('supertag', 'a', 'version', 'value', 'head', 0)", false},
		{"attribute relations", "('attribute', 'a', 'attribute_of', 'supertag', 'tag', 0)",
			"('attribute', 'b', 'attribute_of', 'supertag', 'tag', 0)", true},
		{"event-backed schema values", "('attribute', 'a', 'version', 'value', 'base', 1)",
			"('attribute', 'b', 'version', 'value', 'head', 2)", true},
		{"value facts of a block", "('block', 'a', 'version', 'value', 'base', 0)",
			"('block', 'b', 'version', 'value', 'head', 0)", true},
		{"mixed predicate history", "('attribute', 'a', 'version', 'value', 'base', 0), ('attribute', 'a', 'version', 'supertag', 'tag', 0)",
			"('attribute', 'b', 'version', 'value', 'head', 0)", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const insert = "insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, source_event) values "
			base := map[string]string{
				"0001_graph.up.sql": `create table graph_tuples (
					seq bigserial primary key, from_kind text not null, from_id text not null,
					kind text not null, to_kind text not null, to_id text not null, source_event bigint not null
				)`,
				"0003_base_fact.up.sql": insert + test.baseRows,
			}
			head := craftedSet(base, map[string]string{"0002_added_fact.up.sql": insert + test.headRow})
			seed := seedStatements(insert + "('attribute', 'a', 'other_predicate', 'supertag', 'seed-tag', 0)")
			result := compareApplyOrders(t, t.Context(), craftedSet(base), head, seed, nil)
			if test.differs {
				requireDifferenceNames(t, result, "the pair 0002_added_fact.up.sql and 0003_base_fact.up.sql",
					"the rows of graph_tuples differ")
			} else if result.difference != "" {
				t.Errorf("independent facts differ across the two orders: %s", result.difference)
			}
		})
	}
}

// TestTheApplyOrderTestKeepsGraphHistoryPositionsWhenCloneGroupsVary protects history rank from null masking.
func TestTheApplyOrderTestKeepsGraphHistoryPositionsWhenCloneGroupsVary(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_graph.up.sql": `create table graph_tuples (
			seq bigserial primary key, from_kind text not null, from_id text not null,
			kind text not null, to_id text not null,
			to_kind text not null default 'value', source_event bigint not null default 0
		)`,
		"0003_base_fact.up.sql": "insert into graph_tuples (from_kind, from_id, kind, to_id) values ('attribute', 'subject', 'version', 'base')",
	}
	head := craftedSet(base, map[string]string{
		"0002_added_fact.up.sql": "insert into graph_tuples (from_kind, from_id, kind, to_id) values ('attribute', 'subject', 'version', 'added')",
	})
	deployedClones := 0
	result := compareApplyOrders(t, t.Context(), craftedSet(base), head, seedStatements(), func(ctx context.Context, order string, store *Store) error {
		secondDeployed := false
		if order == "deployed" {
			deployedClones++
			secondDeployed = deployedClones == 2
		}
		_, err := store.Pool.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_id) values
			('attribute', 'control-a', 'first', 'control'),
			('attribute', 'control-a', case when $1 then 'second' else 'first' end, 'control'),
			('attribute', 'control-b', case when $1 then 'first' else 'second' end, 'control'),
			('attribute', 'control-b', 'second', 'control')`, secondDeployed)
		return err
	})
	requireDifferenceNames(t, result, "the rows of graph_tuples differ", "subject")
	if result.varying["graph_tuples"]["seq"] {
		t.Error("the projected graph history position is marked run-varying")
	}
}

// TestTheApplyOrderTestKeepsFindingOrderWithinALens checks the order that lens readers expose.
func TestTheApplyOrderTestKeepsFindingOrderWithinALens(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_graph.up.sql": `create table graph_tuples (
			seq bigserial primary key, from_kind text not null, from_id text not null,
			kind text not null, to_kind text not null, to_id text not null, source_event bigint not null
		)`,
		"0003_base_finding.up.sql": `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, source_event)
			values ('block', 'base-finding', 'part_of', 'lens', 'one-lens', 0)`,
	}
	head := craftedSet(base, map[string]string{
		"0002_added_finding.up.sql": `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, source_event)
			values ('block', 'added-finding', 'part_of', 'lens', 'one-lens', 0)`,
	})
	result := compareApplyOrders(t, t.Context(), craftedSet(base), head, seedStatements(), nil)
	requireDifferenceNames(t, result, "the pair 0002_added_finding.up.sql and 0003_base_finding.up.sql",
		"the rows of graph_tuples differ", "(1,block,base-finding", "(1,block,added-finding")
}

// TestTheApplyOrderTestReportsTheWholeSetDifference checks that a replay cannot replace unrelated evidence.
// receipt copies t's n at 0006 and 0007 drops it, so the replay of 0002 and 0006 alone sees it
// differ, 2 in the deployed order and 3 in the fresh one. That is an order difference, which the
// replay reads by value; a clock value there it would read on whether it is null
// (replayApplyOrderPair), and see no difference.
func TestTheApplyOrderTestReportsTheWholeSetDifference(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		doubleAgain  bool
		wantEvidence string
	}{
		{
			name:         "skip an unrelated replay and find a matching pair",
			wantEvidence: "the pair 0002_increment.up.sql and 0005_double.up.sql",
		},
		{
			name:         "retain the whole difference when no pair matches",
			doubleAgain:  true,
			wantEvidence: "no pair reproduced the whole orders' difference",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			base := map[string]string{
				"0001_t.up.sql":      "create table t (n integer not null)",
				"0005_double.up.sql": "update t set n = 2 * n",
				"0006_receipt.up.sql": `create table receipt (n integer not null);
					insert into receipt select n from t`,
				"0007_drop_receipt.up.sql": "drop table receipt",
			}
			wantDeployed, wantFresh := 3, 4
			if test.doubleAgain {
				base["0008_double_again.up.sql"] = "update t set n = 2 * n"
				wantDeployed, wantFresh = 5, 8
			}
			head := craftedSet(base, map[string]string{
				"0002_increment.up.sql": "update t set n = n + 1",
			})
			result := compareApplyOrders(t, t.Context(), craftedSet(base), head,
				seedStatements("insert into t (n) values (1)"), nil)
			requireDifferenceNames(t, result, test.wantEvidence,
				fmt.Sprintf("t: row 1 of its rows in the order of their text is (%d) in the deployed order and (%d) in the fresh order", wantDeployed, wantFresh))
			if strings.Contains(result.difference, "the rows of receipt differ") {
				t.Errorf("a replay-only difference replaced the whole-set evidence: %s", result.difference)
			}
		})
	}
}

// A table a later migration drops has no column among the whole set's run-varying ones, so a
// replay that still holds it reads its clock column by value unless the replay names that column
// itself. Here the base's 0003 doubles t and records it in f, a row in the shape of
// search_items_bm25_fill with completed_at = now() (20261213152844), and 0004 drops f
// (20261217064910); the head adds n + 1 at 0002. The whole set differs on t alone, 3 in the
// deployed order and 4 in the fresh one, and the replay of 0002 and 0003 reproduces it, with
// f.completed_at, and only it, read on whether it is null. The control copies t's n into f, a real
// order difference in another column of f: the replay reports f's row by that column, and no
// pair reproduces the whole set's difference.
func TestTheApplyOrderTestReplayReadsAClockColumnOfATableTheSetDrops(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, fillN, wantEvidence, wantReplay string
	}{
		{
			name:         "a clock column alone",
			fillN:        "null",
			wantEvidence: "the pair 0002_increment.up.sql and 0003_fill.up.sql reproduces the whole-set difference",
		},
		{
			name:         "control: an order difference in another column",
			fillN:        "(select n from t)",
			wantEvidence: "no pair reproduced the whole orders' difference",
			wantReplay:   "f: row 1 of its rows in the order of their text is (t,2,t,f) in the deployed order and (t,4,t,f) in the fresh order",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			base := map[string]string{
				"0001_t.up.sql": "create table t (n integer not null)",
				"0003_fill.up.sql": `update t set n = 2 * n;
					create table f (singleton boolean primary key default true check (singleton), n integer,
						done boolean not null, completed_at timestamptz);
					insert into f (n, done, completed_at) values (` + test.fillN + `, true, now())`,
				"0004_drop_fill.up.sql": "drop table f",
			}
			result := compareApplyOrders(t, t.Context(), craftedSet(base),
				craftedSet(base, map[string]string{"0002_increment.up.sql": "update t set n = n + 1"}),
				seedStatements("insert into t (n) values (1)"), nil)
			requirePairs(t, result, [2]string{"0002_increment.up.sql", "0004_drop_fill.up.sql"},
				[2]string{"0002_increment.up.sql", "0003_fill.up.sql"})
			requireDifferenceNames(t, result, test.wantEvidence,
				"t: row 1 of its rows in the order of their text is (3) in the deployed order and (4) in the fresh order")

			replay, err := result.replay(t.Context(), result.pairs[1])
			if err != nil {
				t.Fatalf("replay 0002 and 0003: %v", err)
			}
			if want := (runVaryingColumns{"f": {"completed_at": true}}); !maps.EqualFunc(replay.learned, want, maps.Equal) {
				t.Errorf("the replay of 0002 and 0003 reads %v on whether each value is null, want %v", replay.learned, want)
			}
			if test.wantReplay == "" {
				if _, differs := replay.tables["f"]; differs {
					t.Errorf("the replay of 0002 and 0003 reports f, whose orders differ only in completed_at's clock: %s", replay.summary)
				}
			} else if !strings.Contains(replay.summary, test.wantReplay) {
				t.Errorf("the replay of 0002 and 0003 reports:\n%s\nwant it to name %q", replay.summary, test.wantReplay)
			}
		})
	}
}

// TestTheApplyOrderTestDoesNotAttributeAPartialReplay holds attribution to more than the first differing row.
func TestTheApplyOrderTestDoesNotAttributeAPartialReplay(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":             "create table t (id integer primary key, n integer not null)",
		"0003_double_first.up.sql":  "update t set n = 2 * n where id = 1",
		"0004_double_second.up.sql": "update t set n = 2 * n where id = 2",
	}
	result := compareApplyOrders(t, t.Context(), craftedSet(base), craftedSet(base, map[string]string{
		"0002_increment.up.sql": "update t set n = n + 1",
	}), seedStatements("insert into t values (1, 1), (2, 1)"), nil)
	requireDifferenceNames(t, result, "no pair reproduced the whole orders' difference",
		"t: row 1 of its rows in the order of their text is (1,3) in the deployed order and (1,4) in the fresh order")
	if strings.Contains(result.difference, "the pair 0002_increment.up.sql and") {
		t.Errorf("a pair reproduced only one of the two changed rows: %s", result.difference)
	}
}

// TestTheApplyOrderTestReportsEveryDifferingTable checks the fallback after two partial replays.
func TestTheApplyOrderTestReportsEveryDifferingTable(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_tables.up.sql":   "create table t (n integer); create table u (n integer)",
		"0003_double_t.up.sql": "update t set n = 2 * n",
		"0004_double_u.up.sql": "update u set n = 2 * n",
	}
	head := craftedSet(base, map[string]string{
		"0002_increment.up.sql": "update t set n = n + 1; update u set n = n + 1",
	})
	result := compareApplyOrders(t, t.Context(), craftedSet(base), head,
		seedStatements("insert into t values (1); insert into u values (1)"), nil)
	requireDifferenceNames(t, result, "no pair reproduced the whole orders' difference",
		"the rows of t differ", "the rows of u differ")
}

// TestTheApplyOrderTestReportsWholeDifferenceWhenPairCannotRun checks replay past a missing prerequisite.
func TestTheApplyOrderTestReportsWholeDifferenceWhenPairCannotRun(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql":      "create table t (n integer not null)",
		"0004_double.up.sql": "update t set n = 2 * n",
	}
	result := compareApplyOrders(t, t.Context(), craftedSet(base), craftedSet(base, map[string]string{
		"0002_aux.up.sql":       "create table aux (n integer)",
		"0003_increment.up.sql": "insert into aux values (1); update t set n = n + 1",
	}), seedStatements("insert into t values (1)"), nil)
	requireDifferenceNames(t, result, "the pair 0003_increment.up.sql and 0004_double.up.sql",
		"t: row 1 of its rows in the order of their text is (3) in the deployed order and (4) in the fresh order")
}

// TestTheApplyOrderTestRetainsWholeEvidenceAfterReplayBudgetStops exercises an expired replay.
func TestTheApplyOrderTestRetainsWholeEvidenceAfterReplayBudgetStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pairs := []applyOrderPair{{}}
	got := divergentPair(t, ctx, pairs, applyOrderEvidence{summary: "the rows of t differ"}, func(context.Context, applyOrderPair) (applyOrderEvidence, error) {
		t.Fatal("replay started after the budget expired")
		return applyOrderEvidence{}, nil
	})
	if want := "Pair replay stopped after attempting 0 of 1 pairs (context canceled). Whole-set difference: the rows of t differ"; got != want {
		t.Errorf("replay report = %q, want %q", got, want)
	}
}

// TestTheApplyOrderTestAttributesThePairAfterItsReplayBudgetStops cancels after replay has evidence to return.
func TestTheApplyOrderTestAttributesThePairAfterItsReplayBudgetStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pair := applyOrderPair{
		added: pgmigrate.Migration{Name: "0002_added.up.sql"},
		base:  pgmigrate.Migration{Name: "0003_merged.up.sql"},
	}
	whole := applyOrderEvidence{summary: "the schemas differ", schemas: [2]string{"default 1", "default 2"}}
	got := divergentPair(t, ctx, []applyOrderPair{pair}, whole, func(replayCtx context.Context, _ applyOrderPair) (applyOrderEvidence, error) {
		cancel()
		if err := replayCtx.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("replay context after cancellation: %v", err)
		}
		return whole, nil
	})
	if want := "the pair 0002_added.up.sql and 0003_merged.up.sql reproduces the whole-set difference: the schemas differ"; got != want {
		t.Errorf("replay report = %q, want %q", got, want)
	}
}

type replayRowDescription struct{}

type cancelAfterReplayRowDescription struct{ cancel context.CancelFunc }

func (c cancelAfterReplayRowDescription) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "select t.*::text from (") {
		return context.WithValue(ctx, replayRowDescription{}, true)
	}
	return ctx
}

func (c cancelAfterReplayRowDescription) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(replayRowDescription{}) != nil && data.Err == nil {
		c.cancel()
	}
}

// TestTheApplyOrderTestKeepsCompletedRowEvidenceAfterCancellation waits for PostgreSQL to finish the last row read.
func TestTheApplyOrderTestKeepsCompletedRowEvidenceAfterCancellation(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH")
	}
	deployed := openEmptyTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fresh := openIsolatedStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = cancelAfterReplayRowDescription{cancel: cancel}
	})
	for i, database := range []*Store{deployed, fresh} {
		if _, err := database.Pool.Exec(ctx, fmt.Sprintf("create table t (n integer); insert into t values (%d)", i+1)); err != nil {
			t.Fatalf("seed comparison database %d: %v", i, err)
		}
	}
	evidence, err := readApplyOrderDifference(ctx, deployed, fresh, nil)
	if err != nil {
		t.Fatalf("completed row comparison returned %v", err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("the comparison did not cancel after reading the diagnostic row")
	}
	if pair, ok := evidence.tables["t"]; !ok || pair[0] == pair[1] || pair[0].rows != 1 || pair[1].rows != 1 {
		t.Fatalf("expected two different one-row digests for t, got %v", evidence.tables)
	}
	requireDifferenceNames(t, applyOrderResult{difference: evidence.summary},
		"the rows of t differ", "(1) in the deployed order and (2) in the fresh order")
}

// TestTheApplyOrderTestCancelsSchemaDump checks that a replay deadline reaches pg_dump.
func TestTheApplyOrderTestCancelsSchemaDump(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH")
	}
	store := openEmptyTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := applyOrderSchemaDifference(ctx, store, store); !errors.Is(err, context.Canceled) {
		t.Errorf("schema comparison returned %v, want context cancellation", err)
	}
}

// TestTheApplyOrderTestWaitsForCloneCreationBeforeDropping checks that cleanup cannot overtake creation.
func TestTheApplyOrderTestWaitsForCloneCreationBeforeDropping(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	admin := adminDatabaseURL(t)
	name, err := testdb.NewDatabaseName("dispatch_test")
	if err != nil {
		t.Fatal(err)
	}
	creator, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer creator.Close(context.Background())
	t.Cleanup(func() {
		if err := dropApplyOrderReplayCopy(admin, name, nil); err != nil {
			t.Error(err)
		}
	})
	if _, err := creator.Exec(ctx, lockReplayCopySQL, name); err != nil {
		t.Fatal(err)
	}
	dropped := make(chan error, 1)
	go func() { dropped <- dropApplyOrderReplayCopy(admin, name, nil) }()
	testwait.Eventually(t, "replay cleanup to wait on the creator's lock", func() bool {
		select {
		case err := <-dropped:
			t.Fatalf("cleanup returned before the creator released its lock: %v", err)
		default:
		}
		var waiting bool
		if err := creator.QueryRow(ctx, `select exists (
			select from pg_stat_activity where wait_event = 'advisory' and $1 = any(pg_blocking_pids(pid))
		)`, creator.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if _, err := creator.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		t.Fatal(err)
	}
	if err := creator.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-dropped:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	observer, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	var exists bool
	if err := observer.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", name).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("cleanup left the replay database behind")
	}
}

// The real path, at a head that adds no migration: the base is the set this binary embeds without
// 20261125163551_asks_node_index (its up and down files), as a branch that added that migration
// before every later one merged would see it, and the head is the whole set.
// The pairs are that migration and every later one,
// and the comparison runs over the seed of the real prefix's tables, a non-transactional index in
// the runner, and the dumps and digests of every real table, and finds both orders equal.
// Both sides leave out the set's baselines (pgmigrate.WithoutBaselines): its subject is one pair of
// ordinary files, and a base that lacks a file a baseline covers is a set Load refuses, while a
// baseline in the head alone would be one more added migration, paired with every file above it.
// The test then replays the pair of that migration and 20261213152844_search_items_bm25_counts,
// as a comparison that found a whole-set difference would: the file writes
// search_items_bm25_fill.completed_at with now() where search_items is empty, as it is in each
// replay database, and 20261217064910 drops the table, so the whole set's run-varying columns do
// not name it. The replay names that column, and no other of the table, and finds both orders
// equal.
func TestTheApplyOrderTestAgreesOnARealPairOfTheSet(t *testing.T) {
	t.Parallel()
	const added, addedVersion = "20261125163551_asks_node_index.up.sql", 20261125163551
	const fill = "20261213152844_search_items_bm25_counts.up.sql"
	set := pgmigrate.WithoutBaselines(migrationFiles, "migrations")
	base := migrationSubset(t, set, func(version int) bool { return version != addedVersion })
	result := compareApplyOrders(t, context.Background(), base, set, seedEveryTable(t.Logf), nil)
	var want [][2]string
	for _, migration := range slices.Backward(shippedMigrations(t)) {
		if migration.Version > addedVersion && migration.Baseline == nil {
			want = append(want, [2]string{added, migration.Name})
		}
	}
	requirePairs(t, result, want...)
	if result.difference != "" {
		t.Error(result.difference)
	}

	at := slices.IndexFunc(result.pairs, func(pair applyOrderPair) bool { return pair.base.Name == fill })
	if at < 0 {
		t.Fatalf("no pair of %s and %s", added, fill)
	}
	replay, err := result.replay(t.Context(), result.pairs[at])
	if err != nil {
		t.Fatalf("replay %s and %s: %v", added, fill, err)
	}
	if got, want := replay.learned["search_items_bm25_fill"], map[string]bool{"completed_at": true}; !maps.Equal(got, want) {
		t.Errorf("the replay of %s and %s reads the columns %v of search_items_bm25_fill on whether each value is null, want %v", added, fill, got, want)
	}
	if replay.summary != "" {
		t.Errorf("the replay of %s and %s differs: %s", added, fill, replay.summary)
	}
}

// An empty prefix and a head that adds a baseline: the base holds 0002_t and 0003_u, and the head
// adds 0001_v below them and 0004_baseline, which covers all three. The fresh order starts from the
// baseline on a version table that records nothing, and records every row in the baseline's one
// transaction; the deployed order applies the three files, each in a transaction of its own, and
// records the baseline. The comparison finds the two databases equal. Its control is the same head
// with a baseline that creates no v: the comparison finds the schemas differ, naming the table.
func TestTheApplyOrderTestComparesTheBaselinePathWithTheDeployedPath(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0002_t.up.sql": "create table t (n integer not null);\n",
		"0003_u.up.sql": "create table u (n integer not null);\n",
	}
	added := map[string]string{"0001_v.up.sql": "create table v (n integer not null);\n"}
	compare := func(t *testing.T, body string) applyOrderResult {
		t.Helper()
		head := craftedSet(base, added)
		ordinary, err := pgmigrate.LoadBuilt(head, "migrations")
		if err != nil {
			t.Fatalf("load the files the baseline covers: %v", err)
		}
		covers := make([]pgmigrate.Covered, 0, len(ordinary))
		for _, migration := range ordinary {
			covers = append(covers, pgmigrate.CoveredRecord(migration))
		}
		head["migrations/0004_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baselineText(covers, body))}
		transactions := map[string][]int{}
		result := compareApplyOrders(t, context.Background(), craftedSet(base), head, seedStatements(),
			func(ctx context.Context, order string, store *Store) error {
				var count int
				err := store.Pool.QueryRow(ctx, "select count(distinct applied_at) from schema_migrations").Scan(&count)
				transactions[order] = append(transactions[order], count)
				return err
			})
		requirePairs(t, result, [2]string{"0001_v.up.sql", "0003_u.up.sql"}, [2]string{"0001_v.up.sql", "0002_t.up.sql"})
		if fresh := transactions["fresh"]; !slices.Equal(fresh, []int{1}) {
			t.Errorf("the fresh order's clone records its rows in %v transactions, want the baseline's one", fresh)
		}
		for _, count := range transactions["deployed"] {
			if count < 2 {
				t.Errorf("a clone of the deployed order records its rows in %d transaction, want one for each file it applied", count)
			}
		}
		return result
	}
	t.Run("a baseline that builds what its files build agrees", func(t *testing.T) {
		t.Parallel()
		if result := compare(t, base["0002_t.up.sql"]+base["0003_u.up.sql"]+added["0001_v.up.sql"]); result.difference != "" {
			t.Errorf("the baseline's path and the files' path differ: %s", result.difference)
		}
	})
	t.Run("control: a baseline that leaves out v differs, naming it", func(t *testing.T) {
		t.Parallel()
		requireDifferenceNames(t, compare(t, base["0002_t.up.sql"]+base["0003_u.up.sql"]), "CREATE TABLE public.v (")
	})
}

const applyOrderBaselineAdded = "update t set n = n + 1;\n"

func applyOrderBaselineBase(t *testing.T, edit bool) (map[string]string, pgmigrate.Covered) {
	t.Helper()
	files := map[string]string{
		"0002_t.up.sql": "create table t (n integer not null);\n",
		"0003_u.up.sql": "create table u (n integer not null);\n",
	}
	ordinary, err := pgmigrate.LoadBuilt(craftedSet(files), "migrations")
	if err != nil {
		t.Fatalf("load the files the baseline covers: %v", err)
	}
	covers := make([]pgmigrate.Covered, 0, len(ordinary))
	for _, migration := range ordinary {
		covers = append(covers, pgmigrate.CoveredRecord(migration))
	}
	files["0004_baseline.up.sql"] = baselineText(covers, files["0002_t.up.sql"]+files["0003_u.up.sql"]+"create table "+baselineRunnerCheckpoint(4)+" ();\n")
	u := covers[1]
	if edit {
		files["0003_u.up.sql"] = "-- replaces: " + u.Identity.String() + "\n" + files["0003_u.up.sql"] + "-- an edit of a comment\n"
	}
	files["0006_w.up.sql"] = "update t set n = n + 2;\n"
	return files, u
}

func compareOverABaselineBase(t *testing.T, base map[string]string, hook afterApply) applyOrderResult {
	t.Helper()
	checkpoint := baselineRunnerCheckpoint(4)
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"0005_x.up.sql": applyOrderBaselineAdded}),
		seedStatements("insert into t (n) values (1)"), func(ctx context.Context, order string, store *Store) error {
			var built bool
			if err := store.Pool.QueryRow(ctx, "select to_regclass($1) is not null", checkpoint).Scan(&built); err != nil {
				return err
			}
			if !built {
				return fmt.Errorf("the clone holds no %s, so the seeded prefix was not built from 0004_baseline", checkpoint)
			}
			if hook == nil {
				return nil
			}
			return hook(ctx, order, store)
		})
	requirePairs(t, result, [2]string{"0005_x.up.sql", "0006_w.up.sql"})
	return result
}

// A migration added over a base whose prefix holds a baseline: the seeded database starts from the
// baseline, both orders move it forward file by file, and the one pair commutes.
func TestTheApplyOrderTestPassesAMigrationAddedOverABaseThatHoldsABaseline(t *testing.T) {
	t.Parallel()
	base, _ := applyOrderBaselineBase(t, false)
	if result := compareOverABaselineBase(t, base, nil); result.difference != "" {
		t.Errorf("the pair over a base that holds a baseline differs: %s", result.difference)
	}
}

// A file a baseline covers, edited after the cut as the edit rule permits, keeps the applied text
// the baseline pinned in a database the baseline built: the seeded database recorded the version
// from the baseline's covers line, and the edited file accepts that text, so each clone is held to
// it rather than to the file's own text, and the comparison passes. The control holds the same
// clones to each version's own file, the rule before a baseline could build the prefix: it reports
// version 3 in each clone, with the pinned text and the edited file's.
func TestTheApplyOrderTestHoldsACoveredRowToItsPinnedText(t *testing.T) {
	t.Parallel()
	base, pinned := applyOrderBaselineBase(t, true)
	ownText := map[int]appliedFile{5: {name: "0005_x.up.sql", checksum: pgmigrate.Checksum([]byte(applyOrderBaselineAdded))}}
	for name, text := range base {
		version, err := strconv.Atoi(name[:4])
		if err != nil {
			t.Fatalf("%s does not begin with a version: %v", name, err)
		}
		ownText[version] = appliedFile{name: name, checksum: pgmigrate.Checksum([]byte(text))}
	}
	ownTextMismatches := map[string][]string{}
	result := compareOverABaselineBase(t, base, func(ctx context.Context, order string, store *Store) error {
		ownTextMismatches[order] = append(ownTextMismatches[order], appliedChecksumMismatches(t, ctx, store, "the "+order+" order's clone", ownText)...)
		return nil
	})
	if result.difference != "" {
		t.Errorf("the comparison refuses the covered row the baseline recorded with its pinned text: %s", result.difference)
	}
	for order, clones := range map[string]int{"deployed": 2, "fresh": 1} {
		line := "the " + order + " order's clone records version 3 with the applied_checksum " + pinned.Applied +
			", and the file it applied, 0003_u.up.sql, has the checksum " + ownText[3].checksum
		if got, want := ownTextMismatches[order], slices.Repeat([]string{line}, clones); !slices.Equal(got, want) {
			t.Errorf("control: each version held to its own file reports, in the %s order:\n%s\nwant:\n%s", order, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestTaskFormGraphMigrationOrder(t *testing.T) {
	t.Parallel()
	const read = "20261225031719_graph_supertags_task_form_read"
	const write = "20261225031906_graph_supertags_task_form_write"
	const defect = "20261225092945_graph_supertags_task_defect"
	defectDir := os.Getenv("DISPATCH_TEST_DEFECT_MIGRATIONS")
	defectSQL := func(suffix string) string {
		t.Helper()
		name := defect + suffix + ".sql"
		if defectDir == "" {
			body, err := migrationFiles.ReadFile("migrations/" + name)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			return string(body)
		}
		body, err := os.ReadFile(filepath.Join(defectDir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s SHA-256 %x", name, sha256.Sum256(body))
		return string(body)
	}
	defectUp, defectDown := defectSQL(".up"), defectSQL(".down")
	for _, defectFirst := range []bool{true, false} {
		if !defectFirst && defectUp == "" {
			continue
		}
		name := "engine_first"
		if defectFirst {
			name = "defect_first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openMigratedTestStore(t, 20261225031718)
			apply := func(name, sql string) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql); err != nil {
					t.Fatalf("apply %s: %v", name, err)
				}
			}
			value := func(kind, id, key, want string) {
				t.Helper()
				var node, tuple string
				err := db.Pool.QueryRow(ctx, `select coalesce(n.attributes->>$3, ''), coalesce((
					select to_id from graph_tuples where from_kind = $1 and from_id = $2
					and kind = $3 and to_kind = 'value' and asserted order by seq desc limit 1), '')
					from graph_nodes n where n.kind = $1 and n.id = $2`, kind, id, key).Scan(&node, &tuple)
				if err != nil || node != want || tuple != want {
					t.Errorf("%s/%s %s: node=%q tuple=%q, want %q (read: %v)", kind, id, key, node, tuple, want, err)
				}
			}
			positionGroups := func() []string {
				t.Helper()
				var got []string
				err := db.Pool.QueryRow(ctx, `select array_agg(ids order by position) from (
					select (attributes->>'position')::integer as position, string_agg(id, '+' order by id) as ids
					from graph_nodes where kind = 'attribute' and id like 'plan_task/%' and state = 'live'
					group by 1) positions`).Scan(&got)
				if err != nil || len(got) < 13 {
					t.Fatalf("read plan_task positions: %v (%v)", got, err)
				}
				return got[13:]
			}
			tupleCount := func() int {
				t.Helper()
				var count int
				if err := db.Pool.QueryRow(ctx, `select count(*) from graph_tuples`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			assertEngine := func(checkGate string) {
				t.Helper()
				for _, id := range []string{"ask", "callout", "check", "component", "conclusion", "decision", "plan_role", "plan_task", "reading", "requirement"} {
					value("supertag", id, "version", "25")
				}
				value("attribute", "check/job", "creatable_since", checkGate)
				value("supertag", "component", "creatable_since", "26")
				value("attribute", "plan_task/needs", "issue_tree_creatable_since", "26")
				value("attribute", "plan_task/attests", "creatable_since", "25")
				for _, field := range []string{"role", "agent", "model"} {
					id := "plan_task/" + field
					value("attribute", id, "kind", "string")
					value("attribute", id, "name", field)
					value("attribute", id, "store_name", field)
					value("attribute", id, "since", "24")
					value("attribute", id, "creatable_since", "25")
				}
			}
			value("supertag", "plan_task", "version", "23")
			value("attribute", "plan_task/needs", "issue_tree_creatable_since", "24")
			if extras := positionGroups(); len(extras) != 0 {
				t.Fatalf("schema 23 already holds extra task fields: %v", extras)
			}
			if defectFirst {
				if defectUp != "" {
					apply(defect, defectUp)
				} else {
					apply("seed schema-24 gates and attribute", taskFormDefectSeed)
				}
			}
			applyMigrationFile(t, db, read+".up.sql")
			applyMigrationFile(t, db, write+".up.sql")
			if !defectFirst {
				apply(defect, defectUp)
			}
			assertEngine("26")
			want := []string{"plan_task/role", "plan_task/agent", "plan_task/model", "plan_task/fixes_defect"}
			if defectFirst {
				want = []string{"plan_task/fixes_defect", "plan_task/role", "plan_task/agent", "plan_task/model"}
			}
			got := positionGroups()
			if !slices.Equal(got, want) {
				t.Errorf("positions after the existing fields (a '+' marks a duplicate position): got %v, want %v", got, want)
			}
			for i, id := range want {
				value("attribute", id, "position", strconv.Itoa(13+i))
			}
			value("attribute", "plan_task/fixes_defect", "creatable_since", "24")
			if t.Failed() {
				return
			}
			t.Logf("schema 25, gates check/component/needs/attests=26/26/26/25, positions 13–16: %v", got)
			readDown, err := migrationFiles.ReadFile("migrations/" + read + ".down.sql")
			if err != nil {
				t.Fatal(err)
			}
			before := tupleCount()
			_, err = db.Pool.Exec(ctx, string(readDown))
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != pgerrcode.ObjectNotInPrerequisiteState || tupleCount() != before {
				t.Fatalf("reader rollback before writer rollback: %v, want refusal with no graph writes", err)
			}
			apply("later check and component gates", `
				with changed as (
					update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', '27')
					where kind = 'attribute' and id = 'check/job' returning id
				)
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				select 'attribute', id, 'creatable_since', 'value', '27', now(),
					'{"kind":"system","id":"later-check-writer"}'::jsonb, 0, true from changed
				union all
				select 'supertag', 'component', 'creatable_since', 'value', '26', now(),
					'{"kind":"system","id":"later-component-writer"}', 0, true`)
			before = tupleCount()
			applyMigrationFile(t, db, read+".up.sql")
			applyMigrationFile(t, db, write+".up.sql")
			if !defectFirst {
				apply(defect, defectUp)
			}
			if after := tupleCount(); after != before || !slices.Equal(positionGroups(), want) {
				t.Errorf("retry changed graph: tuple count %d -> %d, positions %v", before, after, positionGroups())
			}
			assertEngine("27")
			if defectDown != "" {
				apply(defect+" down", defectDown)
				assertEngine("27")
				if got := positionGroups(); !slices.Equal(got, []string{"plan_task/role", "plan_task/agent", "plan_task/model"}) {
					t.Errorf("after defect down: got %v, want role, agent, model", got)
				}
				t.Log("defect down preserved engine fields, gates and version")
				apply(defect, defectUp)
			}
			applyMigrationFile(t, db, write+".down.sql")
			applyMigrationFile(t, db, read+".down.sql")
			value("supertag", "plan_task", "version", "24")
			value("attribute", "plan_task/fixes_defect", "creatable_since", "24")
			value("attribute", "plan_task/needs", "issue_tree_creatable_since", "25")
			value("attribute", "check/job", "creatable_since", "27")
			value("supertag", "component", "creatable_since", "26")
			if got := positionGroups(); !slices.Equal(got, []string{"plan_task/fixes_defect"}) {
				t.Errorf("after engine down: got %v, want only fixes_defect", got)
			}
			t.Log("engine down preserved the defect field, schema 24 and the two later gate assertions")
		})
	}
}

const taskFormDefectSeed = `
with changed as (
    update graph_nodes set attributes = attributes || case
        when kind = 'supertag' and id = 'component' then '{"version":24,"creatable_since":25}'::jsonb
        when kind = 'supertag' then '{"version":24}'::jsonb
        when id = 'plan_task/needs' then '{"issue_tree_creatable_since":25}'::jsonb
        else '{"creatable_since":25}'::jsonb end
    where kind = 'supertag' and attributes @> '{"block_type":true,"version":23}'
       or kind = 'attribute' and id in ('check/job', 'plan_task/needs', 'plan_task/attests')
    returning kind, id, attributes
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select c.kind, c.id, m.key, 'value', m.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0, true
from changed c cross join lateral jsonb_each_text(c.attributes) m
where m.key in ('version', 'creatable_since', 'issue_tree_creatable_since');
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/fixes_defect', 'attribute', 'project', 'live',
    '{"position":13,"creatable_since":24}', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0);
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
values ('attribute', 'plan_task/fixes_defect', 'position', 'value', '13', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0, true),
       ('attribute', 'plan_task/fixes_defect', 'creatable_since', 'value', '24', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0, true);
`
