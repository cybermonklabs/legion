package issuelist

const (
	SortStatus = "status"
	SortRank   = "rank"
)

type Keys struct {
	Sort       string
	Descending bool
}

func (k Keys) Rank() bool { return k.Sort == SortRank }
