package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type referencedByBlockHolder struct{ document, refKey, blockID string }

func (h referencedByBlockHolder) String() string {
	return h.document + " (" + h.refKey + ", block " + h.blockID + ")"
}

func requireReferencedByBlockMainHolders(t *testing.T, q BatchQueryer, reader referencedByReader, query ReferencedByQuery) {
	t.Helper()
	ctx := context.Background()
	read := Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue}
	rows, err := readEdgeRows(ctx, q, reader.who, read)
	if err != nil {
		t.Fatalf("read the edge rows of %s's whole list for %s: %v", query.Issue, reader.name, err)
	}
	var batch []string
	included := map[string]bool{}
	include := func(kind, id string) {
		if kind == BlockNodeKind && !included[id] {
			included[id] = true
			batch = append(batch, id)
		}
	}
	for _, row := range rows {
		include(row.otherKind, row.otherID)
	}
	for _, row := range rows {
		if row.atBlock != nil {
			include(blockKindAt(read.Kind), *row.atBlock)
		}
	}
	if len(batch) == 0 {
		return
	}
	mains := map[[2]string]resolvedNode{}
	if err := main2847aebbBlocks(ctx, q, refstest.Main2847aebbClosure(t), reader.who, batch, mains); err != nil {
		t.Fatalf("load the blocks %q of %s's whole list through main 2847aebb64af's block loader for %s: %v", batch, query.Issue, reader.name, err)
	}
	eligible := referencedByEligibleBlockHolders(t, q, reader.who, batch)
	lookup := fmt.Sprintf("the one block %q, so every document that holds its node id answers", batch[0])
	if len(batch) > 1 {
		lookup = fmt.Sprintf("the %d blocks %q, so only a document whose ref_key one of them names answers", len(batch), batch)
	}
	for _, id := range batch {
		holders := eligible[id]
		node, named := mains[[2]string{BlockNodeKind, id}]
		if !named {
			if len(holders) > 0 {
				t.Errorf("%s's whole list of %s looks up %s; main 2847aebb64af's block loader names no document for block %s, while these hold it for this reader under main's rule: %v",
					reader.name, query.Issue, lookup, id, holders)
			}
			continue
		}
		document := ""
		if node.Parent != nil {
			document = node.Parent.ID
		}
		picked := slices.ContainsFunc(holders, func(holder referencedByBlockHolder) bool {
			return holder.document == document && holder.blockID == node.BlockID
		})
		switch {
		case !picked:
			t.Errorf("%s's whole list of %s looks up %s; main 2847aebb64af's block loader names document %q, block %s (%s) for block %s, which is none of those that hold it for this reader under main's rule: %v",
				reader.name, query.Issue, lookup, document, node.BlockID, node.Ref, id, holders)
		case len(holders) > 1:
			t.Logf("%s's whole list of %s looks up %s; main 2847aebb64af's block loader names document %s, block %s (%s) for block %s, of those that hold it for this reader under main's rule: %v",
				reader.name, query.Issue, lookup, document, node.BlockID, node.Ref, id, holders)
		}
	}
}

func referencedByEligibleBlockHolders(t *testing.T, q store.Queryer, who model.Actor, batch []string) map[string][]referencedByBlockHolder {
	t.Helper()
	rows, err := q.Query(context.Background(), referencedByMainBlockHolders, batch, len(batch) == 1)
	if err != nil {
		t.Fatalf("read the documents that hold the blocks %q: %v", batch, err)
	}
	defer rows.Close()
	eligible := map[string][]referencedByBlockHolder{}
	for rows.Next() {
		var nodeID string
		var holder referencedByBlockHolder
		var visibility *string
		var madeBy []byte
		if err := rows.Scan(&nodeID, &holder.document, &holder.refKey, &holder.blockID, &visibility, &madeBy); err != nil {
			t.Fatalf("scan a document that holds one of the blocks %q: %v", batch, err)
		}
		if visibility != nil && *visibility == graphstore.VisibilityAuthor {
			var maker model.Actor
			if madeBy != nil {
				if err := json.Unmarshal(madeBy, &maker); err != nil {
					t.Fatalf("decode the maker %s of block %s: %v", madeBy, nodeID, err)
				}
			}
			if !graphstore.SameAuthor(maker, who) {
				continue
			}
		}
		eligible[nodeID] = append(eligible[nodeID], holder)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents that hold the blocks %q: %v", batch, err)
	}
	return eligible
}

const referencedByMainBlockHolders = `
	select d.node_id, d.artifact_id::text, coalesce(a.ref_key, ''), d.block_id, stored.visibility, stored.made_by
	from document_blocks d
	join artifacts a on a.id = d.artifact_id
	left join graph_nodes stored on stored.kind = 'block' and stored.id = d.node_id
	where d.node_id = any($1::text[])
	  and ($2::boolean or a.ref_key = any(array(select split_part(looked_up, '#', 1) from unnest($1::text[]) looked_up)))
	  and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.artifact_id and deletion.deleted_at is not null)
	order by d.node_id, d.artifact_id, d.block_id`
