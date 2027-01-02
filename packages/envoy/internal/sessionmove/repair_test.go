package sessionmove_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	wayBack  = "dddddddddddddddddddddddddddddddd"
	roleLine = "notifications.role.example-reviewer"
	toldOf   = "  messages may be missing since 2026-02-26T10:02:11Z or earlier, and the agent is told\n"
)

type repairStory struct {
	name   string
	side   func(t testing.TB) *nativeSide
	text   string
	path   native.Side
	place  uint64
	start  string
	fences int
}

func neverMoved(t testing.TB) *nativeSide {
	n := onNative(t)
	n.Path, n.Changes, n.raw, n.revision, n.decodedAt, n.decoded = "legacy", nil, nil, 0, 0, native.Transfer{}
	n.Link, n.entries, n.copies, n.finished, n.noRecord, n.consumer, n.always = n.NewLink(), nil, nil, 0, true, true, nil
	return n
}

func stoppedBetween(t testing.TB) *nativeSide {
	n := neverMoved(t)
	n.Move(otherMove, native.SideNative)
	n.Changes[0].At = morning.Add(-24 * time.Hour)
	return n
}

func wentBackBefore(t testing.TB) *nativeSide {
	n := onNative(t)
	n.Move(wayBack, native.SideLegacy)
	n.Changes[1].At = morning.Add(-oldLogins)
	return n
}

func endedList(n *nativeSide) {
	left := uint64(2)
	n.entry(890, listentry.List{Topics: []string{taken}, Ended: "move", CameBy: cameBy(1), LeftBy: &left})
}

func damaged(side func(testing.TB) *nativeSide, also ...func(n *nativeSide)) func(testing.TB) *nativeSide {
	return func(t testing.TB) *nativeSide {
		n := side(t)
		for _, set := range also {
			set(n)
		}
		n.damage("{")
		return n
	}
}

func openMove(t testing.TB) *nativeSide {
	n := neverMoved(t)
	n.opens(otherMove, native.SideNative)
	return n
}

func openWayBack(t testing.TB) *nativeSide {
	n := begunOnNative(t)
	n.opens(wayBack, native.SideLegacy)
	return n
}

func (n *nativeSide) opens(transfer string, to native.Side) {
	n.store(native.Transfer{
		State: native.TransferOpen, SessionID: session, TransferID: transfer, To: to, OpenedAt: morning, Run: otherMove, Log: n.world.log,
		Step: native.TransferStepAsk, StepSince: morning, PathLink: n.Link, Request: &native.TransferRequest{To: to, After: n.Link},
	})
}

func pathIsSet(side func(testing.TB) *nativeSide, path native.Side) func(testing.TB) *nativeSide {
	return func(t testing.TB) *nativeSide {
		n := side(t)
		n.Path, n.Link = string(path), n.NewLink()
		return n
	}
}

