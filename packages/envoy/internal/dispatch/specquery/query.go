// Package specquery builds the issue's approval record from the graph. The
// caller authorizes the issue and resolves any source words for its viewer.
package specquery

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Query struct {
	Requirements []Node
	Checks       []Node
}

type Node struct {
	Kind, ID, Ref, State, Revision string
	ParentKind, ParentID          string
	Rank, Text                    string
	Fields                        map[string]string
	Serves                        []string
	made, parentMade              time.Time
}

// Values have a single current assertion per attribute. Relations instead
// retract independently for each far end. Restrict both to owned nodes before
// looking up parents, so another project's nodes never enter the ordering.
var current = `with owned as materialized (` + graphstore.CurrentTupleRead(
	`t.from_kind,t.from_id`, `t.from_kind,t.from_id,t.asserted`,
	`t.to_kind='issue' and t.to_id=$1 and t.kind='of_issue' and t.from_kind in ('requirement','check')`) + `),
	members as materialized (
		select n.kind,n.id,n.made_at,n.state,n.visibility,n.project_key=i.project_key as same_project,
		       coalesce(h.last_transaction_id::text,'') as revision
		from owned o join issues i on i.key=$1
		join graph_nodes n on n.kind=o.from_kind and n.id=o.from_id
		left join graph_node_heads h on h.kind=n.kind and h.id=n.id
		where o.asserted and n.state in ('settled','proposed')
	), facts as materialized (
		select distinct on (t.from_kind,t.from_id,t.kind,t.to_kind,case when t.to_kind='value' then '' else t.to_id end)
		       t.from_kind,t.from_id,t.kind,t.to_kind,t.to_id,t.asserted
		from members m join graph_tuples t on t.from_kind=m.kind and t.from_id=m.id
		where t.to_kind='value' or t.kind in ('part_of','serves')
		order by t.from_kind,t.from_id,t.kind,t.to_kind,case when t.to_kind='value' then '' else t.to_id end,t.seq desc
	)
	select m.kind,m.id,m.state,m.revision,m.made_at,m.visibility='project' and coalesce(m.same_project,false),
	       coalesce(f.kind,''),coalesce(f.to_kind,''),coalesce(f.to_id,''),p.made_at
	from members m
	left join facts f on f.from_kind=m.kind and f.from_id=m.id and f.asserted
	left join graph_nodes p on f.kind='part_of' and p.kind=f.to_kind and p.id=f.to_id
	order by m.kind,m.id,f.kind,f.to_id collate "C"`

func Read(ctx context.Context, q store.Queryer, issue string) (Query, error) {
	rows, err := q.Query(ctx, current, issue)
	if err != nil {
		return Query{}, err
	}
	defer rows.Close()
	var result Query
	var n *Node
	for rows.Next() {
		var kind, id, state, revision, relation, target, value string
		var made time.Time
		var parentMade *time.Time
		var public bool
		if err := rows.Scan(&kind, &id, &state, &revision, &made, &public, &relation, &target, &value, &parentMade); err != nil {
			return Query{}, err
		}
		if !public {
			return Query{}, fmt.Errorf("the specification of %s contains a node outside its project's visibility", issue)
		}
		if n == nil || n.Kind != kind || n.ID != id {
			list := &result.Requirements
			if kind == graphstore.KindCheck {
				list = &result.Checks
			}
			*list = append(*list, Node{Kind: kind, ID: id, Ref: "dispatch://" + kind + "/" + id,
				State: state, Revision: revision, made: made, Fields: map[string]string{}})
			n = &(*list)[len(*list)-1]
		}
		switch {
		case target == graphstore.KindValue:
			switch relation {
			case graphstore.AttributeText:
				n.Text = value
			case graphstore.AttributeRank:
				n.Rank = value
			default:
				if !graphstore.IsBaseAttribute(relation) {
					n.Fields[relation] = value
				}
			}
		case relation == graphstore.TuplePartOf:
			if n.ParentID != "" {
				return Query{}, fmt.Errorf("%s has multiple parents", n.Ref)
			}
			n.ParentKind, n.ParentID = target, value
			if parentMade != nil {
				n.parentMade = *parentMade
			}
		case relation == graphstore.TupleServes:
			n.Serves = append(n.Serves, value)
		}
	}
	if err := rows.Err(); err != nil {
		return Query{}, err
	}
	for _, list := range [][]Node{result.Requirements, result.Checks} {
		for _, node := range list {
			if node.ParentID == "" || node.Rank == "" || node.Text == "" {
				return Query{}, fmt.Errorf("incomplete specification node %s", node.Ref)
			}
		}
	}
	slices.SortFunc(result.Requirements, func(a, b Node) int {
		return cmp.Or(a.parentMade.Compare(b.parentMade), cmp.Compare(a.ParentID, b.ParentID),
			cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.ID, b.ID))
	})
	orderChecks(result.Requirements, result.Checks)
	return result, nil
}

func orderChecks(requirements, checks []Node) {
	positions := make(map[string]int, len(requirements))
	for i, r := range requirements {
		positions[r.ID] = i
	}
	first := make(map[string]int, len(checks))
	for _, c := range checks {
		position := len(requirements)
		for _, id := range c.Serves {
			if p, exists := positions[id]; exists {
				position = min(position, p)
			}
		}
		first[c.ID] = position
	}
	slices.SortFunc(checks, func(a, b Node) int {
		return cmp.Or(cmp.Compare(first[a.ID], first[b.ID]), a.made.Compare(b.made), cmp.Compare(a.ID, b.ID))
	})
}
