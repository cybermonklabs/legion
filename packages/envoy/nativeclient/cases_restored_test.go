package nativeclient_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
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

func TestCase_G5_WhatTheHostHasOpenFromBeforeARestoreHoldsNothingBack(t *testing.T) {
	t.Parallel()
	const old, gap = "old", "gap"
	type restore struct {
		name          string
		breaks, hides bool
		times         int
	}
	for _, run := range []restore{
		{"a page shows the restore", false, false, 1}, {"the restore comes while the connection is away", true, false, 1},
		{"no page shows a new gap", false, true, 1}, {"no page shows a new gap, and the connection was away", true, true, 1},
		{"two restores", false, false, 2}, {"two restores, and the connection breaks", true, false, 2},
	} {
		for _, holds := range []string{old, gap} {
			for _, answer := range []nativeclient.Answer{nativeclient.Handled, nativeclient.NotNow} {
				if run.hides && holds == gap {
					continue
				}
				t.Run(fmt.Sprintf("%s, and the host has the %s open, which it then answers with handled %t", run.name, holds, answer == nativeclient.Handled), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r := restoredRig(t, 4001, old)
						began, offs := time.Now().Add(-time.Hour).Truncate(time.Millisecond), map[string]int{}
						var held *given
						r.host.answers = func(g *given) *nativeclient.Answer {
							if g.Item.Gap.Equal(began) {
								return &nativeclient.Handled
							}
							if g.Text == holds && held == nil {
								held = g
								return nil
							}
							if what := g.Text + g.Item.Gap.String(); g.Text != old && offs[what] < 2 {
								offs[what]++
								return &nativeclient.NotNow
							}
							return &nativeclient.Handled
						}
						r.svc.gaps[reviewer] = began
						r.start(t)
						after(5 * time.Second)
						var fresh []string
						for n := range run.times {
							if run.breaks && n == run.times-1 {
								r.svc.lose(nil)
							}
							fresh = []string{fmt.Sprint(n, ".1"), fmt.Sprint(n, ".2"), fmt.Sprint(n, ".3")}
							r.svc.with(func() {
								r.svc.comesBackLocked(reviewer, numbered(1, fresh...)...)
								if run.hides {
									r.svc.gaps[reviewer] = began
								}
							})
							r.svc.push(reviewer)
							after(time.Second)
						}
						for range 5 {
							after(time.Minute)
							r.svc.push(reviewer)
						}
						after(30 * time.Second)
						if held == nil {
							t.Fatalf("the host got %q, and never the %s", r.host.texts(reviewer), holds)
						}
						if n := r.svc.unread(reviewer); n != 0 {
							t.Errorf("%d messages are unread while the host has the %s open: it got %q", n, holds, r.host.texts(reviewer))
						}
						r.svc.store(reviewer, "later 1")
						after(time.Second)
						r.host.answer(held, answer)
						after(time.Second)
						r.svc.store(reviewer, "later 2")
						after(time.Minute)
						if n := r.svc.unread(reviewer); n != 0 {
							t.Errorf("%d messages are unread once the host has answered the %s: it got %q", n, holds, r.host.texts(reviewer))
						}
						if got := r.host.texts(reviewer); !slices.Contains(got, "later 1") || !slices.Contains(got, "later 2") {
							t.Errorf("the host got %q, want both later ones", got)
						}
						receipts := 0
						for _, q := range r.svc.sent(native.RoleCallVerbReceipt, reviewer) {
							if held.Item.Copy != nil && q.Copy == held.Item.Copy.ID {
								receipts++
							}
						}
						if holds == old && answer == nativeclient.Handled && receipts != 1 {
							t.Errorf("%d receipts name the old message, want 1", receipts)
						}
					})
				})
			}
		}
	}
}

func TestCase_G5_TheOlderGapComesFirstAfterTwoRestoresAndABreak(t *testing.T) {
	t.Parallel()
	const before, away, behind = "before the connection breaks", "while it is away", "on the next connection"
	for _, when := range []string{before, away, behind} {
		t.Run("the host puts both gaps off "+when, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := restoredRig(t, 4001, "old")
				r.host.answers = func(g *given) *nativeclient.Answer {
					if g.Text == "gap" {
						return nil
					}
					return &nativeclient.Handled
				}
				r.start(t)
				after(20 * time.Second)
				var gaps []time.Time
				for n := range 2 {
					r.svc.with(func() {
						r.svc.comesBackLocked(reviewer, numbered(1, fmt.Sprint(n, ".1"), fmt.Sprint(n, ".2"))...)
						gaps = append(gaps, r.svc.gaps[reviewer])
					})
					r.svc.push(reviewer)
					after(time.Second)
				}
				given := len(r.host.of(reviewer))
				putsOff := func(now string) {
					if when != now {
						return
					}
					for _, g := range r.host.open(reviewer) {
						r.host.answer(g, nativeclient.NotNow)
					}
					hostAnswers(r, handles)
					after(time.Second)
				}
				putsOff(before)
				r.svc.lose(errors.New("the server is not there"))
				after(time.Second)
				putsOff(away)
				r.svc.with(func() { r.svc.refuse = nil })
				after(5 * time.Second)
				putsOff(behind)
				after(time.Minute)
				var got []time.Time
				for _, g := range r.host.of(reviewer)[given:] {
					if g.Text == "gap" {
						got = append(got, g.Item.Gap)
					}
				}
				if !slices.EqualFunc(got, gaps, time.Time.Equal) {
					t.Errorf("the host saves the gaps %v, want the older one first: %v", got, gaps)
				}
			})
		})
	}
}

