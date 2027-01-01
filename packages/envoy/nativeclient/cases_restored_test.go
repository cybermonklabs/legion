package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type restoredCopy struct {
	seq  uint64
	text string
}

func numbered(from uint64, texts ...string) (all []restoredCopy) {
	for i, text := range texts {
		all = append(all, restoredCopy{from + uint64(i), text})
	}
	return all
}

func (s *service) comesBackLocked(r nativeclient.Role, copies ...restoredCopy) {
	s.mailboxes++
	s.mail[r], s.gaps[r] = nil, time.Now().Truncate(time.Millisecond)
	for _, c := range copies {
		s.seq = c.seq
		s.putLocked(r, body(c.text), "envoy.roles.v1.send.session."+otherSession+".c1")
	}
}

func (s *service) readsFromTheStart(r nativeclient.Role) (at []time.Time) {
	for _, q := range s.sent(native.RoleCallVerbCatchup, r) {
		if q.After == 0 {
			at = append(at, q.At)
		}
	}
	return at
}

func restoredRig(t testing.TB, first uint64, texts ...string) *rig {
	r := newRig(t, reviewer)
	r.svc.seq = first - 1
	for _, text := range texts {
		r.svc.store(reviewer, text)
	}
	return r
}

func TestARestoredMailboxIsReadFromTheStart(t *testing.T) {
	t.Parallel()
	mixed := []restoredCopy{{10, "1"}, {48213, "2"}, {48214, "3"}}
	t.Run("the restore comes between two pages", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := restoredRig(t, 48211, "old 1", "old 2", "old 3", "old 4")
			r.svc.pageLooksAt = 2
			r.svc.treat = func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbCatchup && n == 2 {
					r.svc.comesBackLocked(reviewer, mixed...)
				}
				return nil
			}
			r.start(t)
			after(5 * time.Second)
			wantTexts(t, r, reviewer, "old 1", "old 2", "gap", "1", "2", "3")
			readingUnread(t, r, reviewer, 0)
		})
	})
	t.Run("a page after a push shows it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := restoredRig(t, 48211, "old 1", "old 2")
			r.start(t)
			after(5 * time.Second)
			r.svc.with(func() { r.svc.comesBackLocked(reviewer, mixed...) })
			r.svc.push(reviewer)
			after(5 * time.Second)
			wantTexts(t, r, reviewer, "old 1", "old 2", "gap", "1", "2", "3")
			readingUnread(t, r, reviewer, 0)
			if n := len(r.svc.readsFromTheStart(reviewer)); n != 2 {
				t.Errorf("%d reads go from the start, want the first and the one after the restore", n)
			}
		})
	})
	t.Run("the host takes a minute to save the gap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := restoredRig(t, 120, "old")
			r.host.answers = func(g *given) *nativeclient.Answer {
				if g.Text != "gap" {
					return &nativeclient.Handled
				}
				time.AfterFunc(time.Minute, func() { r.host.answer(g, nativeclient.Handled) })
				return nil
			}
			r.start(t)
			after(5 * time.Second)
			r.svc.with(func() { r.svc.comesBackLocked(reviewer, numbered(1, readingTexts(1, 250)...)...) })
			r.svc.push(reviewer)
			after(2 * time.Minute)
			wantTexts(t, r, reviewer, slices.Concat([]string{"old", "gap"}, readingTexts(1, 250))...)
			readingUnread(t, r, reviewer, 0)
			if n := len(r.svc.readsFromTheStart(reviewer)); n != 2 {
				t.Errorf("%d reads go from the start, want the first and the one after the restore", n)
			}
		})
	})
}

