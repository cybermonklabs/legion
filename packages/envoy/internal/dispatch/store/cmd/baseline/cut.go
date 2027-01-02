package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type cutInputs struct {
	server        string
	repo          string
	from, release string
	cut, version  int
	lists         declarations
	noWait        bool
}

func baselineName(version int) string {
	return strconv.Itoa(version) + "_baseline.up.sql"
}

func writeNewFile(path, text string) error {
	return newFile(path, func(w io.Writer) error {
		_, err := io.WriteString(w, text)
		return err
	})
}

func newFile(path string, write func(w io.Writer) error) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("write the baseline: %w", err)
	}
	if err := errors.Join(write(file), file.Close()); err != nil {
		return fmt.Errorf("write the baseline: %w", errors.Join(err, os.Remove(path)))
	}
	return nil
}

type undecided struct {
	error
	advice string
}

func cutBaseline(ctx context.Context, log io.Writer, in cutInputs) (string, error) {
	from, err := commitOfMain(ctx, in.repo, "the source commit", in.from)
	if err != nil {
		return "", err
	}
	release, err := commitOfMain(ctx, in.repo, "the release", in.release)
	if err != nil {
		return "", err
	}
	if ancestor, err := isAncestor(ctx, in.repo, release, from); err != nil {
		return "", err
	} else if !ancestor {
		return "", fmt.Errorf("the release %s is not an ancestor of %s, the source commit, so it could hold a file the source commit lacks", release, from)
	}
	scratch, err := os.MkdirTemp("", "baseline-cut-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	sourceDir := filepath.Join(scratch, "source")
	began := time.Now()
	files, source, built, err := sourceSet(ctx, in.repo, from, sourceDir, &sourceBuilds{dir: scratch}, "", func(set []pgmigrate.Migration) error {
		_, err := replayedFiles(set, in.cut, in.version)
		return err
	})
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(log, "cut: read the set of %s and the %d texts its runner applied in %s\n", from, len(built.applied), time.Since(began).Round(time.Millisecond))
	prefix, err := replayedFiles(source, in.cut, in.version)
	if err != nil {
		return "", err
	}
	whole, _, err := wholeSet(ctx, in.repo, source, filepath.Join(scratch, "whole"))
	if err != nil {
		return "", err
	}
	makers, others, last, roles := byPlace(whole, in.cut, in.lists.guards)
	making, err := guardStatements(whole, in.cut, makers)
	if err != nil {
		return "", err
	}
	guarded, err := guardStatements(whole, in.cut, others)
	if err != nil {
		return "", err
	}
	judging, err := guardStatements(whole, in.cut, last)
	if err != nil {
		return "", err
	}
	var dumpedRevokes []repeat
	for _, g := range in.lists.dumped {
		held, err := guardStatements(whole, in.cut, []guard{g})
		if err != nil {
			return "", err
		}
		for _, statement := range held {
			if isRevoke(statement) {
				dumpedRevokes = append(dumpedRevokes, repeat{g.file, statement})
			}
		}
	}
	revokes, err := decidedRevokes(whole, in.cut, in.lists.all(), roles)
	if err != nil {
		return "", err
	}
	prefixDir := filepath.Join(scratch, "prefix")
	if err := copyFiles(files, prefix, prefixDir); err != nil {
		return "", err
	}

	first, err := testdb.CreateScratch(ctx, in.server, "template0", "baseline_cut")
	if err != nil {
		return "", err
	}
	defer dropScratch(ctx, log, in.server, first)
	second, err := testdb.CreateScratch(ctx, in.server, "template0", "baseline_cut")
	if err != nil {
		return "", err
	}
	defer dropScratch(ctx, log, in.server, second)
	owner, err := ownerOfPublic(ctx, first.URL())
	if err != nil {
		return "", err
	}
	var ended string
	for _, database := range [][2]string{{second.URL(), secondZone}, {first.URL(), firstZone}} {
		if err := refuseHeldObjects(ctx, database[0]); err != nil {
			return "", err
		}
		zoned, err := inZone(database[0], database[1])
		if err != nil {
			return "", err
		}
		if ended != "" && !in.noWait {
			_, _ = fmt.Fprintln(log, "cut: waits one minute before it replays the files again, so that a clock value that a file rounds to the minute differs too")
			if err := waitUntil(ctx, zoned, ended+" + interval '1 minute'"); err != nil {
				return "", err
			}
		}
		if ended, err = replay(ctx, zoned, os.DirFS(prefixDir)); err != nil {
			return "", err
		}
	}
	_, _ = fmt.Fprintf(log, "cut: replayed the %d files of %s through version %d twice\n", len(prefix), from, in.cut)
	for _, place := range roundingsIn(prefix) {
		_, _ = fmt.Fprintf(log, "cut: %s rounds a time with date_bin or date_trunc, and the command cannot judge it: two replays can round their clocks to one value. If the statement rounds a stored time, this line needs no work. If it writes a rounded clock into an empty database, the baseline holds the value of this cut, and a new migration on main must write a fixed one. This line does not stop the run\n", place)
	}
	firstSchema, err := dbcompare.SchemaDump(ctx, first.URL())
	if err != nil {
		return "", err
	}
	secondSchema, err := dbcompare.SchemaDump(ctx, second.URL())
	if err != nil {
		return "", err
	}
	if diff := dbcompare.SchemaDiff(firstSchema, secondSchema); diff != "" {
		return "", undecided{fmt.Errorf("the schemas of two replays differ, one in the time zone %s and one in %s, so a statement writes a value of its own run into an object, which a baseline would hold for ever:\n%s", firstZone, secondZone, diff), ofTheSchemas}
	}
	sequences, err := compareSequences(ctx, "the first", first.URL(), "the second", second.URL())
	if err != nil {
		return "", err
	}
	if len(sequences) > 0 {
		return "", undecided{fmt.Errorf("the sequences of two replays differ, one in the time zone %s and one in %s: %s", firstZone, secondZone, strings.Join(sequences, "; ")), ofASequence}
	}
	cells, problem, err := varyingCellsOf(ctx, first.URL(), second.URL())
	if err != nil {
		return "", err
	}
	if problem != "" {
		return "", undecided{errors.New(problem), ofAVaryingColumn}
	}
	varying := byColumn(cells, atKeyOfFirst)
	found, records, problems := kindsOf(prefix, varying)
	for _, record := range records {
		_, _ = fmt.Fprintf(log, "cut: %s\n", record)
	}
	if len(problems) > 0 {
		return "", errors.Join(problems...)
	}
	changed, err := checkKinds(ctx, [][2]string{{"the first replay", first.URL()}}, ended, byColumn(cells, atPlace), found)
	if err != nil {
		return "", err
	}
	if len(changed) > 0 {
		var changedTexts []string
		for _, f := range changed {
			changedTexts = append(changedTexts, f.text)
		}
		return "", undecided{fmt.Errorf("a baseline writes the plain value of a clock, and the files leave another value: %s", strings.Join(changedTexts, "; ")), ofAChangedClock}
	}
	if err := freezeVarying(ctx, first.URL(), varying, found); err != nil {
		return "", err
	}
	if err := clusterInKeyOrder(ctx, first.URL()); err != nil {
		return "", err
	}
	noFiles := filepath.Join(scratch, "no-files")
	if err := copyFiles(files, nil, noFiles); err != nil {
		return "", err
	}
	comments := commentsIn(firstSchema)
	lost, err := lostOutsideTheDump(ctx, log, in.server, first.URL(), noFiles, comments)
	if err != nil {
		return "", err
	}
	if err := refuseWhatNoBaselineCarries(ctx, first.URL(), owner, roles, lost); err != nil {
		return "", err
	}
	if err := nameLeftObjects(ctx, log, first.URL(), dumpedRevokes, whole, in.cut, slices.Concat(guarded, revokes)); err != nil {
		return "", err
	}
	if err := refuseUndeclaredDefaults(ctx, log, in.server, first.URL(), slices.Concat(making, guarded)); err != nil {
		return "", err
	}
	updates, err := recomputeVarying(ctx, first.URL(), varying, found)
	if err != nil {
		return "", err
	}
	preData, err := dumpSection(ctx, first.URL(), "pre-data")
	if err != nil {
		return "", err
	}
	objects, rights, err := splitRights(preData)
	if err != nil {
		return "", err
	}
	data, err := dumpSection(ctx, first.URL(), "data")
	if err != nil {
		return "", err
	}
	laterObjects, laterRights, err := dumpPostData(ctx, first.URL(), updates)
	if err != nil {
		return "", err
	}

	var text strings.Builder
	text.WriteString(pgmigrate.Baseline{From: from, Release: release, Covers: expectedCovers(source, in.cut)}.Header())
	// LANGUAGE sql bodies are checked at creation, but pg_dump puts functions before tables.
	text.WriteString("SET LOCAL check_function_bodies = false;\n")
	for _, statement := range making {
		text.WriteString(statement + ";\n")
	}
	text.WriteString(objects)
	text.WriteString(data)
	text.WriteString(laterObjects)
	for _, statement := range slices.Concat(comments, guarded, revokes) {
		text.WriteString(statement + ";\n")
	}
	text.WriteString(joinedRights(rights + laterRights))
	for _, statement := range judging {
		text.WriteString(statement + ";\n")
	}
	baseline := text.String()
	if strings.Contains(pgmigrate.WithoutComments(baseline), "CONCURRENTLY") {
		return "", errors.New("the baseline holds CONCURRENTLY, which no statement of its one transaction may run")
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "migrations", baselineName(in.version)), []byte(baseline), 0o644); err != nil {
		return "", err
	}
	if _, err := pgmigrate.Load(files, "migrations"); err != nil {
		return "", fmt.Errorf("Load refuses the baseline beside the set of %s: %w", from, err)
	}
	return baseline, nil
}