func repairStories() []repairStory {
	missing := func(side func(testing.TB) *nativeSide) func(testing.TB) *nativeSide {
		return func(t testing.TB) *nativeSide {
			n := side(t)
			n.raw, n.revision, n.decodedAt, n.decoded = nil, 0, 0, native.Transfer{}
			return n
		}
	}
	saysUnknown := func(side func(testing.TB) *nativeSide) func(testing.TB) *nativeSide {
		return func(t testing.TB) *nativeSide { n := side(t); n.store(unknown()); return n }
	}
	behind := func(t testing.TB) *nativeSide {
		n := onNative(t)
		n.Move(wayBack, native.SideLegacy)
		n.Move(strings.Repeat("c", 32), native.SideNative)
		n.Changes[1].At, n.Changes[2].At = morning.Add(-2*time.Hour), morning.Add(-time.Hour)
		left := uint64(2)
		n.entry(700, listentry.List{Topics: []string{taken}, Ended: "move", CameBy: cameBy(1), LeftBy: &left})
		n.states(800, 3, taken)
		n.copyStay = 3
		return n
	}
	wentBackFromTheStart := func(t testing.TB) *nativeSide {
		n := begunOnNative(t)
		n.Move(wayBack, native.SideLegacy)
		n.Changes[0].At = morning.Add(-oldLogins)
		return n
	}
	noPlace := func(n *nativeSide) { n.consumer = false }
	return []repairStory{
		{"a damaged record on the new side", damaged(onNative), "repaired: native serves ses_moved, change 1. It goes on where it was.\n", native.SideNative, 1, "480 new_side", 1},
		{"a missing record on the new side", missing(onNative), "repaired: native serves ses_moved, change 1. It goes on where it was.\n", native.SideNative, 1, "480 new_side", 1},
		{"a record that says unknown on the new side", saysUnknown(onNative), "repaired: native serves ses_moved, change 1. It goes on where it was.\n", native.SideNative, 1, "480 new_side", 1},
		{"a record that is behind on the new side", behind, "repaired: native serves ses_moved, change 3. It goes on where it was.\n", native.SideNative, 3, "480 new_side", 1},
		{"a damaged record of a session that began on native", damaged(begunOnNative), "repaired: native serves ses_moved. It goes on where it was.\n", native.SideNative, 0, "", 1},
		{"a damaged record of a session that never moved", damaged(neverMoved), "repaired: legacy serves ses_moved. It goes on where it was.\n", native.SideLegacy, 0, "", 1},
		{"a damaged record of a session whose list has expired", damaged(onNative, func(n *nativeSide) { n.entries = nil }),
			"repaired: native serves ses_moved, change 1. It goes on where it was.\n  topics: nobody knows any longer which it followed last, so messages may be missing, and the agent is told\n", native.SideNative, 1, "99 none no_list", 1},
		{"a move that was stopped between the sides", damaged(stoppedBetween), "repaired: native serves ses_moved after 480, change 1\n", native.SideNative, 1, "480 server", 1},
		{"a move that was stopped between the sides, without a place", damaged(stoppedBetween, noPlace),
			"repaired: native serves ses_moved from the oldest kept message, change 1\n  place: unknown (consumer_missing), so messages may be missing\n", native.SideNative, 1, "99 none consumer_missing", 1},
		{"an open move", openMove, "repaired: native serves ses_moved after 480, change 1\n", native.SideNative, 1, "480 server", 0},
		{"a way back whose consumer stands", damaged(wentBackBefore, endedList, func(n *nativeSide) { n.consumer, n.stay, n.comesAfter = true, 2, 0 }),
			"repaired: legacy serves ses_moved, change 2. It goes on where it was.\n  messages may be missing since 2026-02-27T09:50:11Z or earlier, and the agent is told\n", native.SideLegacy, 2, "480 server", 1},
		{"an open move without a change, on a path that is native already", pathIsSet(openMove, native.SideNative),
			"repaired: native serves ses_moved. It goes on where it was.\n  its mail on legacy does not come along. Tell its agent that messages may be missing\n", native.SideNative, 0, "", 1},
		{"an open way back without a change, on a path that is legacy already", pathIsSet(openWayBack, native.SideLegacy),
			"repaired: legacy serves ses_moved. It goes on where it was.\n  place: unknown, so the listener starts at the oldest kept message, and messages may be missing\n", native.SideLegacy, 0, "", 1},
		{"a way back of a session that began on native", damaged(wentBackFromTheStart),
			"repaired: legacy serves ses_moved after 610, change 1\n  messages may be missing since 2026-02-27T09:50:11Z or earlier, and the agent is told\n  stays behind: its own unread mail since 2026-03-02T09:12:22Z, as far as it is on topics that it no longer follows\n", native.SideLegacy, 1, "610 new_side", 1},
		{"a way back whose consumer is gone", damaged(wentBackBefore),
			"repaired: legacy serves ses_moved after 610, change 2\n  messages may be missing since 2026-02-27T09:50:11Z or earlier, and the agent is told\n  stays behind: its own unread mail since 2026-03-02T09:12:22Z, as far as it is on topics that it no longer follows\n", native.SideLegacy, 2, "610 new_side", 1},
	}
}

func (s repairStory) requireRepaired(t testing.TB, n *nativeSide, out output) {
	t.Helper()
	record := n.record()
	var place uint64
	var start string
	isTold := false
	if change := record.Change; change != nil {
		if place = change.Place; change.Start != nil {
			start, isTold = strings.TrimSpace(fmt.Sprintf("%d %s %s", change.Start.Seq, change.Start.Source, change.Start.Reason)), len(change.Start.Lost) == 1
		}
	}
	if isTold != strings.Contains(s.text, "messages may be missing since ") {
		t.Errorf("the record tells the agent of a loss: %t\n%s", isTold, n.raw)
	}
	if record.State != native.TransferClosed || n.Path != string(s.path) || place != s.place || start != s.start || len(n.Changes) != int(s.place) {
		t.Errorf("the sign-in service says %s after %d changes, the start is %q, and the record\n%s\nthe output was\n%s%s", n.Path, len(n.Changes), start, n.raw, out.progress, out.Text)
	}
}

func TestARepairMakesOneSideServeTheSession(t *testing.T) {
	t.Parallel()
	for _, s := range repairStories() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			n := s.side(t)
			raw, revision := string(n.raw), n.revision
			out := n.repairs(context.Background(), sessionmove.Repair{Check: true})
			wants := "would repair: "
			if s.fences == 0 {
				wants = "open: "
			}
			if out.Code != sessionmove.ExitDone || !strings.HasPrefix(out.Text, wants) || !strings.Contains(out.Text, "Nothing was written.\n") || string(n.raw) != raw || n.revision != revision || n.Fences+n.Requests != 0 {
				t.Errorf("the dry run ended with %d after %d requests, the record is %s, and it said\n%s", out.Code, n.Fences+n.Requests, n.raw, out.Text)
			}
			out = n.repairs(context.Background(), sessionmove.Repair{})
			requireText(t, "the repair", out.Text, s.text)
			if out.Code != sessionmove.ExitDone || n.Fences != s.fences {
				t.Errorf("the repair ended with %d after %d new links", out.Code, n.Fences)
			}
			s.requireRepaired(t, n, out)

			revision, n.Fences = n.revision, 0
			serves := string(s.path) + " serves ses_moved"
			if s.place > 0 {
				serves += fmt.Sprintf(", change %d", s.place)
			}
			out = n.repairs(context.Background(), sessionmove.Repair{})
			requireText(t, "the same command again", out.Text, "in order: "+serves+". Nothing was written.\n")
			if out.Code != sessionmove.ExitDone || n.revision != revision || n.Fences != 0 || out.progress != "" {
				t.Errorf("the same command again ended with %d, %d writes and the progress %q", out.Code, n.revision-revision, out.progress)
			}
		})
	}
}

