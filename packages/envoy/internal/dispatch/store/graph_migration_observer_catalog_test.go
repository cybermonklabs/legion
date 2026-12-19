package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type graphObserverCounters map[string][3]int64

func graphObserverSampleCounters(ctx context.Context, conn *pgx.Conn) (graphObserverCounters, error) {
	// Resolve optional relations before invoking any counter function. Early embedded files
	// run before graph_tuples and long before the foundation; an absent relation is not sampled.
	const query = `select name, to_regclass('public.' || name)::oid from unnest(array[
		'graph_tuples', 'graph_node_heads', 'graph_document_gates', 'graph_commit_positions',
		'graph_tuple_transactions', 'graph_relation_heads', 'graph_value_heads',
		'graph_transaction_events', 'graph_read_epochs']) n(name)`
	rows, err := conn.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	type relation struct {
		name string
		oid  *uint32
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relation, error) {
		var r relation
		err := row.Scan(&r.name, &r.oid)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	sample := graphObserverCounters{}
	for _, relation := range relations {
		if relation.oid == nil {
			continue
		}
		var values [3]int64
		if err := conn.QueryRow(ctx, `select pg_stat_get_xact_tuples_inserted($1::oid),
			pg_stat_get_xact_tuples_updated($1::oid), pg_stat_get_xact_tuples_deleted($1::oid)`, *relation.oid).
			Scan(&values[0], &values[1], &values[2]); err != nil {
			return nil, err
		}
		sample[relation.name] = values
	}
	return sample, nil
}

func graphObserverCheckEffects(ctx context.Context, conn *pgx.Conn, pre graphObserverCounters, declaredDocuments int) error {
	post, err := graphObserverSampleCounters(ctx, conn)
	if err != nil {
		return err
	}
	var noted, held int64
	if err := conn.QueryRow(ctx, `select jsonb_array_length(coalesce(nullif(current_setting('dispatch.graph_noted_seqs', true), ''), '[]')::jsonb),
		jsonb_array_length(coalesce(nullif(current_setting('dispatch.graph_held_nodes', true), ''), '[]')::jsonb)`).
		Scan(&noted, &held); err != nil {
		return err
	}
	if err := accountingCheckFloors(ctx, conn, pre["graph_tuples"][0], pre["graph_node_heads"][1], noted, held); err != nil {
		return err
	}
	for _, table := range []string{"graph_commit_positions", "graph_tuple_transactions", "graph_relation_heads", "graph_value_heads", "graph_transaction_events", "graph_read_epochs"} {
		if post[table] != pre[table] {
			return fmt.Errorf("inert close changed publication counters on %s: before=%v after=%v", table, pre[table], post[table])
		}
	}
	if inserted := post["graph_document_gates"][0] - pre["graph_document_gates"][0]; inserted > int64(declaredDocuments) {
		return fmt.Errorf("migration inserted %d document gates, declared %d", inserted, declaredDocuments)
	}
	return nil
}

func (o *graphMigrationObservation) readEffects(ctx context.Context, conn *pgx.Conn) error {
	for _, read := range []struct {
		query string
		into  *[]string
	}{
		{`select kind || '/' || id from graph_nodes where xmin::text::bigint = pg_current_xact_id()::text::bigint % 4294967296 order by 1`, &o.nodes},
		{`select from_kind || '/' || from_id || ':' || kind || ':' || to_kind || '/' || to_id || ':' || asserted || ':' || (who->>'kind') || ':' || (who->>'id') || ':' || source_event || ':' || (legacy_source_seq is null) from graph_tuples where xmin::text::bigint = pg_current_xact_id()::text::bigint % 4294967296 order by 1`, &o.tuples},
		{`select kind || '/' || id from graph_node_heads where locked_xid = pg_current_xact_id() order by 1`, &o.heads},
		{`select document_id from graph_document_gates where xmin::text::bigint = pg_current_xact_id()::text::bigint % 4294967296 order by 1`, &o.gates},
	} {
		rows, err := conn.Query(ctx, read.query)
		if err != nil {
			return err
		}
		*read.into, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
	}
	return conn.QueryRow(ctx, `select (select count(*) from graph_commit_positions) + (select count(*) from graph_tuple_transactions) + (select count(*) from graph_relation_heads) + (select count(*) from graph_value_heads) + (select count(*) from graph_transaction_events) + (select count(*) from graph_read_epochs)`).Scan(&o.publications)
}
