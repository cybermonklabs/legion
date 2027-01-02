//go:build natslive && unix

package slice

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type lostMark struct {
	State
	refused, lost atomic.Bool
}

func (l *lostMark) WriteBehind(ctx context.Context, slice int, session string, mark native.FanoutBehind, owner state.Owner) (state.Answer, error) {
	if l.refused.CompareAndSwap(false, true) {
		return state.Answer{Outcome: state.Unknown}, state.ErrFormRefused
	}
	answer, err := l.State.WriteBehind(ctx, slice, session, mark, owner)
	if err == nil && l.lost.CompareAndSwap(false, true) {
		return state.Answer{Outcome: state.Unknown}, nats.ErrTimeout
	}
	return answer, err
}

func (w watched) writesUntil(done func(key string, msg *nats.Msg) bool) []string {
	w.r.t.Helper()
	var keys []string
	for {
		msg := w.message()
		key := strings.TrimPrefix(msg.Subject, "$KV."+native.FanoutBucket+".")
		last := done(key, msg)
		if kind, _, _ := strings.Cut(key, "."); kind != "newest" && kind != "place" || last {
			keys = append(keys, kind)
		}
		if last {
			return keys
		}
	}
}

func TestASessionWithoutAnAnswerIsBehindAloneUntilItsOwedMailIsStored(t *testing.T) {
	rig := newRig(t)
	silent, other := rig.name(0), rig.name(1)
	list := rig.list(silent, "notifications.team.build")
	rig.list(other, "notifications.team.build")
	relay := testnats.StartUnansweredRelayOn(t, rig.cluster.URLs()[0], rig.mailbox(silent))
	conn := testnats.Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	const window = 4
	var marks <-chan marked
	run := rig.runner(rig.start("first"), func(cfg *Config, d *Dependencies) {
		cfg.Window = window
		d.Writer = rig.writer(conn, copywrite.Config{RequestTimeout: 100 * time.Millisecond})
		d.State = &lostMark{State: d.State}
		marks = tellMarks(d)
	})
	run.begin()
	before := rig.mail(silent, "before")
	rig.passed(before)

	writes := rig.watch(">")
	relay.Arm(1 << 20)
	owed := rig.mail(silent, "owed")
	for i := range window - 1 {
		rig.mail(rig.foreign(), fmt.Sprintf("fills the window %d", i))
	}
	order := writes.writesUntil(func(key string, msg *nats.Msg) bool {
		place, err := native.DecodeFanoutPlace(msg.Data)
		return strings.HasPrefix(key, "place.") && err == nil && place.LogSeq >= owed
	})
	if want := []string{"behind", "owner", "behind", "place"}; !slices.Equal(order, want) {
		t.Fatalf("the slice wrote %v until its place passed the owed message, want its mark, the claim anew for the lost answer, the mark again and only then the place", order)
	}
	if got := run.Counts().FormsRefused; got != 1 {
		t.Errorf("the slice counts %d refused forms after its first try of the mark, want 1", got)
	}
	if got, want := run.Counts().SetAside, map[string]int64{"window_full": 1}; !maps.Equal(got, want) {
		t.Errorf("the slice counts %v sessions set aside, want %v", got, want)
	}
	first := testwait.Receive(t, "the mark to reach the old-log pass", marks)
	stored, _, err := rig.states.ReadBehind(rig.ctx, rig.slice, silent)
	if err != nil || !reflect.DeepEqual(stored, first.mark) || first.session != silent {
		t.Fatalf("the pass heard of %+v for %s, stored is %+v (%v)", first.mark, first.session, stored, err)
	}
	if stored.LogSeq != owed || stored.LogID != rig.logID || stored.ListLogSeq != list || stored.ListLogID != rig.logID || stored.ListWriteID != writeID(1) || stored.ListCountFrom != list || stored.Change != 1 || stored.Reason != native.FanoutBehindCopiesInLine {
		t.Fatalf("the mark is %+v, want message %d owed by list entry %d", stored, owed, list)
	}
	at, behindNow, err := run.Standing(rig.ctx)
	if want := map[string]native.FanoutBehind{silent: stored}; err != nil || at < owed || !reflect.DeepEqual(behindNow, want) {
		t.Fatalf("the slice says that its prefix ends at %d with the marks %+v (%v), want at least %d and %+v", at, behindNow, err, owed, want)
	}
	both := rig.publish("notifications.team.build", "both")
	rig.passed(both)
	if got := sourcesOf(rig.copies(other)); !slices.Equal(got, []uint64{both}) {
		t.Fatalf("the other session has copies of %v, want %v", got, []uint64{both})
	}
	got := rig.copies(silent)
	place := testwait.Until(t, "the mailbox place to reach the copy before the unanswered one", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.MailboxSeq >= got[0].seq
	})
	if !slices.Equal(sourcesOf(got), []uint64{before}) || place.MailboxSeq != got[0].seq {
		t.Fatalf("a session that is behind has copies of %v and the mailbox place is %d: want its later mail owed, and the place below the unanswered copy at %d", sourcesOf(got), place.MailboxSeq, got[0].seq)
	}

	behind := rig.mail(silent, "while behind")
	rig.passed(behind)
	rig.giveOwed(run, first)
	relay.Arm(0)
	live := rig.mail(silent, "live again")
	named := uint64(0)
	writes.writesUntil(func(key string, msg *nats.Msg) bool {
		if row, err := native.DecodeFanoutRow(msg.Data); err == nil && key == rig.rowKey(silent) {
			named = max(named, row.LogSeq)
		}
		return strings.HasPrefix(key, "behind.") && len(msg.Data) == 0
	})
	if named < behind {
		t.Fatalf("the mark ended with the row at message %d, before the row of the last owed message %d", named, behind)
	}
	testwait.Until(t, "the mark to be gone", func() (bool, bool) {
		has := rig.hasMark(silent)
		return has, !has
	})
	testwait.Until(t, "the slice to name no mark", func() (map[string]native.FanoutBehind, bool) {
		_, behindNow, err := run.Standing(rig.ctx)
		return behindNow, err == nil && len(behindNow) == 0
	})
	rig.passed(live)
	if got, want := sourcesOf(rig.copies(silent)), []uint64{before, owed, both, behind, live}; !slices.Equal(got, want) {
		t.Fatalf("the session has copies of %v, want %v once each in order", got, want)
	}
}

