package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The later-migrations rule keeps a migration after a marked build off the build's index. It runs
// the added migrations through the runner on a database where each marked build is owed, as a
// deployed database stands where its table is large, and reads from that database's catalog what
// each statement relies on and what it leaves of each owed build: the statement reader only finds
// each statement, its kind and the names it writes.

// storeTaskFirst is the route of a refusal of a statement that relies on a marked unique build.
const storeTaskFirst = "a store task runs such a statement once the catalog reads the index valid, never a migration"

// laterCase is one run of the rule: files, each an added migration (named addedName), after the
// embedded set on a copy of seededEmbeddedTemplate where onEmbedded, else after base, each a
// migration of its own (named baseName) that an empty database applies before the rule runs; the
// retired list and the list of indexes no longer owed it reads beside the release's own; and
// listed, each added file, counted from 1, whose text the guard's list of admitted texts holds, with
// the entry's reason.
type laterCase struct {
	files                 []string
	onEmbedded            bool
	base                  []string
	retired, noLongerOwed []string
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
	switch {
	case c.onEmbedded:
		database = openTemplateCopy(t, adminDatabaseURL(t), seededEmbeddedTemplate(t))
	default:
		database = openEmptyTestStore(t)
		if len(c.base) > 0 {
			if database.migrations, err = pgmigrate.LoadBuilt(fsys, "."); err != nil {
				t.Fatalf("load the base: %v", err)
			}
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("apply the base: %v", err)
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
	database.noLongerOwed = c.noLongerOwed
	for n, reason := range c.listed {
		database.admitted = append(database.admitted, pgmigrate.AdmittedText{Version: 20991231000000 + n, Checksum: tokenChecksum(t, c.files[n-1]), Reason: reason})
	}
	if c.onEmbedded {
		oweStanding(t, ctx, database)
	}
	return laterMigrationRefusals(t, ctx, database, c.retired, c.noLongerOwed)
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
// owed set is owed. The rule refuses nothing the change adds.
func TestAddedMigrationsOfTheChangeKeepOffTheOwedIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTemplateCopy(t, adminDatabaseURL(t), seededChangeBaseTemplate(t).name)
	oweStanding(t, ctx, database)
	if got := laterMigrationRefusals(t, ctx, database, nil, nil); len(got) != 0 {
		t.Errorf("the change's added migrations: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
}

// laterMigrationRefusals runs the rule on database, whose set (Store.migrationSet) adds to what the
// database records the migrations the rule judges, and answers each refusal, which names an added
// migration, and its line where a statement decides it, or the retired list, and the index:
//
//   - The written-target rule (MarkedBuildRefusals) over the whole set.
//   - The runner applies each added migration, a transactional one a top-level statement at a
//     time, with each marked build recorded as owed (markedBuildBytes above the bound), and the
//     rule's statement check reads the catalog around each statement (laterCheck).
//   - A migration that fails is refused: the guard's refusal names it, else PostgreSQL's error and
//     the statement's line.
//   - Once every added migration is applied, the job's build path (BuildOwedIndexes) builds the
//     owed set, and each build it refuses for good is refused.
//   - Each entry of retired that a marked build declares and noLongerOwed leaves out is refused.
func laterMigrationRefusals(t *testing.T, ctx context.Context, database *Store, retired, noLongerOwed []string) []string {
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
	noLongerOwed = slices.Concat(NoLongerOwedIndexes(), noLongerOwed)
	check := newLaterCheck(set, func(version int) bool { return !recorded[version] }, retired, noLongerOwed)
	refusals := MarkedBuildRefusals(set, retired, noLongerOwed)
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
//     index), rely on the build. So does each insert … on conflict the statement runs, at top
//     level, in a do body or an execute, in the body of a function or trigger function it
//     defines, or in the body of a function it calls (pgmigrate.DefinedBelow and FollowCalls):
//     PostgreSQL resolves its table, through a view to its base table, and its arbiters
//     (explain), and an arbiter of that key, or no conflict target on the build's table, relies
//     on the build; one the catalog cannot resolve relies on each such build. A key that a primary
//     key or unique constraint written in its table's own create table holds, in the base
//     (createdKeysIn) or in the run, is no reliance;
//   - after each statement, each such constraint the statement made with its table;
//   - after a marked unique build, its key, from its statement run without concurrently in a
//     savepoint it rolls back;
//   - after each migration, each build owed before it, run without concurrently in a savepoint it
//     rolls back: the first migration after which one fails is refused.
type laterCheck struct {
	set                   []pgmigrate.Migration
	added                 func(version int) bool
	retired, noLongerOwed []string
	builds                []*markedBuild
	calls                 *callLookup
	keys                  map[*markedBuild]indexKey
	tables                map[*markedBuild]uint32 // each build's table's oid, read where the build was declared
	held                  []uint32
	prior                 struct{ constraints, relations []uint32 } // the keys and tables before the statement the run is in
	failed                map[*markedBuild]bool
	started               bool
	at                    struct {
		migration pgmigrate.Migration
		piece     int
	}
	refusals []string
	err      error
}

func newLaterCheck(set []pgmigrate.Migration, added func(version int) bool, retired, noLongerOwed []string) *laterCheck {
	ordered := inVersionOrder(set)
	return &laterCheck{set: ordered, added: added, retired: retired, noLongerOwed: noLongerOwed, builds: markedBuildsOf(ordered), calls: newCallLookup(ordered),
		keys: map[*markedBuild]indexKey{}, tables: map[*markedBuild]uint32{}, failed: map[*markedBuild]bool{}}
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
	return owedBefore(c.set, b, version, c.retired, c.noLongerOwed)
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
	if err := conn.QueryRow(ctx, `select array(select oid from pg_constraint where contype in ('p', 'u')),
			array(select oid from pg_class where relkind in ('r', 'p'))`, pgx.QueryExecModeSimpleProtocol).
		Scan(&c.prior.constraints, &c.prior.relations); err != nil {
		return c.fault(fmt.Errorf("read the constraints and tables before %s's statement %d: %w", migration.Name, piece, err))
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
	rows, err := conn.Query(ctx, `select oid from pg_constraint where contype in ('p', 'u') and not condeferrable
		and oid <> all($1::oid[]) and conrelid <> all($2::oid[])`, pgx.QueryExecModeSimpleProtocol, c.prior.constraints, c.prior.relations)
	if err == nil {
		var made []uint32
		if made, err = pgx.CollectRows(rows, pgx.RowTo[uint32]); err == nil {
			c.held = append(c.held, made...)
		}
	}
	if err != nil {
		return c.fault(fmt.Errorf("read the keys %s's statement %d made with their tables: %w", migration.Name, piece, err))
	}
	if migration.NonTransactional {
		if i := slices.IndexFunc(c.builds, func(b *markedBuild) bool { return b.Version == migration.Version }); i >= 0 {
			if err := c.readTable(ctx, conn, c.builds[i]); err != nil {
				return c.fault(err)
			}
			if c.builds[i].Unique {
				if err := c.resolveKey(ctx, conn, c.builds[i]); err != nil {
					return c.fault(err)
				}
			}
		}
	} else if piece < len(readLater(migration.SQL).pieces)-1 {
		return nil
	}
	return c.fault(c.tryOwedBuilds(ctx, conn, migration))
}

// start reads, before the first added migration, each primary key and unique constraint that a
// create table of the base wrote in its table's own element list (createdKeysIn), which holds its
// key for sure, matched in the catalog by its table's oid and its key's columns; and the table of
// each marked build of the base and the key of each unique one. A base table or column renamed
// since its create table matches no key, so its constraint holds none.
func (c *laterCheck) start(ctx context.Context, conn laterConn) error {
	for _, m := range c.set {
		if c.added(m.Version) {
			continue
		}
		for _, key := range createdKeysIn(m.SQL) {
			rows, err := conn.Query(ctx, `select c.oid from pg_constraint c
				where c.contype in ('p', 'u') and not c.condeferrable and c.conrelid = to_regclass($1)
					and cardinality(c.conkey) = cardinality($2::text[])
					and array(select k from unnest(c.conkey) k order by k) = array(select a.attnum from pg_attribute a
						where a.attrelid = c.conrelid and a.attname = any($2::text[]) and not a.attisdropped order by a.attnum)`,
				pgx.QueryExecModeSimpleProtocol, pgx.Identifier{cmp.Or(key.table.Schema, migrationSchema), key.table.Name}.Sanitize(), key.columns)
			if err != nil {
				return fmt.Errorf("read the key %s's create table writes: %w", m.Name, err)
			}
			held, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
			if err != nil {
				return fmt.Errorf("read the key %s's create table writes: %w", m.Name, err)
			}
			c.held = append(c.held, held...)
		}
	}
	for _, b := range c.builds {
		if c.added(b.Version) {
			continue
		}
		if err := c.readTable(ctx, conn, b); err != nil {
			return err
		}
		if b.Unique {
			if err := c.resolveKey(ctx, conn, b); err != nil {
				return err
			}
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

// buildText is b's statement without concurrently, which runs inside a transaction.
func (c *laterCheck) buildText(b *markedBuild) (string, error) {
	i := slices.IndexFunc(c.set, func(m pgmigrate.Migration) bool { return m.Version == b.Version })
	tokens, err := pgmigrate.SignificantTokens(c.set[i].SQL)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", b.Migration, err)
	}
	texts := make([]string, 0, len(tokens))
	cut := false
	for _, token := range tokens {
		if !cut && token.Kind == pgmigrate.TokenWord && token.Value == "concurrently" {
			cut = true
			continue
		}
		texts = append(texts, token.Text)
	}
	return strings.Join(texts, " "), nil
}

// resolveKey reads b's key from its statement run without concurrently in a savepoint it rolls
// back: the key of the index of b's name on b's table then, which a plain unique build of that name
// holds where one stands. A statement that fails there leaves the key unread.
func (c *laterCheck) resolveKey(ctx context.Context, conn laterConn, b *markedBuild) error {
	text, err := c.buildText(b)
	if err != nil {
		return err
	}
	trial, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the read of %s's key: %w", b.index, err)
	}
	defer func() { _ = trial.Rollback(ctx) }()
	if _, err := trial.Exec(ctx, text); err != nil {
		return nil
	}
	var key indexKey
	err = trial.QueryRow(ctx, `select i.indrelid, array(select k from unnest(i.indkey::int2[]) with ordinality u (k, n) where n <= i.indnkeyatts order by n)
		from pg_index i join pg_class x on x.oid = i.indexrelid join pg_namespace s on s.oid = x.relnamespace
		where s.nspname = $1 and x.relname = $2`, pgx.QueryExecModeSimpleProtocol, b.Schema, b.Index).Scan(&key.relid, &key.columns)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read %s's key: %w", b.index, err)
	}
	c.keys[b] = key
	return nil
}

// tryOwedBuilds runs each build owed through migration, migration's own included, without
// concurrently, each in a savepoint it rolls back, and refuses migration for each that fails for
// the first time. A build whose table is gone, neither its oid nor its name standing, fails for no
// fault: the owed set leaves out an index whose table no longer exists, until a table of the name
// stands again.
func (c *laterCheck) tryOwedBuilds(ctx context.Context, conn laterConn, migration pgmigrate.Migration) error {
	for _, b := range c.builds {
		if c.failed[b] || b.Version > migration.Version || !c.owed(b, migration.Version+1) {
			continue
		}
		text, err := c.buildText(b)
		if err != nil {
			return err
		}
		trial, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin the trial build of %s: %w", b.index, err)
		}
		_, built := trial.Exec(ctx, text)
		if err := trial.Rollback(ctx); err != nil {
			return fmt.Errorf("roll back the trial build of %s: %w", b.index, err)
		}
		if built == nil {
			continue
		}
		var gone bool
		if err := conn.QueryRow(ctx, `select not exists (select from pg_class where oid = $1) and to_regclass(format('%I.%I', $2::text, $3::text)) is null`,
			pgx.QueryExecModeSimpleProtocol, c.tables[b], b.Schema, b.Table).Scan(&gone); err != nil {
			return fmt.Errorf("read whether the table of %s stands: %w", b.index, err)
		}
		if !gone {
			c.failed[b] = true
			c.refuse(migration, 0, fmt.Sprintf("after it, the build of the owed index %s fails (%v), so the job could not build it and the overdue check would report it; %s", b.described(), built, listFirst))
		}
	}
	return nil
}

// readTable reads the oid of b's table, by its name as the build writes it.
func (c *laterCheck) readTable(ctx context.Context, conn laterConn, b *markedBuild) error {
	var oid *uint32
	if err := conn.QueryRow(ctx, `select to_regclass(format('%I.%I', $1::text, $2::text))::oid`, pgx.QueryExecModeSimpleProtocol, b.Schema, b.Table).Scan(&oid); err != nil {
		return fmt.Errorf("read the table of %s: %w", b.index, err)
	}
	if oid != nil {
		c.tables[b] = *oid
	}
	return nil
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
	texts := []string{p.text}
	texts = append(texts, c.calls.calledBodies(p.calls, migration.Version)...)
	for _, text := range texts {
		var sites []conflictSite
		_ = eachText(text, func(tokens []pgmigrate.Token) { sites = append(sites, conflictSitesIn(tokens)...) })
		for _, site := range sites {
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
// still has key's columns on key's table.
func (c *laterCheck) heldFor(ctx context.Context, q pgmigrate.Querier, key indexKey) (bool, error) {
	var held bool
	err := q.QueryRow(ctx, `select exists (select from pg_constraint c where c.oid = any($1::oid[]) and c.conrelid = $2
		and array(select k from unnest(c.conkey) k order by k) = array(select k from unnest($3::int2[]) k order by k))`,
		pgx.QueryExecModeSimpleProtocol, c.held, key.relid, key.columns).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("read whether a key of the table's own create table holds a key: %w", err)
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

// conflictSite is an insert … on conflict as written: its relation and its conflict target, each
// its tokens' text.
type conflictSite struct{ relation, target string }

// conflictSitesIn is each insert … on conflict of tokens.
func conflictSitesIn(tokens []pgmigrate.Token) []conflictSite {
	var sites []conflictSite
	for i := range tokens {
		if !isWord(tokens, i, "insert") || !isWord(tokens, i+1, "into") || !isName(tokens, i+2) {
			continue
		}
		relation, k := tokens[i+2].Text, i+3
		if isPunct(tokens, k, ".") && isName(tokens, k+1) {
			relation, k = relation+"."+tokens[k+1].Text, k+2
		}
		if target, ok := conflictTarget(tokens, k); ok {
			sites = append(sites, conflictSite{relation: relation, target: target})
		}
	}
	return sites
}

// conflictTarget is the text of the conflict target of the insert whose rest starts at tokens[from],
// up to its statement's end, an empty one where it names none, and whether it has an on conflict.
func conflictTarget(tokens []pgmigrate.Token, from int) (string, bool) {
	depth := 0
	for k := from; k < len(tokens); k++ {
		switch {
		case isPunct(tokens, k, "("), isPunct(tokens, k, "["):
			depth++
		case isPunct(tokens, k, ")"), isPunct(tokens, k, "]"):
			if depth--; depth < 0 {
				return "", false
			}
		case depth == 0 && isPunct(tokens, k, ";"):
			return "", false
		case depth == 0 && isWord(tokens, k, "on") && isWord(tokens, k+1, "conflict"):
			var target []string
			inner := 0
			for j := k + 2; j < len(tokens); j++ {
				switch {
				case isPunct(tokens, j, "("):
					inner++
				case isPunct(tokens, j, ")"):
					inner--
				case inner == 0 && isWord(tokens, j, "do"):
					return strings.Join(target, " "), true
				}
				target = append(target, tokens[j].Text)
			}
			return "", false
		}
	}
	return "", false
}

// calledBodies is the body of each function calls names that a migration below version defines, and
// of each function those bodies call, each once.
func (c *callLookup) calledBodies(calls []pgmigrate.RelationName, version int) []string {
	type identity struct{ schema, name, args string }
	kept := map[identity]bool{}
	var bodies []string
	_, _ = c.bodies.FollowCalls(calls, func(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
		found := c.define(call, version)
		for _, f := range found {
			if key := (identity{f.Name.Schema, f.Name.Name, f.Args}); !kept[key] {
				kept[key] = true
				bodies = append(bodies, f.Body)
			}
		}
		return found
	})
	return bodies
}

// judgeConflict refuses migration, at line, for each build of unique that site relies on, as
// PostgreSQL resolves it on q (laterCheck): explain plans an insert into site's relation with site's
// conflict target, and names the table it writes and its arbiters.
func (c *laterCheck) judgeConflict(ctx context.Context, q pgx.Tx, migration pgmigrate.Migration, line int, site conflictSite, unique []*markedBuild) error {
	plan, err := q.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the plan of an on conflict of %s: %w", migration.Name, err)
	}
	defer func() { _ = plan.Rollback(ctx) }()
	var text []byte
	if err := plan.QueryRow(ctx, "explain (verbose, format json) insert into "+site.relation+" default values on conflict "+site.target+" do nothing",
		pgx.QueryExecModeSimpleProtocol).Scan(&text); err != nil {
		for _, b := range unique {
			c.refuse(migration, line, fmt.Sprintf("the catalog cannot resolve its insert … on conflict into %s (%v), so no check can tell whether it relies on the unique index %s, which is not valid while it is owed; %s", site.relation, err, b.described(), storeTaskFirst))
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
