package sessionmove_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestTheSecondReadOfFanOutIsComparedWithTheLog holds the run to a gap for each doubt about what fan-out read last.
func TestTheSecondReadOfFanOutIsComparedWithTheLog(t *testing.T) {
	t.Parallel()
	const gap = "25 10:01:11"
	closed := func(do func(n *nativeSide)) func(*nativeSide) {
		return func(n *nativeSide) { n.on(n.closes(), func() { do(n) }) }
	}
	for _, tc := range []struct {
		name string
		set  func(n *nativeSide)
		lost string
		asks int
	}{
		{name: "it read all", set: func(*nativeSide) {}},
		{name: "a message that it read is gone", set: closed(func(n *nativeSide) { n.gone[895] = true }), lost: gap},
		{name: "the log has lost the last message that it read, and another one has its number", set: closed(func(n *nativeSide) { n.look, n.refilled = n.slice, n.slice }), lost: gap},
		{name: "the log has lost its end below the start, and fan-out has seen it", set: closed(func(n *nativeSide) {
			n.before, n.through, n.id, n.renamed = n.id, 800, "log-one.b2", n.clock.Now()
		}), lost: gap},
		{name: "one place was last written a day before", set: func(n *nativeSide) { n.written = morning.Add(-25 * time.Hour) }, lost: "24 09:02:11"},
		{name: "its second look is more than 20,000 messages behind", set: closed(func(n *nativeSide) { n.slice, n.world.last = n.look+20_001, n.look+20_001 }), lost: gap},
		{name: "the log has dropped the message after the second look", set: closed(func(n *nativeSide) { n.first = 892 }), lost: gap},
		{name: "the log begins with the message after the second look", set: closed(func(n *nativeSide) { n.first = 891 })},
		{name: "it has not seen that the log was replaced", set: closed(func(n *nativeSide) { n.sliceLog, n.world.log, n.id = n.id, "log-two", "log-two.c3" }), lost: gap},
		{name: "its stores do not answer", set: closed(func(n *nativeSide) { n.storesErr = errStores }), lost: gap},
		{name: "its stores do not answer once", set: closed(func(n *nativeSide) {
			n.storesErr = errStores
			n.on(func() bool { return n.clock.Now().Sub(n.servesFrom) > n.comesAfter+10*time.Second }, func() { n.storesErr = nil })
		})},
		{name: "a second mark owes a gap", set: closed(func(n *nativeSide) {
			n.mark = &sessionmove.Mark{LogID: logID, Seq: 890, Stay: 1, OwesSince: morning.Add(-time.Hour)}
		}), lost: "02 09:02:11 or earlier"},
		{name: "a mark of another stay owes a gap", set: closed(func(n *nativeSide) {
			n.mark = &sessionmove.Mark{LogID: logID, Seq: 890, Stay: 7, OwesSince: morning.Add(-time.Hour)}
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := onNative(t)
			n.finished = 4
			tc.set(n)
			out := n.goBack()
			if out.Code != sessionmove.ExitDone {
				t.Fatalf("the move ended with %d and\n%s%s", out.Code, out.progress, out.Text)
			}
			n.requireStart(t, begins{seq: 890, lost: tc.lost})
			if says := "  messages may be missing since 2026-0"; strings.Contains(out.Text, says) != (tc.lost != "") {
				t.Errorf("the output is\n%s", out.Text)
			}
		})
	}
}

func TestAWayBackWaitsHalfAnHourForTheConsumer(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.comesAfter, n.noted = -1, true
	out := n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:14:11")
	requireText(t, "the result", out.Text, "handed back: legacy serves ses_moved after 610, change 2\n  "+ownUnread+"  nobody could tell whether fan-out had read all, so the agent hears that messages since 2026-02-25T10:01:11Z may be missing\n")
	if waited := n.clock.Now().Sub(n.servesFrom); waited != 30*time.Minute || n.start().Back.Places == nil {
		t.Errorf("the run waited %s, and the record is\n%s", waited, n.raw)
	}
	raw := string(n.raw)
	n.comesAfter = 0
	if again := n.goBack(); again.Result != out.Result || string(n.raw) != raw {
		t.Errorf("the same command later gave\n%s and the record\n%s", again.Text, n.raw)
	}
}

// TestTheSameCommandDoesWhatIsOwed stops a run right after the close and starts the command again.
func TestTheSameCommandDoesWhatIsOwed(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.on(n.step(native.TransferStepEnd), n.countIsDown)
	ctx, stop := context.WithCancel(context.Background())
	n.on(n.closes(), stop)
	stopped := n.run(ctx, toLegacy)
	requireText(t, "the stopped run", stopped.Text, "handed back: legacy serves ses_moved after 610, change 2\n  "+ownUnread+`  owed: the end of its list on native. Run the same command again.
  owed: whether fan-out had read all. Run the same command again before 10:45:11Z.
`)
	changes, requests := len(n.Changes), n.Requests
	check := n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, Check: true})
	if stopped.Code != sessionmove.ExitOpen || check.Result != stopped.Result {
		t.Errorf("the stopped run ended with %d, and the dry run after it with %d and\n%s", stopped.Code, check.Code, check.Text)
	}
	n.answers, n.Path, n.Link = nil, sessionmove.PathNone, ""
	out := n.goBack()
	requireText(t, "the progress of the next run", out.progress, `10:15:11Z end      its list on native has ended
10:15:11Z waits    for the listener to make the session's consumer, which it does once the program is connected
10:15:41Z compared fan-out had read all that the log holds
`)
	requireText(t, "the next run", out.Text, "handed back: legacy serves ses_moved after 610, change 2\n  "+ownUnread)
	raw := string(n.raw)
	last := n.goBack()
	if last.Result != out.Result || last.progress != "" || string(n.raw) != raw || len(n.Changes) != changes || n.Requests != requests || n.ends != 1 {
		t.Errorf("after all was done, the same command gave\n%s%s and the record\n%s", last.progress, last.Text, n.raw)
	}
}

