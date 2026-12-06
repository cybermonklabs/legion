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

// SettingColumn is the SQL of a project's stored rank_order with its default, for a query that
// reads the projects table as p: a project with no stored value reads priority_first. Only the
// project reads use it now; no rank reads it.
const SettingColumn = "coalesce(p.rank_order, 'priority_first')"

// Base is one issue's own rank: its place in the one board order across all projects.
type Base struct {
	Issue, Project string
	Board          string // The board rank. The smaller in byte order is higher.
	CreatedAt      time.Time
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
