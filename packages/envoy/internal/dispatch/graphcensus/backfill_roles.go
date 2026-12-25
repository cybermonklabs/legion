package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type roleRow struct {
	name                 string
	event                int64
	at                   time.Time
	needsRole, needsPage bool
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
		select addressed.name, coalesce(addressed.event, $1), coalesce(e.created_at, now()),
		       role.id is null and octet_length(addressed.name) <= $4,
		       page.id is null and octet_length($2::text || '/' || addressed.name) <= $4
		from (`+addressedRoles+`) addressed
		left join events e on e.id = addressed.event
		left join graph_nodes role on role.kind = $2::text and role.id = addressed.name
		left join graph_nodes page on page.kind = $3::text and page.id = $2::text || '/' || addressed.name
		where (role.id is null and octet_length(addressed.name) <= $4)
		   or (page.id is null and octet_length($2::text || '/' || addressed.name) <= $4)
		order by addressed.name
	`, graphstore.NoEvent, graphstore.KindRole, graphstore.KindPage, graphstore.MaxAddressBytes)
	if err != nil {
		return nil, fmt.Errorf("read the roles the store holds no node of: %w", err)
	}
	defer rows.Close()
	var missing []roleRow
	for rows.Next() {
		var row roleRow
		if err := rows.Scan(&row.name, &row.event, &row.at, &row.needsRole, &row.needsPage); err != nil {
			return nil, fmt.Errorf("read a role the store holds no node of: %w", err)
		}
		missing = append(missing, row)
	}
	return missing, rows.Err()
}

func writeRoleBatch(ctx context.Context, database *store.Store, batch []roleRow) (int64, int64, error) {
	var nodes []graphstore.Node
	claims := make([]graphstore.Claim, 0, len(batch))
	for _, row := range batch {
		stated := len(nodes)
		nodes, claims = graphstore.RoleFacts(nodes, claims, row.name, backfillActor, row.at, row.event)
		owed := slices.DeleteFunc(nodes[stated:], func(node graphstore.Node) bool {
			return (node.Kind == graphstore.KindRole && !row.needsRole) || (node.Kind == graphstore.KindPage && !row.needsPage)
		})
		nodes = nodes[:stated+len(owed)]
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(backfillActor)); err != nil {
			return err
		}
		return store.RunLastWrite(ctx, tx, func(b *store.WriteBatch) error {
			arms, params, err := graphstore.WriteArms(b, 1, nodes, nil, claims)
			if err != nil {
				return err
			}
			b.Queue("write the nodes of a role batch", "with "+arms+"\nselect 1", params...)
			return nil
		})
	})
	if err != nil {
		return 0, 0, err
	}
	return int64(len(nodes)), 2*int64(len(nodes)) + int64(len(claims)), nil
}
