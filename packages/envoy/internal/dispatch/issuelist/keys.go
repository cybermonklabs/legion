// Package issuelist holds the keys a list of issues takes beyond its filters, and the SQL terms
// each writes over the issue aliased i: the order the list reads.
package issuelist

// The values of a list's order key: v1's order= and v2's sort=. SortStatus is each route's
// default, the lifecycle status first; SortRank is the one board order across every project.
const (
	SortStatus = "status"
	SortRank   = "rank"
)

// Keys are a list request's order key: the field it orders by, and whether it reads that order
// backwards (v2's sort=-<field>).
type Keys struct {
	Sort       string
	Descending bool
}

// Rank reports whether the list reads the one board order.
func (k Keys) Rank() bool { return k.Sort == SortRank }
