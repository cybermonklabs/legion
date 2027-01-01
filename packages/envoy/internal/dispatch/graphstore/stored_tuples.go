package graphstore

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const tupleInDocument = "in_document"

const storedTupleColumns = `from_kind, from_id, kind, to_kind, to_id, at, stored_who, source_event, legacy_source_seq, asserted`

const projectInRow = `tuple_rows.project`

var projectOfNode = store.NodeProjectSQL(`tuple_rows.from_kind`, `tuple_rows.from_id`)

func storedTuples(rows, project string) string {
	return `(
		with tuple_rows as (
			` + rows + `
		),
		tuple_causes as materialized (
			` + store.TupleCausesSQL("tuple_rows") + `
		)
		select tuple_rows.*,
		       case when ` + store.TupleWriterLeftOutSQL("tuple_rows", "tuple_causes", project) + ` then null else tuple_rows.who end as stored_who
		from tuple_rows
		where ` + readFromPlacement("tuple_rows") + ` is not true
	) stored`
}

func readFromPlacement(row string) string {
	return `(` + row + `.from_kind = '` + blockKind + `' and ` + row + `.asserted and ` + row + `.source_event <> ` + strconv.FormatInt(NoEvent, 10) + `
			and (` + row + `.kind = '` + tupleInDocument + `' and ` + row + `.to_kind = '` + KindArtifact + `'
			     or ` + row + `.kind = '` + AttributeState + `' and ` + row + `.to_kind = '` + KindValue + `' and ` + row + `.to_id = '` + StateLive + `')
			and (select case
			       when node.source_event < 0 and ` + markAttributes("node") + ` & ` + strconv.Itoa(markNew) + ` <> 0
			       then ` + markAttributes("node") + ` & ` + strconv.Itoa(markPlaced) + ` <> 0
			            and (` + row + `.kind = '` + AttributeState + `' or ` + row + `.at = node.made_at and ` + row + `.who = node.made_by)
			       when ` + row + `.source_event = (
			         select first.source_event from graph_tuples first
			         where first.from_kind = '` + blockKind + `' and first.from_id = ` + row + `.from_id and first.kind = '` + TuplePartOf + `' and first.to_kind <> '` + KindValue + `'
			         order by first.seq limit 1)
			       then ` + row + `.source_event = (
			         select placed.source_event from graph_tuples placed
			         where placed.seq = public.dispatch_block_live_placement(` + row + `.from_id))
			       else false end
			     from graph_nodes node where node.kind = ` + row + `.from_kind and node.id = ` + row + `.from_id))`
}
