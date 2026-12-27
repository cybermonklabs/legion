package roleepoch_test

import (
	"errors"
	"maps"
	"slices"
	"testing"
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

func (s lrSchedule) answeredAt(k int, original position, pub int64) time.Time {
	if k == 0 {
		return s.storedAt(0, lrCopyKey{original.Seq, pub})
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
			if e.Kind != "data" {
				continue
			}
			key := lrCopyKey{seq, e.Pub}
			if _, ok := copies[key]; !ok && k == 0 {
				copies[key] = c.newVar()
				c.atLeast(steps[0], copies[key], 0)
				fixture[key] = true
			} else if !ok {
				copies[key] = steps[k]
			}
			if e.Present && e.Age >= 1 {
				c.atLeast(steps[k], copies[key], lrDeadline)
			}
			if e.Present && e.Age >= 2 {
				c.atLeast(steps[k], copies[key], lrCompaction+time.Second)
			}
		}
	}
	claimed := c.newVar()
	c.atLeast(steps[0], claimed, 0)
	holderClaim := claimed
	prepared := map[int64]int{}
	answered := map[int64]int{}
	created := map[int64]int{}
	for k, s := range states {
		if k > 0 && s.Outcome.Name == "endSend" {
			c.atLeast(steps[k], created[s.Outcome.Pub], rolelease.OldRecordAge)
		}
		maps.DeleteFunc(created, func(pub int64, _ int) bool { _, held := s.Bucket.Records[pub]; return !held })
		for pub, r := range s.Bucket.Records {
			if _, known := created[pub]; r.State == "accepting" && !known {
				created[pub] = steps[k]
			}
		}
		if k > 0 && s.Outcome.Name == "purgeAdmission" {
			first, ok := answered[s.Outcome.Pub]
			if !ok {
				return lrSchedule{}, errors.New("a model purge has no first-outcome answer evidence")
			}
			c.atLeast(steps[k], first, rolelease.AnswerWindow)
		}
		for pub := range answered {
			if r, ok := s.Bucket.Records[pub]; !ok || !r.Answered {
				delete(answered, pub)
			}
		}
		for pub, r := range s.Bucket.Records {
			if _, ok := answered[pub]; r.Answered && !ok {
				answered[pub] = steps[k]
				if stored, ok := copies[lrCopyKey{r.Original.Seq, pub}]; ok && k == 0 {
					answered[pub] = stored
				}
			}
		}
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
			}
		case o.Name == "switchForward" && !o.Refused:
			raised := slices.IndexFunc(states, func(s decodedState) bool { return s.Forward.Turn == before.Forward.Barrier })
			c.atLeast(steps[k], steps[raised], rolelease.ForwardSwitchWait)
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

func TestAdmissionPurgeClockStartsAtFirstReply(t *testing.T) {
	states := []decodedState{
		{modelState: modelState{Bucket: bucket{Records: map[int64]record{1: {State: "open"}}}}},
		{modelState: modelState{Bucket: bucket{Records: map[int64]record{1: {State: "open", Answered: true}}}, Outcome: outcome{Name: "publish", Pub: 1}}},
		{modelState: modelState{Bucket: bucket{Records: map[int64]record{1: {State: "handled", Answered: true}}}, Outcome: outcome{Name: "retrySend", Pub: 1}}},
		{modelState: modelState{Bucket: bucket{Records: map[int64]record{}}, Outcome: outcome{Name: "purgeAdmission", Pub: 1}}},
	}
	schedule, err := lrTimes(states)
	if err != nil {
		t.Fatal(err)
	}
	if got := schedule.at[3].Sub(schedule.at[1]); got != 72*time.Hour {
		t.Fatalf("purge is %s after the first reply, want exactly 72h despite the later retry", got)
	}
	states[1].Bucket.Records[1] = record{State: "open"}
	states[2].Bucket.Records[1] = record{State: "handled"}
	if _, err := lrTimes(states); err == nil {
		t.Fatal("the clock accepted a purge without first-answer evidence")
	}
}
