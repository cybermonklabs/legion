package graphcensus

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type roleRow struct {
	name  string
	event int64
	at    time.Time
}

func backfillRoles(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: graphstore.KindRole}
	missing, err := readRoleRows(ctx, database)
	if err != nil {
		return done, err
	}
	for start := 0; start < len(missing); start += backfillBatch {
		batch := missing[start:min(start+backfillBatch, len(missing))]
		nodes, tuples, err := writeRoleBatch(ctx, database, batch)
		if err != nil {
			return done, err
		}
		done.Rows += int64(len(batch))
		done.Nodes += nodes
		done.Tuples += tuples
	}
	left, err := readRoleRows(ctx, database)
	if err != nil {
		return done, err
	}
	done.Remaining = int64(len(left))
	done.Complete = done.Remaining == 0
	return done, nil
}

func readRoleRows(ctx context.Context, database *store.Store) ([]roleRow, error) {
	rows, err := database.Pool.Query(ctx, `
		select addressed.name, coalesce(addressed.event, $1), coalesce(e.created_at, now())
		from (`+addressedRoles+`) addressed
		left join events e on e.id = addressed.event
		left join graph_nodes role on role.kind = $2::text and role.id = addressed.name
		where role.id is null and octet_length(addressed.name) <= $3
		order by addressed.name
	`, graphstore.NoEvent, graphstore.KindRole, graphstore.MaxAddressBytes)
	if err != nil {
		return nil, fmt.Errorf("read the roles the store holds no node of: %w", err)
	}
	defer rows.Close()
	var missing []roleRow
	for rows.Next() {
		var row roleRow
		if err := rows.Scan(&row.name, &row.event, &row.at); err != nil {
			return nil, fmt.Errorf("read a role the store holds no node of: %w", err)
		}
		missing = append(missing, row)
	}
	return missing, rows.Err()
}

func writeRoleBatch(ctx context.Context, database *store.Store, batch []roleRow) (int64, int64, error) {
	nodes := make([]graphstore.Node, len(batch))
	for index, row := range batch {
		nodes[index] = graphstore.RoleNode(row.name, backfillActor, row.at, row.event)
	}
	arms, params, err := graphstore.WriteArms(1, nodes, nil, nil)
	if err != nil {
		return 0, 0, err
	}
	if _, err := database.Pool.Exec(ctx, "with "+arms+"\nselect 1", params...); err != nil {
		return 0, 0, fmt.Errorf("write the nodes of a role batch: %w", err)
	}
	return int64(len(nodes)), 2 * int64(len(nodes)), nil
}
