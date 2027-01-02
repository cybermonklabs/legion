package sessionmove_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var toNative = sessionmove.Command{To: native.SideNative}

// TestASessionMovesOverAndBackAgain takes one session back, over again and back again.
func TestASessionMovesOverAndBackAgain(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	out := n.goBack()
	n.requireClosed(t, out, sessionmove.ExitDone, "10:14:11")

	n.clock.Advance(time.Hour)
	n.settled, n.topics, n.told.Stay = 905, []string{followed}, 2
	n.last().Seq = 901
	n.world.last = 905
	out = n.run(context.Background(), toNative)
	if start := n.start(); out.Code != sessionmove.ExitDone || n.record().Before != nil || start.Seq != 905 || start.Source != native.StartSourceServer || strings.Join(start.Topics, " ") != followed {
		t.Fatalf("the second move to native ended with\n%s%s and the record\n%s", out.progress, out.Text, n.raw)
	}

	n.clock.Advance(time.Hour)
	n.states(n.append(), 3, followed)
	n.mine, n.copies, n.copyStay, n.finished = nil, nil, 3, 0
	n.copies = append(n.copies, n.fanOutPasses(), n.fanOutPasses())
	n.finished = 1
	out = n.goBack()
	if out.Code != sessionmove.ExitDone || n.record().Change.Place != 4 || n.start().Seq != n.copies[0] {
		t.Errorf("the second way back ended with\n%s%s and the record\n%s", out.progress, out.Text, n.raw)
	}
	n.requireNoMailLost()
}

// TestWhatTheAgentHasNotHeardGoesAlong moves a session to native again before the listener has told its agent all of
// the way back.
func TestWhatTheAgentHasNotHeardGoesAlong(t *testing.T) {
	t.Parallel()
	lostAt, wentAt, back := morning.Add(-30*time.Hour), morning.Add(-26*time.Hour), morning.Add(-24*time.Hour)
	for _, tc := range []struct {
		name string
		told sessionmove.Told
		set  func(start *native.TransferStart)
		want string
	}{
		{name: "nothing was missing", set: func(*native.TransferStart) {}},
		{name: "it has heard all", told: sessionmove.Told{Stay: 2, LostSince: lostAt, WentToSince: wentAt}, set: func(start *native.TransferStart) {
			start.Lost = []native.TransferLoss{{Since: lostAt}}
			start.Back = &native.TransferBack{WentTo: &native.TransferWentTo{SessionID: "ses_other", Since: wentAt}}
		}},
		{name: "it has heard of the places that were still to be compared", told: sessionmove.Told{Stay: 2, LostSince: lostAt}, set: func(start *native.TransferStart) {
			start.Back = &native.TransferBack{Places: &native.TransferPlaces{Since: lostAt, Until: back}}
		}},
		{name: "it has not heard of the last loss", told: sessionmove.Told{Stay: 2, WentToSince: wentAt}, set: func(start *native.TransferStart) {
			start.Lost = []native.TransferLoss{{Since: lostAt, OpenStart: true}}
			start.Back = &native.TransferBack{WentTo: &native.TransferWentTo{SessionID: "ses_other", Since: wentAt}}
		}, want: clockText(lostAt) + " or earlier"},
		{name: "it has heard of an earlier stay alone", told: sessionmove.Told{Stay: 1}, set: func(start *native.TransferStart) {
			start.Back = &native.TransferBack{WentTo: &native.TransferWentTo{SessionID: "ses_other", Since: wentAt}}
		}, want: clockText(wentAt)},
		{name: "nobody could count what stayed behind", set: func(start *native.TransferStart) {
			start.Back = &native.TransferBack{Left: &native.TransferLeft{}}
		}, want: clockText(back.Add(-72 * time.Hour))},
		{name: "mail waited on native", set: func(start *native.TransferStart) {
			start.Back = &native.TransferBack{Left: &native.TransferLeft{Known: true, Messages: 2, OldestAt: lostAt}, UnreadSince: wentAt}
		}, want: clockText(lostAt)},
	} {
		w := newWorld(t)
		w.returned()
		record := w.record()
		tc.set(record.Change.Start)
		w.store(record)
		w.told = tc.told
		out := w.run(context.Background(), toNative)
		if got := lostText(w.record().Change.Start.Lost); out.Code != sessionmove.ExitDone || got != tc.want {
			t.Errorf("%s: the record names a loss since %q, want %q:\n%s", tc.name, got, tc.want, out.Text)
		}
		if says := "  messages may be missing since "; strings.Contains(out.Text, says) != (tc.want != "") {
			t.Errorf("%s: the output is\n%s", tc.name, out.Text)
		}
	}
}

