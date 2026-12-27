package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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
	if _, err := serverOf(*server); err != nil {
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
	files, err := archivedSet(ctx, in.repo, from, sourceDir)
	if err != nil {
		return "", err
	}
	source, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		return "", fmt.Errorf("the set of %s: %w", from, err)
	}
	if _, _, err := coveredBy(source, in.cut, in.version); err != nil {
		return "", err
	}
	releaseFiles, err := archivedSet(ctx, in.repo, release, filepath.Join(scratch, "release"))
	if err != nil {
		return "", err
	}
	releaseSet, err := pgmigrate.Load(releaseFiles, "migrations")
	if err != nil {
		return "", fmt.Errorf("the set of --release %s: %w", release, err)
	}
	released := make(map[int]bool, len(releaseSet))
	for _, migration := range releaseSet {
		released[migration.Version] = true
	}
	for _, old := range source {
		if migration, ok := pgmigrate.SupersededBy(source, old); ok && released[old.Version] && !released[migration.Version] {
			return "", fmt.Errorf("--release %s holds %s but not %s, which supersedes it; choose a release that holds %s or neither file", release, old.Name, migration.Name, migration.Name)
		}
	}
	began := time.Now()
	driver, err := buildSourceDriver(ctx, in.repo, from, filepath.Join(scratch, "driver"))
	if err != nil {
		return "", err
	}
	applied, err := driverAppliedTexts(ctx, driver)
	if err != nil {
		return "", err
	}
	if err := applySourceTexts(source, applied); err != nil {
		return "", fmt.Errorf("the source runner of %s: %w", from, err)
	}
	_, _ = fmt.Fprintf(log, "cut: built the source driver of %s and read %d applied texts in %s\n", from, len(applied), time.Since(began).Round(time.Millisecond))
	covers, prefix, err := coveredBy(source, in.cut, in.version)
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

	first, err := createDatabase(ctx, in.server, "baseline_cut")
	if err != nil {
		return "", err
	}
	defer func() { _ = first.drop(ctx, in.server) }()
	second, err := createDatabase(ctx, in.server, "baseline_cut")
	if err != nil {
		return "", err
	}
	defer func() { _ = second.drop(ctx, in.server) }()
	public, err := readPublicSchema(ctx, first.url)
	if err != nil {
		return "", err
	}
	for _, database := range []scratchDatabase{first, second} {
		if err := replay(ctx, database.url, os.DirFS(prefixDir)); err != nil {
			return "", err
		}
	}
	_, _ = fmt.Fprintf(log, "cut: replayed the %d files of %s through version %d twice\n", len(prefix), from, in.cut)
	varying, err := varyingColumns(ctx, first.url, second.url)
	if err != nil {
		return "", err
	}
	found, records, problems := kindsOf(prefix, varying)
	for _, record := range records {
		_, _ = fmt.Fprintf(log, "cut: %s\n", record)
	}
	if len(problems) > 0 {
		return "", errors.Join(problems...)
	}
	if err := freezeVarying(ctx, first.url, varying, found); err != nil {
		return "", err
	}
	if err := clusterInKeyOrder(ctx, first.url); err != nil {
		return "", err
	}
	if err := refuseWhatTheDumpDrops(ctx, first.url, public); err != nil {
		return "", err
	}
	updates, err := recomputeVarying(ctx, first.url, varying, found)
	if err != nil {
		return "", err
	}
	var sections [3]string
	for i, section := range []string{"pre-data", "data"} {
		if sections[i], err = dumpSection(ctx, first.url, section); err != nil {
			return "", err
		}
	}
	if sections[2], err = dumpPostData(ctx, first.url, updates); err != nil {
		return "", err
	}

	var text strings.Builder
	text.WriteString("-- pgmigrate:baseline\n-- pgmigrate:from " + from + "\n-- pgmigrate:release " + release + "\n")
	for _, c := range covers {
		text.WriteString(c.Line() + "\n")
	}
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

