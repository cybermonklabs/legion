package nativeclient_test

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestE51ZZAnyEnding(t *testing.T) {
	first, count := uint64(1), uint64(3000)
	if a, b, ok := strings.Cut(cmp.Or(os.Getenv("ZZ_SEEDS"), "1+6000"), "+"); ok {
		first, _ = strconv.ParseUint(a, 10, 64)
		count, _ = strconv.ParseUint(b, 10, 64)
	}
	wrongs, owing, gave, kept := 0, 0, 0, 0
	for seed := first; seed < first+count; seed++ {
		var wrong []string
		story := []string{}
		synctest.Test(t, func(t *testing.T) {
			d := rand.New(rand.NewPCG(seed, 51))
			r := newRig(t, reviewer)
			r.host.answers = func(*given) *nativeclient.Answer { return nil }
			for _, text := range []string{"one", "two", "three"} {
				r.svc.store(reviewer, text)
			}
			r.start(t)
			after(23 * time.Second)
			zero := time.Now()
			tell := func(format string, a ...any) {
				story = append(story, fmt.Sprintf("%07.3f ", time.Since(zero).Seconds())+fmt.Sprintf(format, a...))
			}
			share := []int{0, 15, 35, 60}[d.IntN(4)]
			ending, readFor := false, time.Duration(0)
			land := map[int]time.Time{}
			claims, faulted, offline, scene := 0, time.Time{}, false, false
			answeredAt, sentClaims := map[int]time.Time{}, map[int]time.Time{}
			releaseFault := time.Time{}
			r.svc.with(func() {
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.HeartbeatVerb {
						return nil
					}
					if q.Verb == native.RoleCallVerbClaim {
						claims++
						land[claims], sentClaims[claims] = time.Now().Add(lag), time.Now()
						answeredAt[claims] = time.Now().Add(2*lag + time.Millisecond)
						if scene && !ending && d.IntN(10) < 7 {
							late := time.Duration(200+d.IntN(2300)) * time.Millisecond
							land[claims], answeredAt[claims] = land[claims].Add(late), answeredAt[claims].Add(late)
							story = append(story, "    claim lands late "+late.String())
							return &treatment{delay: late}
						}
					}
					if ending {
						if q.Verb == native.RoleCallVerbRead {
							return &treatment{delay: readFor}
						}
						return nil
					}
					if d.IntN(100) >= share {
						return nil
					}
					if q.Verb == native.RoleCallVerbReceipt || q.Verb == native.RoleCallVerbRefuse {
						faulted = time.Now()
					}
					if q.Verb == native.RoleCallVerbRelease {
						releaseFault = time.Now()
					}
					short := time.Duration(50+d.IntN(2500)) * time.Millisecond
					switch d.IntN(4) {
					case 0:
						if q.Verb == native.RoleCallVerbClaim {
							delete(land, claims)
							delete(answeredAt, claims)
						}
						story = append(story, "    lost request "+q.Verb)
						return &treatment{loseRequest: true}
					case 1:
						story = append(story, "    lost answer "+q.Verb)
						if q.Verb == native.RoleCallVerbClaim {
							delete(answeredAt, claims)
						}
						return &treatment{loseAnswer: true}
					case 2:
						if q.Verb == native.RoleCallVerbClaim {
							land[claims], answeredAt[claims] = land[claims].Add(short), answeredAt[claims].Add(short)
						}
						story = append(story, "    late request "+q.Verb+" "+short.String())
						return &treatment{delay: short}
					}
					story = append(story, "    late answer "+q.Verb+" "+short.String())
					if q.Verb == native.RoleCallVerbClaim {
						answeredAt[claims] = answeredAt[claims].Add(short)
					}
					return &treatment{slowAnswer: short}
				}
			})
			wants, lastForce, others := true, time.Time{}, false
			answered := map[string]time.Time{}
			answer := func(word nativeclient.Answer) {
				if open := r.host.open(reviewer); len(open) > 0 {
					g := open[d.IntN(len(open))]
					for _, o := range open {
						if o.Text == g.Text {
							r.host.answer(o, word)
						}
					}
					if _, ok := answered[g.Text]; !ok {
						answered[g.Text] = time.Now()
					}
					tell("host answers %s", g.Text)
				}
			}
			act := func() {
				switch d.IntN(15) {
				case 0, 1:
					tell("leases lost")
					r.svc.with(func() { delete(r.svc.leases, reviewer) })
				case 2, 3:
					tell("connection breaks")
					r.svc.lose(nil)
				case 4:
					tell("other takes")
					others = true
					r.svc.take(reviewer)
				case 5:
					r.svc.with(func() {
						if l := r.svc.leases[reviewer]; l != nil && l.session != mySession {
							tell("other frees")
							l.free = true
						}
					})
				case 6:
					tell("host claims")
					wants = true
					_ = r.Claim(reviewer, false)
				case 7:
					tell("host claims by force")
					wants, lastForce = true, time.Now()
					_ = r.Claim(reviewer, true)
				case 8, 9:
					tell("host releases")
					wants = false
					r.Release(reviewer)
				case 10:
					tell("host hands back")
					wants = false
					r.HandBack(reviewer)
				case 11, 12:
					answer(nativeclient.Handled)
				case 13:
					answer(nativeclient.Never)
				case 14:
					tell("push")
					r.svc.push(reviewer)
				}
			}
			gaps := []int{0, 5, 80, 400, 1500, 4000}
			for range 1 + d.IntN(6) {
				act()
				if g := gaps[d.IntN(len(gaps))]; g > 0 {
					after(time.Duration(1+d.IntN(g)) * time.Millisecond)
				}
			}
			if d.IntN(2) == 0 {
				r.svc.with(func() { scene = true })
				tell("scene")
				for range 2 + d.IntN(4) {
					switch d.IntN(10) {
					case 0, 1, 2:
						tell("connection breaks")
						r.svc.lose(nil)
					case 3:
						tell("leases lost")
						r.svc.with(func() { delete(r.svc.leases, reviewer) })
					case 4, 5:
						tell("host releases")
						wants = false
						r.Release(reviewer)
					case 6, 7:
						tell("host claims")
						wants = true
						_ = r.Claim(reviewer, false)
					case 8:
						tell("host claims by force")
						wants, lastForce = true, time.Now()
						_ = r.Claim(reviewer, true)
					case 9:
						answer(nativeclient.Handled)
					}
					if d.IntN(3) > 0 {
						after(time.Duration(1+d.IntN(300)) * time.Millisecond)
					}
				}
			}
			bound := []time.Duration{time.Second, 5 * time.Second, 10 * time.Second, 0}[d.IntN(4)]
			wait := map[time.Duration]time.Duration{time.Second: 500 * time.Millisecond, 5 * time.Second: 2500 * time.Millisecond, 10 * time.Second: 5 * time.Second, 0: 10 * time.Second}[bound]
			if bound != time.Second && d.IntN(3) == 0 {
				readFor = wait / 20
			}
			tell("END within %s, read %s", bound, readFor)
			r.svc.with(func() { ending, offline = true, r.svc.conn == nil })
			began, finished := time.Now(), make(chan time.Duration, 1)
			atEnd := r.svc.leaseOf(reviewer)
			go func() {
				ctx, cancel := context.Background(), context.CancelFunc(func() {})
				if bound > 0 {
					ctx, cancel = context.WithTimeout(ctx, bound)
				}
				defer cancel()
				r.End(ctx)
				finished <- time.Since(began)
			}()
			if d.IntN(3) == 0 {
				after(time.Duration(1+d.IntN(int((wait/5)/time.Millisecond))) * time.Millisecond)
				answer(nativeclient.Handled)
			}
			for {
				open := r.host.open(reviewer)
				if len(open) == 0 || d.IntN(2) == 0 || time.Since(began) > wait/5 {
					break
				}
				answer(nativeclient.Handled)
			}
			took := <-finished
			tell("ended")
			after(time.Minute)
			bad := func(format string, a ...any) { wrong = append(wrong, fmt.Sprintf(format, a...)) }
			if most := bound + 20*time.Millisecond; bound > 0 && took > most || took > 15*time.Second+20*time.Millisecond {
				bad("SLOW %s", took)
			}
			if offline {
				return
			}
			if r.svc.presence[myProcess] {
				bad("ALIVE")
			}
			for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
				if q.At.After(began) {
					bad("CLAIM %s after the end began", q.At.Sub(began))
				}
			}
			last := time.Time{}
			r.svc.with(func() {
				for _, at := range land {
					if at.After(last) {
						last = at
					}
				}
			})
			inTime := !last.After(began.Add(wait / 5))
			l := r.svc.leaseOf(reviewer)
			mine := tenureMine(l)
			quiet := len(r.host.open(reviewer)) == 0 && (faulted.IsZero() || faulted.Before(began.Add(-12*time.Second))) && (releaseFault.IsZero() || releaseFault.Before(began.Add(-12*time.Second)))
			r.svc.with(func() {
				for i, at := range sentClaims {
					if when, ok := answeredAt[i]; (!ok || when.After(began)) && at.After(began.Add(-13*time.Minute)) {
						quiet = false
					}
				}
			})
			if quiet && took > 1500*time.Millisecond && took > wait/5 && len(answered) == 0 {
				bad("LONG %s and nothing was open", took)
			}
			if !wants && inTime && mine && !l.handedBack && (releaseFault.IsZero() || releaseFault.Before(began.Add(-6*time.Second))) {
				bad("KEPT %+v", l)
			}
			if !wants {
				gave++
			} else if tenureMine(atEnd) {
				kept++
			}
			gives, before := false, false
			for _, q := range r.svc.sent(native.RoleCallVerbRelease, reviewer) {
				gives, before = gives || !q.At.Before(began), before || q.At.Before(began)
			}
			if wants && gives && !before && (l.free || l.handedBack) && l.session == mySession {
				bad("FREED %+v", l)
			}
			if wants && !tenureMine(atEnd) && atEnd.session == otherSession && !atEnd.free && mine && lastForce.IsZero() {
				bad("TAKEN %+v", l)
			}
			if inTime && !others && (tenureMine(atEnd) || last.After(began)) && l.session == mySession {
				owing++
				r.svc.with(func() {
					for _, m := range r.svc.mail[reviewer] {
						if !faulted.IsZero() && faulted.After(began.Add(-6*time.Second)) {
							continue
						}
						for text, at := range answered {
							if strings.Contains(m.copy.Body, "e-"+text+"\"") && !at.After(began.Add(wait/5)) {
								bad("LEFT %s", text)
							}
						}
					}
				})
			}
			if len(wrong) > 0 {
				lines := []string{}
				for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRefuse, native.RoleCallVerbRelease} {
					for _, q := range r.svc.sent(verb, reviewer) {
						if q.At.After(zero.Add(-time.Second)) {
							e := ""
							if q.Epoch != 0 {
								e = fmt.Sprint("/", q.Epoch%1000)
							}
							lines = append(lines, fmt.Sprintf("%07.3f %s%s", q.At.Sub(zero).Seconds(), verb, e))
						}
					}
				}
				slices.Sort(lines)
				for _, w := range wordsOf(r, reviewer) {
					who := ""
					if w.Holder != nil {
						who = " by " + w.Holder.Session[len(w.Holder.Session)-4:]
					}
					lines = append(lines, fmt.Sprintf("HEARD %07.3f %s%s", w.At.Sub(zero).Seconds(), w.Kind, who))
				}
				for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
					lines = append(lines, fmt.Sprintf("CLAIM %07.3f %s epoch %v", q.At.Sub(zero).Seconds(), q.claim.Mode, q.claim.IfEpoch))
				}
				wrong = append(wrong, fmt.Sprintf("| took %s, last claim lands %s after the end began | CALLS %s", took, last.Sub(began), strings.Join(lines, "; ")))
			}
		})
		if len(wrong) > 0 {
			wrongs++
			t.Errorf("SEED %d | %s | STORY %s", seed, strings.Join(wrong, " | "), strings.Join(story, "; "))
		}
	}
	t.Logf("ANYEND %d played: %d where messages are judged, %d where the host had given the role up, %d where it wanted and had it; %d wrong", count, owing, gave, kept, wrongs)
}
