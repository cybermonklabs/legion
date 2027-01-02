package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type savedRun struct {
	*followRun
	disk  followRecord
	waits []followChange
	gaps  []string
	told  []string
}

func runsOver(t *testing.T, saved followRecord, waits ...followChange) *savedRun {
	t.Helper()
	r := &savedRun{followRun: &followRun{T: t, now: boxStart}, disk: saved, waits: waits}
	r.starts()
	return r
}

func (r *savedRun) starts() {
	r.f = newFollows(me, followSearchLimits(), false, r.disk, slices.Clone(r.waits))
	r.f.connect(true, r.now)
}

func (r *savedRun) agent(topic string, ends, wasFollowed bool) string {
	number := r.f.wishes(topic, ends, wasFollowed, r.now)
	r.waits = append(r.waits, followChange{topic: topic, ends: ends, number: number, since: r.now, wasFollowed: wasFollowed})
	return fmt.Sprintf("%s %s #%d", map[bool]string{false: "followed", true: "ended"}[ends], shortTopics(topic), number)
}

func (r *savedRun) hostSaves(changes ...followChange) {
	for _, c := range changes {
		if !slices.ContainsFunc(r.waits, func(had followChange) bool { return had.topic == c.topic }) {
			r.waits = append(r.waits, c)
		}
	}
}

func (r *savedRun) keeps() {
	r.Helper()
	if !r.f.given {
		r.Fatal("the host has nothing to save")
	}
	n := r.f.news[0]
	r.disk.wasAsked = (r.disk.wasAsked || n.listWasAsked) && !n.listAskIsOver
	if n.list != nil {
		r.disk.followed = *n.list
	}
	if n.gone {
		r.disk.topics, r.disk.leaves = nil, nil
	}
	if n.gap != nil {
		r.gaps = append(r.gaps, n.gap.GapID)
	}
	r.hostSaves(n.changes...)
	r.waits = slices.DeleteFunc(r.waits, func(c followChange) bool {
		return slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.number == c.number })
	})
	for i, c := range r.waits {
		r.waits[i].wasFollowed = c.wasFollowed && n.takenOn[c.topic] == ""
	}
	for _, t := range slices.Sorted(maps.Keys(n.takenOn)) {
		r.told = append(r.told, "on "+shortTopics(t)+" "+n.takenOn[t])
	}
	for _, t := range slices.Sorted(maps.Keys(n.takenOff)) {
		r.told = append(r.told, "off "+shortTopics(t)+" "+n.takenOff[t])
	}
	for _, a := range n.answered {
		if a.refused != nil {
			r.told = append(r.told, a.refused.Reason+" "+shortTopics(a.topic))
		}
	}
	r.f.isSaved(n.number, r.now)
}

func (r *savedRun) names(changes ...followChange) {
	r.hostSaves(changes...)
	r.f.hostList(slices.DeleteFunc(slices.Clone(r.waits), func(c followChange) bool { return c.ends }), true, r.now)
}

func (r *savedRun) comesBack(unanswered ...followChange) {
	r.f.disconnect()
	r.waits = unanswered
	r.starts()
}

func (r *savedRun) hasTold(want ...string) {
	r.Helper()
	if !slices.Equal(r.told, want) {
		r.Fatalf("the host has told %q, want %q", r.told, want)
	}
}

func (r *followRun) goesOn(base native.SessionListBase) {
	r.Helper()
	if sent := r.f.sent.base; sent == nil || *sent != base {
		r.Fatalf("the list goes on %+v, want %+v", sent, base)
	}
}

type listService struct {
	log     string
	seq     uint64
	topics  []string
	off     []string
	refused []string
	later   map[string]int
	isGone  bool
}

func (s *listService) answers(q *native.SessionListRequest) (a native.SessionListResult) {
	stands := q.Base != nil && q.Base.LogID == s.log && q.Base.ListSeq == s.seq
	switch {
	case s.isGone && !q.Whole:
		return noList()
	case !s.isGone && !stands:
		a = changedList(s.log, s.seq, slices.Clone(s.topics)...)
	default:
		if q.Whole {
			s.topics = nil
		}
		for _, t := range slices.Concat(q.Add, q.Remove) {
			s.topics = without(s.topics, t)
			s.off = without(s.off, t)
		}
		var later []string
		var refused []native.SessionTopicRefusal
		for _, t := range q.Add {
			switch {
			case slices.Contains(s.refused, t):
				refused = append(refused, native.SessionTopicRefusal{Topic: t, Reason: closedWord})
			case s.later[t] > 0:
				s.later[t]--
				later = append(later, t)
			default:
				s.topics = append(s.topics, t)
			}
		}
		for _, t := range q.Saved {
			s.off = without(s.off, t)
		}
		s.seq, s.isGone = s.seq+1, false
		if a = storedList(s.log, s.seq, slices.Clone(s.topics)...); len(later) > 0 {
			a = inLater(a, later...)
		}
		a.Refused = refused
	}
	return withoutTopic(a, s.off...)
}

func (r *savedRun) settles(s *listService, stop int, gives ...followChange) (steps int) {
	r.Helper()
	isDone := func() bool {
		steps++
		if steps == stop {
			r.starts()
		}
		return steps == stop
	}
	for range 200 {
		due := r.f.next(r.now, false)
		switch {
		case due.asksHost:
			if r.hostSaves(gives...); isDone() {
				continue
			}
			r.f.hostList(slices.Clone(r.waits), true, r.now)
			isDone()
		case r.f.given:
			r.keeps()
			isDone()
		case r.f.call.number != 0:
			answer := s.answers(&r.f.sent.request)
			if isDone() {
				continue
			}
			r.hears(answer)
			isDone()
		default:
			at := r.f.wake(r.now)
			if at.IsZero() || at.After(boxStart.Add(time.Hour)) {
				return steps
			}
			r.now = at
		}
	}
	r.Fatalf("after %d steps the list does not come to rest", steps)
	return steps
}

func TestFollows_FO1_TheGapOfAnAnswerChangesNothingOfTheStart(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.goesOn(listIn("l1", 10, 0).SessionListBase)
	r.hears(withGap(changedList("l1", 12, topicC, topicB)))
	r.brings("save l1:12 [c b], on b changed_elsewhere, gap", "list start, on l1:12")
	r.saves()
	r.hears(storedList("l1", 13, topicC, topicB))
	r.brings("save l1:13 [c b]")
	r.saves()
	r.brings()
}

func TestFollows_FO2_ARefusalIsHeardOnceWhateverTheStopIsAfter(t *testing.T) {
	t.Parallel()
	for stop, steps := 0, 1; stop <= steps; stop++ {
		r := runsOver(t, savedList(10, topicC), hostChange(topicA, false, 40))
		s := &listService{log: "l1", seq: 10, topics: []string{topicC}, refused: []string{topicA}}
		steps = r.settles(s, stop)
		if !slices.Equal(r.told, []string{closedWord + " a"}) || len(r.waits) != 0 {
			t.Fatalf("with a stop after step %d the host tells %q, and %+v wait", stop, r.told, r.waits)
		}
	}
}

func TestFollows_FO3_AChangeThatHearsNoListEachTimeGoesWithGrowingPauses(t *testing.T) {
	t.Parallel()
	for _, ends := range []bool{false, true} {
		t.Run(fmt.Sprintf("an end %t", ends), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			topic := map[bool]string{false: topicA, true: topicC}[ends]
			r.wishes(topic, ends)
			var goes []time.Duration
			last := r.now
			for seq := uint64(20); len(goes) < 7; seq++ {
				r.waits()
				if q := r.f.sent.request; q.Whole {
					r.hears(storedList("l1", seq, topicC))
					last = r.now
					continue
				}
				goes = append(goes, r.now.Sub(last))
				r.hears(noList())
			}
			want := []time.Duration{0, 0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second}
			if !slices.Equal(goes, want) {
				t.Fatalf("after each whole list the change goes after %v, want %v", goes, want)
			}
		})
	}
}

func TestFollows_FO4_TheHostWasPutBackToFewerTopics(t *testing.T) {
	t.Parallel()
	r := runsOver(t, savedList(8, topicC))
	r.brings("list start, on l1:8")
	r.hears(changedList("l1", 10, topicC, topicB))
	r.brings("save l1:10 [c b], on b changed_elsewhere", "list start, on l1:10")
	r.keeps()
	r.hears(storedList("l1", 11, topicC, topicB))
	r.brings("save l1:11 [c b]")
	r.keeps()
	r.brings()
	if !slices.Equal(r.disk.topics, []string{topicC, topicB}) {
		t.Fatalf("the host keeps the topics %q, want those of the service", r.disk.topics)
	}
}

func TestMailCore_FO5_TwoGapsOfTheRecordAndAStopAfterEachSave(t *testing.T) {
	t.Parallel()
	first, second := caseGap(1), caseGap(2)
	w := newCoreCase(t, coreSaved(90))
	w.recovers()
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	p := coreGapPage(0, first)
	p.Gaps = append(p.Gaps, second)
	w.page(p)
	w.hasGiven(gapKey(first.GapID), gapKey(second.GapID))
	w.handles(gapKey(first.GapID))
	w.confirmReceipt()
	if w.save != nil || !w.disk.list.wasAsked {
		t.Fatalf("after the first gap the host is to save %+v and has the mark %t, want the mark alone", w.save, w.disk.list.wasAsked)
	}
	w.starts()
	w.answer(coreList(native.SessionListStatusStored, 110))
	w.persist()
	w.page(coreGapPage(0, second))
	w.hasGiven(gapKey(first.GapID), gapKey(second.GapID), gapKey(second.GapID))
	for _, i := range w.given {
		if !i.slept {
			t.Fatalf("the gap %+v comes without the topics of the recovery", i.gap)
		}
	}
	if w.save != nil {
		t.Fatalf("the host is to save %+v before it has saved the second gap", w.save)
	}
	w.c.said(gapKey(second.GapID), w.given[2].given, boxHandled, native.SessionRefuseReason{}, w.now)
	w.pump()
	w.confirmReceipt()
	if w.save == nil || !w.save.listAskIsOver {
		t.Fatalf("after both gaps the host is to save %+v, want the end of the mark", w.save)
	}
	w.starts()
	w.answer(coreList(native.SessionListStatusStored, 120))
	w.persist()
	if !w.disk.list.wasAsked || !w.c.list.mail().slept {
		t.Fatal("the mark is gone, and its end was never saved")
	}
	w.page(pageOf(0))
	w.isReadToTheEnd()
	w.laterGapNamesNoTopics()
}

func TestMailCore_FO5_NothingOfAnOlderPageCountsAfterARecovery(t *testing.T) {
	t.Parallel()
	for _, isBefore := range []bool{true, false} {
		t.Run(fmt.Sprintf("it comes before the new one %t", isBefore), func(t *testing.T) {
			t.Parallel()
			w := signedCoreAt(t, 40)
			w.hears(41)
			older := w.read.number
			w.follows(topicB)
			w.recovers()
			w.answer(coreList(native.SessionListStatusStored, 120))
			if w.read == nil || w.read.number == older || len(w.read.request.After) != 0 {
				t.Fatalf("once the sign-in is stored the read %+v goes, want a new one from the start", w.read)
			}
			late, receipts := pageOf(38), len(w.receipts)
			late.RetryAfterMs = 60_000
			if isBefore {
				w.pageOf(older, late)
			}
			w.page(pageOf(41, 41))
			if !isBefore {
				w.pageOf(older, late)
			}
			if len(w.receipts) != receipts {
				t.Fatalf("the older page brings the receipts %+v", w.receipts[receipts:])
			}
			w.hears(42)
			if w.read == nil || w.read.request.After[me] != 41 {
				t.Fatalf("for the next copy goes %+v, want a read after 41 at once", w.read)
			}
			w.page(pageOf(42, 42))
			w.hasGiven(nameOf(41), nameOf(42))
		})
	}
}

