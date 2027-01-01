package rolemailruns

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome is what one run showed: the statements that did not hold, all that happened, what the host
// answered for each role, and each call that went out, such as "claim a 2", in order. Missed says that the
// run did not reach its call or its fault, which a library with random pauses can do by chance.
type Outcome struct {
	Broken []string
	Log    []string
	Host   map[string]string
	Calls  []Went
	Missed bool
}

// Went is one call that went out, At after the script began, with the names of the faults that find
// something to do there.
type Went struct {
	Call string
	At   time.Duration
	Can  map[string]bool
}

// Play plays run on a client that start starts, on a clock that the run moves. For what is open when a
// role or the program ends, the client waits for bound at most.
func Play(t *testing.T, runs Runs, run Run, bound time.Duration, start Start) (out Outcome) {
	t.Helper()
	return PlayOn(t, runs, run, bound, start, nil)
}

// PlayOn is Play against the Service that serve starts, and against the model where serve is nil. A script with the
// step own_name or take_unseen is for the model alone: no service refuses a claim in the name of its own session and process, and the one
// that serve starts shows each session.
func PlayOn(t *testing.T, runs Runs, run Run, bound time.Duration, start Start, serve StartService) (out Outcome) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		w := &world{
			data: runs, bound: bound, run: run, begin: time.Now(), make: start, rights: "full",
			of: map[string]*role{}, beat: map[string]time.Time{}, count: map[string]int{}, acted: map[string]int{},
			record: map[string]Answer{}, asked: map[string]int{},
		}
		for l := range runs.World.Roles {
			w.of[l] = &role{lossesAt: map[uint64]uint64{}}
		}
		w.forget()
		if serve != nil {
			w.real = serve(t, w.pushReal)
		}
		var over atomic.Bool
		w.every(&over, runs.World.PushAgainEvery.d(), func() {
			if w.real != nil && w.otherCame && !w.otherGone {
				w.real.Beat(otherSession, "other", false)
			}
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
		out = Outcome{Broken: w.broken, Log: w.log, Host: w.hostAnswers(), Missed: w.missed}
		for _, a := range w.went {
			out.Calls = append(out.Calls, Went{a.call, a.when, a.can})
		}
		w.halt()
		w.mu.Unlock()
		time.Sleep(time.Second)
	})
	return out
}

