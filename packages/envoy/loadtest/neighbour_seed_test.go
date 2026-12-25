package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var neighbourTestMigrations = map[string]string{
	"packages/envoy/internal/cipher/store/migrations/0001_init.up.sql": `-- the broker's requests
create table requests (id bigint primary key, enrollment_id text not null,
  state text not null check (state in ('open', 'granted')), lifetime_seconds integer, created_at timestamptz not null default now());`,
	"packages/envoy/internal/cipher/store/migrations/0002_enrollment_index.up.sql": "-- pgmigrate:non-transactional\ncreate index concurrently if not exists requests_enrollment on requests (enrollment_id);\n",
	"packages/daemon/internal/store/migrations/0001_init.up.sql":                   `create table schema_version (version integer primary key, applied_at timestamptz not null default now());`,
	"packages/daemon/internal/store/migrations/0002_claims.up.sql": `create table claims (token text primary key, project text not null, issue text not null,
  tree text, session text, role text not null, state text not null check (state = any (array['running', 'done'])),
  generation bigint not null default 0, activity_kinds text[] not null default '{}', updated_at timestamptz not null default now(),
  meta jsonb, check ((tree is null) = (session is null)));
create index claims_project_issue on claims (project, issue);
create table unread (id uuid primary key, x integer);
create table odd (id integer primary key, p point not null);
create table waits (id bigint primary key, phase text not null check (phase = 'held'), awaiting text check (awaiting <> ''),
  check ((phase = 'held') = (awaiting is null)));`,
	"packages/daemon/internal/store/migrations/20261201000000_deliveries.up.sql": `create type delivery_kind as enum ('a', 'b');
create table pending_task_deliveries (id bigserial primary key, claim_token text not null references claims (token),
  delivered_at timestamptz, confirmed_at timestamptz, kind delivery_kind not null default 'a');`,
	"packages/daemon/internal/store/migrations/embed.go":                     "package migrations\n",
	"packages/envoy/internal/dispatch/store/migrations/0001_init.up.sql":     `create table issues (key text primary key, title text not null);`,
	"packages/envoy/internal/dispatch/store/migrations/0001_init.down.sql":   `drop table issues;`,
	"packages/envoy/internal/dispatch/store/migrations/0001_init.census.sql": `select count(*) from issues;`,
}