func commitOfMain(ctx context.Context, repo, what, commit string) (string, error) {
	resolved, err := resolveCommit(ctx, repo, what, commit)
	if err != nil {
		return "", err
	}
	if err := onMain(ctx, repo, resolved, fetchAgain); err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	return resolved, nil
}

func replayedFiles(source []pgmigrate.Migration, cut, version int) ([]pgmigrate.Migration, error) {
	newest, baselined := pgmigrate.NewestBaseline(source)
	if !coversVersion(newest, cut) && !slices.ContainsFunc(source, func(m pgmigrate.Migration) bool { return m.Baseline == nil && m.Version == cut }) {
		return nil, fmt.Errorf("the cut %d is no ordinary file's version in the source commit's set", cut)
	}
	if baselined {
		if covered := slices.Max(coveredVersions(newest)); cut < covered {
			return nil, fmt.Errorf("the cut %d is below %d, the highest version that the newest baseline %s covers", cut, covered, newest.Name)
		}
	}
	if highest := source[len(source)-1].Version; version <= highest {
		return nil, fmt.Errorf("the version %d is not above %d, the highest version of the source commit's set", version, highest)
	}
	if timestamp := strconv.Itoa(version); len(timestamp) != 14 {
		return nil, errors.New("the version must be a valid 14-digit UTC timestamp (YYYYMMDDHHMMSS)")
	} else if _, err := time.Parse("20060102150405", timestamp); err != nil {
		return nil, errors.New("the version must be a valid 14-digit UTC timestamp (YYYYMMDDHHMMSS)")
	}
	return slices.DeleteFunc(slices.Clone(source), func(m pgmigrate.Migration) bool { return m.Baseline == nil && m.Version > cut }), nil
}

