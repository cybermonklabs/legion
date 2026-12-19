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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// cutInputs are what a cut reads: the server its replays run on; the checkout whose main holds
// from, the commit whose files it replays, and release, the release the proof of an upgrade
// migrates first; the version of the last file it covers; the baseline's own version; and the
// guards it repeats.
type cutInputs struct {
	server        string
	repo          string
	from, release string
	cut, version  int
	guards        []guard
}

// runCut is `baseline cut` over args: it writes the baseline cutBaseline makes into the checkout's
// migrations, or into --out, a file it creates, and exits 0 where it wrote it and 2 otherwise.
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

// baselineName is the file name of the baseline of version.
func baselineName(version int) string {
	return strconv.Itoa(version) + "_baseline.up.sql"
}

// writeNewFile writes text to path, a file it creates: a cut removes and replaces no file.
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

// cutBaseline makes the text of the baseline in, logging to log what it found:
//
//  1. Both commits must be commits of main and the release an ancestor of the source commit, so
//     the release holds no file the source commit lacks. The source commit's set, as its runner
//     records it (the applied texts its pinned driver reports), must hold an ordinary file of the
//     cut's version, and the baseline's version must be a valid UTC timestamp above every version.
//  2. Two empty databases each take the files at most the cut (store.Store.MigrateSet). Each column
//     whose cells differ between them takes its kind from its sources (kindOf); in the first, each
//     such cell is set to its kind's fixed literal with no trigger firing, each keyed table is
//     rewritten in its key's order with no index left marked clustered, and what the dump's flags
//     would drop with no finding in the proof is refused (refuseWhatTheDumpDrops).
//  3. pg_dump writes the first's pre-data, data and post-data sections with dumpFlags, each without
//     the lines that name a session's settings, pg_dump's restrict key or the servers' versions
//     (dumpSection).
//  4. The text is the marker, the two commits and a manifest line for each ordinary file at most
//     the cut, with what its runner records of it, or an older baseline's pinned record for a file
//     that one covers; then check_function_bodies off for the load's transaction, since a LANGUAGE
//     sql body is checked at creation and functions come before tables; the pre-data section; each
//     guard's statements (guardStatements); the data section; an UPDATE of each varying column that
//     computes each varying cell again with its kind's expression; and the post-data section. It
//     refuses a text that holds CONCURRENTLY, which no statement of a transaction may, or that
//     pgmigrate.Load refuses beside the source commit's set.
//
// The replay is one deterministic run, the literals stand in for every value that varies, and the
// rewrite fixes each keyed table's row order, so identical inputs, with the same pg_dump and server
// major versions, give identical bytes.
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
	for i, section := range []string{"pre-data", "data", "post-data"} {
		if sections[i], err = dumpSection(ctx, first.url, section); err != nil {
			return "", err
		}
	}

	var text strings.Builder
	text.WriteString("-- pgmigrate:baseline\n-- pgmigrate:from " + from + "\n-- pgmigrate:release " + release + "\n")
	for _, c := range covers {
		text.WriteString(c.Line() + "\n")
	}
	text.WriteString("SET LOCAL check_function_bodies = false;\n")
	text.WriteString(sections[0])
	for _, statement := range guarded {
		text.WriteString(statement + ";\n")
	}
	text.WriteString(sections[1])
	for _, update := range updates {
		text.WriteString(update + "\n")
	}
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

// commitOfMain is the full hash of commit, which flag gave, once main holds it.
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

// coveredBy is the manifest of a baseline of version, cut at cut from source, a whole set as its
// runner records it, and the files a replay through the cut applies. It refuses a cut that is no
// ordinary file's version and a version at or below the set's highest.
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
		prefix = append(prefix, m)
		if m.Baseline != nil {
			continue
		}
		pinned, ok := older[m.Version]
		if !ok {
			pinned = pgmigrate.CoveredRecord(m)
		}
		covers = append(covers, pinned)
	}
	return covers, prefix, nil
}

// copyFiles copies each file of migrations, and its rollback script, from files' migrations/ into
// dir's.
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

// replay migrates the database databaseURL names over files with this binary's runner.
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
func freezeVarying(ctx context.Context, databaseURL string, varying map[column][]key, found map[column]*kind) error {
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
// computes it again, after the data section and before any trigger exists.
func recomputeVarying(ctx context.Context, databaseURL string, varying map[column][]key, found map[column]*kind) ([]string, error) {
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

// refuseWhatTheDumpDrops refuses a replay, the database databaseURL names, that made an object the
// dump would drop a part of (whatTheDumpDrops), or changed the owner, privileges or comment of
// schema public from before, read in the same database before its replay, naming each.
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

// dumpSection is pg_dump's section of the database databaseURL names, taken with dumpFlags,
// without its session lines (sessionLine).
func dumpSection(ctx context.Context, databaseURL, section string) (string, error) {
	dump, err := pgDump(ctx, databaseURL, "--section="+section)
	if err != nil {
		return "", err
	}
	var kept strings.Builder
	for line := range strings.Lines(dump) {
		if !sessionLine.MatchString(strings.TrimSuffix(line, "\n")) {
			kept.WriteString(line)
		}
	}
	return kept.String(), nil
}
