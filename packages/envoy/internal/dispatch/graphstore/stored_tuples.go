package graphstore

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const tupleInDocument = "in_document"

const storedTupleColumns = `from_kind, from_id, kind, to_kind, to_id, at, stored_who, source_event, legacy_source_seq, asserted`

const projectInRow = `tuple_rows.project`

const projectOfNode = `node.project_key`

func storedTuples(rows, project string) string {
	wanted := `tuple_rows.source_event <> ` + strconv.FormatInt(NoEvent, 10)
	if project == projectInRow {
		wanted = placementAnswersFor("tuple_rows")
	}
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
		left join lateral (
			select node.project_key, node.source_event, node.made_at, node.made_by from graph_nodes node
			where node.kind = tuple_rows.from_kind and node.id = tuple_rows.from_id and ` + wanted + `
			offset 0
		) node on true
		where ` + readFromPlacement("tuple_rows", "node") + ` is not true
	) stored`
}

func placementAnswersFor(row string) string {
	return `(` + row + `.from_kind = '` + blockKind + `' and ` + row + `.asserted and ` + row + `.source_event <> ` + strconv.FormatInt(NoEvent, 10) + `
			and (` + row + `.kind = '` + tupleInDocument + `' and ` + row + `.to_kind = '` + KindArtifact + `' and ` + row + `.to_id = split_part(` + row + `.from_id, '#', 1)
			     or ` + row + `.kind = '` + AttributeState + `' and ` + row + `.to_kind = '` + KindValue + `' and ` + row + `.to_id = '` + StateLive + `'))`
}

func readFromPlacement(row, node string) string {
	return `(` + placementAnswersFor(row) + ` and case
			when ` + node + `.source_event is null then false
			when ` + node + `.source_event < 0 and ` + markAttributes(node) + ` & ` + strconv.Itoa(markNew) + ` <> 0
			then ` + markAttributes(node) + ` & ` + strconv.Itoa(markPlaced) + ` <> 0
			     and (` + row + `.kind = '` + AttributeState + `' or ` + row + `.at = ` + node + `.made_at and ` + row + `.who = ` + node + `.made_by)
			when ` + row + `.source_event = (
				select first.source_event from graph_tuples first
				where first.from_kind = '` + blockKind + `' and first.from_id = ` + row + `.from_id and first.kind = '` + TuplePartOf + `' and first.to_kind <> '` + KindValue + `'
				order by first.seq limit 1)
			then ` + row + `.source_event = (
				select placed.source_event from graph_tuples placed
				where placed.seq = public.dispatch_block_live_placement(` + row + `.from_id))
			else false end)`
}
