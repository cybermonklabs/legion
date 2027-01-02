package sessionmove_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func requireText(t testing.TB, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
	}
}

func hex(n string) string { return strings.Repeat("0", 32-len(n)) + n }

func TestTheOutputOfAMove(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	out := w.run(context.Background(), sessionmove.Command{})
	requireText(t, "the progress", out.progress, `10:02:11Z opened   move `+hex("2")+`. Nobody serves ses_moved now. Its mail is kept.
10:02:11Z path     native, change 1. Up to 12 minutes until the old logins end.
10:14:11Z place    480, confirmed by the server
10:14:11Z topics   1 taken along, 1 refused: notifications.example.a..b
10:14:11Z          From here the move goes only forward.
10:14:11Z waits    for the listener to delete the old consumer. This has no time limit.
10:14:36Z consumer deleted
`)
	requireText(t, "the result", out.Text, "handed over: native serves ses_moved after 480, change 1\n")
	raw, requests := string(w.raw), w.Requests
	for _, command := range []sessionmove.Command{{}, {Check: true}} {
		again := w.run(context.Background(), command)
		if again.Result != out.Result || again.progress != "" {
			t.Errorf("the same command again gave %+v", again)
		}
	}
	if string(w.raw) != raw || w.Requests != requests {
		t.Error("the same command again wrote or sent something")
	}
}

func TestAStoppedRunSaysWhereTheMoveStands(t *testing.T) {
	t.Parallel()
	stops := func(when func(w *world) func() bool) (*world, output) {
		w := newWorld(t)
		ctx, stop := context.WithCancel(context.Background())
		w.on(when(w), stop)
		return w, w.run(ctx, sessionmove.Command{})
	}
	for _, tc := range []struct {
		name string
		when func(w *world) func() bool
		text string
	}{
		{"before the move", func(*world) func() bool { return func() bool { return true } }, `stopped: no move of ses_moved is open. Nothing was written.
  The sign-in service says legacy. Run the same command again.
`},
		{"at the first request", func(w *world) func() bool { return w.asks(native.SideNative) }, `still open: stopped while move ` + hex("2") + ` waited for the old logins to end, since 10:02:11Z.
  The sign-in service says native. Nobody serves ses_moved now. Run the same command again.
`},
		{"while the consumer is deleted", func(w *world) func() bool { return w.step(native.TransferStepDelete) }, `still open: stopped while move ` + hex("2") + ` waited for the listener to delete the old consumer, since 10:14:11Z.
  The sign-in service says native. Nobody serves ses_moved now. Run the same command again.
`},
	} {
		w, out := stops(tc.when)
		if out.Code != sessionmove.ExitOpen {
			t.Errorf("%s: the exit code is %d", tc.name, out.Code)
		}
		requireText(t, tc.name, out.Text, tc.text)
		if out = w.run(context.Background(), sessionmove.Command{}); out.Code != sessionmove.ExitDone {
			t.Errorf("%s: the next run ended with\n%s", tc.name, out.Text)
		}
	}

	for _, tc := range []struct {
		name string
		stop func(w *world, stop func())
		text string
	}{
		{"the sign-in says legacy, and the record native", func(w *world, stop func()) { w.before("read the record", stop) }, "The sign-in service says legacy. The record says native."},
		{"the sign-in says nothing, and the record native", func(w *world, stop func()) {
			w.Answers = func(*sessionmove.Request) error { return &sessionmove.Unanswered{Err: errDown} }
			w.clock.asleep = stop
		}, "The sign-in service has not named a side. The record says native."},
	} {
		w := newWorld(t)
		w.saysNative()
		ctx, stop := context.WithCancel(context.Background())
		tc.stop(w, stop)
		requireText(t, tc.name, w.run(ctx, sessionmove.Command{}).Text, "stopped: no move of ses_moved is open. Nothing was written.\n  "+tc.text+" Run the same command again.\n")
	}

	w := newWorld(t)
	ctx, stop := context.WithCancel(context.Background())
	w.on(w.asks(native.SideNative), func() {
		w.Answers = func(*sessionmove.Request) error { return &sessionmove.Unanswered{Err: errDown} }
		w.on(func() bool { return w.clock.Now().After(morning.Add(time.Minute)) }, stop)
	})
	requireText(t, "without an answer", w.run(ctx, sessionmove.Command{}).Text, `still open: stopped while move `+hex("2")+` waited for the sign-in service, since 10:02:11Z.
  The sign-in service has not named a side. Nobody serves ses_moved now. Run the same command again.
`)
}