func TestAnOlderMessageThatComesToLightDoesNotWaitForAnOpenOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, offs := newRig(t, reviewer), 0
		r.host.answers = func(g *given) *nativeclient.Answer {
			switch {
			case g.Text == "open":
				return nil
			case g.Text == "hidden" && offs < 2:
				offs++
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		}
		r.config.Rights = rights("narrow")
		r.svc.store(reviewer, "hidden")
		r.svc.store(reviewer, "open")
		r.svc.with(func() { r.svc.mail[reviewer][0].hidden = true })
		r.start(t)
		after(5 * time.Second)
		wantTexts(t, r, reviewer, "open")
		r.SetRights(rights("full"))
		after(time.Minute)
		wantTexts(t, r, reviewer, "open", "hidden", "hidden", "hidden")
		r.svc.store(reviewer, "later")
		after(time.Second)
		wantTexts(t, r, reviewer, "open", "hidden", "hidden", "hidden", "later")
	})
}

const (
	restoreComes  = "the mailbox is restored"
	restoreAway   = "the connection breaks, and the mailbox is restored before the next one"
	restoreMail   = "two messages come"
	restoreSaves  = "the host handles the oldest item that it has"
	restoreEach   = "the host puts off all that it has"
	restoreNewer  = "the host puts off the newest item that it has"
	restoreNext   = "the host puts off the next item at once"
	restoreAll    = "the host answers all"
	restoreNotOne = "the host answers all but the oldest item that it has"
	restoreNone   = "the host answers nothing that it has"

	mostAtTheHost = 16
)

type restoredMailbox struct {
	isAway bool
	gap    time.Time
	texts  []string
}

