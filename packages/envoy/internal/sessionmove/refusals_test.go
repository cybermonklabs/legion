package sessionmove_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const ciOfAll = "notifications.github.example.app.ci.>"

func (w *world) damage(text string) {
	w.raw, w.damaged = []byte(text), true
	w.revision++
}

func (w *world) saysNative() {
	w.movedBefore(morning.Add(-oldLogins))
	record := w.record()
	record.Kept = false
	record.Change.Side, record.Change.Start = native.SideNative, &native.TransferStart{Seq: 4, Source: native.StartSourceServer, Log: w.log}
	w.store(record)
}

func (w *world) noRight() {
	w.Answers = func(*sessionmove.Request) error { return &sessionmove.Refused{Code: "not_operator"} }
}

func (w *world) onNative(at uint64) {
	w.Path, w.Link = "native", w.NewLink()
	if at > 0 {
		w.Move(otherMove, native.SideNative)
	}
}

func roles(t testing.TB, text string) sessionmove.Roles {
	t.Helper()
	served, err := sessionmove.ReadRoles(text)
	if err != nil {
		t.Fatal(err)
	}
	return served
}

// TestARefusalWritesNothing holds each refusal to its text, with and without the dry run, and to no
// write and no request.
func TestARefusalWritesNothing(t *testing.T) {
	t.Parallel()
	const legacy = "refused: legacy serves ses_moved. Nothing was written.\n"
	unread := func(reason string) string {
		return "refused: the sign-in service says legacy, the record of ses_moved cannot be read. Nothing was written.\n  " + reason + "\n"
	}
	const (
		tooOld     = "  sign_in_too_old: the sign-in service does not name the link of its path. Update the service first\n"
		noRight    = "  not_operator: the login of this command may not move a session. Give it the right\n"
		ended      = "refused: the sign-in service says that ses_moved has ended. Nothing was written.\n  session_ended: its old path has ended, by a person's decision or while it was long away. "
		backIsOpen = "refused: move eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee of ses_moved to legacy is open. Nothing was written.\n  other_move: only a command to legacy goes on with it\n"
		forged     = "a\nhanded over: native serves ses_moved after 900, change 1"
		noSide     = "damaged_record: the record's state is neither open nor closed, so nobody can tell the side. The record waits for the command after a restore"
		noName     = ": a role's name has small letters, digits, _ and -, and the word all stands for every role. Let the session stop following such a topic\n"
	)
	rewrite := sessionmove.Command{Rewrite: true}
	bare := func(w *world) { w.Offered = false }
	for _, tc := range []struct {
		name    string
		set     func(w *world)
		command sessionmove.Command
		text    string
	}{
		{"it is not offered", bare, sessionmove.Command{}, legacy + "  not_offered: the stack does not offer native to it\n"},
		{"its program is too old", func(w *world) { w.Programs = nil }, sessionmove.Command{}, legacy + "  program_too_old: its program has not said that it can run native. Start or update the program\n"},
		{"it has no path", func(w *world) { w.Path, w.Link = sessionmove.PathNone, "" }, sessionmove.Command{}, "refused: the sign-in service stores no path for ses_moved. Nothing was written.\n  no_path: the sign-in service stores no path for it\n"},
		{"it has ended", func(w *world) { w.Path = sessionmove.PathEnded }, sessionmove.Command{}, ended + "At its next connection it gets native where its program can run it and new sessions get native\n"},
		{"it has ended, and the command goes the other way", func(w *world) { w.Path = sessionmove.PathEnded }, sessionmove.Command{To: native.SideLegacy}, ended + "At its next connection it gets native where its program can run it and new sessions get native\n"},
		{"it has moved back and ended", func(w *world) { w.movedBefore(morning.Add(-oldLogins)); w.Path = sessionmove.PathEnded }, sessionmove.Command{}, ended + "It had gone back to the old path, so it gets no new one. Start a new session in its place\n"},
		{"the sign-in is too old", func(w *world) { w.Link = "" }, sessionmove.Command{}, legacy + tooOld},
		{"the sign-in is too old, and the record is damaged", func(w *world) { w.Link = ""; w.damage("{") }, sessionmove.Command{}, "refused: the sign-in service says legacy, the record of ses_moved cannot be read. Nothing was written.\n" + tooOld},
		{"the sign-in is too old, and the record is unknown", func(w *world) { w.Link = ""; w.store(unknown()) }, sessionmove.Command{}, "refused: the sign-in service says legacy, the record of ses_moved does not say who serves it. Nothing was written.\n" + tooOld},
		{"the sign-in is too old, and the record says native", func(w *world) { w.saysNative(); w.Link = "" }, sessionmove.Command{}, "refused: the sign-in service says legacy, the record of ses_moved says native. Nothing was written.\n" + tooOld},
		{"the sign-in is too old, and it has moved", func(w *world) { w.movedBefore(morning.Add(-oldLogins)); w.Link = "" }, sessionmove.Command{}, legacy + tooOld},
		{"the login has no right at the sign-in", (*world).noRight, sessionmove.Command{}, "refused: the sign-in service has not named a side of ses_moved. Nothing was written.\n" + noRight},
		{"the login has no right at the sign-in, and the record is damaged", func(w *world) { w.noRight(); w.damage("{") }, sessionmove.Command{}, "refused: the sign-in service has not named a side of ses_moved, the record of ses_moved cannot be read. Nothing was written.\n" + noRight},
		{"the login has no right at the sign-in, and the record is unknown", func(w *world) { w.noRight(); w.store(unknown()) }, sessionmove.Command{}, "refused: the sign-in service has not named a side of ses_moved, the record of ses_moved does not say who serves it. Nothing was written.\n" + noRight},
		{"the login has no right at the sign-in, and the record says native", func(w *world) { w.saysNative(); w.noRight() }, sessionmove.Command{}, "refused: the sign-in service has not named a side of ses_moved, the record of ses_moved says native. Nothing was written.\n" + noRight},
		{"the login has no right to the records", func(w *world) { w.unreadable = sessionmove.ErrDenied }, sessionmove.Command{}, unread("no_right: the hub refused the call")},
		{"the hub has no records", func(w *world) { w.unreadable = sessionmove.ErrNoRecords }, sessionmove.Command{}, unread("no_records: the hub has no bucket envoy_transfers")},
		{"the record is not returned", func(w *world) { w.unreadable = sessionmove.ErrNotReturned }, sessionmove.Command{}, unread("record_not_returned: the store lists the record and does not return it. That is damage in the store: recover the store first")},
		{"the record is not returned, to be written anew", func(w *world) { bare(w); w.unreadable = sessionmove.ErrNotReturned }, rewrite, unread("record_not_returned: the store lists the record and does not return it. That is damage in the store: recover the store first")},
		{"it is on native and has no record", func(w *world) { w.onNative(0) }, sessionmove.Command{}, "refused: native serves ses_moved. Nothing was written.\n  no_recorded_move: it is on native, and no recorded move brought it there\n"},
		{"it has moved to native, and the record is missing", func(w *world) { w.onNative(1) }, sessionmove.Command{}, "refused: the sign-in service says native, the record of ses_moved is missing. Nothing was written.\n  record_disagrees: the sign-in service names change 1 to native, and the record no change\n"},
		{"it has moved back, and has begun anew on native", func(w *world) {
			w.movedBefore(morning.Add(-oldLogins))
			w.onNative(0)
		}, sessionmove.Command{}, "refused: the sign-in service says native, the record of ses_moved says legacy. Nothing was written.\n  no_recorded_move: it is on native, and no recorded move brought it there\n"},
		{"it has moved back, and the record is missing", func(w *world) { w.movedBefore(morning.Add(-oldLogins)); w.raw, w.revision = nil, 0 }, sessionmove.Command{}, "refused: the sign-in service says legacy, the record of ses_moved is missing. Nothing was written.\n  record_disagrees: the sign-in service names change 1 to legacy, and the record no change\n"},
		{"the record says native, and the sign-in legacy", (*world).saysNative, sessionmove.Command{}, "refused: the sign-in service says legacy, the record of ses_moved says native. Nothing was written.\n  record_disagrees: the sign-in service names change 1 to legacy, and the record change 1 to native\n"},
		{"the record is unknown", func(w *world) { w.store(unknown()) }, sessionmove.Command{}, "refused: the sign-in service says legacy, the record of ses_moved does not say who serves it. Nothing was written.\n  unknown_record: a recovery wrote that nobody can tell the side. The record waits for the command after a restore\n"},
		{"the record is unknown, to be written anew", func(w *world) { bare(w); w.store(unknown()) }, rewrite, "refused: the sign-in service says legacy, the record of ses_moved does not say who serves it. Nothing was written.\n  unknown_record: a recovery wrote that nobody can tell the side. The record waits for the command after a restore\n"},
		{"the record is damaged", func(w *world) { bare(w); w.damage("{") }, sessionmove.Command{}, unread("damaged_record: ses_moved has never moved. End each run for it, then use --rewrite-record")},
		{"the record is damaged, and it is offered", func(w *world) { w.damage("{") }, sessionmove.Command{}, unread("damaged_record: ses_moved has never moved. End each run for it, take it out of the offer, wait until no sign-in pod has the old offer, then use --rewrite-record")},
		{"the record is damaged, and it is offered, to be written anew", func(w *world) { w.damage("{") }, rewrite, unread("damaged_record: ses_moved has never moved. End each run for it, take it out of the offer, wait until no sign-in pod has the old offer, then use --rewrite-record")},
		{"the record of one that has moved is damaged, to be written anew", func(w *world) { bare(w); w.movedBefore(morning.Add(-oldLogins)); w.damage("{") }, rewrite, unread("damaged_record: ses_moved has moved: the sign-in service names change 1 to legacy. The record waits for the command after a restore")},
		{"the record of one that began on native is damaged, to be written anew", func(w *world) { bare(w); w.onNative(0); w.damage("{") }, rewrite, "refused: the sign-in service says native, the record of ses_moved cannot be read. Nothing was written.\n  damaged_record: ses_moved began on native. The record waits for the command after a restore\n"},
		{"the damaged record names a change, to be written anew", func(w *world) { bare(w); w.damage(`{"v": 1, "change": {"place": 4}}`) }, rewrite, unread("damaged_record: the record names a change that the sign-in service does not know. The record waits for the command after a restore")},
		{"the damaged record names a change beside a version that is no number, to be written anew", func(w *world) {
			bare(w)
			w.damage(`{"v": false, "state": "closed", "session": "ses_moved", "change": {"place": 4, "side": "native"}}`)
		}, rewrite, unread("damaged_record: the record names a change that the sign-in service does not know. The record waits for the command after a restore")},
		{"the damaged record is cut after it names a change, to be written anew", func(w *world) { bare(w); w.damage(`{"v": 1, "state": "closed", "change": {"pla`) }, rewrite, unread("damaged_record: the record names a change that the sign-in service does not know. The record waits for the command after a restore")},
		{"the damaged record says unknown, to be written anew", func(w *world) {
			bare(w)
			w.damage(`{"v": 1, "state": "unknown", "session": "ses_moved", "since": "2026-03-02T10:02:11Z"}`)
		}, rewrite, unread(noSide)},
		{"the damaged record holds a state that this command does not know, to be written anew", func(w *world) {
			bare(w)
			w.damage(`{"v": 1, "State" : "paused", "session": "ses_moved"}`)
		}, rewrite, unread(noSide)},
		{"the damaged record is cut inside its state, to be written anew", func(w *world) { bare(w); w.damage(`{"v": 1, "state":"unkno`) }, rewrite, unread(noSide)},
		{"the damaged record's state is no text, to be written anew", func(w *world) {
			bare(w)
			w.damage(`{"v": 1, "state": 7, "session": "ses_moved"}`)
		}, rewrite, unread(noSide)},
		{"a later version wrote a change of another form, to be written anew", func(w *world) {
			bare(w)
			w.damage(fmt.Sprintf(`{"v": %d, "change": [4], "state": 7}`, native.TransferBackVersion+1))
		}, rewrite, unread(laterVersion)},
		{"a later version wrote the record, to be written anew", func(w *world) { bare(w); w.damage(fmt.Sprintf(`{"v": %d}`, native.TransferBackVersion+1)) }, rewrite, unread(laterVersion)},
		{"its way back is open", goingBack, sessionmove.Command{}, backIsOpen},
		{"its way back is open, to be written anew", goingBack, rewrite, backIsOpen},
		{"its way back is open under an escaped name of the version, to be written anew", func(w *world) {
			bare(w)
			goingBack(w)
			w.damage(strings.Replace(string(w.raw), `"v"`, `"\u0076"`, 1))
		}, rewrite, backIsOpen},
		{"it has gone back from native, to be written anew", (*world).returned, rewrite, legacy + "  record_readable: the record is not damaged\n"},
		{"the record of a change that the sign-in does not know, to be written anew", func(w *world) {
			bare(w)
			w.movedBefore(morning.Add(-oldLogins))
			w.Changes = nil
		}, rewrite, legacy + "  record_readable: the record is not damaged\n"},
		{"there is no record to write anew", bare, rewrite, legacy + "  no_record: it has no record, so none is damaged\n"},
		{"its consumer is being changed", func(w *world) { w.changing = true }, sessionmove.Command{}, legacy + "  consumer_changes: the listener is changing its consumer at this moment. Run the command again\n"},
		{"its topics cannot be read", func(w *world) { w.listErr = errors.New("a piece is missing") }, sessionmove.Command{}, legacy + "  old_side_unread: a piece is missing\n"},
		{"its place may not be read", func(w *world) { w.placeErr = sessionmove.ErrDenied }, sessionmove.Command{}, legacy + "  no_right: the hub refused the call\n"},
		{"only the old path serves a topic", func(w *world) { w.topics = append(w.topics, ciOfAll) }, sessionmove.Command{}, legacy + "  only_old_path: the new path does not bring " + ciOfAll + " yet\n"},
		{"it holds a role", func(w *world) { w.topics = append(w.topics, "notifications.role.example-reviewer") }, sessionmove.Command{}, legacy + "  holds_role: example-reviewer. If the role service serves it, name it with --served-roles example-reviewer\n"},
		{"it holds a role of a project", func(w *world) { w.topics = append(w.topics, "notifications.role.DEMO.reviewer") }, sessionmove.Command{}, legacy + "  holds_role: DEMO.reviewer. If the role service serves it, name it with --served-roles DEMO.reviewer\n"},
		{"it holds a role that a shell would run", func(w *world) {
			w.topics = append(w.topics, "notifications.role.a", "notifications.role.$(id>&2)", "notifications.role.;reboot")
		}, sessionmove.Command{}, legacy + `  holds_role: a, "$(id>&2)", ";reboot". --served-roles cannot name "$(id>&2)", ";reboot"` + noName},
		{"it holds a role that is called all", func(w *world) { w.topics = append(w.topics, "notifications.role.all") }, sessionmove.Command{}, legacy + `  holds_role: all. --served-roles cannot name "all"` + noName},
		{"it holds a role that looks like a result", func(w *world) { w.topics = append(w.topics, "notifications.role."+forged) }, sessionmove.Command{}, legacy + `  holds_role: "a\nhanded over: native serves ses_moved after 900, change 1". --served-roles cannot name "a\nhanded over: native serves ses_moved after 900, change 1"` + noName},
		{"it holds two roles more than are named", func(w *world) {
			w.topics = []string{"notifications.role.a", "notifications.role.b", "notifications.role.c"}
		}, sessionmove.Command{Served: roles(t, "b")}, legacy + "  holds_role: a, c. If the role service serves them, name them with --served-roles b,a,c\n"},
		{"a notice lane holds mail, and one cannot be counted", func(w *world) {
			w.topics = []string{"lane.a", "lane.b", "lane.c"}
			w.lanes = map[string]sessionmove.Lane{"lane.a": {}, "lane.b": {Held: 3}, "lane.c": {Err: errDown}}
		}, sessionmove.Command{}, legacy + "  controller_lane: the log holds 3 messages on lane.b. Upgrade the daemon that writes them, and wait until they have expired\n  controller_lane: nobody can tell how many messages the log holds on lane.c: no answer\n"},
		{"its topics are too large", func(w *world) { w.topics = topicsOf(native.ListedTopicsMaxBytes + 1) }, sessionmove.Command{}, legacy + "  list_too_large: its topics take 64001 bytes, the limit is 64000\n"},
		{"everything stands against it", func(w *world) {
			w.Offered, w.Programs, w.topics = false, nil, []string{ciOfAll}
		}, sessionmove.Command{}, legacy + "  not_offered: the stack does not offer native to it\n  program_too_old: its program has not said that it can run native. Start or update the program\n  only_old_path: the new path does not bring " + ciOfAll + " yet\n"},
	} {
		for _, check := range []bool{false, true} {
			w := newWorld(t)
			tc.set(w)
			raw, revision := string(w.raw), w.revision
			tc.command.Check = check
			out := w.run(context.Background(), tc.command)
			requireText(t, fmt.Sprintf("%s, dry run %t", tc.name, check), out.Text, tc.text)
			if out.Code != sessionmove.ExitRefused || w.Requests != 0 || w.revision != revision || string(w.raw) != raw || out.progress != "" {
				t.Errorf("%s, dry run %t: exit %d after %d requests, the record at %d, was %d, and the progress %q", tc.name, check, out.Code, w.Requests, w.revision, revision, out.progress)
			}
		}
	}
}