func TestAnEndSpeaksFromTheStoredRecord(t *testing.T) {
	t.Parallel()
	const again = " Run the same command again: it says whether a move is open.\n"
	ended := "taken over: run " + hex("3") + " has ended move " + hex("2") + ". The record says that native serves ses_moved.\n"
	cut := func(w *world) {
		w.on(w.step(native.TransferStepLogins), func() { panic(died{}) })
		w.run(context.Background(), sessionmove.Command{})
	}
	aMinuteOn := func(w *world) func() bool {
		began := w.clock.Now()
		return func() bool { return w.clock.Now().Sub(began) > time.Minute }
	}
	whileOpen := func(change func(w *world)) func(*world, func()) {
		return func(w *world, stop func()) { w.on(w.step(native.TransferStepLogins), func() { change(w); stop() }) }
	}
	for _, tc := range []struct {
		name string
		set  func(w *world, stop func())
		text string
	}{
		{"an earlier run's move is open, and the sign-in service is closed", func(w *world, stop func()) {
			cut(w)
			w.Answers = func(*sessionmove.Request) error { return &sessionmove.Unanswered{Closed: true, Err: errDown} }
			w.on(aMinuteOn(w), stop)
		}, "still open: stopped while move " + hex("2") + " waited for the old logins to end, since 10:02:11Z.\n  The sign-in service has not named a side. Nobody serves ses_moved now. Run the same command again.\n"},
		{"an earlier run's move is open, and its record is being read", func(w *world, stop func()) {
			cut(w)
			w.before("read the record", stop)
		}, "still open: stopped while move " + hex("2") + " waited for the old logins to end, since 10:02:11Z.\n  The sign-in service says native. Nobody serves ses_moved now. Run the same command again.\n"},
		{"the hub is gone at the first write", func(w *world, stop func()) {
			w.before("write the record at ask", func() { w.unreadable = errDown })
			w.on(aMinuteOn(w), stop)
		}, "not known: the record of ses_moved cannot be read, so a move can be open.\n  record_unread: the hub did not answer the read of the record: no answer\n  The sign-in service says legacy." + again},
		{"the first write has no answer", func(w *world, stop func()) {
			w.unwritten = errDown
			w.on(aMinuteOn(w), stop)
		}, "not known: the record of ses_moved does not show the last write of this run, so a move can be open.\n  write_unanswered: the hub did not answer the write, so it can still go through\n  The sign-in service says legacy." + again},
		{"a later run has ended the move during a pause", func(w *world, stop func()) {
			w.on(w.step(native.TransferStepLogins), func() {
				w.clock.asleep = func() { w.run(context.Background(), sessionmove.Command{}); stop() }
			})
		}, ended},
		{"a later run has ended the move, and this one is refused", func(w *world, _ func()) {
			w.before("ask for native", func() {
				w.run(context.Background(), sessionmove.Command{})
				w.Answers = func(*sessionmove.Request) error { return &sessionmove.Refused{Code: "not_operator"} }
			})
		}, ended},
		{"a later run has made a whole move, and this one's first write had no answer", func(w *world, stop func()) {
			w.before("write the record at ask", func() {
				w.run(context.Background(), sessionmove.Command{})
				w.unreadable = errDown
				w.on(aMinuteOn(w), func() {
					stop()
					w.before("read the record", func() { w.before("read the record", func() { w.unreadable = nil }) })
				})
			})
		}, "taken over: run " + hex("3") + " has ended move " + hex("4") + ". The record says that native serves ses_moved.\n"},
		{"the record is gone", whileOpen(func(w *world) { w.raw, w.revision = nil, 0 }),
			"not known: the record of ses_moved is missing, so a move can be open.\n  record_gone: the record was there and is gone. That is damage in the store: recover the store first\n  The sign-in service says native." + again},
		{"the record is damaged", whileOpen(func(w *world) { w.damage("{") }),
			"not known: the record of ses_moved cannot be read, so a move can be open.\n  damaged_record: the stored record does not decode\n  The sign-in service says native." + again},
		{"a later version of the command has taken the record over", whileOpen(func(w *world) { w.damage(fmt.Sprintf(`{"v": %d}`, native.TransferBackVersion+1)) }),
			"not known: the record of ses_moved cannot be read, so a move can be open.\n  " + laterVersion + "\n  The sign-in service says native.\n"},
		{"the record says unknown", whileOpen(func(w *world) { w.store(unknown()) }),
			"not known: the record of ses_moved does not say who serves it, so a move can be open.\n  unknown_record: a recovery wrote that nobody can tell the side. The record waits for the command after a restore\n  The sign-in service says native." + again},
		{"the login loses its right while the record cannot be read", func(w *world, _ func()) {
			w.refusesFrom(w.step(native.TransferStepLogins), "not_operator")
			w.on(w.step(native.TransferStepLogins), func() { w.unreadable = errDown })
		}, "not known: the record of ses_moved cannot be read, so a move can be open.\n  not_operator: the login of this command may not move a session. Give it the right\n  record_unread: the hub did not answer the read of the record: no answer\n  The sign-in service says native." + again},
	} {
		w := newWorld(t)
		ctx, stop := context.WithCancel(context.Background())
		tc.set(w, stop)
		out := w.run(ctx, sessionmove.Command{})
		requireText(t, tc.name, out.Text, tc.text)
		if out.Code != sessionmove.ExitOpen {
			t.Errorf("%s: the exit code is %d", tc.name, out.Code)
		}
	}
}

