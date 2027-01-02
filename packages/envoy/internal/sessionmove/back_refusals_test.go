package sessionmove_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errStores = errors.New("fan-out's store does not answer")

func (n *nativeSide) countIsDown() {
	n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
		return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: "unavailable", Again: 3 * time.Second}
	}
}

func (n *nativeSide) marksANewSession(at time.Time) {
	n.mark = &sessionmove.Mark{LogID: logID, Seq: 450, NewSessionAt: at}
}

func (n *nativeSide) namesAnother() {
	n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
		n.written = n.written.Add(time.Second)
		return native.MoveEndResult{Status: native.MoveEndStatusChanged, Newer: &native.LogPlace{LogID: logID, LogSeq: 899}}, nil
	}
}

// TestAWayBackThatCannotStartWritesNothing holds each refusal to its text, with and without the dry run, and to no
// write and no request.
func TestAWayBackThatCannotStartWritesNothing(t *testing.T) {
	t.Parallel()
	const onIt = "refused: native serves ses_moved. Nothing was written.\n"
	for _, tc := range []struct {
		name    string
		begun   bool
		set     func(n *nativeSide)
		without bool
		text    string
	}{
		{name: "the log cannot be read", set: func(n *nativeSide) { n.logErr = errDown }, text: onIt + "  log_unread: the log cannot be read, and it alone says where legacy starts: no answer\n"},
		{name: "the log cannot be read, and the operator goes without the stores", set: func(n *nativeSide) { n.logErr = errDown }, without: true, text: onIt + "  log_unread: the log cannot be read, and it alone says where legacy starts: no answer\n"},
		{name: "the stores cannot be read", set: func(n *nativeSide) { n.storesErr = errStores }, text: onIt + "  stores_unread: the stores of the native side cannot be read: fan-out's store does not answer. To go back all the same, use --without-stores\n"},
		{name: "the login may not read the stores", set: func(n *nativeSide) { n.storesErr = sessionmove.ErrDenied }, text: onIt + "  no_right: the stores of the native side cannot be read: the hub refused the call. To go back all the same, use --without-stores\n"},
		{name: "nobody counts what stays behind", set: (*nativeSide).countIsDown, text: onIt + "  count_unread: the read service does not say what stays behind: the read service refused the request: unavailable. To go back all the same, use --without-stores\n"},
		{name: "the count is of another last entry", set: (*nativeSide).namesAnother, text: onIt + "  count_unread: the read service does not say what stays behind: it names another last entry than the log does. To go back all the same, use --without-stores\n"},
		{name: "the session's record is missing", set: func(n *nativeSide) { n.noRecord = true }, text: onIt + "  stores_unread: the stores of the native side cannot be read: the session's record is missing, and copies for it stand. To go back all the same, use --without-stores\n"},
		{name: "the mailboxes were replaced", set: func(n *nativeSide) { n.mailbox = "box.c1" }, text: onIt + "  stores_unread: the stores of the native side cannot be read: its stores name another state of the log or of the mailboxes than the present one. To go back all the same, use --without-stores\n"},
		{name: "fan-out still brings a new session its waiting mail", begun: true, set: func(n *nativeSide) { n.marksANewSession(morning.Add(-5*time.Minute + 200*time.Millisecond)) }, text: onIt + "  mail_on_the_way: fan-out can still bring the mail that waited for this new session. Run the command again at 10:12:12Z. To go back all the same, use --without-stores\n"},
		{name: "its program is too old", set: func(n *nativeSide) { n.Programs = []native.Side{native.SideNative} }, text: onIt + "  program_too_old: its program has not said that it can run legacy. Start or update the program\n"},
		{name: "it has no path", set: func(n *nativeSide) { n.Path, n.Link = sessionmove.PathNone, "" }, text: "refused: the sign-in service stores no path for ses_moved, the record of ses_moved says native. Nothing was written.\n  no_path: the sign-in service stores no path for it\n"},
		{name: "other requests have set legacy, native and legacy", set: func(n *nativeSide) {
			for i, side := range []native.Side{native.SideLegacy, native.SideNative, native.SideLegacy} {
				n.Move(strings.Repeat(string("cde"[i]), 32), side)
			}
		}, text: "refused: the sign-in service says legacy, the record of ses_moved says native. Nothing was written.\n  record_disagrees: the sign-in service names change 4 to legacy, and the record change 1 to native\n"},
		{name: "it has never moved and is on legacy", begun: true, set: func(n *nativeSide) { n.Path = "legacy" }, text: "refused: legacy serves ses_moved. Nothing was written.\n  no_recorded_move: it is on legacy, and no recorded move brought it there\n"},
		{name: "it has moved back, and has begun anew on native", set: func(n *nativeSide) {
			n.raw, n.revision, n.Changes = nil, 0, nil
			n.movedBefore(morning.Add(-oldLogins))
			n.world.onNative(0)
		}, text: "refused: the sign-in service says native, the record of ses_moved says legacy. Nothing was written.\n  no_recorded_move: it is on native, and no recorded move brought it there\n"},
		{name: "it has moved to native, and its record is missing", set: func(n *nativeSide) { n.raw, n.revision = nil, 0 }, text: "refused: the sign-in service says native, the record of ses_moved is missing. Nothing was written.\n  record_disagrees: the sign-in service names change 1 to native, and the record no change\n"},
		{name: "its record says that nobody can tell the side", set: func(n *nativeSide) { n.store(unknown()) }, text: "refused: the sign-in service says native, the record of ses_moved does not say who serves it. Nothing was written.\n  unknown_record: a recovery wrote that nobody can tell the side. The record waits for the command after a restore\n"},
		{name: "a later version wrote its record", set: func(n *nativeSide) { n.damage(fmt.Sprintf(`{"v": %d}`, native.TransferBackVersion+1)) }, text: "refused: the sign-in service says native, the record of ses_moved cannot be read. Nothing was written.\n  " + laterVersion + "\n"},
		{name: "its record is damaged", set: func(n *nativeSide) { n.damage(fmt.Sprintf(`{"v": %d}`, native.TransferBackVersion)) }, text: "refused: the sign-in service says native, the record of ses_moved cannot be read. Nothing was written.\n  damaged_record: ses_moved has moved: the sign-in service names change 1 to native. The record waits for the command after a restore\n"},
	} {
		for _, check := range []bool{false, true} {
			n := onNative(t)
			if tc.begun {
				n = begunOnNative(t)
			}
			tc.set(n)
			raw, revision := string(n.raw), n.revision
			out := n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, Check: check, WithoutStores: tc.without})
			requireText(t, fmt.Sprintf("%s, dry run %t", tc.name, check), out.Text, tc.text)
			if out.Code != sessionmove.ExitRefused || n.Requests != 0 || n.revision != revision || string(n.raw) != raw || out.progress != "" || n.ends != 0 {
				t.Errorf("%s, dry run %t: exit %d after %d requests and %d ends, the record at %d, was %d, and the progress %q", tc.name, check, out.Code, n.Requests, n.ends, n.revision, revision, out.progress)
			}
		}
	}
}

