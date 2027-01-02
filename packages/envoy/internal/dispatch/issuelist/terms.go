package issuelist

const rankOrder = `i.rank asc, i.created_at asc, i.key collate "C" asc`

func Terms(k Keys) string {
	if !k.Rank() {
		return ""
	}
	return rankOrder
}
