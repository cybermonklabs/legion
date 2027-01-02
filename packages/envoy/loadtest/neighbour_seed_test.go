package main

import (
	"context"
	"fmt"
	"io"
	"log"
	mrand "math/rand/v2"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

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

func TestTheNeighbourSeedGivesEachTableProductionsRowsAndItsSize(t *testing.T) {
	const tables = `create table issues (key text primary key, body text not null);
create table claims (token text primary key, project text not null, issue text not null references issues (key), session text);
create index claims_project on claims (project);
create table phases (issue text not null references issues (key), role text not null check (role in ('planner', 'tester')), claim text not null,
  primary key (issue, role));
create table pull_requests (issue text primary key references issues (key), number integer not null check (number > 0), failing jsonb);
create table ranks (project text primary key, body text not null);
create table stats (id bigint primary key, n integer not null);
create table status (only_row boolean primary key check (only_row), state text);
insert into status values (true, 'ready');
create table decisions (id bigint primary key, issue text not null references issues (key), event text not null check (event in ('approved', 'denied', 'expired', 'revoked')));
create unique index decisions_once on decisions (issue) where event <> 'revoked';
create table owners (issue text not null unique references issues (key), owner text not null);
create table bars (id integer primary key check (id = any (array[1, 2])), p text not null check (p = md5(id::text)));
create table paths (id integer primary key, p path not null);
create table marks (kind text primary key check (kind = 'only'), at bigint not null);
create table claimed (issue text not null, generation bigint not null, primary key (issue, generation));
create table attested (id bigint primary key, issue text not null references issues (key), generation bigint not null,
  constraint attested_claimed foreign key (issue, generation) references claimed (issue, generation), attester bigint not null,
  constraint attested_attester foreign key (issue, attester) references claimed (issue, generation));`
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	var logged strings.Builder
	seed := func(accepted []string, relations ...neighbourRelation) (neighbourSeedDatabase, error) {
		t.Helper()
		name := neighbourTestNames(t)("legion")
		profile := neighbourProfile{Multiple: 1, Databases: []neighbourDatabase{{Name: name, Schema: "keys", Distribution: neighbourDefaultDistribution,
			SizeSource: neighbourSizeMeasured, Relations: relations}}}
		dropNeighbourTestDatabases(t, admin, profile)
		record, err := seedNeighbours(ctx, neighbourSeedOptions{dsn: admin, profile: profile, batchRows: 2000,
			schema: neighbourSchemaFile{Databases: map[string]string{name: "keys"}, AcceptedShort: accepted,
				Sets: []neighbourSchemaSet{{Name: "keys", Migrations: []neighbourMigration{{Version: 1, Name: "0001_init", SQL: tables}}}}},
			guard: func(context.Context, *pgx.Conn) error { return nil }, logger: log.New(&logged, "", 0)})
		if err != nil {
			return neighbourSeedDatabase{}, err
		}
		return record.Databases[0], nil
	}
	table := func(name string, bytes, rows int64) neighbourRelation {
		return neighbourRelation{Name: name, Kind: "table", Bytes: bytes, Rows: rows, Churn: 1000}
	}
	db, err := seed(nil, table("issues", 256<<10, 300), table("claims", 8<<20, 500), table("phases", 2<<20, 590), table("pull_requests", 3<<20, 250),
		table("stats", 1<<20, 0), table("ranks", 1<<20, 1), table("status", 48<<10, 1), table("decisions", 1<<20, 900), table("owners", 1<<20, 900),
		neighbourRelation{Name: "claims_pkey", Kind: "index", Bytes: 40 << 10})
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := neighbourDSN(admin, db.TestDatabase)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for name, rows := range map[string]int64{"issues": 300, "claims": 500, "phases": 590, "pull_requests": 250, "ranks": 1, "status": 1, "decisions": 900} {
		r := seededTable(t, db, name)
		var held, bytes int64
		if err := conn.QueryRow(ctx, "select (select count(*) from "+name+"), pg_table_size($1::regclass)", name).Scan(&held, &bytes); err != nil {
			t.Fatal(err)
		}
		if held > rows || held < rows*95/100 || r.Rows != held || r.Short || r.Unfilled != "" || bytes < *r.TargetBytes || bytes > *r.TargetBytes*5/4 {
			t.Errorf("%s holds %d rows in %d bytes, recorded as %+v; want production's %d rows, none more and at most 5%% fewer, in its %d bytes", name, held, bytes, r, rows, *r.TargetBytes)
		}
	}
	if o := seededTable(t, db, "owners"); o.Short || o.Rows != seededTable(t, db, "issues").Rows || len(db.Gaps) != 1 || !strings.Contains(db.Gaps[0], "public.owners holds") {
		t.Errorf("owners, which takes one row an issue, is %+v with the gaps %q, want it at its size and the one table named for its fewer rows", o, db.Gaps)
	}
	if steps := strings.Count(logged.String(), `"ranks"`); steps == 0 || steps > 4*neighbourSpreads {
		t.Errorf("the one row of ranks and its dead space took %d steps, want at most %d", steps, 4*neighbourSpreads)
	}
	var vacuumed int64
	if _, err := conn.Exec(ctx, "vacuum ranks"); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "select pg_table_size('ranks')").Scan(&vacuumed); err != nil || vacuumed < 1<<20 {
		t.Errorf("a vacuum under load leaves ranks, one row before its dead space, %d bytes (%v), want its 1 MiB kept", vacuumed, err)
	}
	var last, pages int64
	if err := conn.QueryRow(ctx, `select max((ctid::text::point)[0])::bigint, pg_relation_size('claims') / 8192 from claims where ((ctid::text::point)[0]) < (select pg_relation_size('claims') / 8192 / 2)`).
		Scan(&last, &pages); err != nil {
		t.Fatal(err)
	}
	if last < pages/4 {
		t.Errorf("the first half of claims' %d pages holds no row past page %d, want its rows spread over it", pages, last)
	}
	var off int
	if err := conn.QueryRow(ctx, "select count(*) from pg_class where relkind = 'r' and reloptions::text like '%autovacuum%'").Scan(&off); err != nil || off != 0 {
		t.Errorf("%d seeded tables keep an autovacuum setting (%v), want none, as production's have", off, err)
	}
	if s := seededTable(t, db, "stats"); s.Rows < 1000 || s.Rewritten {
		t.Errorf("stats, whose rows production does not count, is %+v, want it filled to its size by rows", s)
	}
	for _, i := range db.Indexes {
		if i.Index == "claims_pkey" && i.Bytes > 2*i.TargetBytes {
			t.Errorf("claims' key holds %d bytes against its %d, want none of the dead rows in it", i.Bytes, i.TargetBytes)
		}
	}
	unmet, err := seed(nil, table("marks", 1536<<10, 1), table("bars", 1<<20, 2), table("issues", 64<<10, 300), table("claimed", 64<<10, 300), table("attested", 1<<20, 900))
	if err != nil {
		t.Fatal(err)
	}
	if r := seededTable(t, unmet, "bars"); r.Rows != 2 || r.Short || !slices.Equal(r.Dropped, []string{"bars_check"}) ||
		!strings.Contains(strings.Join(unmet.Gaps, "\n"), "public.bars takes its rows without bars_check") {
		t.Errorf("bars, one of whose checks no row the fill makes meets and the other the first two do, is %+v with the gaps %q; want those two without the first, and it alone named", r, unmet.Gaps)
	}
	if r := seededTable(t, unmet, "marks"); r.Rows != 1 || r.Short || !r.Rewritten {
		t.Errorf("marks, whose key takes one short row, is %+v; want it brought to its 1.5 MiB by rewriting that row", r)
	}
	if r := seededTable(t, unmet, "attested"); r.Rows != 900 || r.Short || len(r.Dropped) == 0 {
		t.Errorf("attested, whose three keys share a column no made row fits to each, is %+v; want it filled without the keys it breaks, each named", r)
	}
	short := []neighbourRelation{table("issues", 64<<10, 300), table("paths", 1<<20, 2)}
	if _, err := seed(nil, short...); err == nil || !strings.Contains(err.Error(), "public.paths holds") || strings.Contains(err.Error(), "public.issues") {
		t.Errorf("a seed that cannot fill paths ended with %v, want it to end naming paths alone", err)
	}
	if db, err := seed([]string{"public.paths"}, short...); err != nil || !seededTable(t, db, "paths").Short {
		t.Errorf("with paths accepted by name the seed ended with %v, want it made and paths recorded short", err)
	}
}