func (w *world) every(over *atomic.Bool, d time.Duration, f func()) {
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

func (w *world) step(s Step) {
	if s.Do == "start" {
		w.mu.Lock()
		if w.processes == 0 {
			for l := range w.data.World.Roles {
				w.of[l].wanted = true
			}
		}
		w.comes(s.Do)
		w.mu.Unlock()
		w.start("")
		return
	}
	if s.Do == "new_session" {
		w.mu.Lock()
		previous, running := w.session(), w.out != nil
		w.comes(s.Do)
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
	w.comes(strings.TrimSpace(s.Do + " " + l))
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
		w.of[l].gapAt = uint64(now.UnixMilli())
		w.of[l].lossesAt[w.of[l].gapAt] = w.of[l].losses
		if w.real != nil {
			w.real.Expire(w.Named(l))
			w.looks()
		}
	case "lose_mail":
		if w.losesMail(l, uint64(s.Count)); w.real != nil {
			w.real.LoseMail(w.Named(l), uint64(s.Count))
			w.looks()
		}
	case "lose_leases":
		for _, r := range w.of {
			r.lease = nil
		}
		w.leasesLost = now.Add(s.For.d())
		if w.real != nil {
			w.real.LoseLeases()
			w.looks()
		}
	case "own_name":
		for _, r := range w.of {
			r.lease = nil
		}
		w.ownUntil = now.Add(s.For.d())
	case "claims_wait":
		w.claimsWait = now.Add(s.For.d())
		if w.real != nil {
			w.real.HoldClaims(true)
			w.later(s.For.d(), func() { w.real.HoldClaims(false) })
		}
	case "other_ends":
		if w.otherGone = true; w.real != nil {
			w.real.Beat(otherSession, "other", true)
		}
	case "hand_back":
		if x := w.of[l].lease; x != nil && x.session == otherSession && !x.handedBack {
			if x.handedBack, x.backAt = true, now; w.real != nil {
				w.otherGives(l, native.RoleReleaseModeHandBack)
			}
		}
	case "take", "take_unseen":
		w.otherCame, w.otherGone = true, false
		if w.real != nil {
			w.otherTakes(l, otherSession, "other")
		} else {
			w.writes(l, &lease{session: otherSession, process: "other", epoch: w.nextEpoch(), unseen: s.Do == "take_unseen", at: now})
		}
		other := w.of[l].lease
		w.later(time.Second, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if other == nil || w.of[l].lease != other || other.released {
				return
			}
			if w.real != nil {
				w.otherReads(l)
				return
			}
			for _, m := range w.of[l].mail {
				if !m.ended && gives(m) {
					m.ended = true
				}
			}
		})
	case "own_lease_back":
		w.comesBack(l, true)
	case "other_lease_back":
		w.comesBack(l, false)
	case "take_own":
		if w.beat[w.session()+"other process"] = now; w.real != nil {
			w.otherTakes(l, w.session(), "other process")
		} else {
			w.of[l].lease = &lease{session: w.session(), process: "other process", epoch: w.nextEpoch(), at: now}
		}
	case "end_own":
		if delete(w.beat, w.session()+"other process"); w.real != nil {
			w.real.Beat(w.session(), "other process", true)
		}
	case "open":
		if len(w.run.Faults) == 0 && w.run.Stuck == "" && len(w.of[l].open) != s.Count {
			w.fail("the limits", "the host has %d calls of role %s open, and it should have %d", len(w.of[l].open), l, s.Count)
		}
	case "let_go":
		if x := w.of[l].lease; x != nil && x.session == otherSession {
			if x.released = true; w.real != nil {
				w.otherGives(l, native.RoleReleaseModeRelease)
			}
		}
	case "host_claim":
		w.moves(l)
		w.hostSpeaks(l)
		w.asks(l, native.RoleClaimModeSoft)
		w.of[l].asks++
		w.of[l].barred = false
		if !w.of[l].wanted {
			w.of[l].wanted, w.of[l].askedAgain, w.of[l].ownSince = true, now, time.Time{}
		}
		if s.ByForce {
			w.asks(l, native.RoleClaimModeHard)
			w.of[l].forced = now
		}
		w.judgeWish(l)
		after = func() { client.Claim(w.Named(l), s.ByForce) }
	case "host_release":
		w.givesUp(l, false)
		after = func() { client.Release(w.Named(l)); w.gaveUp(l) }
	case "host_hand_back":
		w.givesUp(l, true)
		after = func() { client.HandBack(w.Named(l)); w.gaveUp(l) }
	case "stop":
		w.stopping, w.stoppedOn, w.stoppedAt, w.within = true, standing{conn: -1}, now, s.Within.d()
		if w.up {
			w.stoppedOn = w.standing()
		}
		for l := range w.of {
			w.heldAtStop[l] = w.of[l].told == ToldHeld
			w.moves(l)
		}
		after = func() { client.Stop(s.Within.d()) }
		if s.Within > 0 && running {
			w.goneAfter(s.Within.d())
		} else if running {
			w.judgeStop()
		}
	case "break":
	case "crash":
		after = w.crash
	case "rights":
		w.rights, w.rightsAt = s.Rights, now
		w.up, w.beaten, w.upAt = running, false, now
		w.wantsBeat()
		w.movesAll()
		for _, r := range w.of {
			r.barred, r.shut, r.mayBar, r.mayHearAgain, r.toldToClaim = false, false, false, true, false
			r.notAllowedAt = time.Time{}
		}
		w.giveUpOpen()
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
