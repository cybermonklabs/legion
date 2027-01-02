package sessionmove_test

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (n *nativeSide) closes() func() bool {
	return func() bool { return n.record().State == native.TransferClosed && n.record().To == native.SideLegacy }
}

func (n *nativeSide) during(step native.TransferStep, long time.Duration, begin, end func()) {
	n.on(n.step(step), func() {
		until := n.clock.Now().Add(long)
		begin()
		n.on(func() bool { return !n.clock.Now().Before(until) }, end)
	})
}

func (n *nativeSide) requireClosed(t testing.TB, out output, code int, at string) {
	t.Helper()
	n.watch()
	if out.Code != code || n.record().State != native.TransferClosed || n.servesFrom.Format("15:04:05") != at {
		t.Fatalf("the move ended with %d, want %d, and the old side serves from %s, want %s:\n%s%s", out.Code, code, n.servesFrom.Format("15:04:05"), at, out.progress, out.Text)
	}
}

func TestStoresThatCannotBeReadHoldAMoveForAQuarterOfAnHour(t *testing.T) {
	t.Parallel()
	read := native.TransferStepRead
	unreadable := begins{seq: stayStart, source: native.StartSourceNone, reason: native.FloorUnknownUnreadable}
	storesEnd := func(n *nativeSide) {
		n.during(read, 20*time.Minute, func() { n.storesErr = errStores }, func() { n.storesErr = nil })
	}
	for _, tc := range []struct {
		name    string
		without bool
		set     func(n *nativeSide)
		want    begins
		at      string
		waits   string
	}{
		{name: "for 20 minutes", set: storesEnd, want: unreadable, at: "10:30:11", waits: "the stores of the native side: fan-out's store does not answer"},
		{name: "for 20 minutes, and the operator goes without them", without: true, set: storesEnd, want: unreadable, at: "10:15:11"},
		{name: "since the login may not read them, and the operator goes without them", without: true, set: func(n *nativeSide) {
			n.during(read, 20*time.Minute, func() { n.storesErr = sessionmove.ErrDenied }, func() { n.storesErr = nil })
		}, want: unreadable, at: "10:15:11"},
		{name: "for 10 minutes", set: func(n *nativeSide) {
			n.during(read, 10*time.Minute, func() { n.storesErr = errStores }, func() { n.storesErr = nil })
		}, want: begins{seq: 610, unread: "02 09:12:22"}, at: "10:24:11", waits: "the stores of the native side: fan-out's store does not answer"},
		{name: "after the log has dropped the start of the stay", set: func(n *nativeSide) { storesEnd(n); n.first = 550 }, want: begins{seq: 549, source: native.StartSourceNone, reason: native.FloorUnknownUnreadable}, at: "10:30:11"},
		{name: "after it signed in over a handover", set: func(n *nativeSide) {
			n.handsOver(620)
			n.states(750, 1, taken)
			storesEnd(n)
		}, want: begins{seq: 750, source: native.StartSourceNone, reason: native.FloorUnknownUnreadable, topics: []string{taken}}, at: "10:30:11"},
		{name: "not at all, but the log for three hours", set: func(n *nativeSide) {
			n.during(read, 3*time.Hour, func() { n.logErr = errDown }, func() { n.logErr = nil })
		}, want: begins{seq: 610, unread: "02 09:12:22"}, at: "13:14:11", waits: "the log: no answer"},
		{name: "not at all, but the log is another one, and fan-out has not seen that", set: func(n *nativeSide) {
			n.on(n.step(read), func() { n.sliceLog = n.id; n.logIsLost("log-two") })
			n.on(n.step(native.TransferStepEnd), func() { n.sliceLog = "" })
		},
			want: begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownStreamReplaced, log: "log-two"}, at: "10:14:11"},
		{name: "once the place is read, and the log has lost its end below it", set: func(n *nativeSide) {
			n.during(native.TransferStepEnd, 20*time.Minute, func() {
				n.countIsDown()
				n.storesErr = errStores
				for seq := uint64(601); seq <= n.world.last; seq++ {
					n.stored[seq] = n.clock.Now().Add(time.Second)
				}
			}, func() { n.answers, n.storesErr = nil, nil })
		}, want: begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownUnreadable, unread: "02 09:12:22", lost: "25 10:01:11"}, at: "10:15:11"},
		{name: "once the place is read", set: func(n *nativeSide) {
			n.during(native.TransferStepEnd, 20*time.Minute, func() { n.countIsDown(); n.storesErr = errStores }, func() { n.answers, n.storesErr = nil, nil })
		}, want: begins{seq: 610, unread: "02 09:12:22", lost: "25 10:01:11"}, at: "10:15:11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := onNative(t)
			tc.set(n)
			out := n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, WithoutStores: tc.without})
			n.requireClosed(t, out, sessionmove.ExitDone, tc.at)
			n.requireStart(t, tc.want)
			n.requireNoMailLost()
			if reason := "  place: unknown (" + string(tc.want.reason) + "), so messages may be missing\n"; tc.want.reason != "" && !strings.Contains(out.Text, reason) {
				t.Errorf("the output lacks %q:\n%s", reason, out.Text)
			}
			if tc.waits != "" && strings.Count(out.progress, "waits    for "+tc.waits+"\n") != 1 {
				t.Errorf("the progress does not say once that the run waits for %s:\n%s", tc.waits, out.progress)
			}
		})
	}
}