func backAgain(t *testing.T) *followRun {
	t.Helper()
	r := sendsWhole(t, topicC)
	r.hears(changedList("l2", 5, topicB))
	r.hostGivesTheMarkedFollow()
	r.brings("save l2:5 [b], on b changed_elsewhere, on c changed_elsewhere")
	return r
}

func TestFollows_FO6_WhatTheAgentSaysAroundTheNoticeBringsNoSecondOne(t *testing.T) {
	t.Parallel()
	none := func(*followRun) string { return "" }
	follows := func(isMarked bool) func(*followRun) string {
		return func(r *followRun) string { return fmt.Sprintf(", followed c #%d", r.follows(topicC, isMarked)) }
	}
	ends := func(r *followRun) string { return ", " + r.wishes(topicC, true) }
	for name, run := range map[string]struct {
		before, after func(r *followRun) string
		goes          string
		left          []string
	}{
		"nothing":                           {none, none, "add c", []string{topicB, topicC}},
		"a follow before the save":          {follows(true), none, "add c", []string{topicB, topicC}},
		"an end before the save":            {ends, none, "remove c", []string{topicB}},
		"an end and a follow before it":     {func(r *followRun) string { return ends(r) + follows(false)(r) }, none, "add c", []string{topicB, topicC}},
		"a follow after the save":           {none, follows(false), "add c", []string{topicB, topicC}},
		"a follow before and one after it":  {follows(true), follows(false), "add c", []string{topicB, topicC}},
		"an end after the save":             {none, ends, "remove c", []string{topicB}},
		"a follow before, and an end after": {follows(true), ends, "remove c", []string{topicB}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := backAgain(t)
			answered := "followed c #40" + run.before(r)
			r.brings()
			r.saves()
			answered += run.after(r)
			r.brings("list start, on l2:5")
			r.hears(changedList("l3", 8, topicB))
			r.brings("asks the host")
			var named []followChange
			if c := r.f.pending(topicC); !c.ends {
				named = append(named, *c)
			}
			r.f.hostList(named, true, r.now)
			r.brings("save l3:8 [b]")
			r.now = r.now.Add(5 * time.Second)
			r.brings("list start, on l3:8")
			r.saves()
			r.hears(storedList("l3", 9, topicB))
			r.brings("save l3:9 [b]", "list "+run.goes+", on l3:9")
			r.saves()
			r.hears(storedList("l3", 10, run.left...))
			r.brings("save " + listText("l3", 10, run.left...) + ", " + answered)
			r.saves()
			r.brings()
		})
	}
}

func TestFollows_FO6_AStopAfterAnyStepLeavesOneNoticeAndTheFollow(t *testing.T) {
	t.Parallel()
	for name, saved := range map[string]followRecord{
		"no base":         {},
		"another log":     savedList(10, topicC),
		"a higher number": {followed: followed{topics: []string{topicC}, at: &native.SessionListBase{LogID: "l2", ListSeq: 5000000, Write: callID(5)}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			saved.wasAsked = true
			for stop, steps := 0, 1; stop <= steps; stop++ {
				r := runsOver(t, saved)
				s := &listService{log: "l2", seq: 20, topics: []string{topicB}}
				steps = r.settles(s, stop, markedChange())
				words := slices.DeleteFunc(slices.Clone(r.told), func(word string) bool { return word == "on b changed_elsewhere" })
				if want := []string{"on c changed_elsewhere"}; !slices.Equal(words, want) || !slices.Equal(s.topics, []string{topicB, topicC}) || len(r.waits) != 0 {
					t.Fatalf("with a stop after step %d the host tells %q, the service has %q, and %+v wait", stop, r.told, s.topics, r.waits)
				}
			}
		})
	}
}

func TestFollows_FO6_AfterAStopNoClearedMarkComesBack(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC)
	saved.wasAsked = true
	r := runsOver(t, saved)
	r.brings("list start, on l1:10")
	r.hears(changedList("l2", 20, topicB))
	r.brings("asks the host")
	r.hostSaves(markedChange())
	r.f.hostList(slices.Clone(r.waits), true, r.now)
	r.brings("save l2:20 [b], on b changed_elsewhere, on c changed_elsewhere")
	r.keeps()
	r.starts()
	r.brings("list start, on l2:20")
	r.hears(changedList("l3", 30, topicB))
	r.brings("asks the host")
	r.f.hostList(slices.Clone(r.waits), true, r.now)
	r.brings("save l3:30 [b]", "list start, on l3:30")
}

func TestFollows_FO6_ATopicThatWasToldAsOnAgainGoesAwayOnceMore(t *testing.T) {
	t.Parallel()
	followed := hostChange(topicC, false, 40)
	for name, run := range map[string]struct {
		saved   followRecord
		changes []followChange
		answers []native.SessionListResult
		want    []string
	}{
		"another program ends it, and the first list is saved": {savedList(10, topicC), nil, []native.SessionListResult{
			noList(), changedList("l2", 5, topicB), storedList("l2", 6, topicB), {}, changedList("l2", 7, topicB, topicC), changedList("l2", 8, topicB), storedList("l2", 9, topicB, topicC),
		}, []string{"on again", "off", "followed"}},
		"the program stops once the list with it is saved": {savedList(7, topicB, topicC), []followChange{followed}, []native.SessionListResult{
			changedList("l1", 8, topicB), storedList("l1", 9, topicB), storedList("l1", 10, topicB, topicC),
		}, []string{"off", "followed"}},
		"no list has had it since": {savedList(10, topicC), nil, []native.SessionListResult{
			noList(), changedList("l2", 5, topicB), storedList("l2", 6, topicB), {}, changedList("l2", 7, topicB, topicA), storedList("l2", 8, topicB, topicA, topicC),
		}, []string{"on again", "followed"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, run.saved, run.changes...)
			if got := r.hearsAbout(topicC, [][]followChange{{markedChange()}, nil}, run.answers...); !slices.Equal(got, run.want) {
				t.Fatalf("the host hears %q of C, want %q", got, run.want)
			}
		})
	}
	for name, followsAgain := range map[string]bool{"": false, ", and the agent has followed it once more": true} {
		t.Run("another program ends it while the first list waits for its save"+name, func(t *testing.T) {
			t.Parallel()
			r := backAgain(t)
			r.saves()
			r.brings("list start, on l2:5")
			r.hears(storedList("l2", 6, topicB))
			r.brings("save l2:6 [b]", "list add c, on l2:6")
			if followsAgain {
				r.follows(topicC, false)
			}
			r.hears(changedList("l2", 7, topicB, topicC))
			r.brings("list add c, on l2:7")
			r.hears(changedList("l2", 8, topicB))
			r.saves()
			r.brings("save l2:8 [b], off c changed_elsewhere")
			r.saves()
			r.now = r.now.Add(5 * time.Second)
			r.brings("list add c, on l2:8")
		})
	}
	t.Run("it was told as off, and then the service takes it off", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC, topicB)
		marked := r.follows(topicC, true)
		r.brings("list add c, on l1:11")
		r.hears(changedList("l1", 12, topicB))
		r.brings("save l1:12 [b], off c changed_elsewhere", "list add c, on l1:12")
		r.saves()
		r.hears(withoutTopic(changedList("l1", 13, topicB), topicC))
		r.brings(fmt.Sprintf("save l1:13 [b], %s, removed c #%d", cGone, marked))
		r.saves()
		r.hasNoFollowOf(topicC)
		r.now = r.now.Add(time.Minute)
		r.brings("list saved c, on l1:13")
	})
}

func TestFollows_FO11_AReasonThatIsNotKnownYetIsAnAnswerAllTheSame(t *testing.T) {
	t.Parallel()
	const unknown = "moon_phase"
	r := runsOver(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	r.keeps()
	refused := strings.Replace(r.agent(topicA, false, false), "followed", unknown, 1)
	second, third := r.agent(topicB, false, false), r.agent(topicD, false, false)
	r.brings("list add a b d, on l1:11")
	a := storedList("l1", 12, topicC, topicB, topicD)
	a.List.LeavesOut = []native.SessionTopicGap{{Topic: topicB, What: []string{"ci_events"}}}
	a.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: unknown, Instead: "notifications.other"}}
	r.hears(a)
	r.brings("save l1:12 [c b d], " + refused + ", " + second + ", " + third)
	n := r.f.news[0]
	if instead := n.answered[0].refused.Instead; instead != "notifications.other" || !slices.Equal(n.list.leaves[topicB], []string{"ci_events"}) {
		t.Fatalf("the host hears of %q instead of A, and that B leaves out %q", instead, n.list.leaves[topicB])
	}
	r.keeps()
	r.now = r.now.Add(time.Minute)
	r.brings()
	r.starts()
	r.brings("list start, on l1:12")
	r.hears(storedList("l1", 13, topicC, topicB, topicD))
	r.brings("save l1:13 [c b d]")
	r.keeps()
	r.brings()
	r.hasTold(unknown + " a")
}

func TestFollows_FO12_ANoticeThatTakesTenMinutesHoldsTheNewFollowOverAConnection(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	again, other := r.wishes(topicC, false), r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(withoutTopic(storedList("l1", 12, topicA), topicC))
	r.brings()
	r.now = r.now.Add(5 * time.Minute)
	r.brings("c waits for 5m0s")
	r.f.disconnect()
	r.f.connect(false, r.now)
	r.brings()
	r.now = r.now.Add(5 * time.Minute)
	r.brings()
	r.saves()
	r.brings("save l1:12 [a], "+other, "list add c, on l1:12")
	r.saves()
	r.hears(storedList("l1", 13, topicA, topicC))
	r.brings("save l1:13 [a c], " + again)
}

