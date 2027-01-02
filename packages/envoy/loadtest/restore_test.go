package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func writeDirectRestoreTestDump(t *testing.T, snapshot time.Time) restoreTestDump {
	t.Helper()
	source := storetest.Open(t)
	seedRestoreTestSource(t, source)
	return dumpRestoreTestSource(t, source, snapshot)
}

// TestTheRestoreLoadsADumpOfASeedWithItsMaskedColumnsByTheirRules restores a seed's dump into an
// empty database, the restore starting 24 hours after the dump's snapshot: every table holds the
// source's rows, a masked column its rule's value and no seeded credential, and the database
// records the dump as the copy's source, with the restore's start as the start of the copy's build.
func TestTheRestoreLoadsADumpOfASeedWithItsMaskedColumnsByTheirRules(t *testing.T) {
	t.Parallel()
	snapshot := time.Now().Add(-25 * time.Hour).UTC()
	start := snapshot.Add(24 * time.Hour)
	dump := writeDirectRestoreTestDump(t, snapshot)
	target := restoreTestTarget(t)
	src, err := restoreDump(context.Background(), target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2}, newLogger("restore"))
	if err != nil {
		t.Fatalf("restoreDump: %v", err)
	}
	want := restoreTestTableDigests(t, dump.srcDSN, true)
	got := restoreTestTableDigests(t, target, false)
	if len(got) != len(want) {
		t.Errorf("the restored database holds %d tables, the source %d", len(got), len(want))
	}
	for table, w := range want {
		if got[table] != w {
			t.Errorf("table %s: restored %q, want the source's (masked) %q", table, got[table], w)
		}
	}
	ctx := context.Background()
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	var leaks int
	if err := restored.Pool.QueryRow(ctx, `select
		(select count(*) from people where refresh_token = $1) +
		(select count(*) from github_connections where access_token = $1 or refresh_token = $1) +
		(select count(*) from agent_tokens where token_hash = convert_to($1, 'UTF8')) +
		(select count(*) from agent_read_tokens where token_hash = convert_to($1, 'UTF8'))`, restoreTestSecret).Scan(&leaks); err != nil {
		t.Fatal(err)
	}
	if leaks != 0 {
		t.Errorf("the restored database holds %d seeded credentials", leaks)
	}
	recorded, ok, err := readRestoreSource(ctx, restored.Pool)
	if err != nil || !ok {
		t.Fatalf("read the restore's source record: ok %t, %v", ok, err)
	}
	raw, err := os.ReadFile(filepath.Join(dump.dir, restoreManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if recorded.Kind != copySourceDump || !recorded.SnapshotTime.Equal(snapshot) || recorded.DumpPrefix != "dumps/test/" ||
		recorded.ManifestSHA256 != hex.EncodeToString(sum[:]) || recorded.ReleaseLastMigration == "" || recorded.RestoredAt == nil ||
		!recorded.BuildStartedAt.Equal(start) {
		t.Errorf("the source record is %+v; want kind dump, snapshot %s, the manifest's SHA-256 and last migration, and the build's start %s", recorded, snapshot, start)
	}
	if recorded.SnapshotTime != src.SnapshotTime || recorded.ManifestSHA256 != src.ManifestSHA256 {
		t.Errorf("the recorded source %+v is not the one restoreDump returned %+v", recorded, src)
	}
}

// TestTheRestoreCreatesTheDumpsExtensionsInADatabaseThatHoldsNone restores a seed's dump into a
// database made from template0, which holds no extension, as a server whose template1 holds none
// of Dispatch's would make it: the restore creates the dump's vector, pg_textsearch and btree_gin
// before the masked tables' structure, and every table holds the source's rows. vector and
// pg_textsearch are not trusted extensions, so only a superuser creates them, and the test skips
// where its login is not one.
func TestTheRestoreCreatesTheDumpsExtensionsInADatabaseThatHoldsNone(t *testing.T) {
	t.Parallel()
	admin, _ := restoreTestServer(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var superuser bool
	err = conn.QueryRow(ctx, `select rolsuper from pg_roles where rolname = current_user`).Scan(&superuser)
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !superuser {
		t.Skip("the test's login is no superuser, so it cannot create vector or pg_textsearch, which are not trusted")
	}
	dump := writeRestoreTestDump(t, time.Now().Add(-time.Hour).UTC())
	target := testdb.DatabaseOn(t, admin, "template0", "restore_test")
	if _, err := restoreDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore")); err != nil {
		t.Fatalf("restoreDump into a database with no extension: %v", err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	var extensions []string
	if err := restored.Pool.QueryRow(ctx, `select coalesce(array_agg(extname::text order by extname), '{}') from pg_extension
		where extname in ('btree_gin', 'pg_textsearch', 'vector')`).Scan(&extensions); err != nil {
		t.Fatal(err)
	}
	if want := []string{"btree_gin", "pg_textsearch", "vector"}; !slices.Equal(extensions, want) {
		t.Errorf("the restored database holds the extensions %v; want %v", extensions, want)
	}
	want := restoreTestTableDigests(t, dump.srcDSN, true)
	got := restoreTestTableDigests(t, target, false)
	for table, w := range want {
		if got[table] != w {
			t.Errorf("table %s: restored %q, want the source's (masked) %q", table, got[table], w)
		}
	}
}

// writeDumpOfIssues writes the dump of an issues table that holds a row and, with policy, a policy
// for the role dispatch_app, then drops the database and the role from the server.
func writeDumpOfIssues(t *testing.T, admin *pgx.Conn, server url.URL, policy bool) string {
	t.Helper()
	ctx := context.Background()
	execute := func(conn *pgx.Conn, statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	execute(admin, `create role dispatch_app`, `create database policy_source`)
	source := testdb.DatabaseURL(server, "policy_source")
	conn, err := pgx.Connect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	execute(conn, `create table issues (key text primary key)`, `insert into issues values ('RLS-1')`,
		`create table projects (key text primary key, created_at timestamptz not null)`)
	if policy {
		execute(conn, `alter table issues enable row level security`, `create policy issue_viewer on issues for all to dispatch_app using (true)`)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	from, err := newRestoreTarget(source)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "dispatch.pgdump")
	if err := from.run(ctx, newLogger("restore-test"), "pg_dump", "--format=custom", "--file="+file); err != nil {
		t.Fatal(err)
	}
	execute(admin, `drop database policy_source`, `drop role dispatch_app`)
	return file
}

// rolesOfTheMigrations reads the roles that a migrated database's grants and row policies name.
func rolesOfTheMigrations(t *testing.T) []string {
	t.Helper()
	var names []string
	if err := storetest.OpenWithReadRole(t).Pool.QueryRow(t.Context(), `select array_agg(distinct r.rolname::text)
		from pg_shdepend d join pg_roles r on r.oid = d.refobjid join pg_database b on b.oid = d.dbid
		where b.datname = current_database() and d.refclassid = 'pg_authid'::regclass and d.deptype in ('a', 'r')
			and r.rolname <> current_user`).Scan(&names); err != nil {
		t.Fatalf("read the roles that the migrations name: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("a migrated database names no role")
	}
	return names
}

// TestARestoreMakesTheRolesOfADumpsPolicy restores, as a login that is no superuser, a dump whose
// issues table has a policy for dispatch_app into a server that has no such role, and then into a
// second database of that server, where the roles stand. pg_dump writes the role's name into the
// policy with --no-owner and --no-privileges too. Each time the policy names dispatch_app, the role
// can neither log in nor pass row security, and the restoring login can take it and inherits
// nothing from it. A login that may create no role is refused before the restore writes anything,
// so the same database takes the next restore. A dump without a policy, restored once the server has
// lost the roles again, brings each role that the migrations name too, since those that run after the
// restore name them and none makes them again, and dispatch_open, which a newer server's policies name. Roles belong to a server, so each case has a server
// of its own, and no other test sees them.
func TestARestoreMakesTheRolesOfADumpsPolicy(t *testing.T) {
	t.Parallel()
	named := append(rolesOfTheMigrations(t), "dispatch_open")
	for _, form := range []struct {
		name    string
		restore func(t *testing.T, file, target string) error
	}{
		{"a dump", func(t *testing.T, file, target string) error {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "dispatch.pgdump"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			var load []dumpLoadStep
			for _, section := range restoreSections {
				load = append(load, dumpLoadStep{Part: "dispatch.pgdump", Section: section})
			}
			writeRestoreTestPartsManifest(t, dir, restoreRecentSnapshot(), "20261225194950", load)
			_, err = restoreDump(t.Context(), target, restoreOptions{Dir: dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore"))
			return err
		}},
		{"a seed", func(t *testing.T, file, target string) error {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			seed, dir := writeRestoreTestSeedParts(t, raw), t.TempDir()
			carryRestoreTestSeed(t, seed, dir, seed.parts)
			_, err = restoreSeed(t.Context(), target, restoreTestSeedOptions(seed, dir, time.Minute, time.Now().UTC()), newLogger("restore"))
			return err
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			_, dsn := continuationPostgres(t)
			server, err := url.Parse(dsn)
			if err != nil {
				t.Fatal(err)
			}
			admin, err := pgx.Connect(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()
			file, bare := writeDumpOfIssues(t, admin, *server, true), writeDumpOfIssues(t, admin, *server, false)
			for _, statement := range []string{`create role restorer login`, `create database first owner restorer`, `create database second owner restorer`} {
				if _, err := admin.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			server.User = url.User("restorer")
			if err := form.restore(t, file, testdb.DatabaseURL(*server, "first")); err == nil || !strings.Contains(err.Error(), "make the roles of Dispatch's migrations") {
				t.Errorf("the restore of a login that may create no role answers %v, want the refusal to name the migrations' roles", err)
			}
			if _, err := admin.Exec(ctx, `alter role restorer createrole`); err != nil {
				t.Fatal(err)
			}
			for _, database := range []string{"first", "second"} {
				target := testdb.DatabaseURL(*server, database)
				if err := form.restore(t, file, target); err != nil {
					t.Fatalf("the %s restore into the server: %v", database, err)
				}
				restored, err := pgx.Connect(ctx, target)
				if err != nil {
					t.Fatal(err)
				}
				var policy string
				var bound, limited, settable, inherited bool
				err = restored.QueryRow(ctx, `select
					(select tablename || ' ' || policyname || ' ' || roles::text from pg_policies),
					(select not (rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls or rolinherit) from pg_roles where rolname = 'dispatch_app'),
					(select not rolcanlogin from pg_roles where rolname = 'dispatch_row_limited'),
					pg_has_role('restorer', 'dispatch_app', 'SET'), pg_has_role('restorer', 'dispatch_app', 'USAGE')`).
					Scan(&policy, &bound, &limited, &settable, &inherited)
				_ = restored.Close(ctx)
				if err != nil {
					t.Fatalf("read the policy and the roles after the %s restore: %v", database, err)
				}
				if want := "issues issue_viewer {dispatch_app}"; policy != want || !bound || !limited || !settable || inherited {
					t.Errorf("after the %s restore the policy is %q (want %q), dispatch_app is without a login and every privilege %t, dispatch_row_limited without a login %t, the login can take dispatch_app %t and inherits it %t (want true, true, true, false)",
						database, policy, want, bound, limited, settable, inherited)
				}
			}
			for _, statement := range []string{`drop database first`, `drop database second`, `drop role dispatch_app`, `drop role dispatch_row_limited`,
				`drop role if exists dispatch_reader`, `drop role dispatch_open`, `create database third owner restorer`} {
				if _, err := admin.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := form.restore(t, bare, testdb.DatabaseURL(*server, "third")); err != nil {
				t.Fatalf("the restore without a policy: %v", err)
			}
			var missing []string
			if err := admin.QueryRow(ctx, `select coalesce(array_agg(n order by n), '{}') from unnest($1::text[]) n
				where not exists (select from pg_roles where rolname = n and not rolcanlogin)`, named).Scan(&missing); err != nil {
				t.Fatal(err)
			}
			if len(missing) > 0 {
				t.Errorf("after the restore without a policy the server has no role %s without a login, which the migrations name", strings.Join(missing, ", "))
			}
		})
	}
}

// TestTheRestoreBuildsABM25IndexWhereNoParallelWorkerCanLaunch restores, with --jobs 2, the dump of
// a table of 100,000 rows with a bm25 index into a database whose max_parallel_workers is 0, where
// no parallel worker can launch. The table's parallel_workers storage parameter makes the planner
// give each build of its indexes parallel workers, and pg_textsearch builds a bm25 index with them
// where the table's reltuples is 100,000 or more, as the statistics the dump carries (pg_dump
// --statistics) set it before the index builds. The restore builds the index; the same restore
// without restorePGOptions fails, pg_textsearch answering "parallel index build: could not launch
// any workers". The materialized view, which pg_restore fills in post-data, keeps the memory that the
// session had for the builds.
//
//nolint:paralleltest // it replaces the package variable restorePGOptions.
func TestTheRestoreBuildsABM25IndexWhereNoParallelWorkerCanLaunch(t *testing.T) {
	admin, _ := restoreTestServer(t)
	ctx := context.Background()
	srcDSN := testdb.DatabaseOn(t, admin, "", "restore_test")
	src, err := pgx.Connect(ctx, srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`create extension if not exists pg_textsearch`,
		`create table projects (key text, created_at timestamptz)`,
		`create table bm25_items (id integer, body text) with (parallel_workers = 2)`,
		`insert into bm25_items select g, 'word' || (g % 97) from generate_series(1, 100000) g`,
		`analyze bm25_items`,
		`set max_parallel_maintenance_workers = 0`,
		`create index bm25_items_body on bm25_items using bm25 (body) with (text_config = 'english')`,
		`create materialized view build_session as select current_setting('maintenance_work_mem') as memory`,
	} {
		if _, err := src.Exec(ctx, stmt); err != nil {
			_ = src.Close(ctx)
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := src.Close(ctx); err != nil {
		t.Fatal(err)
	}
	dumper, err := newRestoreTarget(srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := dumper.run(ctx, newLogger("restore-test"), "pg_dump", "--format=custom", "--statistics", "--file="+filepath.Join(dir, "bm25.pgdump")); err != nil {
		t.Fatal(err)
	}
	writeRestoreTestPartsManifest(t, dir, restoreRecentSnapshot(), "0", []dumpLoadStep{
		{Part: "bm25.pgdump", Section: "pre-data"}, {Part: "bm25.pgdump", Section: "data"}, {Part: "bm25.pgdump", Section: "post-data"},
	})
	restore := func(t *testing.T) (string, string, error) {
		t.Helper()
		target := restoreTestTarget(t)
		conn, err := pgx.Connect(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, "alter database "+pgx.Identifier{conn.Config().Database}.Sanitize()+" set max_parallel_workers = 0")
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		_, err = restoreDump(ctx, target, restoreOptions{Dir: dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore", &out))
		return target, out.String(), err
	}
	t.Run("restorePGOptions", func(t *testing.T) {
		target, logged, err := restore(t)
		if err != nil {
			t.Fatalf("restoreDump: %v; it logged:\n%s", err, logged)
		}
		conn, err := pgx.Connect(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		var rows int64
		var valid bool
		var memory string
		if err := conn.QueryRow(ctx, `select (select count(*) from bm25_items),
			(select indisvalid from pg_index where indexrelid = 'bm25_items_body'::regclass),
			(select memory from build_session)`).Scan(&rows, &valid, &memory); err != nil {
			t.Fatal(err)
		}
		if rows != 100000 || !valid {
			t.Errorf("the restored table holds %d rows, and its bm25 index is valid: %t; want 100000 rows and a valid index", rows, valid)
		}
		if memory != "2GB" {
			t.Errorf("the restore built its indexes with a maintenance_work_mem of %s, want 2GB", memory)
		}
	})
	t.Run("no restorePGOptions", func(t *testing.T) {
		was := restorePGOptions
		restorePGOptions = ""
		t.Cleanup(func() { restorePGOptions = was })
		_, logged, err := restore(t)
		const step, refusal = "load step 2 (bm25.pgdump --section=post-data)", "parallel index build: could not launch any workers"
		if err == nil || !strings.Contains(err.Error(), step) || !strings.Contains(logged, refusal) {
			t.Errorf("without restorePGOptions the restore answered %v, logging:\n%s\nwant a failure of %s, pg_restore logging %q", err, logged, step, refusal)
		}
	})
}

// missingExtensions, which the restore reads before it creates or loads anything, names the
// extension the target's server does not offer and none of those it offers.
func TestTheRestoreNamesAnExtensionTheTargetsServerDoesNotOffer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, restoreTestTarget(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	missing, err := missingExtensions(ctx, conn, []string{"btree_gin", "no_such_extension", "vector"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(missing, []string{"no_such_extension"}) {
		t.Errorf("the server offers no extension %v; want only no_such_extension", missing)
	}
}

func TestTheRestoreRefusesAManifestThatLacksAField(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, m map[string]any) {
		delete(m["release"].(map[string]any), "last_migration")
	}, "lacks release.last_migration")
}

func TestTheRestoreRefusesADumpThatLacksAMaskOfTheDecision(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, m map[string]any) {
		m["masked_columns"] = []string{"agent_read_tokens.token_hash", "agent_tokens.token_hash", "github_connections.access_token", "github_connections.refresh_token"}
	}, "masked columns", "people.refresh_token")
}

var restoreTestTableMasks = map[string][]string{
	"passkey_links":      {"passkey_links.token_sha256"},
	"push_subscriptions": {"push_deliveries.endpoint", "push_subscriptions.auth", "push_subscriptions.endpoint", "push_subscriptions.p256dh"},
}

// TestTheRestoreWantsATablesMaskedColumnsWhereTheDumpHoldsItsRows: a dump that holds a masked
// table's rows is refused unless it names each of the table's masked columns, and a dump that
// masks more than the decision, as one of a later release does, is taken.
func TestTheRestoreWantsATablesMaskedColumnsWhereTheDumpHoldsItsRows(t *testing.T) {
	t.Parallel()
	for table, columns := range restoreTestTableMasks {
		held := []dumpLoadStep{{Part: "masked-rows/" + table + ".copy", Table: table}}
		named := append(slices.Clone(restoreMaskedColumns), columns...)
		if err := (&dumpManifest{MaskedColumns: named, Load: held}).checkMaskedColumns(); err != nil {
			t.Errorf("a dump holding %s's rows and naming its masked columns was refused: %v", table, err)
		}
		last := columns[len(columns)-1]
		if err := (&dumpManifest{MaskedColumns: named[:len(named)-1], Load: held}).checkMaskedColumns(); err == nil || !strings.Contains(err.Error(), last) {
			t.Errorf("a dump holding %s's rows without masked column %s answered %v; want a refusal naming it", table, last, err)
		}
		if err := (&dumpManifest{MaskedColumns: append(named, "request_keys.recovery")}).checkMaskedColumns(); err != nil {
			t.Errorf("a dump that masks more than the decision was refused: %v", err)
		}
	}
}

// TestTheRestoreRefusesAChangedPartBeforeItLoadsAnything changes a part in a way that still loads,
// so only the part's check stops the restore.
func TestTheRestoreRefusesAChangedPartBeforeItLoadsAnything(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(dir string, _ map[string]any) {
		f, err := os.OpenFile(filepath.Join(dir, "masked-post-data.sql"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("-- changed after the writer wrote the manifest\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}, "part masked-post-data.sql")
}

// TestTheRestoreRefusesASnapshot25HoursBeforeItsStart: the copy's build starts with the restore, so
// a restore that starts 25 hours after the dump's snapshot loads nothing, and names both times.
func TestTheRestoreRefusesASnapshot25HoursBeforeItsStart(t *testing.T) {
	t.Parallel()
	snapshot := time.Now().Add(-25 * time.Hour).UTC().Truncate(time.Second)
	start := snapshot.Add(25 * time.Hour)
	restoreRefusal(t, snapshot, start, func(string, map[string]any) {},
		"25h0m0s", snapshot.Format(time.RFC3339Nano), start.Format(time.RFC3339))
}

// TestAnOldDumpIsTakenByItsNamedSnapshotAloneThroughToTheReport restores and copies a dump whose
// snapshot is 61.5 hours before the restore's start. The restore refuses it with no exception and
// with one that names another snapshot, and takes it with one that names its own. Its record then
// carries the exception into each later copy, which names nothing, and a copy that names another
// snapshot is refused; without that record the copy needs the exception itself. copy.json holds the
// true age, the snapshot and the reason, and the judge reads that age as an accepted exception,
// where the same copy with no exception fails. The copy shifts the times in projects, and the projects
// that the restore kept stand with the source's times.
func TestAnOldDumpIsTakenByItsNamedSnapshotAloneThroughToTheReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const age = 61*time.Hour + 30*time.Minute
	const reason = "the small copy proves the steps | not the numbers"
	start := time.Now().UTC().Truncate(time.Second)
	snapshot := start.Add(-age)
	dump := writeRestoreTestDump(t, snapshot)
	admin, _ := restoreTestServer(t)
	target := testdb.DatabaseOn(t, admin, "", "dispatch_test_restore")
	named := &acceptedDump{SnapshotTime: snapshot, Reason: reason}
	other := &acceptedDump{SnapshotTime: snapshot.Add(time.Second), Reason: reason}
	restore := func(accept *acceptedDump) (copySource, error) {
		return restoreDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2, Accept: accept}, newLogger("restore"))
	}
	for name, accept := range map[string]*acceptedDump{"no exception": nil, "an exception for another snapshot": other} {
		if _, err := restore(accept); err == nil || !strings.Contains(err.Error(), "-accept-dump") || !strings.Contains(err.Error(), snapshot.Format(time.RFC3339)) {
			t.Fatalf("the restore of a dump 61.5 hours old with %s answered %v, want a refusal naming -accept-dump and the dump's snapshot", name, err)
		}
	}
	if n := restoreTestPublicTables(t, target); n != 0 {
		t.Fatalf("the refused restores left %d tables, want none", n)
	}
	holds := func(what string, got *acceptedDump) {
		t.Helper()
		if got == nil || got.AgeHours != 61.5 || !got.SnapshotTime.Equal(snapshot) || got.Reason != reason {
			t.Errorf("%s records the exception %+v, want 61.5 hours, the snapshot at %s and the reason", what, got, snapshot)
		}
	}
	if _, err := restore(named); err != nil {
		t.Fatalf("the restore with the dump's own snapshot named: %v", err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	rec, _, err := readRestoreSource(ctx, restored.Pool)
	if err != nil {
		t.Fatal(err)
	}
	holds("the restore", rec.AcceptedDump)

	copies := newStoreTestCopyTarget(t, restored)
	source := func(accept *acceptedDump) (copySource, error) {
		return readCopySource(ctx, restored, copies, time.Time{}, time.Time{}, accept)
	}
	refuses := func(what string, accept *acceptedDump) {
		t.Helper()
		if _, err := source(accept); err == nil || !strings.Contains(err.Error(), "-accept-dump") {
			t.Fatalf("a copy %s answered %v, want a refusal naming -accept-dump", what, err)
		}
	}
	refuses("whose exception names another snapshot", other)
	if _, err := restored.Pool.Exec(ctx, `update loadtest_restore.source set record = record - 'accepted_dump'`); err != nil {
		t.Fatal(err)
	}
	refuses("of an old dump whose restore records no exception", nil)
	again, err := source(named)
	if err != nil {
		t.Fatalf("the copy with the dump's own snapshot named: %v", err)
	}
	holds("the copy's source", again.AcceptedDump)
	raw, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Pool.Exec(ctx, `update loadtest_restore.source set record = $1`, raw); err != nil {
		t.Fatal(err)
	}

	out := t.TempDir()
	if _, err := copyDatabase(ctx, copies, copyOptions{CopyID: "aged", Multiple: 1, PrivateProjects: []string{}, PublicProjects: publicProjectsFile(t, time.Now(), "RST"), SkipMigrate: true, OutDir: out}); err != nil {
		t.Fatalf("a copy with no exception of its own, of a dump whose restore records one: %v", err)
	}
	requireRestoreProjectsWrittenOnce(t, restored.Pool, restoreTestProjectsOf(t, dump.source.Pool, snapshot), snapshot)

	facts, err := readStepCopyFacts(out)
	if err != nil {
		t.Fatal(err)
	}
	holds("copy.json", facts.AcceptedDump)
	line := func() measure {
		lines := loadMeasures(judgeInput{Copy: facts, Load: &loadFacts{RunStart: start}, Floors: floorsTenfold})
		return lines[slices.IndexFunc(lines, func(m measure) bool { return m.ID == measureCopySnapshotToBuild })]
	}
	if m := line(); m.State != measureAcceptedException || m.Value == nil || *m.Value != 61.5 || !strings.Contains(m.Reason, reason) {
		t.Errorf("the judge reads the copy's dump as %+v, want an accepted exception of 61.5 h with its reason", m)
	}
	facts.AcceptedDump = nil
	if m := line(); m.State != measureFail || m.Value == nil || *m.Value != 61.5 {
		t.Errorf("with no exception the judge reads the copy's dump as %+v, want a fail at 61.5 h", m)
	}
}
