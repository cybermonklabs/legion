package rows

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	StateOpen     = "open"
	StateAnswered = "answered"
	StateResolved = "resolved"
)

// AnswerValueKinds are the facts of an ask's node that hold a value of its answer, and
// AnswerRelationKinds those that name who gave it.
func AnswerValueKinds() []string {
	return []string{
		graphstore.TupleAnswerState, graphstore.TupleAnswer, graphstore.TupleSelected,
		graphstore.TupleAnsweredAt, graphstore.TupleAnswerAct, graphstore.TupleResolution,
	}
}

func AnswerRelationKinds() []string {
	return []string{graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy}
}

// AnswerKinds are the kinds of both, sorted.
func AnswerKinds() []string {
	kinds := append(AnswerValueKinds(), AnswerRelationKinds()...)
	slices.Sort(kinds)
	return kinds
}

// IssueIsOpen is the test that the issue of an ask, joined as i, is open, or that the ask has none.
const IssueIsOpen = `i.key is null or i.closed_at is null`

// RowOpenOf is the test of an open ask by its row alone.
func RowOpenOf(ask string) string { return ask + `.state = '` + StateOpen + `'` }

func nodeOpenOf(ask string) string { return NodeStateOf(ask) + ` = '` + StateOpen + `'` }

// OpenOf is the test of an open ask by its row and its node. The row comes first, since an index
// holds it and the node costs a read of the graph for each ask.
func OpenOf(ask string) string { return RowOpenOf(ask) + ` and ` + nodeOpenOf(ask) }

// RowAnswererOf is the person whom the answer in an ask's row names, or an empty text.
func RowAnswererOf(ask string) string {
	return `coalesce(user_threads_login(` + ask + `.answer->>'user'), '')`
}

func nodeAnswerTuplesIn(table, id string) string {
	return graphstore.CurrentTupleReadIn(table,
		`t.kind, t.to_kind, case when t.to_kind = '`+graphstore.KindValue+`' then '' else t.to_id end`,
		`t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = `+id+` and t.kind in (`+answerKindsList+`)`)
}

var answerKindsList = `'` + strings.Join(AnswerKinds(), `', '`) + `'`

func NodeAnswerColumn(ask string) string {
	return NodeAnswerColumnIn(`graph_tuples`, ask)
}

// NodeAnswerColumnIn is null in a read at a past time: the asks of that time name no node, and the
// facts of the present are not those of that time.
func NodeAnswerColumnIn(table, ask string) string {
	return `case when ` + ask + `.node_kind is not null then (
		select coalesce(json_agg(json_build_object('kind', f.kind, 'to_kind', f.to_kind, 'to_id', f.to_id)), '[]'::json)
		from (` + nodeAnswerTuplesIn(table, ask+`.id::text`) + `) f
		where f.asserted) end`
}

func nodeValueOf(ask, kind string) string {
	return `(select f.to_id from (` + graphstore.CurrentTupleRead(`t.kind`, `t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = `+ask+`.id::text and t.kind = '`+kind+
			`' and t.to_kind = '`+graphstore.KindValue+`'`) + `) f where f.asserted offset 0)`
}

func nodeRelationOf(ask, kind string) string {
	return `(select f.to_id from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = `+ask+`.id::text and t.kind = '`+kind+
			`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `) f where f.asserted limit 1 offset 0)`
}

// NodeStateOf takes the state of the row in a read at a past time, where the asks name no node and
// graph_tuples has no row: the row's stand-in holds the state of that time.
func NodeStateOf(ask string) string {
	return `case when ` + ask + `.node_kind is null then ` + ask + `.state else coalesce(` +
		nodeValueOf(ask, graphstore.TupleAnswerState) + `, '` + StateOpen + `') end`
}

func nodeAnswerTextOf(ask string) string {
	return `case when ` +
		nodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then ` +
		nodeValueOf(ask, graphstore.TupleAnswer) + ` end`
}