func TestARepairCutAnywhereIsFinishedByTheSameCommand(t *testing.T) {
	t.Parallel()
	for _, s := range repairStories() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			whole := s.side(t)
			whole.repairs(context.Background(), sessionmove.Repair{})
			for _, at := range cutsOf(whole.trace) {
				for _, mode := range []cutMode{diesBefore, diesAfter, losesTheAnswer, getsThroughLate} {
					t.Run(fmt.Sprintf("%s call %d, %s", mode, at, whole.trace[at-1]), func(t *testing.T) {
						n := s.side(t)
						n.cutAt, n.mode = at, mode
						var out output
						for range 4 {
							if out = n.repairs(context.Background(), sessionmove.Repair{}); !out.died && out.Code == sessionmove.ExitDone {
								break
							}
							n.clock.Advance(time.Minute)
						}
						if out.died || out.Code != sessionmove.ExitDone {
							t.Fatalf("the repair ended with %d and\n%s%s", out.Code, out.progress, out.Text)
						}
						s.requireRepaired(t, n, out)
						raw, path, link, changes := string(n.raw), n.Path, n.Link, len(n.Changes)
						n.deliverLate()
						if string(n.raw) != raw || n.Path != path || n.Link != link || len(n.Changes) != changes {
							t.Errorf("what the dead run had sent changed the repaired session: the path is %s after %d changes, and the record\n%s\nafter\n%s", n.Path, len(n.Changes), n.raw, raw)
						}
					})
				}
			}
		})
	}
}

func TestALostWayBackStaysLostUntilItsPlaceIsRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lose    func(n *nativeSide)
		stopped string
	}{
		"damaged": {func(n *nativeSide) { n.damage("{") }, "not known: the record of ses_moved cannot be read, so a move can be open.\n"},
		"missing": {func(n *nativeSide) { n.raw, n.revision, n.decodedAt, n.decoded = nil, 0, 0, native.Transfer{} }, "stopped: no move of ses_moved is open. The path has a new link, and no record was written.\n"},
	} {
		n := wentBackBefore(t)
		tc.lose(n)
		n.Changes[1].At = morning
		raw := string(n.raw)
		ctx, stop := context.WithCancel(context.Background())
		n.world.before("ask for a new link", stop)
		out := n.repairs(ctx, sessionmove.Repair{})
		stop()
		if out.Code != sessionmove.ExitOpen || !strings.HasPrefix(out.Text, tc.stopped) || string(n.raw) != raw {
			t.Errorf("%s: stopped before its first record it ended with %d, the record is %q, and it said\n%s", name, out.Code, n.raw, out.Text)
		}
		n.world.before("write the record at "+string(native.TransferStepEnd), func() {
			if waited := n.clock.Now().Sub(morning); string(n.raw) != raw || waited < oldLogins {
				t.Errorf("%s: %s after the way back the record is %s", name, waited, n.raw)
			}
		})
		out = n.repairs(context.Background(), sessionmove.Repair{})
		if record := n.record(); out.Code != sessionmove.ExitDone || record.State != native.TransferClosed || record.Change.Start == nil || len(record.Change.Start.Lost) != 1 || strings.Count(out.Text, "and the agent is told\n") != 1 {
			t.Errorf("%s: the next run ended with %d, the record is %s, and it said\n%s", name, out.Code, n.raw, out.Text)
		}
	}
}

func TestALateRequestOfAnEarlierRunChangesNothingAfterARepair(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		side    func(testing.TB) *nativeSide
		command sessionmove.Command
		asks    string
	}{
		"to legacy": {onNative, toLegacy, "ask for legacy"},
		"to native": {neverMoved, sessionmove.Command{}, "ask for native"},
	} {
		n := tc.side(t)
		whole := tc.side(t)
		whole.run(context.Background(), tc.command)
		n.cutAt, n.mode = slices.Index(whole.trace, tc.asks)+1, getsThroughLate
		if out := n.run(context.Background(), tc.command); !out.died || len(n.late) != 1 {
			t.Fatalf("%s: the earlier run was not cut at its request:\n%s", name, out.Text)
		}
		path, changes := n.Path, len(n.Changes)
		n.damage("{")
		if out := n.repairs(context.Background(), sessionmove.Repair{}); out.Code != sessionmove.ExitDone {
			t.Fatalf("%s: the repair ended with %d and\n%s", name, out.Code, out.Text)
		}
		raw := string(n.raw)
		n.deliverLate()
		if n.Path != path || len(n.Changes) != changes || string(n.raw) != raw {
			t.Errorf("%s: the late request set the path to %s", name, n.Path)
		}
	}
}

