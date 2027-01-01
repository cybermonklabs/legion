package onesource

import (
	"context"
	"time"
)

const (
	machineEvery  = 10 * time.Second
	machineWithin = 15 * time.Minute

	turnsAgain = 2
)

// Machine tells by a fixed calculation whether the machine of the database is as fast as at its best.
type Machine struct {
	Takes func(context.Context) float64
	Every time.Duration

	best float64
}

func (m *Machine) now(ctx context.Context) float64 {
	if m == nil {
		return 0
	}
	took := m.Takes(ctx)
	if took > 0 && (m.best == 0 || took < m.best) {
		m.best = took
	}
	return took
}

func (m *Machine) slow(took float64) bool { return m != nil && took > (1+tenth)*m.best }

func (m *Machine) rested(ctx context.Context, left *time.Duration) (float64, error) {
	for {
		took := m.now(ctx)
		if !m.slow(took) || *left <= 0 {
			return took, nil
		}
		*left -= m.Every
		if err := pause(ctx, m.Every); err != nil {
			return 0, err
		}
	}
}
