package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func indexedColumnReplaySet(marker string) fstest.MapFS {
	return craftedSet(map[string]string{"0001_indexed_column.up.sql": `create table ib_column_replay (c integer primary key, v text);
insert into ib_column_replay values (1, 'migrated');
create index ib_column_replay_idx on ib_column_replay (v);
alter table ib_column_replay rename column v to label;
comment on table ib_column_replay is '` + marker + `';
`})
}

func templateServerIdentity(t *testing.T, admin url.URL) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var identity string
	if err := conn.QueryRow(t.Context(), "select system_identifier::text from pg_control_system()").Scan(&identity); err != nil {
		t.Fatal(err)
	}
	return identity
}

func execReplayTemplate(t *testing.T, template seededTemplate, sql string) {
	t.Helper()
	adminExec(t, template.admin, "alter database "+template.name+" with allow_connections true")
	defer adminExec(t, template.admin, "alter database "+template.name+" with allow_connections false")
	conn, err := pgx.Connect(t.Context(), databaseOn(template.admin, template.name))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func requireReplayIndexAttribute(t *testing.T, q pgmigrate.Querier) {
	t.Helper()
	var name string
	if err := q.QueryRow(t.Context(), `select attname::text from pg_attribute
		where attrelid = 'ib_column_replay_idx'::regclass and attnum = 1`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "v" {
		t.Errorf("the migrated index attribute is %q, want its original name v", name)
	}
}

func TestAddedMigrationsFixtureTransfersIndexedColumnRenames(t *testing.T) {
	t.Parallel()
	for _, supplied := range []bool{false, true} {
		t.Run(fmt.Sprintf("supplied dump=%t", supplied), func(t *testing.T) {
			set := indexedColumnReplaySet(randomDatabaseSuffix(t))
			if route := templateSetRoute(t, set); route.isolated {
				t.Fatal("the indexed-column base did not admit dump restoration")
			}
			source := newFixtureBaseOn(t, adminDatabaseURL(t), set, nil, false)
			reference := openCountingCopy(t, source.admin, source.name)
			want := fixtureTransferState(t, reference.Pool)
			requireReplayIndexAttribute(t, reference.Pool)
			dump := ""
			if supplied {
				dump = dumpSeededFixture(t, source)
				if readSeededTemplateMade(t, dump).Isolated {
					t.Fatal("the ordinary indexed-column source unexpectedly requires sidecar isolation")
				}
			}
			first := seededTemplateOf(t, "an indexed-column rename", set, dump, nil)
			if first.isolated || first.restored != supplied || templateServerIdentity(t, first.admin) != templateServerIdentity(t, source.admin) {
				t.Fatalf("the indexed-column base selected private=%t, restored=%t; want false, %t on the ordinary cluster", first.isolated, first.restored, supplied)
			}
			copy := openCountingCopy(t, first.admin, first.name)
			requireFixtureTransferState(t, want, copy.Pool)
			requireReplayIndexAttribute(t, copy.Pool)
			if _, err := copy.Pool.Exec(t.Context(), "insert into ib_column_replay values (3, 'first copy only')"); err != nil {
				t.Fatal(err)
			}
			execReplayTemplate(t, first, "insert into ib_column_replay values (2, 'cached template')")
			second := seededTemplateOf(t, "the later indexed-column consumer", set, dump, nil)
			if second.isolated || second.name != first.name || templateServerIdentity(t, second.admin) != templateServerIdentity(t, first.admin) {
				t.Fatal("the later consumer did not reuse the same ordinary seeded template")
			}
			later := openCountingCopy(t, second.admin, second.name)
			if _, err := reference.Pool.Exec(t.Context(), "insert into ib_column_replay values (2, 'cached template')"); err != nil {
				t.Fatal(err)
			}
			requireFixtureTransferState(t, fixtureTransferState(t, reference.Pool), later.Pool)
			requireReplayIndexAttribute(t, later.Pool)
			var rows []int32
			if err := later.Pool.QueryRow(t.Context(), "select array_agg(c order by c) from ib_column_replay").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rows, []int32{1, 2}) {
				t.Errorf("the later clone has %v, want the template's [1 2], not the first copy's rows", rows)
			}
		})
	}
}

func TestAddedMigrationsFixtureRestoresBeforeAddedColumnRename(t *testing.T) {
	t.Parallel()
	set := craftedSet(map[string]string{"0001_before_rename.up.sql": `create table ib_column_replay (c integer primary key, v text);
insert into ib_column_replay values (1, 'migrated');
create index ib_column_replay_idx on ib_column_replay (v);
comment on table ib_column_replay is '` + randomDatabaseSuffix(t) + `';
`})
	source := newFixtureBaseOn(t, adminDatabaseURL(t), set, nil, false)
	reference := openCountingCopy(t, source.admin, source.name)
	if _, err := reference.Pool.Exec(t.Context(), "insert into ib_column_replay values (2, 'dump only')"); err != nil {
		t.Fatal(err)
	}
	base := fixtureBase{admin: source.admin, name: reference.Pool.Config().ConnConfig.Database, files: set}
	want := fixtureTransferState(t, reference.Pool)
	reference.Pool.Close()
	dump := dumpSeededFixture(t, base)
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(set), map[string]string{
		"0002_rename.up.sql": "alter table ib_column_replay rename column v to label;\n",
	}), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if route := templateSetRoute(t, set); route.isolated {
		t.Fatal("the base without a rename did not admit dump restoration")
	}
	template := seededTemplateOf(t, "a dump with a counting-copy-only rename", set, dump, head)
	if template.isolated || !template.restored {
		t.Fatal("the counting-copy rename did not keep the base's ordinary dump restoration")
	}
	store := openCountingCopy(t, template.admin, template.name)
	requireFixtureTransferState(t, want, store.Pool)
	if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
		t.Fatalf("the counting-copy rename was refused: %v", run.refusals)
	}
	requireReplayIndexAttribute(t, store.Pool)
	var rows []string
	if err := store.Pool.QueryRow(t.Context(), "select array_agg(label order by c) from ib_column_replay").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rows, []string{"migrated", "dump only"}) {
		t.Errorf("the added rename has rows %v, want the genuine dump's rows", rows)
	}
}

