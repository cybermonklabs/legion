package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// The later-migrations rule keeps a migration after a marked build off the build's index. It runs
// the added migrations through the runner on a database where each marked build is owed, as a
// deployed database stands where its table is large, and reads from that database's catalog what
// each statement relies on and what it leaves of each owed build: the statement reader only finds
// each statement, its kind and the names it writes.

// storeTaskFirst is the route of a refusal of a statement that relies on a marked unique build.
const storeTaskFirst = "a store task runs such a statement once the catalog reads the index valid, never a migration"

// laterCase is one run of the rule: files, each an added migration (named addedName), after the
// embedded set on a copy of its seeded template where onEmbedded, else after base, each a migration
// of its own (named baseName) that an empty database applies before the rule runs, with madeKeys
// reading which statement made each key; the retired list; noLongerOwed, the indexes the base lists
// as no longer owed beside the release's own, and changeLists, those only the change adds to the
// list; and listed, each added file, counted from 1, whose text the guard's list of admitted texts
// holds, with the entry's reason.
type laterCase struct {
	files                 []string
	onEmbedded            bool
	base                  []string
	retired, noLongerOwed []string
	changeLists           []string
	listed                map[int]string
}

// baseName is the name of the nth file of a laterCase's base, counted from 1.
func baseName(n int) string {
	return fmt.Sprintf("%d_base.up.sql", 20991230000000+n)
}