func TestTheNeighbourSeedGivesRowsProductionsWidthAndIssues(t *testing.T) {
	const tables = `create table issues (key text primary key, generation bigint not null, body text not null);
create table issue_plans (issue text not null, generation bigint not null, version integer not null, primary key (issue, generation, version));
create table holds (issue text not null, generation bigint not null, primary key (issue, generation));
create table starts (id bigint primary key, issue text not null, kind text not null, task text not null, record jsonb, expires_at timestamptz not null, wait jsonb, active boolean not null,
  moved boolean not null default false, known boolean not null default true,
  ranked boolean not null default false, rank text not null default '', revoked_at timestamptz, constraint starts_ranked check (ranked or rank = ''), constraint starts_moved check (not moved or id > 1));
create index starts_kind on starts (kind);
create index starts_wait on starts ((wait ->> 'id')) where (wait is not null);
create table logs (id bigint primary key, note text not null, spare text not null);
create table beats (id bigint primary key, task text not null);
create table tasks (issue text not null, generation bigint not null, version integer not null, task text not null, primary key (issue, generation, task),
  constraint tasks_unmet check (version <> version), foreign key (issue, generation, version) references issue_plans (issue, generation, version));
create table notes (id bigint primary key, body text, decision jsonb, record jsonb, reason text not null);
create table files (id bigint primary key, doc jsonb not null);
create table images (id bigint primary key, raw bytea not null);
create table duties (id bigint primary key, data jsonb, branch text not null, block text not null);`
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	name := neighbourTestNames(t)("legion")
	sibling := name + "_sibling"
	table := func(name string, bytes, rows int64, churn float64) neighbourRelation {
		return neighbourRelation{Name: name, Kind: "table", Bytes: bytes, Rows: rows, Churn: churn}
	}
	profile := neighbourProfile{Multiple: 1, Databases: []neighbourDatabase{{Name: name, Schema: neighbourSchemaDaemon, Distribution: neighbourDefaultDistribution,
		SizeSource: neighbourSizeMeasured, Relations: []neighbourRelation{table("issues", 256<<10, 300, 200), table("issue_plans", 128<<10, 900, 0),
			table("holds", 64<<10, 450, 0), table("starts", 4<<20, 600, 4), table("beats", 4<<20, 600, 3000), table("tasks", 256<<10, 330, 0), table("notes", 3<<20, 3000, 1), table("logs", 2<<20, 600, 1), table("files", 3<<20, 600, 1), table("images", 3<<20, 600, 1), table("duties", 2<<20, 600, 1),
			{Name: "starts_wait", Kind: "index", Bytes: 8192}},
		Statements: []neighbourStatement{{Hash: "1", Origin: neighbourSourceOwn,
			Text: "select id, issue, kind, task from starts where issue = any($1) and kind = $2"},
			{Hash: "2", Origin: neighbourSourceOwn, MeanBlocks: 300, MeanRows: 600, Text: "select id, note from logs"},
			{Hash: "3", Origin: neighbourSourceOwn, MeanBlocks: 900, MeanRows: 200,
				Text: "select i.key from issues i where i.project = $1 and exists ( select $2 from plan_tasks t where t.issue = i.key)"},
			{Hash: "4", Origin: neighbourSourceOwn, MeanBlocks: 300, MeanRows: 30, Text: "select id, branch from duties where id = any($1)"}}},
		{Name: sibling, Schema: neighbourSchemaDaemon, Statements: []neighbourStatement{{Hash: "5", Origin: neighbourSourceOwn, MeanBlocks: 900, MeanRows: 200, Text: "select id, data, branch, block from duties"}}}}}
	dropNeighbourTestDatabases(t, admin, profile)
	record, err := seedNeighbours(ctx, neighbourSeedOptions{dsn: admin, profile: profile, only: []string{name}, batchRows: 2000,
		schema: neighbourSchemaFile{Databases: map[string]string{name: neighbourSchemaDaemon, sibling: neighbourSchemaDaemon},
			Sets: []neighbourSchemaSet{{Name: neighbourSchemaDaemon, Migrations: []neighbourMigration{{Version: 1, Name: "0001_init", SQL: tables}}}}},
		guard: func(context.Context, *pgx.Conn) error { return nil }, logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	db := record.Databases[0]
	dsn, err := neighbourDSN(admin, db.TestDatabase)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for query, want := range map[string]int64{
		"select count(*) from issue_plans p join issues i on i.key = p.issue and i.generation = p.generation":                            900,
		"select count(*) from holds join issues on key = issue":                                                                          450,
		"select count(*) - (select count(*) from issues) from holds join issues on key = issue and issues.generation = holds.generation": 0,
		"select count(*) from starts where revoked_at <= now()":                                                                          0,
		"select count(*) from starts join issues on key = issue where expires_at > now()":                                                600,
		"select count(*) from starts where octet_length(kind) > 100 or pg_column_size(record) > 100":                                     0,
		"select count(*) from beats where octet_length(task) > 100":                                                                      0,
		"select (sum(octet_length(task)) > 3 * (1 << 20))::int from starts":                                                              1,
		"select (pg_table_size('starts') between 0.95 * 4 * (1 << 20) and 1.1 * 4 * (1 << 20))::int":                                     1,
		"select (sum(octet_length(task)) > 1.5 * sum(pg_column_size(task)))::int from starts":                                            1,
		"select (sum(octet_length(doc::text)) > 1.5 * sum(pg_column_size(doc)))::int from files":                                         1,
		"select (count(body) > 0.9 * count(*))::int from notes":                                                                          1,
		"select (sum(octet_length(raw)) > 1.5 * sum(pg_column_size(raw)))::int from images":                                              1,
		"select (pg_table_size('files') between 0.95 * 3 * (1 << 20) and 1.1 * 3 * (1 << 20))::int":                                      1,
		"select count(distinct issue) from issue_plans":                                                                                  200,
		"select count(distinct issue) from tasks":                                                                                        200,
		"select count(*) from (select kind from starts group by kind having bool_and(active) or not bool_or(active)) of_one":             0,
		"select (count(wait) between 1 and 6)::int from starts":                                                                          1,
		"select (count(*) filter (where moved) between 1 and 12)::int from starts":                                                       1,
		"select (count(*) filter (where not known) between 1 and 12)::int from starts":                                                   1,
		"select (max(id) < 20 * count(*))::int from starts":                                                                              1,
		"select count(*) from logs where octet_length(note) > 100":                                                                       0,
		"select (sum(octet_length(block)) > 1.5 * (1 << 20) and max(octet_length(branch)) < 100)::int from duties":                       1,
		"select (sum(octet_length(spare)) > 1.5 * (1 << 20))::int from logs":                                                             1,
		"select count(*) from tasks t where t.version = (select max(version) from issue_plans p where p.issue = t.issue)":                200,
		"select (pg_table_size('notes') between 0.95 * 3 * (1 << 20) and 1.15 * 3 * (1 << 20))::int":                                     1,
		"select (pg_relation_size('beats') > 3 * (1 << 20) and pg_table_size('beats') < 5 * (1 << 20))::int":                             1,
	} {
		var got int64
		if err := conn.QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if got != want {
			t.Errorf("%s gives %d, want %d", query, got, want)
		}
	}
	probed, err := (&neighbourDrivenStatement{s: neighbourStatement{Text: "select task from starts"}}).probe(ctx, conn, mrand.New(mrand.NewPCG(1, 1)))
	if err != nil || probed.blocks < 3<<20/8192 {
		t.Errorf("a statement that returns starts' 4 MiB is probed at %g blocks (%v), want its rows' width read too", probed.blocks, err)
	}
	if s, b := seededTable(t, db, "starts"), seededTable(t, db, "beats"); s.Wide != "task" || s.Rewritten || b.Wide != "" || !b.Rewritten {
		t.Errorf("starts, of few updates, is %+v and beats, of thousands a row, %+v; want the width in starts' task and dead space in beats alone", s, b)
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
