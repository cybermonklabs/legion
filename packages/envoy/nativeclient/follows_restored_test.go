package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func listIn(log string, seq, cameBy uint64, topics ...string) *native.SessionList {
	return &native.SessionList{SessionListBase: native.SessionListBase{LogID: log, ListSeq: seq, Write: callID(seq)}, ListID: fmt.Sprint(log, ":", seq), CameBy: cameBy, Topics: topics}
}

func startsWith(t *testing.T, saved followRecord, changes ...followChange) *follows {
	t.Helper()
	f := newFollows(me, followSearchLimits(), false, saved, changes)
	f.connect(true, boxStart)
	if d := f.next(boxStart, false); d.list == nil || !d.list.Start || d.list.Whole {
		t.Fatalf("the start is %+v, want a sign-in on the saved base", d.list)
	}
	return f
}

func (f *follows) hearsAt(now time.Time, r native.SessionListResult) followDue {
	f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &r}, now)
	return f.next(now, false)
}

func (f *follows) hears(status string, l *native.SessionList) followDue {
	r := native.SessionListResult{Status: status, List: l}
	return f.hearsAt(boxStart, r)
}

func (f *follows) hasSavedAt(t *testing.T, now time.Time, d followDue) followDue {
	t.Helper()
	if d.news == nil {
		t.Fatal("the host has nothing to save")
	}
	f.isSaved(d.news.number, now)
	return f.next(now, false)
}

func (f *follows) hasSaved(t *testing.T, d followDue) followDue {
	t.Helper()
	return f.hasSavedAt(t, boxStart, d)
}

func TestFollows_FO6_WhatProvesThatATopicIsBack(t *testing.T) {
	t.Parallel()
	bases := map[string]struct {
		at           *native.SessionListBase
		stay         uint64
		answer       *native.SessionList
		isComparable bool
	}{
		"no base":         {nil, 0, listIn("l1", 20, 0), true},
		"another log":     {&native.SessionListBase{LogID: "l1", ListSeq: 10}, 0, listIn("l2", 20, 0), true},
		"a higher number": {&native.SessionListBase{LogID: "l1", ListSeq: 30}, 0, listIn("l1", 20, 0), true},
		"another stay":    {&native.SessionListBase{LogID: "l1", ListSeq: 10}, 5, listIn("l1", 20, 7), false},
	}
	for name, base := range bases {
		for _, isWhole := range []bool{true, false} {
			for _, proof := range []string{"the saved list", "the mark", "the mark of an older wish", "nothing", "the service's own word", "a topic that the host has ended"} {
				t.Run(fmt.Sprint(name, "/whole ", isWhole, "/", proof), func(t *testing.T) {
					saved := followRecord{followed: followed{topics: []string{}, at: base.at, cameBy: base.stay}, wasAsked: !isWhole}
					c := followChange{topic: topicC, number: 40, id: "host-c", wasFollowed: proof == "the mark"}
					answer := *base.answer
					isBack := proof == "the mark" || proof == "the mark of an older wish"
					switch proof {
					case "the saved list":
						saved.topics, isBack = []string{topicC}, base.isComparable
					case "the mark of an older wish":
						c.before = []followChange{{topic: topicC, number: 38, wasFollowed: true}, {topic: topicC, ends: true, number: 39}}
					case "the service's own word":
						c.wasFollowed, answer.TakenOff = true, map[string][]string{closedWord: {topicC}}
					}
					want := native.SessionListRequest{Add: []string{topicC}}
					if proof == "a topic that the host has ended" {
						saved.topics, c.ends, c.before = []string{topicC}, true, []followChange{{topic: topicC, number: 39, wasFollowed: true}}
						want = native.SessionListRequest{Remove: []string{topicC}}
					}
					f := startsWith(t, saved)
					if isWhole {
						d := f.hearsAt(boxStart, native.SessionListResult{Status: native.SessionListStatusNoList, CameBy: answer.CameBy})
						if d = f.hasSaved(t, d); d.asksHost {
							f.hostList([]followChange{c}, true, boxStart)
							d = f.next(boxStart, false)
						}
						if d.list == nil || !d.list.Whole {
							t.Fatalf("after no_list %+v goes, want the whole list", d.list)
						}
					}
					d := f.hears(native.SessionListStatusChanged, &answer)
					if isRemembered := base.at != nil && base.stay == answer.CameBy; d.asksHost != (isRemembered || !isWhole) {
						t.Fatalf("the host is asked for its topics %t", d.asksHost)
					}
					if d.asksHost {
						if d.news != nil || d.list != nil {
							t.Fatalf("before the host has given its topics %+v and %+v go", d.news, d.list)
						}
						f.hostList([]followChange{c}, true, boxStart)
						d = f.next(boxStart, false)
					}
					if d.news == nil || d.news.list == nil || (d.news.takenOn[topicC] == changedElsewhere) != isBack || d.news.takenOff[topicC] == changedElsewhere {
						t.Fatalf("the host is to save %+v, want that C is back %t", d.news, isBack)
					}
					if (d.list == nil) != isBack || f.mail().reads {
						t.Fatalf("beside the save %+v goes and the reads are open %t, want a wait %t and no reads", d.list, f.mail().reads, isBack)
					}
					if isBack {
						f.isPutOff(d.news.number, boxStart)
						if !f.pending(topicC).provesFollow() && proof != "the saved list" {
							t.Fatal("a save that failed uses up the mark")
						}
						again := f.next(boxStart.Add(5*time.Second), false)
						if again.news == nil || again.news.takenOn[topicC] != changedElsewhere || again.list != nil {
							t.Fatalf("after the pause %+v and %+v go, want the save alone", again.news, again.list)
						}
						d = f.hasSaved(t, again)
						if f.pending(topicC).provesFollow() {
							t.Fatal("the mark stands after the notice is saved")
						}
					}
					if d.list == nil || !d.list.Start || *d.list.Base != answer.SessionListBase || len(d.list.Add) != 0 {
						t.Fatalf("the sign-in is %+v, want one on the answered base without a change", d.list)
					}
					next := answer
					next.ListSeq++
					d = f.hears(native.SessionListStatusStored, &next)
					if proof == "the service's own word" {
						if d.list != nil {
							t.Fatalf("before the removal is saved %+v goes, want nothing", d.list)
						}
						if n := f.news[0]; len(n.answered) != 1 || n.answered[0].number != 40 {
							t.Fatalf("the save of the removal is %+v, want it to end the host's follow", n)
						}
						f.isSaved(f.news[0].number, boxStart)
						if d = f.next(boxStart, false); f.pending(topicC) != nil || d.list == nil || !slices.Equal(d.list.Saved, []string{topicC}) || len(d.list.Add) != 0 {
							t.Fatalf("after the save %+v goes, want the word that the host has it, and no follow", d.list)
						}
						return
					}
					if d.list == nil || d.list.Start || !slices.Equal(d.list.Add, want.Add) || !slices.Equal(d.list.Remove, want.Remove) || f.pending(topicC).id != "host-c" {
						t.Fatalf("after the sign-in %+v goes, want the host's own change of C", d.list)
					}
				})
			}
		}
	}
}