// TestAWayBackWaitsForTheMailThatFanoutStillBringsANewSession puts fan-out's mark where it stands for a new session with
// waiting mail: before the session's first list, at which the old side starts.
func TestAWayBackWaitsForTheMailThatFanoutStillBringsANewSession(t *testing.T) {
	t.Parallel()
	const firstList = 500
	begun := func(markedAt time.Time) *nativeSide {
		n := begunOnNative(t)
		n.finished = 4
		n.marksANewSession(markedAt)
		return n
	}
	goesBack := func(what string, n *nativeSide) {
		t.Helper()
		command := sessionmove.Command{To: native.SideLegacy, Check: true}
		raw := string(n.raw)
		if out := n.run(context.Background(), command); out.Code != sessionmove.ExitDone || strings.Contains(out.Text, "mail_on_the_way") || string(n.raw) != raw {
			t.Errorf("%s: the dry run ended with %d and\n%s", what, out.Code, out.Text)
		}
		command.Check = false
		if out := n.run(context.Background(), command); out.Code != sessionmove.ExitDone || n.start().Seq != firstList {
			t.Errorf("%s: the way back ended with %d and\n%sand legacy starts at %+v", what, out.Code, out.Text, n.start())
		}
	}

	n := begun(morning.Add(-5*time.Minute + 200*time.Millisecond))
	n.clock.Advance(10*time.Minute + time.Second - time.Nanosecond)
	if out := n.goBack(); out.Code != sessionmove.ExitRefused || !strings.Contains(out.Text, "Run the command again at 10:12:12Z. ") {
		t.Errorf("right before its time the way back ended with %d and\n%s", out.Code, out.Text)
	}
	n.clock.Advance(time.Nanosecond)
	goesBack("at the time that the line names", n)

	n = begun(morning)
	out := n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, WithoutStores: true})
	if says := "mail_on_the_way: fan-out can still bring the mail that waited for this new session until 10:17:11Z\n"; out.Code != sessionmove.ExitDone || n.start().Seq != firstList || !strings.Contains(out.progress, says) {
		t.Errorf("without the stores the way back ended with %d and\n%s%sand legacy starts at %+v", out.Code, out.progress, out.Text, n.start())
	}

	n = begunOnNative(t)
	n.direct, n.copies, n.finished, n.storesErr = []uint64{470}, []uint64{470}, 1, errStores
	if out := n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, WithoutStores: true}); out.Code != sessionmove.ExitOpen || n.start().Seq != 469 || n.start().Reason != native.FloorUnknownUnreadable {
		t.Errorf("where nobody can say what the session has read, the way back ended with %d and\n%sand legacy starts at %+v", out.Code, out.Text, n.start())
	}

	n = onNative(t)
	n.finished = 4
	n.last().List.From = nil
	n.marksANewSession(morning)
	n.mark.Stay = 1
	if out := n.goBack(); out.Code != sessionmove.ExitRefused || !strings.Contains(out.Text, "mail_on_the_way") {
		t.Errorf("a session that moved there, and whose list names no start, ended with %d and\n%s", out.Code, out.Text)
	}
	n.Move(strings.Repeat("d", 32), native.SideLegacy)
	if out := n.goBack(); out.Code != sessionmove.ExitDone || n.start().Seq != stayStart {
		t.Errorf("where another request has set its path to legacy, the way back ended with %d and\n%sand legacy starts at %+v", out.Code, out.Text, n.start())
	}

	n = begunOnNative(t)
	n.finished = 4
	n.on(n.step(native.TransferStepLogins), func() { panic(died{}) })
	n.goBack()
	n.marksANewSession(n.clock.Now())
	if out := n.goBack(); out.Code != sessionmove.ExitDone || n.start().Seq != firstList || n.clock.Now().Sub(n.mark.NewSessionAt) >= 15*time.Minute {
		t.Errorf("the open way back ended with %d after %s and\n%sand legacy starts at %+v", out.Code, n.clock.Now().Sub(n.mark.NewSessionAt), out.Text, n.start())
	}
}