const laterVersion = "later_version: a later version of this command wrote the record. Use that version"

func goingBack(w *world) {
	w.store(native.Transfer{
		State: native.TransferOpen, SessionID: session, TransferID: otherMove, To: native.SideLegacy, OpenedAt: morning,
		Run: otherMove, Log: w.log, Step: native.TransferStepAsk, StepSince: morning, PathLink: w.Link,
		Request: &native.TransferRequest{To: native.SideLegacy, After: w.Link},
	})
}

func unknown() native.Transfer {
	return native.Transfer{State: native.TransferUnknown, SessionID: session}
}

func topicsOf(size int) []string {
	const start = "notifications.example."
	var topics []string
	size -= len("[")
	for size > 0 {
		length := min(size, 400)
		if left := size - length; left > 0 && left < 100 {
			length -= 100
		}
		size -= length
		number := fmt.Sprintf("%d.", len(topics))
		topics = append(topics, start+number+strings.Repeat("x", length-len(start)-len(number)-3))
	}
	return topics
}

func TestADryRunOfAMoveThatCouldStart(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	out := w.run(context.Background(), sessionmove.Command{Check: true})
	requireText(t, "the dry run", out.Text, "could start: legacy serves ses_moved. Nothing was written.\n  topics: 1 taken along, 1 refused: "+malformed+"\n")
	if out.Code != sessionmove.ExitDone || w.revision != 0 || w.Requests != 0 {
		t.Errorf("the dry run ended with %d, at revision %d after %d requests", out.Code, w.revision, w.Requests)
	}

	w.on(w.step(native.TransferStepRead), func() { panic(died{}) })
	w.run(context.Background(), sessionmove.Command{})
	revision, requests := w.revision, w.Requests
	out = w.run(context.Background(), sessionmove.Command{Check: true})
	requireText(t, "the dry run of an open move", out.Text, "open: move "+w.record().TransferID+" waits for the old side's place and topics, since 10:14:11Z. Nothing was written.\n  The sign-in service says native. Nobody serves ses_moved now. The same command without --check goes on with it.\n")
	if out.Code != sessionmove.ExitDone || w.revision != revision || w.Requests != requests {
		t.Errorf("the dry run of an open move ended with %d and wrote or sent something", out.Code)
	}

	out = w.run(context.Background(), sessionmove.Command{Rewrite: true})
	requireText(t, "the rewrite of an open move", out.Text, "still open: move "+w.record().TransferID+" waits for a person, since 10:14:11Z.\n  record_readable: the record is not damaged. The same command without --rewrite-record goes on with the move\n  The sign-in service says native. Nobody serves ses_moved now. Run the same command again.\n")
	if out.Code != sessionmove.ExitOpen || w.revision != revision {
		t.Errorf("the rewrite of an open move ended with %d at revision %d", out.Code, w.revision)
	}
	if out = w.run(context.Background(), sessionmove.Command{}); out.Code != sessionmove.ExitDone {
		t.Errorf("the open move ended with\n%s", out.Text)
	}
}

