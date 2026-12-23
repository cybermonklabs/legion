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
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testcheckout"
)

// This file holds the apply-order test. The runner applies every version schema_migrations
// lacks, in version order, so a migration a pull request adds below a version its base already
// holds runs after that version on a deployed database, which ran the base's release first, and
// before it on a fresh one. compareApplyOrders applies both orders to clones of one seeded
// database and compares their schemas and rows; seedEveryTable writes the rows the real set is
// compared over.

// applyOrderPair is one reordered pair: a migration the head adds, and a migration of the base
// with a higher version. A deployed database applied the base's migration first, and a fresh
// database applies the added one first.
type applyOrderPair struct {
	added, base pgmigrate.Migration
}

// applyOrderPairs reads the reordered pairs of a base's set and a head's set: the added
// migrations are the head's forward migrations whose versions the base lacks, in version order,
// and each is paired with every migration of the base whose version is above its own, the pairs
// of each added one in version order. Only the base is read, never the divergence point of the
// head's branch, since every migration of the base ran on a deployed database before the added
// ones, whichever branch merged it. A version the base holds and the head lacks is an error: a
// run's tree holds its base, and the edit check refuses a deleted migration, so such a head is
// not one this test can judge.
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
	return pairs, added, nil
}

// applyOrderResult is what compareApplyOrders found: the reordered pairs, the run-varying columns,
// and the difference between the two orders, "" when they agree. A test that expects a difference
// reads it here rather than failing on it.
type applyOrderResult struct {
	pairs      []applyOrderPair
	varying    runVaryingColumns
	difference string
}

// afterApply runs on each clone of compareApplyOrders once its order has been applied, before any
// of it is read: order is "deployed" or "fresh". It is how a test changes what one order left.
type afterApply func(ctx context.Context, order string, store *Store) error

// compareApplyOrders applies a head's added migrations and each migration of the base above the
// lowest of them in both orders, over the same rows, and compares the two databases:
//
//  1. It logs the base it read, the count of reordered pairs (applyOrderPairs) and each pair's two
//     files. With no pair both orders are one order, and it returns at once.
//  2. It makes one fresh database, migrates it through the prefix, the base's migrations below the
//     lowest added version, which both orders share, writes seed's rows, logs each table's row
//     count, and closes every connection to it (seededDatabase).
//  3. It clones that database three times, so the three hold the same rows with equal values: a
//     value the prefix or a default filled with now() or gen_random_uuid() is the same in all
//     three, so a seeded column is not read as run-varying and keeps its full comparison. Two
//     clones take the deployed order, the base's set and then the head's, and one the fresh order,
//     the head's set, each through the runner; then hook, when not nil, runs on each.
//  4. In each clone, each version's applied_checksum must be the sha256 of the text of the file
//     that clone applied for it (appliedChecksumMismatches): in the deployed order the base's file
//     for each version of the base and the head's for each added one, in the fresh order the
//     base's file for each version of the prefix and the head's for every other. Where the prefix
//     holds a baseline, the seeded database started from it, so in every clone a version the
//     baseline covers must record the applied text the baseline pins for it (pinnedByThePrefix),
//     which that version's file accepts.
//  5. The run-varying columns are those whose values differ between the two clones of the deployed
//     order (runVaryingOf); each is logged as <table>.<column>.
//  6. It compares a clone of the deployed order with the fresh one (applyOrderDifference): the
//     schemas, and the rows of every table with each run-varying column read as whether it is
//     null and schema_migrations on its version and recorded identity (comparedRows).
//  7. On a difference it applies each pair alone to find the pair that differs
//     (divergentPair), and the result's difference names it.
//
// A fault of the comparison itself (a database it cannot make, a set it cannot load or apply)
// fails t; a difference between the orders, or an applied_checksum that is not its text's, is the
// result's, for the caller to judge.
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

	result.varying = runVaryingOf(t, ctx, deployed[0], deployed[1])
	for _, table := range slices.Sorted(maps.Keys(result.varying)) {
		for _, column := range slices.Sorted(maps.Keys(result.varying[table])) {
			t.Logf("apply order: run-varying column %s.%s, compared on whether each value is null", table, column)
		}
	}
	if difference := applyOrderDifference(t, ctx, deployed[0], fresh, result.varying, nil); difference != "" {
		differences = append(differences, divergentPair(t, ctx, admin, seeded, head, pairs, result.varying, difference))
	}
	result.difference = strings.Join(differences, "\n")
	return result
}

// appliedFile is the text a database applied for a version: the file it applied and the sha256 of
// its text (pgmigrate.Checksum), read from the set's own file rather than from the loader, or, for
// a file the baseline the database started from covers, that baseline (baseline) and the applied
// text its covers line pins for the file.
type appliedFile struct {
	name, checksum, baseline string
}

// clause names the text f is, as the end of a sentence about a database that recorded another.
func (f appliedFile) clause() string {
	if f.baseline != "" {
		return fmt.Sprintf("the baseline it started from, %s, pins the checksum %s for %s", f.baseline, f.checksum, f.name)
	}
	return fmt.Sprintf("the file it applied, %s, has the checksum %s", f.name, f.checksum)
}

// appliedFileOf is migration's file in fsys, the set it was loaded from.
func appliedFileOf(t *testing.T, fsys fs.FS, migration pgmigrate.Migration) appliedFile {
	t.Helper()
	text, err := fs.ReadFile(fsys, "migrations/"+migration.Name)
	if err != nil {
		t.Fatalf("read %s: %v", migration.Name, err)
	}
	return appliedFile{name: migration.Name, checksum: pgmigrate.Checksum(text)}
}

// pinnedByThePrefix is, by version, the applied text the baseline the seeded database started from
// pins for each file it covers. The seeded database migrates the prefix, the migrations of baseSet
// below lowestAdded, on a version table that records nothing, so where the prefix holds a baseline
// it runs the newest one (pgmigrate.PlanRun) and records each file that baseline covers from its
// covers line, never by applying the file; neither order touches those rows again, though a file
// among them may since have taken an edit the edit rule permits, whose text then differs.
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

// appliedChecksumMismatches is one line for each version store's schema_migrations records whose
// applied_checksum is not the checksum of the text that database applied for it (applied, by
// version), each naming the database (which), the version, the file and the two checksums. The
// two orders may apply two texts of one version, a prose-only edit with its replaces line, so this
// is held in each database apart, and the comparison across the orders leaves applied_checksum
// out (comparedRows).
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

