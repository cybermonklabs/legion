package issuetree

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func conversationNodeSeenAt(alias, actorParam, viewerParam string) string {
	return refs.VisibleRow(alias, actorParam) + ` and ` + access.ProjectClause(alias+`.project_key`, viewerParam)
}

var servingChecksSQL = `
	select served.to_id, n.id, below.key, coalesce(placed.kind, ''), coalesce(placed.id, ''),
		coalesce(case when placed.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `') then exists (
			select from graph_nodes above where above.kind = placed.kind and above.id = placed.id
			  and ` + conversationNodeSeenAt("above", "$2", "$3") + `)
		else ` + visibleTreePosition("placed", "below.key", "$2", "$3") + ` end, false),
		statements.held
	from (
		` + graphstore.CurrentTupleRead(`t.from_id, t.to_id`, `t.from_id, t.to_id, t.asserted`,
	`t.kind = '`+graphstore.TupleServes+`' and t.to_kind = '`+graphstore.KindRequirement+`'
			and t.to_id = any($1::text[]) and t.from_kind = '`+graphstore.KindCheck+`'`) + `
	) served
	join graph_nodes n on n.kind = '` + graphstore.KindCheck + `' and n.id = served.from_id
		and n.state <> '` + graphstore.StateGone + `'
	cross join lateral (
		select o.to_id as key from graph_tuples o
		where o.from_kind = '` + graphstore.KindCheck + `' and o.from_id = n.id and o.kind = '` + graphstore.TupleOfIssue + `'
		  and o.to_kind = '` + graphstore.KindIssue + `' and o.asserted
		order by o.seq desc limit 1
	) below
	left join lateral (` + ConversationParentSQL("n.kind", "n.id") + `) placed on true
	left join lateral (
		select jsonb_agg(jsonb_build_object('id', rq.id, 'text', coalesce(words.text, ` + refs.StandingTextSQL("rq", "$2") + `, ''),
			'author', rq.made_by) order by s.seq) as held
		from (
			` + graphstore.CurrentTupleRead(`t.to_id`, `t.to_id, t.seq, t.asserted`,
	`t.from_kind = '`+graphstore.KindCheck+`' and t.from_id = n.id and t.kind = '`+graphstore.TupleServes+`'
				and t.to_kind = '`+graphstore.KindRequirement+`'`) + `
		) s
		join graph_nodes rq on rq.kind = '` + graphstore.KindRequirement + `' and rq.id = s.to_id
		left join lateral (
			select case when pv.asserted then pv.to_id end as text from graph_tuples pv
			where pv.from_kind = rq.kind and pv.from_id = rq.id and pv.kind = '` + graphstore.AttributeText + `'
			  and pv.to_kind = '` + graphstore.KindValue + `'
			order by pv.seq desc limit 1
		) words on true
		where s.asserted and ` + conversationNodeSeenAt("rq", "$2", "$3") + `
	) statements on true
	where served.asserted and ` + conversationNodeSeen("n") + `
	  and below.key <> $4 and below.key in ` + refs.VisibleIssuesUnder("$4", "$2", "$3") + `
	order by n.made_at, n.id, served.to_id`

type servingCheckRow struct {
	requirement, check, issue string
	placedKind, placedID      string
	placedSeen                bool
	statements                []byte
}

type servedStatementRow struct {
	ID     string          `json:"id"`
	Text   string          `json:"text"`
	Author json.RawMessage `json:"author"`
}

func (row servingCheckRow) parent() string {
	if address := ConversationAddress(row.issue, row.placedKind, row.placedID); row.placedSeen && address != "" {
		return address
	}
	return ConversationAddress(row.issue, graphstore.KindIssue, row.issue)
}

func (row servingCheckRow) served(project ConversationProjection) ([]displaymodel.IssueTreeServedStatement, error) {
	statements := []displaymodel.IssueTreeServedStatement{}
	if len(row.statements) == 0 {
		return statements, nil
	}
	var held []servedStatementRow
	if err := json.Unmarshal(row.statements, &held); err != nil {
		return nil, fmt.Errorf("decode the statements check %s serves: %w", row.check, err)
	}
	for _, statement := range held {
		who, err := conversationActor(statement.Author)
		if err != nil {
			return nil, fmt.Errorf("decode the author of requirement %s: %w", statement.ID, err)
		}
		statements = append(statements, displaymodel.IssueTreeServedStatement{
			Address: ConversationAddress(row.issue, graphstore.KindRequirement, statement.ID), Text: project(who, statement.Text),
		})
	}
	return statements, nil
}

// AddServingChecks gives each requirement of nodes the checks of the issues below this one that
// serve it, in the order they were made: one read for the whole page, and none where it holds no
// requirement. It leaves out a check that is gone, one this reader may not see and one of an issue
// this reader may not see, and names on each check the requirements it serves that this reader sees,
// with their words, and the node it stands under, or its issue where this reader may not see that
// node.
func (s *StoreSource) AddServingChecks(ctx context.Context, nodes []displaymodel.IssueTreeNode, project ConversationProjection) error {
	at := map[string][]int{}
	var ids []string
	for index := range nodes {
		node := &nodes[index]
		if node.Kind != graphstore.KindRequirement {
			continue
		}
		if _, held := at[node.ID]; !held {
			ids = append(ids, node.ID)
		}
		at[node.ID] = append(at[node.ID], index)
	}
	if len(ids) == 0 {
		return nil
	}
	served, err := s.servingChecks(ctx, ids)
	if err != nil {
		return err
	}
	if len(served) == 0 {
		return nil
	}
	var listed []conversationRow
	var statements [][]displaymodel.IssueTreeServedStatement
	where := map[string]int{}
	for _, row := range served {
		if _, held := where[row.check]; held {
			continue
		}
		named, err := row.served(project)
		if err != nil {
			return err
		}
		where[row.check] = len(listed)
		listed = append(listed, conversationRow{kind: graphstore.KindCheck, id: row.check,
			aboveKind: graphstore.KindIssue, aboveID: row.issue})
		statements = append(statements, named)
	}
	encoded, err := s.conversationNodes(ctx, listed, project)
	if err != nil {
		return err
	}
	for _, row := range served {
		node := encoded[where[row.check]]
		item := displaymodel.IssueTreeServingCheck{
			Address: ConversationAddress(row.issue, node.Kind, node.ID), Issue: row.issue, Parent: row.parent(),
			Text: node.Text, Author: node.Author, MadeAt: node.MadeAt, State: node.State,
			Revision: node.Revision, Serves: node.Serves, Attributes: node.Attributes,
		}
		if item.Serves == nil {
			item.Serves = []string{}
		}
		for _, index := range at[row.requirement] {
			item.Statements = slices.Clone(statements[where[row.check]])
			nodes[index].DescendantChecks = append(nodes[index].DescendantChecks, item)
		}
	}
	return nil
}

func (s *StoreSource) servingChecks(ctx context.Context, ids []string) ([]servingCheckRow, error) {
	rows, err := s.q.Query(ctx, servingChecksSQL, ids, s.actor, s.viewer, s.issue)
	if err != nil {
		return nil, fmt.Errorf("read the checks below %s that serve its requirements: %w", s.issue, err)
	}
	defer rows.Close()
	var served []servingCheckRow
	for rows.Next() {
		var row servingCheckRow
		if err := rows.Scan(&row.requirement, &row.check, &row.issue, &row.placedKind, &row.placedID, &row.placedSeen,
			&row.statements); err != nil {
			return nil, fmt.Errorf("read a check below %s that serves one of its requirements: %w", s.issue, err)
		}
		served = append(served, row)
	}
	return served, rows.Err()
}
