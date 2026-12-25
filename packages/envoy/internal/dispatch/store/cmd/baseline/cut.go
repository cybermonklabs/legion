package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
	text, err := cutBaseline(context.Background(), stdout, cutInputs{server: *server, repo: *repo, from: *from, release: *release, cut: *cut, version: *version, guards: guards})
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

// cutBaseline replays the files of in.from through in.cut twice, each on a database copied from
// template0, which holds no object a file did not make, and dumps the first, whose varying cells
// it freezes and whose keyed tables it rewrites in key order. The replay is one deterministic run,
// the literals stand in for every value that varies, and the rewrite fixes each keyed table's row
// order, so identical inputs give identical bytes on the same pg_dump and server major versions.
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
	files, source, built, err := sourceSet(ctx, in.repo, from, sourceDir, &sourceBuilds{dir: scratch}, "auto", func(set []pgmigrate.Migration) error {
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
	guarded, err := guardStatements(source, in.cut, in.guards)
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
	varying, problem, err := varyingColumns(ctx, first.URL(), second.URL())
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
	if err := refuseWhatTheDumpDrops(ctx, first.URL(), public); err != nil {
		return "", err
	}
	updates, err := recomputeVarying(ctx, first.URL(), varying, found)
	if err != nil {
		return "", err
	}
	var sections [3]string
	for i, section := range []string{"pre-data", "data"} {
		if sections[i], err = dumpSection(ctx, first.URL(), section); err != nil {
			return "", err
		}
	}
	if sections[2], err = dumpPostData(ctx, first.URL(), updates); err != nil {
		return "", err
	}

	var text strings.Builder
	text.WriteString(pgmigrate.Baseline{From: from, Release: release, Covers: expectedCovers(source, in.cut)}.Header())
	// LANGUAGE sql bodies are checked at creation, but pg_dump puts functions before tables.
	text.WriteString("SET LOCAL check_function_bodies = false;\n")
	text.WriteString(sections[0])
	for _, statement := range guarded {
		text.WriteString(statement + ";\n")
	}
	text.WriteString(sections[1])
	text.WriteString(sections[2])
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

// replayedFiles is the files of source through cut, which the cut replays, older baselines among
// them. It refuses a cut that is no ordinary file's version, and a version that is not above every
// version of source or is no UTC second.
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

// varyingUpdates is the UPDATE statement of each varying column of the database q reads, in
// sortedColumns order: it sets each of the column's varying cells, each named by its key, to value
// of the column's kind.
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
		where c.relkind = 'r' and `+dbcompare.UserSchema("n.nspname")+`
			and not (n.nspname = 'public' and c.relname = 'schema_migrations')
			and `+noExtensionMember("'pg_class'::regclass", "c.oid")+`
		order by 1`)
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

// publicSchema is what a cut reads of schema public, which the dump writes nothing of unless it
// changed: its owner, its privileges and its comment.
type publicSchema struct {
	owner, privileges, comment string
}

func readPublicSchema(ctx context.Context, databaseURL string) (publicSchema, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return publicSchema{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var public publicSchema
	if err := conn.QueryRow(ctx, `select n.nspowner::regrole::text, coalesce(n.nspacl::text, 'null'), coalesce(obj_description(n.oid, 'pg_namespace'), 'null')
		from pg_namespace n where n.nspname = 'public'`).Scan(&public.owner, &public.privileges, &public.comment); err != nil {
		return publicSchema{}, fmt.Errorf("read schema public: %w", err)
	}
	return public, nil
}

// madeObjects is the condition, over the object of the catalog class, an oid expression, and the
// oid object, in the schema schema names, that picks an object the replay made and pg_dump writes:
// an oid of at least 16384 (FirstNormalObjectId: the built-in objects, schema public among them,
// carry their own comments and privileges), in a schema dbcompare.UserSchema admits, which leaves
// out those only Postgres makes (the temporary schemas among them), and no extension's member,
// whose comments and privileges its extension's script writes.
func madeObjects(class, object, schema string) string {
	return object + " >= 16384 and " + dbcompare.UserSchema(schema) + " and " + noExtensionMember(class, object)
}

// noExtensionMember is the condition that object, an oid expression of the catalog class, is no
// extension's member.
func noExtensionMember(class, object string) string {
	return "not exists (select from pg_depend e where e.classid = " + class + " and e.objid = " + object + " and e.deptype = 'e')"
}

// privilegesDiffer is the condition that acl, a non-null ACL, is not acldefault(kind, owner) as a
// set of items, as pg_dump compares them to decide whether to write a grant; kind is an expression
// of type "char".
func privilegesDiffer(acl, kind, owner string) string {
	return acl + " is not null and array(select a::text from unnest(" + acl + ") a order by 1) <> " +
		"array(select a::text from unnest(acldefault(" + kind + ", " + owner + ")) a order by 1)"
}

// whatTheDumpDrops reads each object the replay made that the dump's flags (dumpFlags) would drop
// a part of, with no finding in the proof, whose round trip takes the same flags: a comment,
// privileges other than the object's default, a default privilege, and an owner other than the
// replay's login. They read relations, columns, functions, types and schemas, the kinds of object
// a set makes.
var whatTheDumpDrops = []string{
	`select 'comment on ' || pg_describe_object(d.classoid, d.objoid, d.objsubid)
		from pg_description d cross join lateral pg_identify_object(d.classoid, d.objoid, d.objsubid) i
		where d.classoid <> 'pg_extension'::regclass and ` +
		madeObjects("d.classoid", "d.objoid", "coalesce(i.schema, case when d.classoid = 'pg_namespace'::regclass then i.name end, '')"),
	`select 'privileges of ' || pg_describe_object('pg_class'::regclass, c.oid, 0) || ' are ' || c.relacl::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where ` + madeObjects("'pg_class'::regclass", "c.oid", "n.nspname") + ` and ` +
		privilegesDiffer("c.relacl", `(case when c.relkind = 'S' then 's' else 'r' end)::"char"`, "c.relowner"),
	`select 'privileges of ' || pg_describe_object('pg_class'::regclass, c.oid, a.attnum) || ' are ' || a.attacl::text
		from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		where a.attnum > 0 and not a.attisdropped and ` + madeObjects("'pg_class'::regclass", "c.oid", "n.nspname") + ` and ` +
		privilegesDiffer("a.attacl", `'c'::"char"`, "c.relowner"),
	`select 'privileges of ' || pg_describe_object('pg_proc'::regclass, p.oid, 0) || ' are ' || p.proacl::text
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where ` + madeObjects("'pg_proc'::regclass", "p.oid", "n.nspname") + ` and ` + privilegesDiffer("p.proacl", `'f'::"char"`, "p.proowner"),
	`select 'privileges of ' || pg_describe_object('pg_type'::regclass, t.oid, 0) || ' are ' || t.typacl::text
		from pg_type t join pg_namespace n on n.oid = t.typnamespace
		where ` + madeObjects("'pg_type'::regclass", "t.oid", "n.nspname") + ` and ` + privilegesDiffer("t.typacl", `'T'::"char"`, "t.typowner"),
	`select 'privileges of schema ' || n.nspname || ' are ' || n.nspacl::text
		from pg_namespace n
		where ` + madeObjects("'pg_namespace'::regclass", "n.oid", "n.nspname") + ` and ` + privilegesDiffer("n.nspacl", `'n'::"char"`, "n.nspowner"),
	`select 'default privileges for ' || d.defaclrole::regrole::text || coalesce(' in schema ' || d.defaclnamespace::regnamespace::text, '') || ': ' || d.defaclacl::text
		from pg_default_acl d`,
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

func refuseWhatTheDumpDrops(ctx context.Context, databaseURL string, before publicSchema) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	var dropped []string
	for _, query := range whatTheDumpDrops {
		rows, err := conn.Query(ctx, query+" order by 1")
		if err != nil {
			return fmt.Errorf("read what the dump would drop: %w", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read what the dump would drop: %w", err)
		}
		dropped = append(dropped, found...)
	}
	after, err := readPublicSchema(ctx, databaseURL)
	if err != nil {
		return err
	}
	if after != before {
		dropped = append(dropped, fmt.Sprintf("schema public's owner, privileges and comment were %s, %s and %s before the replay and are %s, %s and %s after it",
			before.owner, before.privileges, strconv.Quote(before.comment), after.owner, after.privileges, strconv.Quote(after.comment)))
	}
	if len(dropped) > 0 {
		return fmt.Errorf("the replay made what the dump's --no-comments, --no-privileges and --no-owner would drop, which no proof would find: %s", strings.Join(dropped, "; "))
	}
	return nil
}

// heldObjects names each object of a database that a replay on it would carry into the dump with
// no file having made it: each extension but plpgsql, which every database holds, and each
// relation, function and type, but an extension's member (its extension named instead), a
// relation's row type and an array type, in a schema dbcompare.UserSchema admits.
var heldObjects = `select 'extension ' || quote_ident(extname) from pg_extension where extname <> 'plpgsql'
	union all
	select pg_describe_object('pg_class'::regclass, c.oid, 0) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where ` + dbcompare.UserSchema("n.nspname") + ` and ` + noExtensionMember("'pg_class'::regclass", "c.oid") + `
	union all
	select pg_describe_object('pg_proc'::regclass, p.oid, 0) from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where ` + dbcompare.UserSchema("n.nspname") + ` and ` + noExtensionMember("'pg_proc'::regclass", "p.oid") + `
	union all
	select pg_describe_object('pg_type'::regclass, t.oid, 0) from pg_type t join pg_namespace n on n.oid = t.typnamespace
		where ` + dbcompare.UserSchema("n.nspname") + ` and ` + noExtensionMember("'pg_type'::regclass", "t.oid") + `
			and t.typrelid = 0 and not exists (select from pg_type e where e.typarray = t.oid)
	order by 1`

// refuseHeldObjects refuses the database databaseURL names where it holds an object heldObjects
// names, naming each: the copy of a template that holds one, such as a server's template1 that an
// extension was created in, would carry it into a baseline that no covered file makes it in.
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