func TestARepairRefusesWhereItCannotBeRight(t *testing.T) {
	t.Parallel()
	const unreadOn = "refused: the sign-in service says %s, the record of ses_moved cannot be read. Nothing was written.\n"
	onNew, onOld := fmt.Sprintf(unreadOn, "native"), fmt.Sprintf(unreadOn, "legacy")
	silent := "refused: the sign-in service has not named a side of ses_moved, the record of ses_moved cannot be read. Nothing was written.\n"
	for _, tc := range []struct {
		name    string
		side    func(testing.TB) *nativeSide
		set     func(n *nativeSide)
		command sessionmove.Repair
		text    string
		waits   bool
	}{
		{name: "a later version wrote the record", side: onNative, set: func(n *nativeSide) { n.damage(`{"v": 9}`) }, text: onNew + "  " + laterVersion + "\n"},
		{name: "the list is damaged", side: damaged(onNative), set: func(n *nativeSide) { n.logErr = fmt.Errorf("%w: entry 7", sessionmove.ErrBadList) },
			text: silent + "  list_damaged: an entry of the session's list in the log cannot be read. Use the newest version of this command, or recover the log\n"},
		{name: "the record is not returned", side: onNative, set: func(n *nativeSide) { n.unreadable = sessionmove.ErrNotReturned },
			text: silent + "  record_not_returned: the store lists the record and does not return it. That is damage in the store: recover the store first\n"},
		{name: "the sign-in service names no path", side: damaged(onNative), set: func(n *nativeSide) { n.Path = sessionmove.PathUnknown }, waits: true,
			text: silent + "  path_unknown: the sign-in service does not know the word that it stores for the path. Use the release that wrote it\n"},
		{name: "the sign-in service is being restored", side: damaged(onNative), waits: true,
			set: func(n *nativeSide) {
				n.Answers = func(*sessionmove.Request) error {
					return &sessionmove.Unanswered{Code: sessionmove.TryAgain, Closed: true, Err: errors.New("it answered try_again")}
				}
			},
			text: silent + "  sign_in_unread: the sign-in service names no path now. If it was restored, run the command with --all first\n"},
		{name: "the path and its newest change disagree", side: damaged(onNative), set: func(n *nativeSide) { n.Path = "legacy" },
			text: onOld + "  path_disagrees: the sign-in service says legacy and names change 1 to native. Set the path to native and then to legacy with the operator's own entry, and run the same command again\n"},
		{name: "the record names a later change", side: wentBackBefore, set: func(n *nativeSide) { n.returned(); n.Changes = n.Changes[:1]; n.Path = "native" },
			text: "refused: the sign-in service says native, the record of ses_moved says legacy. Nothing was written.\n  sign_in_is_behind: the record names change 2 to legacy, and the sign-in service only change 1 to native. If that service was restored, give the paths back first: envoy-admin session repair --all\n"},
		{name: "the log names a later change", side: damaged(onNative), set: endedList,
			text: onNew + "  sign_in_is_behind: the session's list in the log names change 2 to legacy, and the sign-in service only change 1 to native. If that service was restored, give the paths back first: envoy-admin session repair --all\n"},
		{name: "the stores of the new side are silent", side: damaged(onNative), set: func(n *nativeSide) { n.storesErr = errStores }, waits: true,
			text: onNew + "  stores_unread: the stores of the native side cannot be read: " + errStores.Error() + "\n"},
		{name: "the old side is silent", side: damaged(onNative), set: func(n *nativeSide) { n.placeErr = errDown }, waits: true, text: onNew + "  old_side_unread: no answer\n"},
		{name: "its topics are silent", side: damaged(onNative), set: func(n *nativeSide) { n.listErr = errDown }, waits: true, text: onNew + "  old_side_unread: no answer\n"},
		{name: "the old path has ended", side: damaged(wentBackBefore), set: func(*nativeSide) {}, command: sessionmove.Repair{OldPathEnded: true},
			text: onOld + "  old_path_ended: the sign-in service names change 2 to legacy, and the old path has ended, so nobody knows what came after. Set the session aside with --all and --without, end its agent, and give the agent a new session\n"},
	} {
		for _, check := range []bool{true, false} {
			n := tc.side(t)
			tc.set(n)
			raw, revision := string(n.raw), n.revision
			tc.command.Check = check
			out := n.repairs(context.Background(), tc.command)
			name := fmt.Sprintf("%s, dry run %t", tc.name, check)
			requireText(t, name, out.Text, tc.text)
			if waited := n.clock.Now().Sub(morning); out.Code != sessionmove.ExitRefused || string(n.raw) != raw || n.revision != revision || n.Fences+n.Requests != 0 || tc.waits != (waited >= 3*time.Minute) {
				t.Errorf("%s: it ended with %d after %s and %d requests", name, out.Code, waited, n.Fences+n.Requests)
			}
		}
	}
}

