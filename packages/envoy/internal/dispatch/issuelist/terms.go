package issuelist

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
