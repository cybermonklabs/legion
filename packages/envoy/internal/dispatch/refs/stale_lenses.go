package refs

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// StaleLensesOnSQL is the select of columns over each stale lens that is not gone (StaleSQL),
// aliased stale, whose current part_of stands on the document node at the address the SQL document
// names, read into that node through graph_tuples_as_of_in: the lenses on one document that the
// tick's read of whether its events owe the object pass reads at each address an event names
// (graphcensus's EventsOweObjectPass).
func StaleLensesOnSQL(columns, document string) string {
	return `
	select ` + columns + `
	from (
		` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindArtifact+`' and t.to_id = `+document+` and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindLens+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes stale on stale.kind = '` + graphstore.KindLens + `' and stale.id = placed.from_id
	where placed.asserted and stale.state <> '` + graphstore.StateGone + `'
	  and ` + StaleSQL(`'`+graphstore.KindLens+`'`, `stale.id`)
}
