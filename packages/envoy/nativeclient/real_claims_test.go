package nativeclient_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	still = nativeclient.WordStill
	moves = nativeclient.WordMoves
)

type realEnd struct {
	words  []nativeclient.WordKind
	holder string
}

func realEnds(holder string, words ...nativeclient.WordKind) realEnd { return realEnd{words, holder} }

func (r *realRig) since() time.Duration { return time.Since(r.real.begin) }

func (r *realRig) wantEnd(t *testing.T, end realEnd) {
	t.Helper()
	r.wantHolder(t, reviewer, end.holder)
	wantHeard(t, r.rig, reviewer, end.words...)
}

func (r *realRig) wantHoldWords(t *testing.T, end realEnd) {
	t.Helper()
	r.wantHolder(t, reviewer, end.holder)
	words := slices.DeleteFunc(r.host.heard(reviewer), func(w nativeclient.WordKind) bool { return w == still || w == moves })
	if !slices.Equal(words, end.words) {
		t.Errorf("the host heard %q of who holds %s, want %q", words, reviewer, end.words)
	}
}

func (r *realRig) asks(t *testing.T, byForce bool) {
	t.Helper()
	if err := r.Claim(reviewer, byForce); err != nil {
		t.Fatal(err)
	}
}

func (c *realCaller) ends(t *testing.T, epoch uint64, mode string) {
	t.Helper()
	if a := c.release(reviewer, epoch, mode); a.Result != native.RoleEndResultDone {
		t.Fatalf("the %s of the other session is answered %+v", mode, a)
	}
}

func playEachReal[T fmt.Stringer](t *testing.T, few, every []T, order func(t *testing.T, r *realRig, w T)) {
	t.Helper()
	t.Parallel()
	runs := few
	if *everyCall {
		runs = every
	}
	search := nativeclient.NewSearch(t, "%d of %d moments on the role service's own engine", len(runs), len(every))
	for _, w := range runs {
		t.Run(w.String(), func(t *testing.T) {
			playReal(t, func(t *testing.T, r *realRig) {
				ends := search.Part()
				order(t, r, w)
				search.Plays.Add(1)
				ends()
			}, reviewer)
		})
	}
}

func realTold(ms uint64) []byte {
	return must(native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: ms}))
}

var errUnconfirmed = errors.New("the store has the write, and its confirmation is lost")

func (r *realRig) storesFrom(from time.Duration, isConfirmed bool) *time.Duration {
	stored := new(time.Duration)
	r.real.mu.Lock()
	defer r.real.mu.Unlock()
	r.real.landed = func(call storetest.Call) error {
		h := r.real.leaseOf(reviewer).Holder
		if call.Name != "Leases.Write" || *stored != 0 || r.since() < from || h == nil || h.Session != mySession {
			return nil
		}
		if *stored = r.since(); isConfirmed {
			return nil
		}
		return errUnconfirmed
	}
	return stored
}

func ms(all ...int) (d []time.Duration) {
	for _, n := range all {
		d = append(d, time.Duration(n)*time.Millisecond)
	}
	return d
}

const (
	realLook    = 90 * time.Second
	realBreakAt = 100 * time.Second
)

type realTwice struct {
	breaks, isTwice, isConfirmed bool
	word, again, lets, stores    time.Duration
	breaksAfter                  time.Duration
	want                         *realEnd
}

func (w realTwice) String() string {
	return fmt.Sprintf("the connection breaks %v (%s), first word %s, second %v (%s), the other lets go after %s, stored after %s more, confirmed %v",
		w.breaks, w.breaksAfter, w.word, w.isTwice, w.again, w.lets, w.stores, w.isConfirmed)
}

func everyRealTwice() (all []realTwice) {
	for _, isTwice := range []bool{true, false} {
		for _, isConfirmed := range []bool{true, false} {
			for _, lets := range ms(300, 700, 1500, 3000) {
				for _, stores := range ms(100, 500, 2000, 6000, 20000) {
					for _, again := range ms(100, 500, 1000) {
						for _, at := range ms(150, 650, 1150, 1650, 2150) {
							all = append(all, realTwice{true, isTwice, isConfirmed, realBreakAt, again, lets, stores, again + at, nil})
						}
						for _, word := range ms(80500, 81000, 81500, 82000, 82500) {
							all = append(all, realTwice{false, isTwice, isConfirmed, word, again, lets, stores, 0, nil})
						}
					}
				}
			}
		}
	}
	return all
}