func TestFollows_FO6_OneLossIsToldOnce(t *testing.T) {
	t.Parallel()
	base := listIn("l1", 10, 0).SessionListBase
	f := startsWith(t, followRecord{followed: followed{at: &base, topics: []string{}}, wasAsked: true})
	marked := followChange{topic: topicC, number: 40, id: "host-c", wasFollowed: true}
	f.hears(native.SessionListStatusChanged, listIn("l2", 20, 0))
	f.hostList([]followChange{marked}, true, boxStart)
	d := f.next(boxStart, false)
	f.wishes(topicC, false, true, boxStart)
	if d = f.hasSaved(t, d); d.list == nil || !d.list.Start {
		t.Fatalf("after the save %+v goes, want the sign-in", d.list)
	}
	d = f.hears(native.SessionListStatusChanged, listIn("l3", 30, 0))
	if !d.asksHost {
		t.Fatal("under a third log the host is not asked for its topics")
	}
	f.hostList(nil, true, boxStart)
	if d = f.next(boxStart.Add(5*time.Second), false); d.news == nil || len(d.news.takenOn) != 0 || d.list == nil {
		t.Fatalf("the host is to save %+v and %+v goes, want no second notice and the sign-in after 5 seconds", d.news, d.list)
	}
}

func TestFollows_FO12_ATakenOffTopicIsToldOnceAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	answer := func(seq uint64) *native.SessionList {
		l := listIn("l1", seq, 0, topicA)
		l.TakenOff = map[string][]string{closedWord: {topicC}}
		return l
	}
	base := listIn("l1", 10, 0).SessionListBase
	f := startsWith(t, followRecord{followed: followed{at: &base, topics: []string{topicC, topicA}}})
	var saved followed
	for seq := uint64(11); seq < 14; seq++ {
		if seq == 13 {
			f = startsWith(t, followRecord{followed: saved})
		}
		d := f.hears(native.SessionListStatusStored, answer(seq))
		want := 0
		if seq == 11 {
			want = 1
		}
		if d.news == nil || d.news.list == nil || len(d.news.takenOff) != want || want == 1 && d.news.takenOff[topicC] != closedWord {
			t.Fatalf("with list %d the host is to save %+v, want %d topics taken off", seq, d.news, want)
		}
		saved = *d.news.list
		goes := d.list
		if d = f.hasSaved(t, d); goes == nil {
			goes = d.list
		}
		if seq == 12 {
			if goes != nil {
				t.Fatalf("after list 12, which names the removal that its call had confirmed, %+v goes at once", goes)
			}
			continue
		}
		if goes == nil || !slices.Equal(goes.Saved, []string{topicC}) {
			t.Fatalf("after list %d %+v goes, want the word that C is saved", seq, goes)
		}
	}
}

func TestFollows_FO6_WhatAddsNothingBack(t *testing.T) {
	t.Parallel()
	base := listIn("l1", 10, 0).SessionListBase
	own := followChange{topic: topicB, number: 40, id: "host-b", wasFollowed: true}
	for _, run := range []struct {
		name   string
		marked bool
		before func(f *follows)
		answer *native.SessionList
		isTold bool
	}{
		{"a start under another log", false, nil, listIn("l2", 20, 0), true},
		{"a start with another stay", false, nil, listIn("l1", 20, 7), false},
		{"a marked start in the same log", true, nil, listIn("l1", 20, 0), true},
		{"a change of its own under another log", true, func(f *follows) {
			f.hasSaved(t, f.hears(native.SessionListStatusStored, listIn("l1", 11, 0, topicC)))
		}, listIn("l2", 20, 0), true},
		{"a whole list in the same log", false, func(f *follows) {
			d := f.hears(native.SessionListStatusNoList, nil)
			f.isSaved(d.news.number, boxStart)
			f.next(boxStart, false)
		}, listIn("l1", 20, 0), true},
	} {
		t.Run(run.name, func(t *testing.T) {
			f := startsWith(t, followRecord{followed: followed{at: &base, topics: []string{topicC}}, wasAsked: run.marked}, own)
			if run.before != nil {
				run.before(f)
			}
			if f.call.number == 0 {
				t.Fatal("no list waits for an answer")
			}
			d := f.hears(native.SessionListStatusChanged, run.answer)
			for d.news != nil && (d.news.list == nil || *d.news.list.at != run.answer.SessionListBase) {
				d = f.hasSaved(t, d)
			}
			if d.asksHost || f.asksHost || f.pending(topicC) != nil {
				t.Fatalf("the host is asked for its topics, or C is added again: %+v", d)
			}
			if d.news == nil || len(d.news.takenOn) != 0 || (d.news.takenOff[topicC] == changedElsewhere) != run.isTold {
				t.Fatalf("the host is to save %+v, want no topic back and that C is gone %t", d.news, run.isTold)
			}
			if len(f.news) != 0 && f.news[0].standsAlone() {
				t.Fatal("the calls wait for a save without a restored topic")
			}
		})
	}
}

func TestFollows_FO4_NotKnownAfterChangedKeepsTheServicesList(t *testing.T) {
	t.Parallel()
	for _, stay := range []uint64{0, 7} {
		t.Run(fmt.Sprint("came by ", stay), func(t *testing.T) {
			base := listIn("l1", 10, 0).SessionListBase
			f := startsWith(t, followRecord{followed: followed{at: &base, topics: []string{topicA, topicC}}, wasAsked: true})
			answer := listIn("l2", 20, stay, topicA)
			if d := f.hears(native.SessionListStatusChanged, answer); !d.asksHost || d.list != nil {
				t.Fatalf("after another log %+v goes, want the question to the host", d)
			}
			f.hostList(nil, false, boxStart)
			d := f.next(boxStart, false)
			if d.news == nil || d.news.gone || d.news.list == nil || !slices.Equal(d.news.list.topics, []string{topicA}) || (d.news.takenOff[topicC] == changedElsewhere) != (stay == 0) || len(d.news.takenOn) != 0 {
				t.Fatalf("the host is to save %+v, want the service's list and that C is gone %t", d.news, stay == 0)
			}
			if d.list == nil || !d.list.Start || d.list.Whole || *d.list.Base != answer.SessionListBase || len(d.list.Add) != 0 {
				t.Fatalf("beside the save %+v goes, want the sign-in on the service's list", d.list)
			}
		})
	}
}

