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
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const storeTaskFirst = "a store task runs such a statement once the catalog reads the index valid, never a migration"

type laterCase struct {
	files                 []string
	onEmbedded            bool
	base                  []string
	retired, noLongerOwed []string
	changeLists           []string
	listed                map[int]string
	owedOn                []string
}

func baseName(n int) string {
	return fmt.Sprintf("%d_base.up.sql", 20991230000000+n)
}

func laterRefusals(t *testing.T, c laterCase) []string {
	t.Helper()
	ctx := context.Background()
	fsys := fstest.MapFS{}
	for i, sql := range c.base {
		fsys[baseName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	base, err := pgmigrate.LoadBuilt(fsys, ".")
	if err != nil {
		t.Fatalf("load the base: %v", err)
	}
	for i, sql := range c.files {
		fsys[addedName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	var executable []pgmigrate.Migration
	if c.onEmbedded {
		executable, err = extendedMigrations(fsys)
	} else {
		executable, err = pgmigrate.LoadBuilt(fsys, ".")
	}
	if err != nil {
		t.Fatalf("load the set: %v", err)
	}
	var database *Store
	var made map[uint32]string
	if c.onEmbedded {
		template := seededEmbeddedTemplate(t, executable)
		database, made = openTemplateCopy(t, template.admin, template.name), template.made
	} else {
		admin := adminDatabaseURL(t)
		if templateMigrationsRoute(executable).isolated {
			admin = isolatedTemplateAdmin(t)
		}
		database, err = Open(ctx, testdb.DatabaseOn(t, admin.String(), "", "dispatch_test"))
		if err != nil {
			t.Fatal(err)
		}
		withTestDeadline(t, database)
		t.Cleanup(database.Pool.Close)
		if len(base) > 0 {
			database.migrations = base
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
	database.migrations = executable
	database.noLongerOwed = slices.Concat(c.noLongerOwed, c.changeLists)
	for n, reason := range c.listed {
		database.admitted = append(database.admitted, pgmigrate.AdmittedText{Version: 20991231000000 + n, Checksum: tokenChecksum(t, c.files[n-1]), Reason: reason})
	}
	if c.onEmbedded {
		oweStanding(t, ctx, database, c.owedOn...)
	}
	return laterMigrationRefusals(t, ctx, database, c.retired, slices.Concat(NoLongerOwedIndexes(), c.noLongerOwed), made)
}

// An index left standing is built, so neither the rule's trial builds nor the job's build path
// build it again.
func oweStanding(t *testing.T, ctx context.Context, database *Store, tables ...string) {
	t.Helper()
	_, standing := standingOwableIndexes(t, database)
	if len(tables) > 0 {
		owable, err := database.OwableIndexes()
		if err != nil {
			t.Fatalf("read the owable indexes: %v", err)
		}
		standing = slices.DeleteFunc(standing, func(index pgx.Identifier) bool {
			return !slices.ContainsFunc(owable, func(o OwableIndex) bool {
				return o.Schema == index[0] && o.Index == index[1] && slices.Contains(tables, o.Table)
			})
		})
	}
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
	database := openTemplateCopy(t, template.admin, template.name)
	oweStanding(t, ctx, database)
	if got := laterMigrationRefusals(t, ctx, database, nil, changeBaseNoLongerOwed(t), template.made); len(got) != 0 {
		t.Errorf("the change's added migrations: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
}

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

type laterConn interface {
	pgmigrate.Querier
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

type indexKey struct {
	relid   uint32
	columns []int16
}

func (k indexKey) same(relid uint32, columns []int16) bool {
	return k.relid == relid && slices.Equal(slices.Sorted(slices.Values(k.columns)), slices.Sorted(slices.Values(columns)))
}

type laterCheck struct {
	set                   []pgmigrate.Migration
	added                 func(version int) bool
	retired, noLongerOwed []string
	builds                []*markedBuild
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

type declared struct {
	relid   uint32
	attnums []int16
	names   []string
}

func newLaterCheck(set []pgmigrate.Migration, added func(version int) bool, retired, noLongerOwed []string, made map[uint32]string) *laterCheck {
	ordered := inVersionOrder(set)
	return &laterCheck{set: ordered, added: added, retired: retired, noLongerOwed: noLongerOwed, builds: markedBuildsOf(ordered),
		keys: map[*markedBuild]indexKey{}, declared: map[*markedBuild]declared{}, made: madeKeys{made: maps.Clone(made), started: true}, failed: map[*markedBuild]bool{}}
}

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

func (c *laterCheck) lastAdded() string {
	for _, m := range slices.Backward(c.set) {
		if c.added(m.Version) {
			return m.Name
		}
	}
	return ""
}

func (c *laterCheck) owed(b *markedBuild, version int) bool {
	return owedBefore(b, version) && !indexListed(c.retired, b.Schema, b.Index) && !indexListed(c.noLongerOwed, b.Schema, b.Index)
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

func (c *laterCheck) uniqueBefore(version int) []*markedBuild {
	var builds []*markedBuild
	for _, b := range c.builds {
		if _, ok := c.keys[b]; ok && b.Version < version {
			builds = append(builds, b)
		}
	}
	return builds
}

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

func sqlName(n pgmigrate.RelationName) string {
	if n.Schema == "" {
		return pgx.Identifier{n.Name}.Sanitize()
	}
	return pgx.Identifier{n.Schema, n.Name}.Sanitize()
}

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
	reading, err := pgmigrate.ReadPieces(p.text)
	if err != nil {
		return fmt.Errorf("read the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	var candidates []pgmigrate.Statement
	for _, part := range reading.Pieces {
		for _, placed := range part.Placed {
			if !placed.Function && (placed.InBody || placed.Template) {
				candidates = append(candidates, placed.Statement)
			}
		}
	}
	var possible, entry pgmigrate.FunctionDefinitions
	possible.ReadPossible(candidates...)
	var failed error
	readEntry := catalogDefine(ctx, trial, &failed)
	entryDefine := func(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
		found := readEntry(call)
		for _, f := range found {
			entry.Read(f)
		}
		return possible.Define(call, found...)
	}
	var bodies pgmigrate.FunctionBodies
	for _, part := range reading.Pieces {
		followed, _ := bodies.FollowExecutedCalls(part.ExecutedCalls, entryDefine)
		if failed != nil {
			return failed
		}
		for _, st := range followed {
			if !st.Retained {
				candidates = append(candidates, st.Statement)
			}
		}
	}
	for {
		possible = pgmigrate.FunctionDefinitions{}
		possible.ReadPossible(candidates...)
		grown := false
		for _, part := range reading.Pieces {
			followed, _ := bodies.FollowExecutedCalls(part.ExecutedCalls, entryDefine)
			if failed != nil {
				return failed
			}
			for _, st := range followed {
				if st.Retained {
					continue
				}
				if f, ok := st.Statement.(pgmigrate.CreateFunction); ok && !slices.ContainsFunc(candidates, func(old pgmigrate.Statement) bool {
					earlier, ok := old.(pgmigrate.CreateFunction)
					return ok && earlier == f
				}) {
					grown = true
				}
				candidates = append(candidates, st.Statement)
			}
			_, _ = bodies.FollowRetainedCalls(part.RetainedCalls, entryDefine)
			if failed != nil {
				return failed
			}
		}
		if !grown {
			break
		}
	}
	possible = pgmigrate.FunctionDefinitions{}
	possible.ReadPossible(candidates...)
	var entryStatements []pgmigrate.Statement
	for _, part := range reading.Pieces {
		for _, placed := range part.Placed {
			if !placed.Function {
				entryStatements = append(entryStatements, placed.Statement)
			}
		}
		executed, _ := bodies.FollowExecutedCalls(part.ExecutedCalls, entryDefine)
		retained, _ := bodies.FollowRetainedCalls(part.RetainedCalls, entryDefine)
		if failed != nil {
			return failed
		}
		for _, followed := range [][]pgmigrate.FollowedStatement{executed, retained} {
			for _, st := range followed {
				entryStatements = append(entryStatements, st.Statement)
			}
		}
	}
	for _, site := range laterConflicts(entryStatements) {
		if err := c.judgeConflict(ctx, trial, migration, p.line, site, unique, true); err != nil {
			return err
		}
	}
	effects, keyEffects, err := laterCatalogEffects(ctx, trial, entryStatements)
	if err != nil {
		return err
	}
	entryBindings := map[pgmigrate.RelationName][]pgmigrate.Touch{}
	heldAcross := map[*markedBuild]bool{}
	if len(effects) > 0 {
		known := slices.Clone(entryStatements)
		for _, st := range p.statements {
			known = append(known, st.statement)
		}
		followed, _ := bodies.FollowCalls(p.calls, entryDefine)
		if failed != nil {
			return failed
		}
		for _, st := range followed {
			known = append(known, st.Statement)
		}
		for _, site := range laterConflicts(known) {
			if _, ok := entryBindings[site.Table]; ok {
				continue
			}
			binding, err := laterCatalogBinding(ctx, trial, site.Table, 0)
			if err != nil {
				return err
			}
			entryBindings[site.Table] = binding
		}
		for _, b := range unique {
			held, err := c.heldFor(ctx, trial, c.keys[b])
			if err != nil {
				return err
			}
			if held {
				binding, err := laterCatalogBinding(ctx, trial, pgmigrate.RelationName{}, c.keys[b].relid)
				if err != nil {
					return err
				}
				heldAcross[b] = !laterBindingChanged(binding, keyEffects)
			}
		}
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
	postDefine := catalogDefine(ctx, trial, &failed)
	define := func(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
		return possible.Define(call, entry.Define(call, postDefine(call)...)...)
	}
	followed, _ := bodies.FollowCalls(p.calls, define)
	if failed != nil {
		return failed
	}
	for _, st := range followed {
		statements = append(statements, st.Statement)
	}
	for _, site := range laterConflicts(statements) {
		if err := c.judgeConflict(ctx, trial, migration, p.line, site, unique, false); err != nil {
			return err
		}
		if len(effects) == 0 {
			continue
		}
		binding, err := laterCatalogBinding(ctx, trial, site.Table, 0)
		if err != nil {
			return err
		}
		if !laterBindingChanged(entryBindings[site.Table], effects) && !laterBindingChanged(binding, effects) {
			continue
		}
		for _, b := range unique {
			held := heldAcross[b]
			if held {
				held, err = c.heldFor(ctx, trial, c.keys[b])
				if err != nil {
					return err
				}
			}
			if !held {
				c.refuse(migration, p.line, fmt.Sprintf("its insert … on conflict into %s may use an intermediate catalog binding changed within the statement, so the entry and final catalogs cannot establish whether it relies on the unique index %s, which is not valid while it is owed; %s", site.Table.String(), b.described(), storeTaskFirst))
			}
		}
	}
	return nil
}

func laterConflicts(statements []pgmigrate.Statement) []pgmigrate.Conflict {
	var sites []pgmigrate.Conflict
	for _, st := range statements {
		if dml, ok := st.(pgmigrate.DML); ok {
			for _, site := range dml.Conflicts {
				if !slices.Contains(sites, site) {
					sites = append(sites, site)
				}
			}
		}
	}
	return sites
}

func laterCatalogEffects(ctx context.Context, q pgmigrate.Querier, statements []pgmigrate.Statement) ([]pgmigrate.Touch, []pgmigrate.Touch, error) {
	var bindings, keys []pgmigrate.Touch
	for _, st := range statements {
		touches := laterBindingTouches(st)
		bindings = append(bindings, touches...)
		if drop, ok := st.(pgmigrate.DropConstraint); ok && drop.Table.Known() && drop.Name != "" {
			var check bool
			if err := q.QueryRow(ctx, `with recursive relations(oid) as (
					select to_regclass($1::text)::oid
					union select i.inhrelid from pg_inherits i join relations r on r.oid = i.inhparent
				)
				select exists (select from pg_constraint where conrelid = to_regclass($1::text) and conname = $2 and contype = 'c')
					and not exists (select from pg_constraint c join relations r on r.oid = c.conrelid
						where c.conname = $2 and c.contype <> 'c')`,
				pgx.QueryExecModeSimpleProtocol, sqlName(drop.Table), drop.Name).Scan(&check); err != nil {
				return nil, nil, fmt.Errorf("read the constraint a later statement may drop: %w", err)
			}
			if check {
				continue
			}
		}
		keys = append(keys, touches...)
	}
	return bindings, keys, nil
}

func laterBindingTouches(st pgmigrate.Statement) []pgmigrate.Touch {
	touches := pgmigrate.Touches(st)
	switch s := st.(type) {
	case pgmigrate.DynamicSQL, pgmigrate.Unclassified, pgmigrate.RenameSchema:
		return []pgmigrate.Touch{{Kind: pgmigrate.TouchIdentity, Reach: pgmigrate.TouchAny}, {Kind: pgmigrate.TouchType, Reach: pgmigrate.TouchAny}}
	case pgmigrate.NoTable:
		if s.Created != (pgmigrate.RelationName{}) {
			touches = append(touches, pgmigrate.Touch{Kind: pgmigrate.TouchIdentity, Relation: s.Created})
		}
		if s.DropKind == pgmigrate.DropSchema || s.DropKind == pgmigrate.DropExtension {
			return []pgmigrate.Touch{{Kind: pgmigrate.TouchIdentity, Reach: pgmigrate.TouchAny}, {Kind: pgmigrate.TouchType, Reach: pgmigrate.TouchAny}}
		}
	case pgmigrate.RenameColumn, pgmigrate.DropConstraint, pgmigrate.AlterColumnType, pgmigrate.IndexDropStatement:
		for i := range touches {
			touches[i].Kind = pgmigrate.TouchIdentity
		}
	case pgmigrate.TableStatement:
		if s.DropsColumn || s.Kind == pgmigrate.TableRename || s.Index != (pgmigrate.RelationName{}) {
			for i := range touches {
				touches[i].Kind = pgmigrate.TouchIdentity
			}
		}
	}
	touches = slices.DeleteFunc(touches, func(t pgmigrate.Touch) bool {
		return t.Kind != pgmigrate.TouchIdentity && t.Kind != pgmigrate.TouchType
	})
	for i := range touches {
		if !touches[i].Relation.Known() {
			touches[i].Reach = pgmigrate.TouchAny
		}
	}
	return touches
}

func laterCatalogBinding(ctx context.Context, q pgmigrate.Querier, name pgmigrate.RelationName, relid uint32) ([]pgmigrate.Touch, error) {
	var binding []pgmigrate.Touch
	var target string
	if name != (pgmigrate.RelationName{}) {
		binding = append(binding, pgmigrate.Touch{Kind: pgmigrate.TouchIdentity, Relation: name})
		if !name.Known() {
			binding[0].Reach = pgmigrate.TouchAny
			return binding, nil
		}
		target = sqlName(name)
	}
	rows, err := q.Query(ctx, `with recursive edge(classid, objid, refclassid, refobjid) as (
			select classid, objid, refclassid, refobjid from pg_depend
				where refclassid in ('pg_class'::regclass, 'pg_type'::regclass)
			union all select 'pg_class'::regclass, ev_class, 'pg_rewrite'::regclass, oid from pg_rewrite
			union all select 'pg_class'::regclass, inhrelid, 'pg_class'::regclass, inhparent from pg_inherits
			union all select 'pg_class'::regclass, indrelid, 'pg_class'::regclass, indexrelid from pg_index
		), dependency(classid, objid) as (
			select 'pg_class'::regclass::oid, oid from (
				select to_regclass(nullif($1::text, ''))::oid as oid union select nullif($2::oid, 0)
			) roots where oid is not null
			union
			select e.refclassid, e.refobjid from dependency d join edge e on e.classid = d.classid and e.objid = d.objid
		)
		select false, n.nspname::text, c.relname::text from dependency d
			join pg_class c on d.classid = 'pg_class'::regclass and c.oid = d.objid
			join pg_namespace n on n.oid = c.relnamespace
		union
		select true, n.nspname::text, t.typname::text from dependency d
			join pg_type t on d.classid = 'pg_type'::regclass and t.oid = d.objid
			join pg_namespace n on n.oid = t.typnamespace`,
		pgx.QueryExecModeSimpleProtocol, target, relid)
	if err != nil {
		return nil, fmt.Errorf("read the catalog dependencies of a later conflict binding: %w", err)
	}
	var isType bool
	var dependency pgmigrate.RelationName
	if _, err := pgx.ForEachRow(rows, []any{&isType, &dependency.Schema, &dependency.Name}, func() error {
		if dependency.Schema == "public" {
			dependency.Schema = ""
		}
		kind := pgmigrate.TouchIdentity
		if isType {
			kind = pgmigrate.TouchType
		}
		binding = append(binding, pgmigrate.Touch{Kind: kind, Relation: dependency})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the catalog dependencies of a later conflict binding: %w", err)
	}
	return binding, nil
}

func laterBindingChanged(binding, effects []pgmigrate.Touch) bool {
	for _, effect := range effects {
		for _, dependency := range binding {
			if (effect.Kind == pgmigrate.TouchType) != (dependency.Kind == pgmigrate.TouchType) {
				continue
			}
			if effect.Reach == pgmigrate.TouchAny || dependency.Reach == pgmigrate.TouchAny || effect.Relation.Same(dependency.Relation) {
				return true
			}
		}
	}
	return false
}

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

func (c *laterCheck) judgeConflict(ctx context.Context, q pgx.Tx, migration pgmigrate.Migration, line int, site pgmigrate.Conflict, unique []*markedBuild, entry bool) error {
	plan, err := q.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the plan of an on conflict of %s: %w", migration.Name, err)
	}
	defer func() { _ = plan.Rollback(ctx) }()
	var text []byte
	if err := plan.QueryRow(ctx, "explain (verbose, format json) insert into "+sqlName(site.Table)+" default values on conflict "+site.Target+" do nothing",
		pgx.QueryExecModeSimpleProtocol).Scan(&text); err != nil {
		if entry {
			return nil
		}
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

func (c *laterCheck) firstAdded() string {
	for _, m := range c.set {
		if c.added(m.Version) {
			return m.Name
		}
	}
	return "the run"
}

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
		if !ok || failed[failure.LifecycleName] {
			t.Fatalf("the job's build path: %v", err)
		}
		failed[failure.LifecycleName] = true
		described := failure.Index
		if i := slices.IndexFunc(c.builds, func(b *markedBuild) bool { return IndexLifecycleName(b.Schema, b.Index) == failure.LifecycleName }); i >= 0 {
			described = c.builds[i].described()
		}
		refusals = append(refusals, fmt.Sprintf("%s: after it, the background job's build path refuses the owed index %s for good (%v), and the overdue check would report it", last, described, failure.Err))
	}
}
