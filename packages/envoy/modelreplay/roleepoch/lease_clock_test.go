package roleepoch_test

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

var lrBase = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

type lrBound struct {
	from, to int
	weight   int64
}

type lrClock struct {
	vars   int
	bounds []lrBound
}

func (c *lrClock) newVar() int {
	c.vars++
	return c.vars - 1
}

func (c *lrClock) atMost(later, earlier int, d time.Duration) {
	c.bounds = append(c.bounds, lrBound{from: earlier, to: later, weight: int64(d / time.Second)})
}

func (c *lrClock) atLeast(later, earlier int, d time.Duration) {
	c.bounds = append(c.bounds, lrBound{from: later, to: earlier, weight: -int64(d / time.Second)})
}

func (c *lrClock) solve() ([]int64, error) {
	dist := make([]int64, c.vars)
	for range c.vars + 1 {
		changed := false
		for _, b := range c.bounds {
			if dist[b.from]+b.weight < dist[b.to] {
				dist[b.to] = dist[b.from] + b.weight
				changed = true
			}
		}
		if !changed {
			return dist, nil
		}
	}
	return nil, errors.New("no times meet the deadlines, the compaction ages and the reaps that the trace's decisions read")
}

type lrCopyKey struct{ seq, pub int64 }

type lrSchedule struct {
	at      []time.Time
	stored  map[lrCopyKey]time.Time
	claimed time.Time
}

func (s lrSchedule) storedAt(k int, key lrCopyKey) time.Time {
	if t, ok := s.stored[key]; ok {
		return t
	}
	return s.at[k]
}

const (
	lrDeadline   = rolelease.ExpiryWindow
	lrCompaction = rolelease.ExpiryWindow + rolelease.EvidenceWindow
)

func lrTimes(states []decodedState) (lrSchedule, error) {
	var c lrClock
	steps := make([]int, len(states))
	for k := range states {
		steps[k] = c.newVar()
		if k > 0 {
			c.atLeast(steps[k], steps[k-1], time.Second)
		}
	}
	copies := map[lrCopyKey]int{}
	fixture := map[lrCopyKey]bool{}
	for k, s := range states {
		for seq, e := range s.Mailbox.Entries {
			key := lrCopyKey{seq, e.Pub}
			if _, ok := copies[key]; ok || e.Kind != "data" {
				continue
			}
			if k == 0 {
				copies[key] = c.newVar()
				c.atLeast(steps[0], copies[key], 0)
				fixture[key] = true
			} else {
				copies[key] = steps[k]
			}
		}
	}
	claimed := c.newVar()
	c.atLeast(steps[0], claimed, 0)
	holderClaim := claimed
	prepared := map[int64]int{}
	for k, s := range states {
		if l := s.Lease; l.State == "activating" {
			p, ok := prepared[l.Activation.ID]
			if !ok {
				p = steps[k]
				prepared[l.Activation.ID] = p
			}
			if l.Activation.Expired {
				c.atLeast(steps[k], p, rolelease.ActivationWindow)
			} else {
				c.atMost(steps[k], p, rolelease.ActivationWindow-time.Second)
			}
		}
		if k == 0 {
			continue
		}
		before := states[k-1]
		switch o := s.Outcome; {
		case o.Name == "expire" || o.Name == "expiryPause":
			c.atLeast(steps[k], copies[lrCopyKey{o.Seq, before.Mailbox.Entries[o.Seq].Pub}], lrDeadline)
		case o.Name == "compact":
			pr := before.Lease.Projects[o.Project]
			for _, seq := range dataOf(before.modelState, o.Project) {
				e := before.Mailbox.Entries[seq]
				if !e.Present || seq <= max(pr.Handled, pr.Range.Through) {
					continue
				}
				if seq > pr.Floor || pr.Slot.Seq == seq {
					break
				}
				if e.Age < 2 {
					c.atMost(steps[k], copies[lrCopyKey{seq, e.Pub}], lrCompaction)
					break
				}
				c.atLeast(steps[k], copies[lrCopyKey{seq, e.Pub}], lrCompaction+time.Second)
			}
		case o.Name == "commitActivation":
			c.atMost(steps[k], prepared[before.Lease.Activation.ID], rolelease.ActivationWindow-time.Second)
			holderClaim = steps[k]
		case o.Name == "claim" && o.Result == "granted":
			holderClaim = steps[k]
		case o.Name == "reap":
			c.atLeast(steps[k], holderClaim, rolelease.LiveWindow)
		}
	}
	dist, err := c.solve()
	if err != nil {
		return lrSchedule{}, err
	}
	low := dist[0]
	for _, d := range dist {
		low = min(low, d)
	}
	at := func(v int) time.Time { return lrBase.Add(time.Duration(dist[v]-low) * time.Second) }
	schedule := lrSchedule{at: make([]time.Time, len(states)), stored: map[lrCopyKey]time.Time{}, claimed: at(claimed)}
	for k := range states {
		schedule.at[k] = at(steps[k])
	}
	for key := range fixture {
		schedule.stored[key] = at(copies[key])
	}
	return schedule, nil
}
