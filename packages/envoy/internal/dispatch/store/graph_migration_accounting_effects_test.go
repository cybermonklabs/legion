package store

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Simple index scans charge heap fetches and returned entries to the index relation,
// not the table (PostgreSQL 18 src/include/pgstat.h, PgStat_TableCounts).
// Table fetches count bitmap heap reads; table numscans counts sequential scans.
const accountingCloseReads = `jsonb_build_array(
	pg_stat_get_xact_tuples_fetched('graph_tuples_pkey'::regclass),
	pg_stat_get_xact_numscans('graph_tuples'::regclass),
	pg_stat_get_xact_numscans('graph_tuples_pkey'::regclass),
	pg_stat_get_xact_tuples_returned('graph_tuples_pkey'::regclass),
	pg_stat_get_xact_tuples_fetched('graph_tuples'::regclass))`

const accountingCloseHeadReads = `jsonb_build_array(
	pg_stat_get_xact_tuples_fetched('graph_node_heads_pkey'::regclass),
	pg_stat_get_xact_numscans('graph_node_heads'::regclass),
	pg_stat_get_xact_numscans('graph_node_heads_pkey'::regclass),
	pg_stat_get_xact_tuples_returned('graph_node_heads_pkey'::regclass),
	pg_stat_get_xact_tuples_fetched('graph_node_heads'::regclass))`

const accountingPublicationEffects = `(select jsonb_object_agg(name, jsonb_build_array(
	pg_stat_get_xact_tuples_inserted(name::regclass), pg_stat_get_xact_tuples_updated(name::regclass),
	pg_stat_get_xact_tuples_deleted(name::regclass))) from unnest(array[
	'graph_commit_positions', 'graph_tuple_transactions', 'graph_relation_heads',
	'graph_value_heads', 'graph_transaction_events', 'graph_read_epochs']) n(name))`

func TestTheInertCloseReadsButPublishesNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := accountingStore(t)
	observer := connectForTest(t, ctx, db)
	if _, err := observer.Exec(ctx, `select pg_advisory_lock(`+accountingAdvisoryClass+`, 801)`); err != nil {
		t.Fatal(err)
	}
	started := make(chan uint32, 1)
	before := db.beforeMigrationStatement
	db.beforeMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		if err := before(ctx, m, conn); err != nil {
			return err
		}
		if m.Name == accountingFixture {
			started <- conn.PgConn().PID()
		}
		return nil
	}
	body := accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 1)
	body += `select pg_advisory_xact_lock(` + accountingAdvisoryClass + `, 801);`
	body += accountingAppend("accounting#0000", 1)
	body += "select set_config('accounting.close_reads', " + accountingCloseReads + "::text, true);"
	body += "select set_config('accounting.close_head_reads', " + accountingCloseHeadReads + "::text, true);"
	body += "select set_config('accounting.publication_effects', " + accountingPublicationEffects + "::text, true);"
	body += "select set_config('accounting.position_before', coalesce(pg_sequence_last_value('graph_commit_position_seq'::regclass)::text, 'null'), true);"
	body += accountingSaveCounters("close_counters") + accountingFinish
	for _, read := range []struct {
		relation, query, setting string
		want                     int
	}{
		{"graph_tuples", accountingCloseReads, "accounting.close_reads", 2},
		{"graph_node_heads", accountingCloseHeadReads, "accounting.close_head_reads", 1},
	} {
		body += fmt.Sprintf(`do $reads$
		declare
			before_reads jsonb := current_setting(%s)::jsonb;
			after_reads jsonb := %s;
			wanted bigint := %d;
		begin
			if after_reads is distinct from jsonb_build_array(
				(before_reads->>0)::bigint + wanted,
				(before_reads->>1)::bigint,
				(before_reads->>2)::bigint + wanted,
				(before_reads->>3)::bigint + wanted,
				(before_reads->>4)::bigint) then
				raise exception 'inert close %% reads (PK heap fetches, table seq scans, PK scans, PK entries, table bitmap fetches): before=%% after=%%; want deltas=(%%,0,%%,%%,0)',
					%s, before_reads, after_reads, wanted, wanted, wanted;
			end if;
		end $reads$;`, QuoteLiteral(read.setting), read.query, read.want, QuoteLiteral(read.relation))
	}
	body += accountingAssert(accountingPublicationEffects+" = current_setting('accounting.publication_effects')::jsonb", "inert close changed a publication table's actual write counters")
	body += accountingAssert(accountingCountersEqual("close_counters"), "inert close inserted tuples or updated heads")
	body += accountingAssert("coalesce(pg_sequence_last_value('graph_commit_position_seq'::regclass)::text, 'null') = current_setting('accounting.position_before')", "inert close consumed a commit position")
	set := accountingSet(t, body)
	type result struct {
		observed map[string]graphMigrationObservation
		err      error
	}
	returned := make(chan result, 1)
	go func() {
		observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{
			expectations: map[string]graphMigrationExpectation{
				accountingFixture: {
					Name:              accountingFixture,
					Mode:              "transactional",
					Operations:        []string{"open", "gates", "append", "seal", "close"},
					DeclaredDocuments: 1,
				},
			},
		})
		returned <- result{observed, err}
	}()
	finished := false
	defer func() {
		cancel()
		_, _ = observer.Exec(context.Background(), `select pg_advisory_unlock(`+accountingAdvisoryClass+`, 801)`)
		if !finished {
			_ = testwait.Receive(t, "the interleaved accounting runner to stop before its database closes", returned)
		}
	}()
	// Inventory or recorder setup can fail before the runner reaches its backend hook.
	startup := testwait.Context(t)
	var pid uint32
	select {
	case pid = <-started:
	case got := <-returned:
		finished = true
		t.Fatalf("migration ended before reporting its backend id: %v", got.err)
	case <-startup.Done():
		t.Fatalf("waiting for the interleaved migration's backend id: %v", startup.Err())
	}
	testwait.Until(t, "that backend to queue on the interleaving gate", func() (bool, bool) {
		var waiting bool
		if err := observer.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and locktype = 'advisory'
			and classid = `+accountingAdvisoryClass+` and objid = 801 and objsubid = 2 and not granted
			and $2::integer = any(pg_blocking_pids(pid)))`, pid, observer.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-returned:
			finished = true
			t.Fatalf("migration ended before its interleaving wait: %v", got.err)
		default:
		}
		return waiting, waiting
	})
	if _, err := observer.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'person', 'foreign-interleaving', 'title', 'value', i::text, now(), '{}', 0 from generate_series(1,10000) i;
		insert into graph_node_heads (kind, id) select 'person', 'foreign-interleaving-' || i from generate_series(1,10000) i`); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.Exec(ctx, `select pg_advisory_unlock(`+accountingAdvisoryClass+`, 801)`); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the inert close after 10000 interleaved foreign tuples", returned)
	finished = true
	if got.err != nil {
		t.Fatal(got.err)
	}
	o, ok := got.observed[accountingFixture]
	if !ok {
		t.Fatal("the all-lock observer missed the accounting migration")
	}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	if len(o.tuples) != 2 || len(o.heads) != 1 || o.publications != 0 {
		t.Fatalf("inert close observed own tuples=%d held heads=%d publications=%d", len(o.tuples), len(o.heads), o.publications)
	}
	var interleaved int
	if err := observer.QueryRow(ctx, `select count(*) from graph_tuples where from_id = 'foreign-interleaving'
		and seq > (select min(seq) from graph_tuples where from_id = 'accounting#0000')
		and seq < (select max(seq) from graph_tuples where from_id = 'accounting#0000')`).Scan(&interleaved); err != nil || interleaved != 10000 {
		t.Fatalf("foreign committed tuples inside the migration's seq range=%d: %v; want 10000", interleaved, err)
	}
	t.Logf("all-lock observer actual relation/mode rows: %v", o.locked)
}