func TestFollows_FO12_AFollowAfterTheNoticeOutlivesTheRepeatedRemoval(t *testing.T) {
	t.Parallel()
	takenOff := func(t *testing.T) *savedRun {
		t.Helper()
		r := runsOver(t, savedList(10, topicC))
		r.brings("list start, on l1:10")
		r.hears(storedList("l1", 11, topicC))
		r.brings("save l1:11 [c]")
		r.keeps()
		r.beats("l1", 11, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
		r.keeps()
		r.brings("list saved c, on l1:11")
		return r
	}
	t.Run("the program stops before the word that it is saved is answered", func(t *testing.T) {
		t.Parallel()
		r := takenOff(t)
		again := r.agent(topicC, false, false)
		r.brings()
		r.starts()
		r.brings("list start, on l1:11")
		r.hears(withoutTopic(storedList("l1", 12), topicC))
		r.brings("save l1:12 []", "list add c, on l1:12")
		r.keeps()
		r.hears(storedList("l1", 13, topicC))
		r.brings("save l1:13 [c], " + again)
		r.keeps()
		r.hasTold(cGone)
		if len(r.waits) != 0 || !slices.Equal(r.disk.topics, []string{topicC}) {
			t.Fatalf("the host keeps the topics %q, and %+v wait", r.disk.topics, r.waits)
		}
	})
	t.Run("the service says it again and again", func(t *testing.T) {
		t.Parallel()
		r := takenOff(t)
		again := r.agent(topicC, false, false)
		r.hears(withoutTopic(changedList("l1", 12, topicB), topicC))
		r.brings("save l1:12 [b], on b changed_elsewhere", "list add c, on l1:12")
		r.keeps()
		r.beats("l1", 12, namesGone(topicC))
		r.brings()
		r.hears(withoutTopic(changedList("l1", 13, topicB), topicC))
		r.brings("save l1:13 [b]")
		r.keeps()
		r.now = r.now.Add(5 * time.Second)
		r.brings("list add c, on l1:13")
		r.hears(storedList("l1", 14, topicB, topicC))
		r.brings("save l1:14 [b c], " + again)
		r.keeps()
		r.hasTold(cGone, "on b changed_elsewhere")
	})
}

func TestFollows_FO12_AStopBeforeTheNoticeIsSavedEndsNothing(t *testing.T) {
	t.Parallel()
	for stop, steps := 0, 1; stop <= steps; stop++ {
		r := runsOver(t, savedList(10, topicC, topicA), hostChangeMarked(topicC, 40))
		s := &listService{log: "l1", seq: 11, topics: []string{topicA}, off: []string{topicC}}
		steps = r.settles(s, stop)
		if !slices.Contains(r.told, cGone) || len(r.told) > 2 || len(slices.Compact(slices.Clone(r.told))) != 1 || !slices.Equal(s.topics, []string{topicA}) || len(r.waits)+len(s.off) != 0 {
			t.Fatalf("with a stop after step %d the host tells %q, the service has %q and still names %q, and %+v wait", stop, r.told, s.topics, s.off, r.waits)
		}
	}
}

func TestMailCore_FO13_CopiesOfATopicThatHasEndedStillCome(t *testing.T) {
	t.Parallel()
	for _, isLive := range []bool{false, true} {
		t.Run(fmt.Sprintf("the last one goes live %t", isLive), func(t *testing.T) {
			t.Parallel()
			w := newCoreCase(t, coreSaved(90))
			w.c.box.limits.open = 16
			w.answer(coreList(native.SessionListStatusStored, 100))
			w.persist()
			p := pageOf(20, seqs(1, 20)...)
			for i := range p.Copies[16:] {
				p.Copies[16+i].OriginSubject = topicA
			}
			w.page(p)
			w.c.list.wishes(topicA, true, false, w.now)
			w.pump()
			if len(w.given) != 16 || w.list == nil || !slices.Equal(w.list.Remove, []string{topicA}) {
				t.Fatalf("the host has got %d copies and %+v goes, want 16 and the end of A", len(w.given), w.list)
			}
			r := coreList(native.SessionListStatusStored, 101)
			r.List.Topics = nil
			w.answer(r)
			w.persist()
			comes := func() {
				l, whole := coreLive(21, listNumber{logOne, 100})
				whole.OriginSubject = topicA
				w.c.live(l, whole, w.now)
				w.pump()
			}
			if !isLive {
				comes()
			}
			var want []string
			for _, seq := range seqs(1, 21) {
				want = append(want, nameOf(seq))
			}
			for _, key := range want[:16] {
				w.handles(key)
			}
			if isLive {
				comes()
			} else {
				p := pageOf(21, 21)
				p.Copies[0].OriginSubject = topicA
				w.page(p)
			}
			w.hasGiven(want...)
			if at, _ := w.c.box.place(); at.Seq != 16 {
				t.Fatalf("the place is %d while 17 to 21 are open, want 16", at.Seq)
			}
			for _, key := range want[16:] {
				w.handles(key)
			}
			if at, _ := w.c.box.place(); at.Seq != 21 {
				t.Fatalf("the place is %d in the end, want 21", at.Seq)
			}
		})
	}
}

func (r *followRun) goesAndNames(named *[]string, saves func()) (goes []string) {
	r.Helper()
	for range 10 {
		due := r.f.next(r.now, false)
		if due.news == nil && due.list == nil {
			return goes
		}
		if n := due.news; n != nil {
			if len(n.takenOn)+len(n.takenOff) != 0 {
				r.Fatalf("the host hears of %q and %q, and only the agent has changed the list", n.takenOn, n.takenOff)
			}
			for _, a := range n.answered {
				*named = append(*named, fmt.Sprintf("%s %s #%d", map[bool]string{false: "followed", true: "ended"}[a.ends], shortTopics(a.topic), a.number))
			}
			saves()
		}
		if due.list != nil {
			var w followWorld
			w.notes(*due.list)
			goes = append(goes, w.calls[0])
		}
	}
	r.Fatalf("after %q there is no end of what goes", goes)
	return nil
}

func TestFollows_FO14_AnEndBetweenTwoTriesOfTheFollow(t *testing.T) {
	t.Parallel()
	followed := func() native.SessionListResult { return storedList("l1", 12, topicC, topicA) }
	ended := func() native.SessionListResult { return storedList("l1", 12, topicC) }
	other := func() native.SessionListResult { return changedList("l1", 9, topicD) }
	for name, plays := range map[string]func(r *followRun, goes func(want ...string), first, second uint64){
		"the follow is answered first": func(r *followRun, goes func(want ...string), first, second uint64) {
			r.hearsOf(first, followed())
			goes("remove a, on l1:12")
			third := r.f.call.number
			r.hearsOf(second, other())
			r.brings()
			r.hearsOf(third, storedList("l1", 13, topicC))
		},
		"the end is answered first": func(r *followRun, goes func(want ...string), first, second uint64) {
			r.hearsOf(second, ended())
			goes()
			r.hearsOf(first, other())
			r.brings()
		},
		"the follow has to wait": func(r *followRun, goes func(want ...string), first, second uint64) {
			r.isRefusedOf(first, native.SessionCallRefusalUnavailable, time.Second)
			r.brings()
			r.hearsOf(second, ended())
		},
		"the end has to wait": func(r *followRun, goes func(want ...string), first, second uint64) {
			r.isRefusedOf(second, native.SessionCallRefusalUnavailable, time.Second)
			r.hearsOf(first, followed())
			goes()
			r.now = r.now.Add(time.Second)
			goes("remove a, on l1:12")
			r.hears(storedList("l1", 13, topicC))
		},
		"a new connection": func(r *followRun, goes func(want ...string), first, second uint64) {
			r.f.disconnect()
			r.hearsOf(first, followed())
			r.brings()
			r.f.connect(false, r.now)
			goes("remove a, on l1:11")
			r.hearsOf(first, followed())
			r.hearsOf(second, other())
			r.brings()
			r.hears(storedList("l1", 13, topicC))
		},
		"new rights": func(r *followRun, goes func(want ...string), first, second uint64) {
			r.f.disconnect()
			r.f.renewed("fresh", r.now)
			r.f.connect(true, r.now)
			goes("on l1:11")
			r.hearsOf(first, followed())
			r.hearsOf(second, other())
			r.brings()
			r.hears(storedList("l1", 14, topicC))
			goes("remove a, on l1:14")
			r.hears(storedList("l1", 15, topicC))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, named := signedInWith(t, topicC), []string(nil)
			goes := func(want ...string) {
				t.Helper()
				if got := r.goesAndNames(&named, r.saves); !slices.Equal(got, want) {
					t.Fatalf("now goes %q, want %q", got, want)
				}
			}
			want := []string{r.wishes(topicA, false)}
			goes("add a, on l1:11")
			first := r.f.call.number
			r.now = r.now.Add(9 * time.Second)
			want = append(want, r.wishes(topicA, true))
			goes()
			r.now = r.now.Add(time.Second)
			goes("remove a, on l1:11")
			plays(r, goes, first, r.f.call.number)
			goes()
			r.now = r.now.Add(time.Minute)
			goes()
			if !slices.Equal(named, want) || !slices.Equal(r.f.known.topics, []string{topicC}) {
				t.Fatalf("the host hears %q as answered and has the topics %q, want %q and C alone", named, r.f.known.topics, want)
			}
		})
	}
}

func TestFollows_FO14_AStopLeavesTheNewestWordTheLastOne(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		words  []bool
		isLate bool
		left   []string
		last   string
	}{
		"follow and end, and the answer to the end is missing":      {[]bool{false, true}, false, []string{topicC}, "remove a, on l1:13"},
		"follow, end and follow, and the last answer is missing":    {[]bool{false, true, false}, false, []string{topicC, topicA}, "add a, on l1:13"},
		"follow, end and follow, and the last answer has been kept": {[]bool{false, true, false}, true, []string{topicC, topicA}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, named := runsOver(t, savedList(10, topicC)), []string(nil)
			goes := func() string { return strings.Join(r.goesAndNames(&named, r.keeps), "; ") }
			goes()
			r.hears(storedList("l1", 11, topicC))
			goes()
			var want []string
			for _, ends := range run.words {
				want = append(want, r.agent(topicA, ends, false))
				goes()
			}
			r.hears(storedList("l1", 12, topicC, topicA))
			goes()
			if run.isLate {
				r.hears(storedList("l1", 13, run.left...))
				goes()
			}
			r.starts()
			goes()
			seq := r.disk.at.ListSeq + 1
			r.hears(storedList("l1", seq, topicC, topicA))
			var last string
			for seq++; ; seq++ {
				got := goes()
				if got == "" {
					break
				}
				last = got
				r.hears(storedList("l1", seq, run.left...))
			}
			if last != run.last || !slices.Equal(named, want) || len(r.waits) != 0 || !slices.Equal(r.disk.topics, run.left) {
				t.Fatalf("after the start %q goes last, the host hears %q as answered, has the topics %q, and %+v wait; want %q, %q and %q", last, named, r.disk.topics, r.waits, run.last, want, run.left)
			}
		})
	}
}

func TestFollows_FO16_OnlyTheFirstAnswerToTheWholeListCounts(t *testing.T) {
	t.Parallel()
	for _, isLater := range []bool{false, true} {
		t.Run(fmt.Sprintf("the later try is answered first %t", isLater), func(t *testing.T) {
			t.Parallel()
			r := sendsWhole(t, topicC)
			first := r.f.call.number
			followed := r.wishes(topicA, false)
			r.brings()
			r.now = r.now.Add(10 * time.Second)
			r.brings("list start, whole [c], on l1:10")
			second := r.f.call.number
			if isLater {
				first, second = second, first
			}
			r.hearsOf(first, withGap(storedList("l1", 12, topicC)))
			r.brings("save l1:12 [c], gap, slept, over", "list add a, on l1:12")
			third := r.f.call.number
			r.hearsOf(second, withGap(changedList("l1", 13, topicB)))
			r.brings()
			r.saves()
			r.brings()
			r.hearsOf(third, storedList("l1", 14, topicC, topicA))
			r.brings("save l1:14 [c a], " + followed)
			r.saves()
			r.brings()
		})
	}
}

