package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	wordClaim   = "claim"
	wordForce   = "claim by force"
	wordRelease = "release"
	wordBack    = "hand back"

	eventBreak  = "the connection breaks"
	eventOther  = "other rights that see the role, or back"
	eventNarrow = "rights that do not see it, or back"
)

var wordsFaults = map[string]func(verb string) *treatment{
	"the request is lost":    func(string) *treatment { return &treatment{loseRequest: true} },
	"the answer is lost":     func(string) *treatment { return &treatment{loseAnswer: true} },
	"the request comes late": func(string) *treatment { return &treatment{delay: 3 * time.Second} },
	"unavailable":            func(verb string) *treatment { return &treatment{answer: unavailable(verb, 20*time.Second)} },
	"unreadable":             func(string) *treatment { return &treatment{answer: []byte("{}")} },
}

func wordsSequences(words, events int) (all [][]string) {
	var grow func(sequence []string, words, events int)
	grow = func(sequence []string, words, events int) {
		if words == 0 && events == 0 {
			all = append(all, slices.Clone(sequence))
		}
		if words > 0 {
			for _, word := range []string{wordClaim, wordForce, wordRelease, wordBack} {
				grow(append(sequence, word), words-1, events)
			}
		}
		if events > 0 {
			for _, event := range []string{eventBreak, eventOther, eventNarrow} {
				grow(append(sequence, event), words, events-1)
			}
		}
	}
	grow(nil, words, events)
	return all
}

type wordsPlay struct {
	holder string
	fault  string
	at     int
	pause  time.Duration
}

func playWords(t *testing.T, search *nativeclient.Search, sequences [][]string, calls int, pauses ...time.Duration) {
	var plays []wordsPlay
	for _, holder := range []string{"nobody", "another session", "this session"} {
		for _, pause := range pauses {
			plays = append(plays, wordsPlay{holder: holder, fault: "nothing", pause: pause})
			for fault := range wordsFaults {
				for at := range calls {
					if at == 3 && pause == 0 && holder == "this session" {
						continue
					}
					plays = append(plays, wordsPlay{holder, fault, at + 1, pause})
				}
			}
		}
	}
	for _, p := range plays {
		t.Run(fmt.Sprintf("%s holds it, %s at call %d, %s apart", p.holder, p.fault, p.at, p.pause), func(t *testing.T) {
			t.Parallel()
			reached, ends := 0, search.Part()
			for _, sequence := range sequences {
				synctest.Test(t, func(t *testing.T) {
					if p.play(search.Listens(t, fmt.Sprintf("%q", sequence)), sequence) >= p.at {
						reached++
					}
				})
			}
			search.Plays.Add(int64(len(sequences)))
			if reached == 0 {
				t.Errorf("none of %d sequences makes %d calls, so none meets the fault", len(sequences), p.at)
			}
			ends()
		})
	}
}

func TestEverySequenceOfTheHostsWords(t *testing.T) {
	t.Parallel()
	most, calls := 2, 3
	if *everyCall {
		most, calls = 4, 4
	}
	search := nativeclient.NewSearch(t, "sequences of up to %d words, without a fault and with each one up to call %d", most, calls)
	var sequences [][]string
	for words := range most {
		sequences = append(sequences, wordsSequences(words+1, 0)...)
	}
	playWords(t, search, sequences, calls, 0, time.Second, 5*time.Second)
}

func TestEverySequenceOfTheHostsWordsAndEvents(t *testing.T) {
	t.Parallel()
	lengths, calls := [][2]int{{1, 1}}, 1
	if *everyCall {
		lengths, calls = append(lengths, [][2]int{{2, 1}, {3, 1}, {1, 2}, {2, 2}}...), 3
	}
	var sequences [][]string
	var names []string
	for _, n := range lengths {
		sequences = append(sequences, wordsSequences(n[0], n[1])...)
		names = append(names, fmt.Sprintf("%d+%d", n[0], n[1]))
	}
	search := nativeclient.NewSearch(t, "sequences of %s words and events, without a fault and with each one up to call %d", strings.Join(names, ", "), calls)
	playWords(t, search, sequences, calls, time.Second)
}

type wordsState struct {
	since          time.Time
	wants, byForce bool
	authority      string
}