func requireColumnReplayIsolation(t *testing.T, effect string, added, sidecar bool) {
	t.Helper()
	set := indexedColumnReplaySet(randomDatabaseSuffix(t))
	if !added && effect != "" {
		set["migrations/0002_effect.up.sql"] = &fstest.MapFile{Data: []byte(effect)}
	}
	admin := adminDatabaseURL(t)
	if sidecar {
		admin = isolatedTemplateAdmin(t)
	}
	source := newFixtureBaseOn(t, admin, set, nil, false)
	reference := openCountingCopy(t, source.admin, source.name)
	want := fixtureTransferState(t, reference.Pool)
	if sidecar {
		if _, err := reference.Pool.Exec(t.Context(), "create role ib_sidecar_reader; grant select on ib_column_replay to ib_sidecar_reader"); err != nil {
			t.Fatal(err)
		}
		source.name = reference.Pool.Config().ConnConfig.Database
		reference.Pool.Close()
	}
	dump := dumpSeededFixture(t, source)
	if readSeededTemplateMade(t, dump).Isolated != sidecar {
		t.Fatalf("the source sidecar isolation is not %t", sidecar)
	}
	executableSet := set
	if added {
		executableSet = craftedSet(fsFiles(set), map[string]string{"0002_effect.up.sql": effect})
	}
	executable, err := pgmigrate.LoadBuilt(executableSet, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var previous seededTemplate
	inputs := []string{"", dump}
	if sidecar {
		inputs = []string{dump, dump}
	}
	for i, input := range inputs {
		template := seededTemplateOf(t, "a private override of column replay", set, input, executable)
		if !template.isolated || templateServerIdentity(t, template.admin) == templateServerIdentity(t, source.admin) {
			t.Fatal("the override did not select a private consumer-owned cluster")
		}
		if i > 0 && templateServerIdentity(t, template.admin) == templateServerIdentity(t, previous.admin) {
			t.Fatal("independent isolated consumers reused a private cluster")
		}
		previous = template
		store := openCountingCopy(t, template.admin, template.name)
		requireFixtureTransferState(t, want, store.Pool)
		requireReplayIndexAttribute(t, store.Pool)
	}
}

func TestAddedMigrationsFixtureRoleIsolationOverridesColumnReplay(t *testing.T) {
	t.Parallel()
	for _, added := range []bool{false, true} {
		t.Run(fmt.Sprintf("added=%t", added), func(t *testing.T) {
			requireColumnReplayIsolation(t, "reset role;\n", added, false)
		})
	}
}

func TestAddedMigrationsFixtureUnknownIsolationOverridesColumnReplay(t *testing.T) {
	t.Parallel()
	for _, added := range []bool{false, true} {
		t.Run(fmt.Sprintf("added=%t", added), func(t *testing.T) {
			requireColumnReplayIsolation(t, "create sequence ib_unproved_sequence; alter sequence ib_unproved_sequence restart with 9;\n", added, false)
		})
	}
}

func TestAddedMigrationsFixtureSidecarIsolationOverridesColumnReplay(t *testing.T) {
	t.Parallel()
	requireColumnReplayIsolation(t, "", false, true)
}

func TestAddedMigrationsFixtureRefusesAnotherSetBeforeColumnReplay(t *testing.T) {
	t.Parallel()
	const childEnv = "DISPATCH_COLUMN_REPLAY_WRONG_SET_DUMP"
	set := indexedColumnReplaySet("wrong-set control")
	if dump := os.Getenv(childEnv); dump != "" {
		seededTemplateOf(t, "a different set's genuine dump", set, dump, nil)
		t.Fatal("a different set's dump was accepted")
	}
	source := newFixtureBaseOn(t, adminDatabaseURL(t), craftedSet(map[string]string{
		"0001_other.up.sql": "create table ib_other_set (c integer); insert into ib_other_set values (1);\n",
	}), nil, false)
	dump := dumpSeededFixture(t, source)
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAddedMigrationsFixtureRefusesAnotherSetBeforeColumnReplay$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"="+dump, "TEST_TOTAL_SHARDS=")
	output, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "is the seeded template of the set ") || !strings.Contains(string(output), ", not of ") {
		t.Fatalf("a different set's genuine dump returned %v:\n%s\nwant the set-identity refusal before replay", err, output)
	}
}