// TestAfterAHandoverTheOldSideBeginsAtTheEnd takes back a session that another one has replaced: its mail goes there
// until the end of its list stands, so the old side may not serve before, however long that takes.
func TestAfterAHandoverTheOldSideBeginsAtTheEnd(t *testing.T) {
	t.Parallel()
	replaced := func() *nativeSide {
		n := onNative(t)
		n.handsOver(620)
		n.copies, n.finished, n.mine = []uint64{520, 610}, 2, []uint64{520, 610, 700, 880}
		n.wentTo = &native.MoveEndWentTo{Session: "ses_other", Since: uint64(n.stored[620].UnixMilli())}
		return n
	}
	for _, tc := range []struct {
		name string
		set  func(n *nativeSide)
		want begins
		at   string
	}{
		{"at once", func(*nativeSide) {}, begins{seq: 901, source: native.StartSourceEnd}, "10:14:11"},
		{"after the read service was down for an hour", func(n *nativeSide) {
			n.during(native.TransferStepEnd, time.Hour, n.countIsDown, func() { n.answers = nil })
		}, begins{seq: 901, source: native.StartSourceEnd}, "11:14:11"},
		{"after the stores were down for 20 minutes", func(n *nativeSide) {
			n.during(native.TransferStepRead, 20*time.Minute, func() { n.storesErr = errStores }, func() { n.storesErr = nil })
		}, begins{seq: 901, source: native.StartSourceEnd}, "10:34:11"},
		{"where the end stands, while the read service tells nothing of it", func(n *nativeSide) {
			n.on(n.ended, func() {
				n.countIsDown()
				until := n.clock.Now().Add(10 * time.Minute)
				n.on(func() bool { return !n.clock.Now().Before(until) }, func() { n.answers = nil })
				panic(died{})
			})
		}, begins{seq: 901}, "10:15:11"},
		{"but the log has lost that end while nobody could count", func(n *nativeSide) {
			n.countsAfter = time.Hour
			n.on(n.ended, func() {
				n.countIsDown()
				at := n.clock.Now()
				n.on(func() bool { return n.clock.Now().Sub(at) >= 20*time.Second }, func() { n.entries = n.entries[:len(n.entries)-1] })
				n.on(func() bool { return n.clock.Now().Sub(at) >= 30*time.Second }, func() { n.answers, n.countsAfter = nil, 0 })
			})
		}, begins{seq: 902, source: native.StartSourceEnd}, "10:14:43"},
		{"where the end stands, while the read service names another entry", func(n *nativeSide) {
			n.countsAfter = time.Hour
			n.on(n.ended, func() {
				n.namesAnother()
				n.fanOutPasses()
				n.fanOutPasses()
				until := n.clock.Now().Add(20 * time.Second)
				n.on(func() bool { return !n.clock.Now().Before(until) }, func() { n.answers, n.countsAfter = nil, 0 })
			})
		}, begins{seq: 901, source: native.StartSourceEnd}, "10:14:31"},
		{"in a log that has just lost its end", func(n *nativeSide) {
			n.on(n.step(native.TransferStepEnd), func() { n.before, n.through, n.id, n.renamed = n.id, 800, "log-one.b2", n.clock.Now() })
		}, begins{seq: 901, source: native.StartSourceEnd, lost: "25 10:01:11"}, "10:14:11"},
		{"but the log has dropped the handover", func(n *nativeSide) { n.on(n.step(native.TransferStepEnd), func() { n.entries = nil }) }, begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownNoList}, "10:14:11"},
	} {
		n := replaced()
		tc.set(n)
		n.on(n.step(native.TransferStepEnd), func() {
			if start := n.start(); start.Source != native.StartSourceEnd || start.Seq != 620 {
				t.Errorf("%s: before the end, the record holds the start %d from %s", tc.name, start.Seq, start.Source)
			}
		})
		n.on(n.closes(), func() {
			if n.start().Back.Places == nil {
				t.Errorf("%s: the closed record owes no comparison:\n%s", tc.name, n.raw)
			}
		})
		out := n.goBack()
		if out.died {
			out = n.goBack()
		}
		n.requireClosed(t, out, sessionmove.ExitDone, tc.at)
		n.requireStart(t, tc.want)
		n.requireNoMailLost()
		if back := n.start().Back; back == nil || back.WentTo == nil || back.WentTo.SessionID != "ses_other" || !back.WentTo.Since.Equal(n.stored[620]) {
			t.Errorf("%s: the record does not say where the mail went:\n%s", tc.name, n.raw)
		}
		if says := "  its mail went to ses_other since 2026-03-02T09:12:31Z\n"; !strings.Contains(out.Text, says) {
			t.Errorf("%s: the output lacks %q:\n%s", tc.name, says, out.Text)
		}
		for _, request := range n.asked {
			if from := request.OldSideFrom; from != nil && from.LogSeq < 901 && len(n.entries) > 0 {
				t.Errorf("%s: a request names the start %+v of the old side, before the end", tc.name, *from)
			}
		}
	}
}