// seededDatabase makes a fresh database, migrates it through prefix, writes seed's rows on a
// connection of its own, logs each table's row count, and closes every connection to it, since
// Postgres copies no database a session is connected to. It answers the database's name, which
// the test drops when it ends.
func seededDatabase(t *testing.T, ctx context.Context, prefix fstest.MapFS, seed func(context.Context, *pgx.Conn) error) string {
	t.Helper()
	store := openEmptyTestStore(t)
	// An empty prefix holds no migrations directory, which the runner refuses to read; the
	// database then holds no table until the orders apply theirs.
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

// migrationSubset is the files of fsys's migrations directory whose version keep holds, each file
// of a version (its up and down files) together, as a set the runner reads.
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

// migrateSubset applies the migrations of fsys whose version keep holds and store has not
// recorded, in version order, through the runner; with none, it applies nothing.
func migrateSubset(t *testing.T, ctx context.Context, store *Store, fsys fs.FS, keep func(version int) bool) {
	t.Helper()
	subset := migrationSubset(t, fsys, keep)
	if len(subset) == 0 {
		return
	}
	if err := store.migrate(ctx, subset); err != nil {
		t.Fatalf("apply %s: %v", strings.Join(slices.Sorted(maps.Keys(subset)), ", "), err)
	}
}

// runVaryingOf names the run-varying columns of two databases the deployed order brought from one
// seeded database: each column of each application table, every table but schema_migrations,
// whose values, taken as a multiset, differ between the two, as a column a migration fills with
// now() or gen_random_uuid() does. The multiset is read as the md5 of the column's values, each as
// its row's jsonb holds it (null as null), sorted and joined; a column one database's table holds
// and the other's does not is run-varying too. schema_migrations is no application table: the
// comparisons leave its applied_at and applied_checksum out (comparedRows), and read its version
// and recorded identity whole.
func runVaryingOf(t *testing.T, ctx context.Context, first, second *Store) runVaryingColumns {
	t.Helper()
	tables, err := comparedTableNames(ctx, first.Pool)
	if err != nil {
		t.Fatalf("list the tables to read run-varying columns from: %v", err)
	}
	multisets := func(store *Store, table string) map[string]string {
		rows, err := comparedRows(ctx, store.Pool, table, nil)
		if err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		read, err := store.Pool.Query(ctx, `select e.key, md5(string_agg(e.value::text, E'\n' order by e.value::text collate "C"))
			from (`+rows+`) r cross join lateral jsonb_each(to_jsonb(r)) e group by e.key`)
		if err != nil {
			t.Fatalf("read the values of each column of %s: %v", table, err)
		}
		values := map[string]string{}
		var column, digest string
		if _, err := pgx.ForEachRow(read, []any{&column, &digest}, func() error {
			values[column] = digest
			return nil
		}); err != nil {
			t.Fatalf("read the values of each column of %s: %v", table, err)
		}
		return values
	}
	varying := runVaryingColumns{}
	for _, table := range tables {
		if table == versionTable {
			continue
		}
		one, other := multisets(first, table), multisets(second, table)
		columns := maps.Clone(one)
		maps.Copy(columns, other)
		for column := range columns {
			if one[column] != other[column] {
				if varying[table] == nil {
					varying[table] = map[string]bool{}
				}
				varying[table][column] = true
			}
		}
	}
	return varying
}

// applyOrderDifference compares deployed, a database of the deployed order, with fresh, one of
// the fresh order: their schemas (schemaDump, schemaDiff), then the rows of every table
// (rowDigests), each run-varying column of varying read as whether it is null and
// schema_migrations on its version and recorded identity (comparedRows). Each side's list of
// tables is held to the catalog's (requireEveryTable). It leaves out of both what leftOut names,
// as a superseded entry names what may differ (leaveOutOfDump, leftOutOfRows); the apply-order
// comparisons leave out nothing. It answers "" when the two agree, else the schemas' diff or the
// first table whose rows differ with that table's first differing row on each side
// (firstRowDifference, rowsWithout).
func applyOrderDifference(t *testing.T, ctx context.Context, deployed, fresh *Store, varying runVaryingColumns, leftOut []SupersededObject) string {
	t.Helper()
	deployedSchema := leaveOutOfDump(schemaDump(t, deployed.Pool.Config().ConnString()), leftOut)
	freshSchema := leaveOutOfDump(schemaDump(t, fresh.Pool.Config().ConnString()), leftOut)
	if diff := schemaDiff(deployedSchema, freshSchema); diff != "" {
		return "the schemas differ; the deployed order's dump (-, before) against the fresh order's (+, after):\n" + diff
	}
	deployedRows, deployedTables, err := rowDigests(ctx, deployed.Pool, varying)
	if err != nil {
		t.Fatalf("digest the rows of the deployed order: %v", err)
	}
	requireEveryTable(t, ctx, deployed.Pool, deployedTables)
	freshRows, freshTables, err := rowDigests(ctx, fresh.Pool, varying)
	if err != nil {
		t.Fatalf("digest the rows of the fresh order: %v", err)
	}
	requireEveryTable(t, ctx, fresh.Pool, freshTables)
	tables, columns := leftOutOfRows(t, ctx, deployed, leftOut)
	for _, table := range deployedTables {
		switch {
		case tables[table]:
		case len(columns[table]) > 0:
			if difference := rowsWithout(ctx, deployed.Pool, fresh.Pool, table, varying[table], columns[table]); difference != "" {
				return difference
			}
		case deployedRows[table] != freshRows[table]:
			return fmt.Sprintf("the rows of %s differ: %d in the deployed order and %d in the fresh order; %s",
				table, deployedRows[table].rows, freshRows[table].rows, firstRowDifference(ctx, deployed.Pool, fresh.Pool, table, varying))
		}
	}
	return ""
}

// leaveOutOfDump is dump, pg_dump's --schema-only text, with what leftOut names taken out, as its
// sections name each object (a "--" line, then "-- Name: <name>; Type: <type>; Schema: <schema>;
// …", up to the next header, an object's or the dump's closing "-- PostgreSQL database dump
// complete"): a SupersededTable's section (Type TABLE), a SupersededColumn's line of its table's
// section and its default's section (Name "<table> <column>", Type DEFAULT), a SupersededIndex's
// section (Type INDEX), a SupersededConstraint's (Name "<table> <constraint>", Type CONSTRAINT or
// FK CONSTRAINT) and a SupersededSequence's (Type SEQUENCE, which holds an identity column's
// sequence, and SEQUENCE OWNED BY).
func leaveOutOfDump(dump string, leftOut []SupersededObject) string {
	if len(leftOut) == 0 {
		return dump
	}
	lines := strings.SplitAfter(dump, "\n")
	starts := []int{0}
	for i := 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "-- ") && lines[i-1] == "--\n" {
			starts = append(starts, i-1)
		}
	}
	starts = append(starts, len(lines))
	var out strings.Builder
	for s := 0; s+1 < len(starts); s++ {
		section := lines[starts[s]:starts[s+1]]
		name, kind, schema := dumpSectionHeader(section)
		dropped := false
		var columns []string
		for _, object := range leftOut {
			switch o := object.(type) {
			case SupersededTable:
				dropped = dropped || kind == "TABLE" && schema == o.Schema && name == o.Name
			case SupersededIndex:
				dropped = dropped || kind == "INDEX" && schema == o.Schema && name == o.Name
			case SupersededConstraint:
				dropped = dropped || (kind == "CONSTRAINT" || kind == "FK CONSTRAINT") && schema == o.Schema && name == o.Table+" "+o.Name
			case SupersededColumn:
				dropped = dropped || kind == "DEFAULT" && schema == o.Schema && name == o.Table+" "+o.Name
				if kind == "TABLE" && schema == o.Schema && name == o.Table {
					columns = append(columns, o.Name)
				}
			case SupersededSequence:
				dropped = dropped || (kind == "SEQUENCE" || kind == "SEQUENCE OWNED BY") && schema == o.Schema && name == o.Name
			}
		}
		if dropped {
			continue
		}
		for _, line := range section {
			if !slices.ContainsFunc(columns, func(column string) bool {
				return strings.HasPrefix(line, "    "+column+" ") || strings.HasPrefix(line, "    "+pgx.Identifier{column}.Sanitize()+" ")
			}) {
				out.WriteString(line)
			}
		}
	}
	return out.String()
}