func TestFollows_EN3_TheEndNamesTheListOfALateAnswer(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]*native.SessionList{"a lower number": listIn("l1", 20, 0), "another log": listIn("l2", 40, 0), "another stay": listIn("l1", 40, 7)} {
		t.Run(name, func(t *testing.T) {
			base := listIn("l1", 30, 0).SessionListBase
			f := startsWith(t, followRecord{followed: followed{at: &base, topics: []string{topicC}}, wasAsked: true})
			f.end(boxStart.Add(10*time.Second), endPauseMost)
			d := f.hears(native.SessionListStatusChanged, answer)
			if d.asksHost || d.news != nil || d.list == nil || d.list.End != answer.ListID {
				t.Fatalf("after the end %+v goes, want the end of the list %s alone", d, answer.ListID)
			}
		})
	}
}

func TestFollows_FO17_AMarkedFollowThatWaitsIsNoRestoredTopic(t *testing.T) {
	t.Parallel()
	base := listIn("l1", 10, 0).SessionListBase
	marked := followChange{topic: topicC, number: 40, id: "host-c", wasFollowed: true, at: boxStart.Add(30 * time.Second)}
	f := startsWith(t, followRecord{followed: followed{at: &base, topics: []string{}}}, marked)
	d := f.hears(native.SessionListStatusStored, listIn("l1", 11, 0))
	if d.news == nil || len(d.news.takenOn) != 0 || !f.mail().reads {
		t.Fatalf("the host is to save %+v and the reads are open %t, want no notice of C and open reads", d.news, f.mail().reads)
	}
	d = f.hasSaved(t, d)
	if !f.pending(topicC).wasFollowed {
		t.Fatal("a save without a notice of C uses up its mark")
	}
	if d = f.next(boxStart.Add(30*time.Second), false); d.list == nil || !slices.Equal(d.list.Add, []string{topicC}) {
		t.Fatalf("after the wait %+v goes, want the follow of C", d.list)
	}
}

func passiveFollows(t *testing.T) *follows {
	t.Helper()
	base := listIn("l1", 10, 0).SessionListBase
	f := startsWith(t, followRecord{followed: followed{at: &base, topics: []string{topicC}}})
	f.renewed("ours", boxStart)
	f.next(boxStart, false)
	d := f.hears(native.SessionListStatusStored, listIn("l1", 11, 0, topicC))
	if d = f.hasSaved(t, d); d.list != nil || d.token || !f.mail().reads {
		t.Fatalf("after the start %+v goes, want nothing and open reads", d)
	}
	return f
}

func TestFollows_FO24_TheOthersListComesEveryFiveMinutes(t *testing.T) {
	t.Parallel()
	f := passiveFollows(t)
	seq, context := uint64(11), "ours"
	var tokens, stores []time.Duration
	queries := 0
	for at := time.Second; at <= time.Hour; at += time.Second {
		now := boxStart.Add(at)
		if at%(5*time.Minute) == 0 {
			seq, context = seq+1, "theirs"
		}
		if at%(30*time.Second) == 0 {
			f.beats(followBeat{list: listNumber{"l1", seq}, write: callID(seq), answers: f.answers}, now)
		}
		for d := f.next(now, false); d.list != nil || d.token || d.news != nil; d = f.next(now, false) {
			switch {
			case d.token:
				tokens = append(tokens, at)
				f.renewed("ours", now)
			case d.list != nil && d.list.Base.ListSeq == seq:
				seq, context = seq+1, "ours"
				stores = append(stores, at)
				f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusStored, List: listIn("l1", seq, 0, topicC)}}, now)
			case d.list != nil:
				queries++
				f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusChanged, ContextID: context, List: listIn("l1", seq, 0, topicC)}}, now)
			}
			if d.news != nil {
				f.isSaved(d.news.number, now)
			}
			if !f.mail().reads {
				t.Fatalf("after %s the reads are shut", at)
			}
		}
	}
	apart := func(what string, times []time.Duration) {
		if len(times) < 5 {
			t.Errorf("in an hour there are %d %s: %v", len(times), what, times)
		}
		for i := range times[1:] {
			if d := times[i+1] - times[i]; d < 10*time.Minute || d > 11*time.Minute {
				t.Errorf("the %s come at %v, want each ten minutes after the last", what, times)
			}
		}
	}
	apart("tokens", tokens)
	apart("lists of its own", stores)
	if queries > 3*len(stores) {
		t.Errorf("%d lists are answered with another one, for %d of its own", queries, len(stores))
	}
}

func TestFollows_FO24_OnlyStoredRightsBeginThePauseOfTheirPair(t *testing.T) {
	t.Parallel()
	f := passiveFollows(t)
	seq := uint64(11)
	answers := func(status, context string) followDue {
		seq++
		r := native.SessionListResult{Status: status, ContextID: context, List: listIn("l1", seq, 0, topicC)}
		if status == native.SessionListStatusNoList {
			r.List = nil
		}
		d := f.hearsAt(boxStart, r)
		if d.news == nil {
			t.Fatalf("after %s %+v goes, want a save", status, d)
		}
		again := f.hasSaved(t, d)
		if again.token = again.token || d.token; again.list == nil {
			again.list = d.list
		}
		return again
	}
	othersList := func(context string) (asks bool) {
		seq++
		f.beats(followBeat{list: listNumber{"l1", seq}, answers: f.answers}, boxStart)
		if d := f.next(boxStart, false); d.list == nil || d.token {
			t.Fatalf("for another number %+v goes, want the query", d)
		}
		return answers(native.SessionListStatusChanged, context).token
	}
	states := func(pause time.Duration) {
		f.renewed("ours", boxStart)
		if pause > 0 {
			if d := f.next(boxStart, false); d.list != nil || f.wake(boxStart) != boxStart.Add(pause) {
				t.Fatalf("after the token %+v goes, want the list to wait for %s", d, pause)
			}
		}
		if d := f.next(boxStart.Add(pause), false); d.list == nil || len(d.list.Add) != 0 {
			t.Fatalf("after the token %+v goes, want the rights alone", d)
		}
	}
	if !othersList("theirs") {
		t.Fatal("the first list under other rights waits")
	}
	states(0)
	if !answers(native.SessionListStatusChanged, "another").token {
		t.Fatal("a list under a second kind of other rights waits for the first kind's pause")
	}
	states(5 * time.Second)
	answers(native.SessionListStatusStored, "")
	if !othersList("theirs") {
		t.Fatal("a list that was never stored over theirs begins a pause")
	}
	states(0)
	if d := answers(native.SessionListStatusNoList, ""); d.list == nil || !d.list.Whole {
		t.Fatalf("after no_list %+v goes, want the whole list", d.list)
	}
	answers(native.SessionListStatusStored, "")
	if !othersList("theirs") {
		t.Fatal("a whole list begins the pause of the rights alone")
	}
	states(0)
	answers(native.SessionListStatusStored, "")
	if othersList("theirs") {
		t.Fatal("after the stored rights a token is asked for within ten minutes")
	}
	f.beats(followBeat{list: listNumber{"l1", seq + 1}, answers: f.answers}, boxStart)
	if d := f.next(boxStart, false); d.token || d.list != nil {
		t.Fatalf("a further heartbeat brings %+v within the pause", d)
	}
}

