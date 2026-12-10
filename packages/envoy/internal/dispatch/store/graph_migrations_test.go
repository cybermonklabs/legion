package store

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

const graphProtocolFoundation = 20261210183000
const graphProtocolFoundationFile = "20261210183000_graph_transaction_protocol.up.sql"
const graphProtocolArrivalsFile = "20261210183001_graph_transaction_arrivals.up.sql"

// Pinned historical writers at main db3dc1a40c24cf7cae401d611683e515de2ca8ad. No version range
// admits a legacy writer. A new migration, even one with an earlier timestamp, is not on this list.
var legacyGraphMigrations = []string{
	"20261109051232_graph_supertags.up.sql",
	"20261113230000_graph_supertags_check_ci_check.up.sql",
	"20261115130000_graph_supertags_element_versions.up.sql",
	"20261122230406_interaction_source.up.sql",
	"20261123080000_graph_supertags_plan_task_steps.up.sql",
	"20261123174710_lens_catalogue.up.sql",
	"20261123174720_lens_catalogue_further_kinds.up.sql",
	"20261125125701_graph_supertags_check_subject.up.sql",
	"20261127114415_graph_supertags_plan_task_parent.up.sql",
	"20261128205540_graph_supertags_plan_task_owner.up.sql",
	"20261129030553_graph_supertags_plan_task_merges.up.sql",
	"20261129151022_graph_supertags_decision_reading.up.sql",
	"20261201075933_graph_supertags_plan_role.up.sql",
	"20261201081635_graph_supertags_check_ci_repo.up.sql",
	"20261201193844_graph_supertags_version_15.up.sql",
	"20261203111020_graph_supertags_ask_waits_on_person.up.sql",
}

//go:embed testdata/graph_migration/* testdata/graph_migration_census/*
var graphMigrationFixtures embed.FS

func TestEveryGraphWritingMigrationOpensAndSealsItsTransaction(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, migration := range migrations {
		found[migration.Name] = true
		if migration.Name == graphProtocolFoundationFile || migration.Name == graphProtocolArrivalsFile {
			continue
		}
		if refusals := pgmigrate.GraphMigrationRefusals(migration, graphProtocolFoundation, slices.Contains(legacyGraphMigrations, migration.Name)); len(refusals) != 0 {
			t.Errorf("%s: %s", migration.Name, strings.Join(refusals, "; "))
		}
	}
	for _, name := range append(slices.Clone(legacyGraphMigrations), graphProtocolFoundationFile, graphProtocolArrivalsFile) {
		if !found[name] {
			t.Errorf("pinned graph migration %s is absent", name)
		}
	}
	// An unlisted historical writer is not admitted by its timestamp.
	control := pgmigrate.Migration{Version: 20261203111021, Name: "20261203111021_unlisted.up.sql", SQL: `update graph_nodes set state='gone' where kind='person' and id='unlisted'`}
	if got := pgmigrate.GraphMigrationRefusals(control, graphProtocolFoundation, false); len(got) == 0 || !strings.Contains(strings.Join(got, ";"), "unlisted") {
		t.Fatalf("unlisted historical writer was not refused by name: %v", got)
	}
	for _, dir := range []string{"testdata/graph_migration", "testdata/graph_migration_census"} {
		entries, err := fs.ReadDir(graphMigrationFixtures, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".up.sql") {
				continue
			}
			text, err := fs.ReadFile(graphMigrationFixtures, dir+"/"+entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			m := pgmigrate.Migration{Version: 20261211190000, Name: entry.Name(), SQL: string(text)}
			refusals := pgmigrate.GraphMigrationRefusals(m, graphProtocolFoundation, false)
			wantRefused := strings.Contains(entry.Name(), "refuse_")
			if (len(refusals) > 0) != wantRefused {
				t.Errorf("%s: refusals=%v; want refused=%v", entry.Name(), refusals, wantRefused)
			}
			for _, want := range requiredGraphRefusals[entry.Name()] {
				if !strings.Contains(strings.Join(refusals, "; "), want) {
					t.Errorf("%s: refusals=%v; want one saying %q", entry.Name(), refusals, want)
				}
			}
		}
	}
}