// dumpSectionHeader is the name, type and schema a section of a pg_dump text names in its "-- Name:"
// line, all empty for the text before the first section.
func dumpSectionHeader(section []string) (name, kind, schema string) {
	for _, line := range section {
		header, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "-- Name: ")
		if !ok {
			continue
		}
		for i, field := range strings.Split(header, "; ") {
			switch {
			case i == 0:
				name = field
			case strings.HasPrefix(field, "Type: "):
				kind = strings.TrimPrefix(field, "Type: ")
			case strings.HasPrefix(field, "Schema: "):
				schema = strings.TrimPrefix(field, "Schema: ")
			}
		}
		return name, kind, schema
	}
	return "", "", ""
}

// leftOutOfRows is what leftOut takes out of the rows of store's tables, each table named as
// rowDigests names it: the tables a SupersededTable names, and by table the columns each
// SupersededColumn names. An object of a table the database does not hold takes nothing out.
func leftOutOfRows(t *testing.T, ctx context.Context, store *Store, leftOut []SupersededObject) (map[string]bool, map[string][]string) {
	t.Helper()
	tables, columns := map[string]bool{}, map[string][]string{}
	named := func(schema, table string) (string, bool) {
		var name *string
		if err := store.Pool.QueryRow(ctx, "select to_regclass($1)::text", pgx.Identifier{schema, table}.Sanitize()).Scan(&name); err != nil {
			t.Fatalf("find the table %s.%s a superseded entry names: %v", schema, table, err)
		}
		if name == nil {
			return "", false
		}
		return *name, true
	}
	for _, object := range leftOut {
		switch o := object.(type) {
		case SupersededTable:
			if name, ok := named(o.Schema, o.Name); ok {
				tables[name] = true
			}
		case SupersededColumn:
			if name, ok := named(o.Schema, o.Table); ok {
				columns[name] = append(columns[name], o.Name)
			}
		}
	}
	return tables, columns
}

// rowsWithout compares table's rows in deployed and fresh, each read as comparedRows reads it,
// with columns left out: "" where they agree, else the first row of each side, in the order of
// their text, that differs.
func rowsWithout(ctx context.Context, deployed, fresh pgmigrate.Querier, table string, varying map[string]bool, columns []string) string {
	read := func(q pgmigrate.Querier) ([]string, error) {
		rows, err := comparedRows(ctx, q, table, varying)
		if err != nil {
			return nil, err
		}
		texts, err := q.Query(ctx, `select t from (select (to_jsonb(r) - $1::text[])::text as t from (`+rows+`) r) s order by t collate "C"`, columns)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(texts, pgx.RowTo[string])
	}
	deployedRows, err := read(deployed)
	if err != nil {
		return fmt.Sprintf("%s: could not read its rows in the deployed order: %v", table, err)
	}
	freshRows, err := read(fresh)
	if err != nil {
		return fmt.Sprintf("%s: could not read its rows in the fresh order: %v", table, err)
	}
	if slices.Equal(deployedRows, freshRows) {
		return ""
	}
	row := func(rows []string, at int) string {
		if at < len(rows) {
			return rows[at]
		}
		return "no row"
	}
	for at := range max(len(deployedRows), len(freshRows)) {
		if deployedRow, freshRow := row(deployedRows, at), row(freshRows, at); deployedRow != freshRow {
			return fmt.Sprintf("the rows of %s without %s differ: row %d of its rows in the order of their text is %s in the deployed order and %s in the fresh order",
				table, strings.Join(columns, ", "), at+1, deployedRow, freshRow)
		}
	}
	return ""
}

// divergentPair applies each pair of pairs alone, in version order, to find the pair whose two
// orders differ: two clones of the seeded database each apply every migration of the head below
// the base's migration of the pair but the added one, then one applies the base's migration and
// then the added one (the deployed order) and the other the added one and then the base's (the
// fresh order), and the two are compared as the whole orders were (applyOrderDifference), with
// the run-varying columns the two clones hold. It answers the first such pair with its two files
// and its difference; where no pair alone differs, every pair, with the difference of the whole
// orders (whole). Each pair's clones are dropped once compared.
func divergentPair(t *testing.T, ctx context.Context, admin url.URL, seeded string, head fs.FS, pairs []applyOrderPair, varying runVaryingColumns, whole string) string {
	t.Helper()
	for _, pair := range pairs {
		added, merged := pair.added.Version, pair.base.Version
		below := func(version int) bool { return version < merged && version != added }
		deployed := openTemplateCopy(t, admin, seeded)
		fresh := openTemplateCopy(t, admin, seeded)
		for _, store := range []*Store{deployed, fresh} {
			migrateSubset(t, ctx, store, head, below)
		}
		migrateSubset(t, ctx, deployed, head, func(v int) bool { return below(v) || v == merged })
		migrateSubset(t, ctx, deployed, head, func(v int) bool { return below(v) || v == merged || v == added })
		migrateSubset(t, ctx, fresh, head, func(v int) bool { return below(v) || v == added })
		migrateSubset(t, ctx, fresh, head, func(v int) bool { return below(v) || v == added || v == merged })
		difference := applyOrderDifference(t, ctx, deployed, fresh, varyingIn(t, ctx, deployed, varying), nil)
		for _, store := range []*Store{deployed, fresh} {
			name := store.Pool.Config().ConnConfig.Database
			store.Pool.Close()
			adminExec(t, admin, "drop database if exists "+name+" with (force)")
		}
		if difference != "" {
			return fmt.Sprintf("the pair %s and %s leaves different databases in its two orders: %s then %s, as a deployed database applies them, against %s then %s, as a fresh database does: %s",
				pair.added.Name, pair.base.Name, pair.base.Name, pair.added.Name, pair.added.Name, pair.base.Name, difference)
		}
	}
	var names []string
	for _, pair := range pairs {
		names = append(names, pair.added.Name+" and "+pair.base.Name)
	}
	return fmt.Sprintf("the two orders of the whole set differ, and no pair alone does, so the whole set differs; its pairs are %s; the whole orders' difference: %s",
		strings.Join(names, "; "), whole)
}

