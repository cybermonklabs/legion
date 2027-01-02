package sessionmove_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type story struct {
	name   string
	set    func(w *world)
	person func(w *world)
	needs  string
	ifBack string
	side   native.Side
	says   []string
	check  func(t testing.TB, w *world, record native.Transfer)
	noKept bool
	unread bool
	uncut  bool
	again  bool
}

func (w *world) failsFrom(when func() bool, long time.Duration, err error) {
	var until time.Time
	w.on(when, func() { until = w.clock.Now().Add(long) })
	w.Answers = func(*sessionmove.Request) error {
		if w.clock.Now().Before(until) {
			return err
		}
		return nil
	}
}

func (w *world) refusesFrom(when func() bool, code string) {
	refuses := false
	w.on(when, func() { refuses = true })
	w.Answers = func(*sessionmove.Request) error {
		if refuses {
			return &sessionmove.Refused{Code: code}
		}
		return nil
	}
}

func accepts(w *world) { w.Answers = nil }

func (w *world) store(record native.Transfer) {
	raw, err := native.EncodeTransfer(record)
	if err != nil {
		w.t.Fatal(err)
	}
	w.revision++
	w.raw = raw
}

func (w *world) movedBefore(at time.Time) {
	w.Move(otherMove, native.SideLegacy)
	w.Changes[0].At = at
	w.store(native.Transfer{
		State: native.TransferClosed, SessionID: session, TransferID: otherMove, To: native.SideNative, OpenedAt: at, Run: otherMove, Log: w.log,
		Change: &native.TransferChange{TransferID: otherMove, Place: 1, Link: w.Link, At: at, Side: native.SideLegacy}, Kept: true,
	})
}

func (w *world) returned() {
	back := strings.Repeat("d", 32)
	w.Move(otherMove, native.SideNative)
	w.Move(back, native.SideLegacy)
	w.Changes[0].At, w.Changes[1].At = morning.Add(-48*time.Hour), morning.Add(-24*time.Hour)
	w.stay = 2
	w.store(native.Transfer{
		State: native.TransferClosed, SessionID: session, TransferID: back, To: native.SideLegacy, OpenedAt: w.Changes[1].At, Run: otherMove, Log: w.log,
		Change: &native.TransferChange{TransferID: back, Place: 2, Link: w.Link, At: w.Changes[1].At, Side: native.SideLegacy,
			Start: &native.TransferStart{Seq: 300, Source: native.StartSourceNewSide, Log: w.log, Topics: []string{taken}}},
	})
}

func (w *world) restoreEndsTheRun(change func()) func() {
	return func() {
		change()
		panic(died{})
	}
}

func (w *world) newPathLink() {
	record := w.record()
	record.PathLink = w.Link
	if record.Request != nil {
		record.Request = &native.TransferRequest{To: record.Request.To, After: w.Link}
	}
	w.store(record)
}

func (w *world) restoreTheChange(writesTheLinks bool) {
	w.Link = w.NewLink()
	last := &w.Changes[len(w.Changes)-1]
	last.Link, last.At = w.Link, w.clock.Now()
	if writesTheLinks {
		w.newPathLink()
	}
}

func (w *world) cannotSayFor(long time.Duration) { w.pathSilent = w.clock.Now().Add(long) }

func (w *world) turnsBack() { w.placeErr = errors.New("the server does not answer") }

func startsAt(seq uint64, source native.StartSource, reason native.FloorUnknownReason) func(testing.TB, *world, native.Transfer) {
	return func(t testing.TB, w *world, record native.Transfer) {
		start := record.Change.Start
		if start.Seq != seq || start.Source != source || start.Reason != reason || start.Log != w.log {
			t.Errorf("the native side starts at %+v, want %d from %s in %s for the reason %q", *start, seq, source, w.log, reason)
		}
	}
}