func playRestores(t testing.TB, order []string, end string, page int) (wrong string, played bool) {
	r := restoredRig(t, 48211, "old 1", "old 2")
	boxes, handled := []*restoredMailbox{{texts: []string{"old 1", "old 2"}}}, map[string]int{}
	name := func(g *given) string {
		if g.Item.Gap.IsZero() {
			return g.Text
		}
		return "gap " + g.Item.Gap.Format(time.StampMilli)
	}
	fails := func(what string) {
		if wrong == "" {
			wrong = what
		}
	}
	var mu sync.Mutex
	putsOff, isOver, heard, isOpen := false, false, []time.Time{}, map[string]bool{}
	says := func(g *given, a nativeclient.Answer) {
		if isOpen[name(g)] = false; a == nativeclient.Handled {
			handled[name(g)]++
		}
	}
	r.svc.pageLooksAt = page
	r.host.answers = func(g *given) *nativeclient.Answer {
		mu.Lock()
		defer mu.Unlock()
		isOpen[name(g)] = true
		if at := g.Item.Gap; !at.IsZero() {
			for _, older := range heard {
				if what := name(&given{Item: nativeclient.Item{Gap: older}}); older.Before(at) && handled[what] == 0 && !isOpen[what] {
					fails("the host gets a gap while it has put off an older one")
				}
			}
			heard = append(heard, at)
		}
		answer := nativeclient.Handled
		switch {
		case putsOff && !isOver:
			putsOff, answer = false, nativeclient.NotNow
		case !isOver:
			return nil
		}
		says(g, answer)
		return &answer
	}
	answers := func(g *given, a nativeclient.Answer) {
		mu.Lock()
		says(g, a)
		mu.Unlock()
		r.host.answer(g, a)
	}
	comes := func(isAway bool) {
		r.svc.with(func() {
			n := len(boxes)
			box := &restoredMailbox{isAway: isAway, texts: []string{fmt.Sprintf("%d.1", n), fmt.Sprintf("%d.2", n)}}
			r.svc.comesBackLocked(reviewer, numbered(1, box.texts...)...)
			box.gap = r.svc.gaps[reviewer]
			boxes = append(boxes, box)
		})
	}
	r.start(t)
	after(20 * time.Second)
	for _, event := range order {
		switch open := r.host.open(reviewer); event {
		case restoreComes:
			comes(false)
			r.svc.push(reviewer)
		case restoreAway:
			r.svc.lose(nil)
			comes(true)
		case orderBreak:
			r.svc.lose(nil)
		case restoreMail:
			box := boxes[len(boxes)-1]
			for range 2 {
				box.texts = append(box.texts, fmt.Sprintf("%d.%d", len(boxes)-1, len(box.texts)+1))
				r.svc.storeCopy(reviewer, body(box.texts[len(box.texts)-1]), "envoy.roles.v1.send.session."+otherSession+".c1", false)
			}
			r.svc.push(reviewer)
		case restoreNext:
			mu.Lock()
			putsOff = true
			mu.Unlock()
		default:
			if len(open) == 0 {
				return "", false
			}
			switch event {
			case restoreSaves:
				answers(open[0], nativeclient.Handled)
			case restoreEach:
				for _, g := range open {
					answers(g, nativeclient.NotNow)
				}
			case restoreNewer:
				answers(open[len(open)-1], nativeclient.NotNow)
			}
		}
		after(time.Second)
	}
	open, never := r.host.open(reviewer), map[string]bool{}
	if kept := map[string]int{restoreNotOne: 1, restoreNone: len(open)}[end]; end != restoreAll {
		if len(open) == 0 {
			return "", false
		}
		for _, g := range open[:kept] {
			never[name(g)] = true
		}
		open = open[kept:]
	}
	if len(never) == mostAtTheHost {
		return "", true
	}
	mu.Lock()
	isOver = true
	mu.Unlock()
	for _, g := range open {
		answers(g, nativeclient.Handled)
	}
	for range 3 {
		after(time.Minute)
		r.svc.push(reviewer)
	}
	after(time.Second)

	first := map[string]int{}
	for i, g := range r.host.of(reviewer) {
		if _, before := first[name(g)]; !before {
			first[name(g)] = i
		}
	}
	breaks := slices.Contains(order, orderBreak) || slices.Contains(order, restoreAway)
	for i, box := range boxes {
		last := -1
		for _, text := range box.texts {
			at, isGiven := first[text]
			switch {
			case !isGiven && i == len(boxes)-1:
				fails("a message of the mailbox that stands never comes to the host")
			case isGiven && at < last:
				fails("the host gets a message before an older one of the same mailbox")
			case isGiven && handled[text] == 0 && !never[text] && i == len(boxes)-1:
				fails("the host has put off a message, and it never comes again")
			}
			if isGiven {
				last = at
			}
		}
		if box.gap.IsZero() {
			continue
		}
		gap := "gap " + box.gap.Format(time.StampMilli)
		at, isGiven := first[gap]
		switch {
		case !isGiven && i == len(boxes)-1:
			fails("the host never hears of the last gap")
		case isGiven && handled[gap] == 0 && !never[gap]:
			fails("the host has put off a gap, and it never comes again")
		case isGiven && !breaks && handled[box.texts[0]] > 0 && first[box.texts[0]] < at:
			fails("the host gets a message before the gap that stands in front of it")
		}
	}
	for what, n := range handled {
		if n > 1 {
			fails("the host gets an item again that it has handled")
		}
		if never[what] {
			fails("the host gets an item again that it still has")
		}
	}
	left := 0
	for _, text := range boxes[len(boxes)-1].texts {
		if never[text] {
			left++
		}
	}
	if n := r.svc.unread(reviewer); n != left {
		fails("mail stays unread at the service")
	}
	if wrong != "" {
		var got []string
		for _, g := range r.host.of(reviewer) {
			got = append(got, fmt.Sprintf("%s %s", g.At.Format("04:05.000"), g.Text))
		}
		wrong += "\n" + strings.Join(got, "\n")
	}
	return wrong, true
}

func TestEveryOrderOfRestoresAndAnswersGoesOn(t *testing.T) {
	t.Parallel()
	events, most := []string{restoreComes, restoreAway, orderBreak, restoreMail, restoreSaves, restoreEach, restoreNewer, restoreNext}, 3
	if *everyCall {
		most = 5
	}
	search := nativeclient.NewSearch(t, "orders of up to %d restores, breaks, messages and answers, with three ends, and pages of one message and of all", most)
	type set struct {
		end  string
		page int
	}
	for _, set := range []set{{restoreAll, 1}, {restoreAll, 100}, {restoreNotOne, 1}, {restoreNotOne, 100}, {restoreNone, 1}, {restoreNone, 100}} {
		for _, one := range events {
			for _, two := range events {
				t.Run(strings.Join([]string{fmt.Sprintf("pages of %d", set.page), set.end, one, two}, "; "), func(t *testing.T) {
					t.Parallel()
					ends := search.Part()
					plays := func(order []string) (isPlayed bool) {
						synctest.Test(t, func(t *testing.T) {
							what := fmt.Sprintf("pages of %d: %s; %s", set.page, strings.Join(order, "; "), set.end)
							var wrong string
							wrong, isPlayed = playRestores(search.Listens(t, what), order, set.end, set.page)
							if wrong, trace, _ := strings.Cut(wrong, "\n"); wrong != "" {
								search.Complains(t, 1, wrong, what+"\n"+trace)
							}
						})
						if isPlayed {
							search.Plays.Add(1)
						}
						return isPlayed
					}
					var grow func(order []string)
					grow = func(order []string) {
						if !plays(order) || len(order) == most {
							return
						}
						for _, event := range events {
							grow(append(slices.Clone(order), event))
						}
					}
					if one == two {
						plays([]string{one})
					}
					grow([]string{one, two})
					ends()
				})
			}
		}
	}
}