func TestRealServiceTheHostClaimsTwiceAndAClaimIsStoredLate(t *testing.T) {
	const milli, second = time.Millisecond, time.Second
	got, gone := realEnds(mySession, lost, held), realEnds("", lost, lost)
	unheard := realEnds(mySession, lost, held, still, moves)
	runs := []realTwice{
		{word: 80500 * milli, again: 500 * milli, lets: 300 * milli, stores: 2 * second, isTwice: true, isConfirmed: true, want: &got},
		{word: 80500 * milli, again: 500 * milli, lets: 300 * milli, stores: 2 * second, isTwice: true, want: &unheard},
		{word: 80500 * milli, again: 500 * milli, lets: 3 * second, stores: 2 * second, isTwice: true, isConfirmed: true, want: &gone},
		{word: 80500 * milli, again: 500 * milli, lets: 3 * second, stores: 2 * second, isTwice: true, want: &gone},
		{word: realBreakAt, again: 500 * milli, breaks: true, breaksAfter: 1500 * milli, lets: 700 * milli, stores: 2 * second, isTwice: true, isConfirmed: true, want: &unheard},
		{word: realBreakAt, again: 500 * milli, breaks: true, breaksAfter: 1500 * milli, lets: 700 * milli, stores: 2 * second, isTwice: true, want: &unheard},
	}
	playEachReal(t, runs, everyRealTwice(), func(t *testing.T, r *realRig, w realTwice) {
		look := realLook
		if w.breaks {
			look = w.word + w.breaksAfter
		}
		var open time.Duration
		var looks []time.Duration
		claims := 0
		r.real.treat = func(c *realCall, _ int) *realTreatment {
			at := r.since()
			if c.verb == native.RoleCallVerbRead {
				looks = append(looks, at)
			}
			if c.verb != native.RoleCallVerbClaim || at < w.word || at > look+time.Minute {
				return nil
			}
			claims++
			switch {
			case (claims == 1) == w.breaks && open == 0:
				open = at
				return &realTreatment{requestLate: look + w.lets + w.stores - at}
			case claims == 1:
				return &realTreatment{answer: realTold(120_000), answerLate: realLook - w.again - 200*time.Millisecond - at}
			}
			return &realTreatment{answer: realTold(120_000)}
		}
		stored := r.storesFrom(w.word, w.isConfirmed)
		other := r.real.other(otherSession)
		epoch := other.claim(reviewer, soft, 0).HolderEpoch
		r.start(t)
		after(w.word - r.since())
		r.asks(t, false)
		if w.breaks {
			after(w.again)
		} else {
			after(realLook - w.again - r.since())
		}
		if w.isTwice {
			r.asks(t, false)
		}
		if w.breaks {
			after(look - r.since())
			r.real.breaks()
		}
		after(look + w.lets - r.since())
		other.ends(t, epoch, release)
		after(20 * time.Minute)
		if open == 0 || *stored == 0 {
			t.Fatalf("the claim that is late goes at %s and is stored at %s, want both to come", open, *stored)
		}
		if w.want != nil {
			r.wantEnd(t, *w.want)
			return
		}
		isSettled := slices.ContainsFunc(looks, func(at time.Duration) bool { return at-open >= 5*time.Second && at+lag < look+w.lets })
		if isSettled {
			r.wantHoldWords(t, gone)
		} else {
			r.wantHoldWords(t, got)
		}
	})
}

type realForced struct {
	then                string
	isConfirmed         bool
	word, lets, reaches time.Duration
}

func (w realForced) String() string {
	return fmt.Sprintf("by force at %s, then the host %s, the other lets go after %s, stored after %s more, confirmed %v", w.word, w.then, w.lets, w.reaches, w.isConfirmed)
}

func realForcedAt(words, lets, reaches []time.Duration) (all []realForced) {
	for _, then := range []string{"says nothing more", "claims softly", "claims by force"} {
		for _, isConfirmed := range []bool{true, false} {
			for _, word := range words {
				for _, lets := range lets {
					for _, reaches := range reaches {
						all = append(all, realForced{then, isConfirmed, word, lets, reaches})
					}
				}
			}
		}
	}
	return all
}

