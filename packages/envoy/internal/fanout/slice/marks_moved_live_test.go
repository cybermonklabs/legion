//go:build natslive && unix

package slice

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) untilUnmarked(session string) {
	r.t.Helper()
	testwait.Until(r.t, "the mark to end", func() (bool, bool) {
		stands := r.hasMark(session)
		return stands, !stands
	})
}

func (r *rig) wantEntries(session string, want ...any) {
	r.t.Helper()
	var texts []string
	for _, entry := range want {
		texts = append(texts, fmt.Sprint(entry))
	}
	if got := r.entriesOf(session); !slices.Equal(got, texts) {
		r.t.Fatalf("the mailbox holds %v, want %v", got, texts)
	}
}

func TestMailThatWaitedForANewSessionIsCopiedWhereItsRightsAreUnreadableFirst(t *testing.T) {
	for _, beforeNewest := range []bool{false, true} {
		t.Run("before_its_mailbox_is_read_"+strconv.FormatBool(beforeNewest), func(t *testing.T) {
			rig := newRig(t)
			session := rig.name(0)
			waited := rig.mail(session, "waited before the first list")
			var private atomic.Pointer[visible.PrivateList]
			private.Store(&visible.PrivateList{State: visible.ListUnread})
			run := rig.served(rig.take("first"), withPrivateList(func() visible.PrivateList { return *private.Load() }))
			run.readable = func() bool { return private.Load().State == visible.ListWhole }
			reached, release := make(chan string, 64), make(chan struct{})
			goOn := sync.OnceFunc(func() { close(release) })
			defer goOn()
			if beforeNewest {
				run.holds.beforeNewest = func(name string) {
					reached <- name
					<-release
				}
			} else {
				run.holds.afterCount = func(name string) { reached <- name }
			}
			run.begin()
			rig.listWith(session, rightsOf{context: fanouttest.FixtureContext(session), projects: []string{"ACME"}})
			testwait.Receive(t, "the session's start", reached)
			rig.issueEvent("BETA")
			rig.markOf(session)
			goOn()
			private.Store(&visible.PrivateList{State: visible.ListWhole, Projects: []string{"BETA"}})
			last := rig.mail(session, "after the rights")
			rig.untilCopied(session, last)
			rig.untilUnmarked(session)
			rig.wantEntries(session, waited, last)
		})
	}
}

func TestAMarkThatANewOwnerLowersStillOwesOnlyWhatItsListCounts(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run("moved_"+strconv.FormatBool(moved), func(t *testing.T) {
			rig := newRig(t)
			session := rig.name(0)
			rig.mail(rig.foreign(), "before")
			left := rig.mail(rig.foreign(), "where the session left")
			one, two := rig.mail(session, "owed one"), rig.mail(session, "owed two")
			log := rig.toldLog()
			log.leads("a", 30*time.Second, nil)
			first := log.begin(log.take("first"))
			var list uint64
			if moved {
				list = rig.moved(session, 1, look.Known{LogID: rig.logID, Seq: left})
			} else {
				list = rig.list(session)
			}
			rig.passed(list)
			first.stop()
			rig.markOf(session)
			log.leads("a", settled, nil)
			second := rig.served(log.take("second"), func(_ *Config, d *Dependencies) { d.Look = log.look(rig.stores) })
			asked := make(chan struct{})
			second.asked = sync.OnceFunc(func() { close(asked) })
			defer second.asked()
			second.holds.beforeLog = func(uint64) { <-asked }
			second.begin()
			last := rig.mail(session, "after the takeover")
			rig.untilCopied(session, last)
			rig.untilUnmarked(session)
			rig.wantEntries(session, one, two, last)
		})
	}
}

type endsHeld struct {
	State
	release chan struct{}
}

func (h endsHeld) EndBehind(ctx context.Context, slice int, session string, owner state.Owner) (state.Answer, error) {
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return h.State.EndBehind(ctx, slice, session, owner)
}

func TestAServedMarkStandsWhileTheMailThatWaitedIsCounted(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(0)
	waiting := rig.name(0)
	waited := rig.mail(waiting, "waited before the first list")
	rig.listWith(waiting, rightsOf{context: fanouttest.FixtureContext(waiting), projects: []string{"ACME"}})
	hidden := rig.issueEvent("BETA")
	mark := rig.owedMark(waiting, hidden)
	mark.Reason = native.FanoutBehindRightsNotReadable
	rig.standsBehind(waiting, mark)
	ends := endsHeld{release: make(chan struct{})}
	run := rig.served(rig.take("second"), func(cfg *Config, d *Dependencies) {
		byProjects(cfg, d)
		ends.State = d.State
		d.State = ends
	})
	counted, goOn := make(chan string, 8), make(chan struct{})
	run.holds.afterCount = func(name string) {
		counted <- name
		<-goOn
	}
	run.begin()
	testwait.Receive(t, "the waiting mail to be counted", counted)
	run.untilSession(waiting, "the pass to have read all that the mark owes", func(s *session) bool { return s.behind != nil && s.behind.joined })
	close(goOn)
	run.untilSession(waiting, "the mark of the waiting mail", func(s *session) bool { return s.behind != nil && s.behind.mark.NewSession != nil })
	close(ends.release)
	last := rig.mail(waiting, "after the takeover")
	rig.untilCopied(waiting, last)
	rig.untilUnmarked(waiting)
	rig.wantEntries(waiting, waited, last)
}