func stories() []story {
	const (
		legacy = native.SideLegacy
		toSide = native.SideNative
	)
	list := []story{
		{name: "goes to native", side: toSide, says: []string{"handed over: native serves ses_moved after 480, change 1\n"}},
		{name: "goes to native again", side: toSide, again: true},
		{name: "goes to native again, and has not woken since its way back", side: toSide, again: true, set: func(w *world) {
			w.consumer, w.noted, w.stay, w.settled, w.topics = false, true, 0, 200, []string{"notifications.example.old"}
		}, check: func(t testing.TB, w *world, record native.Transfer) {
			startsAt(300, native.StartSourceNewSide, "")(t, w, record)
			if at := record.Change.Start.At; !at.Equal(morning.Add(-24 * time.Hour)) {
				t.Errorf("the start counts from %s", at)
			}
		}},
		{name: "goes to native again, and its place cannot be read", side: legacy, again: true, set: func(w *world) { w.on(w.step(native.TransferStepRead), w.turnsBack) }},
		{name: "goes to native again, and another request sets legacy", side: legacy, again: true, set: func(w *world) {
			w.on(w.step(native.TransferStepLogins), func() { w.Move(strings.Repeat("c", 32), legacy) })
		}},
		{name: "is refused native again", side: legacy, again: true, set: func(w *world) { w.on(w.asks(toSide), func() { w.Offered = false }) }},
		{name: "no answer for 20 minutes to the first request", side: toSide, set: func(w *world) { w.failsFrom(w.asks(toSide), 20*time.Minute, errDown) }},
		{name: "too many requests", side: toSide, set: func(w *world) {
			w.failsFrom(w.asks(toSide), 4*time.Minute, &sessionmove.Unanswered{Again: 40 * time.Second, Err: errDown})
		}},
		{name: "an outage of the service while the place is read", side: toSide, set: func(w *world) {
			w.failsFrom(w.step(native.TransferStepRead), 40*time.Minute, &sessionmove.Unanswered{Closed: true, Err: errDown})
		}},
		{name: "the service cannot say the path", side: toSide, set: func(w *world) {
			path := w.Path
			w.on(w.step(native.TransferStepLogins), func() {
				path, w.Path = w.Path, sessionmove.PathUnknown
				again := w.clock.Now().Add(8 * time.Minute)
				w.on(func() bool { return !w.clock.Now().Before(again) }, func() { w.Path = path })
			})
		}},
		{name: "the service cannot say the path once the consumer is gone", side: toSide, set: func(w *world) {
			w.on(w.step(native.TransferStepDelete), func() { w.cannotSayFor(20 * time.Minute) })
		}},
		{name: "the service cannot say the path at the end of the way back", side: legacy, set: func(w *world) {
			w.on(w.asks(toSide), func() { w.Offered = false })
			w.on(w.step(native.TransferStepOldSide), func() { w.cannotSayFor(20 * time.Minute) })
		}},
		{name: "the service cannot say the path after the look at the old side", side: legacy, set: func(w *world) {
			w.on(w.asks(toSide), func() { w.Offered = false })
			w.on(w.step(native.TransferStepOldSide), func() {
				w.before("look at the old side", func() { w.cannotSayFor(20 * time.Minute) })
			})
		}},
		{name: "another move's change is not over", side: toSide, set: func(w *world) { w.movedBefore(morning.Add(-time.Minute)) }},
		{name: "the offer ends", side: legacy, says: []string{"given up: legacy serves ses_moved. The record of move ", " is closed.\n  not_offered: the stack does not offer native to it\n"},
			set: func(w *world) { w.on(w.asks(toSide), func() { w.Offered = false }) }},
		{name: "the offer ends after an earlier move", side: legacy, says: []string{"given up: "}, set: func(w *world) {
			w.movedBefore(morning.Add(-time.Hour))
			w.on(w.asks(toSide), func() { w.Offered = false })
		}},
		{name: "the program is too old", side: legacy, says: []string{"given up: ", "  program_too_old: "},
			set: func(w *world) {
				w.on(w.asks(toSide), func() { w.Programs = []native.Side{legacy} })
			}},
		{name: "the path lapses", side: legacy, says: []string{"given up: ", "  no_path: "},
			set: func(w *world) { w.on(w.asks(toSide), func() { w.Path, w.Link = sessionmove.PathNone, "" }) }},
		{name: "the id belongs to another session", side: legacy, says: []string{"given up: ", "  transfer_used: "}, set: func(w *world) {
			w.Answers = func(request *sessionmove.Request) error {
				if request == nil {
					return nil
				}
				return &sessionmove.Refused{Code: "transfer_used", Path: "legacy"}
			}
		}},
		{name: "a new link before the change", side: legacy, says: []string{"given up: ", "  other_path: "},
			set: func(w *world) { w.on(w.asks(toSide), func() { w.Link = w.NewLink() }) }},
		{name: "a new link after the change", side: toSide, ifBack: "other_path",
			set:    func(w *world) { w.on(w.step(native.TransferStepLogins), func() { w.Link = w.NewLink() }) },
			person: func(w *world) { w.Move(otherMove, legacy) }},
		{name: "a new link after the change, and the way back", side: legacy, needs: "other_path", says: []string{"went back: "},
			set: func(w *world) {
				w.on(w.step(native.TransferStepRead), func() { w.Link = w.NewLink(); w.turnsBack() })
			},
			person: func(w *world) { w.placeErr = nil; w.Move(otherMove, legacy) }},
		{name: "another request sets native before the change", side: legacy, needs: "other_path", says: []string{"given up: "},
			set:    func(w *world) { w.on(w.asks(toSide), func() { w.Move(otherMove, toSide) }) },
			person: func(w *world) { w.Move(strings.Repeat("d", 32), legacy) }},
		{name: "another request sets legacy while the logins end", side: legacy, says: []string{"went back: legacy serves ses_moved, change 2\n", "  reason: other_path: "},
			set: func(w *world) {
				w.on(w.step(native.TransferStepLogins), func() { w.Move(otherMove, legacy) })
			}},
		{name: "another request sets legacy while the place is read", side: legacy, says: []string{"went back: "},
			set: func(w *world) { w.on(w.step(native.TransferStepRead), func() { w.Move(otherMove, legacy) }) }},
		{name: "another request sets legacy after the permission", side: toSide, needs: "other_path", says: []string{"handed over: native serves ses_moved after 480, change 3\n"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepDelete), func() { w.Move(otherMove, legacy) })
			},
			person: func(w *world) { w.Move(strings.Repeat("d", 32), toSide) }},
		{name: "the service is restored without the change after the permission", side: toSide, needs: "other_path", says: []string{"handed over: native serves ses_moved after 480, change 1\n"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepDelete), w.restoreEndsTheRun(func() { w.Changes, w.Path, w.Link = nil, "legacy", w.NewLink() }))
			},
			person: func(w *world) { w.Move(strings.Repeat("d", 32), toSide) }},
		{name: "another request sets native on the way back", side: legacy, needs: "other_path", says: []string{"went back: "},
			set: func(w *world) {
				w.turnsBack()
				w.placeErr = nil
				w.on(w.step(native.TransferStepRead), w.turnsBack)
				w.on(w.step(native.TransferStepOldSide), func() { w.placeErr = nil; w.Move(otherMove, toSide) })
			},
			person: func(w *world) { w.Move(strings.Repeat("d", 32), legacy) }},
		{name: "another request sets native while the old side is looked at", side: legacy, needs: "other_path", says: []string{"went back: "},
			set: func(w *world) {
				w.on(w.step(native.TransferStepRead), w.turnsBack)
				w.on(w.step(native.TransferStepOldSide), func() {
					w.placeErr = nil
					w.before("look at the old side", func() { w.Move(otherMove, toSide) })
				})
			},
			person: func(w *world) { w.Move(strings.Repeat("d", 32), legacy) }},
		{name: "a listener died while it changed the consumer", side: legacy, says: []string{"went back: legacy serves ses_moved, change 2\n  reason: the listener had not finished a change of its consumer for 15 minutes\n"},
			set: func(w *world) { w.on(w.step(native.TransferStepRead), func() { w.changing = true }) }},
		{name: "the place cannot be read", side: legacy, says: []string{"went back: legacy serves ses_moved, change 2\n  reason: the old consumer's place could not be read for 15 minutes\n"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepRead), w.turnsBack)
				w.on(w.step(native.TransferStepOldSide), func() { w.placeErr = nil })
			}},
		{name: "the place can never be read again", side: legacy, unread: true, noKept: true, says: []string{"went back: legacy serves ses_moved, change 2\n", "  place: unknown"},
			set: func(w *world) { w.on(w.step(native.TransferStepRead), w.turnsBack) }},
		{name: "a listener died while it changed the consumer, and the log is restored without it", side: legacy, noKept: true, says: []string{"went back: ", "  place: unknown"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepRead), func() { w.changing = true })
				w.on(w.asks(legacy), func() { w.log, w.consumer = "log-two", false })
			}},
		{name: "a topic that only the old path serves comes in", side: legacy, says: []string{"went back: ", "only_old_path: the new path does not bring notifications.github.example.app.ci.> yet"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepLogins), func() { w.topics = append(w.topics, "notifications.github.example.app.ci.>") })
			}},
		{name: "a topic that only the old path serves comes in, and is gone once the way back is asked for", side: legacy, says: []string{"went back: "},
			set: func(w *world) {
				w.on(w.step(native.TransferStepLogins), func() {
					before := w.topics
					w.topics = append(slices.Clone(before), "notifications.github.example.app.ci.>")
					w.before("ask for legacy", func() { w.topics = before })
				})
			}},
		{name: "a role comes in", side: legacy, says: []string{"went back: ", "holds_role: reviewer"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepLogins), func() { w.topics = append(w.topics, "notifications.role.reviewer") })
			}},
		{name: "a role and a topic that only the old path serves come in", side: legacy, says: []string{"went back: ", "  reason: only_old_path: ", "  reason: holds_role: reviewer"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepLogins), func() {
					w.topics = append(w.topics, "notifications.role.reviewer", "notifications.github.example.app.ci.>")
				})
			}},
		{name: "the log is restored with the consumer", side: legacy, says: []string{"went back: ", "log_replaced"},
			set: func(w *world) { w.on(w.step(native.TransferStepLogins), func() { w.log = "log-two" }) }},
		{name: "the log is restored without the consumer", side: legacy, noKept: true, says: []string{"went back: ", "log_replaced", "  place: unknown"},
			set: func(w *world) {
				w.on(w.step(native.TransferStepLogins), func() { w.log, w.consumer = "log-two", false })
			}},
		{name: "the program is too old on the way back", side: legacy, needs: "program_too_old", says: []string{"went back: "},
			set: func(w *world) {
				w.on(w.step(native.TransferStepRead), w.turnsBack)
				w.on(w.asks(legacy), func() { w.placeErr = nil; w.Programs = []native.Side{toSide} })
			},
			person: func(w *world) { w.Programs = []native.Side{legacy, toSide} }},
		{name: "the old path has ended, and the place cannot be read", side: toSide, says: []string{"from the oldest kept message, change 1\n  place: unknown (unreadable)"},
			set: func(w *world) {
				w.OldEnded = true
				w.on(w.step(native.TransferStepRead), w.turnsBack)
			},
			check: startsAt(99, native.StartSourceNone, native.FloorUnknownUnreadable)},
		{name: "the old path has ended, and only it serves a topic", side: toSide, says: []string{"handed over: native serves ses_moved after 480, change 1\n"},
			set: func(w *world) {
				w.OldEnded = true
				w.on(w.step(native.TransferStepLogins), func() { w.topics = append(w.topics, "notifications.github.example.app.ci.>") })
			}},
		{name: "the old path has ended, and the topics cannot be read for 20 minutes", side: toSide, set: func(w *world) {
			w.OldEnded = true
			w.on(w.step(native.TransferStepRead), func() {
				w.listErr = errDown
				again := w.clock.Now().Add(20 * time.Minute)
				w.on(func() bool { return !w.clock.Now().Before(again) }, func() { w.listErr = nil })
			})
		}},
		{name: "the old path has ended, and the row of topics is damaged", side: toSide, needs: "topics_unread", set: func(w *world) {
			w.OldEnded = true
			w.on(w.step(native.TransferStepRead), func() { w.listErr = fmt.Errorf("the row ses_moved of envoy_interests: %w", sessionmove.ErrBadRow) })
		}, person: func(w *world) { w.listErr = nil }},
		{name: "a hub that once does not find the consumer", side: toSide, set: func(w *world) {
			w.on(w.step(native.TransferStepDelete), func() { w.misses = 1 })
		}},
		{name: "a listener that deletes only after 40 minutes", side: toSide, set: func(w *world) { w.listenerTakes = 40 * time.Minute }},
		{name: "a consumer that is made anew at the refusal", side: legacy, says: []string{"given up: "}, set: func(w *world) {
			w.on(w.asks(toSide), func() { w.Offered = false })
			w.on(w.step(native.TransferStepOldSide), func() {
				w.consumer = false
				again := w.clock.Now().Add(10 * time.Second)
				w.on(func() bool { return !w.clock.Now().Before(again) }, func() { w.consumer = true })
			})
		}},
		{name: "a refusal with neither consumer nor note", side: legacy, noKept: true, says: []string{"given up: ", "  place: unknown"},
			set: func(w *world) { w.on(w.asks(toSide), func() { w.Offered, w.consumer = false, false }) }},
		{name: "only a note of the place", side: toSide, set: func(w *world) { w.consumer, w.noted = false, true },
			check: startsAt(480, native.StartSourceNote, "")},
		{name: "neither consumer nor note", side: toSide, says: []string{"  place: unknown (consumer_missing)"}, set: func(w *world) { w.consumer = false },
			check: startsAt(99, native.StartSourceNone, native.FloorUnknownConsumerMissing)},
		{name: "a restore of the service with the change", side: toSide, set: func(w *world) {
			w.on(w.step(native.TransferStepLogins), w.restoreEndsTheRun(func() { w.restoreTheChange(true) }))
		}},
		{name: "a restore of the service without the change", side: legacy, says: []string{"given up: "}, set: func(w *world) {
			w.on(w.asks(toSide), w.restoreEndsTheRun(func() { w.Link = w.NewLink() }))
		}},
		{name: "a restore during the way back that writes the links", side: legacy, says: []string{"went back: "}, set: func(w *world) {
			w.on(w.step(native.TransferStepRead), w.turnsBack)
			w.on(w.asks(legacy), w.restoreEndsTheRun(func() { w.placeErr = nil; w.restoreTheChange(true) }))
		}},
		{name: "a restore during the way back that writes no links", side: legacy, needs: "other_path", says: []string{"went back: "}, set: func(w *world) {
			w.on(w.step(native.TransferStepRead), w.turnsBack)
			w.on(w.asks(legacy), w.restoreEndsTheRun(func() { w.placeErr = nil; w.restoreTheChange(false) }))
		}, person: func(w *world) { w.Move(otherMove, legacy) }},
		{name: "a link of the path that is newer than the change, and the way back", side: legacy, says: []string{"went back: "}, set: func(w *world) {
			w.on(w.step(native.TransferStepLogins), w.restoreEndsTheRun(func() { w.Link = w.NewLink(); w.newPathLink() }))
			w.on(w.step(native.TransferStepRead), w.turnsBack)
			w.on(w.asks(legacy), func() { w.placeErr = nil })
		}},
	}
	for _, code := range []string{"not_operator", "invalid", "service_ended", "a_word_from_later"} {
		first := len(list)
		list = append(list,
			story{name: code + " at the first request", side: toSide, needs: code, set: func(w *world) { w.refusesFrom(w.asks(toSide), code) }, person: accepts},
			story{name: code + " while the logins end", side: toSide, needs: code, set: func(w *world) { w.refusesFrom(w.step(native.TransferStepLogins), code) }, person: accepts},
			story{name: code + " after the permission", side: toSide, needs: code, set: func(w *world) { w.refusesFrom(w.step(native.TransferStepDelete), code) }, person: accepts},
			story{name: code + " on the way back", side: legacy, needs: code, set: func(w *world) {
				w.on(w.step(native.TransferStepRead), w.turnsBack)
				w.on(w.asks(legacy), func() { w.placeErr = nil })
				w.refusesFrom(w.asks(legacy), code)
			}, person: accepts},
		)
		for i := range list[first:] {
			list[first+i].uncut = code != "not_operator"
		}
	}
	return list
}

