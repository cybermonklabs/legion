package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// neighbourTestMigrations are the fixture repository's migration sets at its first commit: a
// broker table and a concurrent index build; the daemon's version table, its claims with a check
// of listed values, a check over two columns, an array, a JSON object and an index, deliveries
// whose key refers to claims and whose kind is an enum, a table nothing reads, a table of a type
// the fill makes no value of, and a table whose checks hold a column empty in every row; and one
// Dispatch table. The daemon's directory also holds a Go
// file, as its embedding package's does, and Dispatch's a census script, as its set at an older commit does.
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

// neighbourTestRepository makes a git repository of the migration sets, committed twice: the
// second commit adds a column to claims. It answers the repository and both commits.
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

// neighbourTestNames are production database names of this test's own, so tests beside each other
// on one server make databases of their own: each the name of a database the fixture stands for
// and a suffix.
func neighbourTestNames(t *testing.T) func(string) string {
	t.Helper()
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	suffix := "_t" + hex.EncodeToString(b[:])
	return func(name string) string { return name + suffix }
}

// neighbourTestProfile is the profile the seed and the drive tests run: legion_infra replays two
// statements of its own, one of them on a column its schema lacks, and reads claims joined to
// deliveries, an odd table and the waits whose every row a check holds empty; legion_linux_k8s
// borrows them; broker replays its one; ledger is fitted on its catalog's schema; dispatch_stg is
// idle. legion_infra's claims are measured at 2 MB, their key at 1 MB, and a table its schema
// lacks at 1 MB. legion_infra writes each minute 10 inserts of 2 rows each, six tenths into claims,
// three into the deliveries and one into the table its schema lacks; 5 updates of 3 claims each;
// and 4 deletes of 1.5 rows each, half from claims, which the deliveries refer to, half from the
// deliveries. ledger inserts 5 entries a minute, one a statement.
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
	infraWrites := &neighbourWrites{File: "infra.csv", Operations: []neighbourWriteOp{
		{Operation: "INSERT", Statements: calls.scaled(0.5), Tuples: calls, Tables: []neighbourTableShare{{Table: "claims", Share: 0.6},
			{Table: "pending_task_deliveries", Share: 0.3}, {Table: "retired", Share: 0.1}}},
		{Operation: "UPDATE", Statements: calls.scaled(0.25), Tuples: calls.scaled(0.75), Tables: []neighbourTableShare{{Table: "claims", Share: 1}}},
		{Operation: "DELETE", Statements: calls.scaled(0.2), Tuples: calls.scaled(0.3), Tables: []neighbourTableShare{{Table: "claims", Share: 0.5},
			{Table: "pending_task_deliveries", Share: 0.5}}},
	}}
	ledgerWrites := &neighbourWrites{File: "ledger.csv", Operations: []neighbourWriteOp{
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

// neighbourTestLedgerCatalog is the DDL of ledger's catalog read.
const neighbourTestLedgerCatalog = `create table entries (id bigint primary key, account text not null, amount numeric not null);
create index entries_account on entries (account);`

// neighbourTestSchemaFile reads the fixture repository's schemas for profile at commit, with
// ledger's catalog, through loadgen neighbour-schema, and answers what it wrote.
func neighbourTestSchemaFile(t *testing.T, profile neighbourProfile, name func(string) string, args ...string) (neighbourSchemaFile, error) {
	t.Helper()
	dir := t.TempDir()
	profilePath, catalog, out := filepath.Join(dir, "profile.json"), filepath.Join(dir, "ledger.sql"), filepath.Join(dir, "schema.json.gz")
	if err := writeCompactJSON(profilePath, profile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, []byte(neighbourTestLedgerCatalog), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runNeighbourSchema(append([]string{"-profile", profilePath, "-catalog", name("ledger") + "=" + catalog, "-out", out}, args...)); err != nil {
		return neighbourSchemaFile{}, err
	}
	return readNeighbourSchemaFile(out)
}

// TestTheNeighbourSchemaIsEachServicesMigrationsAtItsRelease: each database takes its service's
// migrations as the commit named for its set holds them, in version order, with a set's
// non-transactional marker kept and every comment blanked; a release named for one set reads that
// set at its own commit, and one named for a database reads that database's set at its own commit
// beside the set's; a database of the catalog takes its catalog file, and one without a file
// is named and gets no schema.
func TestTheNeighbourSchemaIsEachServicesMigrationsAtItsRelease(t *testing.T) {
	repo, first, second := neighbourTestRepository(t)
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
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
		f.Databases[name("dispatch_stg")] != neighbourSchemaDispatch {
		t.Errorf("the databases take %v, want the daemon's, the ledger catalog and Dispatch's", f.Databases)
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
	if _, ok := f.Databases[name("auditlog")]; ok || !strings.Contains(f.Gaps[name("auditlog")], "no -catalog") {
		t.Errorf("a database of the catalog with no file took %q with gaps %v, want none and the gap named", f.Databases[name("auditlog")], f.Gaps)
	}
	if _, err := neighbourTestSchemaFile(t, profile, name, "-repo", repo); err == nil || !strings.Contains(err.Error(), "-schema-at") {
		t.Errorf("no commit answered %v, want -schema-at asked for", err)
	}
}

// seedNeighbourTestDatabases seeds profile's databases on the test server from the fixture
// repository at its first commit, each dropped when the test ends, and answers the record, the
// admin URL and the seed's options.
func seedNeighbourTestDatabases(t *testing.T, profile neighbourProfile, name func(string) string) (neighbourSeedRecord, string, neighbourSeedOptions) {
	t.Helper()
	admin, _ := restoreTestServer(t)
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

// TestTheNeighbourSeedMakesEachDatabaseOfItsSchemaAtItsMeasuredSize: each database takes its
// schema's migrations, each recorded in its runner's version table (the daemon's widened past an
// integer); a measured table is filled to its size and no more than one batch past it, with every
// key, check and enum kept and each delivery naming a claim that exists; a table a statement reads
// that the sizes do not hold takes the least rows, one nothing reads none, and one whose column the
// fill makes no value of is named empty; an index under its measured size is rebuilt at a lower
// fillfactor; a relation the schema lacks is named and takes no load; and a database of a catalog
// takes its catalog's schema.
func TestTheNeighbourSeedMakesEachDatabaseOfItsSchemaAtItsMeasuredSize(t *testing.T) {
	name := neighbourTestNames(t)
	record, admin, opt := seedNeighbourTestDatabases(t, neighbourTestProfile(name), name)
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
	opt.only = []string{name("broker")}
	if _, err := seedNeighbours(ctx, opt); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second seed without -replace answered %v, want the existing database refused", err)
	}
}

// TestTheNeighbourSeedGuardRefusesProductionsDatabases: the seed's guard refuses a server that holds
// any production database the profile names, before anything is written, and one whose address is
// not the DSN host.
func TestTheNeighbourSeedGuardRefusesProductionsDatabases(t *testing.T) {
	admin, _ := restoreTestServer(t)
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