func neighbourTestRepository(t *testing.T) (string, string, string) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			fixtureenv.Unset(t, name)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	repo := filepath.Join(t.TempDir(), "repo")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	write := func(files map[string]string) {
		for name, text := range files {
			path := filepath.Join(repo, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "-A")
		git("-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "migrations")
	}
	write(neighbourTestMigrations)
	first := git("rev-parse", "HEAD")
	write(map[string]string{"packages/daemon/internal/store/migrations/20261202000000_claims_repository.up.sql": "alter table claims add column working_repository text;"})
	return repo, first, git("rev-parse", "HEAD")
}

func neighbourTestNames(t *testing.T) func(string) string {
	t.Helper()
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	suffix := "_t" + hex.EncodeToString(b[:])
	return func(name string) string { return name + suffix }
}

func neighbourTestProfile(name func(string) string) neighbourProfile {
	var calls, fittedCalls neighbourMinutes
	for m := range calls {
		calls[m], fittedCalls[m] = 20, 10
	}
	infra := []neighbourStatement{
		{Hash: "s1", Origin: neighbourSourceOwn, Calls: calls, Share: 0.6,
			Text: "select c.role, c.state, greatest(d.delivered_at, d.confirmed_at) from claims c left join pending_task_deliveries d on d.claim_token = c.token where c.project = $1 and c.issue = $2 order by c.token"},
		{Hash: "s2", Origin: neighbourSourceOwn, Calls: calls.scaled(0.5), Share: 0.3, Text: "select token, working_repository from claims where project = $1"},
		{Hash: "s3", Origin: neighbourSourceOwn, Calls: calls.scaled(0.1), Share: 0.1, Text: "select id from odd where id = $1 union all select id from waits where id = $1"},
	}
	borrowed := slices.Clone(infra)
	for i := range borrowed {
		borrowed[i].Origin = neighbourSourceBorrowed + ":" + name("legion_infra")
	}
	infraWrites := &neighbourWrites{Operations: []neighbourWriteOp{
		{Operation: "INSERT", Statements: calls.scaled(0.5), Tuples: calls, Tables: []neighbourTableShare{{Table: "claims", Share: 0.6},
			{Table: "pending_task_deliveries", Share: 0.3}, {Table: "retired", Share: 0.1}}},
		{Operation: "UPDATE", Statements: calls.scaled(0.25), Tuples: calls.scaled(0.75), Tables: []neighbourTableShare{{Table: "claims", Share: 1}}},
		{Operation: "DELETE", Statements: calls.scaled(0.2), Tuples: calls.scaled(0.3), Tables: []neighbourTableShare{{Table: "claims", Share: 0.5},
			{Table: "pending_task_deliveries", Share: 0.5}}},
	}}
	ledgerWrites := &neighbourWrites{Operations: []neighbourWriteOp{
		{Operation: "INSERT", Statements: calls.scaled(0.25), Tuples: calls.scaled(0.25), Tables: []neighbourTableShare{{Table: "entries", Share: 1}}},
	}}
	return neighbourProfile{Multiple: 10, Databases: []neighbourDatabase{
		{Name: name("legion_infra"), Group: neighbourGroupDaemons, Schema: neighbourSchemaDaemon, Source: neighbourSourceOwn, Load: true,
			Statements: infra, Writes: infraWrites, Distribution: neighbourDefaultDistribution, SizeSource: neighbourSizeMeasured,
			Relations: []neighbourRelation{{Name: "claims", Kind: "table", Bytes: 2 << 20}, {Name: "claims_pkey", Kind: "index", Bytes: 1 << 20},
				{Name: "retired", Kind: "table", Bytes: 1 << 20}}},
		{Name: name("legion_linux_k8s"), Group: neighbourGroupDaemons, Schema: neighbourSchemaDaemon, Source: neighbourSourceBorrowed + ":" + name("legion_infra"),
			Load: true, Statements: borrowed, Distribution: neighbourDefaultDistribution, SizeSource: neighbourSizeSeed,
			Relations: []neighbourRelation{{Name: "claims", Kind: "table", Bytes: 256 << 10}}},
		{Name: name("broker"), Group: neighbourGroupBroker, Schema: neighbourSchemaBroker, Source: neighbourSourceOwn, Load: true, Distribution: neighbourDefaultDistribution,
			Statements: []neighbourStatement{{Hash: "b1", Origin: neighbourSourceOwn, Calls: calls, Share: 1, Text: "select r.id from requests r where r.enrollment_id = $1 and r.state = $2"}}},
		{Name: name("ledger"), Group: neighbourGroupDaemons, Schema: neighbourSchemaCatalog, Source: neighbourSourceFitted, Load: true, Distribution: neighbourDefaultDistribution,
			Fitted: &neighbourFitted{Selects: fittedCalls, TuplesPerRead: 5}, Writes: ledgerWrites},
		{Name: name("dispatch_stg"), Group: neighbourGroupDaemons, Schema: neighbourSchemaDispatch, Source: neighbourSourceIdle, Distribution: neighbourDefaultDistribution},
	}}
}

func neighbourTestCatalogSnapshots(t *testing.T, name func(string) string) string {
	t.Helper()
	entries := catalogTestRelation("public", "entries", 8192, 0, 0, 0)
	entries.Columns = []catalogSnapshotColumn{{Name: "id", Type: "bigint", NotNull: true}, {Name: "account", Type: "text", NotNull: true}, {Name: "amount", Type: "numeric", NotNull: true}}
	ledger := catalogTestRead(name("ledger"), entries)
	ledger.Indexes = []catalogSnapshotIndex{catalogTestIndex("public", "entries_pkey", "entries", 8192, "CREATE UNIQUE INDEX entries_pkey ON public.entries USING btree (id)"),
		catalogTestIndex("public", "entries_account", "entries", 8192, "CREATE INDEX entries_account ON public.entries USING btree (account)")}
	ledger.Constraints = []catalogSnapshotConstraint{catalogTestConstraint("public", "entries_pkey", "entries", "PRIMARY KEY (id)")}
	databases := []catalogSnapshotDatabase{ledger, catalogTestUnreadable(name("vault"), "no_connect")}
	newer := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	return writeCatalogTestSnapshots(t, "", catalogTestSnapshot(newer.Add(-time.Hour), databases...), catalogTestSnapshot(newer, databases...))
}

func neighbourTestSchemaFile(t *testing.T, profile neighbourProfile, name func(string) string, args ...string) (neighbourSchemaFile, error) {
	t.Helper()
	return neighbourTestSchemaOf(t, profile, append([]string{"-catalog-snapshots", neighbourTestCatalogSnapshots(t, name)}, args...)...)
}

func neighbourTestSchemaOf(t *testing.T, profile neighbourProfile, args ...string) (neighbourSchemaFile, error) {
	t.Helper()
	dir := t.TempDir()
	profilePath, out := filepath.Join(dir, "profile.json"), filepath.Join(dir, "schema.json.gz")
	if err := writeCompactJSON(profilePath, profile); err != nil {
		t.Fatal(err)
	}
	if err := runNeighbourSchema(append([]string{"-profile", profilePath, "-out", out}, args...)); err != nil {
		return neighbourSchemaFile{}, err
	}
	return readNeighbourSchemaFile(out)
}

func TestTheNeighbourSchemaIsEachServicesMigrationsAtItsRelease(t *testing.T) {
	repo, first, second := neighbourTestRepository(t)
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases = append(profile.Databases, neighbourDatabase{Name: name("vault"), Schema: neighbourSchemaCatalog, Source: neighbourSourceIdle})
	f, err := neighbourTestSchemaFile(t, profile, name, "-repo", repo, "-schema-at", first, "-release", "daemon="+second)
	if err != nil {
		t.Fatalf("neighbour-schema: %v", err)
	}
	daemon, ok := f.set(neighbourSchemaDaemon)
	if !ok || daemon.Commit != second || len(daemon.Migrations) != 4 || daemon.Migrations[2].Version != 20261201000000 ||
		!strings.Contains(daemon.Migrations[3].SQL, "working_repository") {
		t.Errorf("the daemon set is %+v, want its four migrations at the second commit in version order", daemon)
	}
	broker, _ := f.set(neighbourSchemaBroker)
	if broker.Commit != first || len(broker.Migrations) != 2 || !broker.Migrations[1].NonTransactional || strings.Contains(broker.Migrations[0].SQL, "the broker's requests") {
		t.Errorf("the broker set is %+v, want two migrations at the first commit, the second non-transactional, the comment blanked", broker)
	}
	if f.Databases[name("legion_infra")] != neighbourSchemaDaemon || f.Databases[name("ledger")] != neighbourSchemaCatalog+":"+name("ledger") ||
		f.Databases[name("dispatch_stg")] != neighbourSchemaDispatch || f.Databases[name("vault")] != neighbourSchemaCatalog+":"+name("vault") {
		t.Errorf("the databases take %v, want the daemon's, ledger's and vault's catalogs and Dispatch's", f.Databases)
	}
	if ledger, _ := f.set(neighbourSchemaCatalog + ":" + name("ledger")); len(ledger.Migrations) != 1 || ledger.Catalog == "" {
		t.Errorf("ledger's set is %+v, want one migration built from the newer catalog snapshot it names", ledger)
	}
	if vault, ok := f.set(neighbourSchemaCatalog + ":" + name("vault")); !ok || len(vault.Migrations) != 0 {
		t.Errorf("vault, which the snapshot cannot read, takes set %+v (%t), want one of no migration", vault, ok)
	}
	f, err = neighbourTestSchemaFile(t, profile, name, "-repo", repo, "-schema-at", first, "-release", "daemon="+second,
		"-release", name("legion_linux_k8s")+"="+first)
	if err != nil {
		t.Fatalf("neighbour-schema with a database's release: %v", err)
	}
	own, ok := f.set(neighbourSchemaDaemon + "@" + first)
	if daemon, _ := f.set(neighbourSchemaDaemon); !ok || own.Commit != first || len(own.Migrations) == len(daemon.Migrations) ||
		f.Databases[name("legion_linux_k8s")] != own.Name || f.Databases[name("legion_infra")] != neighbourSchemaDaemon || daemon.Commit != second {
		t.Errorf("legion_linux_k8s's own release gave sets %+v and databases %v, want its daemon set at the first commit beside legion_infra's at the second", f.Sets, f.Databases)
	}
	if _, err := neighbourTestSchemaFile(t, profile, name, "-repo", repo, "-schema-at", first, "-release", name("ledger")+"="+second); err == nil ||
		!strings.Contains(err.Error(), "-release names") {
		t.Errorf("a release for a database of the catalog answered %v, want it refused", err)
	}
	named := profile
	named.Databases = append(slices.Clone(profile.Databases), neighbourDatabase{Name: neighbourSchemaBroker, Schema: neighbourSchemaBroker})
	f, err = neighbourTestSchemaFile(t, named, name, "-repo", repo, "-schema-at", first, "-release", neighbourSchemaBroker+"="+second)
	if broker, ok := f.set(neighbourSchemaBroker); err != nil || !ok || broker.Commit != second || f.Databases[neighbourSchemaBroker] != neighbourSchemaBroker {
		t.Errorf("a database named broker with -release broker= took %q (err %v) with sets %+v, want the broker set at the second commit under its own name", f.Databases[neighbourSchemaBroker], err, f.Sets)
	}
	profile.Databases = append(profile.Databases, neighbourDatabase{Name: name("auditlog"), Schema: neighbourSchemaCatalog})
	f, err = neighbourTestSchemaFile(t, profile, name, "-repo", repo, "-schema-at", first)
	if err != nil {
		t.Fatalf("neighbour-schema: %v", err)
	}
	if _, ok := f.Databases[name("auditlog")]; ok || !strings.Contains(f.Gaps[name("auditlog")], "does not hold it") {
		t.Errorf("a database of the catalog the snapshot does not hold took %q with gaps %v, want none and the gap named", f.Databases[name("auditlog")], f.Gaps)
	}
	f, err = neighbourTestSchemaOf(t, profile, "-repo", repo, "-schema-at", first)
	if err != nil {
		t.Fatalf("neighbour-schema with no -catalog-snapshots: %v", err)
	}
	if _, ok := f.Databases[name("ledger")]; ok || !strings.Contains(f.Gaps[name("ledger")], "no -catalog-snapshots") {
		t.Errorf("ledger with no -catalog-snapshots took %q with gaps %v, want none and the gap named", f.Databases[name("ledger")], f.Gaps)
	}
	if _, err := neighbourTestSchemaFile(t, profile, name, "-repo", repo); err == nil || !strings.Contains(err.Error(), "-schema-at") {
		t.Errorf("no commit answered %v, want -schema-at asked for", err)
	}
}

func TestUnreadableDatabasesWithRepositorySchemasAreBuiltEmptyUnlessSeedSized(t *testing.T) {
	repo, commit, _ := neighbourTestRepository(t)
	name := neighbourTestNames(t)
	profile := neighbourProfile{Multiple: 10, Databases: []neighbourDatabase{
		{Name: name("legion_idle"), Schema: neighbourSchemaDaemon, Source: neighbourSourceIdle, SizeSource: neighbourSizeEmpty},
		{Name: name("legion_private"), Schema: neighbourSchemaDaemon, Source: neighbourSourceIdle, SizeSource: neighbourSizeUnreadable, Held: "private and idle"},
		{Name: name("dispatch_stg"), Schema: neighbourSchemaDispatch, Source: neighbourSourceFitted, Load: true, SizeSource: neighbourSizeUnreadable, Held: "no_connect and not idle"},
		{Name: name("legion_seed"), Schema: neighbourSchemaDaemon, Source: neighbourSourceFitted, Load: true, SizeSource: neighbourSizeSeed, Held: "no_connect and not idle",
			Relations: []neighbourRelation{{Name: "claims", Kind: "table", Bytes: 8192}}},
	}}
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	dbs := []catalogSnapshotDatabase{
		catalogTestUnreadable(name("legion_idle"), "no_connect"), catalogTestUnreadable(name("legion_private"), "private"),
		catalogTestUnreadable(name("dispatch_stg"), "no_connect"), catalogTestUnreadable(name("legion_seed"), "no_connect"),
	}
	snapshots := writeCatalogTestSnapshots(t, "", catalogTestSnapshot(now.Add(-time.Hour), dbs...), catalogTestSnapshot(now, dbs...))
	schema, err := neighbourTestSchemaOf(t, profile, "-catalog-snapshots", snapshots, "-repo", repo, "-schema-at", commit)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range profile.Databases {
		set, ok := schema.set(schema.Databases[d.Name])
		if !ok {
			t.Fatalf("%s takes no schema set: %+v", d.Name, schema)
		}
		if d.SizeSource == neighbourSizeSeed {
			if set.Commit != commit || len(set.Migrations) == 0 {
				t.Errorf("%s, sized from seeds, takes %+v, want its repository's migrations", d.Name, set)
			}
		} else if len(set.Migrations) != 0 || set.Catalog == "" {
			t.Errorf("%s, not readable with size source %s, takes %+v, want no migration from the snapshot", d.Name, d.SizeSource, set)
		}
	}
}

func seedNeighbourTestDatabases(t *testing.T, profile neighbourProfile, name func(string) string) (neighbourSeedRecord, string, neighbourSeedOptions) {
	t.Helper()
	admin := shapeTestAdmin(t)
	repo, first, _ := neighbourTestRepository(t)
	schema, err := neighbourTestSchemaFile(t, profile, name, "-repo", repo, "-schema-at", first)
	if err != nil {
		t.Fatalf("neighbour-schema: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Errorf("connect to drop the test databases: %v", err)
			return
		}
		defer conn.Close(ctx)
		for _, d := range profile.Databases {
			if err := testdb.Drop(ctx, conn, neighbourTestDatabase(d.Name)); err != nil {
				t.Errorf("drop %s: %v", neighbourTestDatabase(d.Name), err)
			}
		}
	})
	opt := neighbourSeedOptions{dsn: admin, profile: profile, schema: schema, batchRows: 2000,
		guard: func(context.Context, *pgx.Conn) error { return nil }, logger: log.New(io.Discard, "", 0)}
	record, err := seedNeighbours(context.Background(), opt)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return record, admin, opt
}