var rounding = regexp.MustCompile(`(?i)\bdate_(?:bin|trunc)\s*\(\s*('(?:microseconds|milliseconds|second|minute)')?`)

func roundingsIn(files []pgmigrate.Migration) []string {
	newest, baselined := pgmigrate.NewestBaseline(files)
	var places []string
	for _, m := range files {
		if m.Baseline != nil || baselined && coversVersion(newest, m.Version) {
			continue
		}
		for i, line := range strings.Split(m.SQL, "\n") {
			if slices.ContainsFunc(rounding.FindAllStringSubmatch(line, -1), func(call []string) bool { return call[1] == "" }) {
				places = append(places, fmt.Sprintf("%s:%d", m.Name, i+1))
			}
		}
	}
	return places
}

func copyFiles(files fs.FS, migrations []pgmigrate.Migration, dir string) error {
	target := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	for _, m := range migrations {
		names := []string{m.Name}
		if m.DownName != "" {
			names = append(names, m.DownName)
		}
		for _, name := range names {
			text, err := fs.ReadFile(files, "migrations/"+name)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(target, name), text, 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	firstZone  = "<west>+12"
	secondZone = "<east>-14:30"
)

func inZone(databaseURL, zone string) (string, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", errors.New("the URL of a replay's database does not parse (the URL is not printed)")
	}
	kept := slices.DeleteFunc(strings.Split(parsed.RawQuery, "&"), func(setting string) bool {
		name, _, _ := strings.Cut(setting, "=")
		return name == "" || strings.EqualFold(name, "timezone")
	})
	parsed.RawQuery = strings.Join(append(kept, "timezone="+url.QueryEscape(zone)), "&")
	return parsed.String(), nil
}

func waitUntil(ctx context.Context, databaseURL, moment string) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "set statement_timeout = 0; select pg_sleep_until("+moment+")"); err != nil {
		return fmt.Errorf("wait between the two replays: %w", err)
	}
	return nil
}