// varyingIn is the run-varying columns of varying that store's tables hold: a pair is compared
// before the migrations above it have run, so a table or a column one of them adds is not there
// yet, and rowDigests refuses a run-varying column the database lacks.
func varyingIn(t *testing.T, ctx context.Context, store *Store, varying runVaryingColumns) runVaryingColumns {
	t.Helper()
	held := runVaryingColumns{}
	for table, columns := range varying {
		read, err := store.Pool.Query(ctx, `select a.attname::text from pg_attribute a
			where a.attrelid = to_regclass($1) and a.attnum > 0 and not a.attisdropped`, table)
		if err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		names, err := pgx.CollectRows(read, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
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
	return held
}

// applyOrderSeedEntry is one entry of applyOrderSeedValues. A table's entry, keyed by the table's
// name, gives its rows (rows), each as column → SQL literal: two rows, or one for a table that
// holds one row at most. A column's entry, keyed `<table>.<column>`, gives the literal every row
// of the table takes in that column (literal). meets names the constraint, the trigger or the type
// the entry meets. A column the entry names that the table does not have at the schema being
// seeded is left out, and so is an entry of a table that schema does not hold, so one entry fits
// an older prefix too.
type applyOrderSeedEntry struct {
	meets   string
	rows    []map[string]string
	literal string
}

// seedCommitSHA is a commit's sha as GitHub writes it, forty lower-case hex digits.
const seedCommitSHA = "'0123456789abcdef0123456789abcdef01234567'"

// applyOrderSeedValues are the values of seedEveryTable that a column's type cannot give: each
// where the schema refuses the seed's own values, by a check, a unique key or a trigger, or where
// the seed has no value for the column's type, written after the seed named the table and the
// constraint, trigger or type it met. A table that already holds rows when the seed reaches it,
// rows its migration or a trigger wrote, needs no entry, and nor does a later row that the
// table's own unique or check constraint refuses once an earlier row of it has landed, which the
// seed drops (seedRows). Any other refusal of a row rolls its table back, and a pull request whose
// table, constraint, trigger or column type so leaves a table with no row adds its entry here.
var applyOrderSeedValues = map[string]applyOrderSeedEntry{
	"access_groups": {
		meets: "access_groups_name_check, a lower-case name, unique as the key",
		rows:  []map[string]string{{"name": "'seed-group-1'"}, {"name": "'seed-group-2'"}},
	},
	"agent_read_tokens.scopes": {meets: "agent_read_tokens_scopes_check", literal: "'{read}'"},
	"artifact_reviews.state":   {meets: "artifact_reviews_state_check", literal: "'approved'"},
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
	"block_grammar_owed.kind":       {meets: "block_grammar_owed_kind_check", literal: "'comment'"},
	"check_results.commit_sha":      {meets: "check_results_commit_sha_check", literal: seedCommitSHA},
	"check_results.role":            {meets: "check_results_role_check", literal: "'tester'"},
	"check_results.verdict":         {meets: "check_results_verdict_check", literal: "'pass'"},
	"check_run_verdicts.conclusion": {meets: "check_run_verdicts_conclusion_check", literal: "'success'"},
	"check_state_sets.head_sha":     {meets: "check_state_sets_head_sha_check", literal: seedCommitSHA},
	"check_states.head_sha":         {meets: "check_states_head_sha_check", literal: seedCommitSHA},
	"check_states.state":            {meets: "check_states_state_check", literal: "'yes'"},
	"ci_event_parked.reason":        {meets: "ci_event_parked_reason_check", literal: "'no_handler'"},
	"ci_reconcile_passes": {
		meets: "ci_reconcile_passes_outcome_check and ci_reconcile_passes_ended_with_an_outcome: an ended pass with its outcome, and one still running",
		rows:  []map[string]string{{"outcome": "'complete'"}, {}},
	},
	"comment_blocks": {
		meets: "comment_blocks_check, a block at a position and a block removed",
		rows:  []map[string]string{{"removed_at": "null"}, {"removed_at": "'2026-01-03 00:00:00+00'"}},
	},
	"comment_deliveries.delivery": {meets: "comment_deliveries_delivery_check", literal: "'btw'"},
	"comment_deliveries.state":    {meets: "comment_deliveries_state_check", literal: "'sent'"},
	"comment_fallback_copies": {
		meets: "comment_fallback_copies_check, a session's copy or a target's, never both",
		rows:  []map[string]string{{"target": "null"}, {"session_id": "'seed-session'"}},
	},
	"comment_mentions.delivery": {meets: "comment_mentions_delivery_check", literal: "'btw'"},
	"comments": {
		meets: "comments_one_owner, an issue's comment and an artifact's; comments_turn_value, a turn on a comment of an ask",
		rows: []map[string]string{
			{"artifact_id": "null", "turn": "'human'"},
			{"artifact_id": "(select id from artifacts order by id limit 1)"},
		},
	},
	"core_outage_effects.operation":        {meets: "core_outage_effects_operation_check", literal: "'join'"},
	"dashboard_builds.owner_lock_protocol": {meets: "dashboard_builds_owner_lock_legacy_arrival, which refuses protocol 0 from 20261221082654_owner_lock_gate_retired", literal: "1"},
	"definitions": {
		meets: "definitions_one_subject, document subjects; the second row's artifact named here since the seed leaves nullable columns null",
		rows: []map[string]string{
			{"ask_id": "null"},
			{"artifact_id": "(select id from artifacts order by id limit 1)"},
		},
	},
	"delivery_intents.post_kind":   {meets: "delivery_intents_post_kind_check", literal: "'comment'"},
	"delivery_intents.reason":      {meets: "delivery_intents_reason_check", literal: "'mention'"},
	"delivery_intents.state":       {meets: "delivery_intents_state_check", literal: "'pending'"},
	"delivery_run_jobs.conclusion": {meets: "delivery_run_jobs_conclusion_check", literal: "'success'"},
	"delivery_runs.conclusion":     {meets: "delivery_runs_conclusion_check", literal: "'success'"},
	"delivery_runs.kind":           {meets: "delivery_runs_kind_check", literal: "'deploy'"},
	"delivery_settings": {
		meets: "delivery_settings_singleton_check, one row; delivery_settings_production_job_names_check, at least one job",
		rows:  []map[string]string{{"production_job_names": "'{deploy}'"}},
	},
	"deploys.commit_sha":           {meets: "deploys_commit_sha_check", literal: seedCommitSHA},
	"deploys.image_digest":         {meets: "deploys_image_digest_check", literal: "'sha256:' || repeat('0', 64)"},
	"deploys.program":              {meets: "deploys_program_check", literal: "'dispatch'"},
	"deploys.source":               {meets: "deploys_source_check", literal: "'route'"},
	"design_gates.step":            {meets: "design_gates_step_check", literal: "'spec'"},
	"embedding_window_states.kind": {meets: "embedding_window_states_kind_check", literal: "'document_block'"},
	"embeddings.kind":              {meets: "embeddings_kind_check", literal: "'issue'"},
	"events": {
		meets: "events_one_owner, an issue's event and an event of no owner",
		rows:  []map[string]string{{"artifact_id": "null", "project_key": "null"}, {}},
	},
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
	"github_repository_visibility.visibility": {meets: "github_repository_visibility_visibility_check", literal: "'PUBLIC'"},
	"going_plan_rows.state":                   {meets: "going_plan_rows_state_check", literal: "'waiting'"},
	"going_plans.state":                       {meets: "going_plans_state_check", literal: "'waiting'"},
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
	"issue_components.mode": {meets: "issue_components_mode_check and issue_components_check", literal: "'explicit'"},
	"issue_filings.class":   {meets: "issue_filings_class_check", literal: "'in_tree_at_design'"},
	"issue_links": {
		meets: "issue_links_check, an issue blocked by another",
		rows: []map[string]string{
			{"target_key": "(select max(key) from issues)"},
			{"target_key": "(select min(key) from issues)"},
		},
	},
	"issue_links.kind":                 {meets: "issue_links_kind_check", literal: "'blocked_by'"},
	"issue_role_holders.role":          {meets: "issue_role_holders_role_check", literal: "'implementer'"},
	"kept_delivery_expiries.post_kind": {meets: "kept_delivery_expiries_post_kind_check", literal: "'comment'"},
	"legion_reads": {
		meets: "legion_reads_check, a read that succeeded with no error and one that failed with its error",
		rows:  []map[string]string{{"error": "null"}, {"error": "'seed error'"}},
	},
	"merge_bot_merges.action":       {meets: "merge_bot_merges_action_check", literal: "'merge'"},
	"merge_bot_merges.refused_kind": {meets: "merge_bot_merges_refused_kind_check", literal: "'github_refused'"},
	"merge_bot_outcomes.kind":       {meets: "merge_bot_outcomes_kind_check", literal: "'landed'"},

	"merge_bot_pull_request_claims.body_issue_key": {meets: "merge_bot_pull_request_claims_body_issue_key_check", literal: "'ACME-1'"},

	"merge_bot_queue_actions.action": {meets: "merge_bot_queue_actions_action_check", literal: "'enqueue'"},
	"merge_bot_run_causes.verdict":   {meets: "merge_bot_run_causes_verdict_check", literal: "'leaves'"},
	"merge_bot_stagings.members":     {meets: "merge_bot_index_staging_prefixes, whose trigger reads the members as an array", literal: `'[{"number": 1, "head": "0123456789abcdef0123456789abcdef01234567"}]'`},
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
	"merge_window_stack_lending": {
		meets: "merge_window_stack_lending_check, whose lower layer and lender are different pull requests, " +
			"where the seed gives every integer column of a row the row's own number",
		rows: []map[string]string{
			{"lender_pr": "101"},
			{"lender_pr": "102"},
		},
	},
	"merge_window_verdicts.conclusion": {meets: "merge_window_verdicts_conclusion_check", literal: "'success'"},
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
	"message_deliveries.delivery": {meets: "message_deliveries_delivery_check", literal: "'btw'"},
	"message_deliveries.state":    {meets: "message_deliveries_state_check", literal: "'sent'"},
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
	"outbox_role_undelivered_notes.reason": {meets: "outbox_role_undelivered_notes_reason_check", literal: "'expired'"},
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
	"project_access.principal_kind":  {meets: "project_access_principal_kind_check", literal: "'person'"},
	"project_rank_orders.rank_order": {meets: "project_rank_orders_rank_order_check", literal: "'priority_first'"},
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
	"pull_request_heads.state":       {meets: "pull_request_heads_state_check", literal: "'open'"},
	"pull_request_reads_owed.reason": {meets: "pull_request_reads_owed_reason_check", literal: "'failure'"},
	"pull_request_reviews.state":     {meets: "pull_request_reviews_state_check", literal: "'APPROVED'"},
	"question_owner_revisions": {
		meets: "question_owner_revisions_one_owner, an issue's revision and an artifact's",
		rows: []map[string]string{
			{"artifact_id": "null"},
			{"issue_key": "null", "artifact_id": "(select id from artifacts order by id limit 1)"},
		},
	},
	"refs_decisions_forms_owed.kind":      {meets: "refs_decisions_forms_owed_kind_check", literal: "'comment'"},
	"refs_decisions_forms_seed_owed.kind": {meets: "refs_decisions_forms_seed_owed_kind_check", literal: "'comment'"},
	"refs_result_forms_owed.kind":         {meets: "refs_result_forms_owed_kind_check", literal: "'comment'"},
	"refs_store_forms_owed.kind":          {meets: "refs_store_forms_owed_kind_check", literal: "'comment'"},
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
	"search_items.kind":                     {meets: "search_items_kind_check", literal: "'issue'"},
	"search_records.fallback_reason":        {meets: "search_records_fallback_reason_check", literal: "'no_embedder'"},
	"search_records.source":                 {meets: "search_records_source_check", literal: "'/api/v1/search'"},
	"search_records.status":                 {meets: "search_records_status_check", literal: "'ok'"},
	"search_term_totals.snapshot":           {meets: "the type pg_snapshot, which the seed has no rule for", literal: "pg_current_snapshot()"},
	"search_text_versions.body_from":        {meets: "search_text_versions_body_from_check", literal: "'row'"},
	"search_text_versions.kind":             {meets: "search_text_versions_kind_check", literal: "'issue'"},
	"search_text_versions_spec.spec_vector": {meets: "search_text_versions_spec_spec_vector_check", literal: "'row'"},
	"server_processes.owner_lock_protocol":  {meets: "server_processes_owner_lock_legacy_arrival, which refuses protocol 0 from 20261221082654_owner_lock_gate_retired", literal: "1"},
	"spec_check_results.commit_sha":         {meets: "spec_check_results_commit_sha_check", literal: seedCommitSHA},
	"spec_check_results.verdict":            {meets: "spec_check_results_verdict_check", literal: "'pass'"},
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
	"write_suggestions": {
		meets: "write_suggestions_check, an issue's suggestion with no artifact; write_suggestions_check1, an issue's with no ask; write_suggestions_check2, the second row's issue",
		rows: []map[string]string{
			{"source_artifact_id": "null", "source_ask_id": "null"},
			{"source_issue_key": "(select max(key) from issues)"},
		},
	},
	"write_suggestions.role":        {meets: "write_suggestions_role_check", literal: "'related'"},
	"write_suggestions.source_kind": {meets: "write_suggestions_source_kind_check", literal: "'issue'"},
	"writing_check_events.outcome":  {meets: "writing_check_events_outcome_check", literal: "'rewrite_requested'"},
}

// seedTable is one table seedEveryTable writes, as the catalog describes it.
type seedTable struct {
	// name is the table as regclass prints it, which the seed's statements name it by; schema
	// and relname are its pg_namespace.nspname and pg_class.relname, which a refusal names it by
	// (pgconn.PgError's SchemaName and TableName).
	name, schema, relname string
	columns               []seedColumn
	keys                  []seedForeignKey
	// triggered says the table has an insert trigger of its own: a pg_trigger row that is not
	// tgisinternal and whose tgtype has the INSERT bit. The internal triggers of a foreign key,
	// which every table with one has, do not count.
	triggered bool
}

// seedColumn is one column of a seedTable, read from pg_attribute, pg_type and
// information_schema.columns: typed catalog columns, never a constraint's or a default's text.
type seedColumn struct {
	name    string
	notNull bool
	// filled says the table fills the column itself: a default, an identity or a generated
	// column, which the seed leaves to it.
	filled bool
	// typeName is pg_type.typname (int4, text, uuid), and category pg_type.typcategory (A for an
	// array).
	typeName, category string
	// sqlType is the column's type as format_type prints it, which a value is cast to.
	sqlType string
	// maxLength is a character column's length bound, 0 for none; typmod is the column's type
	// modifier, a vector's width.
	maxLength, typmod int
}

// seedForeignKey is one foreign key of a seedTable (pg_constraint contype f): its columns, from
// conkey, and the parent's columns each refers to, from confkey, in the key's order.
type seedForeignKey struct {
	name, parent           string
	columns, parentColumns []string
}

// seedEpoch is the time a seeded time column counts its days from.
var seedEpoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// seedEveryTable is a seed that writes rows into every table of the database conn is connected to
// but schema_migrations, so a migration of a reordered pair reads and rewrites rows as it does on
// a deployed database rather than an empty table, and logs through logf, each line starting
// "seed: ". It writes the tables in seedOrder's order: each after the tables its foreign keys
// (pg_constraint contype f) take a parent row from, but for a key whose columns its entry gives in
// every row (seedWritesKey). A table that already holds rows when the seed reaches it, rows its
// migration or a trigger wrote, gets none; every other table gets two rows, or the rows its entry
// of applyOrderSeedValues gives, less a later row that the table's own unique or check constraint
// refuses once an earlier row of the table has landed (seedRows). Each value of a row comes, in
// this order, from:
//
//  1. the table's entry, or the column's, in applyOrderSeedValues;
//  2. the table itself, where the column has a default (identity and generated columns
//     included), which it keeps;
//  3. nothing, in the second row, for a nullable column: so both a value and a null reach each
//     migration, but in a table the seed leaves with one row, which is compared on that row
//     alone, with no null row for its nullable columns;
//  4. a parent's row, for a column of a foreign key: the key's columns of the parent's first or
//     second row, sorted by their text, as the row is the table's first or second. A nullable
//     column of a key to the table itself is left null, and a NOT NULL one needs a table entry;
//  5. the column's type and the row's ordinal (seedTypeValue).
//
// A table on a cycle of foreign keys needs a table entry whose rows set the key that closes it. A
// row fires the table's triggers, as production's writes do, and seedOrder says which tables its
// order lets a trigger fill before the seed reaches them. Each table is written in a transaction
// of its own; a refusal that the seed does not drop rolls the table back and is logged, and the
// seed goes on with the next table, whose trigger may still fill it. Once every table is written,
// the seed answers an error that names each table holding no row, each with its refusal where it
// had one: the table, the constraint or trigger Postgres names and the error. So one run names
// every table it cannot fill. No constraint's text is read: the fix of such a refusal is an entry.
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

// seedTables reads every table the seed writes, dbcompare.TableNames' list without
// schema_migrations, with its columns, its foreign keys and whether it has an insert trigger of
// its own.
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
		where `+comparedRelations+`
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
	return tables, nil
}

// seedEntryRows is table's rows as its entry gives them, and whether it has a table entry.
func seedEntryRows(table string) ([]map[string]string, bool) {
	entry, ok := applyOrderSeedValues[table]
	if !ok || entry.rows == nil {
		return nil, false
	}
	return entry.rows, true
}

// seedEntryValue is the literal an entry gives column of table in row, a row of table's entry or
// nil, and whether one does.
func seedEntryValue(table, column string, row map[string]string) (string, bool) {
	if literal, ok := row[column]; ok {
		return literal, true
	}
	if entry, ok := applyOrderSeedValues[table+"."+column]; ok && entry.rows == nil {
		return entry.literal, true
	}
	return "", false
}

// seedWritesKey says whether the seed takes key's columns of table from a parent's row: not when
// its entries give every column of the key in every row, which then names no parent row the
// order must put first.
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

// seedOrder is the tables in the order the seed writes them. A table comes after every table its
// foreign keys take a parent row from (seedWritesKey), and a key to the table itself orders
// nothing. Among the tables whose parents are placed, it takes first a table of tier 0, one with
// an insert trigger of its own (triggered); then one of tier 1, a table that a tier-0 table needs
// through those keys, at any depth (needed); then one of tier 2, any other; within a tier, the
// first by name. Every table that a table of tier 0 or 1 needs is itself in tier 0 or 1, so every
// table of those tiers comes before every table of tier 2.
//
// The order reads the catalog alone, so it does not know which table a trigger fills. A table
// with no insert trigger of its own that an insert trigger fills, and that no tier-0 table needs,
// is in tier 2: it comes after the trigger's table, so it already holds the rows the trigger
// wrote when the seed reaches it. A table that an insert trigger fills but that has an insert
// trigger of its own, or that a tier-0 table needs, is in tier 0 or 1, and the seed can reach it
// before the trigger's table.
//
// An entry's literal that reads another table through a subquery, as
// `(select id from artifacts order by id limit 1)` does, reads that table as the seed has left
// it. The table is written first where it, and each table it needs through those keys at any
// depth, is either a table the entry's table needs or in a lower tier than the entry's table, or
// in its tier and before it by name; elsewhere the entry can read it empty.
//
// Tables on a cycle of such keys are an error that names them.
func seedOrder(tables map[string]*seedTable) ([]*seedTable, error) {
	parents := map[string][]string{}
	for name, table := range tables {
		for _, key := range table.keys {
			if key.parent != name && tables[key.parent] != nil && seedWritesKey(table, key) {
				parents[name] = append(parents[name], key.parent)
			}
		}
	}
	// needed is every table that a table with an insert trigger needs through those keys, at any
	// depth.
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
	// tier is the rank of a table whose parents are placed: the lowest is written first.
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
			return nil, fmt.Errorf("the foreign keys of %s form a cycle, so no one of them can be written first: give one of them a table entry in applyOrderSeedValues whose rows set the key that closes the cycle",
				strings.Join(cycle, ", "))
		}
		placed[ready] = true
		order = append(order, tables[ready])
	}
	return order, nil
}

