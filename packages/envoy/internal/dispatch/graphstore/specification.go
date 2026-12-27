package graphstore

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SpecQuery struct {
	Requirements []SpecNode
	Checks       []SpecNode
}

type SpecNode struct {
	Kind             string            `json:"kind"`
	ID               string            `json:"id"`
	Ref              string            `json:"ref"`
	State            string            `json:"state"`
	Revision         string            `json:"revision"`
	ParentKind       string            `json:"parent_kind"`
	ParentID         string            `json:"parent_id"`
	Rank             string            `json:"rank"`
	Text             string            `json:"text"`
	Fields           map[string]string `json:"fields"`
	Serves           []string          `json:"serves,omitempty"`
	ServedKeys       []NodeKey         `json:"-"`
	made, parentMade time.Time
}

// Values have a single current assertion per attribute. Relations instead
// retract independently for each far end. Restrict both to owned nodes before
// looking up parents, so another project's nodes never enter the ordering.
var currentSpecSQL = `with owned as materialized (` + CurrentTupleRead(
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

func ReadSpec(ctx context.Context, q store.Queryer, issue string) (SpecQuery, error) {
	rows, err := q.Query(ctx, currentSpecSQL, issue)
	if err != nil {
		return SpecQuery{}, err
	}
	defer rows.Close()
	var result SpecQuery
	var n *SpecNode
	for rows.Next() {
		var kind, id, state, revision, relation, target, value string
		var made time.Time
		var parentMade *time.Time
		var public bool
		if err := rows.Scan(&kind, &id, &state, &revision, &made, &public, &relation, &target, &value, &parentMade); err != nil {
			return SpecQuery{}, err
		}
		if !public {
			return SpecQuery{}, fmt.Errorf("the specification of %s contains a node outside its project's visibility", issue)
		}
		if n == nil || n.Kind != kind || n.ID != id {
			list := &result.Requirements
			if kind == KindCheck {
				list = &result.Checks
			}
			*list = append(*list, SpecNode{Kind: kind, ID: id, Ref: "dispatch://" + kind + "/" + id,
				State: state, Revision: revision, made: made, Fields: map[string]string{}})
			n = &(*list)[len(*list)-1]
		}
		switch {
		case target == KindValue:
			switch relation {
			case AttributeText:
				n.Text = value
			case AttributeRank:
				n.Rank = value
			default:
				if !IsBaseAttribute(relation) {
					n.Fields[relation] = value
				}
			}
		case relation == TuplePartOf:
			if n.ParentID != "" {
				return SpecQuery{}, fmt.Errorf("%s has multiple parents", n.Ref)
			}
			n.ParentKind, n.ParentID = target, value
			if parentMade != nil {
				n.parentMade = *parentMade
			}
		case relation == TupleServes:
			n.Serves = append(n.Serves, value)
			n.ServedKeys = append(n.ServedKeys, NodeKey{Kind: target, ID: value})
		}
	}
	if err := rows.Err(); err != nil {
		return SpecQuery{}, err
	}
	for _, list := range [][]SpecNode{result.Requirements, result.Checks} {
		for _, node := range list {
			if node.ParentID == "" || node.Rank == "" || node.Text == "" {
				return SpecQuery{}, fmt.Errorf("incomplete specification node %s", node.Ref)
			}
		}
	}
	slices.SortFunc(result.Requirements, func(a, b SpecNode) int {
		return cmp.Or(a.parentMade.Compare(b.parentMade), cmp.Compare(a.ParentID, b.ParentID),
			cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.ID, b.ID))
	})
	orderSpecChecks(result.Requirements, result.Checks)
	return result, nil
}

func orderSpecChecks(requirements, checks []SpecNode) {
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
	slices.SortFunc(checks, func(a, b SpecNode) int {
		return cmp.Or(cmp.Compare(first[a.ID], first[b.ID]), a.made.Compare(b.made), cmp.Compare(a.ID, b.ID))
	})
}