func TestRealServiceAClaimByForceIsStoredLate(t *testing.T) {
	every := realForcedAt(ms(85600, 86500, 87500, 88500, 89300), ms(300, 700, 1500, 3000), ms(100, 500, 2000, 6000, 20000))
	playEachReal(t, realForcedAt(ms(87500), ms(700), ms(500)), every, func(t *testing.T, r *realRig, w realForced) {
		open := ""
		r.real.treat = func(c *realCall, _ int) *realTreatment {
			switch at := r.since(); {
			case c.verb != native.RoleCallVerbClaim || at < w.word || at > realLook+time.Minute:
				return nil
			case open == "":
				open = c.body
				return &realTreatment{requestLate: realLook + w.lets + w.reaches - at}
			}
			return &realTreatment{answer: realTold(120_000)}
		}
		stored := r.storesFrom(w.word, w.isConfirmed)
		other := r.real.other(otherSession)
		epoch := other.claim(reviewer, soft, 0).HolderEpoch
		r.start(t)
		after(w.word - r.since())
		r.asks(t, true)
		after(400 * time.Millisecond)
		if w.then != "says nothing more" {
			r.asks(t, w.then == "claims by force")
		}
		after(realLook + w.lets - r.since())
		other.ends(t, epoch, release)
		after(20 * time.Minute)
		if *stored == 0 {
			t.Fatal("the claim that is late is not stored")
		}
		if !strings.Contains(open, `"mode":"hard"`) || !strings.Contains(open, fmt.Sprintf(`"if_epoch":%d`, epoch)) {
			t.Errorf("the claim is %s, want it by force from the epoch %d", open, epoch)
		}
		r.wantHoldWords(t, realEnds(mySession, lost, held))
	})
}

type realGives struct {
	waits                 uint64
	before, after, answer time.Duration
	want                  *realEnd
}

func (w realGives) String() string {
	return fmt.Sprintf("told to wait %d ms, the claim %s before the look, the other gives it %s after it, the look answered %s late", w.waits, w.before, w.after, w.answer)
}

func everyRealGives() (all []realGives) {
	for _, waits := range []uint64{0, 5000} {
		for _, before := range ms(150, 400, 800, 2000, 4000) {
			for _, then := range ms(100, 500, 1500, 3000, 4500) {
				for _, late := range ms(2000, 4500, 5500, 6500, 8000, 12000) {
					all = append(all, realGives{waits, before, then, late, nil})
				}
			}
		}
	}
	return all
}

func (r *realRig) givesUpAfterASlowLook(t *testing.T, w realGives, mode string) {
	t.Helper()
	isAsked, isLooked := false, false
	r.real.treat = func(c *realCall, _ int) *realTreatment {
		switch {
		case c.verb == native.RoleCallVerbClaim && r.since() > 80*time.Second && !isAsked:
			if isAsked = true; w.waits > 0 {
				return &realTreatment{answer: realTold(w.waits)}
			}
			return &realTreatment{loseRequest: true}
		case c.verb == native.RoleCallVerbRead && isAsked && !isLooked:
			isLooked = true
			return &realTreatment{answerLate: w.answer}
		}
		return nil
	}
	other := r.real.other(otherSession)
	epoch := other.claim(reviewer, soft, 0).HolderEpoch
	r.start(t)
	after(realLook - w.before)
	r.asks(t, false)
	after(w.before + w.after)
	other.ends(t, epoch, mode)
}

func TestRealServiceAStoredClaimWhoseConfirmationIsLostHoldsTheRole(t *testing.T) {
	const milli, second = time.Millisecond, time.Second
	got, not := realEnds(mySession, lost, held), realEnds("", lost, lost)
	runs := []realGives{
		{waits: 0, before: 2 * second, after: 1500 * milli, answer: 12 * second, want: &got},
		{waits: 5000, before: 2 * second, after: 1500 * milli, answer: 12 * second, want: &got},
		{waits: 0, before: 2 * second, after: 1500 * milli, answer: 2 * second, want: &got},
		{waits: 5000, before: 2 * second, after: 1500 * milli, answer: 2 * second, want: &not},
	}
	playEachReal(t, runs, everyRealGives(), func(t *testing.T, r *realRig, w realGives) {
		stored := r.storesFrom(80*time.Second, false)
		r.givesUpAfterASlowLook(t, w, release)
		after(30 * time.Second)
		first := r.real.leaseOf(reviewer).Epoch
		after(15 * time.Minute)
		end := not
		if *stored != 0 {
			end = got
		}
		if w.want != nil {
			end = *w.want
		}
		r.wantEnd(t, end)
		if now := r.real.leaseOf(reviewer).Epoch; now != first {
			t.Errorf("the epoch is %d in the end, and was %d after the claim that was stored", now, first)
		}
	})
}

