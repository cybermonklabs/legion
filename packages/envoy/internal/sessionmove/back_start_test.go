package sessionmove_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type begins struct {
	seq    uint64
	source native.StartSource
	reason native.FloorUnknownReason
	log    string
	topics []string
	lost   string
	unread string
	at     string
	places bool
}

func clockText(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.Format("02 15:04:05")
}

func lostText(lost []native.TransferLoss) string {
	text := ""
	for _, loss := range lost {
		text += clockText(loss.Since)
		if loss.OpenStart {
			text += " or earlier"
		}
	}
	return text
}

func (n *nativeSide) requireStart(t testing.TB, want begins) {
	t.Helper()
	start := n.start()
	if want.log == "" {
		want.log = "log-one"
	}
	if want.source == "" {
		want.source = native.StartSourceNewSide
	}
	if want.topics == nil {
		want.topics = []string{taken, followed}
	}
	got := begins{seq: start.Seq, source: start.Source, reason: start.Reason, log: start.Log, topics: start.Topics, lost: lostText(start.Lost), at: clockText(start.At)}
	if start.Back != nil {
		got.unread, got.places = clockText(start.Back.UnreadSince), start.Back.Places != nil
	}
	if !slices.Equal(got.topics, want.topics) {
		t.Errorf("the old side serves the topics %q, want %q", got.topics, want.topics)
	}
	got.topics, want.topics = nil, nil
	if gotText, wantText := got, want; gotText.seq != wantText.seq || gotText.source != wantText.source || gotText.reason != wantText.reason || gotText.log != wantText.log ||
		gotText.lost != wantText.lost || gotText.unread != wantText.unread || gotText.at != wantText.at || gotText.places != wantText.places {
		t.Errorf("the old side begins at\n%+v, want\n%+v", got, want)
	}
}

