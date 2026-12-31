package sessionmove_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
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
10:14:31Z consumer deleted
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
		{"before the move", func(*world) func() bool { return func() bool { return true } }, `stopped: no move of ses_moved was opened. Nothing was written.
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
		takenOver("the earlier run", w.run(context.Background(), sessionmove.Command{}), "taken over: run "+hex("3")+" took over and has ended move "+hex("2")+". The record says that native serves ses_moved.\n")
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
		takenOver("the run that lost", w.run(context.Background(), sessionmove.Command{}), "taken over: run "+hex("3")+" took over and has ended move "+hex("4")+". The record says that native serves ses_moved.\n")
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
			takenOver("the earlier run", out, "taken over: run "+hex("3")+" took over and has ended move "+hex("2")+". The record says that legacy serves ses_moved.\n")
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