// TestALastEntryThatChangesIsReadAgain changes the session's list after the run has read it.
func TestALastEntryThatChangesIsReadAgain(t *testing.T) {
	t.Parallel()
	renewed := func(n *nativeSide) { n.states(750, 1, taken) }
	loses := func(n *nativeSide) { n.entries = n.entries[:len(n.entries)-1] }
	for _, tc := range []struct {
		name    string
		begun   bool
		set     func(n *nativeSide)
		changes func(n *nativeSide)
		dies    bool
		at      string
		want    begins
		ends    int
	}{
		{name: "a new list", changes: func(n *nativeSide) { n.states(n.append(), 1, taken) }, want: begins{seq: 610, unread: "02 09:12:22", topics: []string{taken}}, ends: 1},
		{name: "a handover, while the read service is down for ten minutes", changes: func(n *nativeSide) {
			n.handsOver(n.append())
			n.countIsDown()
			until := n.clock.Now().Add(10 * time.Minute)
			n.on(func() bool { return !n.clock.Now().Before(until) }, func() { n.answers = nil })
		}, at: "10:24:11", want: begins{seq: 902, source: native.StartSourceEnd}, ends: 1},
		{name: "a handover", changes: func(n *nativeSide) { n.handsOver(n.append()) }, want: begins{seq: 902, source: native.StartSourceEnd}, ends: 1},
		{name: "the log loses the newest list", set: renewed, changes: loses, want: begins{seq: 610, unread: "02 09:12:22", topics: []string{taken}, lost: "02 09:14:41"}, ends: 1},
		{name: "the log loses the newest list, and the run is another one", set: renewed, changes: loses, dies: true, want: begins{seq: 610, unread: "02 09:12:22", topics: []string{taken}, lost: "02 09:10:31"}, ends: 1},
		{name: "the log loses the only list of the stay", changes: func(n *nativeSide) { n.entries = nil; n.states(470, 0, followed) }, want: begins{seq: 610, unread: "02 09:12:22", lost: "02 09:10:31"}, ends: 1},
		{name: "the log loses a handover", set: func(n *nativeSide) { n.handsOver(620) }, changes: loses, want: begins{seq: 610, unread: "02 09:12:22", lost: "02 09:12:31"}, ends: 1},
		{name: "the log loses a handover, and the session's record cannot be read at once", set: func(n *nativeSide) { n.handsOver(620) }, changes: func(n *nativeSide) {
			loses(n)
			until := n.clock.Now().Add(10 * time.Second)
			n.noRecord = true
			n.on(func() bool { return !n.clock.Now().Before(until) }, func() { n.noRecord = false })
		}, at: "10:14:21", want: begins{seq: 610, unread: "02 09:12:22", lost: "02 09:12:31"}, ends: 1},
		{name: "a handover without topics, for a session that had no entry", begun: true, set: func(n *nativeSide) { n.entries, n.copies, n.finished = nil, nil, 0 }, changes: func(n *nativeSide) {
			n.states(500, 0, taken)
			n.handsOver(620)
			n.entries = n.entries[1:]
			n.last().List.Topics = nil
		}, want: begins{seq: 901, source: native.StartSourceEnd, topics: []string{}, lost: "02 09:12:31"}, ends: 1},
		{name: "a list of a later stay", changes: func(n *nativeSide) { n.states(n.append(), 5, taken) }, want: begins{seq: 610, unread: "02 09:12:22"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := onNative(t)
			if tc.begun {
				n = begunOnNative(t)
			}
			if tc.set != nil {
				tc.set(n)
			}
			n.on(n.step(native.TransferStepEnd), func() {
				tc.changes(n)
				if tc.dies {
					panic(died{})
				}
			})
			out := n.goBack()
			if tc.dies {
				out = n.goBack()
			}
			n.requireClosed(t, out, sessionmove.ExitDone, cmp.Or(tc.at, "10:14:11"))
			n.requireStart(t, tc.want)
			n.requireNoMailLost()
			if n.ends != tc.ends {
				t.Errorf("the read service wrote %d ends", n.ends)
			}
		})
	}
}

