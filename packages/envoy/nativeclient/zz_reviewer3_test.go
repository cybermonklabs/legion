
// Third set of tests for the review of cybermonklabs/legion#15040, at dd74775ed06a9795936af719a6c282921cf80509.
// Copy this file into packages/envoy/nativeclient as reviewer3_test.go, beside the first set (reviewer-tests-15040.go.txt), whose helpers hi, hiKeeps and hiUnavailable it uses.
// TestWordsWithEvents plays the host's words with a lost connection or a change of the rights among them: 1,908 sequences, 74,412 plays, about seven minutes.
// It logs what it finds. A line that begins with INFO is no fault.
// EV="other;late;2;1s;force soft other" go test -run TestShowEvents -v prints one play.
package nativeclient_test

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// eventSequences are the host's words with a lost connection or a change of the rights among them:
// one such event in up to three words, and two in up to two.
func eventSequences() (all [][]string) {
	words, events := []string{"soft", "force", "release", "back"}, []string{"break", "other", "narrow"}
	var grow func(p []string, w, e, maxW, maxE int)
	seen := map[string]bool{}
	grow = func(p []string, w, e, maxW, maxE int) {
		if e == maxE && w > 0 && !seen[fmt.Sprint(p)] {
			seen[fmt.Sprint(p)] = true
			all = append(all, slices.Clone(p))
		}
		if w < maxW {
			for _, x := range words {
				grow(append(p, x), w+1, e, maxW, maxE)
			}
		}
		if e < maxE {
			for _, x := range events {
				grow(append(p, x), w, e+1, maxW, maxE)
			}
		}
	}
	grow(nil, 0, 0, 3, 1)
	grow(nil, 0, 0, 2, 2)
	return all
}

func TestWordsWithEvents(t *testing.T) {
	all := eventSequences()
	gaps := []time.Duration{time.Second}
	if os.Getenv("GAPS") != "" {
		gaps = []time.Duration{100 * time.Millisecond, 6 * time.Second}
	}
	var mu sync.Mutex
	kinds, first, n := map[string]int{}, map[string]string{}, 0
	t.Run("all", func(t *testing.T) {
		for _, start := range []string{"free", "other", "mine"} {
			for _, fault := range []string{"none", "request lost", "answer lost", "late", "unavailable"} {
				for at := 1; at <= 3; at++ {
					if fault == "none" && at > 1 {
						continue
					}
					for _, gap := range gaps {
						t.Run(fmt.Sprint(start, fault, at, gap), func(t *testing.T) {
							t.Parallel()
							for _, seq := range all {
								synctest.Test(t, func(t *testing.T) {
									bad := playEvents(t, start, fault, at, gap, seq)
									mu.Lock()
									n++
									name := fmt.Sprintf("%s, %s at call %d, %s apart: %v", start, fault, at, gap, seq)
									for _, b := range bad {
										kinds[b]++
										if was, ok := first[b]; !ok || len(name) < len(was) {
											first[b] = name
										}
									}
									mu.Unlock()
								})
							}
						})
					}
				}
			}
		}
	})
	names := make([]string, 0, len(kinds))
	for k := range kinds {
		names = append(names, k)
	}
	sort.Strings(names)
	t.Logf("EVENTS %d sequences, %d runs", len(all), n)
	for _, k := range names {
		t.Logf("EVENTS %d x %s <= %s", kinds[k], k, first[k])
	}
}

var showRig func(*rig)