func TestCase_G5_ARestoreShowsAnEarlierTime(t *testing.T) {
	t.Parallel()
	mixed := []restoredCopy{{10, "1"}, {48213, "2"}, {48214, "3"}}
	for _, isSaved := range []bool{true, false} {
		for _, behind := range []time.Duration{time.Second, 24 * time.Hour} {
			t.Run(fmt.Sprintf("by %s, and the host has saved the later one %t", behind, isSaved), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := restoredRig(t, 48211, "old 1", "old 2")
					later := time.Now().Add(-time.Hour)
					earlier := later.Add(-behind)
					saves := isSaved
					r.host.answers = func(g *given) *nativeclient.Answer {
						if g.Text == "gap" && !saves {
							return &nativeclient.NotNow
						}
						return &nativeclient.Handled
					}
					r.start(t)
					after(5 * time.Second)
					r.svc.with(func() { r.svc.gaps[reviewer] = later })
					r.svc.push(reviewer)
					after(2 * time.Second)
					wantTexts(t, r, reviewer, "old 1", "old 2", "gap")
					r.svc.with(func() {
						r.svc.comesBackLocked(reviewer, mixed...)
						r.svc.gaps[reviewer] = earlier
					})
					r.svc.push(reviewer)
					after(time.Second)
					r.host.mu.Lock()
					saves = true
					r.host.mu.Unlock()
					began := time.Now()
					after(5 * time.Minute)

					var texts []string
					saved := map[int64]int{}
					for _, g := range r.host.of(reviewer) {
						switch {
						case g.Text != "gap":
							texts = append(texts, g.Text)
						case isSaved || !g.At.Before(began):
							saved[g.Item.Gap.UnixMilli()]++
						}
					}
					if len(saved) != 2 || saved[later.UnixMilli()] != 1 || saved[earlier.UnixMilli()] != 1 {
						t.Errorf("the host saves the gaps %v, want %s and %s once each", saved, later, earlier)
					}
					slices.Sort(texts[min(2, len(texts)):])
					if want := []string{"old 1", "old 2", "1", "2", "3"}; !slices.Equal(texts, want) {
						t.Errorf("the host gets %q, want %q", texts, want)
					}
					if got := r.host.texts(reviewer); isSaved && !slices.Equal(got, []string{"old 1", "old 2", "gap", "gap", "1", "2", "3"}) {
						t.Errorf("the host gets %q, want the new gap before the new messages, and those in order", got)
					}
					readingUnread(t, r, reviewer, 0)
					if n := len(r.svc.readsFromTheStart(reviewer)); n != 3 {
						t.Errorf("%d reads go from the start, want the first and one for each time", n)
					}
				})
			})
		}
	}
}

func TestCase_G5_TwoServersShowTheirTimesInTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := restoredRig(t, 48211, "old")
		one := time.Now().Add(-time.Hour)
		times := []time.Time{one, one.Add(-time.Second), one.Add(-time.Minute)}
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup {
				r.svc.gaps[reviewer] = times[n%len(times)]
			}
			return nil
		}
		r.start(t)
		for i := range 20 {
			after(10 * time.Second)
			r.svc.store(reviewer, fmt.Sprint(i))
			r.svc.push(reviewer)
		}
		after(time.Minute)
		readingUnread(t, r, reviewer, 0)
		gaps := map[int64]int{}
		for _, g := range r.host.of(reviewer) {
			if g.Text == "gap" {
				gaps[g.Item.Gap.UnixMilli()]++
			}
		}
		if len(gaps) != len(times) || slices.ContainsFunc(times, func(at time.Time) bool { return gaps[at.UnixMilli()] != 1 }) {
			t.Errorf("the host gets the gaps %v, want each of %v once", gaps, times)
		}
	})
}

func TestTheHostHearsOfARestoreBeforeTheReadFromTheStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := restoredRig(t, 48211, "old")
		isTold := false
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && q.After == 0 && n > 1 && !isTold {
				isTold = true
				return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(5 * time.Second)
		r.svc.with(func() { r.svc.comesBackLocked(reviewer, numbered(1, "1", "2", "3")...) })
		r.svc.push(reviewer)
		after(time.Second)
		wantTexts(t, r, reviewer, "old", "gap")
		after(13 * time.Minute)
		wantTexts(t, r, reviewer, "old", "gap", "1", "2", "3")
		readingUnread(t, r, reviewer, 0)
	})
}

func TestWhatWaitsGoesBeforeARestoredMailbox(t *testing.T) {
	t.Parallel()
	t.Run("one that the host has no room for", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			old := make([]string, 17)
			for i := range old {
				old[i] = fmt.Sprintf("old %d", i+1)
			}
			r := restoredRig(t, 48211, old...)
			r.host.answers = nil
			r.start(t)
			after(5 * time.Second)
			wantTexts(t, r, reviewer, old[:16]...)
			r.svc.with(func() { r.svc.comesBackLocked(reviewer, numbered(1, "1", "2", "3")...) })
			r.svc.push(reviewer)
			after(5 * time.Second)
			for _, g := range r.host.open(reviewer) {
				r.host.answer(g, nativeclient.Handled)
			}
			after(5 * time.Second)
			wantTexts(t, r, reviewer, slices.Concat(old, []string{"gap", "1", "2", "3"})...)
		})
	})
	for _, run := range []struct {
		name string
		seen time.Duration
		want []string
	}{
		{"after a page that is dropped", 5 * time.Second, []string{"old", "gap", "old", "1", "2", "3"}},
		{"which a push brings by its age", 2 * time.Minute, []string{"old", "old", "gap", "1", "2", "3"}},
	} {
		t.Run("one that the host puts off while the read from the start is out, "+run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := restoredRig(t, 48211, "old")
				r.host.answers = func(g *given) *nativeclient.Answer {
					if g.Text == "gap" {
						return &nativeclient.Handled
					}
					return nil
				}
				isLost := false
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbCatchup && q.After == 0 && isLost {
						return &treatment{delay: 2 * time.Second}
					}
					return nil
				}
				r.start(t)
				after(run.seen)
				r.svc.with(func() {
					isLost = true
					r.svc.comesBackLocked(reviewer, numbered(1, "1", "2", "3")...)
				})
				r.svc.push(reviewer)
				after(time.Second)
				r.host.answer(r.host.nth(reviewer, 1), nativeclient.NotNow)
				after(time.Minute)
				wantTexts(t, r, reviewer, run.want...)
			})
		})
	}
	t.Run("four, and the new numbers go beyond theirs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			old := []string{"old 1", "old 2", "old 3", "old 4"}
			r := restoredRig(t, 17, old...)
			r.host.answers = nil
			r.start(t)
			after(5 * time.Second)
			r.svc.with(func() { r.svc.comesBackLocked(reviewer, numbered(1, readingTexts(1, 25)...)...) })
			r.svc.push(reviewer)
			after(5 * time.Second)
			for range 10 {
				for _, g := range r.host.open(reviewer) {
					r.host.answer(g, nativeclient.Handled)
				}
				after(time.Second)
			}
			wantTexts(t, r, reviewer, slices.Concat(old, []string{"gap"}, readingTexts(1, 25))...)
			readingUnread(t, r, reviewer, 0)
		})
	})
}