func TestADamagedRecordIsWrittenAnew(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		record                   string
		consumer, changing, kept bool
		place                    error
	}{
		{record: "{", consumer: true, kept: true},
		{record: "{", changing: true, kept: true},
		{record: "{", place: sessionmove.ErrOldEnd, kept: true},
		{record: `{"v": 1, "state": "closed"}`},
	} {
		w := newWorld(t)
		w.Offered, w.consumer, w.changing, w.placeErr = false, tc.consumer, tc.changing, tc.place
		w.damage(tc.record)
		out := w.run(context.Background(), sessionmove.Command{Rewrite: true, Check: true})
		requireText(t, "the dry run", out.Text, "could write the record of ses_moved anew: legacy serves it. Nothing was written.\n")
		if out.Code != sessionmove.ExitDone || string(w.raw) != tc.record {
			t.Errorf("the dry run ended with %d and the record %s", out.Code, w.raw)
		}
		out = w.run(context.Background(), sessionmove.Command{Rewrite: true})
		requireText(t, "the rewrite", out.Text, "written anew: legacy serves ses_moved, and its record says so and names no change.\n")
		if record := w.record(); out.Code != sessionmove.ExitDone || record.State != native.TransferClosed || record.To != native.SideLegacy || record.Change != nil || record.Kept != tc.kept || w.Requests != 0 {
			t.Errorf("%+v: the rewrite ended with %d after %d requests and the record %s", tc, out.Code, w.Requests, w.raw)
		}
		w.Offered, w.changing, w.placeErr = true, false, nil
		if out = w.run(context.Background(), sessionmove.Command{}); out.Code != sessionmove.ExitDone {
			t.Errorf("the move after it ended with\n%s", out.Text)
		}
	}
}