func replay(ctx context.Context, databaseURL string, files fs.FS) (end string, err error) {
	opened, err := store.Open(ctx, databaseURL)
	if err != nil {
		return "", fmt.Errorf("open a store on a replay's database: %w", err)
	}
	defer opened.Pool.Close()
	if err := migrateSet(ctx, opened, files, nil); err != nil {
		return "", fmt.Errorf("replay the files through the cut: %w", err)
	}
	if err := opened.Pool.QueryRow(ctx, "select quote_literal(clock_timestamp()) || '::timestamptz'").Scan(&end); err != nil {
		return "", fmt.Errorf("read the time at which the replay ended: %w", err)
	}
	return end, nil
}

func varyingUpdates(ctx context.Context, q pgmigrate.Querier, varying map[column][]key, found map[column]varyingKind, value func(varyingKind) string) ([]string, error) {
	var updates []string
	for _, c := range sortedColumns(varying) {
		table, err := describeTable(ctx, q, c.Schema, c.Table)
		if err != nil {
			return nil, err
		}
		cell, _ := table.column(c.Column)
		where, err := table.keyClause(varying[c])
		if err != nil {
			return nil, err
		}
		updates = append(updates, "UPDATE "+table.sql+" SET "+cell.sql+" = "+value(found[c])+" WHERE "+where+";")
	}
	return updates, nil
}

// freezeVarying sets each varying cell of the database databaseURL names to its kind's fixed
// literal, in one transaction in which no trigger fires: a trigger on such a table writes rows of
// its own, as graph_nodes' and graph_tuples' write revision rows, which the dump would then carry.
func freezeVarying(ctx context.Context, databaseURL string, varying map[column][]key, found map[column]varyingKind) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local session_replication_role = replica"); err != nil {
			return fmt.Errorf("fire no trigger in the freeze of the varying cells: %w", err)
		}
		updates, err := varyingUpdates(ctx, tx, varying, found, func(k varyingKind) string { return k.literal })
		if err != nil {
			return err
		}
		for i, c := range sortedColumns(varying) {
			if _, err := tx.Exec(ctx, updates[i]); err != nil {
				return fmt.Errorf("set the varying cells of %s to %s: %w", c, found[c].literal, err)
			}
		}
		return nil
	})
}

// recomputeVarying is the baseline's UPDATE of each varying column, read off the database
// databaseURL names: it sets each varying cell to its kind's expression, so the load's transaction
// computes it again. dumpPostData says where the baseline runs them.
func recomputeVarying(ctx context.Context, databaseURL string, varying map[column][]key, found map[column]varyingKind) ([]string, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	return varyingUpdates(ctx, conn, varying, found, func(k varyingKind) string { return k.expression })
}