func TestFollows_FO17_AStopAroundTheAnswerLosesNoTopicInLater(t *testing.T) {
	t.Parallel()
	const lower = "a lower list"
	for name, saved := range map[string]followRecord{"no base": {}, "the same log": savedList(10, topicC), lower: savedList(5000000, topicC)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for stop, steps := 0, 1; stop <= steps; stop++ {
				r := runsOver(t, saved)
				s := &listService{log: "l1", seq: 20, isGone: true, later: map[string]int{topicC: 2}}
				steps = r.settles(s, stop, markedChange())
				isOn, isToldAsGone := slices.Contains(s.topics, topicC), slices.Contains(r.told, "off c changed_elsewhere")
				if isOn == isToldAsGone || name == lower && isToldAsGone || len(r.waits) != 0 {
					t.Fatalf("with a stop after step %d the service has %q, the host tells %q, and %+v wait", stop, s.topics, r.told, r.waits)
				}
			}
		})
	}
}

func (r *followRun) sendsItsWholeList(waits []followChange) (whole []string) {
	r.Helper()
	for range 10 {
		due := r.f.next(r.now, false)
		if due.news != nil {
			r.saves()
		}
		if due.asksHost {
			r.f.hostList(slices.Clone(waits), true, r.now)
		}
		if q := due.list; q != nil && q.Whole {
			return q.Add
		} else if q != nil {
			r.hears(noList())
		}
	}
	r.Fatal("no whole list goes")
	return nil
}

type laterCase struct {
	waits  func(t *testing.T) (r *followRun, waiting followChange)
	isOwed bool
}

func laterCases() map[string]laterCase {
	follows := func(has, isMarked bool) func(t *testing.T) (*followRun, followChange) {
		return func(t *testing.T) (*followRun, followChange) {
			t.Helper()
			topics := []string{topicB}
			if has {
				topics = []string{topicC, topicB}
			}
			r := signedInWith(t, topics...)
			c := followChange{topic: topicC, number: r.follows(topicC, isMarked), since: r.now, wasFollowed: isMarked}
			r.brings("list add c, on l1:11")
			r.hears(inLater(storedList("l1", 12, topics...), topicC))
			return r, c
		}
	}
	return map[string]laterCase{
		"the saved list has it":   {follows(true, false), true},
		"its follow has the mark": {follows(false, true), true},
		"it is a new follow":      {follows(false, false), false},
		"the library has made its follow": {func(t *testing.T) (*followRun, followChange) {
			t.Helper()
			r := sendsWhole(t, topicC, topicB)
			r.hears(inLater(storedList("l1", 12, topicB), topicC))
			r.brings("save l1:12 [b], makes c")
			return r, r.f.news[0].changes[0]
		}, true},
	}
}

func (r *followRun) isStoredWhole(a native.SessionListResult) {
	r.Helper()
	r.hears(withGap(a))
	hearsOfIt := false
	for range 10 {
		due := r.f.next(r.now, false)
		if due.list != nil && len(due.list.Add) != 0 {
			r.Fatalf("%q go in a call of their own, and the whole list was stored with them", due.list.Add)
		}
		if due.list != nil {
			r.hears(a)
			continue
		}
		if due.news == nil {
			if at := r.f.wake(r.now); at.After(r.now) {
				r.now = at
			}
			continue
		}
		hearsOfIt = hearsOfIt || due.news.gap != nil
		r.saves()
	}
	if !hearsOfIt {
		r.Fatal("the host does not hear that messages may be missing")
	}
}

func (r *followRun) savesAll() {
	r.Helper()
	for range 10 {
		if due := r.f.next(r.now, false); due.news == nil && !r.f.given {
			return
		}
		r.saves()
	}
	r.Fatal("the saves have no end")
}

func TestFollows_FO34_AWholeListNamesATopicInLaterThatWasFollowedBefore(t *testing.T) {
	t.Parallel()
	for name, run := range laterCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := run.waits(t)
			r.savesAll()
			r.now = r.now.Add(5 * time.Second)
			r.beats("l2", 0)
			whole := r.sendsItsWholeList([]followChange{c, hostChange(topicB, false, 41)})
			if slices.Equal(whole, []string{topicB, topicC}) {
				return
			}
			if run.isOwed || !slices.Equal(whole, []string{topicB}) {
				t.Fatalf("while C waits in later the whole list is %q, want B, and behind it C %t", whole, run.isOwed)
			}
			r.hears(storedList("l2", 5, topicB))
			r.savesAll()
			r.now = r.now.Add(25 * time.Second)
			r.brings("list add c, on l2:5")
		})
	}
}

func followsThatAWholeListNames() map[string]func(t *testing.T) (*followRun, followChange) {
	kinds := map[string]func(t *testing.T) (*followRun, followChange){
		"the saved list has it, and its call had no answer": func(t *testing.T) (*followRun, followChange) {
			t.Helper()
			r := signedInWith(t, topicC, topicB)
			c := followChange{topic: topicC, number: r.follows(topicC, true), wasFollowed: true}
			r.brings("list add c, on l1:11")
			return r, c
		},
	}
	for name, run := range laterCases() {
		if run.isOwed {
			kinds[name+", and it waits in later"] = run.waits
		}
	}
	return kinds
}

func (r *followRun) losesTheListWith(topic string) {
	r.Helper()
	r.savesAll()
	r.now = r.now.Add(10 * time.Second)
	r.beats("l1", r.f.known.at.ListSeq, wantsNames)
	if whole := r.sendsItsWholeList(nil); !slices.Contains(whole, topic) {
		r.Fatalf("the whole list has %q, want %s in it", whole, topic)
	}
}

func TestFollows_FO34_AWholeListNamesEachTopicInLaterAlsoAfterAStart(t *testing.T) {
	t.Parallel()
	for name, run := range laterCases() {
		for _, starts := range []int{0, 1, 2} {
			t.Run(fmt.Sprintf("%s, %d starts", name, starts), func(t *testing.T) {
				t.Parallel()
				r, c := run.waits(t)
				r.savesAll()
				for range starts {
					r = runsWith(t, savedList(12, topicB), followChange{topic: topicC, number: 1, id: c.id, since: r.now, wasFollowed: c.wasFollowed})
				}
				if starts == 0 {
					r.beats("l1", 0)
				}
				if whole := r.sendsItsWholeList([]followChange{c, hostChange(topicB, false, 41)}); !slices.Equal(whole, []string{topicB, topicC}) && !slices.Equal(whole, []string{topicC, topicB}) {
					t.Fatalf("the next whole list is %q, want B and C", whole)
				}
				r.isStoredWhole(storedList("l1", 20, topicB, topicC))
			})
		}
	}
}

func TestFollows_FO34_AChangeThatHearsNoListIsSettledByTheWholeListThatNamesItsTopic(t *testing.T) {
	t.Parallel()
	for _, isMarked := range []bool{false, true} {
		t.Run(fmt.Sprintf("the follow has the mark %t", isMarked), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC, topicB)
			ended, followed := r.wishes(topicC, true), r.follows(topicB, isMarked)
			r.brings("list add b, remove c, on l1:11")
			r.hears(noList())
			r.brings("save marked")
			r.saves()
			r.brings("list start, whole [c b], on l1:11")
			r.hears(withGap(storedList("l1", 12, topicC, topicB)))
			r.brings(fmt.Sprintf("save l1:12 [c b], followed b #%d, gap, slept, over", followed), "list remove c, on l1:12")
			r.saves()
			r.hears(storedList("l1", 13, topicB))
			r.brings("save l1:13 [b], " + ended)
			r.saves()
			r.now = r.now.Add(time.Hour)
			r.brings()
			r.hasNoFollowOf(topicB)
		})
	}
}

func TestFollows_FO17_ATopicWhoseTimeInLaterIsOverStaysInTheWholeList(t *testing.T) {
	t.Parallel()
	for name, run := range laterCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := run.waits(t)
			r.savesAll()
			r.now = r.now.Add(30 * time.Second)
			if due := r.f.next(r.now, false); due.list == nil || !slices.Equal(due.list.Add, []string{topicC}) {
				t.Fatalf("%+v goes, want the follow of C by itself", due.list)
			}
			r.hears(noList())
			if whole := r.sendsItsWholeList([]followChange{c, hostChange(topicB, false, 41)}); !slices.Contains(whole, topicB) || !slices.Contains(whole, topicC) {
				t.Fatalf("the next whole list is %q, want B and C", whole)
			}
		})
	}
}

func TestFollows_FO17_AWholeListOfTheHostLeavesOutAFollowFromAfterItsNames(t *testing.T) {
	t.Parallel()
	stored := func(seq uint64, topics ...string) native.SessionListResult {
		return native.SessionListResult{Status: native.SessionListStatusStored, List: listIn("l1", seq, 7, topics...)}
	}
	for name, comes := range map[string]func(r *followRun) []string{
		"the agent follows the topic": func(r *followRun) []string {
			return []string{r.wishes(topicC, false)}
		},
		"the agent ends the topic and follows it again": func(r *followRun) []string {
			return []string{r.wishes(topicC, true), r.wishes(topicC, false)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicB, topicC)
			r.beats("l1", 12)
			r.brings("list on l1:11")
			r.hears(noListIn(7))
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			answered := comes(r)
			r.f.hostList([]followChange{hostChange(topicB, false, 40)}, true, r.now)
			r.brings("list start, whole [b], since the move 7, on l1:11")
			r.hears(stored(12, topicB))
			r.brings("save l1:12 [b], followed b #40", "list add c, on l1:12")
			r.saves()
			r.hears(stored(13, topicB, topicC))
			r.brings("save l1:13 [b c], " + strings.Join(answered, ", "))
		})
	}
}

func TestFollows_FO4_AfterNotKnownTheWholeListIsEmptyAlsoBesideATopicInLater(t *testing.T) {
	t.Parallel()
	for _, isMarked := range []bool{false, true} {
		for _, isOver := range []bool{false, true} {
			t.Run(fmt.Sprintf("the follow has the mark %t, its time is over %t", isMarked, isOver), func(t *testing.T) {
				t.Parallel()
				r := signedInWith(t, topicB)
				number := r.follows(topicC, isMarked)
				r.brings("list add c, on l1:11")
				r.hears(inLater(storedList("l1", 12, topicB), topicC))
				r.brings("save l1:12 [b]")
				r.saves()
				if isOver {
					r.now = r.now.Add(time.Minute)
					r.brings("list add c, on l1:12")
				} else {
					r.beats("l1", 0)
					r.brings("list on l1:12")
				}
				r.hears(noListIn(7))
				r.brings("save marked")
				r.saves()
				r.brings("asks the host")
				r.f.hostList(nil, false, r.now)
				r.brings("save gone")
				r.saves()
				r.brings("list start, whole [], since the move 7, on l1:12")
				r.hears(inStay(7, storedList("l1", 20)))
				if isOver {
					r.brings("save l1:20 []", "list add c, on l1:20")
				} else {
					r.brings("save l1:20 []")
					r.now = r.now.Add(time.Minute)
					r.brings("list add c, on l1:20")
				}
				r.saves()
				r.hears(inStay(7, storedList("l1", 21, topicC)))
				r.brings(fmt.Sprintf("save l1:21 [c], followed c #%d", number))
			})
		}
	}
}

func TestFollows_FO17_AWholeListNamesAMarkedFollowThatWasNeverPutOff(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicB)
	r.follows(topicC, true)
	r.brings("list add c, on l1:11")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [b c], on l1:11")
}