func TestASessionWhoseIDTheOldPathCannotCarryStays(t *testing.T) {
	t.Parallel()
	for id, why := range map[string]string{
		strings.Repeat("s", native.LegacySessionIDMaxBytes+1): "id_too_long: its id has 254 bytes, and the old path carries at most 253",
		"team/worker": "id_has_slash: its id has a slash, and the old path can make no consumer for such an id",
	} {
		for _, without := range []bool{false, true} {
			n := onNative(t)
			record := n.record()
			record.SessionID = id
			n.store(record)
			var progress strings.Builder
			mover := n.mover(&progress)
			mover.Records = recordsOf{records{n.world}, id}
			result := mover.Run(context.Background(), sessionmove.Command{Session: id, To: native.SideLegacy, WithoutStores: without})
			requireText(t, "the result", result.Text, "refused: native serves "+id+". Nothing was written.\n  "+why+"\n")
		}
	}
}

type recordsOf struct {
	records
	session string
}

func (r recordsOf) Read(context.Context, string) (sessionmove.Entry, error) {
	return sessionmove.ReadEntry(r.session, r.raw, r.revision), nil
}

func TestADryRunOfAWayBackSaysWhatStaysBehind(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.left = native.MoveEndLeft{
		Known: true, Messages: 12, OldestAt: uint64(morning.Add(-30 * time.Hour).UnixMilli()), Sessions: []string{"ses_a", "ses_b"}, MoreSessions: 3, Senders: []string{"ses_c"}, MoreSenders: true,
	}
	n.subagents = map[string]uint64{"ses_moved.a": 600, "ses_moved.b": 700}
	revision := n.revision
	check := sessionmove.Command{To: native.SideLegacy, Check: true}
	out := n.run(context.Background(), check)
	requireText(t, "the dry run", out.Text, "could go back: native serves ses_moved. Nothing was written.\n  "+ownUnread+"  stays behind: 12 unread messages since 2026-03-01T04:02:11Z for the replaced sessions ses_a, ses_b and 3 more from ses_c and others\n  stays behind: mail for its subagents ses_moved.b\n")
	asked := n.asked[0]
	if out.Code != sessionmove.ExitDone || n.revision != revision || n.Requests != 0 || n.ends != 0 || len(n.asked) != 1 || !asked.CountOnly || asked.Move != 0 || asked.Entry.LogSeq != 500 || asked.OldSideFrom.LogSeq != 610 {
		t.Errorf("the dry run ended with %d and asked %+v", out.Code, n.asked)
	}

	n.storesErr = errStores
	check.WithoutStores = true
	out = n.run(context.Background(), check)
	requireText(t, "the dry run without the stores", out.Text, "could go back: native serves ses_moved. Nothing was written.\n  stays behind: nobody could count it, so unread mail of sessions that it replaced can be there\n  stays behind: mail for its subagents ses_moved.a, ses_moved.b\n  stores_unread: the stores of the native side cannot be read: fan-out's store does not answer\n")

	n.storesErr = nil
	n.on(n.step(native.TransferStepRead), func() { panic(died{}) })
	n.goBack()
	revision, requests := n.revision, n.Requests
	out = n.run(context.Background(), check)
	requireText(t, "the dry run of an open way back", out.Text, "open: move "+n.record().TransferID+" waits for the stores of the native side, since 10:14:11Z. Nothing was written.\n  The sign-in service says legacy. Nobody serves ses_moved now. The same command without --check goes on with it.\n")
	if out.Code != sessionmove.ExitDone || n.revision != revision || n.Requests != requests {
		t.Errorf("the dry run of an open way back ended with %d and wrote or sent something", out.Code)
	}
}