// clusterInKeyOrder rewrites each table of the database databaseURL names that has a primary key,
// each partition among them and never a partitioned parent, in its key's order, and clears the
// mark that leaves on its index, which pg_dump would write as CLUSTER ON and no replay holds:
// pg_dump writes a table's rows in its heap's order, which a replay's updates leave in no fixed
// order, and Postgres refuses to clear a mark on a partitioned parent. It refuses a database in
// which any index is still marked clustered.
func clusterInKeyOrder(ctx context.Context, databaseURL string) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `select quote_ident(n.nspname) || '.' || quote_ident(c.relname), quote_ident(i.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		join pg_index x on x.indrelid = c.oid and x.indisprimary
		join pg_class i on i.oid = x.indexrelid
		where c.relkind = 'r' and `+userSchema("n.nspname")+`
			and not (n.nspname = 'public' and c.relname = any($1))
			and `+noExtensionMember("'pg_class'::regclass", "c.oid")+`
		order by 1`, runnerTables)
	if err != nil {
		return fmt.Errorf("list the keyed tables: %w", err)
	}
	tables, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var t [2]string
		err := r.Scan(&t[0], &t[1])
		return t, err
	})
	if err != nil {
		return fmt.Errorf("list the keyed tables: %w", err)
	}
	for _, t := range tables {
		for _, statement := range []string{"cluster " + t[0] + " using " + t[1], "alter table " + t[0] + " set without cluster"} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
	}
	rows, err = conn.Query(ctx, "select indexrelid::regclass::text from pg_index where indisclustered order by 1")
	if err != nil {
		return fmt.Errorf("read the clustered indexes: %w", err)
	}
	clustered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the clustered indexes: %w", err)
	}
	if len(clustered) > 0 {
		return fmt.Errorf("the replay leaves %s marked clustered, which the dump would write as CLUSTER ON", strings.Join(clustered, ", "))
	}
	return nil
}

func ownerOfPublic(ctx context.Context, databaseURL string) (string, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(ctx) }()
	var owner string
	if err := conn.QueryRow(ctx, "select nspowner::regrole::text from pg_namespace where nspname = 'public'").Scan(&owner); err != nil {
		return "", fmt.Errorf("read the owner of schema public: %w", err)
	}
	return owner, nil
}

func madeObjects(class, object, schema string) string {
	return object + " >= 16384 and " + userSchema(schema) + " and " + noExtensionMember(class, object)
}

func userSchema(schema string) string {
	return schema + " <> 'information_schema' and " + schema + " !~ '^pg_'"
}

func noExtensionMember(class, object string) string {
	return "not exists (select from pg_depend e where e.classid = " + class + " and e.objid = " + object + " and e.deptype = 'e')"
}

var rightsNoBaselineCarries = `with o as (
		select 'pg_class'::regclass::oid as class, c.oid, 0 as sub, c.relacl as acl, c.relowner as owner,
			(case when c.relkind = 'S' then 's' else 'r' end)::"char" as kind, n.nspname as schema
			from pg_class c join pg_namespace n on n.oid = c.relnamespace
		union all select 'pg_class'::regclass, c.oid, a.attnum, a.attacl, c.relowner, 'c', n.nspname
			from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
			where a.attnum > 0 and not a.attisdropped
		union all select 'pg_proc'::regclass, p.oid, 0, p.proacl, p.proowner, 'f', n.nspname
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		union all select 'pg_type'::regclass, t.oid, 0, t.typacl, t.typowner, 'T', n.nspname
			from pg_type t join pg_namespace n on n.oid = t.typnamespace
		union all select 'pg_namespace'::regclass, n.oid, 0, n.nspacl, n.nspowner, 'n', n.nspname
			from pg_namespace n
	), made as (
		select o.*, pg_describe_object(o.class, o.oid, o.sub) as name from o where o.acl is not null
			and (o.class, o.oid) is distinct from ('pg_class'::regclass::oid, to_regclass('public.schema_migrations')::oid)
			and (o.class, o.oid) is distinct from ('pg_class'::regclass::oid, to_regclass('public.` + declarationsTable + `')::oid)
			and (o.class = 'pg_namespace'::regclass and o.schema = 'public' or ` + madeObjects("o.class", "o.oid", "o.schema") + `)
	)
	select 'a right on ' || m.name || ' names the role ' || x.grantee::regrole::text
		from made m cross join lateral aclexplode(m.acl) x
		where x.grantee not in (0, m.owner) and pg_get_userbyid(x.grantee) <> all (coalesce($1::text[], '{}'))
	union
	select 'the rights of ' || m.owner::regrole::text || ', the owner of ' || m.name || ', are not the default: ' || m.acl::text from made m
		where array(select x.privilege_type || x.is_grantable from aclexplode(m.acl) x where x.grantee = m.owner order by 1)
			<> array(select x.privilege_type || x.is_grantable from aclexplode(acldefault(m.kind, m.owner)) x where x.grantee = m.owner order by 1)
	union
	select pg_describe_object('pg_policy'::regclass, p.oid, 0) || ' names the role ' || pg_get_userbyid(r.oid)
		from pg_policy p cross join lateral unnest(p.polroles) r (oid)
		where r.oid <> 0 and pg_get_userbyid(r.oid) <> all (coalesce($1::text[], '{}'))`