func nodeAnswererOf(ask string) string {
	return `case when ` +
		nodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then ` +
		nodeRelationOf(ask, graphstore.TupleAnsweredBy) + ` end`
}

func nodeAnsweredAtOf(ask string) string {
	return `(` + nodeAnsweredAtTextOf(ask) + `)::timestamptz`
}

func nodeAnsweredAtTextOf(ask string) string {
	return `case when ` +
		nodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then ` +
		nodeValueOf(ask, graphstore.TupleAnsweredAt) + ` end`
}

func firstAnsweredAtTextOf(ask string) string {
	answeredAt := func(alias string) string {
		return alias + `.from_kind = '` + graphstore.KindAsk + `' and ` + alias + `.from_id = ` + ask + `.id::text and ` +
			alias + `.kind = '` + graphstore.TupleAnsweredAt + `' and ` + alias + `.to_kind = '` + graphstore.KindValue + `'`
	}
	return `case when ` + nodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateAnswered + `' then (
		select f.to_id from graph_tuples f
		where ` + answeredAt("f") + ` and f.asserted
			and f.seq > coalesce((select max(r.seq) from graph_tuples r where ` + answeredAt("r") + ` and not r.asserted), 0)
		order by f.seq limit 1) end`
}

func NodeResolutionOf(ask string) string {
	return `case when ` +
		nodeValueOf(ask, graphstore.TupleAnswerState) + ` = '` + StateResolved + `' then (` +
		nodeValueOf(ask, graphstore.TupleResolution) + `)::jsonb end`
}

func heldOf(ask, value string) string {
	return `(select ` + value + ` from ask_answers held where held.ask_id = ` + ask + `.id)`
}

// AnswerOf is the answer that the graph holds of the ask, as one JSON object, and null for an ask
// that is not answered.
func AnswerOf(ask string) string { return heldOf(ask, `held.answer`) }

// HeldOf is the ask's answer and its resolution as the graph holds them, in one JSON object with a
// null for what the ask does not have.
func HeldOf(ask string) string {
	return heldOf(ask, `jsonb_build_object('answer', held.answer, 'resolution', held.resolution)`)
}

func answerWordsOf(ask string) string {
	return `case when ` + ask + `.state = '` + StateAnswered + `' then (
		select jsonb_build_object('text', max(f.to_id) filter (where f.kind = '` + graphstore.TupleAnswer + `'),
			'selected', (max(f.to_id) filter (where f.kind = '` + graphstore.TupleSelected + `'))::jsonb)
		from (` + graphstore.CurrentTupleRead(`t.kind`, `t.kind, t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = `+ask+`.id::text and t.kind in ('`+graphstore.TupleAnswer+`', '`+graphstore.TupleSelected+
			`') and t.to_kind = '`+graphstore.KindValue+`'`) + `) f
		where f.asserted) end`
}

// PastHeldOf is HeldOf in a read at a past time, and null in a read of the present. It stands beside
// NodeAnswerColumn, which gives no fact at a past time.
func PastHeldOf(ask string) string {
	return `case when ` + ask + `.node_kind is null then ` + HeldOf(ask) + ` end`
}

// withdrawnOf is the test that the close of its issue closed the ask.
func withdrawnOf(ask string) string {
	return ask + `.state = '` + StateResolved + `' and (` + NodeResolutionOf(ask) + `)->>'kind' = '` + model.AskResolutionWithdrawn + `'`
}

// RestorableOf is the test that a reopen of its issue opens the ask again: a withdrawn one whose
// document was not deleted.
func RestorableOf(ask string) string {
	return withdrawnOf(ask) + ` and not exists (
		select from artifact_deletions d
		where d.deleted_at is not null and d.artifact_id = coalesce(` + ask + `.block_artifact_id,
			case when ` + ask + `.kind = 'approval' then (` + ask + `.approval->>'artifact_id')::uuid end))`
}