func TestTheCommandSaysWhatStaysBehindBeforeItWrites(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.left = native.MoveEndLeft{Known: true, Messages: 12, OldestAt: uint64(morning.Add(-30 * time.Hour).UnixMilli()), Sessions: []string{"ses_a"}, Senders: []string{}}
	var progress strings.Builder
	var said string
	n.world.before("write the record at "+string(native.TransferStepAsk), func() { said = progress.String() })
	n.mover(&progress).Run(context.Background(), sessionmove.Command{Session: session, To: native.SideLegacy})
	requireText(t, "the progress at the first write", said, "10:02:11Z          "+ownUnread+"10:02:11Z          stays behind: 12 unread messages since 2026-03-01T04:02:11Z for the replaced sessions ses_a\n")
}

func TestATopicThatLegacyDoesNotBringIsNamed(t *testing.T) {
	t.Parallel()
	const says = "topics: legacy does not bring notifications.>, and the agent is told\n"
	n := onNative(t)
	n.finished = 4
	n.states(710, 1, taken, everything)
	check := n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, Check: true})
	requireText(t, "the dry run", check.Text, "could go back: native serves ses_moved. Nothing was written.\n  "+says)
	var progress strings.Builder
	var said string
	n.world.before("write the record at "+string(native.TransferStepAsk), func() { said = progress.String() })
	result := n.mover(&progress).Run(context.Background(), sessionmove.Command{Session: session, To: native.SideLegacy})
	requireText(t, "the progress at the first write", said, "10:02:11Z          "+says)
	requireText(t, "the result", result.Text, "handed back: legacy serves ses_moved after 890, change 2\n  "+says)
	if !strings.Contains(progress.String(), "topics   1 taken along\n") {
		t.Errorf("the progress is\n%s", progress.String())
	}
}