// reachesItself says whether table is its own ancestor through parents, among the tables not yet
// placed.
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

// seedRows writes table's rows (seedEveryTable) and logs through logf. It first reads whether the
// table already holds rows, before it reads anything of the table's column types for a row: a
// table that holds rows when the seed reaches it, rows its migration or a trigger wrote, gets
// none, and the log names it with the count of its rows. Every other table is written in one
// transaction, and each row in a savepoint of it (pgx.BeginFunc on the transaction), so a refused
// row is rolled back alone. A row that a unique constraint (SQLSTATE 23505) or a check constraint
// (23514) of the table itself refuses while the table already holds a row is dropped, and the log
// names the table, the row's number, the constraint and the error: the table held no row when the
// seed reached it, so it holds one exactly when an earlier row of this table's seed has landed.
// The error must name a constraint and match the table's schema and relname (seedTable).
// The code alone, or a constraint of another table, is not enough to drop the row.
// A refusal while no row has landed, any other refusal, and a refusal at the commit roll the
// whole transaction back and are the error seedRows answers, naming the table, the row or the
// commit, the error and the constraint or trigger Postgres names. A deferred constraint trigger
// fires at that commit, after the rows' savepoints, so a row it refuses is never dropped. The log
// also names each table the seed leaves with one row, the one row it wrote, which is compared on
// that row alone, with no null row for its nullable columns.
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

