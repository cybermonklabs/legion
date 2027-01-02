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

// Standing is an issue's place in admission: Active while it is started and in no status of
// UnorderedStatuses, and Eligible while no blocker of it is unmet.
type Standing struct {
	Active   bool
	Eligible bool
}

// Admission is an issue's rank and standing, which together order a project's committed delivery
// rank (CompareAdmission).
type Admission struct {
	Ranked   Ranked
	Standing Standing
}

// CompareAdmission orders two issues of a project's committed order: by rank, and at one rank by
// R48, which puts an eligible active issue before one in todo. It comes before every other issue at
// that rank too, so three issues cannot each come before the next. Two issues that carry no rank
// are at no rank, not at one rank, so they keep the order of their creation.
func CompareAdmission(a, b Admission) Order {
	if order := Order(strings.Compare(a.Ranked.Effective.Board, b.Ranked.Effective.Board)); order != Same {
		return order
	}
	if a.Ranked.Effective.Board != "" {
		if order := compareStanding(a.Standing, b.Standing); order != Same {
			return order
		}
	}
	return CompareRanked(a.Ranked, b.Ranked)
}

func compareStanding(a, b Standing) Order {
	first, second := a.Active && a.Eligible, b.Active && b.Eligible
	switch {
	case first && !second:
		return Higher
	case second && !first:
		return Below
	}
	return Same
}

type Band = string

const All Band = "all"