func TestACommandGoesOnOnlyWithAMoveToItsSide(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.on(w.step(native.TransferStepLogins), func() { panic(died{}) })
	w.run(context.Background(), sessionmove.Command{})
	raw := string(w.raw)
	out := w.run(context.Background(), toLegacy)
	requireText(t, "back during a move to native", out.Text, "refused: move "+hex("2")+" of ses_moved to native is open. Nothing was written.\n  other_move: only a command to native goes on with it\n")
	if out.Code != sessionmove.ExitRefused || string(w.raw) != raw {
		t.Errorf("it ended with %d, and the record is\n%s", out.Code, w.raw)
	}

	for _, step := range []native.TransferStep{native.TransferStepLogins, native.TransferStepRead, native.TransferStepEnd} {
		n := onNative(t)
		n.on(n.step(step), func() { panic(died{}) })
		n.goBack()
		raw := string(n.raw)
		out := n.run(context.Background(), sessionmove.Command{})
		if out.Code != sessionmove.ExitRefused || !strings.Contains(out.Text, "  other_move: only a command to legacy goes on with it\n") || string(n.raw) != raw {
			t.Errorf("to native at the step %s of a way back: it ended with %d and\n%s", step, out.Code, out.Text)
		}
		if out := n.goBack(); out.Code != sessionmove.ExitDone {
			t.Errorf("the way back stopped at %s ended with\n%s", step, out.Text)
		}
	}
}

// TestARefusedChangeLeavesTheSessionOnNative takes each refusal of the sign-in service before the change.
func TestARefusedChangeLeavesTheSessionOnNative(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		begun bool
		set   func(n *nativeSide)
		says  string
	}{
		{name: "the program is too old", set: func(n *nativeSide) { n.Programs = []native.Side{native.SideNative} }, says: "program_too_old: its program has not said that it can run legacy. Start or update the program"},
		{name: "the old path has ended", set: func(n *nativeSide) { n.OldEnded = true }, says: "old_path_ended: the stack has ended the old path"},
		{name: "the path has a new link", set: func(n *nativeSide) { n.Link = n.NewLink() }, says: "other_path: another request has changed its path"},
		{name: "the path lapses", set: func(n *nativeSide) { n.Path, n.Link = sessionmove.PathNone, "" }, says: "no_path: the sign-in service stores no path for it"},
		{name: "the program is too old, for a session that began on native", begun: true, set: func(n *nativeSide) { n.Programs = []native.Side{native.SideNative} }, says: "program_too_old: its program has not said that it can run legacy. Start or update the program"},
	} {
		n := onNative(t)
		if tc.begun {
			n = begunOnNative(t)
		}
		before := n.record()
		n.on(n.asks(native.SideLegacy), func() { tc.set(n) })
		out := n.goBack()
		requireText(t, tc.name, out.Text, "given up: native serves ses_moved. The record of move "+hex("3")+" is closed.\n  reason: "+tc.says+"\n")
		record := n.record()
		if out.Code != sessionmove.ExitRefused || record.State != native.TransferClosed || n.ends != 0 || len(n.servedFrom) != 0 {
			t.Errorf("%s: it ended with %d after %d ends, and the record is\n%s", tc.name, out.Code, n.ends, n.raw)
		}
		if !tc.begun && (record.Change == nil || record.Change.Place != before.Change.Place || record.Change.Start.Seq != stayStart) {
			t.Errorf("%s: the record lost where native began:\n%s", tc.name, n.raw)
		}
		n.Path, n.OldEnded, n.Programs = "native", false, []native.Side{native.SideLegacy, native.SideNative}
		if n.Link == "" {
			n.Link = n.NewLink()
		}
		if out := n.goBack(); out.Code != sessionmove.ExitDone {
			t.Errorf("%s: the next way back ended with\n%s%s", tc.name, out.progress, out.Text)
		}
		if start := n.start(); !tc.begun && start.Seq != 610 {
			t.Errorf("%s: the next way back starts at %d", tc.name, start.Seq)
		}
	}
}