func TestFollows_FO24_ADueListIsTriedAgainUntilItIsStored(t *testing.T) {
	t.Parallel()
	f := passiveFollows(t)
	now, seq := boxStart, uint64(12)
	changed := func(context string) followDue {
		seq++
		d := f.hearsAt(now, native.SessionListResult{Status: native.SessionListStatusChanged, ContextID: context, List: listIn("l1", seq, 0, topicC)})
		if d.list != nil || d.token && d.news == nil {
			return d
		}
		again := f.hasSavedAt(t, now, d)
		again.token = again.token || d.token
		return again
	}
	stored := func() followDue {
		seq++
		d := f.hearsAt(now, native.SessionListResult{Status: native.SessionListStatusStored, List: listIn("l1", seq, 0, topicC)})
		f.isSaved(d.news.number, now)
		return d
	}
	f.beats(followBeat{list: listNumber{"l1", seq}, answers: f.answers}, now)
	if d := f.next(now, false); d.token || d.list == nil {
		t.Fatalf("for another number %+v goes, want the query at once", d)
	}
	if d := changed("theirs"); !d.token || d.list != nil {
		t.Fatalf("after the other's list %+v goes, want a token first", d)
	}
	f.renewed("ours", now)
	f.next(now, false)
	for _, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second} {
		if d := changed("theirs"); d.token || d.list != nil {
			t.Fatalf("the list is tried again at once: %+v", d)
		}
		f.beats(followBeat{list: listNumber{"l1", seq + 1}, answers: f.answers}, now)
		if at := f.wake(now); at != now.Add(pause) {
			t.Fatalf("the library wakes after %s, want after %s", at.Sub(now), pause)
		}
		now = now.Add(pause)
		if d := f.next(now.Add(-time.Second), false); d.token || d.list != nil {
			t.Fatalf("before the %s are over %+v goes", pause, d)
		}
		if d := f.next(now, false); d.token || d.list == nil || d.list.Base.ListSeq != seq || d.list.Start || !f.mail().reads {
			t.Fatalf("after %s %+v goes, want the list on number %d without a token", pause, d, seq)
		}
	}
	changed("theirs")
	f.wishes(topicA, false, false, now)
	if d := f.next(now, false); d.token || d.list == nil || len(d.list.Add) != 0 {
		t.Fatalf("with a change of its own %+v goes, want the rights alone at once", d)
	}
	if d := stored(); d.list == nil || !slices.Equal(d.list.Add, []string{topicA}) {
		t.Fatalf("after the rights %+v goes, want the follow of A", d)
	}
	stored()
	f.beats(followBeat{list: listNumber{"l1", 90}, answers: f.answers}, now)
	f.next(now, false)
	if d := changed("theirs"); d.token || d.list != nil {
		t.Fatalf("within ten minutes of the last stored rights %+v goes", d)
	}
	now = now.Add(10 * time.Minute)
	if d := f.next(now, false); !d.token {
		t.Fatalf("ten minutes after the last stored rights %+v goes, want a token", d)
	}
	f.renewed("ours", now)
	f.next(now, false)
	changed("theirs")
	if at := f.wake(now); at != now.Add(5*time.Second) {
		t.Fatalf("after a stored list the first pause is %s, want 5s", at.Sub(now))
	}
	now = now.Add(5 * time.Second)
	f.next(now, false)
	if d := changed("ours"); d.token || d.list != nil || f.goes(now) {
		t.Fatalf("a list with its own rights still brings %+v", d)
	}
}

func TestFollows_FO24_ATryWithoutAnAnswerCountsToo(t *testing.T) {
	t.Parallel()
	f := passiveFollows(t)
	now, seq := boxStart, uint64(12)
	changed := func() {
		seq++
		d := f.hearsAt(now, native.SessionListResult{Status: native.SessionListStatusChanged, ContextID: "theirs", List: listIn("l1", seq, 0, topicC)})
		if d.news != nil {
			f.hasSavedAt(t, now, d)
		}
	}
	f.beats(followBeat{list: listNumber{"l1", seq + 1}, answers: f.answers}, now)
	f.next(now, false)
	changed()
	f.renewed("ours", now)
	f.next(now, false)
	for i, pause := range []time.Duration{5 * time.Second, 20 * time.Second, 20 * time.Second, 30 * time.Second} {
		if i%2 == 0 {
			changed()
		}
		if at := f.wake(now); at != now.Add(pause) {
			t.Fatalf("after %d tries the next one goes after %s, want after %s", i+1, at.Sub(now), pause)
		}
		now = now.Add(pause)
		if d := f.next(now, false); d.token || d.list == nil {
			t.Fatalf("after %s %+v goes, want the list", pause, d)
		}
	}
}

func TestFollows_FO23_ATokenCountsOnlyWhileTheRightsOfTheListStay(t *testing.T) {
	t.Parallel()
	r := &followRun{t, passiveFollows(t), boxStart}
	under := func(rights string, seq uint64) {
		a := changedList("l1", seq, topicC)
		a.ContextID = rights
		r.hears(a)
	}
	r.beats("l1", 12)
	r.brings("list on l1:11")
	under("theirs", 12)
	r.brings("asks for a token", "save l1:12 [c]")
	r.saves()
	r.f.renewed("ours", r.now)
	r.brings("list on l1:12")
	under("ours", 13)
	r.brings("save l1:13 [c]")
	r.saves()
	r.now = r.now.Add(time.Hour)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:13")
	under("theirs", 14)
	r.brings("asks for a token", "save l1:14 [c]")
	r.f.renewed("ours", r.now)
	r.brings("list on l1:14")
}

func TestFollows_FO24_ALowerListKeepsThePausesOfADueOne(t *testing.T) {
	t.Parallel()
	r := holdsAForeignList(t)
	r.beats("l1", 0)
	r.brings("asks for a token")
	r.f.renewed("ours", r.now)
	r.brings("list on l1:14")
	for i, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second} {
		seq := uint64(9 - i)
		r.hears(foreignList(seq))
		r.brings("asks the host")
		r.f.hostList(nil, false, r.now)
		r.brings("save " + listText("l1", seq, topicC))
		r.saves()
		r.now = r.now.Add(pause - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings(fmt.Sprint("list on l1:", seq))
	}
}