func TestARepairGoesOnlyForward(t *testing.T) {
	t.Parallel()
	holdsRole := func(n *nativeSide) { n.topics = append(n.topics, roleLine) }
	t.Run("a role that nobody named holds it open", func(t *testing.T) {
		t.Parallel()
		n := damaged(stoppedBetween, holdsRole)(t)
		out := n.repairs(context.Background(), sessionmove.Repair{Check: true})
		if want := "It would stay open for a person:\n  holds_role: example-reviewer. "; out.Code != sessionmove.ExitRefused || !strings.Contains(out.Text, want) {
			t.Errorf("the dry run ended with %d and\n%s", out.Code, out.Text)
		}
		out = n.repairs(context.Background(), sessionmove.Repair{})
		if want := " waits for a person, since "; out.Code != sessionmove.ExitOpen || !strings.Contains(out.Text, want) || !strings.Contains(out.Text, "  holds_role: ") || n.Requests != 1 || n.Path != "native" {
			t.Errorf("the repair ended with %d after %d requests, on the path %s, and\n%s", out.Code, n.Requests, n.Path, out.Text)
		}
		raw, opened := string(n.raw), "open: move "+n.record().TransferID+" waits for "
		dry := func(set func(*sessionmove.Repair)) output {
			command := sessionmove.Repair{Check: true}
			set(&command)
			out := n.repairs(context.Background(), command)
			if !strings.HasPrefix(out.Text, opened) || string(n.raw) != raw {
				t.Errorf("the dry run of the open move said\n%sand the record is %s", out.Text, n.raw)
			}
			return out
		}
		if out = dry(func(*sessionmove.Repair) {}); out.Code != sessionmove.ExitRefused || !strings.Contains(out.Text, "It would stay open for a person:\n  holds_role: example-reviewer. ") {
			t.Errorf("the dry run of the open move ended with %d and\n%s", out.Code, out.Text)
		}
		for name, set := range map[string]func(*sessionmove.Repair){
			"names the role":                 func(c *sessionmove.Repair) { c.Served = roles(t, "example-reviewer") },
			"says that the old path is over": func(c *sessionmove.Repair) { c.OldPathEnded = true },
		} {
			if out = dry(set); out.Code != sessionmove.ExitDone || strings.Contains(out.Text, "holds_role") {
				t.Errorf("the dry run that %s ended with %d and\n%s", name, out.Code, out.Text)
			}
		}
		n.listErr = errDown
		if out = dry(func(*sessionmove.Repair) {}); out.Code != sessionmove.ExitRefused || !strings.Contains(out.Text, "Nobody can tell whether a role would hold it open:\n  old_side_unread: ") {
			t.Errorf("the dry run that cannot read the topics ended with %d and\n%s", out.Code, out.Text)
		}
		n.listErr = nil
		n.clock.Advance(time.Hour)
		if out = n.repairs(context.Background(), sessionmove.Repair{}); out.Code != sessionmove.ExitOpen || n.Path != "native" || len(n.Changes) != 1 {
			t.Errorf("an hour later it ended with %d, on the path %s, and\n%s", out.Code, n.Path, out.Text)
		}
		out = n.repairs(context.Background(), sessionmove.Repair{Served: roles(t, "example-reviewer")})
		requireText(t, "the command that names the role", out.Text, "repaired: native serves ses_moved after 480, change 1\n")
	})
	t.Run("session move can still turn it back", func(t *testing.T) {
		t.Parallel()
		n := damaged(stoppedBetween, holdsRole)(t)
		n.repairs(context.Background(), sessionmove.Repair{})
		out := n.run(context.Background(), sessionmove.Command{})
		if !strings.HasPrefix(out.Text, "went back: legacy serves ses_moved, change 2\n  reason: holds_role: ") || n.Path != "legacy" {
			t.Errorf("the move ended with %d, on the path %s, and\n%s", out.Code, n.Path, out.Text)
		}
	})
	t.Run("an ended old path leaves the role behind", func(t *testing.T) {
		t.Parallel()
		n := damaged(stoppedBetween, holdsRole)(t)
		out := n.repairs(context.Background(), sessionmove.Repair{OldPathEnded: true})
		requireText(t, "the repair", out.Text, "repaired: native serves ses_moved after 480, change 1\n  left behind: "+roleLine+" (holds_role)\n")
	})
	t.Run("a row that cannot be read leaves the topics out", func(t *testing.T) {
		t.Parallel()
		n := damaged(stoppedBetween, func(n *nativeSide) { n.listErr, n.topics = sessionmove.ErrBadRow, nil })(t)
		out := n.repairs(context.Background(), sessionmove.Repair{})
		requireText(t, "the repair", out.Text, "repaired: native serves ses_moved after 480, change 1\n"+toldOf)
	})
	t.Run("a place that stays unread ends the wait after a quarter of an hour", func(t *testing.T) {
		t.Parallel()
		n := damaged(stoppedBetween)(t)
		n.on(n.step(native.TransferStepRead), func() { n.placeErr = errDown })
		out := n.repairs(context.Background(), sessionmove.Repair{})
		requireText(t, "the repair", out.Text, "repaired: native serves ses_moved from the oldest kept message, change 1\n  place: unknown (unreadable), so messages may be missing\n")
		if waited := n.clock.Now().Sub(morning); waited < sessionmove.TimeToRead {
			t.Errorf("it gave the place up after %s", waited)
		}
	})
}

