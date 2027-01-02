package refs

import (
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareNodeKind(graphstore.KindRequirement, resolvedKind(loadConversationNodes).withAccess(storeSourceReadable(graphstore.KindRequirement)))

var _ = declareNodeKind(graphstore.KindCheck, resolvedKind(loadConversationNodes).withAccess(storeSourceReadable(graphstore.KindCheck)))

func loadConversationNodes(read *nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	args := []any{kind, ids, graphstore.StateGone, VisibilityArg(read.who)}
	readable, err := heldAccess(&args, read.who, kind, "held.id", false)
	if err != nil {
		return err
	}
	load := read.queue(kind, `
		select id, made_by, made_at, state, visibility, project_key, `+FindingTextSQL("held")+`, placed.to_id
		from graph_nodes held
		left join lateral (
			select newest.to_id from (
				`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = held.kind and t.from_id = held.id and t.kind = '`+graphstore.TupleOfIssue+`'
					and t.to_kind = '`+graphstore.KindIssue+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`
			) newest
			where newest.asserted
			order by newest.to_id
			limit 1
		) placed on true
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleKindRow(kind, "held", "$4")+readable, args, func(row pgx.CollectableRow) error {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		var project *string
		var text string
		if err := row.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &text, &node.IssueKey); err != nil {
			return fmt.Errorf("scan %s node: %w", kind, err)
		}
		node.Ref = StoreRef(kind, node.ID)
		if project != nil {
			node.Project = *project
		}
		node.Parent = issueParent(node.IssueKey)
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{kind, node.ID}] = resolvedNode{GraphNode: node, text: text}
		return nil
	})
	load.identity = rowIs(kind, `node_id, _, _, _, _, node_project`)
	return nil
}