// requiredGraphRefusals are refusals a fixture must make by name, beside being refused at all:
// the conditional wrapper is refused for its definition and, separately, for the DO branch that
// calls it, though the empty database would never take that branch.
var requiredGraphRefusals = map[string][]string{
	"20261211191020_refuse_conditional_wrapper.up.sql": {"statement 1: function or procedure body hides a graph/protocol writer", "statement 2 calls hidden_graph_writer"},
}

// graphMigrationSet feeds the real migrations and fixture migrations of dir, those named or every
// one, to the same runner, lock-audit and census-names helpers. It introduces no second migration
// runner or lock observer.
func graphMigrationSet(t *testing.T, dir string, names ...string) fs.FS {
	t.Helper()
	set := fstest.MapFS{}
	add := func(source fs.FS, path, name string) {
		data, err := fs.ReadFile(source, path+"/"+name)
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	real, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range real {
		add(migrationFiles, "migrations", entry.Name())
	}
	if len(names) == 0 {
		fixtures, err := fs.ReadDir(graphMigrationFixtures, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range fixtures {
			names = append(names, entry.Name())
		}
	}
	for _, name := range names {
		add(graphMigrationFixtures, dir, name)
	}
	return set
}

// The real runner (Store.MigrateSet) refuses a graph-writing migration that declares an artifact
// or block node without its derived document, empty or wrong, and a block whose document is read
// past its first '#': the open refuses it (GX006) before any gate or head, and nothing of it,
// its version row among them, is stored. The same runner applies the block whose id holds '#'
// declared with the document before its first '#', recorded with discovery noted.
func TestTheRunnerRefusesAMigrationNodeWithoutItsDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, fixture := range []string{
		"20261211191038_refuse_artifact_empty.up.sql",
		"20261211191039_refuse_block_empty.up.sql",
		"20261211191040_refuse_artifact_wrong.up.sql",
		"20261211191041_refuse_block_wrong.up.sql",
		"20261211191042_refuse_last_hash.up.sql",
	} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			db := openTestStore(t)
			err := db.MigrateSet(ctx, graphMigrationSet(t, "testdata/graph_migration_census", fixture))
			var pgErr *pgconn.PgError
			if err == nil || (!errors.As(err, &pgErr) && !strings.Contains(err.Error(), "GX006")) || (pgErr != nil && pgErr.Code != "GX006") {
				t.Fatalf("runner applied %s: %v; want the open's GX006 refusal", fixture, err)
			}
			var identities, gates, heads int
			var recorded bool
			if err := db.Pool.QueryRow(ctx, `select (select count(*) from graph_transactions), (select count(*) from graph_document_gates), (select count(*) from graph_node_heads), exists (select from schema_migrations where name = $1)`, fixture).Scan(&identities, &gates, &heads, &recorded); err != nil || identities+gates+heads != 0 || recorded {
				t.Fatalf("refused %s left identities=%d gates=%d heads=%d recorded=%v: %v", fixture, identities, gates, heads, recorded, err)
			}
		})
	}
	db := openTestStore(t)
	const admitted = "20261211191000_direct.up.sql"
	if err := db.MigrateSet(ctx, graphMigrationSet(t, "testdata/graph_migration_census", admitted)); err != nil {
		t.Fatalf("runner refused %s: %v", admitted, err)
	}
	var discovery, gate, head string
	if err := db.Pool.QueryRow(ctx, `select t.discovery, (select document_id from graph_document_gates), (select kind || '/' || id from graph_node_heads) from graph_transactions t where t.service = 'migration:' || $1`, admitted).Scan(&discovery, &gate, &head); err != nil || discovery != "noted" || gate != "d" || head != "block/d#x#y" {
		t.Fatalf("applied %s: discovery=%s gate=%s head=%s: %v", admitted, discovery, gate, head, err)
	}
}