func TestARepairNamesASessionWhoseAgentHearsNothing(t *testing.T) {
	t.Parallel()
	const (
		letter = "a letter about its way back may never have been sent. Tell its agent that messages may be missing\n"
		mail   = "its mail on legacy does not come along. Tell its agent that messages may be missing\n"
	)
	told := func(stay uint64) func(n *nativeSide) {
		return func(n *nativeSide) { n.stay, n.told = 2, sessionmove.Told{Stay: stay} }
	}
	for name, tc := range map[string]struct {
		side   func(testing.TB) *nativeSide
		serves native.Side
		want   string
	}{
		"a way back whose letter was not sent":     {damaged(neverMoved, told(0)), native.SideLegacy, letter},
		"a way back whose letter was sent":         {damaged(neverMoved, told(2)), native.SideLegacy, ""},
		"a consumer that is being changed":         {damaged(neverMoved, func(n *nativeSide) { n.changing = true }), native.SideLegacy, letter},
		"a session that got native without a move": {damaged(pathIsSet(neverMoved, native.SideNative)), native.SideNative, mail},
	} {
		n := tc.side(t)
		lines, progress := "", ""
		if tc.want != "" {
			lines, progress = "  "+tc.want, "TIME tell     "+tc.want
		}
		serves := fmt.Sprintf("%s serves ses_moved", tc.serves)
		check := n.repairs(context.Background(), sessionmove.Repair{Check: true})
		requireText(t, name+", the dry run", check.Text, "would repair: "+serves+". It goes on where it was. Nothing was written.\n"+lines)

		raw := string(n.raw)
		n.on(func() bool { return n.record().State == native.TransferClosed }, func() { panic(died{}) })
		killed := n.repairs(context.Background(), sessionmove.Repair{})
		_, found, _ := strings.Cut(withoutTimes(killed.progress), "TIME found ")
		_, said, _ := strings.Cut(found, "\n")
		if string(n.raw) == raw || said != progress+"TIME fenced   requests from before are void\n" {
			t.Errorf("%s: the repair that was killed after its write left the record %s and said\n%s", name, n.raw, killed.progress)
		}
		out := n.repairs(context.Background(), sessionmove.Repair{})
		requireText(t, name+", the same command again", out.Text, "in order: "+serves+". Nothing was written.\n")

		whole := tc.side(t).repairs(context.Background(), sessionmove.Repair{})
		requireText(t, name+", the whole repair", whole.Text, "repaired: "+serves+". It goes on where it was.\n"+lines)
	}
}

func TestASessionThatBeganOnNativeIsInOrderThere(t *testing.T) {
	t.Parallel()
	for name, side := range map[string]func(testing.TB) *nativeSide{
		"without a record": begunOnNative,
		"after a way back that was given up": func(t testing.TB) *nativeSide {
			n := begunOnNative(t)
			n.Programs = []native.Side{native.SideNative}
			n.opens(wayBack, native.SideLegacy)
			if out := n.goBack(); out.Code != sessionmove.ExitRefused {
				t.Fatalf("the way back ended with %d and\n%s", out.Code, out.Text)
			}
			return n
		},
	} {
		n := side(t)
		raw := string(n.raw)
		for _, check := range []bool{true, false} {
			out := n.repairs(context.Background(), sessionmove.Repair{Check: check})
			requireText(t, name, out.Text, "in order: native serves ses_moved. Nothing was written.\n")
			if out.Code != sessionmove.ExitDone || string(n.raw) != raw {
				t.Errorf("%s, dry run %t: it ended with %d, and the record is %q", name, check, out.Code, n.raw)
			}
		}
	}
}

func TestARepairThatMayNotWriteGivesThePathNoNewLink(t *testing.T) {
	t.Parallel()
	n := damaged(onNative)(t)
	n.unwritten = sessionmove.ErrDenied
	out := n.repairs(context.Background(), sessionmove.Repair{})
	if out.Code != sessionmove.ExitRefused || n.Fences != 0 || !strings.Contains(out.Text, "Nothing was written.\n  no_right: ") {
		t.Errorf("it ended with %d after %d new links and\n%s", out.Code, n.Fences, out.Text)
	}
}

func TestAHubThatAnswersNoWriteEndsARepairBeforeItsFirstOne(t *testing.T) {
	t.Parallel()
	const silent = "Nothing was written.\n  record_unread: the hub did not answer a write to the records: no answer\n"
	n := damaged(onNative)(t)
	w := newWorld(t)
	n.unwritten, w.unwritten = errDown, errDown
	for name, end := range map[string]struct {
		*world
		output
	}{
		"the repair":            {n.world, n.repairs(context.Background(), sessionmove.Repair{})},
		"the dry run of a move": {w, w.run(context.Background(), sessionmove.Command{Check: true})},
	} {
		if waited := end.clock.Now().Sub(morning); end.Code != sessionmove.ExitRefused || waited < 3*time.Minute || end.Fences != 0 || !strings.HasSuffix(end.Text, silent) {
			t.Errorf("%s ended with %d after %s and %d new links, and said\n%s", name, end.Code, waited, end.Fences, end.Text)
		}
	}
	s := newStack(t, map[string]*nativeSide{"ses_silent": damaged(onNative)(t), "ses_well": damaged(onNative)(t)})
	s.each["ses_silent"].unwritten = errDown
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	if !strings.HasPrefix(out.Text, "repaired: 1 record. Left: 1.\n  left ses_silent: refused: ") || !strings.HasSuffix(out.Text, silent[len("Nothing was written.\n"):]) {
		t.Errorf("the run for all ended with %d and\n%s", out.Code, out.Text)
	}
}

func TestARecordOfASessionThatTheOldPathCannotNameIsRepaired(t *testing.T) {
	t.Parallel()
	const id = "team/worker"
	n := onNative(t)
	record := unknown()
	record.SessionID = id
	n.store(record)
	var progress strings.Builder
	mover := n.mover(&progress)
	mover.Records, mover.Operator = recordsOf{records{world: n.world}, id}, operator{world: n.world}
	n.lookErr = errors.New("the old side cannot name it")
	result := mover.Repair(context.Background(), sessionmove.Repair{Session: id})
	requireText(t, "the repair", result.Text, "repaired: native serves "+id+", change 1. It goes on where it was.\n")
}