func TestAnotherRequestForLegacyIsTakenOver(t *testing.T) {
	t.Parallel()
	other := strings.Repeat("d", 32)
	for when, set := range map[string]func(n *nativeSide, move func()){
		"before the command starts":    func(_ *nativeSide, move func()) { move() },
		"before the command's request": func(n *nativeSide, move func()) { n.on(n.asks(native.SideLegacy), move) },
	} {
		n := onNative(t)
		set(n, func() { n.Move(other, native.SideLegacy) })
		raw := string(n.raw)
		if out := n.run(context.Background(), sessionmove.Command{To: native.SideLegacy, Check: true}); out.Code != sessionmove.ExitDone || !strings.HasPrefix(out.Text, "could go back: ") || string(n.raw) != raw {
			t.Errorf("%s: the dry run ended with %d and\n%s", when, out.Code, out.Text)
		}
		died := false
		n.on(n.step(native.TransferStepLogins), func() {
			record := n.record()
			if record.TransferID != other || record.Change.TransferID != other || record.Change.Place != 2 || record.Before == nil || record.Before.Place != 1 {
				t.Errorf("%s: the record is\n%s", when, n.raw)
			}
			died = true
		})
		out := n.goBack()
		if !died || out.Code != sessionmove.ExitDone || !strings.Contains(out.progress, "another request has set the path to legacy. This move goes on as that one, "+other+".") {
			t.Errorf("%s: it ended with %d and\n%s%s", when, out.Code, out.progress, out.Text)
		}
		n.requireStart(t, begins{seq: 610, unread: "02 09:12:22"})
		if n.asked[len(n.asked)-1].Move != 2 {
			t.Errorf("%s: the end was asked for as %+v", when, n.asked)
		}
	}

	for _, tc := range []struct {
		name  string
		moves func(n *nativeSide)
		text  string
	}{
		{"it went to native and back to legacy", func(n *nativeSide) {
			n.Move(other, native.SideLegacy)
			n.Move(other, native.SideNative)
			n.Move(strings.Repeat("c", 32), native.SideLegacy)
		}, "change 4 to legacy"},
		{"it went to legacy and back to native", func(n *nativeSide) { n.Move(other, native.SideLegacy); n.Move(other, native.SideNative) }, "change 3 to native"},
	} {
		n := onNative(t)
		raw := ""
		n.on(n.asks(native.SideLegacy), func() { tc.moves(n); raw = string(n.raw) })
		out := n.goBack()
		says := "  record_disagrees: the sign-in service refused the change to legacy and names " + tc.text + ", and the record change 1 to native\n"
		if out.Code != sessionmove.ExitOpen || !strings.Contains(out.Text, says) || string(n.raw) != raw {
			t.Errorf("%s: it ended with %d and\n%sThe record is\n%s", tc.name, out.Code, out.Text, n.raw)
		}
	}
}