func TestAFullStoreMarksTheSessionsWithMailAndStopsNoSlice(t *testing.T) {
	rig := newRig(t)
	a, b, idle := rig.name(0), rig.name(1), rig.name(2)
	for _, session := range []string{a, b, idle} {
		rig.list(session)
	}
	var marks <-chan marked
	const retry = 200 * time.Millisecond
	run := rig.runner(rig.start("first"), func(cfg *Config, d *Dependencies) {
		cfg.RetryEvery = retry
		d.Writer = rig.writer(rig.conn, copywrite.Config{RequestTimeout: 200 * time.Millisecond})
		marks = tellMarks(d)
	})
	run.begin()
	first := rig.mail(a, "first")
	rig.passed(first)
	rig.capMailboxes(1)
	owed := map[string]uint64{a: rig.mail(a, "owed to a"), b: rig.mail(b, "owed to b")}
	var heard []marked
	for range owed {
		m := testwait.Receive(t, "a mark for each session with mail", marks)
		if m.mark.LogSeq != owed[m.session] || m.mark.Reason != native.FanoutBehindMailboxRefuses {
			t.Fatalf("%s is marked with %+v, want message %d owed because the store refuses", m.session, m.mark, owed[m.session])
		}
		heard = append(heard, m)
	}
	renewed := rig.list(idle)
	if place := rig.passed(renewed); place.Stopped != nil || rig.hasMark(idle) {
		t.Fatalf("a full store stopped the slice (%+v) or marked a session without mail (%t)", place.Stopped, rig.hasMark(idle))
	}
	tries := rig.watchMail(heard[0].session)
	rig.giveOwed(run, heard[0])
	tries.next()
	refused := time.Now()
	for range 2 {
		heard[0] = testwait.Receive(t, "the refused session's next turn", marks)
		rig.giveOwed(run, heard[0])
		tries.next()
	}
	if spent := time.Since(refused); spent < 2*retry-retry/2 {
		t.Fatalf("a full store was asked for the same copy twice more within %v, want a wait of %v before each", spent, retry)
	}
	heard[0] = testwait.Receive(t, "the refused session's next turn", marks)
	rig.capMailboxes(-1)
	for _, m := range heard {
		rig.giveOwed(run, m)
	}
	testwait.Until(t, "both marks to end", func() (int64, bool) {
		ended := run.Counts().MarksEnded
		return ended, ended == 2
	})
	if got, want := run.Counts().SetAside, map[string]int64{"mailbox_refuses": 2}; !maps.Equal(got, want) {
		t.Errorf("the slice counts %v sessions set aside, want %v", got, want)
	}
	for session, want := range map[string][]uint64{a: {first, owed[a]}, b: {owed[b]}} {
		if got := sourcesOf(rig.copies(session)); !slices.Equal(got, want) {
			t.Fatalf("%s has copies of %v after room came, want %v once each in order", session, got, want)
		}
	}
	rig.capMailboxes(1)
	rig.mail(heard[0].session, "owed once more")
	if again := testwait.Receive(t, "the mark of the session that falls behind once more", marks); again.session != heard[0].session || again.turn <= heard[0].turn {
		t.Errorf("the next mark is turn %d of %s, want a later one than turn %d of %s, since the pass takes no earlier turn", again.turn, again.session, heard[0].turn, heard[0].session)
	}
}

