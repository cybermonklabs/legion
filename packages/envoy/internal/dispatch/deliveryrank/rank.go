// Package deliveryrank reads and compares the delivery ranks of Dispatch issues: one total order
// across every project, by board rank alone, with no priority term and no project term.
package deliveryrank

import (
	"slices"
	"strings"
	"time"
)

// Setting is the rule the per-project decision answer names in its rank_order field, which the
// deployed daemons require. Dispatch ranks by one rule, BoardRankAlone.
type Setting string

// BoardRankAlone is the one rule of delivery rank: board rank, then creation time, then key.
const BoardRankAlone Setting = "board_rank_alone"

// Settings are the values the check of project_rank_orders.rank_order accepts beside null. The
// release before this one stores and reads priority_first and board_rank_alone. The delivery-rank
// cutover (api.DeliveryRankCutover) stores one_board_order, which that release does not read, so
// a process of it answers no decision once the cutover ran. This release ranks by none of them:
// only the cutover reads the column, to find whether it is made and which rows it still changes.
var Settings = []Setting{"priority_first", BoardRankAlone, "one_board_order"}

// Base is one issue's own rank: its place in the one board order across all projects. Private
// says the issue's project is private, as every load reads it. No ordering rule reads it
// (Compare): where it is set, a text that shows the rank where anyone reads it names neither the
// issue's board rank nor, for a rank the issue lends, the issue.
type Base struct {
	Issue, Project string
	Board          string // The board rank. The smaller in byte order is higher.
	CreatedAt      time.Time
	Private        bool
}

// Order is the relation between two ranks. The order is total, so there is no "none".
type Order int

const (
	Higher Order = -1
	Same   Order = 0
	Below  Order = 1
)

// Compare orders two own ranks by board rank in byte order, then by creation time, earlier is
// higher, then by issue key in byte order. It answers Same only for one key.
func Compare(a, b Base) Order {
	if order := strings.Compare(a.Board, b.Board); order != 0 {
		return Order(order)
	}
	if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
		return Order(order)
	}
	return Order(strings.Compare(a.Issue, b.Issue))
}

// Highest is the highest of ranks by Compare. It panics when ranks is empty.
func Highest(ranks ...Base) Base {
	return slices.MinFunc(ranks, func(a, b Base) int { return int(Compare(a, b)) })
}

// Ranked is an issue's own rank and its effective rank: the highest of its own rank and every
// rank it inherits.
type Ranked struct{ Own, Effective Base }

// Inherits reports whether the effective rank is another issue's own rank.
func (r Ranked) Inherits() bool { return r.Effective.Issue != r.Own.Issue }

// CompareRanked orders two ranked issues by effective rank, then by own rank, so two issues that
// share an effective rank through inheritance still have an order.
func CompareRanked(a, b Ranked) Order {
	if order := Compare(a.Effective, b.Effective); order != Same {
		return order
	}
	return Compare(a.Own, b.Own)
}

// Band is a group of the per-project decision's line. The line is one band, All.
type Band string

const All Band = "all"