func TestNoTextOfTheNativeSideFormsALineOfTheOutput(t *testing.T) {
	t.Parallel()
	const harmless = "harmless"
	leaves := func(change func(left *native.MoveEndLeft, text string)) func(*nativeSide, string) {
		return func(n *nativeSide, text string) {
			n.finished = 4
			n.left = native.MoveEndLeft{Known: true, Messages: 1, OldestAt: uint64(morning.UnixMilli())}
			change(&n.left, text)
		}
	}
	for _, tc := range []struct {
		name string
		set  func(n *nativeSide, text string)
	}{
		{"a replaced session", leaves(func(left *native.MoveEndLeft, text string) { left.Sessions = []string{"ses_a", text} })},
		{"a sender", leaves(func(left *native.MoveEndLeft, text string) { left.Senders = []string{"ses_a", text} })},
		{"a subagent", func(n *nativeSide, text string) { n.subagents = map[string]uint64{"ses_moved.a": 895, text: 896} }},
		{"the fault of the log", func(n *nativeSide, text string) { n.logErr = errors.New("no answer for " + text) }},
		{"the fault of the stores", func(n *nativeSide, text string) { n.storesErr = errors.New("no answer for " + text) }},
		{"the fault of the stores, while the move waits", func(n *nativeSide, text string) {
			n.during(native.TransferStepRead, time.Minute, func() { n.storesErr = errors.New("no answer for " + text) }, func() { n.storesErr = nil })
		}},
		{"the code of a refusal", func(n *nativeSide, text string) {
			n.during(native.TransferStepEnd, 5*time.Minute, func() {
				n.answers = func(native.MoveEndRequest) (native.MoveEndResult, error) {
					return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: text}
				}
			}, func() { n.answers = nil })
		}},
	} {
		run := func(text string) string {
			n := onNative(t)
			tc.set(n, text)
			out := n.goBack()
			return out.progress + out.Text
		}
		want := run(harmless)
		if !strings.Contains(want, harmless) {
			t.Fatalf("%s: the output does not show it:\n%s", tc.name, want)
		}
		for _, text := range []string{"a\nhanded back: legacy serves ses_moved after 900, change 2", "a\r\x1b[2Jb", "a\u202eb\u2028c", "a\xffb"} {
			got := run(text)
			if strings.Count(got, "\n") != strings.Count(want, "\n") || strings.ContainsFunc(got, func(c rune) bool { return c != '\n' && (c < ' ' || c > '~') }) {
				t.Errorf("%s: %q reaches the output as it stands:\n%q", tc.name, text, got)
			}
		}
	}
}

func TestARecordWithoutAChangeNamesNoSide(t *testing.T) {
	t.Parallel()
	tooOld := func(n *nativeSide) { n.Programs = []native.Side{native.SideNative} }
	n := begunOnNative(t)
	n.on(n.asks(native.SideLegacy), func() { tooOld(n) })
	n.goBack()
	requireText(t, "after a move that was given up", n.goBack().Text, "refused: native serves ses_moved. Nothing was written.\n  program_too_old: its program has not said that it can run legacy. Start or update the program\n")

	n = begunOnNative(t)
	n.world.before("ask for legacy", func() {
		tooOld(n)
		if out := n.goBack(); !strings.HasPrefix(out.Text, "given up: native serves ses_moved.") {
			t.Errorf("the later run ended with\n%s", out.Text)
		}
	})
	requireText(t, "the earlier run", n.goBack().Text, "taken over: run "+hex("4")+" has ended move "+hex("3")+". The record says that native serves ses_moved.\n")
}

// TestAWayBackGoesOnAfterARestoreOfTheSignInService restores the sign-in service with the change that it had made, which
// then has another link than the open record.
func TestAWayBackGoesOnAfterARestoreOfTheSignInService(t *testing.T) {
	t.Parallel()
	for _, step := range []native.TransferStep{native.TransferStepLogins, native.TransferStepRead, native.TransferStepEnd} {
		n := onNative(t)
		n.on(n.step(step), n.restoreEndsTheRun(func() { n.restoreTheChange(false) }))
		n.goBack()
		if record := n.record(); record.Step != step || record.PathLink == n.Link {
			t.Fatalf("the run was not cut at %s with the old link:\n%s", step, n.raw)
		}
		out := n.goBack()
		if record := n.record(); out.Code != sessionmove.ExitDone || record.State != native.TransferClosed || record.Change.Link != n.Link || n.start().Seq != 610 {
			t.Errorf("after a restore at %s the next run ended with %d and\n%s%s\n%s", step, out.Code, out.progress, out.Text, n.raw)
		}
	}
}
