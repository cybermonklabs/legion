package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func listIn(log string, seq, cameBy uint64, topics ...string) *native.SessionList {
	return &native.SessionList{SessionListBase: native.SessionListBase{LogID: log, ListSeq: seq, Write: callID(seq)}, ListID: fmt.Sprint(log, ":", seq), CameBy: cameBy, Topics: topics}
}

func startsWith(t *testing.T, saved followed, changes ...followChange) *follows {
	t.Helper()
	f := newFollows(followSearchLimits(), false, saved, changes)
	f.connect(true, boxStart)
	if d := f.next(boxStart); d.list == nil || !d.list.Start || d.list.Whole {
		t.Fatalf("the start is %+v, want a sign-in on the saved base", d.list)
	}
	return f
}

func (f *follows) hearsAt(now time.Time, r native.SessionListResult) followDue {
	f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &r}, now)
	return f.next(now)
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
	return f.next(now)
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
					saved := followed{topics: []string{}, at: base.at, cameBy: base.stay, wasAsked: !isWhole}
					c := followChange{topic: topicC, number: 40, id: "host-c", wasFollowed: proof == "the mark"}
					answer := *base.answer
					isBack := proof == "the mark" || proof == "the mark of an older wish"
					switch proof {
					case "the saved list":
						saved.topics, isBack = []string{topicC}, base.isComparable
					case "the mark of an older wish":
						c.before = []followChange{{topic: topicC, number: 39, wasFollowed: true}}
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
							d = f.next(boxStart)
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
						d = f.next(boxStart)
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
						again := f.next(boxStart.Add(5 * time.Second))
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
						if d = f.next(boxStart); f.pending(topicC) != nil || d.list == nil || !slices.Equal(d.list.Saved, []string{topicC}) || len(d.list.Add) != 0 {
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
	f := startsWith(t, followed{at: &base, topics: []string{}, wasAsked: true})
	marked := followChange{topic: topicC, number: 40, id: "host-c", wasFollowed: true}
	f.hears(native.SessionListStatusChanged, listIn("l2", 20, 0))
	f.hostList([]followChange{marked}, true, boxStart)
	d := f.next(boxStart)
	f.wishes(topicC, false, true, boxStart)
	if d = f.hasSaved(t, d); d.list == nil || !d.list.Start {
		t.Fatalf("after the save %+v goes, want the sign-in", d.list)
	}
	d = f.hears(native.SessionListStatusChanged, listIn("l3", 30, 0))
	if !d.asksHost {
		t.Fatal("under a third log the host is not asked for its topics")
	}
	f.hostList(nil, true, boxStart)
	if d = f.next(boxStart); d.news == nil || len(d.news.takenOn) != 0 || d.list == nil {
		t.Fatalf("the host is to save %+v and %+v goes, want no second notice and the sign-in at once", d.news, d.list)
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
	f := startsWith(t, followed{at: &base, topics: []string{topicC, topicA}})
	var saved followed
	for seq := uint64(11); seq < 14; seq++ {
		if seq == 13 {
			f = startsWith(t, saved)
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
		{"a marked start without the saved base", true, func(f *follows) {
			f.hasSaved(t, f.hears(native.SessionListStatusStored, listIn("l1", 11, 0, topicC)))
			f.otherLog("l2")
			f.hears(native.SessionListStatusStored, listIn("l1", 12, 0, topicC))
		}, listIn("l2", 20, 0), true},
		{"a change of its own under another log", true, func(f *follows) {
			f.hasSaved(t, f.hears(native.SessionListStatusStored, listIn("l1", 11, 0, topicC)))
		}, listIn("l2", 20, 0), true},
		{"a whole list in the same log", false, func(f *follows) {
			d := f.hears(native.SessionListStatusNoList, nil)
			f.isSaved(d.news.number, boxStart)
			f.next(boxStart)
		}, listIn("l1", 20, 0), true},
	} {
		t.Run(run.name, func(t *testing.T) {
			f := startsWith(t, followed{at: &base, topics: []string{topicC}, wasAsked: run.marked}, own)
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
			f := startsWith(t, followed{at: &base, topics: []string{topicA, topicC}, wasAsked: true})
			answer := listIn("l2", 20, stay, topicA)
			if d := f.hears(native.SessionListStatusChanged, answer); !d.asksHost || d.list != nil {
				t.Fatalf("after another log %+v goes, want the question to the host", d)
			}
			f.hostList(nil, false, boxStart)
			d := f.next(boxStart)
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
			f := startsWith(t, followed{at: &base, topics: []string{topicC}, wasAsked: true})
			f.end(boxStart.Add(10 * time.Second))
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
	f := startsWith(t, followed{at: &base, topics: []string{}}, marked)
	d := f.hears(native.SessionListStatusStored, listIn("l1", 11, 0))
	if d.news == nil || len(d.news.takenOn) != 0 || !f.mail().reads {
		t.Fatalf("the host is to save %+v and the reads are open %t, want no notice of C and open reads", d.news, f.mail().reads)
	}
	d = f.hasSaved(t, d)
	if !f.pending(topicC).wasFollowed {
		t.Fatal("a save without a notice of C uses up its mark")
	}
	if d = f.next(boxStart.Add(30 * time.Second)); d.list == nil || !slices.Equal(d.list.Add, []string{topicC}) {
		t.Fatalf("after the wait %+v goes, want the follow of C", d.list)
	}
}

func passiveFollows(t *testing.T) *follows {
	t.Helper()
	base := listIn("l1", 10, 0).SessionListBase
	f := startsWith(t, followed{at: &base, topics: []string{topicC}})
	f.renewed("ours", boxStart)
	f.next(boxStart)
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
		for d := f.next(now); d.list != nil || d.token || d.news != nil; d = f.next(now) {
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
		if d := f.next(boxStart); d.list == nil || d.token {
			t.Fatalf("for another number %+v goes, want the query", d)
		}
		return answers(native.SessionListStatusChanged, context).token
	}
	states := func() {
		f.renewed("ours", boxStart)
		if d := f.next(boxStart); d.list == nil || len(d.list.Add) != 0 {
			t.Fatalf("after the token %+v goes, want the rights alone", d)
		}
	}
	if !othersList("theirs") {
		t.Fatal("the first list under other rights waits")
	}
	states()
	if !answers(native.SessionListStatusChanged, "another").token {
		t.Fatal("a list under a second kind of other rights waits for the first kind's pause")
	}
	states()
	answers(native.SessionListStatusStored, "")
	if !othersList("theirs") {
		t.Fatal("a list that was never stored over theirs begins a pause")
	}
	states()
	if d := answers(native.SessionListStatusNoList, ""); d.list == nil || !d.list.Whole {
		t.Fatalf("after no_list %+v goes, want the whole list", d.list)
	}
	answers(native.SessionListStatusStored, "")
	if !othersList("theirs") {
		t.Fatal("a whole list begins the pause of the rights alone")
	}
	states()
	answers(native.SessionListStatusStored, "")
	if othersList("theirs") {
		t.Fatal("after the stored rights a token is asked for within ten minutes")
	}
	f.beats(followBeat{list: listNumber{"l1", seq + 1}, answers: f.answers}, boxStart)
	if d := f.next(boxStart); d.token || d.list != nil {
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
	if d := f.next(now); d.token || d.list == nil {
		t.Fatalf("for another number %+v goes, want the query at once", d)
	}
	if d := changed("theirs"); !d.token || d.list != nil {
		t.Fatalf("after the other's list %+v goes, want a token first", d)
	}
	f.renewed("ours", now)
	f.next(now)
	for _, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second} {
		if d := changed("theirs"); d.token || d.list != nil {
			t.Fatalf("the list is tried again at once: %+v", d)
		}
		f.beats(followBeat{list: listNumber{"l1", seq + 1}, answers: f.answers}, now)
		if at := f.wake(now); at != now.Add(pause) {
			t.Fatalf("the library wakes after %s, want after %s", at.Sub(now), pause)
		}
		now = now.Add(pause)
		if d := f.next(now.Add(-time.Second)); d.token || d.list != nil {
			t.Fatalf("before the %s are over %+v goes", pause, d)
		}
		if d := f.next(now); d.token || d.list == nil || d.list.Base.ListSeq != seq || d.list.Start || !f.mail().reads {
			t.Fatalf("after %s %+v goes, want the list on number %d without a token", pause, d, seq)
		}
	}
	changed("theirs")
	f.wishes(topicA, false, false, now)
	if d := f.next(now); d.token || d.list == nil || len(d.list.Add) != 0 {
		t.Fatalf("with a change of its own %+v goes, want the rights alone at once", d)
	}
	if d := stored(); d.list == nil || !slices.Equal(d.list.Add, []string{topicA}) {
		t.Fatalf("after the rights %+v goes, want the follow of A", d)
	}
	stored()
	f.beats(followBeat{list: listNumber{"l1", 90}, answers: f.answers}, now)
	f.next(now)
	if d := changed("theirs"); d.token || d.list != nil {
		t.Fatalf("within ten minutes of the last stored rights %+v goes", d)
	}
	now = now.Add(10 * time.Minute)
	if d := f.next(now); !d.token {
		t.Fatalf("ten minutes after the last stored rights %+v goes, want a token", d)
	}
	f.renewed("ours", now)
	f.next(now)
	changed("theirs")
	if at := f.wake(now); at != now.Add(5*time.Second) {
		t.Fatalf("after a stored list the first pause is %s, want 5s", at.Sub(now))
	}
	now = now.Add(5 * time.Second)
	f.next(now)
	if d := changed("ours"); d.token || d.list != nil || f.isWanted(now) {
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
	f.next(now)
	changed()
	f.renewed("ours", now)
	f.next(now)
	for i, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second} {
		if i%2 == 0 {
			changed()
		}
		if at := f.wake(now); at != now.Add(pause) {
			t.Fatalf("after %d tries the next one goes after %s, want after %s", i+1, at.Sub(now), pause)
		}
		now = now.Add(pause)
		if d := f.next(now); d.token || d.list == nil {
			t.Fatalf("after %s %+v goes, want the list", pause, d)
		}
	}
}