func TestFollows_FO17_ANewFollowGoesWithAWholeListOnlyAfterAStartAndHearsTheSameWords(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		hears func(a *native.SessionListResult)
		word  string
	}{
		"it is taken": {func(a *native.SessionListResult) { a.List.Topics = []string{topicB, topicC} }, "[b c], followed c #1"},
		"it is refused": {func(a *native.SessionListResult) {
			a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: closedWord}}
		}, "[b], private_project c #1"},
		"it does not fit": {func(a *native.SessionListResult) {
			a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: native.SessionTopicReasonListFull}}
		}, "[b], list_full c #1"},
		"it has to wait": {func(a *native.SessionListResult) {
			a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 60000}
		}, "[b]"},
	} {
		for _, isBack := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, after a start %t", name, isBack), func(t *testing.T) {
				t.Parallel()
				var waits []followChange
				if isBack {
					waits = []followChange{{topic: topicC, number: 1, since: boxStart}}
				}
				r := runsWith(t, savedList(10, topicB), waits...)
				r.brings("list start, on l1:10")
				if !isBack {
					r.f.wishes(topicC, false, false, r.now)
				}
				r.hears(noList())
				r.brings("save marked")
				r.saves()
				if !isBack {
					r.brings("list start, whole [b], on l1:10")
					r.hears(storedList("l1", 11, topicB))
					r.brings("save l1:11 [b]", "list add c, on l1:11")
					return
				}
				r.brings("list start, whole [b c], on l1:10")
				a := storedList("l1", 11, topicB)
				run.hears(&a)
				r.hears(a)
				r.brings("save l1:11 " + run.word)
			})
		}
	}
}

func TestFollows_FO17_TheAnswerToAWholeListSettlesEachFollowThatItNamed(t *testing.T) {
	t.Parallel()
	for name, waits := range followsThatAWholeListNames() {
		for how, run := range map[string]struct {
			answers func(seq uint64, isWhole bool) native.SessionListResult
			told    string
			goes    []time.Duration
		}{
			"it is stored": {func(seq uint64, _ bool) native.SessionListResult { return storedList("l1", seq, topicB, topicC) }, "followed", nil},
			"it is refused": {func(seq uint64, _ bool) native.SessionListResult {
				a := storedList("l1", seq, topicB)
				a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: closedWord}}
				return a
			}, closedWord, nil},
			"it is in later": {func(seq uint64, isWhole bool) native.SessionListResult {
				if isWhole {
					return inLater(storedList("l1", seq, topicB), topicC)
				}
				return storedList("l1", seq, topicB, topicC)
			}, "followed", []time.Duration{30 * time.Second}},
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				r, c := waits(t)
				r.losesTheListWith(topicC)
				answered, seq := r.now, uint64(20)
				r.hears(run.answers(seq, true))
				var told []string
				var goes []time.Duration
				for range 12 {
					due := r.f.next(r.now, false)
					if due.news != nil {
						for _, a := range due.news.answered {
							word := "followed"
							if a.refused != nil {
								word = a.refused.Reason
							}
							told = append(told, fmt.Sprintf("%s #%d", word, a.number))
						}
						r.saves()
					}
					if due.list != nil {
						goes, seq = append(goes, r.now.Sub(answered)), seq+1
						r.hears(run.answers(seq, false))
						continue
					}
					if at := r.f.wake(r.now); due.news == nil && at.After(r.now) {
						r.now = at
					}
				}
				if want := []string{fmt.Sprintf("%s #%d", run.told, c.number)}; !slices.Equal(told, want) || !slices.Equal(goes, run.goes) {
					t.Fatalf("the host hears %q of C, and lists go after %v, want %q and %v", told, goes, want, run.goes)
				}
			})
		}
	}
}

func TestFollows_FO17_TheAnswerToAWholeListSettlesNoFollowThatCameSince(t *testing.T) {
	t.Parallel()
	for name, waits := range followsThatAWholeListNames() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := waits(t)
			r.losesTheListWith(topicC)
			ended := r.wishes(topicC, true)
			followed := r.wishes(topicC, false)
			r.hears(storedList("l1", 20, topicB, topicC))
			if answered := r.f.next(r.now, false).news.answered; len(answered) != 0 {
				t.Fatalf("the stored of the whole list answers %+v, want no change", answered)
			}
			r.savesAll()
			if r.f.call.number == 0 {
				r.now = r.f.wake(r.now)
				r.f.next(r.now, false)
			}
			if q := r.f.sent.request; r.f.call.number == 0 || q.Whole || !slices.Equal(q.Add, []string{topicC}) {
				t.Fatalf("after the whole list %+v goes, want the newer follow of C", q)
			}
			r.hears(storedList("l1", 21, topicB, topicC))
			r.brings(fmt.Sprintf("save l1:21 [b c], followed c #%d, %s, %s", c.number, ended, followed))
		})
	}
}

func TestFollows_FO34_EachLossBeforeTheTimeIsOverBringsTheTopicAgain(t *testing.T) {
	t.Parallel()
	for name, run := range laterCases() {
		for _, log := range []string{"l2", "l3"} {
			if !run.isOwed {
				continue
			}
			t.Run(fmt.Sprintf("%s, the second loss under %s", name, log), func(t *testing.T) {
				t.Parallel()
				r, c := run.waits(t)
				r.savesAll()
				host := []followChange{c, hostChange(topicB, false, 41)}
				r.now = r.now.Add(5 * time.Second)
				r.beats("l2", 0)
				first := r.sendsItsWholeList(host)
				answer := storedList("l2", 5, topicB)
				if slices.Contains(first, topicC) {
					answer = inLater(answer, topicC)
				}
				r.hears(answer)
				r.savesAll()
				r.now = r.now.Add(5 * time.Second)
				r.beats(log, 0)
				if second := r.sendsItsWholeList(host); !slices.Equal(second, []string{topicB, topicC}) {
					t.Fatalf("the whole lists of the two losses are %q and %q, want B, and behind it C in the second", first, second)
				}
				r.isStoredWhole(storedList(log, 6, topicB, topicC))
			})
		}
	}
}

func TestFollows_FO17_AShorterTimeInTheAnswerToTheWholeListOrTheOlderOneCounts(t *testing.T) {
	t.Parallel()
	in := func(wait uint64, a native.SessionListResult) native.SessionListResult {
		a = inLater(a, topicC)
		a.Later.RetryAfterMs = wait
		return a
	}
	r := signedInWith(t, topicC, topicB)
	r.follows(topicC, false)
	r.brings("list add c, on l1:11")
	r.hears(in(60_000, storedList("l1", 12, topicC, topicB)))
	r.savesAll()
	r.now = r.now.Add(5 * time.Second)
	r.beats("l1", 0)
	if whole := r.sendsItsWholeList(nil); !slices.Contains(whole, topicC) {
		t.Fatalf("the whole list is %q, want one with C, which the saved list has", whole)
	}
	r.hears(in(5_000, storedList("l1", 13, topicB)))
	r.savesAll()
	if after := r.waits(); after != 5*time.Second && after != 55*time.Second || !slices.Equal(r.f.sent.request.Add, []string{topicC}) {
		t.Fatalf("after %s goes %+v, want C after 5 seconds or once its 60 are over", after, r.f.sent.request)
	}
}

func TestFollows_FO20_ListNumberAndGapStandTogetherOverEachStop(t *testing.T) {
	t.Parallel()
	at := func(seq uint64) native.SessionListBase {
		return native.SessionListBase{LogID: "l1", ListSeq: seq, Write: callID(seq)}
	}
	follows := func(t *testing.T) (r *savedRun, followed string) {
		t.Helper()
		r = runsOver(t, savedList(10, topicC))
		r.brings("list start, on l1:10")
		r.goesOn(at(10))
		r.hears(storedList("l1", 11, topicC))
		r.brings("save l1:11 [c]")
		r.keeps()
		followed = r.agent(topicA, false, false)
		r.brings("list add a, on l1:11")
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a], " + followed)
		return r, followed
	}
	t.Run("before the save", func(t *testing.T) {
		t.Parallel()
		r, followed := follows(t)
		r.starts()
		r.brings("list start, on l1:11")
		r.goesOn(at(11))
		r.hears(changedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a]", "list start, on l1:12")
		r.goesOn(at(12))
		r.keeps()
		r.hears(storedList("l1", 13, topicC, topicA))
		r.brings("save l1:13 [c a]", "list add a, on l1:13")
		r.keeps()
		r.hears(storedList("l1", 14, topicC, topicA))
		r.brings("save l1:14 [c a], " + followed)
	})
	for _, saves := range []bool{false, true} {
		t.Run(fmt.Sprintf("both stores lose the list, and the program stops with its gap saved %t", saves), func(t *testing.T) {
			t.Parallel()
			const whole, news = "list start, whole [c a], on l1:12", "save l1:20 [c a], gap, slept, over"
			r, _ := follows(t)
			r.keeps()
			r.starts()
			r.brings("list start, on l1:12")
			r.goesOn(at(12))
			r.hears(noList())
			r.brings("save marked")
			r.keeps()
			r.brings(whole)
			r.goesOn(at(12))
			r.hears(withGap(storedList("l1", 20, topicC, topicA)))
			r.brings(news)
			if !saves {
				r.starts()
				r.brings("list start, on l1:12")
				r.goesOn(at(12))
				r.hears(noList())
				r.brings(whole)
				r.goesOn(at(12))
				r.hears(withGap(storedList("l1", 20, topicC, topicA)))
				r.brings(news)
			}
			r.keeps()
			r.starts()
			r.brings("list start, on l1:20")
			r.goesOn(at(20))
			if len(r.gaps) != 1 || r.disk.wasAsked || !slices.Equal(r.disk.topics, []string{topicC, topicA}) {
				t.Fatalf("the host has the gaps %q, the mark %t and the topics %q", r.gaps, r.disk.wasAsked, r.disk.topics)
			}
		})
	}
}

func TestFollows_FO21_AStopAroundTheSaveLosesNoWordOnWhatAnotherProgramChanged(t *testing.T) {
	t.Parallel()
	for stop, steps := 0, 1; stop <= steps; stop++ {
		r := runsOver(t, savedList(10, topicC, topicA), hostChange(topicD, false, 40))
		s := &listService{log: "l1", seq: 11, topics: []string{topicA, topicB}}
		steps = r.settles(s, stop)
		r.hasTold("on b changed_elsewhere", "off c changed_elsewhere")
		if !slices.Equal(s.topics, []string{topicA, topicB, topicD}) || len(r.waits) != 0 {
			t.Fatalf("with a stop after step %d the service has %q, and %+v wait", stop, s.topics, r.waits)
		}
	}
}

func TestFollows_FO22_AfterTheOwnEndTheSavedListGoesWholeAndTheChangeAfterIt(t *testing.T) {
	t.Parallel()
	r := runsOver(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	r.keeps()
	r.f.end(r.now.Add(10*time.Second), endPauseMost)
	r.brings("list end l1:11")
	r.hears(native.SessionListResult{Status: native.SessionListStatusEnded})
	r.beats("l1", 0)
	r.beats("l1", 12, wantsNames, namesGone(topicC))
	r.brings()
	r.starts()
	followed := r.agent(topicA, false, false)
	r.brings("list start, on l1:11")
	r.goesOn(listIn("l1", 11, 0).SessionListBase)
	r.hears(noList())
	r.brings("save marked")
	r.keeps()
	r.brings("list start, whole [c], on l1:11")
	r.f.disconnect()
	r.f.connect(false, r.now)
	r.brings("list start, whole [c], on l1:11")
	r.goesOn(listIn("l1", 11, 0).SessionListBase)
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]", "list add a, on l1:12")
	r.keeps()
	r.hears(storedList("l1", 13, topicC, topicA))
	r.brings("save l1:13 [c a], " + followed)
}