func coveredBy(source []pgmigrate.Migration, cut, version int) ([]pgmigrate.Covered, []pgmigrate.Migration, error) {
	older := map[int]pgmigrate.Covered{}
	var cutFile bool
	for _, m := range source {
		if m.Baseline != nil {
			for _, c := range m.Baseline.Covers {
				older[c.Version] = c
			}
		} else if m.Version == cut {
			cutFile = true
		}
	}
	if !cutFile {
		return nil, nil, fmt.Errorf("--cut %d is no ordinary file's version in the source commit's set", cut)
	}
	if highest := source[len(source)-1].Version; version <= highest {
		return nil, nil, fmt.Errorf("--version %d is not above %d, the highest version of the source commit's set", version, highest)
	}
	if timestamp := strconv.Itoa(version); len(timestamp) != 14 {
		return nil, nil, fmt.Errorf("--version must be a valid 14-digit UTC timestamp (YYYYMMDDHHMMSS)")
	} else if _, err := time.Parse("20060102150405", timestamp); err != nil {
		return nil, nil, fmt.Errorf("--version must be a valid 14-digit UTC timestamp (YYYYMMDDHHMMSS)")
	}
	var covers []pgmigrate.Covered
	var prefix []pgmigrate.Migration
	for _, m := range source {
		if m.Version > cut {
			continue
		}
		if next, ok := pgmigrate.SupersededBy(source, m); ok && next.Version > cut {
			return nil, nil, fmt.Errorf("--cut %d covers %s but not %s, which supersedes it: a baseline must cover both files", cut, m.Name, next.Name)
		}
		prefix = append(prefix, m)
		if m.Baseline != nil {
			continue
		}
		pinned, ok := older[m.Version]
		if !ok {
			pinned = coveredRunRecord(source, m)
		}
		covers = append(covers, pinned)
	}
	return covers, prefix, nil
}