func TestAFirstWriteThatIsRefusedSaysWhatTheRecordSaid(t *testing.T) {
	t.Parallel()
	const legacy = "refused: legacy serves ses_moved. Nothing was written.\n  no_right: the hub refused the call\n"
	moved := func(w *world) { w.movedBefore(morning.Add(-oldLogins)) }
	for _, tc := range []struct {
		name   string
		set    func(w *world)
		answer error
		want   string
	}{
		{"denied, with no record", func(*world) {}, sessionmove.ErrDenied, legacy},
		{"denied, with the record of a move that ended", moved, sessionmove.ErrDenied, legacy},
		{"a record that has come since is not returned", func(*world) {}, sessionmove.ErrNotReturned, "refused: the sign-in service says legacy, the record of ses_moved cannot be read. Nothing was written.\n  record_not_returned: the store lists the record and does not return it. That is damage in the store: recover the store first\n"},
	} {
		for _, command := range []sessionmove.Command{{}, {Check: true}} {
			if command.Check && !errors.Is(tc.answer, sessionmove.ErrDenied) {
				continue
			}
			w := newWorld(t)
			tc.set(w)
			w.unwritten = tc.answer
			out := w.run(context.Background(), command)
			requireText(t, tc.name, out.Text, tc.want)
			if out.Code != sessionmove.ExitRefused || w.Requests != 0 {
				t.Errorf("%s: the run ended with %d after %d requests", tc.name, out.Code, w.Requests)
			}
		}
	}
}

func TestADryRunNamesTheMissingRightToWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		set     func(w *world)
		command sessionmove.Command
	}{
		{"of an open move", func(w *world) {
			w.on(w.step(native.TransferStepRead), func() { panic(died{}) })
			w.run(context.Background(), sessionmove.Command{})
		}, sessionmove.Command{}},
		{"of a damaged record", func(w *world) { w.Offered = false; w.damage("{") }, sessionmove.Command{Rewrite: true}},
		{"of a way back", func(*world) {}, toLegacy},
		{"of an open way back", func(w *world) {
			w.on(w.step(native.TransferStepRead), func() { panic(died{}) })
			w.run(context.Background(), toLegacy)
		}, toLegacy},
	} {
		var outputs []string
		for _, check := range []bool{false, true} {
			w := newWorld(t)
			if tc.command.To == native.SideLegacy {
				w = onNative(t).world
			}
			tc.set(w)
			w.unwritten = sessionmove.ErrDenied
			tc.command.Check = check
			out := w.run(context.Background(), tc.command)
			if !strings.Contains(out.Text, "  no_right: ") {
				t.Errorf("with --check %t, the run %s ended with\n%s", check, tc.name, out.Text)
			}
			outputs = append(outputs, out.Text)
		}
		requireText(t, "the dry run "+tc.name, outputs[1], outputs[0])
	}
}

