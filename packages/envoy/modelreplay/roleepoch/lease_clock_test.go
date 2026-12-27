package roleepoch_test

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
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
	at       []time.Time
	stored   map[lrCopyKey]time.Time
	answered map[int64]time.Time
	claimed  time.Time
}

func (s lrSchedule) storedAt(k int, key lrCopyKey) time.Time {
	if t, ok := s.stored[key]; ok {
		return t
	}
	return s.at[k]
}

func (s lrSchedule) answeredAt(k int, original position, pub int64) time.Time {
	if k == 0 {
		if t, ok := s.answered[pub]; ok {
			return t
		}
		return s.storedAt(0, lrCopyKey{original.Seq, pub})
	}
	return s.at[k]
}

const (
	lrDeadline   = rolelease.ExpiryWindow
	lrCompaction = rolelease.ExpiryWindow + rolelease.EvidenceWindow
)

// lrPassedWindows are the publications whose answer window is over at step k: the one that it purges, and
// each record that a move left behind and that the step makes silent.
func lrPassedWindows(states []decodedState, k int) []int64 {
	if k == 0 {
		return nil
	}
	s := states[k]
	passed := slices.DeleteFunc(slices.Clone(states[k-1].Bucket.Left), func(pub int64) bool { return !slices.Contains(s.Bucket.Silent, pub) })
	if s.Outcome.Name == "purgeAdmission" {
		passed = append(passed, s.Outcome.Pub)
	}
	return passed
}

// lrReplaced is the publication whose silent record the send of step k replaces, 0 for none.
func lrReplaced(states []decodedState, k int) int64 {
	if o := states[k].Outcome; k > 0 && o.Name == "retrySend" && slices.Contains(states[k-1].Bucket.Silent, o.Pub) {
		return o.Pub
	}
	return 0
}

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
				// The mailbox stores a second copy of an id only once the first has left its duplicate window.
				for older, v := range copies {
					if older.pub == e.Pub {
						c.atLeast(steps[k], v, leasetest.DuplicateWindow)
					}
				}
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
	fixtureAnswered := map[int64]int{}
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
		for _, pub := range lrPassedWindows(states, k) {
			first, ok := answered[pub]
			if !ok {
				return lrSchedule{}, errors.New("a model purge has no first-outcome answer evidence")
			}
			c.atLeast(steps[k], first, rolelease.AnswerWindow)
		}
		for pub := range answered {
			if r, ok := s.Bucket.Records[pub]; !ok || !r.Answered || pub == lrReplaced(states, k) {
				delete(answered, pub)
			}
		}
		for pub, r := range s.Bucket.Records {
			if _, ok := answered[pub]; r.Answered && !ok {
				if k == 0 {
					v := c.newVar()
					c.atLeast(steps[0], v, 0)
					if stored, ok := copies[lrCopyKey{r.Original.Seq, pub}]; ok {
						c.atLeast(v, stored, 0)
					}
					answered[pub], fixtureAnswered[pub] = v, v
				} else {
					answered[pub] = steps[k]
				}
			}
		}
		if o := s.Outcome; k > 0 && o.Name == "retrySend" && slices.Contains(states[k-1].Bucket.Left, o.Pub) {
			c.atMost(steps[k], answered[o.Pub], rolelease.AnswerWindow-time.Second)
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
		case o.Name == "switchForward":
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
	schedule := lrSchedule{at: make([]time.Time, len(states)), stored: map[lrCopyKey]time.Time{}, answered: map[int64]time.Time{}, claimed: at(claimed)}
	for k := range states {
		schedule.at[k] = at(steps[k])
	}
	for key := range fixture {
		schedule.stored[key] = at(copies[key])
	}
	for pub, v := range fixtureAnswered {
		schedule.answered[pub] = at(v)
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

func TestTheReplayClockKeepsTheDuplicateAndAnswerWindows(t *testing.T) {
	at := func(o outcome, left []int64, records map[int64]record, entries map[int64]entry) decodedState {
		return decodedState{modelState: modelState{Outcome: o, Bucket: bucket{Records: records, Left: left}, Mailbox: mailbox{Entries: entries}}}
	}
	handled := record{State: "handled", Ended: true, Answered: true}
	t.Run("a second copy of an id waits for the duplicate window", func(t *testing.T) {
		schedule, err := lrTimes([]decodedState{
			at(outcome{}, nil, nil, map[int64]entry{1: {Kind: "data", Pub: 1}}),
			at(outcome{Name: "retrySend", Pub: 1}, nil, nil, map[int64]entry{2: {Kind: "data", Pub: 1, Present: true}}),
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := schedule.at[1].Sub(schedule.storedAt(0, lrCopyKey{1, 1})); got < leasetest.DuplicateWindow {
			t.Fatalf("the second copy is stored %s after the first, inside the duplicate window", got)
		}
	})
	t.Run("a left record answers no retry after its window", func(t *testing.T) {
		_, err := lrTimes([]decodedState{
			at(outcome{}, []int64{1}, map[int64]record{1: handled, 2: {State: "accepting"}}, nil),
			at(outcome{Name: "endSend", Pub: 2}, []int64{1}, map[int64]record{1: handled}, nil),
			at(outcome{Name: "retrySend", Pub: 1}, []int64{1}, map[int64]record{1: handled}, nil),
		})
		if err == nil {
			t.Fatal("the clock gives times to a retry that no lookup of the core answers from the record")
		}
	})
	t.Run("a left record falls silent only after its window", func(t *testing.T) {
		silent := at(outcome{Name: "ageCopy"}, nil, map[int64]record{1: handled}, nil)
		silent.Bucket.Silent = []int64{1}
		schedule, err := lrTimes([]decodedState{at(outcome{}, []int64{1}, map[int64]record{1: handled}, nil), silent})
		if err != nil {
			t.Fatal(err)
		}
		if got := schedule.at[1].Sub(schedule.answeredAt(0, position{}, 1)); got < rolelease.AnswerWindow {
			t.Fatalf("the record falls silent %s after its first answer, inside its window", got)
		}
	})
	t.Run("a send in place of a silent record has its own window", func(t *testing.T) {
		silent := at(outcome{}, nil, map[int64]record{1: handled}, nil)
		silent.Bucket.Silent = []int64{1}
		schedule, err := lrTimes([]decodedState{
			silent,
			at(outcome{Name: "retrySend", Pub: 1}, nil, map[int64]record{1: handled}, nil),
			at(outcome{Name: "purgeAdmission", Pub: 1}, nil, map[int64]record{}, nil),
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := schedule.at[2].Sub(schedule.at[1]); got < rolelease.AnswerWindow {
			t.Fatalf("the new send is purged %s after its first answer, inside its window", got)
		}
	})
}