func TestARepairWaitsForTheLoginsOfTheOtherSide(t *testing.T) {
	t.Parallel()
	n := damaged(wentBackBefore, endedList, func(n *nativeSide) {
		n.consumer, n.stay, n.comesAfter, n.Changes[1].At = true, 2, 0, morning.Add(-time.Minute)
	})(t)
	n.always = nil
	out := n.repairs(context.Background(), sessionmove.Repair{})
	if waited := n.clock.Now().Sub(morning); out.Code != sessionmove.ExitDone || waited < oldLogins-time.Minute || n.record().State != native.TransferClosed {
		t.Errorf("the repair ended with %d after %s and\n%s", out.Code, waited, out.Text)
	}
}

func TestARepairWithoutAStoredPathNeedsNoNewLink(t *testing.T) {
	t.Parallel()
	for ended, lines := range map[bool]string{false: "", true: "  its mail on legacy does not come along. Tell its agent that messages may be missing\n"} {
		n := damaged(neverMoved, func(n *nativeSide) { n.Path, n.Link = sessionmove.PathNone, "" })(t)
		out := n.repairs(context.Background(), sessionmove.Repair{OldPathEnded: ended})
		requireText(t, fmt.Sprintf("the repair, and the old path has ended: %t", ended), out.Text, "repaired: legacy serves ses_moved. It goes on where it was.\n"+lines)
		if n.Fences != 0 {
			t.Errorf("it asked for %d new links", n.Fences)
		}
	}
}

func TestARepairAsksForANewLinkOnlyOnce(t *testing.T) {
	t.Parallel()
	const cannotBeRead = "refused: the sign-in service says native, the record of ses_moved cannot be read. "
	whole := damaged(onNative)(t)
	whole.repairs(context.Background(), sessionmove.Repair{})
	request := slices.Index(whole.trace, "ask for a new link") + 1
	for name, tc := range map[string]struct {
		set     func(n *nativeSide)
		says    string
		changed bool
	}{
		"the answer is lost after the write": {func(n *nativeSide) { n.cutAt, n.mode = request, losesTheAnswer },
			cannotBeRead + "The path may have a new link, and no record was written.\n  link_unanswered: the sign-in service gave no clear answer to the request for a new link, and a run sends it only once: ", true},
		"the service takes no request for now": {func(n *nativeSide) {
			n.FenceAnswer = &sessionmove.Unanswered{Code: "unavailable", Closed: true, Err: errors.New("it answered unavailable")}
		}, cannotBeRead + "The path may have a new link, and no record was written.\n  link_unanswered: ", false},
		"another request has changed the path": {func(n *nativeSide) { n.world.before("ask for a new link", func() { n.Link = n.NewLink() }) },
			cannotBeRead + "Nothing was written.\n  other_path: another request has changed its path meanwhile. The same command goes by the path that stands then\n", true},
		"another writer changes the record that the run has closed": {func(n *nativeSide) {
			n.on(func() bool { return n.Fences == 1 && n.record().State == native.TransferClosed }, func() { n.store(unknown()) })
		}, "refused: the sign-in service says native, the record of ses_moved does not say who serves it. The path has a new link, and its record was written.\n  other_runs: ", true},
	} {
		n := damaged(onNative)(t)
		tc.set(n)
		before := n.Link
		out := n.repairs(context.Background(), sessionmove.Repair{})
		if out.Code != sessionmove.ExitRefused || n.Fences != 1 || (n.Link != before) != tc.changed || !strings.HasPrefix(out.Text, tc.says) {
			t.Errorf("%s: the repair ended with %d after %d requests, the link has changed: %t, and it said\n%s", name, out.Code, n.Fences, n.Link != before, out.Text)
		}
		n.cutAt, n.FenceAnswer = 0, nil
		revision, link := n.revision, n.Link
		if out = n.repairs(context.Background(), sessionmove.Repair{Check: true}); out.Code != sessionmove.ExitDone || n.Fences != 1 || n.revision != revision || n.Link != link {
			t.Errorf("%s: the dry run after it ended with %d after %d requests and %d writes, and said\n%s", name, out.Code, n.Fences, n.revision-revision, out.Text)
		}
		if out = n.repairs(context.Background(), sessionmove.Repair{}); out.Code != sessionmove.ExitDone || n.record().State != native.TransferClosed {
			t.Errorf("%s: the same command again ended with %d and\n%s", name, out.Code, out.Text)
		}
	}
}

func (n *nativeSide) listed() sessionmove.Repair {
	return sessionmove.Repair{AtPath: native.Side(n.Path), AtLinkSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(n.Link)))}
}