func TestAWriteOfADamagedRecordThatHasNoAnswerIsNotKnown(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Offered, w.unwritten = false, errDown
	w.damage("{")
	ctx, stop := context.WithCancel(context.Background())
	w.on(func() bool { return w.clock.Now().After(morning.Add(time.Minute)) }, stop)
	out := w.run(ctx, sessionmove.Command{Rewrite: true})
	requireText(t, "the rewrite", out.Text, "not known: the record of ses_moved cannot be read, so a move can be open.\n  damaged_record: the stored record does not decode\n  The sign-in service says legacy. Run the same command again: it says whether a move is open.\n")
}

func TestARunWaitsUntilTheEndOfTheLogIsKnown(t *testing.T) {
	t.Parallel()
	const waits = " waits    for the old side: the hub names an end of the log before the session's place, and it takes about 2 minutes to tell whether the log lost messages\n"
	for _, tc := range []struct {
		name    string
		when    func(w *world) func() bool
		command sessionmove.Command
	}{
		{"before the move", nil, sessionmove.Command{}},
		{"in the dry run", nil, sessionmove.Command{Check: true}},
		{"at the read of the place", func(w *world) func() bool { return w.step(native.TransferStepRead) }, sessionmove.Command{}},
	} {
		w := newWorld(t)
		began := w.clock.Now()
		doubt := func() {
			began, w.placeErr = w.clock.Now(), sessionmove.ErrOldEnd
			w.on(func() bool { return w.clock.Now().Sub(began) >= 2*time.Minute }, func() { w.placeErr = nil })
		}
		if tc.when == nil {
			doubt()
		} else {
			w.on(tc.when(w), doubt)
		}
		out := w.run(context.Background(), tc.command)
		if out.Code != sessionmove.ExitDone || strings.Count(out.progress, waits) != 1 {
			t.Errorf("%s: the run ended with %d, the text\n%s\nand the progress\n%s", tc.name, out.Code, out.Text, out.progress)
		}
		if start := w.record().Change; !tc.command.Check && (start == nil || start.Start == nil || start.Start.Seq != w.settled) {
			t.Errorf("%s: the record is %s", tc.name, w.raw)
		}
	}

	w := newWorld(t)
	w.placeErr = sessionmove.ErrOldEnd
	ctx, stop := context.WithCancel(context.Background())
	w.on(func() bool { return w.clock.Now().After(morning.Add(time.Minute)) }, stop)
	if out := w.run(ctx, sessionmove.Command{}); w.raw != nil || w.Requests != 0 {
		t.Errorf("the run that was stopped while it waited sent %d requests, wrote %s and said\n%s", w.Requests, w.raw, out.Text)
	}

	w = newWorld(t)
	w.placeErr, w.Offered = sessionmove.ErrOldEnd, false
	ctx, stop = context.WithCancel(context.Background())
	w.on(func() bool { return w.clock.Now().After(morning.Add(time.Minute)) }, stop)
	if out := w.run(ctx, sessionmove.Command{}); out.Code != sessionmove.ExitRefused || out.progress != "" || !strings.Contains(out.Text, "not_offered") {
		t.Errorf("the run that another cause refuses ended with %d, the text\n%s\nand the progress\n%s", out.Code, out.Text, out.progress)
	}
}

func TestARunSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.movedBefore(morning.Add(-time.Minute))
	if out := w.run(context.Background(), sessionmove.Command{}); strings.Count(out.progress, " waits    for the sign-in service: the path's last change is not over, which takes up to 12 minutes\n") != 1 {
		t.Errorf("the progress was\n%s", out.progress)
	}
}

