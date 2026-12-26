package asks

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var ErrNodeAnswerUnreadable = errors.New("the node holds an answer that does not parse")

func IsAnswerKind(kind string) bool {
	switch kind {
	case graphstore.TupleAnswerState, graphstore.TupleAnswer, graphstore.TupleSelected,
		graphstore.TupleAnsweredAt, graphstore.TupleAnsweredBy, graphstore.TupleResolution:
		return true
	}
	return false
}

type NodeFact struct {
	Kind   string `json:"kind"`
	ToKind string `json:"to_kind"`
	ToID   string `json:"to_id"`
}

func ReadNodeAnswer(encoded []byte) (NodeAnswer, error) {
	if encoded == nil {
		return NodeAnswer{}, nil
	}
	var facts []NodeFact
	if err := json.Unmarshal(encoded, &facts); err != nil {
		return NodeAnswer{}, fmt.Errorf("the node's answer: %w", err)
	}
	node := NodeAnswer{Named: true}
	for _, fact := range facts {
		if err := node.Read(fact.Kind, fact.ToID); err != nil {
			return NodeAnswer{}, err
		}
	}
	return node, nil
}

func ReadAnswer(askID, state string, answer, nodeAnswer []byte) (model.Ask, error) {
	ask := model.Ask{ID: askID, State: state}
	if len(answer) > 0 {
		ask.Answer = new(model.AskAnswer)
		if err := json.Unmarshal(answer, ask.Answer); err != nil {
			return model.Ask{}, fmt.Errorf("decode the answer of ask %s: %w", askID, err)
		}
	}
	node, err := ReadNodeAnswer(nodeAnswer)
	if err != nil {
		return model.Ask{}, fmt.Errorf("read ask %s: %w", askID, err)
	}
	node.ApplyTo(&ask)
	return ask, nil
}

func NodeAnswerColumn(ask string) string {
	return NodeAnswerColumnIn(`graph_tuples`, ask)
}

func NodeAnswerColumnIn(table, ask string) string {
	return `case when ` + ask + `.node_kind is not null then (
		select coalesce(json_agg(json_build_object('kind', f.kind, 'to_kind', f.to_kind, 'to_id', f.to_id)), '[]'::json)
		from (` + NodeAnswerTuplesIn(table, ask+`.id::text`) + `) f
		where f.asserted) end`
}

const NodeValueBeforeAsk = `(select f.to_id from (` + graphstore.CurrentTupleDistinct + `t.kind` +
	graphstore.CurrentTupleColumns + `t.to_id, t.asserted` + graphstore.CurrentTupleFrom + `graph_tuples` +
	graphstore.CurrentTupleWhere + `t.from_kind = '` + graphstore.KindAsk + `' and t.from_id = `
const NodeValueBeforeKind = `.id::text and t.kind = '`
const NodeValueAfterKind = `' and t.to_kind = '` + graphstore.KindValue + `'` +
	graphstore.CurrentTupleOrder + `t.kind` + graphstore.CurrentTupleNewest + `) f where f.asserted offset 0)`

func NodeValueOf(ask, kind string) string {
	return NodeValueBeforeAsk + ask + NodeValueBeforeKind + kind + NodeValueAfterKind
}

func NodeRelationOf(ask, kind string) string {
	return `(select f.to_id from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = `+ask+`.id::text and t.kind = '`+kind+
			`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `) f where f.asserted limit 1 offset 0)`
}

const NodeStatePrefix = `case when `
const NodeStateBeforeRow = `.node_kind is null then `
const NodeStateBeforeValue = `.state else coalesce(`
const NodeStateAfterValue = `, '` + StateOpen + `') end`

// AliasedNodeState is NodeStateOf for an ask named a.
const AliasedNodeState = NodeStatePrefix + `a` + NodeStateBeforeRow + `a` + NodeStateBeforeValue +
	NodeValueBeforeAsk + `a` + NodeValueBeforeKind + graphstore.TupleAnswerState + NodeValueAfterKind + NodeStateAfterValue

func NodeStateOf(ask string) string {
	return NodeStatePrefix + ask + NodeStateBeforeRow + ask + NodeStateBeforeValue +
		NodeValueOf(ask, graphstore.TupleAnswerState) + NodeStateAfterValue
}

func NodeAnswerTextOf(ask string) string {
	return `case when ` + ask + `.node_kind is null then ` + ask + `.answer->>'text' when ` +
		NodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then ` +
		NodeValueOf(ask, graphstore.TupleAnswer) + ` end`
}

func NodeAnswererOf(ask string) string {
	return `case when ` + ask + `.node_kind is null then ` + ask + `.answer->>'user' when ` +
		NodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then ` +
		NodeRelationOf(ask, graphstore.TupleAnsweredBy) + ` end`
}

func NodeAnsweredAtOf(ask string) string {
	return `(` + NodeAnsweredAtTextOf(ask) + `)::timestamptz`
}

func NodeAnsweredAtTextOf(ask string) string {
	return `case when ` + ask + `.node_kind is null then ` + ask + `.answer->>'at' when ` +
		NodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then ` +
		NodeValueOf(ask, graphstore.TupleAnsweredAt) + ` end`
}

func NodeResolutionOf(ask string) string {
	return `case when ` + ask + `.node_kind is null then ` + ask + `.resolution when ` +
		NodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateResolved + `' then (` +
		NodeValueOf(ask, graphstore.TupleResolution) + `)::jsonb end`
}

func NodeAnswerJSONOf(ask string) string {
	return `case when ` + ask + `.node_kind is null then ` + ask + `.answer when ` +
		NodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then jsonb_build_object(
			'user', ` + NodeRelationOf(ask, graphstore.TupleAnsweredBy) + `,
			'selected', coalesce((` + NodeValueOf(ask, graphstore.TupleSelected) + `)::jsonb, '[]'::jsonb),
			'text', ` + NodeValueOf(ask, graphstore.TupleAnswer) + `,
			'at', ` + NodeValueOf(ask, graphstore.TupleAnsweredAt) + `) end`
}