func TestObservedEffectsMatchTheFloorsAndTheIndependentMatrix(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"20261217190000_direct.up.sql", "20261217190001_zero.up.sql", "20261217190002_document_free.up.sql"} {
		t.Run(file, func(t *testing.T) {
			db := accountingStore(t)
			accountingRequireFloors(t, db)
			var beforeT, beforeH int64
			db.beforeMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
				return conn.QueryRow(ctx, "select "+accountingTupleCounter+", "+accountingHeadCounter).Scan(&beforeT, &beforeH)
			}
			db.afterMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
				var noted, held int64
				if err := conn.QueryRow(ctx, `select jsonb_array_length(coalesce(nullif(current_setting('dispatch.graph_noted_seqs', true), ''), '[]')::jsonb),
					jsonb_array_length(current_setting('dispatch.graph_held_nodes')::jsonb)`).Scan(&noted, &held); err != nil {
					return err
				}
				if err := accountingCheckFloors(ctx, conn, beforeT, beforeH, noted, held); err != nil {
					return err
				}
				return accountingEvidence(t, ctx, conn, "runner fixture exact accounting effects")
			}
			observed := observeGraphMigrations(t, t.Context(), db, graphMigrationSet(t, "testdata/graph_migration", file))
			o, ok := observed[file]
			if !ok {
				t.Fatal("independent matrix observer missed " + file)
			}
			if err := o.check(); err != nil {
				t.Fatal(err)
			}
			if o.publications != 0 {
				t.Fatalf("inert accounting fixture published %d rows", o.publications)
			}
		})
	}
	t.Run("trailing_raw_tuple_is_not_hidden_by_early_firing", func(t *testing.T) {
		db := accountingStore(t)
		accountingRequireFloors(t, db)
		var beforeT, beforeH int64
		db.beforeMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
			return conn.QueryRow(ctx, "select "+accountingTupleCounter+", "+accountingHeadCounter).Scan(&beforeT, &beforeH)
		}
		db.afterMigrationStatement = func(ctx context.Context, _ pgmigrate.Migration, conn *pgx.Conn) error {
			return accountingCheckFloors(ctx, conn, beforeT, beforeH, 1, 1)
		}
		body := accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 1) + accountingFinish + accountingRawTuple(accountingOwnWho(), "0", "accounting#0000")
		err := db.MigrateSet(t.Context(), accountingSet(t, body))
		if err == nil || !strings.Contains(err.Error(), "effects=(2,1), want=(1,1)") {
			t.Fatalf("observer failed to name the trailing raw write: %v", err)
		}
	})
	t.Run("after_record_observer_refuses_trailing_raw_tuple", func(t *testing.T) {
		db := accountingStore(t)
		accountingRequireFloors(t, db)
		body := accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 1) + accountingFinish + accountingRawTuple(accountingOwnWho(), "0", "accounting#0000")
		_, err := runObservedGraphMigrationsWith(t.Context(), db, accountingSet(t, body), graphObserverOptions{
			expectations: map[string]graphMigrationExpectation{
				accountingFixture: {
					Name:              accountingFixture,
					Mode:              "transactional",
					Operations:        []string{"open", "gates", "append", "seal", "close"},
					DeclaredDocuments: 1,
				},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "effects=(2,1), want=(1,1)") {
			t.Fatalf("after-record observer failed to refuse trailing raw write: %v", err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(t.Context(), `select exists (select from schema_migrations where name = $1)`, accountingFixture).Scan(&recorded); err != nil || recorded {
			t.Fatalf("refused trailing raw write still committed version=%v: %v", recorded, err)
		}
	})
}

func TestMigrationAccountingFloorColumnShape(t *testing.T) {
	t.Parallel()
	db := accountingStore(t)
	accountingRequireFloors(t, db)
	for _, row := range []struct{ name, writer, discovery, tuple, head, code string }{
		{"migration_both", "migration", "noted", "0", "0", ""},
		{"migration_neither", "migration", "noted", "null", "null", "23514"},
		{"migration_tuple_missing", "migration", "noted", "null", "0", "23514"},
		{"migration_head_missing", "migration", "noted", "0", "null", "23514"},
		{"ordinary_neither", "service", "scan", "null", "null", ""},
		{"ordinary_both", "service", "scan", "0", "0", "23514"},
		{"ordinary_tuple", "service", "scan", "0", "null", "23514"},
		{"ordinary_head", "service", "scan", "null", "0", "23514"},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			_, err = tx.Exec(t.Context(), fmt.Sprintf(`insert into graph_transactions
				(id, xid, writer_kind, service, seq_floor, event_floor, discovery, tuples_inserted_floor, heads_updated_floor)
				values (gen_random_uuid(), pg_current_xact_id(), '%s', 'shape-control', 0, 0, '%s', %s, %s)`, row.writer, row.discovery, row.tuple, row.head))
			if row.code == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if pgErr, ok := err.(*pgconn.PgError); !ok || pgErr.Code != row.code {
				t.Fatalf("floor shape insertion=%v; want CHECK violation %s", err, row.code)
			}
		})
	}
}

func TestTheGraphProtocolDownScriptsDropTheFloorColumns(t *testing.T) {
	t.Parallel()
	db := accountingStore(t)
	accountingRequireFloors(t, db)
	for _, file := range []string{
		"20261217103958_graph_transaction_arrivals.down.sql",
		"20261217103957_graph_transaction_protocol.down.sql",
	} {
		text, err := fs.ReadFile(migrationFiles, "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(t.Context(), string(text)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	var tableGone bool
	if err := db.Pool.QueryRow(t.Context(), `select to_regclass('public.graph_transactions') is null`).Scan(&tableGone); err != nil || !tableGone {
		t.Fatalf("down scripts: identity table gone=%v: %v", tableGone, err)
	}
	for _, file := range []string{graphProtocolFoundationFile, graphProtocolArrivalsFile} {
		text, err := fs.ReadFile(migrationFiles, "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(t.Context(), string(text)); err != nil {
			t.Fatalf("reapply %s: %v", file, err)
		}
	}
	accountingRequireFloors(t, db)
}
