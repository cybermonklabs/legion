package sessionmove_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var toLegacy = sessionmove.Command{To: native.SideLegacy}

func (n *nativeSide) goBack() output { return n.run(context.Background(), toLegacy) }

func TestTheOutputOfAWayBack(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	out := n.goBack()
	requireText(t, "the progress", out.progress, "10:02:11Z          "+ownUnread+`10:02:11Z opened   move `+hex("3")+`. Only a program of ses_moved that is connected to native is served now. Its mail is kept.
10:02:11Z path     legacy, change 2. Up to 12 minutes until the native logins end.
10:02:11Z          From here the move goes only forward.
10:14:11Z place    610, up to which native has settled all
10:14:11Z topics   2 taken along
10:14:11Z closed   legacy serves ses_moved from now on.
10:14:11Z waits    for the listener to make the session's consumer, which it does once the program is connected
10:14:41Z compared fan-out had read all that the log holds
`)
	requireText(t, "the result", out.Text, "handed back: legacy serves ses_moved after 610, change 2\n  "+ownUnread)
	if out.Code != sessionmove.ExitDone {
		t.Errorf("the exit code is %d", out.Code)
	}
	n.requireNoMailLost()
}

func TestAStoppedWayBackSaysWhereItStands(t *testing.T) {
	t.Parallel()
	const connected = "Only a program of ses_moved that is connected to native is served now."
	for _, tc := range []struct {
		name string
		when func(n *nativeSide) func() bool
		text string
	}{
		{"while the native logins end", func(n *nativeSide) func() bool { return n.step(native.TransferStepLogins) }, "the native logins to end, since 10:02:11Z.\n  The sign-in service says legacy. " + connected},
		{"at the stores", func(n *nativeSide) func() bool { return n.step(native.TransferStepRead) }, "the stores of the native side, since 10:14:11Z.\n  The sign-in service says legacy. Nobody serves ses_moved now."},
		{"at the end of the list", func(n *nativeSide) func() bool { return n.step(native.TransferStepEnd) }, "the end of its list on native, since 10:14:11Z.\n  The sign-in service says legacy. Nobody serves ses_moved now."},
	} {
		n := onNative(t)
		ctx, stop := context.WithCancel(context.Background())
		n.on(tc.when(n), func() {
			n.logErr = errDown
			stop()
		})
		out := n.run(ctx, toLegacy)
		requireText(t, tc.name, out.Text, "still open: stopped while move "+hex("3")+" waited for "+tc.text+" Run the same command again.\n")
		n.logErr = nil
		if next := n.goBack(); out.Code != sessionmove.ExitOpen || next.Code != sessionmove.ExitDone {
			t.Errorf("%s: the stopped run ended with %d, and the next one with %d and\n%s", tc.name, out.Code, next.Code, next.Text)
		}
	}
}

func TestALaterRunTakesAWayBackOver(t *testing.T) {
	t.Parallel()
	for _, step := range []native.TransferStep{native.TransferStepLogins, native.TransferStepRead, native.TransferStepEnd} {
		n := onNative(t)
		var later output
		n.on(n.step(step), func() { later = n.goBack() })
		out := n.goBack()
		requireText(t, "the earlier run", out.Text, "taken over: run "+n.record().Run+" has ended move "+hex("3")+". The record says that legacy serves ses_moved.\n")
		if later.Code != sessionmove.ExitDone || out.Code != sessionmove.ExitOpen || n.ends != 1 || len(n.Changes) != 2 {
			t.Errorf("%s: after %d ends and %d changes, the later run ended with\n%s", step, n.ends, len(n.Changes), later.Text)
		}
	}
}

func TestARequestForLegacyWaitsOutTheLastChange(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.Changes[0].At = morning.Add(-time.Minute)
	out := n.goBack()
	if strings.Count(out.progress, " waits    for the sign-in service: the path's last change is not over, which takes up to 12 minutes\n") != 1 || out.Code != sessionmove.ExitDone {
		t.Errorf("the run ended with %d and\n%s%s", out.Code, out.progress, out.Text)
	}

	n = onNative(t)
	n.refusesFrom(n.asks(native.SideLegacy), "not_operator")
	out = n.goBack()
	requireText(t, "without the right", out.Text, "still open: move "+hex("3")+" waits for a person, since 10:02:11Z.\n  not_operator: the login of this command may not move a session. Give it the right\n  The sign-in service says native. Only a program of ses_moved that is connected to native is served now. Run the same command again.\n")
	accepts(n.world)
	if out = n.goBack(); out.Code != sessionmove.ExitDone {
		t.Errorf("with the right, the move ended with\n%s", out.Text)
	}
}