var whatTheDumpDrops = []string{
	`select 'rights on the database: ' || d.datacl::text from pg_database d where d.datname = current_database() and d.datacl is not null`,
	`select 'owner of ' || pg_describe_object('pg_class'::regclass, c.oid, 0) || ' is ' || c.relowner::regrole::text || ', not ' || current_user
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where ` + madeObjects("'pg_class'::regclass", "c.oid", "n.nspname") + ` and c.relowner <> (select oid from pg_catalog.pg_roles where rolname = current_user)`,
	`select 'owner of ' || pg_describe_object('pg_proc'::regclass, p.oid, 0) || ' is ' || p.proowner::regrole::text || ', not ' || current_user
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where ` + madeObjects("'pg_proc'::regclass", "p.oid", "n.nspname") + ` and p.proowner <> (select oid from pg_catalog.pg_roles where rolname = current_user)`,
	`select 'owner of ' || pg_describe_object('pg_type'::regclass, t.oid, 0) || ' is ' || t.typowner::regrole::text || ', not ' || current_user
		from pg_type t join pg_namespace n on n.oid = t.typnamespace
		where ` + madeObjects("'pg_type'::regclass", "t.oid", "n.nspname") + ` and t.typowner <> (select oid from pg_catalog.pg_roles where rolname = current_user)`,
	`select 'owner of schema ' || n.nspname || ' is ' || n.nspowner::regrole::text || ', not ' || current_user
		from pg_namespace n
		where ` + madeObjects("'pg_namespace'::regclass", "n.oid", "n.nspname") + ` and n.nspowner <> (select oid from pg_catalog.pg_roles where rolname = current_user)`,
	`select 'a trigger of ' || pg_describe_object('pg_constraint'::regclass, t.tgconstraint, 0) || ', on ' || t.tgrelid::regclass || ', is not enabled as PostgreSQL makes it: its state is ' || t.tgenabled::text
		from pg_trigger t where t.tgisinternal and t.tgenabled <> 'O'`,
}

func refuseWhatNoBaselineCarries(ctx context.Context, databaseURL, ownerBefore string, roles, lost []string) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	refused := slices.Clone(lost)
	read := func(query string, args ...any) error {
		rows, err := conn.Query(ctx, query+" order by 1", args...)
		if err != nil {
			return fmt.Errorf("read what no baseline carries: %w", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read what no baseline carries: %w", err)
		}
		refused = append(refused, found...)
		return nil
	}
	for _, query := range whatTheDumpDrops {
		if err := read(query); err != nil {
			return err
		}
	}
	if err := read(rightsNoBaselineCarries, roles); err != nil {
		return err
	}
	owner, err := ownerOfPublic(ctx, databaseURL)
	if err != nil {
		return err
	}
	if owner != ownerBefore {
		refused = append(refused, fmt.Sprintf("the owner of schema public was %s before the replay and is %s after it", ownerBefore, owner))
	}
	if len(refused) > 0 {
		return undecided{fmt.Errorf("the replay made what no baseline carries, and no proof would find: %s", strings.Join(refused, "; ")), ofAnObject}
	}
	return nil
}

func nameLeftObjects(ctx context.Context, log io.Writer, databaseURL string, dumped []repeat, whole []pgmigrate.Migration, cut int, held []string) error {
	for _, revoke := range dumped {
		at := slices.IndexFunc(whole, func(m pgmigrate.Migration) bool { return m.Name == revoke.file })
		rest := whole[at]
		_, rest.SQL, _ = strings.Cut(rest.SQL, revoke.statement)
		later := slices.DeleteFunc(slices.Clone(whole[at+1:]), func(m pgmigrate.Migration) bool { return m.Baseline != nil || m.Version > cut })
		line, err := lineForTheReviewer(ctx, databaseURL, "dumpedBlocks", revoke.file, revoke.statement, append([]pgmigrate.Migration{rest}, later...), held)
		if err != nil {
			return err
		}
		if line != "" {
			_, _ = fmt.Fprintf(log, "cut: %s\n", line)
		}
	}
	return nil
}