type unreadableRights struct {
	route.Visibility
	session string
}

func (v unreadableRights) Judge(j route.Judgement) visible.Verdict {
	if j.Session == v.session {
		return visible.Verdict{Answer: visible.NotNow}
	}
	return v.Visibility.Judge(j)
}

func TestASliceThatStartsFarBehindSetsNobodyAsideWhileTheStoreAnswers(t *testing.T) {
	const window, sessions = 16, 50
	rig := newRig(t)
	rig.servedOnce(sessions)
	var mail []uint64
	for n := range sessions {
		mail = append(mail, rig.mail(rig.name(n), "while nobody serves the slice"))
	}
	run := rig.served(rig.take("second"), func(cfg *Config, _ *Dependencies) { cfg.Window, cfg.FullFor = window, time.Minute })
	release := make(chan struct{})
	var releasing sync.Once
	defer releasing.Do(func() { close(release) })
	run.holds.afterCopy = func(string, uint64) { <-release }
	run.begin()
	run.reads(mail[window-1])
	run.inCore(func() {})
	releasing.Do(func() { close(release) })
	for n, seq := range mail {
		rig.untilCopied(rig.name(n), seq)
	}
	if aside := run.Counts().SetAside; len(aside) != 0 {
		t.Errorf("a slice that starts %d messages behind, and reads %d ahead, set sessions aside: %v", sessions, window, aside)
	}
}