// TestWhereTheOldSideBegins takes a session back from each state of the native side.
func TestWhereTheOldSideBegins(t *testing.T) {
	t.Parallel()
	const waitingTopic = "notifications.github.example.other.pull.4"
	finishes := func(count int) func(n *nativeSide) { return func(n *nativeSide) { n.finished = count } }
	unstated := func(n *nativeSide) { n.entries, n.copies, n.finished = nil, nil, 0 }
	waited := func(finished int, direct ...uint64) func(n *nativeSide) {
		return func(n *nativeSide) {
			n.direct, n.copies, n.finished = direct, direct, finished
			n.mark = &sessionmove.Mark{LogID: logID, Seq: 450}
		}
	}
	dropsATopic := func(fanOutAt uint64, finished ...uint64) func(n *nativeSide) {
		return func(n *nativeSide) {
			n.copies, n.finished, n.mine, n.slice, n.look = finished, len(finished), append(finished, 700), fanOutAt, fanOutAt-5
			n.states(710, 1, taken)
		}
	}
	for _, tc := range []struct {
		name  string
		begun bool
		set   func(n *nativeSide)
		want  begins
	}{
		{name: "after the last message that it has finished", set: finishes(2), want: begins{seq: 610, unread: "02 09:12:22"}},
		{name: "where the native side began, with nothing finished", set: finishes(0), want: begins{seq: 480, unread: "02 09:10:12"}},
		{name: "where fan-out has looked twice, with nothing unread", set: finishes(4), want: begins{seq: 890}},
		{name: "where fan-out has looked twice, with a later message finished and the next unread", set: func(n *nativeSide) { n.finished, n.look = 3, 650 }, want: begins{seq: 650, unread: "02 09:13:02"}},
		{name: "at the mark, while fan-out is behind for it and a later message is finished", set: func(n *nativeSide) {
			n.copies, n.finished, n.mark, n.mine = []uint64{520, 610, 880, 885}, 3, &sessionmove.Mark{LogID: logID, Seq: 800, Stay: 1}, []uint64{520, 610, 850, 880, 885}
		}, want: begins{seq: 800, unread: "02 09:15:32"}},
		{name: "where fan-out has looked twice, before its mark", set: func(n *nativeSide) {
			n.finished, n.mark = 4, &sessionmove.Mark{LogID: logID, Seq: 895, Stay: 1}
		}, want: begins{seq: 890, unread: "02 09:17:02"}},
		{name: "with a mark that owes a gap", set: func(n *nativeSide) {
			n.copies, n.finished = []uint64{520, 610}, 2
			n.mark = &sessionmove.Mark{LogID: logID, Seq: 650, Stay: 1, OwesSince: morning.Add(-3 * time.Hour)}
		}, want: begins{seq: 650, unread: "02 09:13:02", lost: "02 07:02:11 or earlier"}},
		{name: "past a mark and a copy of an earlier stay", set: func(n *nativeSide) {
			n.copyStay, n.finished, n.mine = 7, 0, nil
			n.mark = &sessionmove.Mark{LogID: logID, Seq: 650, Stay: 7, OwesSince: morning.Add(-3 * time.Hour)}
		}, want: begins{seq: 890}},
		{name: "after it signed in over a handover", set: func(n *nativeSide) {
			n.handsOver(620)
			n.states(750, 1, taken)
			n.copies, n.finished = []uint64{520, 610, 880}, 1
		}, want: begins{seq: 750, unread: "02 09:14:42", topics: []string{taken}}},
		{name: "with topics that wait for a judgement", set: func(n *nativeSide) {
			n.last().List.Waiting = &listentry.Waiting{Since: morning.Add(-2 * time.Hour).UnixMilli(), Topics: []string{followed, waitingTopic}}
		}, want: begins{seq: 610, unread: "02 09:12:22", topics: []string{taken, followed, waitingTopic}, lost: "02 08:02:11"}},
		{name: "where the native side began, while fan-out has not reached its list", set: func(n *nativeSide) {
			n.copies, n.finished, n.slice, n.look, n.mine = nil, 0, 495, 490, []uint64{470, 485, 520}
		}, want: begins{seq: 480, unread: "02 09:10:12"}},
		{name: "where fan-out has looked twice, before the list that dropped a topic", set: dropsATopic(690), want: begins{seq: 685, unread: "02 09:13:37", topics: []string{taken}}},
		{name: "where fan-out has looked twice, before the list that dropped a topic, with all copies finished", set: dropsATopic(690, 520), want: begins{seq: 685, unread: "02 09:13:37", topics: []string{taken}}},
		{name: "where fan-out has looked twice, past the list that dropped a topic", set: dropsATopic(900, 520, 700), want: begins{seq: 895, topics: []string{taken}}},
		{name: "after another session replaced it, and the log keeps only the handover", set: func(n *nativeSide) {
			n.handsOver(620)
			n.entries = n.entries[1:]
		}, want: begins{seq: 901, source: native.StartSourceEnd}},
		{name: "after another session replaced it so long ago that the handover names no topics", set: func(n *nativeSide) {
			n.handsOver(620)
			n.entries = n.entries[1:]
			n.last().List.Topics = nil
		}, want: begins{seq: 901, source: native.StartSourceEnd, topics: []string{taken}}},
		{name: "begun on native, and replaced so long ago that the handover names no topics", begun: true, set: func(n *nativeSide) {
			n.handsOver(620)
			n.entries = n.entries[1:]
			n.last().List.Topics = nil
		}, want: begins{seq: 901, source: native.StartSourceEnd, topics: []string{}, lost: "02 09:12:31"}},
		{name: "without a list on this stay, and one of an earlier stay", set: func(n *nativeSide) {
			unstated(n)
			n.states(470, 0, followed)
		}, want: begins{seq: 480, source: native.StartSourceServer, topics: []string{taken}, at: "01 09:02:11"}},
		{name: "without a list on this stay, in a log that has lost its end since", set: func(n *nativeSide) {
			unstated(n)
			n.before, n.through, n.id, n.renamed = logID, 300, "log-one.b2", morning.Add(-20*time.Hour)
		}, want: begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownNoList, topics: []string{taken}}},
		{name: "without a list on this stay, in a log that had lost its end before", set: func(n *nativeSide) {
			unstated(n)
			n.before, n.through, n.id, n.renamed = logID, 300, "log-one.b2", morning.Add(-48*time.Hour)
		}, want: begins{seq: 480, source: native.StartSourceServer, topics: []string{taken}, at: "01 09:02:11"}},
		{name: "without a list on this stay, in another log than the move there", set: func(n *nativeSide) {
			unstated(n)
			n.logIsLost("log-two")
		}, want: begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownNoList, log: "log-two", topics: []string{taken}}},
		{name: "with lost mail of the move there that nobody has judged", set: func(n *nativeSide) {
			n.lostOnTheWayThere()
			n.lostOf = 1
		}, want: begins{seq: 610, unread: "02 09:12:22", lost: "28 10:02:11 or earlier"}},
		{name: "with lost mail of the move there that it has been told", set: (*nativeSide).lostOnTheWayThere, want: begins{seq: 610, unread: "02 09:12:22"}},
		{name: "without a list on this stay, with lost mail of the move there", set: func(n *nativeSide) {
			unstated(n)
			n.lostOnTheWayThere()
		}, want: begins{seq: 480, source: native.StartSourceServer, topics: []string{taken}, at: "01 09:02:11", lost: "28 10:02:11 or earlier"}},
		{name: "in numbers from before the log lost its end", set: func(n *nativeSide) {
			n.copies, n.finished, n.before, n.through = []uint64{520, 610}, 2, logID, 640
			n.mark = &sessionmove.Mark{LogID: logID, Seq: 650, Stay: 1}
			n.id, n.renamed = "log-one.b2", morning.Add(-time.Hour)
		}, want: begins{seq: 640, unread: "02 09:12:52"}},
		{name: "in a log that has lost its end since the move there", set: func(n *nativeSide) {
			n.copies, n.finished, n.before, n.through, n.id, n.renamed = []uint64{310, 520}, 0, logID, 300, "log-one.b2", morning.Add(-20*time.Hour)
		}, want: begins{seq: 300, unread: "02 09:07:12"}},
		{name: "begun on native", begun: true, set: finishes(2), want: begins{seq: 610, unread: "02 09:12:22"}},
		{name: "begun on native, with nothing finished", begun: true, set: finishes(0), want: begins{seq: 500, unread: "02 09:10:32"}},
		{name: "begun on native, with nothing finished before a long absence", begun: true, set: func(n *nativeSide) {
			n.finished, n.last().Count, n.mine = 0, 7, []uint64{470, 520}
		}, want: begins{seq: 0, unread: "28 10:02:11"}},
		{name: "begun on native, with a direct message from before its list that fan-out has not brought", begun: true, set: func(n *nativeSide) {
			waited(0, 470)(n)
			n.copies = nil
		}, want: begins{seq: 469, unread: "02 09:10:01"}},
		{name: "begun on native, with a direct message from before its list unread", begun: true, set: waited(0, 470, 520),
			want: begins{seq: 469, unread: "02 09:10:01"}},
		{name: "begun on native, with each direct message from before its list finished", begun: true, set: waited(1, 470), want: begins{seq: 500, unread: "02 09:10:32"}},
		{name: "begun on native, with the first of two direct messages from before its list finished", begun: true, set: waited(1, 470, 485),
			want: begins{seq: 484, unread: "02 09:10:16"}},
		{name: "begun on native, with such a message unread and signed in over a handover", begun: true, set: func(n *nativeSide) {
			waited(0, 470)(n)
			n.handsOver(620)
			n.states(750, 0, taken)
		}, want: begins{seq: 750, unread: "02 09:14:42", topics: []string{taken}}},
		{name: "where the move there began, with an older direct message", set: func(n *nativeSide) { n.finished, n.direct = 0, []uint64{470} },
			want: begins{seq: 480, unread: "02 09:10:12"}},
		{name: "begun on native, and it has stated no list", begun: true, set: unstated, want: begins{seq: 99, source: native.StartSourceNone, reason: native.FloorUnknownNoList, topics: []string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := onNative(t)
			if tc.begun {
				n = begunOnNative(t)
			}
			tc.set(n)
			out := n.goBack()
			if out.Code != sessionmove.ExitDone {
				t.Fatalf("the move ended with %d and\n%s%s", out.Code, out.progress, out.Text)
			}
			n.requireStart(t, tc.want)
			n.requireNoMailLost()
			if n.ends != 1 && n.last() != nil {
				t.Errorf("the read service wrote %d ends", n.ends)
			}
		})
	}
}