func coveredRunRecord(set []pgmigrate.Migration, migration pgmigrate.Migration) pgmigrate.Covered {
	record := pgmigrate.CoveredRecord(migration)
	if next, ok := pgmigrate.SupersededBy(set, migration); ok {
		record.Applied = next.AppliedChecksum()
	}
	return record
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

// freezeVarying sets each varying cell of the database databaseURL names to its kind's fixed
// literal, in one transaction in which no trigger fires: a trigger on such a table writes rows of
// its own, as graph_nodes' and graph_tuples' write revision rows, which the dump would then carry.
func freezeVarying(ctx context.Context, databaseURL string, varying map[column][]key, found map[column]varyingKind) error {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local session_replication_role = replica"); err != nil {
			return fmt.Errorf("fire no trigger in the freeze of the varying cells: %w", err)
		}
		for _, c := range sortedColumns(varying) {
			table, err := describeTable(ctx, tx, c.Schema, c.Table)
			if err != nil {
				return err
			}
			cell, _ := table.column(c.Column)
			where, err := table.keyClause(varying[c])
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update "+table.sql+" set "+cell.sql+" = "+found[c].literal+" where "+where); err != nil {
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
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var updates []string
	for _, c := range sortedColumns(varying) {
		table, err := describeTable(ctx, conn, c.Schema, c.Table)
		if err != nil {
			return nil, err
		}
		cell, _ := table.column(c.Column)
		where, err := table.keyClause(varying[c])
		if err != nil {
			return nil, err
		}
		updates = append(updates, "UPDATE "+table.sql+" SET "+cell.sql+" = "+found[c].expression+" WHERE "+where+";")
	}
	return updates, nil
}

// clusterInKeyOrder rewrites each table of the database databaseURL names that has a primary key,
// each partition among them and never a partitioned parent, in its key's order, and clears the
// mark that leaves on its index, which pg_dump would write as CLUSTER ON and no replay holds:
// pg_dump writes a table's rows in its heap's order, which a replay's updates leave in no fixed
// order, and Postgres refuses to clear a mark on a partitioned parent. It refuses a database in
// which any index is still marked clustered.
func clusterInKeyOrder(ctx context.Context, databaseURL string) error {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `select quote_ident(n.nspname) || '.' || quote_ident(c.relname), quote_ident(i.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		join pg_index x on x.indrelid = c.oid and x.indisprimary
		join pg_class i on i.oid = x.indexrelid
		where c.relkind = 'r' and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
			and not (n.nspname = 'public' and c.relname = 'schema_migrations')
			and not exists (select from pg_depend e where e.classid = 'pg_class'::regclass and e.objid = c.oid and e.deptype = 'e')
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
	conn, err := connect(ctx, databaseURL)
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
// carry their own comments and privileges), outside information_schema and every schema named
// pg_*, which only Postgres makes (the temporary schemas among them), and no extension's member,
// whose comments and privileges its extension's script writes.
func madeObjects(class, object, schema string) string {
	return object + " >= 16384 and " + schema + " <> 'information_schema' and " + schema + " !~ '^pg_' " +
		"and not exists (select from pg_depend e where e.classid = " + class + " and e.objid = " + object + " and e.deptype = 'e')"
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
		where ` + madeObjects("'pg_class'::regclass", "c.oid", "n.nspname") + ` and c.relowner <> current_user::regrole`,
	`select 'owner of ' || pg_describe_object('pg_proc'::regclass, p.oid, 0) || ' is ' || p.proowner::regrole::text || ', not ' || current_user
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where ` + madeObjects("'pg_proc'::regclass", "p.oid", "n.nspname") + ` and p.proowner <> current_user::regrole`,
	`select 'owner of ' || pg_describe_object('pg_type'::regclass, t.oid, 0) || ' is ' || t.typowner::regrole::text || ', not ' || current_user
		from pg_type t join pg_namespace n on n.oid = t.typnamespace
		where ` + madeObjects("'pg_type'::regclass", "t.oid", "n.nspname") + ` and t.typowner <> current_user::regrole`,
	`select 'owner of schema ' || n.nspname || ' is ' || n.nspowner::regrole::text || ', not ' || current_user
		from pg_namespace n
		where ` + madeObjects("'pg_namespace'::regclass", "n.oid", "n.nspname") + ` and n.nspowner <> current_user::regrole`,
}

func refuseWhatTheDumpDrops(ctx context.Context, databaseURL string, before publicSchema) error {
	conn, err := connect(ctx, databaseURL)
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

// sessionLine matches, a whole line, each line pg_dump writes that names a session's setting, its
// restrict key or the servers' versions: the settings are the runner's, the key is no SQL, and the
// versions would make two cuts on two minor versions differ. A function's SET clause is indented,
// so it stays.
var sessionLine = regexp.MustCompile(`^(?:SET (?:statement_timeout|lock_timeout|idle_in_transaction_session_timeout|transaction_timeout|client_encoding|standard_conforming_strings|check_function_bodies|xmloption|client_min_messages|row_security|default_tablespace|default_table_access_method) = .*;|SELECT pg_catalog\.set_config\('search_path', '', false\);|\\(?:restrict|unrestrict) ` + restrictKey + `|-- Dumped (?:from database|by pg_dump) version .*)$`)

func dumpSection(ctx context.Context, databaseURL, section string) (string, error) {
	dump, err := pgDump(ctx, databaseURL, "--section="+section)
	if err != nil {
		return "", err
	}
	return withoutSessionLines(dump), nil
}

func withoutSessionLines(dump string) string {
	var kept strings.Builder
	for line := range strings.Lines(dump) {
		if !sessionLine.MatchString(strings.TrimSuffix(line, "\n")) {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

// dumpPostData is the post-data section of the database databaseURL names, as dumpSection writes
// it but with each index, and each constraint that builds one, in the order of the indexes' OIDs:
// the order the replayed files built them in. pg_dump writes them by name, and the planner reads a
// table's indexes in OID order and keeps the first of two plans of equal cost, so a database the
// baseline built would plan some queries otherwise than every database the files migrated. The
// section goes through an archive, whose list (pg_restore --list) names each entry by its catalog
// row, and comes back as text in the list's new order (pg_restore --use-list).
//
// It holds recompute, the baseline's UPDATE statements (recomputeVarying), after the last of those
// indexes and before every entry after them, the triggers and foreign keys among them
// (afterTheIndexes). Before its indexes exist, an UPDATE of a table can be HOT, and an index built
// later in the same transaction over a row it updated so gets indcheckxmin: the planner leaves that
// index out of a statement's plans while a transaction that holds a transaction ID older than the
// index's pg_index row runs, in any database of the server. After the indexes, no index is built
// over a row the load updated; before the triggers, no trigger fires on the UPDATEs.
func dumpPostData(ctx context.Context, databaseURL string, recompute []string) (string, error) {
	scratch, err := os.MkdirTemp("", "baseline-post-data-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	archive, listFile := filepath.Join(scratch, "post-data.dump"), filepath.Join(scratch, "post-data.list")
	// pg_dump takes a restrict key for a plain dump alone; pg_restore writes the text with it.
	flags := slices.DeleteFunc(slices.Clone(dumpFlags), func(flag string) bool { return strings.HasPrefix(flag, "--restrict-key=") })
	if _, err := postgresClient(ctx, "pg_dump", "--section=post-data --format=custom of the database",
		append(flags, "--section=post-data", "--format=custom", "--file="+archive, "--dbname="+databaseURL)...); err != nil {
		return "", err
	}
	list, err := postgresClient(ctx, "pg_restore", "--list of the post-data archive", "--list", archive)
	if err != nil {
		return "", err
	}
	built, err := indexesBuilt(ctx, databaseURL)
	if err != nil {
		return "", err
	}
	ordered, indexes, err := inIndexOrder(list, built)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(listFile, []byte(ordered), 0o644); err != nil {
		return "", err
	}
	dump, err := postgresClient(ctx, "pg_restore", "--use-list of the post-data archive",
		"--no-owner", "--no-privileges", "--no-comments", "--restrict-key="+restrictKey, "--use-list="+listFile, "--file=-", archive)
	if err != nil {
		return "", err
	}
	return afterTheIndexes(withoutSessionLines(dump), indexes, recompute)
}

// entryHeader matches the comment pg_restore writes above each entry of a text dump, and holds the
// entry's type, such as INDEX, CONSTRAINT, CHECK CONSTRAINT or TRIGGER.
var entryHeader = regexp.MustCompile(`(?m)^--\n-- Name: .*; Type: ([A-Z ]+); Schema: .*\n--\n`)

// dumpComplete is the comment pg_restore writes at the end of a text dump.
const dumpComplete = "--\n-- PostgreSQL database dump complete\n--\n"

// afterTheIndexes is post, the text of a post-data list whose indexes and the constraints that
// build one stand in one run of indexes entries (inIndexOrder), with statements after the run:
// before the next entry's header, or before the dump's closing comment where no entry follows.
// With no index, they come before the first entry. It refuses a text whose entries of type INDEX
// or CONSTRAINT are not one run of indexes entries, since a statement could then come before an
// index, and one that holds a trigger or a rule before the statements, which would fire on them.
func afterTheIndexes(post string, indexes int, statements []string) (string, error) {
	if len(statements) == 0 {
		return post, nil
	}
	headers := entryHeader.FindAllStringSubmatchIndex(post, -1)
	kindOf := func(at int) string { return post[headers[at][2]:headers[at][3]] }
	var run []int
	for at := range headers {
		if kind := kindOf(at); kind == "INDEX" || kind == "CONSTRAINT" {
			run = append(run, at)
		}
	}
	if len(run) != indexes || (indexes > 0 && run[indexes-1]-run[0] != indexes-1) {
		return "", fmt.Errorf("the post-data text holds %d entries of type INDEX or CONSTRAINT among its %d entries, not its %d indexes in one run", len(run), len(headers), indexes)
	}
	next := 0
	if indexes > 0 {
		next = run[indexes-1] + 1
	}
	for at := range next {
		if kind := kindOf(at); kind == "TRIGGER" || kind == "RULE" {
			return "", fmt.Errorf("the post-data text's entry %d, of type %s, comes before its indexes' end, so it would fire on the baseline's UPDATE statements", at+1, kind)
		}
	}
	end := strings.Index(post, dumpComplete)
	if next < len(headers) {
		end = headers[next][0]
	}
	if end < 0 {
		return "", errors.New("the post-data text holds no closing comment of a dump")
	}
	var text strings.Builder
	text.WriteString(post[:end])
	for _, statement := range statements {
		text.WriteString(statement + "\n")
	}
	text.WriteString(post[end:])
	return text.String(), nil
}

// catalogRow names a row of a system catalog as pg_restore --list does: the catalog's OID and the
// row's.
type catalogRow struct{ catalog, row uint32 }

// indexesBuilt maps each index of the database databaseURL names, and each primary key, unique and
// exclusion constraint, which builds one, to the OID of its index.
func indexesBuilt(ctx context.Context, databaseURL string) (map[catalogRow]uint32, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `select 'pg_class'::regclass::oid, indexrelid, indexrelid from pg_index
		union all
		select 'pg_constraint'::regclass::oid, oid, conindid from pg_constraint where contype in ('p', 'u', 'x')`)
	if err != nil {
		return nil, fmt.Errorf("read the indexes' OIDs: %w", err)
	}
	built := map[catalogRow]uint32{}
	var row catalogRow
	var index uint32
	if _, err := pgx.ForEachRow(rows, []any{&row.catalog, &row.row, &index}, func() error {
		built[row] = index
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the indexes' OIDs: %w", err)
	}
	return built, nil
}

// inIndexOrder is list, a pg_restore --list, with each entry whose catalog row built maps moved to
// where the first of them stands, in the order of the OIDs built maps them to, and the number of
// such entries. Every other entry keeps its order: before them where it stood before the first,
// after them where it stood after. Nothing an index needs comes after the first index of the list,
// and whatever needs an index (a foreign key, an attachment) already comes after the last.
func inIndexOrder(list string, built map[catalogRow]uint32) (string, int, error) {
	type entry struct {
		line  string
		index uint32
	}
	var before, after strings.Builder
	var found []entry
	for line := range strings.Lines(list) {
		var index uint32
		var ok bool
		if !strings.HasPrefix(line, ";") && strings.TrimSpace(line) != "" {
			var id int
			var row catalogRow
			if _, err := fmt.Sscanf(line, "%d; %d %d", &id, &row.catalog, &row.row); err != nil {
				return "", 0, fmt.Errorf("read the archive's list line %q: %w", strings.TrimSpace(line), err)
			}
			index, ok = built[row]
		}
		switch {
		case ok:
			found = append(found, entry{line, index})
		case len(found) == 0:
			before.WriteString(line)
		default:
			after.WriteString(line)
		}
	}
	slices.SortStableFunc(found, func(a, b entry) int { return cmp.Compare(a.index, b.index) })
	for _, e := range found {
		before.WriteString(e.line)
	}
	return before.String() + after.String(), len(found), nil
}
