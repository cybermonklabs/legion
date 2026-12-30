package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type wordsPlay struct {
	holder string
	fault  string
	at     int
	pause  time.Duration
}

var wordsFaults = map[string]func(verb string) *treatment{
	"the request is lost":    func(string) *treatment { return &treatment{loseRequest: true} },
	"the answer is lost":     func(string) *treatment { return &treatment{loseAnswer: true} },
	"the request comes late": func(string) *treatment { return &treatment{delay: 3 * time.Second} },
	"unavailable":            func(verb string) *treatment { return &treatment{answer: unavailable(verb, 20*time.Second)} },
	"unreadable":             func(string) *treatment { return &treatment{answer: []byte("{}")} },
}

func TestEverySequenceOfTheHostsWords(t *testing.T) {
	t.Parallel()
	most := 2
	if *everyCall {
		most = 4
	}
	var sequences [][]string
	for last := [][]string{nil}; most > 0; most-- {
		var longer [][]string
		for _, sequence := range last {
			for _, word := range []string{"claim", "claim by force", "release", "hand back"} {
				longer = append(longer, append(slices.Clone(sequence), word))
			}
		}
		sequences, last = append(sequences, longer...), longer
	}
	var plays []wordsPlay
	for _, holder := range []string{"nobody", "another session", "this session"} {
		for _, pause := range []time.Duration{0, time.Second, 5 * time.Second} {
			plays = append(plays, wordsPlay{holder: holder, pause: pause})
			for fault := range wordsFaults {
				for at := range 4 {
					plays = append(plays, wordsPlay{holder, fault, at + 1, pause})
				}
			}
		}
	}
	for _, p := range plays {
		t.Run(fmt.Sprintf("%s holds it, %s at call %d, %s apart", p.holder, p.fault, p.at, p.pause), func(t *testing.T) {
			t.Parallel()
			for _, sequence := range sequences {
				synctest.Test(t, func(t *testing.T) { p.play(t, sequence) })
			}
		})
	}
}

func (p wordsPlay) play(t *testing.T, sequence []string) {
	r := newRig(t)
	switch p.holder {
	case "another session":
		r.svc.take(reviewer)
	case "this session":
		r = newRig(t, reviewer)
	}
	calls, armed := 0, false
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
	var said time.Time
	for i, word := range sequence {
		if i > 0 && p.pause > 0 {
			after(p.pause)
		}
		said = time.Now()
		switch word {
		case "claim":
			tenureClaim(t, r, reviewer, false)
		case "claim by force":
			tenureClaim(t, r, reviewer, true)
		case "release":
			r.Release(reviewer)
		case "hand back":
			r.HandBack(reviewer)
		}
	}
	after(4 * time.Minute)

	last, forced := sequence[len(sequence)-1], false
	wants := strings.HasPrefix(last, "claim")
	for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
		hard := q.claim.Mode == native.RoleClaimModeHard
		if !q.At.After(said) {
			forced = forced || hard
			continue
		}
		if !wants || hard && last != "claim by force" {
			t.Errorf("%q: a %s claim goes out %s after the last word", sequence, q.claim.Mode, q.At.Sub(said))
		}
	}
	l, heard := r.svc.leaseOf(reviewer), r.host.heard(reviewer)
	mine := tenureMine(l)
	word := nativeclient.WordLost
	if mine {
		word = nativeclient.WordHeld
	}
	switch {
	case !wants && mine:
		t.Errorf("%q: the session still holds the role: %+v", sequence, l)
	case wants && !mine && (last == "claim by force" || l.session != otherSession):
		t.Errorf("%q: the session does not hold the role: %+v", sequence, l)
	case wants && mine && last == "claim" && p.holder == "another session" && !forced:
		t.Errorf("%q: the role is taken from the other session: %+v", sequence, l)
	case wants && (len(heard) == 0 || heard[len(heard)-1] != word):
		t.Errorf("%q: the host heard %q at last, want %q", sequence, heard, word)
	}
}