func (s story) world(t testing.TB) *world {
	w := newWorld(t)
	if s.again {
		w.returned()
	}
	if s.set != nil {
		s.set(w)
	}
	return w
}

func (s *story) finish(t testing.TB, w *world, gap time.Duration) output {
	t.Helper()
	for range 6 {
		out := w.run(context.Background(), sessionmove.Command{})
		if out.died {
			if w.raw != nil && w.record().State == native.TransferClosed && w.record().Run != otherMove {
				return out
			}
			w.clock.Advance(gap)
			if w.step(native.TransferStepRead)() && gap >= sessionmove.TimeToRead && !w.OldEnded {
				s.side, s.check, s.needs, s.noKept = native.SideLegacy, nil, cmp.Or(s.ifBack, s.needs), s.noKept || !w.consumer && !w.noted
			}
			continue
		}
		if out.Code == sessionmove.ExitRefused && w.mode == losesTheAnswer && strings.Contains(out.Text, "Nothing was written.\n  old_side_unread: ") {
			continue
		}
		if out.Code != sessionmove.ExitOpen {
			return out
		}
		if s.needs == "" || !strings.Contains(out.Text, "  "+s.needs+": ") {
			t.Fatalf("the run ended open:\n%s%s", out.progress, out.Text)
		}
		if !w.acted {
			w.acted = true
			s.person(w)
		}
	}
	t.Fatalf("the move has not ended after six runs, and its record is\n%s", w.raw)
	return output{}
}