// The reviewed close (pgmigrate's reviewedTriggers entry for graph_transactions) is the trigger and
// the inert body the store holds: graph_transactions' only enabled trigger, defined as reviewed,
// running graph_tx_close whose source is the body 20261210183000 writes, the only function of that
// name, with no setting of its own. The control replaces the body with one that lacks the seal
// check, as a later migration could: an early firing then passes where the reviewed body refuses
// it, and the same comparison names the changed body.
func TestTheReviewedCloseIsTheInstalledInertBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	if got := pgmigrate.ReviewedTriggerNames("graph_transactions"); !slices.Equal(got, []string{"graph_transactions_close"}) {
		t.Fatalf("reviewed triggers of graph_transactions = %v", got)
	}
	text, err := fs.ReadFile(migrationFiles, "migrations/"+graphProtocolFoundationFile)
	if err != nil {
		t.Fatal(err)
	}
	const opening = "create function public.graph_tx_close() returns trigger language plpgsql volatile as $$"
	start := strings.Index(string(text), opening)
	if start < 0 {
		t.Fatalf("%s defines no graph_tx_close as %q", graphProtocolFoundationFile, opening)
	}
	body, _, found := strings.Cut(string(text)[start+len(opening):], "$$")
	if !found {
		t.Fatal("graph_tx_close's body has no closing $$")
	}
	const definition = "CREATE CONSTRAINT TRIGGER graph_transactions_close AFTER INSERT ON public.graph_transactions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION graph_tx_close()"
	differences := func() []string {
		t.Helper()
		var triggers, definitions, sources []string
		var settings []string
		if err := db.Pool.QueryRow(ctx, `select
				array(select t.tgname::text from pg_trigger t where t.tgrelid = 'graph_transactions'::regclass and not t.tgisinternal and t.tgenabled <> 'D' order by 1),
				array(select pg_get_triggerdef(t.oid) from pg_trigger t where t.tgrelid = 'graph_transactions'::regclass and t.tgname = 'graph_transactions_close'),
				array(select p.prosrc from pg_proc p where p.proname = 'graph_tx_close'),
				coalesce((select p.proconfig from pg_proc p where p.proname = 'graph_tx_close' limit 1), '{}')`).Scan(&triggers, &definitions, &sources, &settings); err != nil {
			t.Fatal(err)
		}
		var differ []string
		if !slices.Equal(triggers, []string{"graph_transactions_close"}) {
			differ = append(differ, "graph_transactions holds the enabled triggers "+strings.Join(triggers, ", "))
		}
		if !slices.Equal(definitions, []string{definition}) {
			differ = append(differ, "graph_transactions_close is defined as "+strings.Join(definitions, "; "))
		}
		if !slices.Equal(sources, []string{body}) || len(settings) != 0 {
			differ = append(differ, "graph_tx_close is not the reviewed inert body")
		}
		return differ
	}
	if got := differences(); len(got) != 0 {
		t.Fatalf("the reviewed close is not the installed one: %v", got)
	}
	const sealCheck = "  if pg_catalog.current_setting('dispatch.graph_sealed', true) is distinct from new.id::text then\n    raise exception using errcode = 'P0001', message = 'graph transaction ' || new.id::text || ' was closed before its commit';\n  end if;\n"
	if !strings.Contains(body, sealCheck) {
		t.Fatal("the reviewed body holds no seal check for the control to remove")
	}
	if _, err := db.Pool.Exec(ctx, "create or replace function public.graph_tx_close() returns trigger language plpgsql volatile as $mutated$"+strings.Replace(body, sealCheck, "", 1)+"$mutated$"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select graph_tx_open('{"kind":"service","service":"mutation"}', '{}'::text[], '{}'::text[], '{person}'::text[], '{mutation}'::text[]); set constraints graph_transactions_close immediate`); err != nil {
		t.Fatalf("the close without its seal check refused an early firing: %v", err)
	}
	if got := differences(); len(got) == 0 || !strings.Contains(strings.Join(got, "; "), "graph_tx_close") {
		t.Fatalf("the comparison did not name the changed close body: %v", got)
	}
}

func TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	conn := connectForTest(t, ctx, db)
	if err := pgmigratetest.CheckTouchedTablesAgainstLocks(ctx, conn, graphMigrationSet(t, "testdata/graph_migration"), "migrations"); err != nil {
		t.Fatal(err)
	}
}

func TestTheCensusNamesTheTablesOfAGraphWritingMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	conn := connectForTest(t, ctx, db)
	if err := pgmigratetest.CheckCensusNamesTheMigrationsItReads(ctx, conn, graphMigrationSet(t, "testdata/graph_migration"), "migrations", censusRequiredFrom); err != nil {
		t.Fatal(err)
	}
}

func TestAGraphMigrationRunsThroughPlainPoolExec(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	text, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration/20261211190000_direct.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := execGraphFixture(ctx, db.Pool, string(text)); err != nil {
		t.Fatal(err)
	}
	var discovery string
	var identities, notedTuples, positions, links int
	if err := db.Pool.QueryRow(ctx, `select discovery, (select count(*) from graph_transactions), (select count(*) from graph_tuples where from_id in ('graph-probe','graph-probe#lazy')), (select count(*) from graph_commit_positions), (select count(*) from graph_tuple_transactions) from graph_transactions where service='migration:20261211190000_direct.up.sql'`).Scan(&discovery, &identities, &notedTuples, &positions, &links); err != nil || discovery != "noted" || identities != 1 || notedTuples != 2 || positions != 0 || links != 0 {
		t.Fatalf("plain Exec: discovery=%s identities=%d tuples=%d positions=%d links=%d: %v", discovery, identities, notedTuples, positions, links, err)
	}
}

// This applier deliberately knows nothing about a marker setting. PostgreSQL executes the whole
// no-argument simple query in one implicit transaction, including the fixture's own marker.
func execGraphFixture(ctx context.Context, pool *Pool, text string) error {
	_, err := pool.Exec(ctx, text)
	return err
}

func TestGraphMigrationMarkerPreservesCatalogTrust(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	conn := connectForTest(t, ctx, db)
	// Only graph_nodes is above the chosen limit. The fixture has a zero-row literal PK update,
	// so neither its execution time nor its admission depends on the table's size.
	if _, err := db.Pool.Exec(ctx, `insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event) select 'person','padding-'||g,'person','project','live',now(),'{}',0 from generate_series(1,10000) g`); err != nil {
		t.Fatal(err)
	}
	var size int64
	if err := db.Pool.QueryRow(ctx, `select pg_total_relation_size('graph_nodes')`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	text, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration/20261211190001_zero.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	m := pgmigrate.Migration{Version: 20261211190001, Name: "20261211190001_zero.up.sql", SQL: string(text)}
	for _, marker := range []bool{true, false} {
		own := m
		if !marker {
			start, end := strings.Index(own.SQL, "set_config("), strings.Index(own.SQL, ");")
			own.SQL = own.SQL[:start] + "set_config('search_path', 'public', true)" + own.SQL[end+1:]
		}
		report, err := pgmigrate.Census(ctx, conn, []pgmigrate.Migration{own}, "schema_migrations", pgmigrate.CensusOptions{TableLimit: size - 1})
		if err != nil {
			t.Fatal(err)
		}
		if report.Refused() == marker {
			t.Fatalf("marker=%v: census refusals=%v", marker, report.Pending)
		}
	}
}

func TestGraphArrivalFunctionBoundsMatchBoot(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		function string
		timeout  bool
	}{{"graph_legacy_process_arrival", true}, {"graph_legacy_build_arrival", false}} {
		var settings []string
		if err := db.Pool.QueryRow(ctx, `select proconfig from pg_proc where oid = $1::regprocedure`, "public."+tc.function+"()").Scan(&settings); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(settings, "lock_timeout=5s") != tc.timeout {
			t.Fatalf("%s settings=%v", tc.function, settings)
		}
	}
}