func lostOutsideTheDump(ctx context.Context, log io.Writer, server, databaseURL, noFiles string, dumped []string) ([]string, error) {
	scratch, err := testdb.CreateScratch(ctx, server, "template0", "baseline_cut")
	if err != nil {
		return nil, err
	}
	defer dropScratch(ctx, log, server, scratch)
	if _, err := replay(ctx, scratch.URL(), os.DirFS(noFiles)); err != nil {
		return nil, err
	}
	count := func(surplus map[string]int, databaseURL string, flags []string, by int) error {
		dump, err := dbcompare.Dump(ctx, databaseURL, flags...)
		if err != nil {
			return err
		}
		if dump, err = withoutSessionLines(dump); err != nil {
			return err
		}
		for line := range strings.Lines(dump) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "--") {
				surplus[line] += by
			}
		}
		return nil
	}
	without := append(slices.Clone(dumpFlags), "--schema-only", "--no-privileges")
	elsewhere := map[string]int{}
	if err := errors.Join(count(elsewhere, databaseURL, without, -1), count(elsewhere, scratch.URL(), without, 1)); err != nil {
		return nil, fmt.Errorf("read what the dump holds without the runner's tables: %w", err)
	}
	var lost []string
	for _, table := range runnerTables {
		with := slices.DeleteFunc(slices.Clone(without), func(flag string) bool { return flag == "--exclude-table=public."+table })
		surplus := maps.Clone(elsewhere)
		if err := errors.Join(count(surplus, databaseURL, with, 1), count(surplus, scratch.URL(), with, -1)); err != nil {
			return nil, fmt.Errorf("read what the dump loses with %s: %w", table, err)
		}
		for _, line := range slices.Sorted(maps.Keys(surplus)) {
			if surplus[line] > 0 {
				lost = append(lost, table+", which the dump leaves out, has what the runner does not make: "+line)
			} else if surplus[line] < 0 {
				lost = append(lost, table+", which the dump leaves out, lacks what the runner makes: "+line)
			}
		}
	}
	comments, err := commentsNoDumpHolds(ctx, databaseURL, scratch.URL(), dumped)
	if err != nil {
		return nil, fmt.Errorf("read the comments that no dump holds: %w", err)
	}
	return append(lost, comments...), nil
}

const everyComment = `select pg_describe_object(classoid, objoid, objsubid) || ': ' || quote_literal(description) from pg_description
	union all
	select 'the database: ' || quote_literal(s.description) from pg_shdescription s join pg_database d on d.oid = s.objoid
		where s.classoid = 'pg_database'::regclass and d.datname = current_database()`

func commentsNoDumpHolds(ctx context.Context, databaseURL, bare string, dumped []string) ([]string, error) {
	replayed, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = replayed.Close(ctx) }()
	clean, err := testdb.Connect(ctx, urlFlag, bare)
	if err != nil {
		return nil, err
	}
	defer func() { _ = clean.Close(ctx) }()
	read := func(conn *pgx.Conn, query string) ([]string, error) {
		rows, err := conn.Query(ctx, query)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	extensions, err := read(replayed, `select format('create schema if not exists %I; create extension if not exists %I with schema %I version %L', n.nspname, e.extname, n.nspname, e.extversion)
		from pg_extension e join pg_namespace n on n.oid = e.extnamespace where e.extname <> 'plpgsql' order by e.oid`)
	if err != nil {
		return nil, err
	}
	for _, statement := range extensions {
		if _, err := clean.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("%s: %w", statement, err)
		}
	}
	given, err := read(clean, everyComment)
	if err != nil {
		return nil, err
	}
	withoutDumped, err := replayed.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = withoutDumped.Rollback(ctx) }()
	for _, statement := range dumped {
		parsed, err := pgquery.Parse(statement)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", statement, err)
		}
		parsed.Stmts[0].Stmt.GetCommentStmt().Comment = ""
		removes, err := pgquery.Deparse(parsed)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", statement, err)
		}
		if _, err := withoutDumped.Exec(ctx, removes); err != nil {
			return nil, fmt.Errorf("%s: %w", removes, err)
		}
	}
	left, err := read(withoutDumped.Conn(), everyComment)
	if err != nil {
		return nil, err
	}
	var lost []string
	for _, comment := range left {
		if !slices.Contains(given, comment) {
			lost = append(lost, "a comment that no dump holds, on "+comment)
		}
	}
	return lost, nil
}