func TestAWholeMoveBetweenTheTwoFirstReadsIsNoDisagreement(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.before("read the record", func() { w.run(context.Background(), sessionmove.Command{}) })
	out := w.run(context.Background(), sessionmove.Command{})
	requireText(t, "the run beside it", out.Text, "handed over: native serves ses_moved after 480, change 1\n")
	if out.Code != sessionmove.ExitDone || len(w.Changes) != 1 {
		t.Errorf("the run beside it ended with %d after %d changes", out.Code, len(w.Changes))
	}

	n := onNative(t)
	n.world.before("read the record", func() { n.goBack() })
	if out := n.goBack(); out.Code != sessionmove.ExitDone || len(n.Changes) != 2 {
		t.Errorf("the way back beside another ended with %d after %d changes:\n%s", out.Code, len(n.Changes), out.Text)
	}
}

func TestTheServedRolesGoWithTheirSession(t *testing.T) {
	t.Parallel()
	const a, b = "notifications.role.a", "notifications.role.b"
	for _, tc := range []struct {
		served, comes, text string
	}{
		{"b,a", "", "handed over: native serves ses_moved after 480, change 1\n"},
		{"all", "", "handed over: native serves ses_moved after 480, change 1\n"},
		{"all", b, "handed over: native serves ses_moved after 480, change 1\n"},
		{"a", b, "went back: legacy serves ses_moved, change 2\n  reason: holds_role: b. If the role service serves it, name it with --served-roles a,b\n"},
	} {
		w := newWorld(t)
		w.topics = []string{a, taken}
		w.on(w.step(native.TransferStepLogins), func() {
			if tc.comes != "" {
				w.topics = append(w.topics, tc.comes)
			}
		})
		requireText(t, "with --served-roles "+tc.served, w.run(context.Background(), sessionmove.Command{Served: roles(t, tc.served)}).Text, tc.text)
	}
	for _, text := range []string{"", "a,", "a,all", "a,$(id)", "a b", "Reviewer"} {
		if _, err := sessionmove.ReadRoles(text); err == nil {
			t.Errorf("%q was read as roles", text)
		}
	}
}