func playEvents(t *testing.T, start, fault string, at int, gap time.Duration, seq []string) (bad []string) {
	r := newRig(t)
	if start == "mine" {
		r = newRig(t, planner)
	}
	if start == "other" {
		r.svc.take(planner)
	}
	calls, armed := 0, false
	r.svc.treat = func(q request, _ int) *treatment {
		if !armed || q.Verb != native.RoleCallVerbClaim && q.Verb != native.RoleCallVerbRead && q.Verb != native.RoleCallVerbRelease {
			return nil
		}
		if calls++; calls != at {
			return nil
		}
		switch fault {
		case "request lost":
			return &treatment{loseRequest: true}
		case "answer lost":
			return &treatment{loseAnswer: true}
		case "late":
			return &treatment{delay: 3 * time.Second}
		case "unavailable":
			return hiUnavailable(q.Verb, 20*time.Second)
		}
		return nil
	}
	r.start(t)
	after(time.Second)
	r.svc.with(func() { armed = true })
	type state struct {
		at        time.Time
		want      bool
		byForce   bool
		authority string
	}
	now := state{want: start == "mine", authority: "full"}
	states := []state{now}
	heardBefore := 0
	for _, w := range seq {
		now.at = time.Now()
		switch w {
		case "soft":
			now.want, now.byForce = true, false
			heardBefore = len(r.host.heard(planner))
			_ = r.Claim(planner, false)
		case "force":
			now.want, now.byForce = true, true
			heardBefore = len(r.host.heard(planner))
			_ = r.Claim(planner, true)
		case "release":
			now.want, now.byForce = false, false
			r.Release(planner)
		case "back":
			now.want, now.byForce = false, false
			r.HandBack(planner)
		case "break":
			r.svc.lose(nil)
		case "other", "narrow":
			if now.authority == w {
				w = "full"
			}
			now.authority = w
			r.SetRights(rights(w))
		}
		states = append(states, now)
		after(gap)
	}
	after(16 * time.Minute)
	if showRig != nil {
		showRig(r)
	}
	last := now
	l := r.svc.leaseOf(planner)
	mine := l.session == mySession && !l.free && !l.handedBack
	allowed := last.authority != "narrow"
	stateAt := func(when time.Time) (s state, edge bool) {
		s = states[0]
		for _, x := range states[1:] {
			if !x.at.After(when) {
				s, edge = x, x.at.Equal(when)
			}
		}
		return s, edge
	}
	saw := map[string]bool{}
	note := func(what string) {
		if !saw[what] {
			saw[what] = true
			bad = append(bad, what)
		}
	}
	r.svc.with(func() {
		for _, q := range r.svc.requests {
			if q.Verb == native.HeartbeatVerb {
				continue
			}
			s, edge := stateAt(q.At)
			if edge {
				continue
			}
			if q.Authority != s.authority {
				note("a " + q.Verb + " goes out under replaced rights")
			}
			if q.Verb == native.RoleCallVerbClaim && q.claim.Mode == native.RoleClaimModeHard && !s.byForce {
				note("a claim by force goes out that the host no longer asks for")
			}
			if q.Verb == native.RoleCallVerbClaim && !s.want {
				note("a claim goes out for a role that the host gave up")
			}
		}
	})
	heard := r.host.heard(planner)
	var words []nativeclient.WordKind
	for _, w := range heard {
		if w != nativeclient.WordStill && w != nativeclient.WordMoves {
			words = append(words, w)
		}
	}
	word := nativeclient.WordKind("nothing")
	if len(words) > 0 {
		word = words[len(words)-1]
	}
	lost := slices.Contains(heard[min(heardBefore, len(heard)):], nativeclient.WordLost)
	switch {
	case !last.want && mine:
		note("the host gave the role up last, and the session holds it")
	case last.want && !allowed && mine:
		note("the rights do not reach the role, and the session holds it")
	case last.want && !allowed && word != nativeclient.WordNotAllowed && !lost:
		note("the rights do not reach the role, and the host last heard " + string(word))
	case last.want && allowed && !mine && !lost:
		note("the host wants the role and heard no loss, and the session does not hold it; the last word was " + string(word))
	case last.want && allowed && mine && word != nativeclient.WordHeld:
		note("the session holds the role, and the host last heard " + string(word))
	case last.want && allowed && !mine && lost && word != nativeclient.WordLost:
		note("the role is lost, and the host last heard " + string(word))
	}
	if last.want && lost && !mine && l.session != otherSession {
		note("INFO the host heard a loss, and nobody holds the role")
	}
	return bad
}

// EV="start;fault;at;gap;word word word" prints one play of TestWordsWithEvents.
func TestShowEvents(t *testing.T) {
	f := strings.Split(os.Getenv("EV"), ";")
	if len(f) != 5 {
		t.Skip("no EV")
	}
	at, _ := strconv.Atoi(f[2])
	gap, _ := time.ParseDuration(f[3])
	hi(t, func(t *testing.T) {
		showRig = func(r *rig) {
			r.svc.with(func() {
				for _, q := range r.svc.requests {
					if q.Verb == native.HeartbeatVerb && q.At.After(time.Date(2000, 1, 1, 0, 2, 0, 0, time.UTC)) {
						continue
					}
					t.Logf("SHOW %s %s %s mode=%s epoch=%d", q.At.Format("04:05.00"), q.Verb, q.Authority, q.claim.Mode+q.release.Mode, q.Epoch)
				}
			})
			t.Logf("SHOW heard %q lease %+v", r.host.heard(planner), r.svc.leaseOf(planner))
		}
		defer func() { showRig = nil }()
		t.Logf("SHOW bad %q", playEvents(t, f[0], f[1], at, gap, strings.Fields(f[4])))
	})
}