func TestFollows_FO12_AWaitingFollowExplainsATopicThatIsThereAlone(t *testing.T) {
	t.Parallel()
	t.Run("a follow waits, and the topic is gone", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, savedList(10, topicC), hostChangeMarked(topicC, 40))
		r.brings("list start, on l1:10")
		r.hears(changedList("l1", 12))
		r.brings("save l1:12 [], off c changed_elsewhere", "list start, on l1:12")
		r.saves()
		r.hears(storedList("l1", 13))
		r.brings("save l1:13 []", "list add c, on l1:13")
		r.saves()
		r.hears(storedList("l1", 14, topicC))
		r.brings("save l1:14 [c], followed c #40")
	})
	t.Run("an end waits, and the topic is there", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, savedList(10), hostChange(topicC, true, 40))
		r.brings("list start, on l1:10")
		r.hears(changedList("l1", 12, topicC))
		r.brings("save l1:12 [c], on c changed_elsewhere", "list start, on l1:12")
	})
	t.Run("each explains its own side", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, savedList(10, topicC), hostChange(topicC, true, 40), hostChange(topicA, false, 41))
		r.brings("list start, on l1:10")
		r.hears(changedList("l1", 12, topicA))
		r.brings("save l1:12 [a]", "list start, on l1:12")
	})
}

func TestFollows_FO12_WhatAnOwnTryMayHaveBroughtIsNoOneElses(t *testing.T) {
	t.Parallel()
	for _, ends := range []bool{false, true} {
		t.Run(fmt.Sprintf("the last word is an end %t", ends), func(t *testing.T) {
			t.Parallel()
			had, has := []string{}, []string{topicC}
			if !ends {
				had, has = has, had
			}
			r := signedInWith(t, had...)
			first := r.wishes(topicC, !ends)
			r.brings("list " + map[bool]string{false: "remove", true: "add"}[ends] + " c, on l1:11")
			second := r.wishes(topicC, ends)
			r.f.disconnect()
			r.f.connect(false, r.now)
			goes := "list " + map[bool]string{false: "add", true: "remove"}[ends] + " c, on l1:"
			r.brings(goes + "11")
			r.hears(changedList("l1", 12, has...))
			r.brings("save "+listText("l1", 12, has...), goes+"12")
			r.saves()
			r.hears(storedList("l1", 13, had...))
			r.brings("save " + listText("l1", 13, had...) + ", " + first + ", " + second)
		})
	}
}

func TestFollows_FO12_AStartDoesNotKnowWhatWentOutBefore(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10), hostChange(topicC, false, 40), hostChange(topicC, true, 41))
	r.brings("list start, on l1:10")
	r.hears(changedList("l1", 12, topicC))
	r.brings("save l1:12 [c]", "list start, on l1:12")
	r.saves()
	r.isOvertaken(changedList("l1", 14, topicC, topicB), 5*time.Second)
	r.brings("save l1:14 [c b], on b changed_elsewhere", "list start, on l1:14")
}

func TestFollows_FO12_AWholeListWithoutAnAnswerMayHaveBroughtATopic(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicB)
	r.beats("l2", 0)
	r.brings("list start")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicB, false, 40), hostChange(topicA, false, 41)}, true, r.now)
	r.brings("list start, whole [b a]")
	r.wishes(topicA, true)
	r.f.disconnect()
	r.f.connect(false, r.now)
	r.brings("list start, whole [b a]")
	r.hears(changedList("l2", 5, topicB, topicA))
	r.brings("save l2:5 [b a]", "list start, on l2:5")
}

func TestFollows_FO12_AWishThatNoCallHasCarriedBroughtNothing(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		had, has []string
		ends     bool
		says     string
	}{
		"a follow, then an end": {nil, []string{topicC}, true, "on c changed_elsewhere"},
		"an end, then a follow": {[]string{topicC}, nil, false, "off c changed_elsewhere"},
	} {
		for _, isAnswered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, and a call that carried the first one is answered %t", name, isAnswered), func(t *testing.T) {
				t.Parallel()
				r := signedInWith(t, run.had...)
				if isAnswered {
					r.wishes(topicC, !run.ends)
					r.f.next(r.now, false)
					r.hears(changedList("l1", 12, run.had...))
					r.wishes(topicC, run.ends)
					r.f.next(r.now, false)
					r.saves()
				} else {
					r.beats("l1", 12)
					r.brings("list on l1:11")
					r.wishes(topicC, !run.ends)
					r.wishes(topicC, run.ends)
				}
				r.hears(changedList("l1", 13, run.has...))
				if n := r.f.next(r.now, false).news; n == nil || saveText(n) != "save "+listText("l1", 13, run.has...)+", "+run.says {
					t.Fatalf("the host is to save %+v, want that it hears %q", n, run.says)
				}
			})
		}
	}
}

func TestFollows_FO4_NotKnownTellsATopicWhoseFollowWaits(t *testing.T) {
	t.Parallel()
	for _, isMarked := range []bool{false, true} {
		t.Run(fmt.Sprintf("marked %t", isMarked), func(t *testing.T) {
			t.Parallel()
			saved := savedList(10, topicA, topicC)
			saved.wasAsked = true
			c := hostChange(topicC, false, 40)
			c.wasFollowed = isMarked
			r := runsWith(t, saved, c)
			r.brings("list start, on l1:10")
			r.hears(changedList("l2", 20, topicA))
			r.brings("asks the host")
			r.f.hostList(nil, false, r.now)
			r.brings("save l2:20 [a], off c changed_elsewhere", "list start, on l2:20")
			r.saves()
			r.hears(storedList("l2", 21, topicA))
			r.brings("save l2:21 [a]", "list add c, on l2:21")
			r.saves()
			r.hears(storedList("l2", 22, topicA, topicC))
			r.brings("save l2:22 [a c], followed c #40")
		})
	}
}

func TestFollows_FO30_ALaterStartTellsATopicWhoseFollowWaits(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC, topicB)
	r.hears(withGap(inLater(storedList("l1", 12, topicB), topicC)))
	r.brings("save l1:12 [b], makes c, gap, slept, over")
	made := r.f.news[0].changes[0]
	r = runsWith(t, savedList(10, topicC, topicB), made)
	r.brings("list start, on l1:10")
	r.hears(changedList("l1", 13, topicB))
	r.brings("save l1:13 [b], off c changed_elsewhere", "list start, on l1:13")
	r.saves()
	r.hears(storedList("l1", 14, topicB))
	r.now = r.now.Add(30 * time.Second)
	r.brings("save l1:14 [b]", "list add c, on l1:14")
}

