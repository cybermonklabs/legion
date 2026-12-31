package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
	guards        []guard
	dumped        []guard
}

func runCut(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("baseline cut", flag.ContinueOnError)
	server := flags.String("database-url", "", "the URL of the Postgres server to replay the files on (required)")
	repo := flags.String("repo", "", "a checkout of this repository whose main holds both commits (required)")
	from := flags.String("from", "", "the commit of main whose files the baseline is cut from (required)")
	release := flags.String("release", "", "the release, an ancestor of --from, whose database the proof of an upgrade migrates first (required)")
	cut := flags.Int("cut", 0, "the version of the last file the baseline covers (required)")
	version := flags.Int("version", 0, "the baseline's version, above every version of the set: the UTC second of the cut, date -u +%Y%m%d%H%M%S (required)")
	out := flags.String("out", "", "the file to write, which must not exist, in place of the checkout's migrations")
	if !parseFlags(flags, args, stderr) {
		return exitNoAnswer
	}
	switch {
	case flags.NArg() > 0:
		// The arguments are not printed: a URL given without its flag would be one of them.
		_, _ = fmt.Fprintf(stderr, "cut: it takes no argument but its flags, and was given %d\n", flags.NArg())
		return exitNoAnswer
	case *server == "" || *repo == "" || *from == "" || *release == "" || *cut <= 0 || *version <= 0:
		_, _ = fmt.Fprintf(stderr, "cut: %s, --repo, --from, --release, --cut and --version are required\n", urlFlag)
		return exitNoAnswer
	}
	if _, err := testdb.ServerOf(urlFlag, *server); err != nil {
		_, _ = fmt.Fprintf(stderr, "cut: no baseline: %v\n", err)
		return exitNoAnswer
	}
	text, err := cutBaseline(context.Background(), stdout, cutInputs{server: *server, repo: *repo, from: *from, release: *release, cut: *cut, version: *version, guards: guards, dumped: dumpedBlocks})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cut: no baseline: %v\n", err)
		return exitNoAnswer
	}
	path := *out
	if path == "" {
		path = filepath.Join(*repo, filepath.FromSlash(migrationsPath), baselineName(*version))
	}
	if err := writeNewFile(path, text); err != nil {
		_, _ = fmt.Fprintf(stderr, "cut: %v\n", err)
		return exitNoAnswer
	}
	_, _ = fmt.Fprintf(stdout, "cut: wrote %s, %d bytes\n", path, len(text))
	return exitDone
}

func baselineName(version int) string {
	return strconv.Itoa(version) + "_baseline.up.sql"
}

func writeNewFile(path, text string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("write the baseline: %w", err)
	}
	if _, err := io.WriteString(file, text); err != nil {
		_ = file.Close()
		return fmt.Errorf("write the baseline to %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("write the baseline to %s: %w", path, err)
	}
	return nil
}