// TestTheConnectionBreaksBetweenARestoreAndItsRead holds a limit in its last run: on a new connection a gap that the
// host has not saved waits for its old place, since no page tells a restore from a message that expired.
func TestTheConnectionBreaksBetweenARestoreAndItsRead(t *testing.T) {
	t.Parallel()
	const room = 16
	old := make([]string, room+4)
	for i := range old {
		old[i] = fmt.Sprintf("old %d", i+1)
	}
	for _, run := range []struct {
		name    string
		old     []string
		answers func(*given) *nativeclient.Answer
		want    []string
	}{
		{"the host works on the gap", old[:2], func(g *given) *nativeclient.Answer {
			if g.Text == "gap" {
				return nil
			}
			return &nativeclient.Handled
		}, []string{"gap", "1", "2", "3"}},
		{"the host has put the gap off", old[:2], func(g *given) *nativeclient.Answer {
			if g.Text == "gap" {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		}, []string{"gap", "1", "2", "3", "gap"}},
		{"the host has no room for the gap", old[:room], nil, []string{"1", "2", "3", "gap"}},
		{"the library still holds four that the host has no room for", old, nil, []string{"1", "2", "3", "gap"}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := restoredRig(t, 48211, run.old...)
				r.host.answers = run.answers
				isLost := false
				r.svc.treat = func(q request, _ int) *treatment {
					return &treatment{loseAnswer: isLost && q.Verb == native.RoleCallVerbCatchup && q.After == 0}
				}
				r.start(t)
				after(10 * time.Second)
				given := run.old[:min(room, len(run.old))]
				wantTexts(t, r, reviewer, given...)
				r.svc.with(func() {
					isLost = true
					r.svc.comesBackLocked(reviewer, numbered(1, "1", "2", "3")...)
				})
				r.svc.push(reviewer)
				after(time.Second)
				r.svc.with(func() { isLost = false })
				r.svc.lose(nil)
				hostAnswers(r, handles)
				after(3 * time.Second)
				for _, g := range r.host.open(reviewer) {
					r.host.answer(g, nativeclient.Handled)
				}
				after(time.Minute)
				wantTexts(t, r, reviewer, slices.Concat(given, run.want)...)
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestTwoRestoresInARowBringTwoReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := restoredRig(t, 48211, "old")
		r.svc.pageLooksAt = 2
		losses := 0
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && q.After == 2 && losses == 1 {
				losses++
				r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond)
			}
			return nil
		}
		r.start(t)
		after(5 * time.Second)
		r.svc.with(func() {
			losses++
			r.svc.comesBackLocked(reviewer, numbered(1, "1", "2", "3", "4")...)
		})
		r.svc.push(reviewer)
		after(time.Second)
		wantTexts(t, r, reviewer, "old", "gap", "1", "2", "gap")
		after(time.Minute)
		wantTexts(t, r, reviewer, "old", "gap", "1", "2", "gap", "3", "4")
		readingUnread(t, r, reviewer, 0)
		reads := r.svc.readsFromTheStart(reviewer)
		if len(reads) != 3 {
			t.Fatalf("%d reads go from the start, want the first and one after each loss", len(reads))
		}
		if pause := reads[2].Sub(reads[1]); pause < 5*time.Second || pause > 7*time.Second {
			t.Errorf("the second read from the start goes %s after the one before, want 5 seconds and up to a quarter more", pause)
		}
	})
}
