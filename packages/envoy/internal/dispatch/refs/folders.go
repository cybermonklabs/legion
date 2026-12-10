package refs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// PlacementSQL is the one SQL subquery that reads the current folder id of an artifacts row
// aliased a, or no row when the document stands at top level.
//
// It splices graphstore.CurrentTupleRead with the incarnation boundary in its narrow predicate:
// only in_folder statements whose cause event is strictly later than the standing row's own
// artifact.created (or 0 when the row has none, such as an issue's spec or a legacy row) count.
// Cutting before distinct on excludes every statement written for an earlier removed row at the
// same reusable ref_key, and the newest tuple per folder by seq decides. Every reader and writer
// of document folder placement reads through this helper.
func PlacementSQL(a string) string {
	return `select newest.to_id as folder_id from (
			` + graphstore.CurrentTupleRead(
		`t.to_kind, t.to_id`,
		`t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = '`+graphstore.KindArtifact+`' and t.from_id = `+a+`.ref_key and t.kind = '`+graphstore.TupleInFolder+`'
			and t.to_kind <> '`+graphstore.KindValue+`'
			and t.source_event > coalesce(`+graphstore.OwnCreateEventSQL(a)+`, 0)`,
	) + `
		) newest
		where newest.asserted
		order by newest.seq desc
		limit 1`
}