// parentKeys is key's parent columns of the parent's first two rows whose columns of the key are
// all set, each as its text, sorted by that text.
func parentKeys(ctx context.Context, conn *pgx.Conn, key seedForeignKey) ([][]string, error) {
	texts := make([]string, len(key.parentColumns))
	set := make([]string, len(key.parentColumns))
	for i, column := range key.parentColumns {
		quoted := pgx.Identifier{column}.Sanitize()
		texts[i] = quoted + "::text"
		set[i] = quoted + " is not null"
	}
	// The keys are sorted by the array of their texts, the select's first column: an output name
	// in an order by expression would read a column of the parent of the same name instead.
	read, err := conn.Query(ctx, "select array["+strings.Join(texts, ", ")+"] from "+key.parent+
		" where "+strings.Join(set, " and ")+" order by 1 limit 2")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(read, pgx.RowTo[[]string])
}

// seedInsert is the insert of table's row numbered ordinal (seedEveryTable's sources, in order),
// with its arguments: an entry's literal stands in the statement as written, and every other value
// is an argument cast from its text to the column's type.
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

// seedKeyOf is the first of table's foreign keys, by name, that column belongs to.
func seedKeyOf(table *seedTable, column string) (seedForeignKey, bool) {
	for _, key := range table.keys {
		if slices.Contains(key.columns, column) {
			return key, true
		}
	}
	return seedForeignKey{}, false
}