// TestNoStoredTextFormsALineOfTheOutput gives the session names that end a line, move the cursor and
// turn the direction of the text, and compares with the same output for a harmless name.
func TestNoStoredTextFormsALineOfTheOutput(t *testing.T) {
	t.Parallel()
	const harmless = "harmless"
	for _, tc := range []struct {
		name string
		set  func(w *world, text string)
		says string
	}{
		{"a malformed topic", func(w *world, text string) { w.topics = append(w.topics, "notifications.."+text) }, "topics"},
		{"a role", func(w *world, text string) { w.topics = append(w.topics, "notifications.role."+text) }, "holds_role"},
		{"a notice lane", func(w *world, text string) {
			w.topics = append(w.topics, "lane."+text)
			w.lanes = map[string]sessionmove.Lane{"lane." + text: {Held: 3}}
		}, "controller_lane"},
		{"a notice lane that cannot be counted", func(w *world, text string) {
			w.topics = append(w.topics, "lane.a")
			w.lanes = map[string]sessionmove.Lane{"lane.a": {Err: errors.New("no answer for " + text)}}
		}, "no answer for "},
		{"the fault of the topics", func(w *world, text string) { w.listErr = errors.New("no answer for " + text) }, "no answer for "},
		{"the fault of the place, while the move waits", func(w *world, text string) {
			w.on(w.step(native.TransferStepLogins), func() { w.placeErr = errors.New("no answer for " + text) })
			w.on(w.asks(native.SideLegacy), func() { w.placeErr = nil })
		}, "no answer for "},
		{"what stays behind", func(w *world, text string) {
			w.OldEnded = true
			w.on(w.step(native.TransferStepLogins), func() { w.topics = append(w.topics, "notifications.role."+text) })
		}, "left behind"},
	} {
		run := func(text string) string {
			w := newWorld(t)
			tc.set(w, text)
			out := w.run(context.Background(), sessionmove.Command{})
			return out.progress + out.Text
		}
		want := run(harmless)
		if !strings.Contains(want, tc.says) || !strings.Contains(want, harmless) {
			t.Fatalf("%s: the output does not show it:\n%s", tc.name, want)
		}
		for _, text := range []string{"a\nhanded over: native serves ses_moved after 900, change 1", "a\r\x1b[2Jb", "a\u202eb\u2028c", "a\xffb"} {
			got := run(text)
			if strings.Count(got, "\n") != strings.Count(want, "\n") || strings.ContainsFunc(got, func(c rune) bool { return c != '\n' && (c < ' ' || c > '~') }) {
				t.Errorf("%s: %q reaches the output as it stands:\n%q", tc.name, text, got)
			}
		}
	}
}

