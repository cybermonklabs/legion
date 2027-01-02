package issuelist

const (
	SortStatus = "status"
	SortRank   = "rank"
	SortClosed = "closed_at"
)

// RankOrder orders the issues i by rank, those of one rank by creation, and those of one time by key.
const RankOrder = `i.rank asc, i.created_at asc, i.key collate "C" asc`