// seedTypeValue is the text of the value the seed gives column of table in the row numbered
// ordinal, from the column's type alone: an integer or a number the ordinal; text, bytea and
// tsvector `<table>.<column> <ordinal>`, cut to the column's length; a boolean true in the first
// row and false in the second; a uuid made from the table, the column and the ordinal; a time
// seedEpoch plus the ordinal in days; json `{"seed": <ordinal>}`; an array empty; a vector or a
// halfvec zeros of its width. bytea and tsvector read the text as their own input does (its
// bytes, its words): the schema holds many columns of each, and an entry for each would meet no
// constraint, only the type. A type it has no value for is an error naming the table, the column
// and the type.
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

// seedStatements is a seed that runs each statement on the seeded database: the crafted rows
// write their own, into tables their sets create with no row, so a comparison that left the seed
// out would find both orders empty and pass a pair that diverges.
func seedStatements(statements ...string) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error { return applyStatements(ctx, conn, statements) }
}

// craftedSet is a set of migrations, each file's name under migrations/ to its text, with the
// files of more added to it.
func craftedSet(files map[string]string, more ...map[string]string) fstest.MapFS {
	set := fstest.MapFS{}
	for _, group := range append([]map[string]string{files}, more...) {
		for name, text := range group {
			set["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
		}
	}
	return set
}

// requirePairs fails t unless result's pairs are want, each an added file and the base's file.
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

// requireDifferenceNames fails t unless result found a difference whose text holds each of want.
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

// seedProbe makes an empty database, creates a crafted row's tables in it with statements
// (applyStatements), and runs seedEveryTable on it with a log function that records each line and
// passes it to t.Log. It answers the database, the lines the seed logged and the seed's error.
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

// requireSeedRows fails t unless each table of want holds its count of rows in store.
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

// requireSeedError fails t unless seeded, the seed's error, is not nil and its text holds each of
// want.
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

// requireSeedLine fails t unless one line of lines, the seed's log, holds each of want.
func requireSeedLine(t *testing.T, lines []string, want ...string) {
	t.Helper()
	for _, line := range lines {
		if !slices.ContainsFunc(want, func(text string) bool { return !strings.Contains(line, text) }) {
			return
		}
	}
	t.Errorf("no line of the seed's log holds each of %q; it logged:\n%s", want, strings.Join(lines, "\n"))
}

// requireNoSeedLine fails t for each line of lines, the seed's log, that holds text.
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
// migration or a trigger wrote, needs no entry in applyOrderSeedValues, and nor does a later row
// that the table's own unique or check constraint refuses, which the seed drops; a pull request
// whose table, constraint, trigger or column type refuses any other row, and so leaves a table
// with no row, adds its entry (seedEveryTable, seedRows). The crafted rows hold the seed to its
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

	// The shape of issue_resolved_fill: the creating statements insert the table's one row, whose
	// xid8 column the seed has no value for. A seed that read the column's type for a row of the
	// table would log a refusal of its row 1 in place of the line that it writes the table none;
	// the seed itself would still pass, since the table holds its own row when the seed judges it.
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

	// The shape of issue_sessions_fill: a singleton key that defaults to true and must be true, so
	// the seed's second row meets its first on the key.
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

	// A one-row table of another shape: a key that must be 1, which the seed's second row, 2,
	// breaks.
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

	// seedRows drops a refused row only while the table already holds a row: a check constraint
	// that refuses the first row fails the table, and the error names the constraint.
	t.Run("a first row that a check constraint refuses fails the table naming the constraint", func(t *testing.T) {
		t.Parallel()
		store, lines, seeded := seedProbe(t, "create table seed_probe_first_check (n integer not null check (n < 0))")
		requireSeedError(t, seeded, "seed_probe_first_check holds no row after the seed: seed_probe_first_check refuses the seed in its row 1: ",
			"the constraint is seed_probe_first_check_n_check")
		requireSeedRows(t, store, map[string]int{"seed_probe_first_check": 0})
		requireNoSeedLine(t, lines, "seed_probe_first_check drops")
	})

	// A second row refused for any other reason is not dropped: the refusal rolls the table's
	// transaction back, so the table ends with no row, and the seed's error names it with the
	// refusal. Each refusal comes from the table, by a sequence's volatile default or a trigger,
	// never from an entry of applyOrderSeedValues, which the tests share while they run in
	// parallel. A unique or a check violation's code is not enough for a drop: a trigger that
	// raises one names no constraint, and a trigger's insert that another table's key refuses
	// names that table, by its relname and its schema, so the source is refused and rolled back,
	// and the other table, written later, takes the seed's own two rows.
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

	// A trigger's raise can name the seeded table's own schema and table and a unique violation's
	// code, yet name no constraint, so the seed does not drop the row it refuses.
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

	// The store's README: a deferred constraint trigger fires at the table's commit, after each
	// row's savepoint, so the seed drops no row that such a trigger refuses, even with a unique
	// violation's code: the refusal rolls back every row of the table.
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

	// The order rule: seed_probe_order_c_source's insert trigger fills seed_probe_order_a_filled,
	// which has no foreign key to it and sorts first by name, and seed_probe_order_c_source needs
	// a row of seed_probe_order_b_parent, which has no trigger and sorts after the filled table.
	// The seed writes the parent and the source first, so the filled table holds the trigger's two
	// rows when the seed reaches it and takes none of the seed's: four rows would mean the seed
	// wrote it first.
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

	// The order counts only the insert triggers that pg_trigger marks not tgisinternal
	// (seedTables): a filled table whose foreign key gives it an internal insert trigger, and
	// which sorts before the source, is still written after the source, so it holds the
	// trigger's two rows and none of the seed's.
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

	// The order's tiers: seed_probe_tier_a_filled has no trigger and sorts first by name, and
	// seed_probe_tier_c_child, which has an insert trigger, needs a row of it, so it is a table a
	// trigger's table needs. seed_probe_tier_b_source's insert trigger fills it, and the source,
	// whose parents are placed from the start, is written before it all the same: the filled
	// table holds only the source's two rows when the seed reaches it, and the child takes its
	// two rows from them. Four rows in the filled table would mean the seed wrote it first.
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

	// The order counts only the triggers whose tgtype has the INSERT bit (seedTables): a filled
	// table with an update trigger of its own, which sorts before the source, is still written
	// after the source, so it holds the trigger's two rows and none of the seed's.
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

	// The judgment at the end: seed_probe_late_a_filled and seed_probe_late_b_source each have an
	// insert trigger, so the name order reaches the filled table first, while it is empty, and
	// refuses the seed's row, since the seed has no value for its xid8 column. The source's
	// trigger then fills it, so once every table is written the seed answers no error; the refusal
	// is in its log.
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

// The base the run's tree lands onto and the run's head agree in both orders over the seed's rows
// (applyOrderSets).
func TestTheAddedAndMergedMigrationsAgreeInBothOrders(t *testing.T) {
	t.Parallel()
	baseSet, base, headSet, head := applyOrderSets(t)
	t.Logf("apply order: base %s (%s); head %s (%s)", base, migrationSetDigest(t, baseSet), head, migrationSetDigest(t, headSet))
	result := compareApplyOrders(t, context.Background(), baseSet, headSet, seedEveryTable(t.Logf), nil)
	if result.difference != "" {
		t.Error(result.difference)
	}
}

// applyOrderSets is the base the run's tree lands onto and the run's head, each with a line naming
// it for the log. The base is DISPATCH_MIGRATION_BASE where a caller sets it, else the change
// base's migrations that @dispatch_migrations_base holds (changeBaseMigrations). The head is
// DISPATCH_MIGRATION_HEAD where set, else the migrations this binary embeds, the tree the run
// tests. A commit either variable names is read with git from the real checkout, not Bazel's
// runfiles tree. Bazel passes neither, so its run reads declared inputs alone and its key holds the
// two sets, not the base's commit id.
func applyOrderSets(t *testing.T) (baseSet fs.FS, base string, headSet fs.FS, head string) {
	t.Helper()
	// This comparison reads the fetched commits, so every git child stands in the checkout
	// rather than Bazel's runfiles directory and writes nothing there.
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
	if revision := os.Getenv("DISPATCH_MIGRATION_BASE"); revision != "" {
		baseSet, base = migrationsAt("base", revision, true)
	} else {
		baseSet, base = changeBaseMigrations(t)
	}
	headSet, head = fs.FS(migrationFiles), "the migrations this binary embeds"
	if revision := os.Getenv("DISPATCH_MIGRATION_HEAD"); revision != "" {
		headSet, head = migrationsAt("head", revision, false)
	}
	return baseSet, base, headSet, head
}

// applyOrderPackage is this package's directory below the repository's root, where a commit and
// the change base's repository hold its migrations/.
const applyOrderPackage = "packages/envoy/internal/dispatch/store"

// migrationSetDigest is the count of the files of set's migrations/ and the sha256 of the lines
// `<the file's sha256>  <its name>`, one a file in name order, as sha256sum writes them, so a
// reader recomputes it with git and sha256sum for the commit it expects the test to have compared.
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

// dropCensusCompanions leaves out of a base's files the census companions that a base predating
// their removal still holds, which its loader accepted; the head must satisfy today's loader.
func dropCensusCompanions(files fstest.MapFS) {
	for name := range files {
		if strings.HasSuffix(name, ".census.sql") {
			delete(files, name)
		}
	}
}

// changeBaseMigrations reads the change base's migrations from @dispatch_migrations_base
// (bazel/change_base.bzl), the repository that MODULE.bazel fills from LEGION_BASE_SHA, the change
// base CI names (.github/scripts/with-legion-base.sh), and whose state file
// DISPATCH_MIGRATION_BASE_STATE names in the test's runfiles: under state base, each file of the
// base's migrations/, served as migrations/, and a line naming it for the log. A run with no such
// repository, or whose repository holds no base (state none or unset), named no base, which skips
// the test outside CI and fails it in CI.
func changeBaseMigrations(t *testing.T) (fs.FS, string) {
	t.Helper()
	dir := filepath.Join(changeBaseDirectory(t), "files", filepath.FromSlash(applyOrderPackage), "migrations")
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

// changeBaseDirectory is the directory of @dispatch_migrations_base whose state file
// DISPATCH_MIGRATION_BASE_STATE names, once that state says it holds a base: changeBaseMigrations
// reads the base's migrations there, and changeBaseNoLongerOwed its list of indexes no longer owed.
func changeBaseDirectory(t *testing.T) string {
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
	return filepath.Dir(stateFile)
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
	program, err := exec.LookPath("pg_dump")
	if err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH, and this test dumps each schema with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	unrestricted := func(store *Store) string {
		dump, err := exec.Command(program, "--schema-only", "--dbname="+store.Pool.Config().ConnString()).Output()
		if err != nil {
			t.Fatalf("pg_dump --schema-only with no --restrict-key: %v", err)
		}
		return string(dump)
	}
	if unrestricted(first) == unrestricted(second) {
		t.Fatal("pg_dump with no --restrict-key wrote two equal dumps, so the test shows no restrict key left out")
	}

	if difference := applyOrderDifference(t, ctx, first, second, nil, nil); difference != "" {
		t.Errorf("one order applied twice differs: %s", difference)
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
		// The hook runs on one clone at a time, so the map needs no lock.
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
	}
	result := compareApplyOrders(t, context.Background(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_default_1.up.sql": "alter table t alter column c set default 1"}),
		seedStatements("insert into t (c) values (0)"), nil)
	requirePairs(t, result, [2]string{"0002_default_1.up.sql", "0003_default_2.up.sql"})
	requireDifferenceNames(t, result, "0002_default_1.up.sql", "0003_default_2.up.sql",
		"\n-    c integer DEFAULT 1\n", "\n+    c integer DEFAULT 2\n")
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

// The real path, at a head that adds no migration: the base is the set this binary embeds without
// 20261125163551_asks_node_index (its up and down files), as a branch that added that migration
// before every later one merged would see it, and the head is the whole set.
// The pairs are that migration and every later one,
// and the comparison runs over the seed of the real prefix's tables, a non-transactional index in
// the runner, and the dumps and digests of every real table, and finds both orders equal.
// Both sides leave out the set's baselines (pgmigrate.WithoutBaselines): its subject is one pair of
// ordinary files, and a base that lacks a file a baseline covers is a set Load refuses, while a
// baseline in the head alone would be one more added migration, paired with every file above it.
func TestTheApplyOrderTestAgreesOnARealPairOfTheSet(t *testing.T) {
	t.Parallel()
	const added, addedVersion = "20261125163551_asks_node_index.up.sql", 20261125163551
	set := pgmigrate.WithoutBaselines(migrationFiles, "migrations")
	base := migrationSubset(t, set, func(version int) bool { return version != addedVersion })
	result := compareApplyOrders(t, context.Background(), base, set, seedEveryTable(t.Logf), nil)
	var want [][2]string
	for _, migration := range shippedMigrations(t) {
		if migration.Version > addedVersion && migration.Baseline == nil {
			want = append(want, [2]string{added, migration.Name})
		}
	}
	requirePairs(t, result, want...)
	if result.difference != "" {
		t.Error(result.difference)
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
		// The hook runs on one clone at a time, so the map needs no lock.
		transactions := map[string][]int{}
		result := compareApplyOrders(t, context.Background(), craftedSet(base), head, seedStatements(),
			func(ctx context.Context, order string, store *Store) error {
				var count int
				err := store.Pool.QueryRow(ctx, "select count(distinct applied_at) from schema_migrations").Scan(&count)
				transactions[order] = append(transactions[order], count)
				return err
			})
		requirePairs(t, result, [2]string{"0001_v.up.sql", "0002_t.up.sql"}, [2]string{"0001_v.up.sql", "0003_u.up.sql"})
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

// applyOrderBaselineAdded is the migration the head adds over applyOrderBaselineBase's base, below
// its 0006_w: it adds one to each n of t, and 0006_w adds two, so the pair commutes.
const applyOrderBaselineAdded = "update t set n = n + 1;\n"

// applyOrderBaselineBase is a base whose prefix holds a baseline: 0002_t and 0003_u create t and u,
// 0004_baseline covers both and creates them, and a table of its own besides
// (baselineRunnerCheckpoint), which a database the baseline built holds and one built file by file
// does not, and 0006_w adds two to each n of t. Where edit is true, 0003_u in the base is a
// permitted edit of the text the baseline pinned: a comment added, and the replaces line naming
// that text. It answers the base's files and the record the baseline pins for 0003_u.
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

// compareOverABaselineBase compares base, one of applyOrderBaselineBase's, with base and
// applyOrderBaselineAdded as 0005_x, over the seeded row t.n = 1: one pair, 0005_x and 0006_w. Each
// clone must hold the baseline's own table, so the seeded prefix was built from the baseline; then
// hook, where it is not nil, runs on the clone.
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
	// The hook runs on one clone at a time, so the map needs no lock.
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