func TestTheCloseWaitsUntilItHasReadTheSubagents(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.subagents = map[string]uint64{"ses_moved.b": 700}
	n.during(native.TransferStepEnd, 20*time.Minute, func() {
		n.countIsDown()
		n.subagentsErr = errDown
	}, func() { n.subagentsErr = nil })
	n.on(n.closes(), func() {
		if left := n.start().Back.Left; left == nil || !slices.Equal(left.Subagents, []string{"ses_moved.b"}) {
			t.Errorf("the record at the close is\n%s", n.raw)
		}
		n.answers = nil
	})
	out := n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:34:11")
	requireText(t, "the result", out.Text, "handed back: legacy serves ses_moved after 610, change 2\n  "+ownUnread+"  stays behind: mail for its subagents ses_moved.b\n")
	if waits := strings.Count(out.progress, "waits    for the log: "+errDown.Error()+"\n"); waits != 1 {
		t.Errorf("the run says %d times that it waits for the log:\n%s", waits, out.progress)
	}
}

func TestSubagentMailAfterTheCloseDoesNotStayBehind(t *testing.T) {
	t.Parallel()
	n := begunOnNative(t)
	n.copies, n.finished, n.mine = nil, 0, nil
	n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
		return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: native.SessionCallRefusalUnavailable}
	}
	n.on(n.closes(), func() {
		n.answers = nil
		n.subagents = map[string]uint64{"ses_moved.b": n.append()}
	})
	n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, WithoutStores: true})
	if back := n.record().Change.Start.Back; back != nil && back.Left != nil {
		t.Fatalf("the record says that this stays behind: %+v", *back.Left)
	}
}

func TestAListThatChangesAfterTheCloseIsEndedAllTheSame(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.states(750, 1, taken)
	n.during(native.TransferStepEnd, 5*time.Minute, n.countIsDown, func() { n.answers = nil })
	n.on(n.closes(), func() { n.entries = n.entries[:1] })
	out := n.goBack()
	if out.Code != sessionmove.ExitDone || n.ends != 1 {
		t.Errorf("after %d ends the run said\n%s%s", n.ends, out.progress, out.Text)
	}
	n.requireStart(t, begins{seq: 610, unread: "02 09:12:22", topics: []string{taken}, lost: "02 09:14:41"})
	n.requireNoMailLost()
}

// TestAnEndThatTheLogLosesIsWrittenOnceMore takes the end of a replaced session's list out of the log, so its mail
// would go to the other session again beside the old side.
func TestAnEndThatTheLogLosesIsWrittenOnceMore(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.handsOver(620)
	loses := func() { n.entries = n.entries[:len(n.entries)-1] }
	n.on(func() bool { return n.consumer && n.ends == 1 }, loses)
	if out := n.goBack(); out.Code != sessionmove.ExitDone || n.ends != 2 || !n.ended() {
		t.Errorf("after %d ends the run said\n%s%s", n.ends, out.progress, out.Text)
	}
	loses()
	n.logErr = errDown
	if out := n.goBack(); out.Code != sessionmove.ExitOpen || !strings.HasSuffix(out.Text, "  nobody could read whether its list on native has still ended. Run the same command again.\n") {
		t.Errorf("while the log did not answer, the same command said\n%s", out.Text)
	}
	n.logErr = nil
	if out := n.goBack(); out.Code != sessionmove.ExitDone || n.ends != 3 || !n.ended() {
		t.Errorf("the same command later said after %d ends\n%s%s", n.ends, out.progress, out.Text)
	}
}