// TestAReadServiceThatDoesNotAnswerHoldsTheSessionForAMinute holds the run to let the old side serve then, and to ask
// for the end afterwards.
func TestAReadServiceThatDoesNotAnswerHoldsTheSessionForAMinute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		long     time.Duration
		another  bool
		begun    bool
		replacer bool
		left     *native.TransferLeft
		code     int
	}{
		{name: "for half a minute", long: 30 * time.Second},
		{name: "for five minutes", long: 5 * time.Minute, replacer: true, left: &native.TransferLeft{}},
		{name: "for five minutes, of a session that never replaced one", long: 5 * time.Minute},
		{name: "for five minutes, since it names another last entry", long: 5 * time.Minute, another: true},
		{name: "for five minutes, of a session that began on native", long: 5 * time.Minute, begun: true, left: &native.TransferLeft{}},
		{name: "for two hours", long: 2 * time.Hour, replacer: true, left: &native.TransferLeft{}, code: sessionmove.ExitOpen},
	} {
		n, stay := onNative(t), uint64(1)
		if tc.begun {
			n, stay = begunOnNative(t), 0
		}
		n.replacer, n.finished = tc.replacer, 4
		begin := n.countIsDown
		if tc.another {
			begin = n.namesAnother
		}
		n.during(native.TransferStepEnd, tc.long, begin, func() { n.answers = nil })
		n.on(n.closes(), func() {
			back := n.start().Back
			if owed := back.EndOwed != nil; owed != (tc.long > time.Minute) || !reflect.DeepEqual(back.Left, tc.left) {
				t.Errorf("%s: the closed record is\n%s", tc.name, n.raw)
			}
			if owed := back.EndOwed; owed != nil && (*owed != native.TransferEndOwed{Stay: stay, LogID: logID, LogSeq: 500}) {
				t.Errorf("%s: the closed record owes the end %+v", tc.name, owed)
			}
		})
		at := "10:14:41"
		if tc.long > time.Minute {
			at = "10:15:11"
		}
		out := n.goBack()
		n.requireClosed(t, out, tc.code, at)
		if tc.code != sessionmove.ExitDone {
			if says := "  owed: the end of its list on native. Run the same command again.\n"; !strings.Contains(out.Text, says) || n.clock.Now().Sub(n.servesFrom) < 30*time.Minute || n.ends != 0 {
				t.Errorf("%s: the run ended at %s with\n%s", tc.name, n.clock.Now(), out.Text)
			}
			changes, requests := len(n.Changes), n.Requests
			n.answers = nil
			if out = n.goBack(); out.Code != sessionmove.ExitDone || len(n.Changes) != changes || n.Requests != requests {
				t.Errorf("%s: the next run ended with %d after %d changes:\n%s", tc.name, out.Code, len(n.Changes), out.Text)
			}
		}
		if back := n.start().Back; back != nil && (back.EndOwed != nil || back.Left != nil) || n.ends != 1 {
			t.Errorf("%s: after %d ends the record is\n%s", tc.name, n.ends, n.raw)
		}
		n.requireStart(t, begins{seq: 890})
	}
}