func TestFollows_MV2_WhatTheFirstListAfterAMoveCannotTakeOver(t *testing.T) {
	t.Parallel()
	moved := func(t *testing.T, change func(a *native.SessionListResult)) *followRun {
		t.Helper()
		saved := savedList(10, topicC)
		saved.path = "7.l1"
		r := runsWith(t, saved)
		r.brings("list start, path 7.l1, on l1:10")
		a := storedList("l1", 11, topicC, topicA)
		a.Added, a.PathChangeSaved = []string{topicA}, "8.l1"
		change(&a)
		r.hears(a)
		return r
	}
	restarts := func(t *testing.T, r *followRun) *followRun {
		t.Helper()
		n := r.f.news[0]
		again := runsWith(t, followRecord{followed: *n.list}, n.changes...)
		again.brings("list start, path 8.l1, on l1:11")
		again.hears(storedList("l1", 12, topicC, topicA))
		return again
	}
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		r := moved(t, func(a *native.SessionListResult) {
			a.Refused = []native.SessionTopicRefusal{{Topic: topicB, Reason: native.SessionTopicReasonPrivateProject}}
		})
		r.brings("save l1:11 [c a], on a move, private_project b #0")
		again := restarts(t, r)
		r.saves()
		r.brings("list saved a, on l1:11")
		again.brings("save l1:12 [c a]")
		again.saves()
		again.brings()
	})
	t.Run("later", func(t *testing.T) {
		t.Parallel()
		r := moved(t, func(a *native.SessionListResult) { *a = inLater(*a, topicB) })
		r.brings("save l1:11 [c a], on a move, makes b")
		made := r.f.news[0].changes[0].number
		again := restarts(t, r)
		r.saves()
		r.brings("list saved a, on l1:11")
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a]")
		r.saves()
		r.now = r.now.Add(30*time.Second - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings("list add b, on l1:12")
		again.brings("save l1:12 [c a]")
		again.saves()
		again.now = again.now.Add(30 * time.Second)
		again.brings("list add b, on l1:12")
		again.hears(storedList("l1", 13, topicC, topicA, topicB))
		again.brings(fmt.Sprintf("save l1:13 [c a b], followed b #%d", made))
	})
	t.Run("the agent has ended it since", func(t *testing.T) {
		t.Parallel()
		saved := savedList(10, topicC)
		r := runsWith(t, saved, hostChange(topicB, true, 40), hostChange(topicD, true, 41))
		r.brings("list start, on l1:10")
		a := inLater(storedList("l1", 11, topicC), topicB)
		a.Refused = []native.SessionTopicRefusal{{Topic: topicD, Reason: native.SessionTopicReasonPrivateProject}}
		r.hears(a)
		r.brings("save l1:11 [c]", "list remove b d, on l1:11")
	})
}

func TestFollows_MV2_AfterALostAnswerOnlyWhatTheHostDoesNotFollowIsTold(t *testing.T) {
	t.Parallel()
	for _, isSaved := range []bool{false, true} {
		t.Run(fmt.Sprintf("the list before is saved %t", isSaved), func(t *testing.T) {
			t.Parallel()
			saved := savedList(10, topicC)
			saved.path = "7.l1"
			r := runsWith(t, saved)
			r.brings("list start, path 7.l1, on l1:10")
			r.hears(noListIn(7))
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
			r.brings("list start, whole [c], since the move 7, path 7.l1, on l1:10")
			r.f.disconnect()
			r.f.connect(false, r.now)
			r.brings("list start, whole [c], since the move 7, path 7.l1, on l1:10")
			r.hears(changedIn(7, 5, topicC, topicA))
			r.brings("save l2:5 [c a]", "list start, path 7.l1, on l2:5")
			if isSaved {
				r.saves()
			}
			a := native.SessionListResult{Status: native.SessionListStatusStored, List: listIn("l2", 6, 7, topicC, topicA), Added: []string{topicC, topicA}, PathChangeSaved: "8.l2"}
			r.hears(a)
			if !isSaved {
				r.saves()
			}
			r.brings("save l2:6 [c a], on a move", "list add c, saved a, on l2:6")
			r.saves()
			a.List, a.Added, a.PathChangeSaved = listIn("l2", 7, 7, topicC, topicA), nil, ""
			r.hears(a)
			r.brings("save l2:7 [c a], followed c #40")
		})
	}
}

func TestFollows_MV2_TwoStartsBeforeTheWordIsSavedTellATopicOnce(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC)
	saved.wasAsked = true
	r := runsWith(t, saved)
	r.brings("list start, on l1:10")
	r.hears(changedIn(7, 5, topicC, topicA))
	r.brings("asks the host")
	r.f.hostList(nil, true, r.now)
	r.brings("save l2:5 [c a]", "list start, on l2:5")
	r.saves()
	added := func(seq uint64) native.SessionListResult {
		return native.SessionListResult{Status: native.SessionListStatusStored, List: listIn("l2", seq, 7, topicC, topicA), Added: []string{topicC, topicA}, PathChangeSaved: "8.l2"}
	}
	r.hears(added(6))
	r.brings("save l2:6 [c a], on a move", "list saved c a, on l2:6")
	r.beats("l2", 6, wantsNames)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l2:6")
	r.hears(added(7))
	r.saves()
	r.f.next(r.now, false)
	if n := r.f.news[0]; saveText(n) != "save l2:7 [c a]" {
		t.Fatalf("the host is to %s, want the list alone", saveText(n))
	}
}

func TestFollows_MV2_ASaveThatTellsTheMoveAndStandsAloneIsNotToldAgainByTheNext(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	for seq := uint64(12); seq < 14; seq++ {
		r.beats("l1", seq-1, wantsNames)
		r.now = r.now.Add(5 * time.Second)
		r.brings(fmt.Sprintf("list start, on l1:%d", seq-1))
		a := storedList("l1", seq, topicC, topicB)
		a.Added, a.PathChangeSaved = []string{topicB}, "7.l1"
		if seq == 12 {
			a = withGap(a)
		}
		r.hears(a)
	}
	r.saves()
	var told []string
	r.nextList(&told)
	if want := []string{"save l1:12 [c b], on b move, gap", "save l1:13 [c b]"}; !slices.Equal(told, want) {
		t.Fatalf("the host hears %q, want %q", told, want)
	}
}

func TestFollows_MV2_AStartWithoutTheWordHearsOnceWhatWasNotTakenOver(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	a := storedList("l1", 11, topicC)
	a.PathChangeSaved = "8.l1"
	a.Refused = []native.SessionTopicRefusal{{Topic: topicB, Reason: native.SessionTopicReasonNotTakenOver}}
	r.hears(a)
	r.brings("save l1:11 [c], not_taken_over b #0")
	r.saves()
	r.now = r.now.Add(time.Hour)
	r.brings()
	r.beats("l1", 11, wantsNames)
	r.brings("list start, path 8.l1, on l1:11")
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
}

func TestFollows_FO21_AWaitingFollowHidesNoTimeAway(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		wishes func(r *followRun)
		goes   string
	}{
		"a follow waits":                   {func(r *followRun) { r.follows(topicC, true) }, "list add c, on l1:14"},
		"a follow waits, and an end after": {func(r *followRun) { r.follows(topicC, true); r.wishes(topicC, true) }, "list remove c, on l1:14"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			followed := r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			r.hears(storedList("l1", 12, topicC, topicA))
			r.brings("save l1:12 [c a], " + followed)
			run.wishes(r)
			r.f.next(r.now, false)
			r.hears(changedList("l1", 13, topicA))
			r.f.next(r.now, false)
			r.isOvertaken(changedList("l1", 14, topicA, topicC), 5*time.Second)
			r.brings(run.goes)
			r.saves()
			r.brings("save l1:14 [a c], on c changed_elsewhere")
		})
	}
}