func (p wordsPlay) play(t testing.TB, sequence []string) (calls int) {
	r := newRig(t)
	switch p.holder {
	case "another session":
		r.svc.take(planner)
	case "this session":
		r = newRig(t, planner)
	}
	armed := false
	r.svc.treat = func(q request, _ int) *treatment {
		if !armed || !slices.Contains([]string{native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbRelease}, q.Verb) {
			return nil
		}
		if calls++; calls != p.at {
			return nil
		}
		return wordsFaults[p.fault](q.Verb)
	}
	r.start(t)
	after(time.Second)
	r.svc.with(func() { armed = true })

	now := wordsState{wants: p.holder == "this session", authority: "full"}
	states, asked, events, last := []wordsState{now}, 0, false, ""
	change := func(authority string) {
		if now.authority == authority {
			authority = "full"
		}
		now.authority = authority
		r.SetRights(rights(authority))
	}
	for i, step := range sequence {
		if i > 0 && p.pause > 0 {
			after(p.pause)
		}
		now.since = time.Now()
		switch step {
		case wordClaim, wordForce:
			last, now.wants, now.byForce, asked = step, true, step == wordForce, len(r.host.heard(planner))
			tenureClaim(t, r, planner, now.byForce)
		case wordRelease:
			last, now.wants, now.byForce = step, false, false
			r.Release(planner)
		case wordBack:
			last, now.wants, now.byForce = step, false, false
			r.HandBack(planner)
		case eventBreak:
			events = true
			r.svc.lose(nil)
		case eventOther:
			events = true
			change("other")
		case eventNarrow:
			events = true
			change("narrow")
		}
		states = append(states, now)
	}
	if after(4 * time.Minute); events {
		after(12 * time.Minute)
	}

	forced := false
	r.svc.with(func() {
		for _, q := range r.svc.requests {
			if q.Verb == native.HeartbeatVerb {
				continue
			}
			hard := q.Verb == native.RoleCallVerbClaim && q.claim.Mode == native.RoleClaimModeHard
			forced = forced || hard
			i := len(states) - 1
			for ; states[i].since.After(q.At); i-- {
			}
			state := states[i]
			switch {
			case state.since.Equal(q.At):
			case q.Authority != state.authority:
				t.Errorf("%q: a %s goes out under the rights %q, which are replaced", sequence, q.Verb, q.Authority)
			case hard && !state.byForce:
				t.Errorf("%q: a claim by force goes out %s after the host's last word, which did not ask for it", sequence, q.At.Sub(state.since))
			case q.Verb == native.RoleCallVerbClaim && !state.wants:
				t.Errorf("%q: a claim goes out %s after the host gave the role up", sequence, q.At.Sub(state.since))
			}
		}
	})

	p.spins(t, r, sequence, states)

	l, words := r.svc.leaseOf(planner), []nativeclient.WordKind{}
	for _, word := range r.host.heard(planner)[asked:] {
		if word != nativeclient.WordStill && word != nativeclient.WordMoves {
			words = append(words, word)
		}
	}
	heard := nativeclient.WordKind("nothing")
	if len(words) > 0 {
		heard = words[len(words)-1]
	} else if asked > 0 {
		heard = r.host.heard(planner)[asked-1]
	}
	mine, reaches, lost := tenureMine(l), now.authority != "narrow", slices.Contains(words, nativeclient.WordLost)
	switch {
	case !now.wants && mine:
		t.Errorf("%q: the session still holds the role: %+v", sequence, l)
	case !now.wants:
	case !reaches && mine:
		t.Errorf("%q: the session holds a role that its rights do not reach: %+v", sequence, l)
	case !reaches && heard != nativeclient.WordNotAllowed && !lost:
		t.Errorf("%q: the rights do not reach the role, and the host heard %q at last", sequence, heard)
	case !reaches:
	case mine && heard != nativeclient.WordHeld:
		t.Errorf("%q: the session holds the role, and the host heard %q at last", sequence, heard)
	case mine && !events && last == wordClaim && p.holder == "another session" && !forced:
		t.Errorf("%q: the role is taken from the other session: %+v", sequence, l)
	case !mine && heard != nativeclient.WordLost:
		t.Errorf("%q: the session does not hold the role, and the host heard %q at last", sequence, heard)
	case !mine && !events && (last == wordForce || l.session != otherSession):
		t.Errorf("%q: the session does not hold the role: %+v", sequence, l)
	}
	return calls
}

func (p wordsPlay) spins(t testing.TB, r *rig, sequence []string, states []wordsState) {
	const pause = time.Second
	r.svc.with(func() {
		last, quick, claims := map[string]time.Time{}, map[string]int{}, 0
		for _, q := range r.svc.requests {
			if !slices.Contains([]string{native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbRelease}, q.Verb) {
				continue
			}
			before, again := last[q.Verb]
			last[q.Verb] = q.At
			if again && q.At.Sub(before) < pause {
				quick[q.Verb]++
			}
			causes := 0
			for i, step := range sequence {
				switch {
				case states[i+1].since.After(q.At):
				case slices.Contains([]string{eventBreak, eventOther, eventNarrow}, step):
					causes += 2
				default:
					causes++
				}
			}
			if q.Verb == native.RoleCallVerbRead {
				causes += claims
			}
			if q.Verb == native.RoleCallVerbClaim {
				claims++
			}
			if quick[q.Verb] > causes {
				t.Errorf("%q: %d times a %s goes again within %s, and %d causes came", sequence, quick[q.Verb], q.Verb, pause, causes)
				return
			}
		}
	})
}
