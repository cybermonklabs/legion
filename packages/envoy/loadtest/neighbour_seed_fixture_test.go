package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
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

func dropNeighbourTestDatabases(t *testing.T, admin string, profile neighbourProfile) {
	t.Helper()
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
}

func seedNeighbourTestDatabases(t *testing.T, profile neighbourProfile, name func(string) string) (neighbourSeedRecord, string, neighbourSeedOptions) {
	t.Helper()
	admin := shapeTestAdmin(t)
	repo, first, _ := neighbourTestRepository(t)
	schema, err := neighbourTestSchemaFile(t, profile, name, "-repo", repo, "-schema-at", first)
	if err != nil {
		t.Fatalf("neighbour-schema: %v", err)
	}
	dropNeighbourTestDatabases(t, admin, profile)
	opt := neighbourSeedOptions{dsn: admin, profile: profile, schema: schema, batchRows: 2000,
		guard: func(context.Context, *pgx.Conn) error { return nil }, logger: log.New(io.Discard, "", 0)}
	record, err := seedNeighbours(context.Background(), opt)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return record, admin, opt
}