func TestRealServiceARoleThatIsHandedBackAfterASlowLookIsHeld(t *testing.T) {
	const milli, second = time.Millisecond, time.Second
	back, works := realEnds(mySession, lost, pendingNow, held), realEnds(otherSession, lost, lost)
	runs := []realGives{
		{waits: 0, before: 2 * second, after: 1500 * milli, answer: 8 * second, want: &back},
		{waits: 0, before: 4 * second, after: 500 * milli, answer: 6500 * milli, want: &back},
		{waits: 5000, before: 400 * milli, after: 500 * milli, answer: 6500 * milli, want: &back},
		{waits: 5000, before: 4 * second, after: 100 * milli, answer: 12 * second, want: &back},
		{waits: 0, before: 4 * second, after: 4500 * milli, answer: 2 * second, want: &works},
	}
	playEachReal(t, runs, everyRealGives(), func(t *testing.T, r *realRig, w realGives) {
		r.givesUpAfterASlowLook(t, w, handBack)
		after(11 * time.Minute)
		end := back
		if r.keepsTheRole(w) {
			end = works
		}
		if w.want != nil && !slices.Equal(w.want.words, end.words) {
			t.Errorf("by its calls the order ends with %q, and the table says %q", end.words, w.want.words)
		}
		r.wantEnd(t, end)
	})
}

func (r *realRig) keepsTheRole(w realGives) bool {
	r.real.mu.Lock()
	defer r.real.mu.Unlock()
	var claims, looks []time.Duration
	for _, c := range r.real.calls {
		switch at := c.at.Sub(r.real.begin); {
		case c.session != mySession || at < 80*time.Second:
		case c.verb == native.RoleCallVerbClaim:
			claims = append(claims, at)
		case c.verb == native.RoleCallVerbRead:
			looks = append(looks, at)
		}
	}
	isRefused := len(claims) > 1 && claims[1]+lag < realLook+w.after
	isSettled := w.waits > 0 && claims[0]+2*lag < looks[0]
	heard := looks[0] + 2*lag + w.answer
	isOvertaken := len(claims) > 1 && claims[1] <= heard || len(looks) > 1 && looks[1]+2*lag < heard
	return isRefused || isSettled && !isOvertaken
}

func TestRealServiceAClaimWinsUnheardAndNothingIsAnsweredForHalfAnHour(t *testing.T) {
	const outage = 30 * time.Minute
	for _, beats := range []bool{true, false} {
		for _, breaks := range []bool{true, false} {
			for _, first := range []string{native.RoleCallVerbRead, native.RoleCallVerbClaim} {
				for _, asks := range []bool{false, true} {
					t.Run(fmt.Sprintf("heartbeats arrive %v, the connection breaks at the end %v, a %s is answered first, the host asks once more %v", beats, breaks, first, asks), func(t *testing.T) {
						playReal(t, func(t *testing.T, r *realRig) {
							isHeard := false
							r.real.treat = func(c *realCall, n int) *realTreatment {
								switch {
								case c.verb == native.RoleCallVerbClaim && n == 1:
									return &realTreatment{loseAnswer: true}
								case c.verb == native.HeartbeatVerb:
									return &realTreatment{loseRequest: !beats && r.since() < outage}
								case r.since() < outage || c.verb != first && !isHeard:
									return &realTreatment{loseRequest: true}
								}
								isHeard = true
								return nil
							}
							r.start(t)
							after(10 * time.Minute)
							r.wantHolder(t, reviewer, mySession)
							if asks {
								r.asks(t, false)
							}
							after(outage - r.since())
							if breaks {
								r.real.breaks()
							}
							r.real.send(reviewer, "waits")
							after(10 * time.Minute)
							r.wantEnd(t, realEnds(mySession, still, held, moves))
							wantTexts(t, r.rig, reviewer, "waits")
							r.wantAllRead(t, reviewer)
						}, reviewer)
					})
				}
			}
		}
	}
}