func seededDatabase(t *testing.T, r neighbourSeedRecord, name string) neighbourSeedDatabase {
	t.Helper()
	for _, d := range r.Databases {
		if d.Name == name {
			return d
		}
	}
	t.Fatalf("the seed's record holds no %s: %+v", name, r.Databases)
	return neighbourSeedDatabase{}
}

func seededTable(t *testing.T, d neighbourSeedDatabase, table string) neighbourFillReport {
	t.Helper()
	for _, r := range d.Tables {
		if r.Table == "public."+table {
			return r
		}
	}
	t.Fatalf("%s's record holds no table %s: %+v", d.Name, table, d.Tables)
	return neighbourFillReport{}
}

func TestTheNeighbourSeedMakesEachDatabaseOfItsSchemaAtItsMeasuredSize(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases = append(profile.Databases, neighbourDatabase{Name: name("vault"), Group: neighbourGroupDaemons, Schema: neighbourSchemaCatalog,
		Source: neighbourSourceIdle, Distribution: neighbourDefaultDistribution, SizeSource: neighbourSizeEmpty})
	record, admin, opt := seedNeighbourTestDatabases(t, profile, name)
	infra := seededDatabase(t, record, name("legion_infra"))
	claims := seededTable(t, infra, "claims")
	if claims.TargetBytes == nil || claims.Bytes < *claims.TargetBytes || claims.Bytes > *claims.TargetBytes+*claims.TargetBytes/4 {
		t.Errorf("claims hold %d bytes against their measured %v, want at least it and within a quarter of it", claims.Bytes, claims.TargetBytes)
	}
	if d := seededTable(t, infra, "pending_task_deliveries"); d.Rows != neighbourLeastRows || d.LeastSize == "" {
		t.Errorf("deliveries, which a statement reads and the sizes do not hold, took %d rows (%q), want %d, named", d.Rows, d.LeastSize, neighbourLeastRows)
	}
	if u := seededTable(t, infra, "unread"); u.Rows != 0 {
		t.Errorf("a table nothing reads took %d rows, want none", u.Rows)
	}
	if o := seededTable(t, infra, "odd"); o.Rows != 0 || !strings.Contains(o.Unfilled, "point") {
		t.Errorf("a table of a point column took %d rows (%q), want none and the column named", o.Rows, o.Unfilled)
	}
	if w := seededTable(t, infra, "waits"); w.Rows < neighbourLeastRows {
		t.Errorf("a table whose checks hold a column empty in every row took %d rows (%q), want at least %d", w.Rows, w.Unfilled, neighbourLeastRows)
	}
	if !slices.Contains(infra.NoLoad, "retired") {
		t.Errorf("the record names %v taking no load, want the measured table the schema lacks", infra.NoLoad)
	}
	var pkey neighbourIndexReport
	for _, i := range infra.Indexes {
		if i.Index == "claims_pkey" {
			pkey = i
		}
	}
	if pkey.Fillfactor == 0 || pkey.Fillfactor >= 90 || pkey.Bytes <= 0 {
		t.Errorf("claims' key is %+v, want it rebuilt at a fillfactor under 90 toward its measured %d bytes", pkey, 1<<20)
	}
	ctx := context.Background()
	conn := func(db string) *pgx.Conn {
		t.Helper()
		dsn, err := neighbourDSN(admin, neighbourTestDatabase(db))
		if err != nil {
			t.Fatal(err)
		}
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(context.Background()) })
		return c
	}
	c := conn(name("legion_infra"))
	var versions []int64
	rows, err := c.Query(ctx, "select version from schema_version order by version")
	if err != nil {
		t.Fatal(err)
	}
	if versions, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil || !slices.Equal(versions, []int64{1, 2, 20261201000000}) {
		t.Errorf("schema_version holds %v (%v), want 1, 2 and 20261201000000", versions, err)
	}
	var orphans, states, pairs, distinctProjects, total int64
	if err := c.QueryRow(ctx, `select (select count(*) from pending_task_deliveries d where not exists (select 1 from claims where token = d.claim_token)),
		(select count(distinct state) from claims), (select count(*) from claims where (tree is null) <> (session is null)),
		(select count(distinct project) from claims), (select count(*) from claims)`).Scan(&orphans, &states, &pairs, &distinctProjects, &total); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 || states != 2 || pairs != 0 || distinctProjects > total/50 {
		t.Errorf("%d deliveries name no claim, claims take %d states, %d break their pair check, and %d of %d rows' projects are distinct; want 0, 2, 0 and about a hundredth",
			orphans, states, pairs, distinctProjects, total)
	}
	var brokerVersions int64
	if err := conn(name("broker")).QueryRow(ctx, "select count(*) from broker_schema_migrations where checksum is not null").Scan(&brokerVersions); err != nil || brokerVersions != 2 {
		t.Errorf("broker_schema_migrations holds %d recorded migrations (%v), want 2", brokerVersions, err)
	}
	if ledger := seededDatabase(t, record, name("ledger")); ledger.Schema != neighbourSchemaCatalog+":"+name("ledger") || ledger.Migrations != 1 {
		t.Errorf("ledger is %+v, want its catalog's one migration", ledger)
	}
	vault := seededDatabase(t, record, name("vault"))
	var vaultTables int64
	if err := conn(name("vault")).QueryRow(ctx, "select count(*) from pg_class where relkind in ('r', 'p') and relnamespace = 'public'::regnamespace").Scan(&vaultTables); err != nil {
		t.Fatalf("vault was not made: %v", err)
	}
	if !vault.Empty || vault.TestDatabase != neighbourTestDatabase(name("vault")) || vault.Migrations != 0 || len(vault.Tables) != 0 || vaultTables != 0 ||
		slices.ContainsFunc(vault.Gaps, func(g string) bool { return strings.Contains(g, "not made") }) {
		t.Errorf("vault, whose set holds no migration, is %+v with %d tables, want it made empty, recorded so, and filled with nothing", vault, vaultTables)
	}
	opt.only = []string{name("broker")}
	if _, err := seedNeighbours(ctx, opt); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second seed without -replace answered %v, want the existing database refused", err)
	}
}