func TestTheResultNamesWhatStaysBehind(t *testing.T) {
	t.Parallel()
	const role, full, empty = "notifications.role.reviewer", "lane.full", "lane.empty"
	w := newWorld(t)
	w.OldEnded = true
	w.lanes = map[string]sessionmove.Lane{empty: {}}
	listed := topicsOf(native.ListedTopicsMaxBytes)
	w.on(w.step(native.TransferStepLogins), func() {
		w.topics = append(listed, taken, malformed, role, "notifications.role.served", ciOfAll, full, empty)
		w.lanes[full] = sessionmove.Lane{Held: 2}
	})
	out := w.run(context.Background(), sessionmove.Command{Served: roles(t, "served")})
	requireText(t, "the result", out.Text, "handed over: native serves ses_moved after 480, change 1\n  left behind: "+
		role+" (holds_role)\n  left behind: "+ciOfAll+" (only_old_path)\n  left behind: "+full+" (controller_lane)\n  left behind: "+taken+" (list_too_large)\n")
	if topics := w.record().Change.Start.Topics; len(topics) != len(listed) {
		t.Errorf("the record holds %d topics, want %d", len(topics), len(listed))
	}
}

func TestTheLargestListGoesAlong(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.topics = topicsOf(native.ListedTopicsMaxBytes)
	if out := w.run(context.Background(), sessionmove.Command{}); out.Code != sessionmove.ExitDone || len(w.record().Change.Start.Topics) != len(w.topics) {
		t.Errorf("the move ended with\n%s", out.Text)
	}
}