func (s story) requireOneSide(t testing.TB, w *world, out output) {
	t.Helper()
	if w.raw == nil {
		t.Fatal("no record was written")
	}
	record := w.record()
	side := native.SideLegacy
	if record.Change != nil {
		side = record.Change.Side
	}
	path := w.Path
	if path == sessionmove.PathNone {
		path = "legacy"
	}
	if record.State != native.TransferClosed || side != s.side || path != string(s.side) {
		t.Fatalf("the record is %s with %s, the sign-in service says %s, want %s in both\n%s%s", record.State, side, w.Path, s.side, out.progress, out.Text)
	}
	if len(w.Changes) > 0 && (record.Change == nil || record.Change.Place != uint64(len(w.Changes))) {
		t.Errorf("the record holds %+v, and the newest change is %d", record.Change, len(w.Changes))
	}
	if s.side == native.SideNative {
		if w.consumer {
			t.Error("the old consumer stands after the move")
		}
		if !slices.Equal(record.Change.Start.Topics, []string{taken}) {
			t.Errorf("the record holds the topics %q", record.Change.Start.Topics)
		}
		if s.check == nil {
			s.check = startsAt(480, native.StartSourceServer, "")
		}
	} else if s.again {
		if start := record.Change.Start; record.Change.Stay() != 2 || start == nil || start.Seq != 300 || !start.At.Equal(morning.Add(-24*time.Hour)) || record.Kept {
			t.Errorf("the record does not go on with the stay 2, which began after 300:\n%s", w.raw)
		}
	} else if stands := !s.unread && (w.consumer || w.noted); w.deletes > 0 || record.Kept != stands || stands == s.noKept {
		t.Errorf("the consumer or its note stands: %t, the record says so: %t, and the listener deleted it %d times", stands, record.Kept, w.deletes)
	}
	if newest := len(w.Changes) - 1; s.side == native.SideLegacy && newest >= 0 && w.clock.Now().Sub(w.Changes[newest].At) < w.OldLogins {
		t.Errorf("the record closed %s after the way back, and the logins of the new path stand for %s", w.clock.Now().Sub(w.Changes[newest].At), w.OldLogins)
	}
	if s.check != nil {
		s.check(t, w, record)
	}
}