func TestFollows_FO25_WhatIsOwedGoesOnceTheOwnRightsAreStored(t *testing.T) {
	t.Parallel()
	t.Run("a follow", func(t *testing.T) {
		t.Parallel()
		r := holdsAForeignList(t)
		followed := r.wishes(topicA, false)
		r.brings("asks for a token")
		r.brings()
		r.f.renewed("ours", r.now)
		r.brings("list on l1:14")
		r.hears(storedList("l1", 15, topicC))
		r.brings("save l1:15 [c]", "list add a, on l1:15")
		r.saves()
		r.hears(storedList("l1", 16, topicC, topicA))
		r.brings("save l1:16 [c a], " + followed)
	})
	t.Run("the word that a removal is saved", func(t *testing.T) {
		t.Parallel()
		r := holdsAForeignList(t)
		r.beats("l1", 14, namesGone(topicC))
		r.brings("save l1:14 [], " + cGone)
		r.saves()
		r.brings("asks for a token")
		r.f.renewed("ours", r.now)
		r.brings("list on l1:14")
		r.hears(withoutTopic(storedList("l1", 15), topicC))
		r.brings("save l1:15 []", "list saved c, on l1:15")
	})
	t.Run("a follow, after a restart", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, savedList(14, topicC), hostChange(topicA, false, 40))
		r.brings("list start, on l1:14")
		r.hears(storedList("l1", 15, topicC))
		r.brings("save l1:15 [c]", "list add a, on l1:15")
	})
}

func TestMailCore_FO26_NothingMovesTheStartOfALossWhileItIsOpen(t *testing.T) {
	t.Parallel()
	given, confirmed := at("10:00:00").Add(123*time.Millisecond), at("10:05:00")
	w := signedCore(t)
	w.c.lost = newCoverage(given, "")
	w.hears(1)
	w.page(pageOf(1, 1))
	w.follows(topicB)
	theirs := func(seq uint64, project string) {
		r := coreList(native.SessionListStatusChanged, seq)
		r.ContextID, r.Lacks = "theirs", lacking(false, project)
		w.answer(r)
		w.savesMissing(seq)
		w.persist()
	}
	w.now = at("10:04:00")
	theirs(110, "P")
	w.beat(listAt(110), confirmed, true, false)
	if got := w.c.list.confirmedAt(); got != confirmed {
		t.Fatalf("the list is confirmed at %s, want %s", got, confirmed)
	}
	w.handles(nameOf(1))
	w.now = at("10:06:00")
	w.reconnects("fresh")
	theirs(120, "Q")
	w.starts()
	w.c.lost = newCoverage(confirmed, w.disk.record)
	w.now = at("10:07:00")
	w.answer(coreList(native.SessionListStatusStored, 130))
	w.savesMissing(130, coverageWord{"P", given, at("10:07:00")}, coverageWord{"Q", confirmed, at("10:07:00")})
}

func TestFollows_FO28_WithAnotherStayTheHostsOwnWishesGoOut(t *testing.T) {
	t.Parallel()
	in := func(cameBy uint64, a native.SessionListResult) native.SessionListResult {
		a.List.CameBy = cameBy
		return a
	}
	saved := savedList(10, topicC)
	saved.cameBy = 5
	t.Run("an ordinary start", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, saved, hostChange(topicA, false, 40))
		r.brings("list start, on l1:10")
		r.hears(in(7, changedList("l1", 20, topicB)))
		r.brings("save l1:20 [b]", "list start, on l1:20")
		r.saves()
		r.hears(in(7, storedList("l1", 21, topicB)))
		r.brings("save l1:21 [b]", "list add a, on l1:21")
	})
	for name, run := range map[string]struct {
		topic           string
		isMarked, isNew bool
	}{
		"a topic of before":       {topicD, true, false},
		"a follow of its own":     {topicD, false, false},
		"a topic of the old list": {topicC, false, false},
		"an own subagent":         {ownSubagent("child"), false, false},
		"a new session's topic":   {topicD, false, true},
	} {
		t.Run("a recovery, "+name, func(t *testing.T) {
			t.Parallel()
			start, short := "list start, ", shortTopics(run.topic)
			r := &followRun{t, newFollows(me, followSearchLimits(), run.isNew, saved, nil), boxStart}
			r.f.connect(true, r.now)
			if run.isNew {
				start += "new, "
			}
			r.brings(start + "on l1:10")
			r.hears(noListIn(7))
			if !run.isNew {
				r.brings("save marked")
				r.saves()
			}
			r.brings("asks the host")
			given := hostChange(run.topic, false, 40)
			given.wasFollowed = run.isMarked
			r.f.hostList([]followChange{given}, true, r.now)
			r.brings(start + "whole [" + short + "], since the move 7, on l1:10")
			r.hears(in(7, changedList("l1", 20, topicB)))
			if run.isMarked {
				r.brings("save l1:20 [b], on d changed_elsewhere")
				r.saves()
				r.brings(start + "on l1:20")
			} else {
				r.brings("save l1:20 [b]", start+"on l1:20")
				r.saves()
			}
			r.hears(in(7, storedList("l1", 21, topicB)))
			r.brings("save l1:21 [b]", "list add "+short+", on l1:21")
			r.saves()
			r.hears(in(7, storedList("l1", 22, topicB, run.topic)))
			r.brings("save l1:22 [b " + short + "], followed " + short + " #40")
		})
	}
}

func TestMailCore_FO29_APageDuringTheSaveBringsItsCopiesOnceAndTheGapNotAgain(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	w.recovers()
	gap := caseGap(1)
	r := coreList(native.SessionListStatusStored, 120)
	r.Gap = &gap
	w.answer(r)
	w.gapIsSaved(gap)
	w.cannotSave()
	w.page(coreGapPage(2, gap, 1, 2))
	w.hasGiven(nameOf(1), nameOf(2))
	w.handles(nameOf(1))
	if len(w.receipts) == 0 || len(w.receipts[len(w.receipts)-1].Gaps) != 0 {
		t.Fatalf("the receipts are %+v, want one without the gap", w.receipts)
	}
	w.passes(5 * time.Second)
	w.gapIsSaved(gap)
	w.persist()
	w.hasGiven(nameOf(1), nameOf(2))
}

func TestFollows_FO30_AMarkAloneBringsNothingBackAtAnOrdinaryCall(t *testing.T) {
	t.Parallel()
	for _, isSaved := range []bool{false, true} {
		t.Run(fmt.Sprintf("the word that a removal is saved %t", isSaved), func(t *testing.T) {
			t.Parallel()
			saved := savedList(10, topicC, topicD)
			saved.wasAsked = true
			r := runsWith(t, saved)
			r.brings("list start, on l1:10")
			r.hears(storedList("l1", 11, topicC, topicD))
			r.brings("save l1:11 [c d]")
			r.saves()
			r.isMarked(true)
			gone := "off c changed_elsewhere, off d changed_elsewhere"
			if isSaved {
				r.beats("l1", 11, namesGone(topicC))
				r.brings("save l1:11 [d], " + cGone)
				r.saves()
				r.brings("list saved c, on l1:11")
				gone = "off d changed_elsewhere"
			} else {
				r.wishes(topicA, false)
				r.brings("list add a, on l1:11")
			}
			r.hears(changedList("l2", 5, topicB))
			r.brings("save l2:5 [b], on b changed_elsewhere, "+gone, "list start, on l2:5")
			r.isMarked(true)
		})
	}
}

func TestFollows_RI5_AnAnswerOfTheConnectionBeforeChangesNothing(t *testing.T) {
	t.Parallel()
	for _, isUp := range []bool{false, true} {
		t.Run(fmt.Sprintf("the next connection stands %t", isUp), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			followed := r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			old := r.f.call.number
			r.f.disconnect()
			if isUp {
				r.f.connect(false, r.now)
				r.brings("list add a, on l1:11")
			}
			r.hearsOf(old, storedList("l1", 12, topicC, topicA))
			r.brings()
			if !isUp {
				r.f.connect(false, r.now)
				r.brings("list add a, on l1:11")
			}
			r.hears(storedList("l1", 13, topicC, topicA))
			r.brings("save l1:13 [c a], " + followed)
		})
	}
}

func TestFollows_LO2_OnlyTheNameOfTheLogChanges(t *testing.T) {
	t.Parallel()
	same := native.SessionListBase{LogID: "l2", ListSeq: 11, Write: callID(11)}
	for _, isRunning := range []bool{true, false} {
		t.Run(fmt.Sprintf("while the program runs %t", isRunning), func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(11, topicC))
			if isRunning {
				r = signedInWith(t, topicC)
				r.beats("l2", 11)
				r.brings("list start")
			} else {
				r.brings("list start, on l1:11")
			}
			r.hears(changedList("l2", 11, topicC))
			r.brings("save l2:11 [c]", "list start, on l2:11")
			r.goesOn(same)
			r.saves()
			if got := r.f.known.at; got == nil || *got != same {
				t.Fatalf("the host keeps the list under %+v, want %+v", got, same)
			}
			r.hears(storedList("l2", 12, topicC))
			r.brings("save l2:12 [c]")
			r.saves()
			r.brings()
			r.countsLiveFrom("l2", 12)
		})
	}
}

func TestMailCore_LO10_ACopyOfTheNewLogGoesLiveOnceTheOwnListIsStoredThere(t *testing.T) {
	t.Parallel()
	for _, context := range []string{"ours", "theirs"} {
		t.Run("the list has the rights "+context, func(t *testing.T) {
			t.Parallel()
			w := signedCoreAt(t, 40)
			comes := func(seq, list uint64) {
				l, whole := coreLive(seq, listNumber{logTwo, list})
				w.c.live(l, whole, w.now)
				w.pump()
			}
			brings := func(seq uint64) {
				p := pageOf(seq, seq)
				p.LogID, p.Copies[0].LogID, p.Through[me] = logTwo, logTwo, spot{Seq: seq, LogID: logTwo, LogSeq: 100 * seq}
				w.page(p)
			}
			w.follows(topicB)
			r := coreList(native.SessionListStatusChanged, 80)
			r.List.LogID, r.ContextID = logTwo, context
			w.answer(r)
			if context == "theirs" {
				if w.tokens != 1 || w.list != nil {
					t.Fatalf("%d tokens are asked for and %+v goes, want one token first", w.tokens, w.list)
				}
				w.reconnects("fresh")
			}
			if w.list == nil || !w.list.Start || w.list.Base == nil || w.list.Base.LogID != logTwo || len(w.list.Add) != 0 {
				t.Fatalf("after the list of the new log %+v goes, want a sign-in on it", w.list)
			}
			comes(41, 80)
			w.hasGiven()
			if w.read != nil {
				t.Fatalf("before the sign-in is stored the read %+v goes", w.read)
			}
			r = coreList(native.SessionListStatusStored, 85)
			r.List.LogID = logTwo
			w.answer(r)
			brings(41)
			w.hasGiven(nameOf(41))
			w.handles(nameOf(41))
			comes(42, 82)
			w.hasGiven(nameOf(41))
			brings(42)
			w.hasGiven(nameOf(41), nameOf(42))
			comes(43, 85)
			w.hasGiven(nameOf(41), nameOf(42), nameOf(43))
			if w.read != nil {
				t.Fatalf("for a copy that went live the read %+v goes", w.read)
			}
		})
	}
}