// laterRefusals runs c and answers its refusals, on the embedded set after oweStanding.
func laterRefusals(t *testing.T, c laterCase) []string {
	t.Helper()
	ctx := context.Background()
	fsys := fstest.MapFS{}
	for i, sql := range c.base {
		fsys[baseName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	var database *Store
	var err error
	var made map[uint32]string
	switch {
	case c.onEmbedded:
		template := seededEmbeddedTemplate(t)
		database, made = openTemplateCopy(t, adminDatabaseURL(t), template.name), template.made
	default:
		database = openEmptyTestStore(t)
		if len(c.base) > 0 {
			if database.migrations, err = pgmigrate.LoadBuilt(fsys, "."); err != nil {
				t.Fatalf("load the base: %v", err)
			}
			check := &madeKeys{}
			database.statementCheck = check
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("apply the base: %v", err)
			}
			database.statementCheck = nil
			if made, err = check.keys(ctx, database.Pool); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, sql := range c.files {
		fsys[addedName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	if c.onEmbedded {
		database.migrations, err = extendedMigrations(fsys)
	} else {
		database.migrations, err = pgmigrate.LoadBuilt(fsys, ".")
	}
	if err != nil {
		t.Fatalf("load the set: %v", err)
	}
	database.noLongerOwed = slices.Concat(c.noLongerOwed, c.changeLists)
	for n, reason := range c.listed {
		database.admitted = append(database.admitted, pgmigrate.AdmittedText{Version: 20991231000000 + n, Checksum: tokenChecksum(t, c.files[n-1]), Reason: reason})
	}
	if c.onEmbedded {
		oweStanding(t, ctx, database)
	}
	return laterMigrationRefusals(t, ctx, database, c.retired, slices.Concat(NoLongerOwedIndexes(), c.noLongerOwed), made)
}

// oweStanding drops each index of database's owed set (Store.OwableIndexes) that stands, and keeps
// each one's row of index_build_declarations, as a deployed database stands where each such table
// is large.
func oweStanding(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
	_, standing := standingOwableIndexes(t, database)
	if len(standing) == 0 {
		return
	}
	names := make([]string, len(standing))
	for i, index := range standing {
		names[i] = index.Sanitize()
	}
	if _, err := database.Pool.Exec(ctx, "drop index "+strings.Join(names, ", ")); err != nil {
		t.Fatalf("drop the owed indexes: %v", err)
	}
}

// CI's check of a change: the migrations this binary embeds, the head, applied by the runner over a
// database migrated through the change base's set and seeded, on which each index of the head's
// owed set is owed, judged against the change base's list of indexes no longer owed. The rule
// refuses nothing the change adds.
func TestAddedMigrationsOfTheChangeKeepOffTheOwedIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	template := seededChangeBaseTemplate(t)
	database := openTemplateCopy(t, adminDatabaseURL(t), template.name)
	oweStanding(t, ctx, database)
	if got := laterMigrationRefusals(t, ctx, database, nil, changeBaseNoLongerOwed(t), template.made); len(got) != 0 {
		t.Errorf("the change's added migrations: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
}

// PostgreSQL keeps the overload of a domain named "int4[]" apart from the overload of integer[], so a
// later migration's harmless overload of that domain leaves standing the base's integer[] overload
// whose body runs an insert … on conflict on a marked unique build's key, and a call of it with an
// integer array runs that body. A plain unique build holds the key, so the real run succeeds and
// only the rule's read of the body names the call. The controls are a domain of another name, and
// a redefinition of the integer[] overload spelled int[], which replaces its body.
func TestAddedMigrationsCallOfAnOverloadAQuotedTypeNameLeavesStandingReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	base := func(domain string) []string {
		return []string{ibTables + ";\ncreate unique index ib_t_ab_plain on ib_t (a, b);\ncreate domain " + domain + " as integer;\n" +
			"create function ib_f(integer[]) returns void language plpgsql as $$ " + ibUpsertBody + " $$"}
	}
	harmless := func(definition string) string {
		return definition + " returns void language plpgsql as $$ begin return; end $$"
	}
	const call = "select ib_f(array[1])"
	runLaterRows(t, []laterRow{
		{name: `a harmless overload of the domain "int4[]"`,
			laterCase: laterCase{base: base(`"int4[]"`), files: []string{ibBuild, harmless(`create function ib_f("int4[]")`), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: a harmless overload of a domain of another name",
			laterCase: laterCase{base: base("ib_d"), files: []string{ibBuild, harmless("create function ib_f(ib_d)"), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: a harmless redefinition of the integer[] overload spelled int[]",
			laterCase: laterCase{base: base(`"int4[]"`), files: []string{ibBuild, harmless("create or replace function ib_f(int[])"), call}}},
	})
}

// changeBaseNoLongerOwed is the change base's list of indexes no longer owed (NoLongerOwedIndexesIn),
// read where applyOrderSets reads the base's migrations: with git at DISPATCH_MIGRATION_BASE, else
// in the directory of @dispatch_migrations_base that changeBaseDirectory checks, whose paths must
// name the list. A base that holds no list lists nothing.
func changeBaseNoLongerOwed(t *testing.T) []string {
	t.Helper()
	if revision := os.Getenv("DISPATCH_MIGRATION_BASE"); revision != "" {
		root := testbaseline.Git(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
		commit := testbaseline.Git(t, root, "rev-parse", "--verify", revision+"^{commit}")
		if testbaseline.Git(t, root, "ls-tree", commit, "--", NoLongerOwedIndexesFile) == "" {
			return nil
		}
		return NoLongerOwedIndexesIn(testbaseline.Git(t, root, "show", commit+":"+NoLongerOwedIndexesFile))
	}
	dir := changeBaseDirectory(t)
	paths, err := os.ReadFile(filepath.Join(dir, "paths"))
	if err != nil {
		t.Fatalf("read the paths @dispatch_migrations_base reads: %v", err)
	}
	if !slices.Contains(strings.Fields(string(paths)), NoLongerOwedIndexesFile) {
		t.Fatalf("@dispatch_migrations_base reads no %s, so the rule cannot read the change base's list of indexes no longer owed: add the path to its paths in MODULE.bazel", NoLongerOwedIndexesFile)
	}
	text, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(NoLongerOwedIndexesFile)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		t.Fatalf("read the change base's %s: %v", NoLongerOwedIndexesFile, err)
	}
	return NoLongerOwedIndexesIn(string(text))
}

// The change base's list of indexes no longer owed is read from the base input the migrations are
// read from, under the same state check: a base whose state is none names no base, so on GitHub
// Actions the read fails naming that state rather than reading its list, and a base whose state is
// base gives both its migrations and its list.
func TestChangeBaseReadersUseTheSameValidatedInput(t *testing.T) {
	const childEnv = "DISPATCH_CHANGE_BASE_READER_CHILD"
	if os.Getenv(childEnv) == "1" {
		changeBaseNoLongerOwed(t)
		return
	}
	root := t.TempDir()
	t.Setenv("RUNFILES_DIR", root)
	t.Setenv("DISPATCH_MIGRATION_BASE_STATE", "base/state")
	t.Setenv("DISPATCH_MIGRATION_BASE", "")
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(root, "base", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("paths", applyOrderPackage+"/migrations/\n"+NoLongerOwedIndexesFile+"\n")
	write("files/"+applyOrderPackage+"/migrations/0001_t.up.sql", "create table t (k integer)")
	write("files/"+NoLongerOwedIndexesFile, "# No longer read\npublic.t_k\n")

	write("state", "none\n")
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestChangeBaseReadersUseTheSameValidatedInput$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"=1", "GITHUB_ACTIONS=true", "TEST_TOTAL_SHARDS=")
	output, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "@dispatch_migrations_base's state is none") {
		t.Fatalf("a base whose state is none returned %v:\n%s\nwant a refusal naming its state", err, output)
	}

	write("state", "base\n")
	migrations, _ := changeBaseMigrations(t)
	text, err := fs.ReadFile(migrations, "migrations/0001_t.up.sql")
	if err != nil || string(text) != "create table t (k integer)" {
		t.Fatalf("read migrations %q, %v; want the base's migration", text, err)
	}
	if got := changeBaseNoLongerOwed(t); !slices.Equal(got, []string{"public.t_k"}) {
		t.Fatalf("read no-longer-owed indexes %q; want [public.t_k] from the same base", got)
	}
}

// laterMigrationRefusals runs the rule on database, whose set (Store.migrationSet) adds to what the
// database records the migrations the rule judges, with made, each key of the base that its
// baseline or a create table made (madeKeys), and noLongerOwed, the base's list of indexes no
// longer owed, by which it judges whether an index is owed, so that an index only the change
// lists stays owed (the store's own list, which the runner and the job read, is the head's), and
// answers each refusal, which names an added migration, and its line where a statement decides
// it, or the retired list, and the index:
//
//   - The written-target rule (markedBuildRefusals) over the whole set.
//   - The runner applies each added migration, a transactional one a top-level statement at a
//     time, with each marked build recorded as owed (markedBuildBytes above the bound), and the
//     rule's statement check reads the catalog around each statement (laterCheck).
//   - A migration that fails is refused: the guard's refusal names it, else PostgreSQL's error and
//     the statement's line.
//   - Once every added migration is applied, the job's build path (BuildOwedIndexes) builds the
//     owed set, and each build it refuses for good is refused.
//   - Each entry of retired that a marked build declares and noLongerOwed leaves out is refused.
func laterMigrationRefusals(t *testing.T, ctx context.Context, database *Store, retired, noLongerOwed []string, made map[uint32]string) []string {
	t.Helper()
	set, err := database.migrationSet()
	if err != nil {
		t.Fatalf("load the set: %v", err)
	}
	recorded, err := database.prepareVersionTable(ctx, set)
	if err != nil {
		t.Fatalf("read the recorded versions: %v", err)
	}
	retired = slices.Concat(RetiredIndexes(), retired)
	check := newLaterCheck(set, func(version int) bool { return !recorded[version] }, retired, noLongerOwed, made)
	refusals := markedBuildRefusals(set, retired, noLongerOwed)
	database.statementCheck = check
	database.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) {
		return database.LargeTableBytes() + 1, nil
	}
	ran := database.Migrate(ctx)
	if check.err != nil {
		t.Fatalf("the later-migrations rule's own read failed: %v", check.err)
	}
	refusals = append(refusals, check.refusals...)
	if ran != nil {
		refusals = append(refusals, check.failure(ran)...)
	} else {
		refusals = append(refusals, check.jobRefusals(t, ctx, database, cmp.Or(check.lastAdded(), "the base"))...)
	}
	refusals = append(refusals, retirementRefusals(check.builds, retired, noLongerOwed, listFirst)...)
	return withoutRepeats(refusals)
}

// laterConn is what the runner hands a statement check: a migration's transaction, or a marked
// migration's connection.
type laterConn interface {
	pgmigrate.Querier
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

// indexKey is a unique index's key as the catalog holds it: its table's oid and its key columns'
// attnums in the index's order, an expression's 0.
type indexKey struct {
	relid   uint32
	columns []int16
}

// same says whether k is the key of relid whose columns, in any order, are columns.
func (k indexKey) same(relid uint32, columns []int16) bool {
	return k.relid == relid && slices.Equal(slices.Sorted(slices.Values(k.columns)), slices.Sorted(slices.Values(columns)))
}

// laterCheck is the rule's statement check (Store.statementCheck). Around each statement of an
// added migration it reads, on the migration's transaction or connection:
//
//   - before a transactional statement, where a marked unique build stands before the migration,
//     a trial in a savepoint it rolls back: each such build's key built under the build's own
//     name, where no relation holds that name, by its table's oid and its columns' attnums, so a
//     rename of the table or a column reaches it, then the statement. A foreign key the trial
//     makes whose referenced key is that key, and a constraint that takes such an index (using
//     index), rely on the build. So does each insert … on conflict (pgmigrate.DML's Conflicts) of
//     each statement the reader places in the statement, at top level, in a do body or an execute
//     template, in the body of a function or trigger function it defines (pgmigrate.ReadPieces),
//     or in the body of a function it calls (pgmigrate.DefinedBelow and FollowCalls): PostgreSQL
//     resolves its table, through a view to its base table, and its arbiters (explain), and an
//     arbiter of that key, or no conflict target on the build's table, relies on the build; one
//     the catalog cannot resolve relies on each such build. A key that a primary key or unique
//     constraint holds that no guard can refuse is no reliance while that constraint, by its oid,
//     stands: one that the base's baseline made, or that a create table made with its table, in
//     the base or in the change (madeKeys). A key that an alter table adds, in the change or in
//     any migration after the baseline, holds it for nobody, since the guard can refuse it on a
//     table above the bound and a superseded entry then leaves only the marked build;
//   - after each statement, each primary key and unique constraint the statement made with its
//     table;
//   - after a marked build, its declaration (declare);
//   - after each migration, each build owed through it, run without concurrently in a savepoint it
//     rolls back, and its table and columns read by oid and attnum against its declaration
//     (moved): the first migration after which one fails, or after which its table or a column
//     its statement names is not the one it declared, is refused.
type laterCheck struct {
	set                   []pgmigrate.Migration
	added                 func(version int) bool
	retired, noLongerOwed []string
	builds                []*markedBuild
	calls                 *callLookup
	keys                  map[*markedBuild]indexKey
	declared              map[*markedBuild]declared
	made                  madeKeys
	failed                map[*markedBuild]bool
	started               bool
	at                    struct {
		migration pgmigrate.Migration
		piece     int
	}
	refusals []string
	err      error
}

// declared is what the check read of a marked build where the build was declared: its table's oid,
// 0 where no table of its name stood, and the attnum and name of each column of that table its
// statement names.
type declared struct {
	relid   uint32
	attnums []int16
	names   []string
}

// newLaterCheck is the check of set, of which added says which versions the run adds, with made,
// each key of the base that holds its key for sure, by oid, and the statement that made it
// (madeKeys), which the check copies before it adds the change's.
func newLaterCheck(set []pgmigrate.Migration, added func(version int) bool, retired, noLongerOwed []string, made map[uint32]string) *laterCheck {
	ordered := inVersionOrder(set)
	return &laterCheck{set: ordered, added: added, retired: retired, noLongerOwed: noLongerOwed, builds: markedBuildsOf(ordered), calls: newCallLookup(ordered),
		keys: map[*markedBuild]indexKey{}, declared: map[*markedBuild]declared{}, made: madeKeys{made: maps.Clone(made), started: true}, failed: map[*markedBuild]bool{}}
}

// fault records err, a failure of the rule's own read, which fails the run and the test.
func (c *laterCheck) fault(err error) error {
	if err != nil && c.err == nil {
		c.err = err
	}
	return err
}

func (c *laterCheck) refuse(migration pgmigrate.Migration, line int, text string) {
	at := migration.Name
	if line > 0 {
		at = fmt.Sprintf("%s line %d", migration.Name, line)
	}
	c.refusals = append(c.refusals, at+": "+text)
}

// lastAdded is the name of the last added migration, or "" where the set adds none.
func (c *laterCheck) lastAdded() string {
	for _, m := range slices.Backward(c.set) {
		if c.added(m.Version) {
			return m.Name
		}
	}
	return ""
}

// owed says whether b's index is owed before the migration of version runs (owedBefore).
func (c *laterCheck) owed(b *markedBuild, version int) bool {
	return owedBefore(b, version, c.retired, c.noLongerOwed)
}

func (c *laterCheck) before(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	conn, ok := q.(laterConn)
	if !ok {
		return c.fault(fmt.Errorf("the runner hands the statement check a %T, which begins no savepoint", q))
	}
	if !c.started {
		c.started = true
		if err := c.start(ctx, conn); err != nil {
			return c.fault(err)
		}
	}
	c.at.migration, c.at.piece = migration, piece
	if err := c.made.before(ctx, conn, migration, piece); err != nil {
		return c.fault(err)
	}
	if migration.NonTransactional || len(c.uniqueBefore(migration.Version)) == 0 {
		return nil
	}
	return c.fault(c.trial(ctx, conn, migration, piece))
}

func (c *laterCheck) after(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	conn, ok := q.(laterConn)
	if !ok {
		return c.fault(fmt.Errorf("the runner hands the statement check a %T, which begins no savepoint", q))
	}
	if err := c.made.after(ctx, conn, migration, piece); err != nil {
		return c.fault(err)
	}
	if migration.NonTransactional {
		if i := slices.IndexFunc(c.builds, func(b *markedBuild) bool { return b.Version == migration.Version }); i >= 0 {
			if err := c.declare(ctx, conn, c.builds[i]); err != nil {
				return c.fault(err)
			}
		}
	} else if piece < len(readLater(migration.SQL).pieces)-1 {
		return nil
	}
	return c.fault(c.tryOwedBuilds(ctx, conn, migration))
}

// madeKeys is the statement check that reads which statement made each primary key and unique
// constraint that is not deferrable as a run applies a set to an empty database, since
// pg_constraint keeps no such record: one that stands before the run's first checked statement, or
// after the run where it checked none, which the baseline made (it runs without the check), or the
// runner with its own tables; and one that a top-level create table (pgmigrate.CreateTable) made
// with the table it created. Each holds its key for sure (laterCheck) while it stands, by its oid:
// the guard refuses neither the baseline nor a create table, while it can refuse a key an alter
// table adds on a large table. A database copied from the run's database with file_copy keeps the
// oids.
type madeKeys struct {
	started bool
	prior   struct{ constraints, relations []uint32 } // the keys and tables before the statement the run is in
	made    map[uint32]string                         // each such key, by oid, and the statement that made it
}

// keys is each key k read, by oid, and the statement that made it, once the run k checked has
// ended.
func (k *madeKeys) keys(ctx context.Context, q pgmigrate.Querier) (map[uint32]string, error) {
	if err := k.baseline(ctx, q); err != nil {
		return nil, err
	}
	return k.made, nil
}

// held is each key k read, by oid.
func (k *madeKeys) held() []uint32 {
	return slices.Collect(maps.Keys(k.made))
}

// baseline reads, where k has read nothing yet, each key standing: what the baseline made.
func (k *madeKeys) baseline(ctx context.Context, q pgmigrate.Querier) error {
	if k.started {
		return nil
	}
	k.started = true
	rows, err := q.Query(ctx, `select oid from pg_constraint where contype in ('p', 'u') and not condeferrable`, pgx.QueryExecModeSimpleProtocol)
	if err == nil {
		var made []uint32
		if made, err = pgx.CollectRows(rows, pgx.RowTo[uint32]); err == nil {
			k.add(made, "the baseline, or the runner with its own tables")
		}
	}
	if err != nil {
		return fmt.Errorf("read the keys the baseline made: %w", err)
	}
	return nil
}

func (k *madeKeys) add(oids []uint32, statement string) {
	if k.made == nil {
		k.made = map[uint32]string{}
	}
	for _, oid := range oids {
		k.made[oid] = statement
	}
}

// before reads the keys and tables standing before a top-level create table, the one statement
// whose keys after reads.
func (k *madeKeys) before(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	if err := k.baseline(ctx, q); err != nil {
		return err
	}
	if !createsTable(migration.SQL, piece) {
		return nil
	}
	if err := q.QueryRow(ctx, `select array(select oid from pg_constraint where contype in ('p', 'u')),
			array(select oid from pg_class where relkind in ('r', 'p'))`, pgx.QueryExecModeSimpleProtocol).
		Scan(&k.prior.constraints, &k.prior.relations); err != nil {
		return fmt.Errorf("read the constraints and tables before %s's statement %d: %w", migration.Name, piece, err)
	}
	return nil
}

func (k *madeKeys) after(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	if !createsTable(migration.SQL, piece) {
		return nil
	}
	rows, err := q.Query(ctx, `select oid from pg_constraint where contype in ('p', 'u') and not condeferrable
		and oid <> all($1::oid[]) and conrelid <> all($2::oid[])`, pgx.QueryExecModeSimpleProtocol, k.prior.constraints, k.prior.relations)
	if err == nil {
		var made []uint32
		if made, err = pgx.CollectRows(rows, pgx.RowTo[uint32]); err == nil {
			k.add(made, fmt.Sprintf("%s line %d", migration.Name, readLater(migration.SQL).pieces[piece].line))
		}
	}
	if err != nil {
		return fmt.Errorf("read the keys %s's statement %d made with their tables: %w", migration.Name, piece, err)
	}
	return nil
}

// createTableReadings keeps, for each text, whether each of its top-level statements is itself a
// create table (pgmigrate.CreateTable placed in no body).
var createTableReadings memo[[]bool]

// createsTable says whether the top-level statement piece of sql is a create table.
func createsTable(sql string, piece int) bool {
	creates := createTableReadings.get(sql, func(sql string) []bool {
		read, err := pgmigrate.ReadPieces(sql)
		if err != nil {
			return nil
		}
		creates := make([]bool, len(read.Pieces))
		for i, p := range read.Pieces {
			creates[i] = slices.ContainsFunc(p.Placed, func(placed pgmigrate.Placed) bool {
				_, ok := placed.Statement.(pgmigrate.CreateTable)
				return ok && !placed.InBody
			})
		}
		return creates
	})
	return piece < len(creates) && creates[piece]
}

// start declares, before the first added migration, each marked build of the base (declare).
func (c *laterCheck) start(ctx context.Context, conn laterConn) error {
	for _, b := range c.builds {
		if c.added(b.Version) {
			continue
		}
		if err := c.declare(ctx, conn, b); err != nil {
			return err
		}
	}
	return nil
}

// uniqueBefore is each marked unique build before the migration of version whose key the check
// has read.
func (c *laterCheck) uniqueBefore(version int) []*markedBuild {
	var builds []*markedBuild
	for _, b := range c.builds {
		if _, ok := c.keys[b]; ok && b.Version < version {
			builds = append(builds, b)
		}
	}
	return builds
}

// buildText is b's statement without concurrently, which runs inside a transaction, written from
// the statement reader's reading of it (pgmigrate.IndexBuildStatement).
func (c *laterCheck) buildText(b *markedBuild) string {
	i := slices.IndexFunc(c.set, func(m pgmigrate.Migration) bool { return m.Version == b.Version })
	build := indexReadings.get(c.set[i].SQL, readIndexes).build
	var unique, only string
	if build.Unique {
		unique = "unique "
	}
	if build.Only {
		only = "only "
	}
	return fmt.Sprintf("create %sindex if not exists %s on %s%s %s", unique, pgx.Identifier{b.Index}.Sanitize(), only, sqlName(b.table), build.Definition)
}

// sqlName is n written for a statement: each part quoted, its schema only where the statement
// wrote one other than public.
func sqlName(n pgmigrate.RelationName) string {
	if n.Schema == "" {
		return pgx.Identifier{n.Name}.Sanitize()
	}
	return pgx.Identifier{n.Schema, n.Name}.Sanitize()
}

// declare reads b's declaration (declared): the oid of its table, by its name as the build writes
// it; and, from b's statement run without concurrently in a savepoint it rolls back, each column of
// that table the index of b's name then names, as its key, its include list or an expression or
// its predicate (pg_depend), and, for a unique build, its key, which a plain unique build of that
// name holds where one stands. A statement that fails there leaves the columns and the key unread.
func (c *laterCheck) declare(ctx context.Context, conn laterConn, b *markedBuild) error {
	var relid *uint32
	if err := conn.QueryRow(ctx, `select to_regclass(format('%I.%I', $1::text, $2::text))::oid`, pgx.QueryExecModeSimpleProtocol, b.Schema, b.Table).Scan(&relid); err != nil {
		return fmt.Errorf("read the table of %s: %w", b.index, err)
	}
	var d declared
	if relid != nil {
		d.relid = *relid
	}
	c.declared[b] = d
	trial, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the read of %s's declaration: %w", b.index, err)
	}
	defer func() { _ = trial.Rollback(ctx) }()
	if _, err := trial.Exec(ctx, c.buildText(b)); err != nil {
		return nil
	}
	var key indexKey
	err = trial.QueryRow(ctx, `select i.indrelid, array(select k from unnest(i.indkey::int2[]) with ordinality u (k, n) where n <= i.indnkeyatts order by n),
			coalesce(array_agg(a.attnum order by a.attnum) filter (where a.attnum is not null), '{}'),
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where a.attnum is not null), '{}')
		from pg_index i join pg_class x on x.oid = i.indexrelid join pg_namespace s on s.oid = x.relnamespace
			left join pg_attribute a on a.attrelid = i.indrelid and a.attnum > 0 and not a.attisdropped
				and (a.attnum = any(i.indkey::int2[]) or exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = i.indexrelid
					and d.refclassid = 'pg_class'::regclass and d.refobjid = i.indrelid and d.refobjsubid = a.attnum))
		where s.nspname = $1 and x.relname = $2
		group by i.indexrelid, i.indrelid, i.indkey, i.indnkeyatts`, pgx.QueryExecModeSimpleProtocol, b.Schema, b.Index).Scan(&key.relid, &key.columns, &d.attnums, &d.names)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read %s's declaration: %w", b.index, err)
	}
	if key.relid == d.relid {
		c.declared[b] = d
	}
	if b.Unique {
		c.keys[b] = key
	}
	return nil
}

// tryOwedBuilds runs each build owed through migration, migration's own included, without
// concurrently, each in a savepoint it rolls back, and reads what became of its declaration
// (moved), and refuses migration for each that fails, or whose table or a column its statement
// names is not the one it declared, for the first time. A build whose table is gone, neither its
// oid nor its name standing, fails for no fault: the owed set leaves out an index whose table no
// longer exists, until a table of the name stands again.
func (c *laterCheck) tryOwedBuilds(ctx context.Context, conn laterConn, migration pgmigrate.Migration) error {
	for _, b := range c.builds {
		if c.failed[b] || b.Version > migration.Version || !c.owed(b, migration.Version+1) {
			continue
		}
		trial, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin the trial build of %s: %w", b.index, err)
		}
		_, built := trial.Exec(ctx, c.buildText(b))
		if err := trial.Rollback(ctx); err != nil {
			return fmt.Errorf("roll back the trial build of %s: %w", b.index, err)
		}
		gone, how, err := c.moved(ctx, conn, b)
		switch {
		case err != nil:
			return err
		case gone:
		case built != nil:
			c.failed[b] = true
			c.refuse(migration, 0, fmt.Sprintf("after it, the build of the owed index %s fails (%v), so the job could not build it and the overdue check would report it; %s", b.described(), built, listFirst))
		case how != "":
			c.failed[b] = true
			c.refuse(migration, 0, fmt.Sprintf("after it, a table or a column that the owed index %s names is not the one its build declared (%s), so the job would build the index on what no build declared; %s", b.described(), how, listFirst))
		}
	}
	return nil
}

// moved reads what became of b's declaration (declared): gone, where neither its table's oid nor a
// relation of its name stands; or how its table or a column its statement names is not the one the
// build declared, the oid under another name or replaced by another relation of its name, an
// attnum dropped or under another name; or "".
func (c *laterCheck) moved(ctx context.Context, conn laterConn, b *markedBuild) (gone bool, how string, err error) {
	d := c.declared[b]
	var now *string
	var renamed, named bool
	var columns []string
	if err := conn.QueryRow(ctx, `select n.now, coalesce(n.now <> format('%I.%I', $2::text, $3::text), false), to_regclass(format('%I.%I', $2::text, $3::text)) is not null,
			array(select case when a.attnum is null then format('the column %s is dropped', u.name) else format('the column %s is now %s', u.name, a.attname) end
				from unnest($4::int2[], $5::text[]) u (attnum, name)
				left join pg_attribute a on a.attrelid = $1 and a.attnum = u.attnum and not a.attisdropped
				where a.attname is distinct from u.name order by u.attnum)
		from (select (select format('%I.%I', s.nspname, t.relname) from pg_class t join pg_namespace s on s.oid = t.relnamespace where t.oid = $1) as now) n`,
		pgx.QueryExecModeSimpleProtocol, d.relid, b.Schema, b.Table, d.attnums, d.names).Scan(&now, &renamed, &named, &columns); err != nil {
		return false, "", fmt.Errorf("read what became of the table and the columns of %s: %w", b.index, err)
	}
	table := b.Schema + "." + b.Table
	switch {
	case now == nil && !named:
		return true, "", nil
	case now == nil:
		return false, fmt.Sprintf("its table %s is gone and another relation of its name stands", table), nil
	case renamed:
		return false, fmt.Sprintf("its table %s is now %s", table, *now), nil
	case len(columns) > 0:
		return false, fmt.Sprintf("of its table %s, %s", table, strings.Join(columns, ", ")), nil
	}
	return false, "", nil
}

// trial is the trial of migration's statement piece (laterCheck).
func (c *laterCheck) trial(ctx context.Context, conn laterConn, migration pgmigrate.Migration, piece int) error {
	pieces := readLater(migration.SQL).pieces
	if piece >= len(pieces) {
		return nil
	}
	p := pieces[piece]
	unique := c.uniqueBefore(migration.Version)
	trial, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	defer func() { _ = trial.Rollback(ctx) }()
	taken := map[uint32]*markedBuild{}
	for _, b := range unique {
		oid, err := c.buildKey(ctx, trial, b)
		if err != nil {
			return err
		}
		if oid != 0 {
			taken[oid] = b
		}
	}
	var before []uint32
	if err := trial.QueryRow(ctx, `select array(select oid from pg_constraint)`, pgx.QueryExecModeSimpleProtocol).Scan(&before); err != nil {
		return fmt.Errorf("read the constraints before the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	statement, err := trial.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	if _, err := statement.Exec(ctx, p.text); err == nil {
		if err := c.judgeConstraints(ctx, statement, migration, p.line, before, unique, taken); err != nil {
			return err
		}
	} else if err := statement.Rollback(ctx); err != nil {
		return fmt.Errorf("roll back the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	statements := make([]pgmigrate.Statement, len(p.statements))
	for i, st := range p.statements {
		statements[i] = st.statement
	}
	followed, _ := c.calls.follow(p.calls, migration.Version)
	for _, st := range slices.Concat(statements, followed) {
		dml, ok := st.(pgmigrate.DML)
		if !ok {
			continue
		}
		for _, site := range dml.Conflicts {
			if err := c.judgeConflict(ctx, trial, migration, p.line, site, unique); err != nil {
				return err
			}
		}
	}
	return nil
}

// buildKey builds b's key on q (laterCheck) in a savepoint it keeps, and answers the index's oid, or
// 0 where its table or a column of its key is gone or the build fails.
func (c *laterCheck) buildKey(ctx context.Context, q pgx.Tx, b *markedBuild) (uint32, error) {
	key := c.keys[b]
	var statement, name string
	err := q.QueryRow(ctx, `select format('create unique index %I on %s (%s)', n.name, t.oid::regclass,
			(select string_agg(quote_ident(a.attname), ', ' order by u.n) from unnest($2::int2[]) with ordinality u (k, n)
				join pg_attribute a on a.attrelid = t.oid and a.attnum = u.k)), format('%I.%I', s.nspname, n.name)
		from pg_class t join pg_namespace s on s.oid = t.relnamespace,
			lateral (select case when not exists (select from pg_class r where r.relnamespace = t.relnamespace and r.relname = $3)
				then $3 else 'later_check_' || $3 end as name) n
		where t.oid = $1 and 0 <> all($2::int2[])
			and (select count(*) from pg_attribute a where a.attrelid = t.oid and a.attnum = any($2::int2[]) and not a.attisdropped) = cardinality($2::int2[])`,
		pgx.QueryExecModeSimpleProtocol, key.relid, key.columns, b.Index).Scan(&statement, &name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("write the trial build of %s's key: %w", b.index, err)
	}
	built, err := q.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin the trial build of %s's key: %w", b.index, err)
	}
	if _, err := built.Exec(ctx, statement); err != nil {
		return 0, built.Rollback(ctx)
	}
	if err := built.Commit(ctx); err != nil {
		return 0, fmt.Errorf("keep the trial build of %s's key: %w", b.index, err)
	}
	var oid uint32
	if err := q.QueryRow(ctx, `select $1::regclass::oid`, pgx.QueryExecModeSimpleProtocol, name).Scan(&oid); err != nil {
		return 0, fmt.Errorf("read the trial build of %s's key: %w", b.index, err)
	}
	return oid, nil
}

// heldFor says whether a primary key or unique constraint that holds its key for sure (laterCheck)
// still stands, by its oid, with key's columns on key's table.
func (c *laterCheck) heldFor(ctx context.Context, q pgmigrate.Querier, key indexKey) (bool, error) {
	var held bool
	err := q.QueryRow(ctx, `select exists (select from pg_constraint c where c.oid = any($1::oid[]) and c.conrelid = $2
		and array(select k from unnest(c.conkey) k order by k) = array(select k from unnest($3::int2[]) k order by k))`,
		pgx.QueryExecModeSimpleProtocol, c.made.held(), key.relid, key.columns).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("read whether a key that holds it for sure holds a key: %w", err)
	}
	return held, nil
}

// judgeConstraints refuses migration, at line, for each constraint the trial's statement made on q
// that relies on a build of unique: a foreign key whose referenced key is the build's, and a
// constraint that takes an index of taken.
func (c *laterCheck) judgeConstraints(ctx context.Context, q pgx.Tx, migration pgmigrate.Migration, line int, before []uint32, unique []*markedBuild, taken map[uint32]*markedBuild) error {
	rows, err := q.Query(ctx, `select conname::text, contype::text, confrelid, coalesce(confkey, '{}'), conindid
		from pg_constraint where oid <> all($1::oid[]) order by oid`, pgx.QueryExecModeSimpleProtocol, before)
	if err != nil {
		return fmt.Errorf("read the constraints of the trial of %s: %w", migration.Name, err)
	}
	type made struct {
		name, kind      string
		relid, index    uint32
		referencedByKey []int16
	}
	constraints, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (made, error) {
		var m made
		err := row.Scan(&m.name, &m.kind, &m.relid, &m.referencedByKey, &m.index)
		return m, err
	})
	if err != nil {
		return fmt.Errorf("read the constraints of the trial of %s: %w", migration.Name, err)
	}
	for _, made := range constraints {
		if b, ok := taken[made.index]; ok && made.kind != "f" {
			c.refuse(migration, line, fmt.Sprintf("its constraint %s takes the index %s, a marked unique build's, by using index, and that index is not valid while it is owed; %s", made.name, b.described(), storeTaskFirst))
			continue
		}
		if made.kind != "f" {
			continue
		}
		for _, b := range unique {
			key := c.keys[b]
			if !key.same(made.relid, made.referencedByKey) {
				continue
			}
			held, err := c.heldFor(ctx, q, key)
			if err != nil {
				return err
			}
			if !held {
				c.refuse(migration, line, fmt.Sprintf("its foreign key %s references the key of the unique index %s: PostgreSQL takes no index that is not valid as a foreign key's target, and the index is not valid while it is owed; %s", made.name, b.described(), storeTaskFirst))
			}
		}
	}
	return nil
}

// judgeConflict refuses migration, at line, for each build of unique that site relies on, as
// PostgreSQL resolves it on q (laterCheck): explain plans an insert into site's table with site's
// conflict target, and names the table it writes and its arbiters.
func (c *laterCheck) judgeConflict(ctx context.Context, q pgx.Tx, migration pgmigrate.Migration, line int, site pgmigrate.Conflict, unique []*markedBuild) error {
	plan, err := q.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the plan of an on conflict of %s: %w", migration.Name, err)
	}
	defer func() { _ = plan.Rollback(ctx) }()
	var text []byte
	if err := plan.QueryRow(ctx, "explain (verbose, format json) insert into "+sqlName(site.Table)+" default values on conflict "+site.Target+" do nothing",
		pgx.QueryExecModeSimpleProtocol).Scan(&text); err != nil {
		for _, b := range unique {
			c.refuse(migration, line, fmt.Sprintf("the catalog cannot resolve its insert … on conflict into %s (%v), so no check can tell whether it relies on the unique index %s, which is not valid while it is owed; %s", site.Table.String(), err, b.described(), storeTaskFirst))
		}
		return nil
	}
	var nodes []map[string]any
	if err := json.Unmarshal(text, &nodes); err != nil {
		return fmt.Errorf("read the plan of an on conflict of %s: %w", migration.Name, err)
	}
	for _, node := range conflictNodes(nodes) {
		schema, _ := node["Schema"].(string)
		relation, _ := node["Relation Name"].(string)
		var relid uint32
		if err := plan.QueryRow(ctx, `select format('%I.%I', $1::text, $2::text)::regclass::oid`, pgx.QueryExecModeSimpleProtocol, schema, relation).Scan(&relid); err != nil {
			return fmt.Errorf("resolve the table of an on conflict of %s: %w", migration.Name, err)
		}
		arbiters, _ := node["Conflict Arbiter Indexes"].([]any)
		if len(arbiters) == 0 {
			for _, b := range unique {
				if c.keys[b].relid == relid {
					c.refuse(migration, line, fmt.Sprintf("its insert … on conflict on %s.%s names no conflict target, so it relies on the unique index %s, which is not valid while it is owed; %s", schema, relation, b.described(), storeTaskFirst))
				}
			}
			continue
		}
		for _, arbiter := range arbiters {
			name, _ := arbiter.(string)
			var key indexKey
			if err := plan.QueryRow(ctx, `select i.indrelid, array(select k from unnest(i.indkey::int2[]) with ordinality u (k, n) where n <= i.indnkeyatts order by n)
				from pg_index i where i.indexrelid = format('%I.%I', $1::text, $2::text)::regclass`, pgx.QueryExecModeSimpleProtocol, schema, name).Scan(&key.relid, &key.columns); err != nil {
				return fmt.Errorf("read the arbiter %s of an on conflict of %s: %w", name, migration.Name, err)
			}
			for _, b := range unique {
				if !c.keys[b].same(key.relid, key.columns) {
					continue
				}
				held, err := c.heldFor(ctx, plan, key)
				if err != nil {
					return err
				}
				if !held {
					c.refuse(migration, line, fmt.Sprintf("its insert … on conflict on %s.%s has %s as an arbiter, whose key is the key of the unique index %s: PostgreSQL infers no arbiter from an index that is not valid, so the statement fails (SQLSTATE 42P10) while the index is owed; %s",
						schema, relation, name, b.described(), storeTaskFirst))
				}
			}
		}
	}
	return nil
}

// conflictNodes is each node of an explain's plans that resolves a conflict, at any depth.
func conflictNodes(value any) []map[string]any {
	var nodes []map[string]any
	switch v := value.(type) {
	case []map[string]any:
		for _, node := range v {
			nodes = append(nodes, conflictNodes(node)...)
		}
	case []any:
		for _, item := range v {
			nodes = append(nodes, conflictNodes(item)...)
		}
	case map[string]any:
		if _, ok := v["Conflict Resolution"]; ok {
			nodes = append(nodes, v)
		}
		for _, item := range v {
			nodes = append(nodes, conflictNodes(item)...)
		}
	}
	return nodes
}

// failure is the refusal of the migration that failed the run with err: each of the guard's
// refusals, which name their migration, or PostgreSQL's error at the statement the run last
// entered.
func (c *laterCheck) failure(err error) []string {
	var refusals []string
	for _, refusal := range largeTableRefusals(err) {
		refusals = append(refusals, fmt.Sprintf("%s: the guard refuses it on every database before the rule reads it: %v", refusal.Migration, refusal))
	}
	if len(refusals) > 0 {
		return refusals
	}
	migration, line := c.at.migration, 0
	if migration.Name == "" {
		migration.Name = c.firstAdded()
	} else if pieces := readLater(migration.SQL).pieces; c.at.piece < len(pieces) {
		line = pieces[c.at.piece].line
	}
	at := migration.Name
	if line > 0 {
		at = fmt.Sprintf("%s line %d", migration.Name, line)
	}
	return []string{fmt.Sprintf("%s: it fails on a database where each owed index is absent, as on a deployed database while its build is owed: %v", at, err)}
}

// firstAdded is the name of the first added migration.
func (c *laterCheck) firstAdded() string {
	for _, m := range c.set {
		if c.added(m.Version) {
			return m.Name
		}
	}
	return "the run"
}

// jobRefusals runs the job's build path (BuildOwedIndexes) on database until it builds every owed
// index or has refused each it cannot, and refuses, at last, each build it refuses for good.
func (c *laterCheck) jobRefusals(t *testing.T, ctx context.Context, database *Store, last string) []string {
	t.Helper()
	failed := map[string]bool{}
	var refusals []string
	for {
		_, err := database.BuildOwedIndexes(ctx, func(index string) bool { return failed[index] }, nil)
		if err == nil {
			return refusals
		}
		failure, ok := errors.AsType[*IndexBuildFailure](err)
		if !ok || failed[failure.Index] {
			t.Fatalf("the job's build path: %v", err)
		}
		failed[failure.Index] = true
		described := failure.Index
		if i := slices.IndexFunc(c.builds, func(b *markedBuild) bool { return b.index == failure.Index }); i >= 0 {
			described = c.builds[i].described()
		}
		refusals = append(refusals, fmt.Sprintf("%s: after it, the background job's build path refuses the owed index %s for good (%v), and the overdue check would report it", last, described, failure.Err))
	}
}
