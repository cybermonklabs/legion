package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

const decisionType = "decision"

func decisionServerAttributes() []string {
	return pmdoc.ServerAttributes(decisionType)
}

func (r *settlementReconciliation) reconcileDecisionBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) error {
	server := decisionServerAttributes()
	if len(server) == 0 {
		return nil
	}
	type claimed struct {
		node *pmdoc.Node
		id   string
	}
	var decisions []claimed
	seen := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != decisionType {
			return true
		}
		id := node.ID()
		if _, repeated := seen[id]; id == "" || repeated {
			return true
		}
		seen[id] = struct{}{}
		for _, name := range server {
			if value, carried := node.Attrs.Block[name]; carried && value != nil {
				decisions = append(decisions, claimed{node: node, id: id})
				break
			}
		}
		return true
	})
	if len(decisions) == 0 {
		return nil
	}
	var refKey string
	if err := tx.QueryRow(ctx, `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		return fmt.Errorf("read the reference of document %s: %w", artifactID, err)
	}
	addresses := make([]string, len(decisions))
	for index, decision := range decisions {
		addresses[index] = refs.BlockAddress(refKey, decision.id)
	}
	kinds := make([]string, len(server))
	for index, name := range server {
		kinds[index] = schemanodes.StoreName(decisionType, name)
	}
	rows, err := tx.Query(ctx, graphstore.CurrentTupleRead(`t.from_id, t.kind`, `t.from_id, t.kind, t.to_id, t.asserted`,
		`t.from_kind = $1 and t.from_id = any($2::text[]) and t.kind = any($3::text[])`), refs.BlockNodeKind, addresses, kinds)
	if err != nil {
		return fmt.Errorf("read the server attributes the store holds of the decisions of %s: %w", artifactID, err)
	}
	held := map[[2]string]string{}
	for rows.Next() {
		var address, kind, value string
		var asserted bool
		if err := rows.Scan(&address, &kind, &value, &asserted); err != nil {
			rows.Close()
			return fmt.Errorf("scan a server attribute of a decision of %s: %w", artifactID, err)
		}
		if asserted {
			held[[2]string{address, kind}] = value
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the server attributes the store holds of the decisions of %s: %w", artifactID, err)
	}
	for index, decision := range decisions {
		want := map[string]string{}
		for at, name := range server {
			if value, stored := held[[2]string{addresses[index], kinds[at]}]; stored {
				want[name] = value
			}
		}
		r.repair(decision.node, decision.id, func(node *pmdoc.Node) bool {
			changed := false
			for _, name := range server {
				carried, present := node.Attrs.Block[name]
				if !present || carried == nil {
					continue
				}
				stored, holds := want[name]
				switch {
				case !holds:
					delete(node.Attrs.Block, name)
					changed = true
				case carried != stored:
					node.Attrs.Block[name] = stored
					changed = true
				}
			}
			return changed
		})
	}
	return nil
}