func TestRealServiceAnotherKeepsTheRoleForTenMinutes(t *testing.T) {
	const kept = 10 * time.Minute
	works := realEnds(otherSession, lost, lost)
	for _, run := range []struct {
		name               string
		session            string
		byForce, handsBack bool
		backEvery          time.Duration
		least, most        int
		want               realEnd
	}{
		{"another session works on", otherSession, false, false, 0, 1, 1, works},
		{"it hands the role back every 4 minutes, and claims it again after 10 seconds", otherSession, false, false, 4 * time.Minute, 1, 1, works},
		{"it hands the role back every 30 seconds, and claims it again after 10 seconds", otherSession, false, false, 30 * time.Second, 1, 1, works},
		{"it takes the role back by force", otherSession, true, false, 0, 1, 1, realEnds(otherSession, lost, held, lost)},
		{"it has just handed the role back", otherSession, false, true, 0, 5, 13, realEnds(mySession, lost, pendingNow, held)},
		{"another process of this session works on", mySession, false, false, 0, 8, 16, realEnds(mySession, pendingNow, pendingNow)},
	} {
		t.Run(run.name, func(t *testing.T) {
			playReal(t, func(t *testing.T, r *realRig) {
				b := r.real.other(run.session)
				epoch := b.claim(reviewer, hard, 0).HolderEpoch
				r.start(t)
				after(10 * time.Second)
				from := r.since()
				if run.handsBack {
					b.ends(t, epoch, handBack)
				}
				r.asks(t, run.byForce)
				backAt, isBack := from+run.backEvery, false
				for r.since() < from+kept {
					after(time.Second)
					switch l := r.real.leaseOf(reviewer); {
					case run.byForce && l.Holder != nil && l.Holder.Session == mySession:
						after(2 * time.Second)
						b.claim(reviewer, hard, 0)
					case run.backEvery == 0 || r.since() < backAt:
					case !isBack:
						b.ends(t, epoch, handBack)
						isBack, backAt = true, backAt+10*time.Second
					default:
						epoch = b.claim(reviewer, soft, 0).HolderEpoch
						isBack, backAt = false, backAt+run.backEvery-10*time.Second
					}
				}
				r.wantEnd(t, run.want)
				if h := r.real.leaseOf(reviewer).Holder; run.session == mySession && (h == nil || h.Process != b.process) {
					t.Errorf("the role has %+v, want the other process", h)
				}
				if n := r.claimsSince(from); n < run.least || n > run.most {
					t.Errorf("%d claims go out in ten minutes, want %d to %d", n, run.least, run.most)
				}
			}, reviewer)
		})
	}
}

func (r *realRig) claimsSince(from time.Duration) (n int) {
	r.real.mu.Lock()
	defer r.real.mu.Unlock()
	for _, c := range r.real.calls {
		if c.verb == native.RoleCallVerbClaim && c.at.Sub(r.real.begin) >= from && strings.Contains(c.body, fmt.Sprintf("%q", myProcess)) {
			n++
		}
	}
	return n
}

func TestRealServiceALateClaimByForceLeavesTheRoleToTheSessionAtWork(t *testing.T) {
	t.Parallel()
	for _, late := range ms(3000, 8000, 20000) {
		t.Run(late.String(), func(t *testing.T) {
			playReal(t, func(t *testing.T, r *realRig) {
				r.real.losesFirst(native.RoleCallVerbClaim, realTreatment{requestLate: late})
				r.start(t)
				after(time.Second)
				r.asks(t, true)
				after(time.Second)
				other := r.real.other(otherSession)
				epoch := other.claim(reviewer, soft, 0).HolderEpoch
				after(20 * time.Minute)
				if now := r.wantHolder(t, reviewer, otherSession); now != epoch {
					t.Errorf("the other session holds the epoch %d, want %d as before", now, epoch)
				}
				wantHeard(t, r.rig, reviewer, lost)
				tenureLostTo(t, r.rig, reviewer, otherSession)
			})
		})
	}
}
