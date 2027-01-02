package issuelist

const (
	rankOrder     = `i.rank asc, i.created_at asc, i.key collate "C" asc`
	rankOrderDesc = `i.rank desc, i.created_at desc, i.key collate "C" desc`

	closedOrder     = `i.closed_at asc nulls last, i.key collate "C" asc`
	closedOrderDesc = `i.closed_at desc nulls last, i.key collate "C" desc`
)

func Terms(k Keys) string {
	switch {
	case k.Sort == SortClosed && k.Descending:
		return closedOrderDesc
	case k.Sort == SortClosed:
		return closedOrder
	case !k.Rank():
		return ""
	case k.Descending:
		return rankOrderDesc
	}
	return rankOrder
}
