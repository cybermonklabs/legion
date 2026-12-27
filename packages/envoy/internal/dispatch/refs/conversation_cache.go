package refs

import (
	"context"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ConversationReader retains only the immutable part of a projection. A fresh
// owner and revision scan is mandatory, including the requirements of checks.
// Parent posts, plan tasks, evidence and CI decisions are never served from it.
type ConversationReader struct {
	mu    sync.Mutex
	bytes int
	views map[projectionKey]heldProjection
}

type projectionKey struct{ issue, kind, credential, viewer string }

type heldProjection struct {
	stamp projectionVersion
	nodes []ConversationProjectionNode
	bytes int
}

const projectionBytes = 8 << 20

type projectionVersion struct{ snapshot, facts string }

const projectionSnapshotSQL = `pg_postmaster_start_time()::text || '/' || pg_current_snapshot()::text`

var projectionMembersSQL = `with members as (` + graphstore.CurrentTupleRead(
	`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
	`t.to_kind='issue' and t.to_id=$1 and t.kind='of_issue' and t.from_kind in ('requirement','check')
	 and (t.from_kind='requirement' or t.from_kind=$2)`) + `)`

var projectionVisibleSQL = `bool_and(n.project_key is not null and ` + access.ProjectClause("n.project_key", "$3") + `)`

// A compatibility write can append a tuple without updating the head. Check
// every member's immutable tuple identities after a commit, including earlier
// sequence numbers that committed late. In the same snapshot we still check
// membership and grants, but need not collect the same tuples again.
func projectionStamp(ctx context.Context, q store.Queryer, issue, kind string, viewer []byte, prior projectionVersion) (projectionVersion, int, error) {
	var count int
	if prior.facts != "" {
		var valid bool
		err := q.QueryRow(ctx, projectionMembersSQL+`
			select coalesce(`+projectionVisibleSQL+`,false) and `+projectionSnapshotSQL+`=$4,
			       count(*) filter (where m.from_kind=$2 and n.state<>'gone')
			from members m
			left join graph_nodes n on n.kind=m.from_kind and n.id=m.from_id
			where m.asserted`, issue, kind, viewer, prior.snapshot).Scan(&valid, &count)
		if err != nil || valid {
			return prior, count, err
		}
	}
	var stamp projectionVersion
	err := q.QueryRow(ctx, projectionMembersSQL+`
		select case when count(*)=count(h.last_transaction_id) and `+projectionVisibleSQL+`
			then string_agg(row(m.from_kind,m.from_id,h.last_transaction_id,n.xmin,array(
				select t.seq from graph_tuples t
				where t.from_kind=m.from_kind and t.from_id=m.from_id order by t.seq
			))::text, '' order by m.from_kind,m.from_id collate "C")
			else '' end, count(*) filter (where m.from_kind=$2 and n.state<>'gone'), `+projectionSnapshotSQL+`
		from members m
		left join graph_nodes n on n.kind=m.from_kind and n.id=m.from_id
		left join graph_node_heads h on h.kind=m.from_kind and h.id=m.from_id
		where m.asserted`, issue, kind, viewer).Scan(&stamp.facts, &count, &stamp.snapshot)
	return stamp, count, err
}

func (c *ConversationReader) Projection(ctx context.Context, q store.Queryer, who model.Actor, issue, kind string) ([]ConversationProjectionNode, error) {
	if who.Viewer == nil {
		return nil, nil
	}
	if _, committed := q.(*store.Pool); !committed {
		nodes, err := readConversationProjection(ctx, q, who, issue, kind)
		if err != nil {
			return nil, err
		}
		return resolveProjection(ctx, q, who, nodes)
	}
	viewer := access.VisibilityArgument(*who.Viewer)
	credential, _ := graphstore.ActingCredentialBytes(who)
	key := projectionKey{issue, kind, string(credential), string(viewer)}
	c.mu.Lock()
	prior := c.views[key]
	c.mu.Unlock()
	stamp, count, err := projectionStamp(ctx, q, issue, kind, viewer, prior.stamp)
	if err != nil {
		return nil, err
	}
	var nodes []ConversationProjectionNode
	if stamp.facts != "" && prior.stamp.facts == stamp.facts {
		if prior.stamp.snapshot != stamp.snapshot {
			prior.bytes += len(stamp.snapshot) - len(prior.stamp.snapshot)
			if prior.bytes <= projectionBytes {
				prior.stamp = stamp
				c.keep(key, prior)
			}
		}
		nodes = slices.Clone(prior.nodes)
	} else {
		nodes, err = readConversationProjection(ctx, q, who, issue, kind)
		if err != nil || len(nodes) == 0 {
			return nodes, err
		}
		if size := projectionSize(key, stamp.facts, nodes); count == len(nodes) && size > 0 && size+len(stamp.snapshot) <= projectionBytes {
			// Do not associate a projection with an earlier or later revision.
			current, _, err := projectionStamp(ctx, q, issue, kind, viewer, stamp)
			if err != nil {
				return nil, err
			}
			if current == stamp {
				c.keep(key, heldProjection{stamp, slices.Clone(nodes), size + len(stamp.snapshot)})
			}
		}
	}
	return resolveProjection(ctx, q, who, nodes)
}

func resolveProjection(ctx context.Context, q store.Queryer, who model.Actor, nodes []ConversationProjectionNode) ([]ConversationProjectionNode, error) {
	// Never share a resolved parent, including its removed flag, between reads.
	if err := resolveConversationParents(ctx, q, who.Reader(), nodes, func(node *ConversationProjectionNode) *model.GraphNode { return &node.GraphNode }); err != nil {
		return nil, err
	}
	return nodes, nil
}

func projectionSize(key projectionKey, stamp string, nodes []ConversationProjectionNode) int {
	if stamp == "" {
		return 0
	}
	size := len(key.issue) + len(key.credential) + len(key.viewer) + len(stamp)
	for i := range nodes {
		n := &nodes[i]
		// A standing parent can go stale without changing the child. A
		// cross-owner link can change without changing this issue's stamp.
		if n.Parent == nil || !postSource(n.Parent.Kind) || n.external || n.Revision == "" {
			return 0
		}
		size += 1536 + len(n.Text) + len(n.ID) + len(n.Ref) + len(n.Parent.ID) + len(n.Parent.Ref)
		for field, value := range n.Fields {
			size += 96 + len(field) + len(value)
		}
		for _, requirement := range n.Requirements {
			size += 256 + len(requirement.ID) + len(requirement.Text)
		}
	}
	return size
}

func postSource(kind string) bool {
	return kind == graphstore.KindAsk || kind == graphstore.KindComment || kind == graphstore.KindMessage
}

func (c *ConversationReader) keep(key projectionKey, view heldProjection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bytes -= c.views[key].bytes
	if c.views == nil || c.bytes+view.bytes > projectionBytes {
		c.views, c.bytes = make(map[projectionKey]heldProjection), 0
	}
	c.views[key] = view
	c.bytes += view.bytes
}