func TestFollows_LO13_AnOwnStoredListOfAnotherLogNeedsNoSecondSignIn(t *testing.T) {
	t.Parallel()
	for _, isAsked := range []bool{false, true} {
		t.Run(fmt.Sprintf("a heartbeat has asked for it %t", isAsked), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			if isAsked {
				r.beats("l1", 12)
				r.brings("list on l1:11")
			} else {
				r.f.disconnect()
				r.f.renewed("fresh", r.now)
				r.f.connect(true, r.now)
				r.brings("list on l1:11")
			}
			r.hears(storedList("l2", 5, topicC))
			r.brings("save l2:5 [c]")
			r.saves()
			r.now = r.now.Add(time.Minute)
			r.brings()
			r.countsLiveFrom("l2", 5)
		})
	}
}

func TestFollows_LO14_AnotherListStandsUnderTheNumberOfTheLostOne(t *testing.T) {
	t.Parallel()
	const number = uint64(11)
	other := native.SessionListBase{LogID: "l1", ListSeq: number, Write: callID(1000)}
	for topics, news := range map[string]string{
		topicC: "save l1:11 [c], gap",
		topicB: "save l1:11 [b], on b changed_elsewhere, off c changed_elsewhere, gap",
	} {
		for name, run := range map[string]struct {
			finds func(t *testing.T) *followRun
			goes  []string
		}{
			"at a restart": {func(t *testing.T) *followRun {
				r := runsWith(t, savedList(number, topicC))
				r.brings("list start, on l1:11")
				return r
			}, []string{"list start, on l1:11"}},
			"at an own change": {func(t *testing.T) *followRun {
				r := signedInWith(t, topicC)
				r.wishes(topicA, false)
				r.brings("list add a, on l1:11")
				return r
			}, []string{"list add a, on l1:11"}},
			"by a heartbeat": {func(t *testing.T) *followRun {
				r := signedInWith(t, topicC)
				names := func(h *followBeat) { h.write, h.listRead = other.Write, true }
				r.beats("l1", number, names)
				r.beats("l1", number, names)
				r.brings("list on l1:11")
				r.beats("l1", number, names)
				r.brings()
				return r
			}, nil},
		} {
			t.Run(fmt.Sprintf("%s, with the topic %s", name, shortTopics(topics)), func(t *testing.T) {
				t.Parallel()
				r := run.finds(t)
				r.goesOn(listIn("l1", number, 0).SessionListBase)
				a := withGap(changedList("l1", number, topics))
				a.List.Write = other.Write
				r.hears(a)
				r.brings(append([]string{news}, run.goes...)...)
				if len(run.goes) > 0 {
					r.goesOn(other)
				}
				r.saves()
				if at := r.f.known.at; at == nil || *at != other || !r.f.confirmedAt().IsZero() {
					t.Fatalf("the host keeps %+v, confirmed at %s, want %+v and no time", at, r.f.confirmedAt(), other)
				}
			})
		}
	}
}

func TestFollows_LO14_ABaseThatStandsBringsNoGapAndAnUnreadableOneNoList(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.isRefused(native.SessionCallRefusalUnavailable, 1000)
	r.brings()
	if r.f.mail().reads || *r.f.base() != listIn("l1", 10, 0).SessionListBase {
		t.Fatalf("after an unreadable base the session is signed in %t, on %+v", r.f.mail().reads, r.f.base())
	}
	r.now = r.now.Add(time.Second)
	r.brings("list start, on l1:10")
	r.hears(changedList("l1", 12, topicC))
	r.brings("save l1:12 [c]", "list start, on l1:12")
}

func TestFollows_LO16_TheNamesAreWantedWhileTheHostIsAsked(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(changedList("l1", 9, topicB))
	r.brings("asks the host")
	r.beats("l1", 9, wantsNames)
	r.brings()
	r.f.hostList([]followChange{markedChange()}, true, r.now)
	r.brings("save l1:9 [b], on b changed_elsewhere, on c changed_elsewhere")
	r.saves()
	r.brings("list start, on l1:9")
	r.hears(storedList("l1", 10, topicB))
	r.brings("save l1:10 [b]", "list add a c, on l1:10")
}

func TestFollows_FO3_ANewConnectionLeavesThePauseAfterChanged(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(changedList("l1", 12, topicC))
	r.brings("save l1:12 [c]", "list add a, on l1:12")
	r.saves()
	r.hears(changedList("l1", 13, topicC))
	r.brings("save l1:13 [c]")
	r.saves()
	r.now = r.now.Add(2 * time.Second)
	r.f.disconnect()
	r.f.connect(false, r.now)
	r.brings()
	r.now = r.now.Add(3*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add a, on l1:13")
}

func TestFollows_FO5_OnlyTheSaveOfAnAnswersGapEndsTheMark(t *testing.T) {
	t.Parallel()
	const news = "save l1:12 [c], gap, slept, over"
	r := sendsWhole(t, topicC)
	r.hears(withGap(storedList("l1", 12, topicC)))
	r.isMarked(true)
	r.brings(news)
	r.f.isPutOff(r.f.news[0].number, r.now)
	r.isMarked(true)
	r.now = r.now.Add(5 * time.Second)
	r.brings(news)
	r.saves()
	r.isMarked(false)
	r.wishes(topicD, false)
	r.brings("list add d, on l1:12")
	r.hears(withGap(changedList("l1", 20, topicC)))
	r.brings("save l1:20 [c], gap", "list add d, on l1:20")
}

func TestFollows_FO5_EachNoListRenewsTheLastWriteAlone(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	says := func(write string) {
		a := noList()
		a.LastWrite = write
		r.hears(a)
	}
	writes := []string{callID(1), callID(2), "", callID(3)}
	says(writes[0])
	r.brings("save marked")
	r.saves()
	for i, write := range writes {
		if i > 0 {
			says(write)
			r.now = r.now.Add(30 * time.Second)
		}
		r.brings("list start, whole [c], on l1:10")
		if got := r.f.sent.request.LastWrite; got != write {
			t.Fatalf("after no_list with the last write %q the whole list names %q", write, got)
		}
	}
}

func asksForALowerList(t *testing.T) *followRun {
	t.Helper()
	r := signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 9, topicC, topicB))
	r.brings("asks the host")
	return r
}

func TestFollows_FO5_NoHeartbeatPassesTheQuestionAfterALowerList(t *testing.T) {
	t.Parallel()
	r := asksForALowerList(t)
	r.beats("l1", 8)
	r.brings()
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:9 [c b], on b changed_elsewhere")
	r.saves()
	r.brings()
}

func TestFollows_LO16_ANumberFromTheTimeOfTheQuestionStartsNothingAfterIt(t *testing.T) {
	t.Parallel()
	for _, seq := range []uint64{0, 8, 90} {
		t.Run(fmt.Sprintf("list %d", seq), func(t *testing.T) {
			t.Parallel()
			r := asksForALowerList(t)
			r.beats("l1", seq)
			r.brings()
			r.f.hostList(nil, true, r.now)
			r.brings("save l1:9 [c b], on b changed_elsewhere")
			r.saves()
			r.brings()
			r.beats("l1", 90)
			r.brings("list on l1:9")
		})
	}
}

func TestFollows_FO17_ARepeatedAnswerMakesTheSameFollow(t *testing.T) {
	t.Parallel()
	var ids []string
	for _, tries := range []int{1, 3} {
		r := sendsWhole(t, topicC)
		for range tries - 1 {
			r.now = r.now.Add(30 * time.Second)
			r.brings("list start, whole [c], on l1:10")
		}
		r.hears(inLater(storedList("l1", 12), topicC))
		r.brings("save l1:12 [], makes c")
		ids = append(ids, r.f.news[0].changes[0].id)
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("after one try and after three the made follow has the ids %q, want one", ids)
	}
}

func TestFollows_FO19_ARememberedTopicThatDoesNotFitIsToldOnce(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC, topicA, topicB)
	a := storedList("l1", 12, topicC, topicA)
	a.Refused = []native.SessionTopicRefusal{{Topic: topicB, Reason: "list_full"}}
	r.hears(a)
	r.brings("save l1:12 [c a], list_full b #0")
	r.saves()
	if !r.f.mail().reads {
		t.Error("the mail waits for a topic that did not fit")
	}
	r.now = r.now.Add(time.Hour)
	r.brings()
}

func TestFollows_FO21_AnotherWriteUnderTheOwnNumberIsAnotherList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, func(h *followBeat) { h.write = callID(1000) })
	r.brings("list on l1:11")
	a := withGap(changedList("l1", 11, topicB))
	a.List.Write = callID(1000)
	r.hears(a)
	r.brings("save l1:11 [b], on b changed_elsewhere, off c changed_elsewhere, gap")
	r.saves()
	followed := r.wishes(topicD, false)
	r.brings("list add d, on l1:11")
	r.goesOn(a.List.SessionListBase)
	r.hears(storedList("l1", 12, topicB, topicD))
	r.brings("save l1:12 [b d], " + followed)
}

func TestFollows_FO21_AServicesReasonIsToldOnceBesideAnOwnAnswer(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.hears(withoutTopic(storedList("l1", 12, topicA), topicC))
	r.brings()
	r.saves()
	r.brings("save l1:12 [a], "+followed, "list saved c, on l1:12")
	r.saves()
	r.hears(withoutTopic(changedList("l1", 13, topicA), topicC))
	r.brings("save l1:13 [a]", "list saved c, on l1:13")
}

func TestInbox_FO30_APageWithTheGapOfAWaitingAnswerEndsNoMark(t *testing.T) {
	t.Parallel()
	w, gap := newInboxCase(t, 16), caseGap(1)
	w.b.answerGaps = []string{gap.GapID}
	w.page(coreGapPage(0, gap))
	if w.b.isReadToTheEnd() {
		t.Fatal("the page counts as the end of the record while the answer's gap waits for its save")
	}
	w.b.answerGapIsSaved(idsOf(gap)[0])
	w.b.answerGaps = nil
	if !w.b.isReadToTheEnd() {
		t.Fatal("after the save the page does not count as the end of the record")
	}
}

func TestFollows_FO31_NoPageEndsTheMarkWhileAGapWaitsForTheHost(t *testing.T) {
	t.Parallel()
	r := recoversWithTheMark(t)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(withGap(changedList("l1", 3, topicC)))
	r.brings("asks the host")
	r.f.recordIsRead(true)
	r.brings()
	r.isMarked(true)
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:3 [c], off b changed_elsewhere, gap, slept, over", "list add a, on l1:3")
}

func TestMailCore_RI5_APageOfTheConnectionBeforeLeavesNoTrace(t *testing.T) {
	t.Parallel()
	w := signedCoreAt(t, 40)
	w.hears(41)
	old := w.read.number
	w.c.disconnect()
	w.pageOf(old, pageOf(43, 41, 42, 43))
	w.connects("ours")
	if w.read == nil || w.read.request.Reach != 41 || len(w.given) != 0 {
		t.Fatalf("on the next connection the read %+v goes and the host has got %+v, want one that reaches 41 and no copy", w.read, w.given)
	}
	w.page(pageOf(41, 41))
	w.hasGiven(nameOf(41))
}