func TestARepairFromAListReplacesOnlyTheListedLink(t *testing.T) {
	t.Parallel()
	const differs = " Nothing was written.\n  not_as_listed: its path or the link of its path is no longer the one that --at-path and --at-link-sha256 name. Read both again, and decide again\n"
	const isDamaged = "refused: the sign-in service says native, the record of ses_moved cannot be read." + differs
	newLink := func(n *nativeSide, _ *sessionmove.Repair) { n.Link = n.NewLink() }
	for name, tc := range map[string]struct {
		side func(testing.TB) *nativeSide
		set  func(n *nativeSide, command *sessionmove.Repair)
		says string

		links, fences int
	}{
		"the link is another one": {damaged(onNative), newLink, isDamaged, 1, 0},
		"the path is another one": {damaged(onNative), func(_ *nativeSide, command *sessionmove.Repair) { command.AtPath = native.SideLegacy }, isDamaged, 0, 0},
		"the path has lapsed": {damaged(neverMoved), func(n *nativeSide, _ *sessionmove.Repair) { n.Path, n.Link = sessionmove.PathNone, "" },
			"refused: the sign-in service stores no path for ses_moved, the record of ses_moved cannot be read." + differs, 0, 0},
		"the link becomes another one while the run waits for the native logins": {
			damaged(wentBackBefore, endedList, func(n *nativeSide) {
				n.consumer, n.stay, n.comesAfter, n.Changes[1].At = true, 2, 0, morning.Add(-time.Minute)
			}),
			func(n *nativeSide, _ *sessionmove.Repair) {
				n.clock.asleep = func() { n.Link = n.NewLink() }
			},
			"refused: the sign-in service says legacy, the record of ses_moved cannot be read." + differs, 1, 0},
		"the link of an open move is another one": {openMove, newLink,
			"refused: the sign-in service says legacy, the record of ses_moved is open, so nobody serves it." + differs, 1, 0},
		"the link of a good record is another one": {onNative, newLink, "in order: native serves ses_moved, change 1. Nothing was written.\n", 1, 0},
		"an earlier request gets through right before this one": {damaged(onNative), func(n *nativeSide, _ *sessionmove.Repair) {
			link := n.Link
			n.world.before("ask for a new link", func() {
				if _, err := n.Fence(native.SideNative, link); err != nil {
					n.t.Error(err)
				}
			})
		}, isDamaged, 1, 2},
	} {
		n := tc.side(t)
		command, given, revision := n.listed(), n.Links(), n.revision
		tc.set(n, &command)
		requireText(t, name, n.repairs(context.Background(), command).Text, tc.says)
		command.Check = true
		requireText(t, name+", the dry run", n.repairs(context.Background(), command).Text, tc.says)
		if links := n.Links() - given; links != tc.links || n.revision != revision || n.Requests != 0 || n.Fences > tc.fences {
			t.Errorf("%s: %d new links, %d writes and %d requests", name, links, n.revision-revision, n.Requests+n.Fences)
		}
	}
}

func TestTheSameListGivesASessionOneNewLinkAtMost(t *testing.T) {
	t.Parallel()
	for _, s := range repairStories() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			whole := s.side(t)
			if out := whole.repairs(context.Background(), whole.listed()); out.Code != sessionmove.ExitDone {
				t.Fatalf("the repair ended with %d and\n%s", out.Code, out.Text)
			}
			for _, at := range cutsOf(whole.trace) {
				for _, mode := range []cutMode{diesBefore, diesAfter, losesTheAnswer, getsThroughLate} {
					t.Run(fmt.Sprintf("%s call %d, %s", mode, at, whole.trace[at-1]), func(t *testing.T) {
						n := s.side(t)
						command, given := n.listed(), n.Links()
						n.cutAt, n.mode = at, mode
						var out output
						for range 3 {
							out = n.repairs(context.Background(), command)
							n.clock.Advance(time.Minute)
						}
						n.deliverLate()
						out = n.repairs(context.Background(), command)
						if links := n.Links() - given; links > 1 || out.Code != sessionmove.ExitDone && !strings.Contains(out.Text, "\n  not_as_listed: ") {
							t.Errorf("after %d new links the last run ended with %d and\n%s%s", links, out.Code, out.progress, out.Text)
						}
					})
				}
			}
		})
	}
}

func TestAPathThatLapsesEndsTheRepairThatAsksForItsLink(t *testing.T) {
	t.Parallel()
	n := damaged(neverMoved)(t)
	n.world.before("ask for a new link", func() { n.Path, n.Link = sessionmove.PathNone, "" })
	out := n.repairs(context.Background(), sessionmove.Repair{})
	requireText(t, "the repair", out.Text, "refused: the sign-in service says legacy, the record of ses_moved cannot be read. Nothing was written.\n"+
		"  other_path: another request has changed its path meanwhile. The same command goes by the path that stands then\n")
	out = n.repairs(context.Background(), sessionmove.Repair{})
	requireText(t, "the same command again", out.Text, "repaired: legacy serves ses_moved. It goes on where it was.\n")
	if n.Fences != 1 {
		t.Errorf("the two runs asked for a new link %d times", n.Fences)
	}
}

func TestARepairWithoutTheOperatorsLoginWritesNothing(t *testing.T) {
	t.Parallel()
	n := damaged(onNative)(t)
	n.FenceAnswer = &sessionmove.Refused{Code: "not_operator"}
	revision := n.revision
	out := n.repairs(context.Background(), sessionmove.Repair{})
	requireText(t, "the repair", out.Text, "refused: the sign-in service says native, the record of ses_moved cannot be read. Nothing was written.\n"+
		"  not_operator: the sign-in service does not take the token of --operator-token-file as the operator's, and only the operator gives a path a new link\n")
	if out.Code != sessionmove.ExitRefused || n.revision != revision {
		t.Errorf("the repair ended with %d after %d writes", out.Code, n.revision-revision)
	}
}