// TestAPlaceCountsInTheLogThatStandsAtTheClose lets the log lose its end after the run has read the place, while nobody
// ends the session's list.
func TestAPlaceCountsInTheLogThatStandsAtTheClose(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.during(native.TransferStepEnd, 5*time.Minute, func() {
		n.before, n.through, n.id, n.renamed = n.id, 600, "log-one.b2", n.clock.Now()
		n.subagents = map[string]uint64{"ses_moved.b": 605}
		n.countIsDown()
	}, func() { n.answers = nil })
	out := n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:15:11")
	n.requireStart(t, begins{seq: 600, unread: "02 09:12:22"})
	if left := n.start().Back.Left; left == nil || !slices.Equal(left.Subagents, []string{"ses_moved.b"}) {
		t.Errorf("mail of a subagent at 605 is not in the record:\n%s", n.raw)
	}

	n = onNative(t)
	n.on(n.step(native.TransferStepEnd), func() {
		from := n.clock.Now()
		n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
			if now := n.clock.Now(); n.id == logID && now.Sub(from) >= time.Minute {
				n.before, n.through, n.id, n.renamed = n.id, 600, "log-one.b2", now
			}
			return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: native.SessionCallRefusalUnavailable}
		}
	})
	n.on(n.closes(), func() { n.answers = nil })
	out = n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:15:16")
	n.requireStart(t, begins{seq: 600, unread: "02 09:12:22", lost: "25 10:01:11"})

	n = onNative(t)
	n.entries, n.copies, n.finished = nil, nil, 0
	n.on(n.step(native.TransferStepEnd), func() { n.before, n.through, n.id, n.renamed = n.id, 470, "log-one.b2", n.clock.Now() })
	out = n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:14:11")
	n.requireStart(t, begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownStreamReplaced, topics: []string{taken}, at: "01 09:02:11", lost: "25 10:01:11"})

	n = onNative(t)
	n.on(n.step(native.TransferStepEnd), func() {
		n.before, n.through, n.id, n.renamed = "log-one.b2", 700, "log-one.b3", n.clock.Now()
	})
	out = n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:14:11")
	n.requireStart(t, begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownStreamReplaced, unread: "02 09:12:22", lost: "25 10:01:11"})
}