func readCatalogTestDatabase(t *testing.T, dsn, name string) catalogSnapshotDatabase {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	d := catalogSnapshotDatabase{Name: name, State: catalogStateRead, Size: new(int64(0))}
	if err := conn.QueryRow(ctx, "select pg_database_size(current_database())").Scan(d.Size); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `select c.oid, n.nspname, c.relname, case c.relkind when 'p' then 'partitioned' when 'm' then 'matview' else 'table' end,
		pg_table_size(c.oid), coalesce(pg_get_partkeydef(c.oid), ''),
		coalesce((select pn.nspname || '.' || p.relname from pg_inherits i join pg_class p on p.oid = i.inhparent
			join pg_namespace pn on pn.oid = p.relnamespace where i.inhrelid = c.oid and c.relispartition), ''),
		coalesce(pg_get_expr(c.relpartbound, c.oid), ''), coalesce(s.n_tup_ins, 0), coalesce(s.n_tup_upd, 0), coalesce(s.n_tup_del, 0)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace left join pg_stat_user_tables s on s.relid = c.oid
		where c.relkind in ('r', 'p', 'm') and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'
		order by n.nspname, c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	var oids []uint32
	at := map[uint32]int{}
	var oid uint32
	var rel catalogSnapshotRelation
	var size, inserts, updates, deletes int64
	if _, err := pgx.ForEachRow(rows, []any{&oid, &rel.Schema, &rel.Name, &rel.Kind, &size, &rel.PartitionKey, &rel.PartitionOf, &rel.PartitionBound,
		&inserts, &updates, &deletes}, func() error {
		at[oid] = len(d.Relations)
		oids = append(oids, oid)
		rel.Size, rel.Inserts, rel.Updates, rel.Deletes = new(size), new(inserts), new(updates), new(deletes)
		d.Relations = append(d.Relations, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = conn.Query(ctx, `select attrelid, attname, format_type(atttypid, atttypmod), attnotnull from pg_attribute
		where attrelid = any($1) and attnum > 0 and not attisdropped order by attrelid, attnum`, oids)
	if err != nil {
		t.Fatal(err)
	}
	var col catalogSnapshotColumn
	if _, err := pgx.ForEachRow(rows, []any{&oid, &col.Name, &col.Type, &col.NotNull}, func() error {
		d.Relations[at[oid]].Columns = append(d.Relations[at[oid]].Columns, col)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = conn.Query(ctx, `select n.nspname, i.relname, t.relname, pg_relation_size(i.oid), pg_get_indexdef(i.oid)
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class t on t.oid = x.indrelid join pg_namespace n on n.oid = i.relnamespace
		where x.indrelid = any($1) order by 1, 2`, oids)
	if err != nil {
		t.Fatal(err)
	}
	var idx catalogSnapshotIndex
	if _, err := pgx.ForEachRow(rows, []any{&idx.Schema, &idx.Name, &idx.Table, &size, &idx.Definition}, func() error {
		idx.Size = new(size)
		d.Indexes = append(d.Indexes, idx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = conn.Query(ctx, `select n.nspname, t.relname, con.conname, pg_get_constraintdef(con.oid)
		from pg_constraint con join pg_class t on t.oid = con.conrelid join pg_namespace n on n.oid = t.relnamespace
		where con.conrelid = any($1) order by 1, 2, 3`, oids)
	if err != nil {
		t.Fatal(err)
	}
	var con catalogSnapshotConstraint
	if _, err := pgx.ForEachRow(rows, []any{&con.Schema, &con.Table, &con.Name, &con.Definition}, func() error {
		d.Constraints = append(d.Constraints, con)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return d
}

func catalogTestSchemaOf(d catalogSnapshotDatabase) string {
	var lines []string
	for _, t := range d.Relations {
		cols := make([]string, len(t.Columns))
		for i, c := range t.Columns {
			cols[i] = fmt.Sprintf("%s %s not null %t", c.Name, c.Type, c.NotNull)
		}
		lines = append(lines, fmt.Sprintf("table %s.%s (%s) partition by %q, of %q, bound %q", t.Schema, t.Name, strings.Join(cols, ", "), t.PartitionKey, t.PartitionOf, t.PartitionBound))
	}
	for _, i := range d.Indexes {
		lines = append(lines, fmt.Sprintf("index %s.%s on %s: %s", i.Schema, i.Name, i.Table, i.Definition))
	}
	for _, c := range d.Constraints {
		lines = append(lines, fmt.Sprintf("constraint %s.%s %s: %s", c.Schema, c.Table, c.Name, c.Definition))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func seedCatalogTestDatabase(t *testing.T, admin string, db catalogSnapshotDatabase) error {
	t.Helper()
	newer := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	snapshots := writeCatalogTestSnapshots(t, "", catalogTestSnapshot(newer.Add(-time.Hour), db), catalogTestSnapshot(newer, db))
	profile := neighbourProfile{Multiple: 10, Databases: []neighbourDatabase{{Name: db.Name, Group: neighbourGroupDaemons, Schema: neighbourSchemaCatalog,
		Source: neighbourSourceIdle, Distribution: neighbourDefaultDistribution, SizeSource: neighbourSizeMeasured}}}
	schema, err := neighbourTestSchemaOf(t, profile, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-schema: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Errorf("connect to drop the test database: %v", err)
			return
		}
		defer conn.Close(ctx)
		if err := testdb.Drop(ctx, conn, neighbourTestDatabase(db.Name)); err != nil {
			t.Errorf("drop %s: %v", neighbourTestDatabase(db.Name), err)
		}
	})
	_, err = seedNeighbours(context.Background(), neighbourSeedOptions{dsn: admin, profile: profile, schema: schema, batchRows: 2000,
		guard: func(context.Context, *pgx.Conn) error { return nil }, logger: log.New(io.Discard, "", 0)})
	return err
}

const catalogTestSourceSchema = `create schema acct;
create table accounts (id bigint not null, code varchar(20) not null, balance numeric not null default 0,
  constraint accounts_pkey primary key (id), constraint accounts_code_key unique (code), constraint accounts_balance_check check (balance >= 0));
create index accounts_balance on accounts (balance) where balance > 0;
create table acct.entries (id bigint not null, booked_on date not null, account_id bigint not null references accounts (id), amount numeric,
  primary key (id, booked_on), check (amount <> 0)) partition by range (booked_on);
create table acct.entries_2026 partition of acct.entries for values from ('2026-01-01') to ('2027-01-01');
create table acct.entries_rest partition of acct.entries default;
create index entries_account on acct.entries (account_id);
insert into accounts values (1, 'a', 10), (2, 'b', 20);
insert into acct.entries values (1, '2026-03-01', 1, 5), (2, '2025-01-01', 2, -3);
create materialized view acct.balances as select account_id, sum(amount) as total from acct.entries group by account_id;
create index balances_account on acct.balances (account_id);`

func TestTheCatalogSnapshotsDDLRebuildsTheSchemaItWasReadFrom(t *testing.T) {
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	source := testdb.DatabaseOn(t, admin, "", "loadtest_catalog")
	conn, err := pgx.Connect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, catalogTestSourceSchema); err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	name := neighbourTestNames(t)
	read := readCatalogTestDatabase(t, source, name("ledger"))
	kinds := map[int]int{}
	for _, c := range read.Constraints {
		kinds[catalogConstraintRank(c.Definition)]++
	}
	kindOf := func(d catalogSnapshotDatabase, schema, name string) string {
		i := slices.IndexFunc(d.Relations, func(r catalogSnapshotRelation) bool { return r.Schema == schema && r.Name == name })
		if i < 0 {
			return ""
		}
		return d.Relations[i].Kind
	}
	if len(read.Relations) != 5 || len(read.Indexes) < 7 || kinds[0] < 3 || kinds[1] < 2 || kinds[2] < 1 ||
		kindOf(read, "acct", "entries") != catalogKindPartitioned || kindOf(read, "acct", "balances") != catalogKindMatview {
		t.Fatalf("the source reads as %+v, %d indexes and constraints by rank %v, want its five relations (acct.entries partitioned, acct.balances a matview), seven indexes and keys, checks and a foreign key",
			read.Relations, len(read.Indexes), kinds)
	}
	if err := seedCatalogTestDatabase(t, admin, read); err != nil {
		t.Fatalf("seed from the catalog snapshot: %v", err)
	}
	built, err := neighbourDSN(admin, neighbourTestDatabase(name("ledger")))
	if err != nil {
		t.Fatal(err)
	}
	again := readCatalogTestDatabase(t, built, name("ledger"))
	if got, want := catalogTestSchemaOf(again), catalogTestSchemaOf(read); got != want {
		t.Errorf("the database built from the snapshot reads back as\n%s\nwant the source's\n%s", got, want)
	}
	if kind := kindOf(again, "acct", "balances"); kind != catalogKindTable {
		t.Errorf("the materialized view acct.balances is built as %q, want a plain table", kind)
	}
	amount := catalogTestRelation("public", "entries", 8192, 0, 0, 0)
	amount.Columns = append(amount.Columns, catalogSnapshotColumn{Name: "amount", Type: "ledger_amount", NotNull: false})
	unknown := catalogTestRead(name("unknown"), amount)
	if err := seedCatalogTestDatabase(t, admin, unknown); err == nil || !strings.Contains(err.Error(), "ledger_amount") {
		t.Errorf("a column of a type the database does not know answered %v, want the apply to fail naming the type", err)
	}
}

func TestTheNeighbourSeedGuardRefusesProductionsDatabases(t *testing.T) {
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var current, addr string
	if err := conn.QueryRow(ctx, "select current_database(), host(inet_server_addr())").Scan(&current, &addr); err != nil {
		t.Fatal(err)
	}
	host, err := netip.ParseAddr(addr)
	if err != nil {
		t.Fatal(err)
	}
	profile := neighbourProfile{Databases: []neighbourDatabase{{Name: current}}}
	if err := neighbourSeedGuard(host, profile)(ctx, conn); err == nil || !strings.Contains(err.Error(), current) {
		t.Errorf("the guard on a server holding %s answered %v, want a refusal naming it", current, err)
	}
	other := netip.MustParseAddr("198.51.100.20")
	if err := neighbourSeedGuard(other, neighbourProfile{})(ctx, conn); err == nil || !strings.Contains(err.Error(), "is not the DSN host") {
		t.Errorf("the guard on another server than the DSN's answered %v, want a refusal", err)
	}
	if err := neighbourSeedGuard(host, neighbourProfile{})(ctx, conn); err != nil {
		t.Errorf("the guard on the DSN's server holding no production database answered %v", err)
	}
}