func (r *rig) servedPastEnded(start Start) *served {
	r.t.Helper()
	s := r.served(start, func(_ *Config, d *Dependencies) {
		leader := look.NewStreamLeader(r.js, bus.Stream)
		d.Look = look.NewLog(leader, settledLeader{leader}, look.Config{
			Judge: look.Judge{Ended: time.Nanosecond, Kept: 72 * time.Hour}, Loss: r.stores.Log.Now.Loss, SignPause: 20 * time.Millisecond,
		})
	})
	s.pass = oldlog.New(oldlog.Config{Slice: r.slice, LogID: r.logID, HubBlocks: 1e6, RetryEvery: 20 * time.Millisecond}, oldlog.Dependencies{
		Open: func(ctx context.Context, from uint64) (oldlog.Reader, error) {
			return logread.Open(ctx, r.js, bus.Stream, from)
		},
		StoredAt: func(ctx context.Context, seq uint64) (time.Time, error) {
			return logread.StoredAt(ctx, r.js, bus.Stream, seq)
		},
		Lists: s.d.Lists, Visible: s.d.Visible, Routing: s.d.Routing, History: oldlog.NewWalker(rigStores{r}),
		Own: s.OwnMail(), Slice: s.Runner, RightsReadable: func() bool { return true }, Lost: s.Lost,
	})
	return s
}

func TestAMarkMovedPastEndedMailFollowsTheListThatCountsThere(t *testing.T) {
	const other = topic + "-other"
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	rig.list(session, topic)
	owed := rig.publish(topic, "owed under the old list")
	mark := rig.owedMark(session, owed)
	rig.list(session, other)
	rig.mail(rig.foreign(), "between")
	follows := rig.publish(other, "for the new list")
	stale := rig.publish(topic, "no longer followed")
	rig.putPlace(rig.placeAt(stale))
	rig.standsBehind(session, mark)
	start := rig.take("second")
	rig.endLogBelow(follows)
	second := rig.servedPastEnded(start)
	second.begin()
	last := rig.publish(other, "after the takeover")
	rig.untilCopied(session, last)
	rig.untilUnmarked(session)
	if got := sourcesOf(rig.copies(session)); !slices.Contains(got, follows) || slices.Contains(got, stale) || slices.Contains(got, owed) {
		t.Fatalf("the copies are of messages %v, want message %d, which the list in force follows, and neither %d, which it no longer follows, nor %d, which has ended", got, follows, stale, owed)
	}
}

func TestAMarkMovedPastTheEndOfItsListGoesOnWithThatListUntilTheNextOne(t *testing.T) {
	const left, taken = topic + "-left", topic + "-taken"
	for _, c := range []struct {
		name            string
		changed, stands bool
	}{
		{"the_next_list_names_none_before_it", false, false},
		{"the_next_list_names_one_that_has_ended", true, false},
		{"the_next_list_names_one_that_stands", false, true},
		{"the_next_list_names_one_that_was_written_again", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			rig.servedOnce(1)
			session := rig.name(0)
			served := sourcesOf(rig.copies(session))[0]
			rig.list(session, left)
			mark := rig.owedMark(session, rig.mail(session, "ends before its turn"))
			again := nats.Header{}
			if c.changed {
				again.Set(firstSeqHeader, jsonNumber(rig.list(session, taken)))
			}
			want := []uint64{rig.mail(session, "one"), rig.publish(left, "by the mark's list")}
			stands := want[0]
			rig.publish(taken, "the mark's list does not follow it")
			want = append(want, rig.mail(session, "two"))
			if c.stands {
				rig.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: []string{taken}, Change: 1}, again)
				want = append(want, rig.publish(taken, "by the list that stands"))
			} else if !c.changed {
				rig.writes[session] = 0
			}
			next := rig.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: []string{taken}, Change: 1}, nats.Header{fanouttest.FixtureListWriteHeader: {writeID(9)}})
			row, _ := rig.row(session)
			state.ApplyList(&row, native.FanoutListEntry{LogSeq: next, WriteID: writeID(9), FirstSeq: next, StoredAt: rig.logTime(next), LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID})
			rig.put(rig.rowKey(session), row)
			want = append(want, rig.publish(taken, "by the next list"))
			rig.putPlace(rig.placeAt(want[len(want)-1]))
			rig.standsBehind(session, mark)
			start := rig.take("second")
			rig.endLogBelow(stands)
			rig.keeping.Lock()
			rig.stored = slices.DeleteFunc(rig.stored, func(list StoredList) bool { return list.Entry.Seq < stands })
			rig.keeping.Unlock()
			rig.servedPastEnded(start).begin()
			want = append(want, rig.publish(taken, "after the takeover"))
			rig.untilCopied(session, want[len(want)-1])
			rig.untilUnmarked(session)
			entries := []any{served, native.FanoutGapStoodStill}
			for i, seq := range want {
				if i == 3 && (c.changed || !c.stands) {
					entries = append(entries, native.FanoutGapListChainBroken)
				}
				entries = append(entries, seq)
			}
			rig.wantEntries(session, entries...)
		})
	}
}