// TestASignInServiceThatForgetsTheSessionEndsNoLoginEarly takes the path and the changes away right after the change.
func TestASignInServiceThatForgetsTheSessionEndsNoLoginEarly(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.on(n.step(native.TransferStepLogins), func() { n.Path, n.Link, n.Changes = sessionmove.PathNone, "", nil })
	out := n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:14:11")
}

func TestARequestThatTheReadServiceDoesNotTakeIsNotRepeated(t *testing.T) {
	t.Parallel()
	refuses := func(n *nativeSide) {
		n.on(n.step(native.TransferStepEnd), func() {
			n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
				return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: native.SessionCallRefusalBadRequest}
			}
		})
	}
	n := onNative(t)
	refuses(n)
	out := n.goBack()
	n.requireClosed(t, out, sessionmove.ExitOpen, "10:14:11")
	if asked := len(n.asked); asked != 2 || n.start().Back.EndOwed == nil {
		t.Errorf("the run asked %d times, and the record is\n%s", asked, n.raw)
	}

	n = onNative(t)
	n.handsOver(620)
	refuses(n)
	out = n.goBack()
	requireText(t, "after a handover", out.Text, "still open: move "+hex("3")+" waits for a person, since 10:14:11Z.\n  bad_request: the read service does not take the request of this command for the end of the session's list. Use the version of the command that belongs to the service\n  The sign-in service says legacy. Nobody serves ses_moved now. Run the same command again.\n")
	n.answers = nil
	if out := n.goBack(); out.Code != sessionmove.ExitDone {
		t.Errorf("with the right version the move ended with\n%s", out.Text)
	}

	n = onNative(t)
	n.handsOver(620)
	n.countsAfter = time.Hour
	n.on(n.ended, func() {
		n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
			if n.record().State == native.TransferOpen && n.logErr == nil && n.clock.Now().Sub(n.endedAt) < 10*time.Second {
				n.logErr = errDown
				until := n.clock.Now().Add(3 * time.Second)
				n.on(func() bool { return !n.clock.Now().Before(until) }, func() { n.logErr = nil })
			}
			return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: native.SessionCallRefusalBadRequest}
		}
	})
	n.goBack()
	if n.record().State != native.TransferClosed {
		t.Errorf("nobody serves the session although its end stands, since the log did not answer once:\n%s", n.raw)
	}
}