func TestAddedMigrationsEmbeddedTemplateBuildAndReuse(t *testing.T) {
	t.Parallel()
	started := time.Now()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	key := migrationSetDigest(t, migrationFiles)
	route := templateMigrationsRoute(migrations)
	var private []string
	for _, migration := range migrations {
		read := templateMigrationRoutes.get(migration.SQL, readTemplateMigrationRoute)
		if read.isolated {
			private = append(private, migration.Name)
		}
	}
	isolated := route.isolated
	dump := runfilesPath(t, embeddedSeededTemplate)
	if dump != "" {
		written := readSeededTemplateMade(t, dump)
		if written.Set != key {
			t.Fatalf("the embedded dump names %s, want %s", written.Set, key)
		}
		isolated = isolated || written.Isolated
	}
	if route.isolated {
		t.Fatal("the complete embedded set is not dump-eligible")
	}
	label := "ordinary dump restore"
	switch {
	case isolated:
		label = "private consumer replay"
	case dump == "":
		label = "ordinary database-local replay"
	}
	seededTemplates.Lock()
	_, cached := seededTemplates.sets[key]
	seededTemplates.Unlock()
	if cached {
		t.Fatal("the embedded construction measurement requires its own public target/process; the set is already cached")
	}
	t.Logf("embedded fixture: %d migrations (%s); route=%s; private migrations=%v; complete route read took %v",
		len(migrations), key, label, private, time.Since(started))
	if deadline, ok := t.Deadline(); ok {
		t.Logf("embedded fixture: test process deadline=%s; remaining=%v; the public target retains its existing case and aggregate limits", deadline.Format(time.RFC3339Nano), time.Until(deadline))
	}
	builtAt := time.Now()
	first := seededEmbeddedTemplate(t, nil)
	built := time.Since(builtAt)
	if first.isolated != isolated {
		t.Fatalf("the first embedded consumer selected private=%t, want %t (%s)", first.isolated, isolated, label)
	}
	wantRestore := dump != "" && !isolated
	if first.restored != wantRestore {
		t.Fatalf("the embedded consumer restored=%t, want %t for %s", first.restored, wantRestore, label)
	}
	if dump != "" && !first.restored {
		t.Fatal("the embedded consumer did not consume its supplied genuine dump")
	}
	if !isolated {
		admin := adminDatabaseURL(t)
		if templateServerIdentity(t, first.admin) != templateServerIdentity(t, admin) {
			t.Fatal("the ordinary embedded template did not use the ordinary cluster")
		}
		execReplayTemplate(t, first, "create table ib_embedded_reuse_probe (c integer); insert into ib_embedded_reuse_probe values (1)")
	}
	copiedAt := time.Now()
	copy := openCountingCopy(t, first.admin, first.name)
	copied := time.Since(copiedAt)
	versions := recordedVersions(t, copy)
	if len(versions) != len(migrations) {
		t.Fatalf("the first embedded copy records %d migrations, want the complete set's %d", len(versions), len(migrations))
	}
	var projects int
	if err := copy.Pool.QueryRow(t.Context(), "select count(*) from projects").Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if projects == 0 {
		t.Fatal("the first embedded copy has no seeded project data")
	}
	if !isolated {
		if _, err := copy.Pool.Exec(t.Context(), "insert into ib_embedded_reuse_probe values (2)"); err != nil {
			t.Fatal(err)
		}
	}
	reusedAt := time.Now()
	second := seededEmbeddedTemplate(t, nil)
	reused := time.Since(reusedAt)
	if second.isolated != isolated {
		t.Fatal("the later embedded consumer changed its route")
	}
	if second.restored != first.restored {
		t.Fatal("the later embedded consumer changed its construction route")
	}
	if !isolated && (second.name != first.name || templateServerIdentity(t, second.admin) != templateServerIdentity(t, first.admin)) {
		t.Fatal("the later embedded consumer did not reuse its first ordinary template")
	}
	if isolated && templateServerIdentity(t, second.admin) == templateServerIdentity(t, first.admin) {
		t.Fatal("private embedded consumers reused a cluster")
	}
	laterAt := time.Now()
	later := openCountingCopy(t, second.admin, second.name)
	laterCopied := time.Since(laterAt)
	if got := recordedVersions(t, later); !slices.Equal(got, versions) {
		t.Errorf("the later embedded copy records %v, want %v", got, versions)
	}
	var laterProjects int
	if err := later.Pool.QueryRow(t.Context(), "select count(*) from projects").Scan(&laterProjects); err != nil {
		t.Fatal(err)
	}
	if laterProjects != projects {
		t.Errorf("the later embedded copy has %d seeded projects, want %d", laterProjects, projects)
	}
	if !isolated {
		var rows []int32
		if err := later.Pool.QueryRow(t.Context(), "select array_agg(c order by c) from ib_embedded_reuse_probe").Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rows, []int32{1}) {
			t.Errorf("the later embedded clone copied %v, want the cached template's [1], not the earlier clone's [1 2]", rows)
		}
	}
	t.Logf("embedded fixture: route=%s; first construction=%v; first clone=%v; later template=%v; later clone=%v; %d recorded migrations; %d seeded projects; behavior root work=%v",
		label, built, copied, reused, laterCopied, len(versions), projects, time.Since(started))
}