func TestFollows_FO12_AnEndThatDidNothingExplainsNoLaterList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + followed)
	r.wishes(topicC, true)
	r.brings("list remove c, on l1:12")
	r.wishes(topicC, false)
	r.hears(changedList("l1", 13, topicC, topicA))
	r.brings("list add c, on l1:13")
	r.isOvertaken(changedList("l1", 14, topicA), 5*time.Second)
	r.brings("list add c, on l1:14")
	r.saves()
	r.brings("save l1:14 [a], off c changed_elsewhere")
}

func TestFollows_FO4_GoneCountsInItsOwnStayAlone(t *testing.T) {
	t.Parallel()
	r := followsNone(t, 7, topicC)
	r.brings("list start, whole [], since the move 7")
	r.hears(changedIn(0, 5, topicB))
	r.brings("asks the host")
	r.f.hostList(nil, true, r.now)
	r.brings("save l2:5 [b]", "list start, on l2:5")
}

func TestFollows_MV2_ARestartKeepsWhatCameWithoutAWord(t *testing.T) {
	t.Parallel()
	for _, isStopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("the program starts again %t", isStopped), func(t *testing.T) {
			t.Parallel()
			saved := savedList(10, topicC)
			saved.path = "7.l1"
			r := runsWith(t, saved)
			r.brings("list start, path 7.l1, on l1:10")
			r.hears(noListIn(7))
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
			r.brings("list start, whole [c], since the move 7, path 7.l1, on l1:10")
			r.f.disconnect()
			r.f.connect(false, r.now)
			r.f.next(r.now, false)
			r.hears(changedIn(7, 5, topicC, topicA))
			r.brings("save l2:5 [c a]", "list start, path 7.l1, on l2:5")
			list := *r.f.news[0].list
			r.saves()
			if isStopped {
				r = runsWith(t, followRecord{followed: list, wasAsked: true}, hostChange(topicC, false, 40))
				r.brings("list start, path 7.l1, on l2:5")
			}
			a := native.SessionListResult{Status: native.SessionListStatusStored, List: listIn("l2", 6, 7, topicC, topicA), Added: []string{topicC, topicA}, PathChangeSaved: "8.l2"}
			r.hears(a)
			r.brings("save l2:6 [c a], on a move", "list add c, saved a, on l2:6")
		})
	}
}

func TestFollows_MV2_OneRefusalOfTheOldPathIsToldOnce(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	notTaken := func(seq uint64) native.SessionListResult {
		a := storedList("l1", seq, topicC)
		a.PathChangeSaved = "8.l1"
		a.Refused = []native.SessionTopicRefusal{{Topic: topicB, Reason: native.SessionTopicReasonNotTakenOver}}
		return a
	}
	r.hears(notTaken(11))
	r.brings("save l1:11 [c], not_taken_over b #0")
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11")
	r.hears(notTaken(12))
	r.brings()
	r.saves()
	r.brings("save l1:12 [c]")
}

func TestFollows_FO6_AMarkedStartWithoutABaseAsksTheHost(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC)
	saved.wasAsked = true
	r := runsWith(t, saved)
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	r.saves()
	r.beats("l2", 0)
	r.brings("list start")
	r.hears(changedList("l2", 5))
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.brings("save l2:5 [], on c changed_elsewhere")
	r.saves()
	r.brings("list start, on l2:5")
}

func TestFollows_FO21_WhatATimeAwayIsToldBesideAnOwnFollow(t *testing.T) {
	t.Parallel()
	misses := func(t *testing.T) (r *followRun, followed string) {
		r = behindASlowSave(t, topicB, topicC)
		r.wishes(topicD, false)
		r.f.next(r.now, false)
		r.hears(changedList("l1", 13, topicB))
		return r, r.wishes(topicC, false)
	}
	t.Run("the follow is stored while the topic is missing", func(t *testing.T) {
		t.Parallel()
		r, followed := misses(t)
		r.isRefused(native.SessionCallRefusalUnavailable, 1000)
		r.now = r.now.Add(time.Second)
		r.f.next(r.now, false)
		r.hears(storedList("l1", 14, topicB, topicC, topicD))
		r.saves()
		if due := r.f.next(r.now, false); due.news == nil || due.news.takenOn[topicC] != "" || !strings.Contains(saveText(due.news), followed) {
			t.Fatalf("%+v comes, want that C is followed and nothing else of it", due.news)
		}
	})
	t.Run("the topic is back before the follow is stored", func(t *testing.T) {
		t.Parallel()
		r, followed := misses(t)
		r.f.next(r.now, false)
		r.isOvertaken(changedList("l1", 14, topicB, topicC), 5*time.Second)
		r.f.next(r.now, false)
		r.hears(storedList("l1", 15, topicB, topicC, topicD))
		r.saves()
		if due := r.f.next(r.now, false); due.news == nil || due.news.takenOn[topicC] != changedElsewhere || !strings.Contains(saveText(due.news), followed) {
			t.Fatalf("%+v comes, want that C is back and that it is followed", due.news)
		}
	})
	t.Run("a try without an answer can have brought it", func(t *testing.T) {
		t.Parallel()
		r, _ := misses(t)
		r.f.next(r.now, false)
		r.now = r.now.Add(10 * time.Second)
		r.f.next(r.now, false)
		r.hears(changedList("l1", 14, topicB, topicC))
		r.saves()
		if due := r.f.next(r.now, false); due.news == nil || due.news.takenOn[topicC] != "" {
			t.Fatalf("%+v comes, want no word on C", due.news)
		}
	})
	t.Run("the service takes it off, with a reason", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB, topicC)
		r.wishes(topicD, false)
		r.f.next(r.now, false)
		r.hears(changedList("l1", 13, topicB))
		r.f.next(r.now, false)
		r.hears(withoutTopic(changedList("l1", 14, topicB), topicC))
		r.saves()
		if due := r.f.next(r.now, false); due.news == nil || due.news.takenOff[topicC] != closedWord {
			t.Fatalf("%+v comes, want the service's reason for C", due.news)
		}
	})
}

func TestFollows_MV2_ATopicThatTheAgentFollowsIsNoTopicWithoutAWord(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC, topicA)
	saved.untold = []string{topicA}
	r := runsWith(t, saved)
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC, topicA))
	r.brings("save l1:11 [c a]")
	r.saves()
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + followed)
	r.saves()
	r.beats("l1", 12, wantsNames)
	r.brings("list start, on l1:12")
	a := storedList("l1", 13, topicC, topicA)
	a.Added, a.PathChangeSaved = []string{topicA}, "9.l1"
	r.hears(a)
	r.brings("save l1:13 [c a]", "list saved a, on l1:13")
}