func cutBaseline(ctx context.Context, log io.Writer, in cutInputs) (string, error) {
	from, err := commitOfMain(ctx, in.repo, "--from", in.from)
	if err != nil {
		return "", err
	}
	release, err := commitOfMain(ctx, in.repo, "--release", in.release)
	if err != nil {
		return "", err
	}
	if ancestor, err := isAncestor(ctx, in.repo, release, from); err != nil {
		return "", err
	} else if !ancestor {
		return "", fmt.Errorf("--release %s is not an ancestor of %s, the --from commit, so it could hold a file the source commit lacks", release, from)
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
	makers, others, last, roles := byPlace(source, in.cut, in.guards)
	making, err := guardStatements(source, in.cut, makers)
	if err != nil {
		return "", err
	}
	guarded, err := guardStatements(source, in.cut, others)
	if err != nil {
		return "", err
	}
	judging, err := guardStatements(source, in.cut, last)
	if err != nil {
		return "", err
	}
	dumped, err := guardStatements(source, in.cut, in.dumped)
	if err != nil {
		return "", err
	}
	if err := refuseUnknownKinds(source, in.cut, slices.Concat(making, guarded, judging, dumped), roles); err != nil {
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
	defer func() { _ = first.Drop(ctx, in.server) }()
	second, err := testdb.CreateScratch(ctx, in.server, "template0", "baseline_cut")
	if err != nil {
		return "", err
	}
	defer func() { _ = second.Drop(ctx, in.server) }()
	public, err := readPublicSchema(ctx, first.URL())
	if err != nil {
		return "", err
	}
	for _, database := range []testdb.Scratch{first, second} {
		if err := refuseHeldObjects(ctx, database.URL()); err != nil {
			return "", err
		}
		if err := replay(ctx, database.URL(), os.DirFS(prefixDir)); err != nil {
			return "", err
		}
	}
	_, _ = fmt.Fprintf(log, "cut: replayed the %d files of %s through version %d twice\n", len(prefix), from, in.cut)
	varying, problem, err := varyingColumns(ctx, first.URL(), second.URL(), readTables)
	if err != nil {
		return "", err
	}
	if problem != "" {
		return "", errors.New(problem)
	}
	found, records, problems := kindsOf(prefix, varying)
	for _, record := range records {
		_, _ = fmt.Fprintf(log, "cut: %s\n", record)
	}
	if len(problems) > 0 {
		return "", errors.Join(problems...)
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
	lost, err := lostWithRunnerTables(ctx, in.server, first.URL(), noFiles)
	if err != nil {
		return "", err
	}
	if err := refuseWhatNoBaselineCarries(ctx, first.URL(), public, roles, lost); err != nil {
		return "", err
	}
	if err := refuseUndeclaredDefaults(ctx, in.server, first.URL(), slices.Concat(making, guarded)); err != nil {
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
	for _, statement := range guarded {
		text.WriteString(statement + ";\n")
	}
	text.WriteString(rights)
	text.WriteString(laterRights)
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

func commitOfMain(ctx context.Context, repo, flag, commit string) (string, error) {
	resolved, err := resolveCommit(ctx, repo, flag, commit)
	if err != nil {
		return "", err
	}
	if err := onMain(ctx, repo, resolved); err != nil {
		return "", fmt.Errorf("%s: %w", flag, err)
	}
	return resolved, nil
}

func replayedFiles(source []pgmigrate.Migration, cut, version int) ([]pgmigrate.Migration, error) {
	if !slices.ContainsFunc(source, func(m pgmigrate.Migration) bool { return m.Baseline == nil && m.Version == cut }) {
		return nil, fmt.Errorf("--cut %d is no ordinary file's version in the source commit's set", cut)
	}
	if highest := source[len(source)-1].Version; version <= highest {
		return nil, fmt.Errorf("--version %d is not above %d, the highest version of the source commit's set", version, highest)
	}
	if timestamp := strconv.Itoa(version); len(timestamp) != 14 {
		return nil, errors.New("--version must be a valid 14-digit UTC timestamp (YYYYMMDDHHMMSS)")
	} else if _, err := time.Parse("20060102150405", timestamp); err != nil {
		return nil, errors.New("--version must be a valid 14-digit UTC timestamp (YYYYMMDDHHMMSS)")
	}
	return slices.DeleteFunc(slices.Clone(source), func(m pgmigrate.Migration) bool { return m.Version > cut }), nil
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

func replay(ctx context.Context, databaseURL string, files fs.FS) error {
	opened, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open a store on a replay's database: %w", err)
	}
	defer opened.Pool.Close()
	if err := opened.MigrateSet(ctx, files); err != nil {
		return fmt.Errorf("replay the files through the cut: %w", err)
	}
	return nil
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

type publicSchema struct {
	owner, comment string
}

func readPublicSchema(ctx context.Context, databaseURL string) (publicSchema, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return publicSchema{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var public publicSchema
	if err := conn.QueryRow(ctx, `select n.nspowner::regrole::text, coalesce(obj_description(n.oid, 'pg_namespace'), 'null')
		from pg_namespace n where n.nspname = 'public'`).Scan(&public.owner, &public.comment); err != nil {
		return publicSchema{}, fmt.Errorf("read schema public: %w", err)
	}
	return public, nil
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
	`select 'comment on ' || pg_describe_object(d.classoid, d.objoid, d.objsubid)
		from pg_description d cross join lateral pg_identify_object(d.classoid, d.objoid, d.objsubid) i
		where d.classoid <> 'pg_extension'::regclass and ` +
		madeObjects("d.classoid", "d.objoid", "coalesce(i.schema, case when d.classoid = 'pg_namespace'::regclass then i.name end, '')"),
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
}

// refuseWhatNoBaselineCarries refuses a replay that made what no baseline carries: each line that
// lostWithRunnerTables found (lost), a change of schema public's owner or comment, and what
// follows. After the replay the cut also refuses, by the object and the role, each right on a
// table, a column other than a system column, a sequence, a function, a type or a schema that
// names a role other than PUBLIC, the object's owner and the roles that the baseline makes, and
// each change of the owner's own rights on such an object, since a server can lack the one role and
// give the other another name. It refuses each row policy that names a role other than PUBLIC and
// the roles that the baseline makes. It refuses comments on the objects that the files make, save
// on an extension, on an object that belongs to one, or on a role. It refuses a right on the
// database, and a relation, a function, a type or a schema that the files make and that belongs to
// another role than the one that the cut runs as. In its looks at rights, comments and owners it
// passes over the objects of PostgreSQL's own schemas and of extensions. It reads no right on
// schema_migrations or index_build_declarations: those come from the runner after each run, and
// from the declared grants to dispatch_app.
func refuseWhatNoBaselineCarries(ctx context.Context, databaseURL string, before publicSchema, roles, lost []string) error {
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
	after, err := readPublicSchema(ctx, databaseURL)
	if err != nil {
		return err
	}
	if after != before {
		refused = append(refused, fmt.Sprintf("schema public's owner and comment were %s and %s before the replay and are %s and %s after it",
			before.owner, strconv.Quote(before.comment), after.owner, strconv.Quote(after.comment)))
	}
	if len(refused) > 0 {
		return fmt.Errorf("the replay made what no baseline carries, and no proof would find: %s", strings.Join(refused, "; "))
	}
	return nil
}

// lostWithRunnerTables answers what schema_migrations and index_build_declarations hold in the
// replay beyond, or short of, what the runner makes in a database of no files. The cut reads no
// right on them, and the dump leaves out everything else on those two tables too, so the cut
// refuses a replay where either is not as the runner makes it: one with a constraint, a row
// policy, a trigger, an index or a setting of its own; it can miss a change in the order of a
// table's columns, in its tablespace or in its access method.
func lostWithRunnerTables(ctx context.Context, server, databaseURL, noFiles string) ([]string, error) {
	scratch, err := testdb.CreateScratch(ctx, server, "template0", "baseline_cut")
	if err != nil {
		return nil, err
	}
	defer func() { _ = scratch.Drop(ctx, server) }()
	if err := replay(ctx, scratch.URL(), os.DirFS(noFiles)); err != nil {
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
	return lost, nil
}

var defaultPrivileges = regexp.MustCompile(`(?i)^alter\s+default\s+privileges\b`)

func refuseUndeclaredDefaults(ctx context.Context, server, databaseURL string, repeated []string) error {
	scratch, err := testdb.CreateScratch(ctx, server, "template0", "baseline_cut")
	if err != nil {
		return err
	}
	defer func() { _ = scratch.Drop(ctx, server) }()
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
		return fmt.Errorf("the replay's default privileges are not the ones that the statements in guards give, and the baseline carries only those: the replay has %s; the statements give %s", replayed, declared)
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