func cutsOf(trace []string) []int {
	var cuts []int
	seen, last := map[string]int{}, map[string]int{}
	for i, name := range trace {
		last[name] = i
	}
	for i, name := range trace {
		if seen[name]++; seen[name] <= 2 || last[name] == i {
			cuts = append(cuts, i+1)
		}
	}
	return cuts
}

// TestAMoveCutAnywhereEndsOnOneSide cuts a run at each of its outside calls, in each way in which a
// call can be cut, starts the command again at once and after each limit has passed, and lets a
// request or a write of the dead run through when everything is over.
func TestAMoveCutAnywhereEndsOnOneSide(t *testing.T) {
	t.Parallel()
	for _, s := range stories() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			whole := s.world(t)
			out := s.finish(t, whole, 0)
			s.requireOneSide(t, whole, out)
			if s.needs != "" && !whole.acted {
				t.Errorf("no run waited for a person for the reason %s:\n%s%s", s.needs, out.progress, out.Text)
			}
			for _, text := range s.says {
				if !strings.Contains(out.Text, text) {
					t.Errorf("the output lacks %q:\n%s", text, out.Text)
				}
			}
			if s.uncut {
				return
			}
			for _, at := range cutsOf(whole.trace) {
				for _, mode := range []cutMode{diesBefore, diesAfter, losesTheAnswer, getsThroughLate} {
					for _, gap := range []time.Duration{0, 20 * time.Minute} {
						if mode == losesTheAnswer && gap > 0 {
							continue
						}
						t.Run(fmt.Sprintf("%s call %d, %s, %s later", mode, at, whole.trace[at-1], gap), func(t *testing.T) {
							s := s
							w := s.world(t)
							w.cutAt, w.mode = at, mode
							out := s.finish(t, w, gap)
							raw, path, changes := string(w.raw), w.Path, len(w.Changes)
							w.deliverLate()
							if string(w.raw) != raw || w.Path != path || len(w.Changes) != changes {
								t.Errorf("what the dead run had sent changed the ended move: the path is %s, after %s, and the record\n%s\nafter\n%s", w.Path, path, w.raw, raw)
							}
							s.requireOneSide(t, w, out)
						})
					}
				}
			}
		})
	}
}
