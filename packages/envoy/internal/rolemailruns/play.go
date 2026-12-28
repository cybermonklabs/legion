package rolemailruns

import (
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Outcome is what one run showed.
type Outcome struct {
	Broken []string
	Log    []string
	Calls  []string
}

// Play plays run on a client that start starts, on a clock that the run moves. For what is open when a
// role or the program ends, the client waits for bound at most.
func Play(t *testing.T, runs Runs, run Run, bound time.Duration, start Start) (out Outcome) {
	t.Helper()
	synctest.Test(t, func(*testing.T) {
		w := &World{
			data: runs, bound: bound, run: run, begin: time.Now(), make: start,
			leases: map[string]*lease{}, mail: map[string][]*stored{}, gapAt: map[string]uint64{}, beat: map[string]time.Time{},
			count: map[string]int{}, hits: map[string]bool{}, wants: map[string]bool{}, record: map[string]Answer{},
			saved: map[string]uint64{}, savedIn: map[string]string{}, asked: map[string]int{}, told: map[string]Told{}, toldAt: map[string]time.Time{},
			open: map[string][]*hostCall{}, working: map[string]bool{}, back: map[string]int{}, underWay: map[string][]*hostCall{}, waits: map[string]bool{}, untaken: map[string]bool{}, furthest: map[string]uint64{}, taken: map[string]int{}, carried: map[string]int{},
			lastOff: map[string]time.Time{}, offs: map[string]uint64{}, begun: map[string]int{}, gaveUp: map[string]time.Time{}, inWork: map[string]bool{}, holdOpen: map[string]sent{}, mailOpen: map[string]sent{},
			went: map[string]going{}, causes: map[string]int{}, asks: map[string]int{}, claimedAgain: map[string]time.Time{}, barred: map[string]bool{}, mayClaim: map[string]bool{}, noLease: map[string]bool{}, lastSent: map[string]time.Time{}, supersededOf: map[string]string{}, steppedAt: map[string]time.Time{}, owed: map[string]map[string]time.Time{}, pushedAt: map[string]time.Time{}, supersededAt: map[string]time.Time{}, notUntil: map[string]time.Time{}, dead: map[string]bool{}, heard: map[string]uint64{}, unanswered: map[string]map[string]time.Time{"a": {}, "b": {}}, mayLose: map[string]bool{}, brought: map[string]bool{}, forced: map[string]time.Time{}, rights: "full",
		}
		var over atomic.Bool
		w.every(&over, runs.World.PushAgainEvery.d(), func() {
			for _, l := range []string{"a", "b"} {
				w.push(l)
			}
		})
		var last time.Duration
		for _, s := range run.Script.Steps {
			time.Sleep(s.At.d() - time.Since(w.begin))
			w.step(s)
			last = max(last, s.At.d()+s.For.d()+time.Duration(len(s.Messages)*max(s.Count, 1))*s.Every.d())
		}
		for {
			w.mu.Lock()
			end := max(last, w.lastFault.Sub(w.begin)) + runs.QuietFor.d()
			w.mu.Unlock()
			left := end - time.Since(w.begin)
			if left <= 0 {
				break
			}
			time.Sleep(left)
		}
		over.Store(true)
		w.mu.Lock()
		w.judgeQuiet()
		out = Outcome{Broken: w.broken, Log: w.log}
		w.halt()
		w.mu.Unlock()
		time.Sleep(time.Second)
	})
	return out
}

func (w *World) every(over *atomic.Bool, d time.Duration, f func()) {
	w.later(d, func() {
		if over.Load() {
			return
		}
		w.mu.Lock()
		f()
		w.mu.Unlock()
		w.every(over, d, f)
	})
}

func (w *World) step(s Step) {
	if s.Do == "start" {
		w.mu.Lock()
		if w.processes == 0 {
			for l := range w.data.World.Roles {
				w.wants[l] = true
			}
		}
		w.mu.Unlock()
		w.start("")
		return
	}
	if s.Do == "new_session" {
		w.mu.Lock()
		previous, running := w.session(), w.out != nil
		w.mu.Unlock()
		if running {
			w.start(previous)
		}
		return
	}
	w.mu.Lock()
	l, client, now := s.Role, w.client, time.Now()
	running := w.out != nil && client != nil
	w.say("== %s %s %s", s.Do, l, s.Rights)
	after := func() {}
	switch s.Do {
	case "store":
		messages := s.Messages
		if s.Count > 0 {
			messages = slices.Repeat(messages, s.Count)
		}
		for i, kind := range messages {
			if s.Every == 0 {
				w.store(l, kind)
				continue
			}
			w.later(time.Duration(i)*s.Every.d(), func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.store(l, kind)
				w.push(l)
			})
		}
		if s.Every == 0 {
			for range messages {
				w.push(l)
			}
		}
	case "gap":
		w.gapAt[l] = uint64(now.UnixMilli())
	case "lose_leases":
		clear(w.leases)
		w.leasesLost = now.Add(s.For.d())
	case "take":
		other := &lease{session: otherSession, process: "other", epoch: w.nextEpoch(), at: now}
		w.leases[l] = other
		w.later(time.Second, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.leases[l] != other || other.released {
				return
			}
			for _, m := range w.mail[l] {
				if !m.ended && gives(m) {
					m.ended = true
				}
			}
		})
	case "try_take":
		if x := w.leases[l]; w.wants[l] && w.told[l] == ToldHeld && (x == nil || x.released) {
			w.fail("epoch", "another session gets role %s by a soft claim, and the host takes it for held", l)
		}
	case "take_own":
		w.beat[w.session()+"other process"] = now
		w.leases[l] = &lease{session: w.session(), process: "other process", epoch: w.nextEpoch(), at: now}
	case "end_own":
		delete(w.beat, w.session()+"other process")
	case "open":
		if len(w.run.Faults) == 0 && w.run.Stuck == "" && len(w.open[l]) != s.Count {
			w.fail("the limits", "the host has %d calls of role %s open, and it should have %d", len(w.open[l]), l, s.Count)
		}
	case "let_go":
		if x := w.leases[l]; x != nil && x.session == otherSession {
			x.released = true
		}
	case "host_claim":
		w.moves(l)
		w.asks[l]++
		w.barred[l] = false
		w.wants[l] = true
		if s.ByForce {
			w.forced[l] = now
		}
		after = func() { client.Claim(w.Named(l), s.ByForce) }
	case "host_release":
		w.wants[l], w.gaveUp[l] = false, now
		w.told[l] = ""
		after = func() { client.Release(w.Named(l)) }
	case "host_hand_back":
		w.moves(l)
		w.asks[l]++
		w.barred[l] = false
		w.wants[l], w.gaveUp[l] = false, now
		w.told[l] = ""
		after = func() { client.HandBack(w.Named(l)) }
	case "stop":
		w.stopping = true
		after = client.Stop
	case "break":
	case "rights":
		w.rights, w.rightsAt = s.Rights, now
		w.up, w.beaten = running, false
		w.moves("")
		clear(w.barred)
		clear(w.holdOpen)
		clear(w.mailOpen)
		clear(w.brought)
		after = func() { client.Rights(s.Rights) }
	default:
		panic("no such step: " + s.Do)
	}
	w.mu.Unlock()
	if s.Do == "break" {
		w.breakConnection()
	} else if running {
		after()
	}
}