// TestATopicThatLegacyDidNotBringComesAgain moves a session to native again that followed a topic there which legacy
// cannot bring, before and after its agent has heard that the topic is gone.
func TestATopicThatLegacyDidNotBringComesAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		told   sessionmove.Told
		topics string
		lost   bool
	}{
		{name: "its agent has not heard of it", topics: taken + " " + everything, lost: true},
		{name: "its agent has heard of it", told: sessionmove.Told{Stay: 2}, topics: taken},
	} {
		w := newWorld(t)
		w.returned()
		record := w.record()
		record.Change.Start.Topics = []string{taken, everything}
		w.store(record)
		w.topics, w.told = []string{taken}, tc.told
		out := w.run(context.Background(), toNative)
		start, want := w.record().Change.Start, ""
		if tc.lost {
			want = clockText(record.Change.At)
		}
		if out.Code != sessionmove.ExitDone || strings.Join(start.Topics, " ") != tc.topics || lostText(start.Lost) != want {
			t.Errorf("%s: native starts with the topics %q and a loss since %q, want %q and %q:\n%s", tc.name, start.Topics, lostText(start.Lost), tc.topics, want, out.Text)
		}
	}
}

// TestASessionWhoseNoteHasExpiredKeepsTheTopicsOfLegacy moves a session to native again after legacy has lost its
// place, before and after the listener has taken the record's topics over.
func TestASessionWhoseNoteHasExpiredKeepsTheTopicsOfLegacy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stay  uint64
		err   error
		code  int
		wants string
	}{
		{name: "it has never been on legacy since", wants: taken},
		{name: "it has been on legacy since", stay: 2, wants: taken + " " + followed},
		{name: "its row is damaged, and no consumer stands", err: sessionmove.ErrBadRow, wants: taken},
		{name: "its row cannot be read", stay: 2, err: errDown, code: sessionmove.ExitRefused},
	} {
		w := newWorld(t)
		w.returned()
		record := w.record()
		record.Change.Start.Source = native.StartSourceEnd
		w.store(record)
		w.consumer, w.topics, w.topicsStay, w.listErr = false, []string{taken, followed}, tc.stay, tc.err
		out := w.run(context.Background(), toNative)
		if out.Code != tc.code {
			t.Errorf("%s: the move ended with\n%s", tc.name, out.Text)
		}
		if tc.code != sessionmove.ExitDone {
			continue
		}
		if start := w.record().Change.Start; start.Seq != 300 || start.Source != native.StartSourceNewSide || strings.Join(start.Topics, " ") != tc.wants {
			t.Errorf("%s: native starts after %d from %s with the topics %q", tc.name, start.Seq, start.Source, start.Topics)
		}
	}
}

// TestAMoveThatTurnsRoundKeepsWhatTheWayBackOwes turns back a second move to native of a session whose list on native
// has still to be ended, and lets the command to legacy end it.
func TestAMoveThatTurnsRoundKeepsWhatTheWayBackOwes(t *testing.T) {
	t.Parallel()
	n := onNative(t)
	n.on(n.step(native.TransferStepEnd), n.countIsDown)
	n.goBack()
	n.clock.Advance(time.Hour)
	n.on(n.asks(native.SideNative), func() { n.Offered = false })
	out := n.run(context.Background(), toNative)
	if says := "  owed: what its way back before this move has left open. Run the command with --to legacy.\n"; !strings.Contains(out.Text, says) || n.start().Back.EndOwed == nil {
		t.Errorf("the refused move ended with\n%s and the record\n%s", out.Text, n.raw)
	}
	n.answers = nil
	if out := n.goBack(); out.Code != sessionmove.ExitDone || n.ends != 1 {
		t.Errorf("the command to legacy ended with\n%s%s", out.progress, out.Text)
	}
}
