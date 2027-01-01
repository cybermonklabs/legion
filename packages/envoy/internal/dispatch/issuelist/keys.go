package issuelist

const (
	SortStatus = "status"
	SortRank   = "rank"
	SortClosed = "closed_at"
)

type Keys struct {
	Sort       string
	Descending bool
}

func (k Keys) Rank() bool { return k.Sort == SortRank }