func TestAMarkEndsWhereTheRowAndTheListsChainAreLostTogether(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.servedOnce(1)
	owed := rig.mail(session, "owed")
	mark := rig.owedMark(session, owed)
	rig.loseList(session)
	broken := rig.list(session)
	rig.putPlace(rig.placeAt(broken))
	rig.standsBehind(session, mark)
	rig.forgetRow(session)
	second := rig.served(rig.take("second"), nil)
	passes := make(chan struct{})
	second.holds.beforeNewest = func(string) { <-passes }
	second.begin()
	testwait.Until(t, "the pass to hand over the owed mail", func() (int64, bool) {
		n := second.pass.Values().Passes
		return int64(n), n > 0
	})
	close(passes)
	last := rig.mail(session, "after the takeover")
	rig.untilCopied(session, last)
	rig.untilUnmarked(session)
	if reasons := reasonsOf(t, rig, session); !slices.Equal(reasons, []string{native.FanoutGapRowLost}) {
		t.Fatalf("the session has the gaps %v, want one for its lost row", reasons)
	}
}

func TestALostRowIsToldWhereTheMailboxRefusesItsGapFirst(t *testing.T) {
	for _, stops := range []bool{false, true} {
		t.Run("the_owner_stops_"+strconv.FormatBool(stops), func(t *testing.T) {
			rig := newRig(t)
			session := rig.name(0)
			rig.servedOnce(1)
			rig.forgetRow(session)
			rig.capMailboxes(1)
			run := rig.served(rig.take("second"), nil)
			run.begin()
			rig.passed(rig.list(session))
			testwait.Until(t, "the row to stand again", func() (native.FanoutRow, bool) {
				row, _ := rig.row(session)
				return row, row.List != nil
			})
			if stops {
				run.stop()
			}
			rig.capMailboxes(-1)
			if stops {
				run = rig.served(rig.take("third"), nil)
				run.begin()
			}
			rig.untilCopied(session, rig.mail(session, "after the room came"))
			if reasons := reasonsOf(t, rig, session); len(reasons) != 1 || reasons[0] != native.FanoutGapRowLost && reasons[0] != native.FanoutGapStoodStill {
				t.Fatalf("the session has the gaps %v, want one that tells it to look again", reasons)
			}
		})
	}
}

// After two recoveries the present log does not name the one of a mark. No log of use still starts at message 1.
func TestAMarkOfAnUnknownLogGoesOnAtTheFirstMessageThatStands(t *testing.T) {
	r := newRig(t)
	for range 3 {
		r.mail(r.foreign(), "has ended")
	}
	run := r.served(r.take("first"), nil)
	run.begin()
	told, holds := r.name(0), r.name(1)
	first := r.list(told)
	r.list(holds)
	want := map[string][]string{}
	for _, session := range []string{told, holds} {
		had := r.mail(session, "had")
		r.untilCopied(session, had)
		want[session] = []string{jsonNumber(had)}
	}
	r.passed(r.mail(r.foreign(), "later"))
	run.stop()
	for _, session := range []string{told, holds} {
		waits := r.mail(session, "waits")
		mark := r.owedMark(session, waits)
		mark.LogID = look.Identity{Stream: "before", Loss: "before"}.String()
		mark.ListLogID = mark.LogID
		if session == holds {
			mark.LogAt = r.storedAt(bus.Stream, waits).UnixNano()
		} else {
			want[session] = append(want[session], native.FanoutGapStoodStill)
		}
		r.standsBehind(session, mark)
		want[session] = append(want[session], jsonNumber(waits))
	}
	r.endLogBelow(first)

	r.served(r.take("second"), nil).begin()
	for _, session := range []string{told, holds} {
		last := r.mail(session, "after the takeover")
		r.untilCopied(session, last)
		if got := r.entriesOf(session); !slices.Equal(got, append(want[session], jsonNumber(last))) {
			t.Errorf("the mailbox of %s holds %v, want %v and then %d: a gap only where the mark does not show that the log holds all since", session, got, want[session], last)
		}
	}
}