func (n *nativeSide) lostOnTheWayThere() {
	record := n.record()
	record.Change.Start.Lost = []native.TransferLoss{
		{Since: morning.Add(-48 * time.Hour), AccessFacts: []byte(`{"project":"ALPHA"}`)},
		{Since: morning.Add(-24 * time.Hour), OpenStart: true},
	}
	n.store(record)
}

// TestNoMailIsPassedOverBetweenTwoReads lets fan-out act right before each read of its stores.
func TestNoMailIsPassedOverBetweenTwoReads(t *testing.T) {
	t.Parallel()
	behindFor := func(n *nativeSide, seq uint64) { n.mark = &sessionmove.Mark{LogID: logID, Seq: seq - 1, Stay: 1} }
	for _, tc := range []struct {
		name string
		set  func(n *nativeSide)
		acts func(n *nativeSide)
	}{
		{name: "it copies a message", acts: func(n *nativeSide) { n.copies = append(n.copies, n.fanOutPasses()) }},
		{name: "it has no room for a message", acts: func(n *nativeSide) { behindFor(n, n.fanOutPasses()) }},
		{name: "it copies a message that it had no room for", set: func(n *nativeSide) { behindFor(n, n.fanOutPasses()) }, acts: func(n *nativeSide) {
			n.copies, n.mark = append(n.copies, n.slice), nil
		}},
	} {
		for _, read := range []string{"read the log", "read the places", "read the mark", "read the row", "read the session's record", "read the list"} {
			n := onNative(t)
			n.finished = 4
			if tc.set != nil {
				tc.set(n)
			}
			n.on(n.step(native.TransferStepRead), func() { n.world.before(read, func() { tc.acts(n) }) })
			if out := n.goBack(); out.Code != sessionmove.ExitDone {
				t.Fatalf("%s before the run can %s: the move ended with %d and\n%s", tc.name, read, out.Code, out.Text)
			}
			if missed := n.unfinished(n.start().Seq); len(missed) > 0 {
				t.Errorf("%s before the run can %s: the old side starts after %d, and nobody has handled %v", tc.name, read, n.start().Seq, missed)
			}
		}
	}
}

func TestAnAgentWhoseListHasLeftTheLogIsToldToCheckItsTopics(t *testing.T) {
	t.Parallel()
	const says = "  topics: nobody knows any longer which it followed last, so the agent is told to check its topics\n"
	away := onNative(t)
	away.entries, away.copies, away.finished, away.first = nil, nil, 0, 550
	out := away.goBack()
	away.requireStart(t, begins{seq: 549, source: native.StartSourceNone, reason: native.FloorUnknownNoList, topics: []string{taken}})
	if out.Code != sessionmove.ExitDone || !strings.Contains(out.Text, says) {
		t.Errorf("the log has dropped the start of the stay, and the move ended with %d and\n%s", out.Code, out.Text)
	}

	silent := onNative(t)
	silent.entries, silent.copies, silent.finished = nil, nil, 0
	out = silent.goBack()
	silent.requireStart(t, begins{seq: stayStart, source: native.StartSourceServer, topics: []string{taken}, at: "01 09:02:11"})
	if out.Code != sessionmove.ExitDone || strings.Contains(out.Text, "topics: ") {
		t.Errorf("the log holds all since the start of the stay, and the move ended with %d and\n%s", out.Code, out.Text)
	}
}