var defaultPrivileges = regexp.MustCompile(`(?i)^alter\s+default\s+privileges\b`)

func refuseUndeclaredDefaults(ctx context.Context, log io.Writer, server, databaseURL string, repeated []string) error {
	scratch, err := testdb.CreateScratch(ctx, server, "template0", "baseline_cut")
	if err != nil {
		return err
	}
	defer dropScratch(ctx, log, server, scratch)
	read := func(databaseURL string, before ...string) (string, error) {
		conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
		if err != nil {
			return "", err
		}
		defer func() { _ = conn.Close(ctx) }()
		for _, statement := range before {
			if _, err := conn.Exec(ctx, statement); err != nil {
				return "", fmt.Errorf("%s: %w", statement, err)
			}
		}
		var given string
		err = conn.QueryRow(ctx, `select coalesce(string_agg(g.line, '; ' order by g.line), 'none') from (
			select 'for ' || d.defaclrole::regrole::text || coalesce(' in schema ' || nullif(d.defaclnamespace, 0)::regnamespace::text, '')
				|| ' on objects of type ' || d.defaclobjtype::text || ': ' || d.defaclacl::text as line from pg_default_acl d) g`).Scan(&given)
		return given, err
	}
	declared, err := read(scratch.URL(), slices.DeleteFunc(slices.Clone(repeated), func(statement string) bool { return !defaultPrivileges.MatchString(statement) })...)
	if err != nil {
		return fmt.Errorf("read the default privileges that the declared statements give: %w", err)
	}
	replayed, err := read(databaseURL)
	if err != nil {
		return fmt.Errorf("read the default privileges of the replay: %w", err)
	}
	if replayed != declared {
		return undecided{fmt.Errorf("the replay's default privileges are not the ones that the statements in guards give, and the baseline carries only those: the replay has %s; the statements give %s", replayed, declared), ofAnObject}
	}
	return nil
}

var heldObjects = `select 'extension ' || quote_ident(extname) from pg_extension where extname <> 'plpgsql'
	union all
	select pg_describe_object('pg_class'::regclass, c.oid, 0) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where ` + userSchema("n.nspname") + ` and ` + noExtensionMember("'pg_class'::regclass", "c.oid") + `
	union all
	select pg_describe_object('pg_proc'::regclass, p.oid, 0) from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where ` + userSchema("n.nspname") + ` and ` + noExtensionMember("'pg_proc'::regclass", "p.oid") + `
	union all
	select pg_describe_object('pg_type'::regclass, t.oid, 0) from pg_type t join pg_namespace n on n.oid = t.typnamespace
		where ` + userSchema("n.nspname") + ` and ` + noExtensionMember("'pg_type'::regclass", "t.oid") + `
			and t.typrelid = 0 and not exists (select from pg_type e where e.typarray = t.oid)
	order by 1`

func refuseHeldObjects(ctx context.Context, databaseURL string) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, heldObjects)
	if err != nil {
		return fmt.Errorf("read the objects of a replay's database: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the objects of a replay's database: %w", err)
	}
	if len(held) > 0 {
		return fmt.Errorf("a replay's database holds what no file it replays made, which its dump would carry into the baseline: %s", strings.Join(held, ", "))
	}
	return nil
}

// migrateSet applies files with opened's runner. applied holds, by version, the text that a database
// recorded where it is not the text of files.
func migrateSet(ctx context.Context, opened *store.Store, files fs.FS, applied map[int]string) error {
	_, err := opened.MigrateLoaded(ctx, func() ([]pgmigrate.Migration, error) {
		set, err := pgmigrate.LoadBuilt(files, "migrations")
		if err != nil {
			return nil, err
		}
		return set, pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{Versions: applied})
	}, pgmigrate.Through(math.MaxInt))
	return err
}
