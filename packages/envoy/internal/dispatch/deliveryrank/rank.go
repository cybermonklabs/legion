package deliveryrank

import (
	"slices"
	"strings"
	"time"
)

type Setting string

const BoardRankAlone Setting = "board_rank_alone"

var Settings = []Setting{"priority_first", BoardRankAlone, "one_board_order"}

type Base struct {
	Issue, Project string
	Board          string
	CreatedAt      time.Time
	Private        bool
}

type Order int

const (
	Higher Order = -1
	Same   Order = 0
	Below  Order = 1
)

func Compare(a, b Base) Order {
	if order := strings.Compare(a.Board, b.Board); order != 0 {
		return Order(order)
	}
	if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
		return Order(order)
	}
	return Order(strings.Compare(a.Issue, b.Issue))
}

func Highest(ranks ...Base) Base {
	return slices.MinFunc(ranks, func(a, b Base) int { return int(Compare(a, b)) })
}

type Ranked struct{ Own, Effective Base }

func (r Ranked) Inherits() bool { return r.Effective.Issue != r.Own.Issue }

func CompareRanked(a, b Ranked) Order {
	if order := Compare(a.Effective, b.Effective); order != Same {
		return order
	}
	return Compare(a.Own, b.Own)
}

type Band string

const All Band = "all"