func TestInbox_LO1_TheReceiptNamesThePlaceOfTheRestoredMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(7)
	p.MailboxID = storeTwo
	w.page(p)
	w.receiptNames(map[string]spot{me: spotOf(7)})
	w.live(7, 8)
	w.receiptStandsAt(spotOf(0))
	w.says(8, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(8)})
}

func TestInbox_LO1_TheSamePlaceInTheRestoredMailboxIsANewOne(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3))
	w.confirms()
	for _, seq := range seqs(4, 8) {
		w.live(seq-1, seq)
	}
	w.beats(boxBeat{store: storeTwo, newest: 9})
	w.pump()
	w.page(pageWith(storeTwo, 3))
	w.receiptsAt(spotOf(3))
	if w.receipt.MailboxID != storeTwo {
		t.Fatalf("the receipt %+v goes, want one for the restored mailbox", w.receipt)
	}
	w.confirms()
	var restored []seenCopy
	for _, seq := range seqs(4, 8) {
		restored = append(restored, numbered(seq+1, nameOf(seq)))
	}
	w.page(pageWith(storeTwo, 9, restored...))
	w.hears("copy 4; copy 5; copy 6; copy 7; copy 8")
	w.says(4, boxHandled)
	w.receiptsAt(spotOf(5))
}

func TestFollows_LO10_AnswersOfTheOldLogChangeNothing(t *testing.T) {
	t.Parallel()
	r, first, second, _, _ := asksTwice(t)
	r.f.otherLog("l2")
	r.hearsOf(first, storedList("l1", 90, topicC, topicA))
	r.brings("list start")
	r.hears(storedList("l2", 12, topicC))
	r.brings("save l2:12 [c]", "list add a b, on l2:12")
	r.saves()
	r.hearsOf(second, storedList("l1", 91, topicC, topicA, topicB))
	r.brings()
	r.countsLiveFrom("l2", 12)
}

func TestFollows_LO10_AnEarlierTryOfTheOpenCallCounts(t *testing.T) {
	t.Parallel()
	r, first, _, a, _ := asksTwice(t)
	r.hearsOf(first, storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], "+a, "list add b, on l1:12")
}

func TestFollows_LO10_AHeartbeatFromBeforeTheAnswerStartsNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	answers := r.f.answers
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.beats("l1", 9, func(h *followBeat) { h.answers = answers })
	r.brings("save l1:12 [c a], " + followed)
	r.saves()
	r.brings()
	r.countsLiveFrom("l1", 11)
}

func TestFollows_LO11_ManyHeartbeatsBringOneRequest(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.beats("l1", 12)
	r.beats("l1", 12)
	r.brings()
	r.hears(changedList("l1", 13, topicC))
	r.brings("save l1:13 [c]")
	r.saves()
	r.now = r.now.Add(time.Minute)
	r.brings()
}

func TestFollows_LO11_ALowerAnswerToAGivenUpCallChangesNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	old := r.f.call.number
	r.f.disconnect()
	r.hearsOf(old, changedList("l1", 9))
	r.brings()
	r.f.connect(false, r.now)
	r.brings("list on l1:11")
}

func TestFollows_LO12_NoListInForceBringsTheOwnBaseAndThenTheWholeList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 0)
	r.brings("list on l1:11")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [c], on l1:11")
	r.hears(withGap(storedList("l1", 12, topicC)))
	r.brings("save l1:12 [c], gap, slept, over")
	r.saves()
	answers := r.f.answers - 1
	for _, seq := range []uint64{0, 9} {
		r.beats("l1", seq, func(h *followBeat) { h.answers = answers })
		r.brings()
	}
}

func TestFollows_LO13_WhatIsLeftAfterChangedDecidesWhetherAListGoes(t *testing.T) {
	t.Parallel()
	t.Run("nothing is left", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 12)
		r.brings("list on l1:11")
		r.hears(changedList("l1", 13, topicC))
		r.brings("save l1:13 [c]")
		r.saves()
		r.beats("l1", 13)
		r.brings()
	})
	t.Run("the word that a removal is saved", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 11, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
		r.saves()
		r.brings("list saved c, on l1:11")
		r.hears(withoutTopic(changedList("l1", 12), topicC))
		r.brings("save l1:12 []", "list saved c, on l1:12")
	})
	t.Run("another log", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 12)
		r.brings("list on l1:11")
		r.hears(changedList("l2", 5, topicC))
		r.brings("save l2:5 [c]", "list start, on l2:5")
	})
}

func inStay(cameBy uint64, a native.SessionListResult) native.SessionListResult {
	a.List.CameBy = cameBy
	return a
}

// TestFollows_MV3_AfterAMoveTheNextStartGoesByWhatTheHostSaved gives each move back a new library, since by rule 25
// such a move ends the one that runs.
func TestFollows_MV3_AfterAMoveTheNextStartGoesByWhatTheHostSaved(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC, topicB)
	saved.cameBy, saved.path = 5, "p1"
	followedThere := []followChange{hostChangeMarked(topicB, 40), hostChangeMarked(topicD, 41)}
	isSettled := func(r *savedRun) {
		r.brings()
		r.hasTold()
		if len(r.waits) != 0 {
			r.Fatalf("%+v waits in the end, want nothing", r.waits)
		}
	}
	for name, run := range map[string]struct {
		runsBefore bool
		unanswered []followChange
		whole      string
		answered   string
		then       []string
	}{
		"the program runs through both moves":      {runsBefore: true, whole: "b d", answered: "followed b #40, followed d #41"},
		"the program is stopped during both moves": {whole: "b d", answered: "followed b #40, followed d #41"},
		"the old side has not answered a follow and an end": {
			runsBefore: true, unanswered: []followChange{hostChange(topicA, false, 30), hostChange(topicC, true, 31)},
			whole: "a b d", answered: "followed a #30, followed b #40, followed d #41", then: []string{"list remove c, on l1:20", "ended c #31"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, base := runsOver(t, saved), "l1:10"
			if run.runsBefore {
				r.brings("list start, path p1, on l1:10")
				r.hears(inStay(5, storedList("l1", 11, topicC, topicB)))
				r.brings("save l1:11 [c b]")
				r.keeps()
				r.brings()
				base = "l1:11"
			}
			r.comesBack(run.unanswered...)
			r.brings("list start, path p1, on " + base)
			r.hears(noListIn(7))
			r.brings("save marked")
			r.keeps()
			r.brings("asks the host")
			r.names(followedThere...)
			r.brings("list start, whole [" + run.whole + "], since the move 7, path p1, on " + base)
			topics := slices.Clone(r.f.sent.request.Add)
			r.hears(inStay(7, storedList("l1", 20, topics...)))
			want := []string{"save l1:20 [" + run.whole + "], " + run.answered}
			if run.then != nil {
				want = append(want, run.then[0])
			}
			r.brings(want...)
			r.keeps()
			if run.then != nil {
				r.hears(inStay(7, storedList("l1", 21, topics...)))
				r.brings("save l1:21 [" + run.whole + "], " + run.then[1])
				r.keeps()
			}
			isSettled(r)
		})
	}
	t.Run("the program stops before the first list of the new stay is saved", func(t *testing.T) {
		t.Parallel()
		r := runsOver(t, saved)
		r.brings("list start, path p1, on l1:10")
		r.hears(noListIn(7))
		r.brings("save marked")
		r.keeps()
		r.brings("asks the host")
		r.names(followedThere...)
		r.brings("list start, whole [b d], since the move 7, path p1, on l1:10")
		r.hears(inStay(7, storedList("l1", 20, topicB, topicD)))
		r.starts()
		r.brings("list start, path p1, on l1:10")
		r.hears(inStay(7, changedList("l1", 20, topicB, topicD)))
		r.brings("asks the host")
		r.names()
		r.brings("save l1:20 [b d]", "list start, path p1, on l1:20")
		r.keeps()
		r.hears(inStay(7, storedList("l1", 21, topicB, topicD)))
		r.brings("save l1:21 [b d]", "list add b d, on l1:21")
		r.keeps()
		r.hears(inStay(7, storedList("l1", 22, topicB, topicD)))
		r.brings("save l1:22 [b d], followed b #40, followed d #41")
		r.keeps()
		isSettled(r)
	})
	t.Run("no list has ever stood here", func(t *testing.T) {
		t.Parallel()
		r := runsOver(t, followRecord{})
		r.brings("list start")
		r.hears(noListIn(7))
		r.brings("save marked")
		r.keeps()
		r.brings("asks the host")
		r.names(hostChangeMarked(topicC, 38), hostChangeMarked(topicB, 39))
		r.brings("list start, whole [c b], since the move 7")
		r.comesBack()
		r.brings("list start")
		r.hears(noListIn(9))
		r.brings("asks the host")
		r.names(followedThere...)
		r.brings("list start, whole [b d], since the move 9")
		r.hears(inStay(9, storedList("l1", 20, topicB, topicD)))
		r.brings("save l1:20 [b d], followed b #40, followed d #41")
		r.keeps()
		isSettled(r)
	})
	for name, saved := range map[string]followRecord{"with a saved list": savedList(10, topicC), "without a saved list": {}} {
		base := map[bool]string{true: ", on l1:10"}[saved.at != nil]
		knowsNothing := func(t *testing.T) *savedRun {
			r := runsOver(t, saved)
			r.brings("list start" + base)
			r.hears(noListIn(7))
			r.brings("save marked")
			r.keeps()
			r.brings("asks the host")
			r.f.hostList(nil, false, r.now)
			r.brings("save gone")
			r.keeps()
			r.brings("list start, whole [], since the move 7" + base)
			r.comesBack()
			r.brings("list start" + base)
			return r
		}
		t.Run("the host had said that it knows none, "+name+", and nobody has a list", func(t *testing.T) {
			t.Parallel()
			r := knowsNothing(t)
			r.hears(noListIn(9))
			r.brings("asks the host")
			r.names(hostChangeMarked(topicD, 41))
			r.brings("list start, whole [d], since the move 9" + base)
			r.hears(inStay(9, storedList("l1", 20, topicD)))
			r.brings("save l1:20 [d], followed d #41")
			r.keeps()
			isSettled(r)
		})
		t.Run("the host had said that it knows none, "+name+", and the service has a list", func(t *testing.T) {
			t.Parallel()
			r := knowsNothing(t)
			r.hears(changedIn(9, 5, topicD))
			r.brings("asks the host")
			r.names(hostChangeMarked(topicD, 41))
			r.brings("save l2:5 [d]", "list start, on l2:5")
			r.keeps()
			r.hasTold()
		})
	}
	for _, stays := range [][2]uint64{{0, 0}, {7, 7}, {0, 7}, {5, 7}, {7, 0}} {
		t.Run(fmt.Sprintf("the start is stored, saved %d and answered %d", stays[0], stays[1]), func(t *testing.T) {
			t.Parallel()
			saved := saved
			saved.cameBy = stays[0]
			r := runsWith(t, saved)
			r.brings("list start, path p1, on l1:10")
			r.hears(inStay(stays[1], storedList("l1", 20, topicB)))
			want := "save l1:20 [b]"
			if stays[0] == stays[1] {
				want += ", off c changed_elsewhere"
			}
			r.brings(want)
		})
	}
}