func TestALaterRunTakesOver(t *testing.T) {
	t.Parallel()
	takenOver := func(what string, out output, text string) {
		t.Helper()
		if out.Code != sessionmove.ExitOpen {
			t.Errorf("%s: the exit code is %d", what, out.Code)
		}
		requireText(t, what, out.Text, text)
	}
	t.Run("and ends the move", func(t *testing.T) {
		w := newWorld(t)
		var later output
		w.on(w.step(native.TransferStepLogins), func() { later = w.run(context.Background(), sessionmove.Command{}) })
		takenOver("the earlier run", w.run(context.Background(), sessionmove.Command{}), "taken over: run "+hex("3")+" has ended move "+hex("2")+". The record says that native serves ses_moved.\n")
		if later.Code != sessionmove.ExitDone {
			t.Errorf("the later run ended with\n%s", later.Text)
		}
	})
	t.Run("and is stopped", func(t *testing.T) {
		w := newWorld(t)
		w.on(w.step(native.TransferStepLogins), func() {
			ctx, stop := context.WithCancel(context.Background())
			w.on(func() bool { return w.record().Run == hex("3") }, stop)
			w.run(ctx, sessionmove.Command{})
		})
		takenOver("the earlier run", w.run(context.Background(), sessionmove.Command{}), "still open: run "+hex("3")+" took over, and it works on move "+hex("2")+".\n  The sign-in service says native. Nobody serves ses_moved now.\n")
	})
	t.Run("and both start together", func(t *testing.T) {
		w := newWorld(t)
		var other output
		w.before("write the record at ask", func() { other = w.run(context.Background(), sessionmove.Command{}) })
		takenOver("the run that lost", w.run(context.Background(), sessionmove.Command{}), "taken over: run "+hex("3")+" has ended move "+hex("4")+". The record says that native serves ses_moved.\n")
		if other.Code != sessionmove.ExitDone || len(w.Changes) != 1 {
			t.Errorf("the run that won ended with\n%safter %d changes", other.Text, len(w.Changes))
		}
	})
	for _, how := range []string{"at once", "after another move's change"} {
		t.Run("and is refused "+how+", before the earlier one sends its request", func(t *testing.T) {
			w := newWorld(t)
			if how != "at once" {
				w.movedBefore(morning.Add(-time.Minute))
			}
			w.before("ask for native", func() {
				w.Offered = false
				if out := w.run(context.Background(), sessionmove.Command{}); !strings.HasPrefix(out.Text, "given up: ") {
					t.Errorf("the later run ended with\n%s", out.Text)
				}
				w.Offered = true
			})
			raw, changes := "", len(w.Changes)
			w.on(func() bool {
				return w.raw != nil && w.record().State == native.TransferClosed && w.record().Run == hex("3")
			}, func() { raw = string(w.raw) })
			out := w.run(context.Background(), sessionmove.Command{})
			takenOver("the earlier run", out, "taken over: run "+hex("3")+" has ended move "+hex("2")+". The record says that legacy serves ses_moved.\n")
			if string(w.raw) != raw || w.Path != "legacy" || len(w.Changes) != changes {
				t.Errorf("the earlier run changed the ended move: the path is %s, and the record\n%s", w.Path, w.raw)
			}
		})
	}
}

func TestAWrongClockOfTheRunLosesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		off  time.Duration
		text string
	}{
		{"an hour ahead", time.Hour, "went back: legacy serves ses_moved, change 2\n  reason: the 15 minutes to read the old side's place and topics were over before this run began\n"},
		{"an hour behind", -time.Hour, "handed over: native serves ses_moved after 480, change 1\n"},
	} {
		w := newWorld(t)
		w.on(w.step(native.TransferStepRead), func() { panic(died{}) })
		if out := w.run(context.Background(), sessionmove.Command{}); !out.died {
			t.Fatalf("%s: the first run ended with\n%s", tc.name, out.Text)
		}
		var progress strings.Builder
		mover := w.mover(&progress)
		mover.Clock = clocktest.WithNow(w.clock, func() time.Time { return w.clock.Now().Add(tc.off) })
		result := mover.Run(context.Background(), sessionmove.Command{Session: session})
		requireText(t, tc.name, result.Text, tc.text)

		w = newWorld(t)
		mover = w.mover(&progress)
		mover.Clock = clocktest.WithNow(w.clock, func() time.Time { return w.clock.Now().Add(tc.off) })
		w.on(w.step(native.TransferStepRead), func() {
			if waited := w.clock.Now().Sub(morning); waited < oldLogins {
				t.Errorf("%s: the run waited %s for the old logins", tc.name, waited)
			}
		})
		if result := mover.Run(context.Background(), sessionmove.Command{Session: session}); result.Code != sessionmove.ExitDone {
			t.Errorf("%s: a whole run ended with\n%s", tc.name, result.Text)
		}
	}
}
