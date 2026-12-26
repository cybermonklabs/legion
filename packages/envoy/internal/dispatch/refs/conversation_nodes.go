package refs

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareNodeKind(graphstore.KindRequirement, resolvedKind(loadConversationNodes))
var _ = declareNodeKind(graphstore.KindCheck, resolvedKind(loadConversationNodes))

func conversationIssueSQL(kind, id string) string {
	return `(select owner.to_id from (` + CurrentFarEndSQL(kind, id, graphstore.TupleOfIssue) + `) owner where owner.to_kind='issue')`
}

func loadConversationNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, `select held.id, held.made_by, held.made_at, held.state, held.visibility,
		coalesce(held.project_key,''), `+conversationIssueSQL(`held.kind`, `held.id`)+`,
		coalesce(heads.last_transaction_id::text,''), `+StandingTextSQL(`held`, `$4`)+`,
		parent.to_kind,parent.to_id, array(select related.to_kind || '/' || related.to_id from (
			`+graphstore.CurrentTupleRead(`t.to_kind,t.to_id`, `t.to_kind,t.to_id,t.asserted`,
		`t.from_kind=held.kind and t.from_id=held.id and t.kind='serves'`)+`
		) related where related.asserted order by related.to_kind,related.to_id)
	from graph_nodes held left join graph_node_heads heads on heads.kind=held.kind and heads.id=held.id
	left join lateral (`+CurrentFarEndSQL(`held.kind`, `held.id`, graphstore.TuplePartOf)+`) parent on true
	where `+heldNodesWhere(kind), kind, ids, graphstore.StateGone, VisibilityArg(who))
	if err != nil {
		return err
	}
	var loaded []resolvedNode
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		var body string
		var pKind, pID *string
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &node.Project,
			&node.IssueKey, &node.Revision, &body, &pKind, &pID, &node.Serves); err != nil {
			rows.Close()
			return err
		}
		node.Ref = StoreRef(kind, node.ID)
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			rows.Close()
			return err
		}
		if pKind != nil && pID != nil {
			node.Parent = &model.NodeParent{Kind: *pKind, ID: *pID, Ref: conversationReference(*pKind, *pID)}
		}
		for index, held := range node.Serves {
			toKind, toID, _ := strings.Cut(held, "/")
			node.Serves[index] = conversationReference(toKind, toID)
		}
		loaded = append(loaded, resolvedNode{GraphNode: node, text: body})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, node := range loaded {
		if node.Parent != nil {
			present, err := graphstore.ConversationSourcePresent(ctx, q, node.Parent.Kind, node.Parent.ID)
			if err != nil {
				return err
			}
			if !present {
				node.Parent.Removed = true
			} else if parent, visible, err := Node(ctx, q, who, node.Parent.Kind, node.Parent.ID, true); err != nil {
				return err
			} else if visible {
				node.Parent.Ref, node.Parent.NamedDocument = parent.Ref, parent.NamedDocument
			} else {
				node.Parent = nil
			}
		}
		nodes[[2]string{node.Kind, node.ID}] = node
	}
	return nil
}

func conversationReference(kind, id string) string {
	if kind == BlockNodeKind {
		owner, block, ok := strings.Cut(id, "#")
		if ok {
			return BlockRef("dispatch://"+owner, block)
		}
	}
	return StoreRef(kind, id)
}