func TestTheRecordHoldsWhatStaysBehind(t *testing.T) {
	t.Parallel()
	long, full := strings.Repeat("l", native.LeftNameMaxBytes+1), strings.Repeat("f", native.LeftNameMaxBytes)
	oldest := morning.Add(-30 * time.Hour)
	several := func(count int, name string) []string { return slices.Repeat([]string{name}, count) }
	for _, tc := range []struct {
		name string
		set  func(n *nativeSide)
		left *native.TransferLeft
		at   string
		says string
	}{
		{name: "mail of replaced sessions", set: func(n *nativeSide) {
			n.left = native.MoveEndLeft{Known: true, Messages: 12, OldestAt: uint64(oldest.UnixMilli()), Sessions: []string{"ses_a"}, MoreSessions: 3, Senders: []string{"ses_c"}, MoreSenders: true}
		}, left: &native.TransferLeft{Known: true, Messages: 12, OldestAt: oldest, Sessions: []string{"ses_a"}, MoreSessions: 3, Senders: []string{"ses_c"}, MoreSenders: true}, at: "10:14:11",
			says: "  stays behind: 12 unread messages since 2026-03-01T04:02:11Z for the replaced sessions ses_a and 3 more from ses_c and others\n"},
		{name: "more names than the record takes, and names that it does not take", set: func(n *nativeSide) {
			n.left = native.MoveEndLeft{Known: true, Messages: 1, OldestAt: uint64(oldest.UnixMilli()), Sessions: append(several(native.LeftNamesMax, full), "ses_z"), Senders: []string{long, "a\nb", "ses_c", ""}}
		}, left: &native.TransferLeft{Known: true, Messages: 1, OldestAt: oldest, Sessions: several(native.LeftNamesMax, full), MoreSessions: 1, Senders: []string{"ses_c"}, MoreSenders: true}, at: "10:14:11"},
		{name: "mail of its subagents after the start", set: func(n *nativeSide) {
			n.subagents = map[string]uint64{"ses_moved.older": 800, "ses_moved.newer": 895, long: 896}
		}, left: &native.TransferLeft{Known: true, Subagents: []string{"ses_moved.newer"}, MoreSubagents: 1}, at: "10:14:11",
			says: "  stays behind: mail for its subagents ses_moved.newer and 1 more\n"},
		{name: "a count that takes half a minute", set: func(n *nativeSide) {
			n.countsAfter = 30 * time.Second
			n.left.Messages, n.left.OldestAt = 2, uint64(oldest.UnixMilli())
		}, left: &native.TransferLeft{Known: true, Messages: 2, OldestAt: oldest}, at: "10:14:41"},
		{name: "a count that takes five minutes", set: func(n *nativeSide) {
			n.countsAfter = 5 * time.Minute
			n.left.Messages, n.left.OldestAt = 2, uint64(oldest.UnixMilli())
		}, left: &native.TransferLeft{}, at: "10:15:11", says: "  stays behind: nobody could count it, so unread mail of sessions that it replaced can be there\n"},
		{name: "subagents that nobody can look up for five minutes", set: func(n *nativeSide) {
			n.left.Messages, n.left.OldestAt = 2, uint64(oldest.UnixMilli())
			n.during(native.TransferStepEnd, 5*time.Minute, func() { n.subagentsErr = errDown }, func() { n.subagentsErr = nil })
		}, left: &native.TransferLeft{Known: true, Messages: 2, OldestAt: oldest}, at: "10:19:11"},
	} {
		n := onNative(t)
		n.finished = 4
		tc.set(n)
		out := n.goBack()
		n.requireClosed(t, out, sessionmove.ExitDone, tc.at)
		if back := n.start().Back; back == nil || !reflect.DeepEqual(back.Left, tc.left) {
			t.Errorf("%s: the record is\n%s", tc.name, n.raw)
		}
		if !strings.Contains(out.Text, tc.says) || n.ends != 1 {
			t.Errorf("%s: after %d ends, the output lacks %q:\n%s", tc.name, n.ends, tc.says, out.Text)
		}
	}

	n := onNative(t)
	n.finished, n.lost = 4, &native.MoveEndLost{Since: uint64(oldest.UnixMilli()), OpenStart: true}
	n.goBack()
	n.requireStart(t, begins{seq: 890, lost: "01 04:02:11 or earlier"})
}

// TestAPathThatIsSetToNativeStopsAWayBack sets the path back to native at each step, and then to legacy as the output
// asks for.
func TestAPathThatIsSetToNativeStopsAWayBack(t *testing.T) {
	t.Parallel()
	for _, step := range []native.TransferStep{native.TransferStepLogins, native.TransferStepRead, native.TransferStepEnd} {
		n := onNative(t)
		n.on(n.step(step), func() { n.Move(strings.Repeat("d", 32), native.SideNative) })
		out := n.goBack()
		says := "  other_path: another request has set its path to native. Set it to legacy with the operator's own entry, then run the same command again\n"
		if out.Code != sessionmove.ExitOpen || !strings.Contains(out.Text, says) || len(n.servedFrom) > 0 {
			t.Fatalf("%s: the run ended with %d and\n%s", step, out.Code, out.Text)
		}
		n.Move(strings.Repeat("c", 32), native.SideLegacy)
		if out = n.goBack(); out.Code != sessionmove.ExitDone {
			t.Fatalf("%s: the next run ended with %d and\n%s%s", step, out.Code, out.progress, out.Text)
		}
		if change := n.record().Change; change.Place != 4 || change.TransferID != strings.Repeat("c", 32) || n.ends != 1 {
			t.Errorf("%s: after %d ends the record is\n%s", step, n.ends, n.raw)
		}
		n.requireStart(t, begins{seq: 610, unread: "02 09:12:22"})
	}
}
