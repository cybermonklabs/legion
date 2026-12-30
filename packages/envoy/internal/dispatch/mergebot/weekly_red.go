package mergebot

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred"
)

type WeeklyRedStore interface {
	WeeklyState(context.Context, string) (weeklyred.State, error)
	SaveWeeklyState(context.Context, string, int64, weeklyred.State) (bool, error)
}

type WeeklyRedStatus struct {
	WouldHold, Enforcing bool
}

type WeeklyRedGate struct {
	Store   WeeklyRedStore
	ReadFix weeklyred.ReadFix
	Enforce bool
	MaxAge  time.Duration
	Report  func(WeeklyRedStatus)
}
