package issuelist

// The one board order over the issue aliased i: rank in byte order (the column's collation is C),
// then created_at, then key in byte order. The key term names the C collation, as the indexes
// issues_rank_list_order and issues_project_rank_order do, so a page reads one of them in order,
// and two issues tied on rank and creation time keep one order wherever keys compare as bytes; the
// database's own collation weighs punctuation last and would put AB1-1 before AB-2.
const (
	rankOrder     = `i.rank asc, i.created_at asc, i.key collate "C" asc`
	rankOrderDesc = `i.rank desc, i.created_at desc, i.key collate "C" desc`
)

// Terms is the order by terms of k's rank order, ascending or descending, and "" for every other
// order, which the listing writes itself.
func Terms(k Keys) string {
	switch {
	case !k.Rank():
		return ""
	case k.Descending:
		return rankOrderDesc
	}
	return rankOrder
}