func TestAFullLookAheadSetsASessionAsideOnlyOnceItsPlaceStoodStill(t *testing.T) {
	const window = 4
	rig := newRig(t)
	slow, silent, other := rig.name(0), rig.name(1), rig.name(2)
	for _, session := range []string{slow, silent, other} {
		rig.list(session)
	}
	var marks <-chan marked
	run := rig.runner(rig.start("first"), func(cfg *Config, d *Dependencies) {
		cfg.Window, cfg.FullFor = window, 5*time.Minute
		marks = tellMarks(d)
	})
	var clocks twoClocks
	run.core.clock = clocks.now
	answers := map[string]chan struct{}{slow: make(chan struct{}), silent: make(chan struct{})}
	defer close(answers[silent])
	run.holds.afterCopy = func(session string, _ uint64) {
		if answer := answers[session]; answer != nil {
			<-answer
		}
	}
	run.begin()
	full := func(last uint64) {
		t.Helper()
		run.reads(last)
		run.inCore(func() {})
	}
	passes := func(minutes int) {
		t.Helper()
		clocks.run.Add(int64(time.Duration(minutes) * time.Minute))
		run.inCore(func() {})
		run.inCore(func() {})
	}
	late, owed := rig.mail(slow, "answered late"), rig.mail(silent, "never answered")
	rig.mail(other, "above both")
	full(rig.mail(other, "fills the look-ahead"))
	passes(4)
	close(answers[slow])
	rig.passed(late)
	last := rig.mail(other, "fills it again")
	full(last)
	passes(4)
	if aside := run.Counts().SetAside; len(aside) != 0 {
		t.Fatalf("4 minutes after the slice's place moved, with 5 to wait, it set sessions aside: %v", aside)
	}
	passes(2)
	if m := testwait.Receive(t, "the silent session to be marked", marks); m.session != silent || m.mark.LogSeq != owed {
		t.Fatalf("%s is marked with %+v, want %s at message %d", m.session, m.mark, silent, owed)
	}
	rig.passed(last)
	if got, want := run.Counts().SetAside, map[string]int64{"window_full": 1}; !maps.Equal(got, want) {
		t.Errorf("the slice set aside %v, want %v", got, want)
	}
}

func TestASlowCopyHoldsTheSliceOnlyUpToItsLookAhead(t *testing.T) {
	rig := newRig(t)
	slow, other, unreadable := rig.name(0), rig.name(1), rig.name(2)
	for _, session := range []string{slow, other, unreadable} {
		rig.list(session)
	}
	const window = 8
	var marks <-chan marked
	run := rig.runner(rig.start("first"), func(cfg *Config, d *Dependencies) {
		cfg.Window = window
		d.Visible = unreadableRights{d.Visible, unreadable}
		marks = tellMarks(d)
	})
	release := make(chan struct{})
	var releasing sync.Once
	defer releasing.Do(func() { close(release) })
	run.holds.afterCopy = func(session string, _ uint64) {
		if session == slow {
			<-release
		}
	}
	run.begin()
	hidden := rig.mail(unreadable, "hidden")
	if m := testwait.Receive(t, "the session without readable rights to be marked", marks); m.session != unreadable || m.mark.LogSeq != hidden || m.mark.Reason != native.FanoutBehindRightsNotReadable {
		t.Fatalf("%s is marked with %+v, want %s at message %d for its rights", m.session, m.mark, unreadable, hidden)
	}
	rig.passed(hidden)
	late := rig.mail(slow, "late")
	var last uint64
	for i := range window - 2 {
		last = rig.mail(other, fmt.Sprintf("in the window %d", i))
	}
	testwait.Until(t, "the window to be copied", func() (int, bool) {
		copies := len(rig.copies(other))
		return copies, copies == window-2
	})
	place := testwait.Until(t, "the place to reach the slow copy", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.LogSeq >= late-1
	})
	if place.LogSeq != late-1 || rig.hasMark(slow) {
		t.Fatalf("inside the look-ahead the place is %d and the slow session is marked %t, want %d and no mark", place.LogSeq, rig.hasMark(slow), late-1)
	}
	last = rig.mail(other, "fills the window")
	m := testwait.Receive(t, "the slow session to be marked", marks)
	if m.session != slow || m.mark.LogSeq != late || m.mark.Reason != native.FanoutBehindCopiesInLine {
		t.Fatalf("%s is marked with %+v, want %s at message %d for a copy in line", m.session, m.mark, slow, late)
	}
	rig.passed(last)
	releasing.Do(func() { close(release) })
	rig.giveOwed(run, m)
	testwait.Until(t, "the slow session's mark to end", func() (bool, bool) {
		has := rig.hasMark(slow)
		return has, !has
	})
	if got := sourcesOf(rig.copies(slow)); !slices.Equal(got, []uint64{late}) {
		t.Fatalf("the slow session has copies of %v, want %v once", got, []uint64{late})
	}
}