func TestFollows_FO21_AnOwnFollowThatIsStoredIsNoOneElses(t *testing.T) {
	t.Parallel()
	r := behindASlowSave(t, topicB)
	r.wishes(topicD, false)
	r.f.next(r.now, false)
	r.hears(changedList("l1", 13, topicB, topicC))
	followed := r.wishes(topicC, false)
	r.isRefused(native.SessionCallRefusalUnavailable, 1000)
	r.now = r.now.Add(time.Second)
	r.f.next(r.now, false)
	r.hears(storedList("l1", 14, topicB, topicC, topicD))
	r.saves()
	if due := r.f.next(r.now, false); due.news == nil || len(due.news.takenOn) != 0 || !strings.Contains(saveText(due.news), followed) {
		t.Fatalf("%+v comes, want that C is followed and nothing else of it", due.news)
	}
}

func TestFollows_FO12_AListEndsWhatAnEarlierTryCanHaveBrought(t *testing.T) {
	t.Parallel()
	r := behindASlowSave(t, topicB, topicC)
	r.wishes(topicD, false)
	r.f.next(r.now, false)
	r.hears(changedList("l1", 13, topicB))
	r.wishes(topicC, false)
	r.f.next(r.now, false)
	r.now = r.now.Add(5 * time.Second)
	r.f.next(r.now, false)
	r.isOvertaken(changedList("l1", 14, topicB), 5*time.Second)
	r.f.next(r.now, false)
	r.hears(changedList("l1", 15, topicB, topicC))
	r.saves()
	if due := r.f.next(r.now, false); due.news == nil || due.news.takenOn[topicC] != changedElsewhere {
		t.Fatalf("%+v comes, want that C is back: list 14 shows that no earlier try had brought it", due.news)
	}
}

func TestFollows_FO18_AHeartbeatAfterTheEndTellsNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.f.end(r.now.Add(20*time.Second), endPauseMost)
	r.beats("l1", 11, namesGone(topicC))
	if due := r.f.next(r.now, false); due.news != nil || due.list == nil || due.list.End == "" {
		t.Fatalf("after the end %+v comes, want the end of the list alone", due)
	}
}

func TestFollows_FO21_ARefusalTakesThePlaceOfALoss(t *testing.T) {
	t.Parallel()
	r := behindASlowSave(t, topicB, topicC)
	r.wishes(topicD, false)
	r.f.next(r.now, false)
	r.hears(changedList("l1", 13, topicB))
	followed := r.wishes(topicC, false)
	r.f.next(r.now, false)
	r.isOvertaken(changedList("l1", 14, topicB, topicC), 5*time.Second)
	r.f.next(r.now, false)
	a := storedList("l1", 15, topicB, topicD)
	a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: closedWord}}
	r.hears(a)
	r.saves()
	if due := r.f.next(r.now, false); due.news == nil || len(due.news.takenOff)+len(due.news.takenOn) != 0 || !strings.Contains(saveText(due.news), strings.Replace(followed, "followed", closedWord, 1)) {
		t.Fatalf("%+v comes, want the refusal of C and nothing else of it", due.news)
	}
}

func TestFollows_FO21_ATopicThatCameWithoutAWordIsToldOnceItIsGone(t *testing.T) {
	t.Parallel()
	for _, starts := range []bool{false, true} {
		t.Run(fmt.Sprintf("the program starts again %t", starts), func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicB))
			r.brings("list start, on l1:10")
			r.hears(changedIn(7, 5, topicB, topicC))
			r.brings("save l2:5 [b c]", "list start, on l2:5")
			r.saves()
			if starts {
				r = runsWith(t, followRecord{followed: r.f.known.followed})
				r.brings("list start, on l2:5")
			}
			a := changedIn(7, 6, topicB)
			a.Status = native.SessionListStatusStored
			r.hears(a)
			r.brings("save l2:6 [b], off c changed_elsewhere")
		})
	}
	t.Run("both lists wait behind one save", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB)
		r.wishes(topicD, false)
		r.f.next(r.now, false)
		r.hears(changedIn(7, 5, topicB, topicC))
		r.f.next(r.now, false)
		r.isOvertaken(changedIn(7, 6, topicB), 5*time.Second)
		r.saves()
		if due := r.f.next(r.now, false); due.news == nil || len(due.news.takenOff)+len(due.news.takenOn) != 0 {
			t.Fatalf("%+v comes, want no word on C, which the host never had", due.news)
		}
	})
}

func TestFollows_FO4_GoneForgetsWhatCameWithoutAWord(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC, topicD)
	saved.untold, saved.wasAsked = []string{topicD}, true
	r := runsWith(t, saved)
	r.brings("list start, on l1:10")
	r.hears(noListIn(6))
	r.f.next(r.now, false)
	r.f.hostList(nil, false, r.now)
	r.brings("save gone")
	r.saves()
	r.brings("list start, whole [], since the move 6, on l1:10")
	a := changedIn(6, 14, topicD)
	a.List.LogID = "l1"
	r.hears(a)
	r.brings("save l1:14 [d], on d changed_elsewhere", "list start, on l1:14")
}

func TestFollows_FO17_AnEndLeavesNoFollowOfTheLibrarysOwn(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.beats("l1", 10, namesGone(topicA))
	r.brings("save l1:10 [c], off a " + closedWord)
	r.hears(inLater(storedList("l1", 11), topicC))
	r.wishes(topicC, true)
	r.brings("list remove c, on l1:11")
	r.hears(storedList("l1", 12))
	r.saves()
	if due := r.f.next(r.now, false); due.news == nil || len(due.news.changes) != 0 || len(due.news.answered) != 2 {
		t.Fatalf("%+v comes, want both answers and no follow to keep", due.news)
	}
}

func TestFollows_FO21_WhatAnOwnTryBroughtInSilenceGoesInSilenceUntilItIsSaved(t *testing.T) {
	t.Parallel()
	for _, believes := range []bool{false, true} {
		for _, isJoined := range []bool{false, true} {
			t.Run(fmt.Sprintf("the agent believes that it is on %t, both lists behind one save %t", believes, isJoined), func(t *testing.T) {
				t.Parallel()
				r := signedInWith(t, topicD)
				if isJoined {
					r.beats("l1", 11, namesGone(topicB))
					r.f.next(r.now, false)
				}
				r.f.wishes(topicC, false, believes, r.now)
				r.f.next(r.now, false)
				r.now = r.now.Add(5 * time.Second)
				r.f.next(r.now, false)
				r.hears(changedList("l1", 12, topicD, topicC))
				r.f.next(r.now, false)
				if !isJoined {
					r.saves()
				}
				r.now = r.now.Add(5 * time.Second)
				r.f.next(r.now, false)
				r.hears(changedList("l1", 13, topicD))
				if isJoined {
					r.saves()
				}
				want := map[bool]string{false: "save l1:13 [d]", true: "save l1:13 [d], off c changed_elsewhere"}[believes || !isJoined]
				if due := r.f.next(r.now, false); due.news == nil || saveText(due.news) != want {
					t.Fatalf("%+v comes, want %q", due.news, want)
				}
			})
		}
	}
}
