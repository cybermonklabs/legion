package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const topicD = "notifications.d"

type followRun struct {
	*testing.T
	f   *follows
	now time.Time
}

func savedList(seq uint64, topics ...string) followed {
	return followed{topics: topics, at: &native.SessionListBase{LogID: "l1", ListSeq: seq, Write: callID(seq)}, listID: "saved"}
}

func runsWith(t *testing.T, saved followed, changes ...followChange) *followRun {
	t.Helper()
	r := &followRun{t, newFollows(followSearchLimits(), false, saved, changes), boxStart}
	r.f.connect(true, r.now)
	return r
}

func signedInWith(t *testing.T, topics ...string) *followRun {
	t.Helper()
	r := runsWith(t, savedList(10, topics...))
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topics...))
	r.brings("save " + listText("l1", 11, topics...))
	r.saves()
	return r
}

func sendsWhole(t *testing.T, topics ...string) *followRun {
	t.Helper()
	r := runsWith(t, savedList(10, topics...))
	r.brings("list start, on l1:10")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [" + shortTopics(topics...) + "], on l1:10")
	return r
}

func shortTopics(topics ...string) string {
	return strings.ReplaceAll(strings.Join(topics, " "), "notifications.", "")
}

func listText(logID string, seq uint64, topics ...string) string {
	return fmt.Sprintf("%s:%d [%s]", logID, seq, shortTopics(topics...))
}

func storedList(logID string, seq uint64, topics ...string) native.SessionListResult {
	return native.SessionListResult{Status: native.SessionListStatusStored, List: listIn(logID, seq, 0, topics...)}
}

func changedList(logID string, seq uint64, topics ...string) native.SessionListResult {
	return native.SessionListResult{Status: native.SessionListStatusChanged, List: listIn(logID, seq, 0, topics...)}
}

func noList() native.SessionListResult {
	return native.SessionListResult{Status: native.SessionListStatusNoList}
}

func withGap(a native.SessionListResult) native.SessionListResult {
	gap := caseGap(7)
	a.Gap = &gap
	return a
}

func (r *followRun) hears(a native.SessionListResult) {
	r.Helper()
	if r.f.call.number == 0 {
		r.Fatal("an answer comes, and no list is out")
	}
	r.f.answered(r.f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &a}, r.now)
}

func (r *followRun) isRefused(code string, retryAfterMs uint64) {
	r.f.answered(r.f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: code, RetryAfterMs: retryAfterMs}}, r.now)
}

func (r *followRun) wishes(topic string, ends bool) (answered string) {
	word := map[bool]string{false: "followed", true: "ended"}[ends]
	return fmt.Sprintf("%s %s #%d", word, shortTopics(topic), r.f.wishes(topic, ends, false, r.now))
}

func hostChange(topic string, ends bool, number uint64) followChange {
	return followChange{topic: topic, ends: ends, number: number, id: fmt.Sprint("host ", number), since: boxStart}
}

func (r *followRun) saves() {
	r.Helper()
	if !r.f.given {
		r.Fatal("the host has nothing to save")
	}
	r.f.isSaved(r.f.news[0].number, r.now)
}

func (r *followRun) beats(logID string, seq uint64, more ...func(*followBeat)) {
	h := followBeat{list: listNumber{logID, seq}, write: callID(seq), answers: r.f.answers, sent: r.now}
	for _, change := range more {
		change(&h)
	}
	r.f.beats(h, r.now)
}

func (r *followRun) brings(want ...string) {
	r.Helper()
	due := r.f.next(r.now)
	var got []string
	if due.asksHost {
		got = append(got, "asks the host")
	}
	if due.token {
		got = append(got, "asks for a token")
	}
	if due.news != nil {
		got = append(got, saveText(due.news))
	}
	for _, wait := range due.waits {
		got = append(got, fmt.Sprintf("%s waits for %s", shortTopics(wait.topic), r.now.Sub(wait.since)))
	}
	if due.refused != "" {
		got = append(got, "refused: "+due.refused)
	}
	if due.list != nil {
		var w followWorld
		w.notes(*due.list)
		got = append(got, "list "+w.calls[0])
	}
	if !slices.Equal(got, want) {
		r.Fatalf("now comes\n%q, want\n%q", got, want)
	}
}

func saveText(n *followNews) string {
	var words []string
	add := func(when bool, format string, args ...any) {
		if when {
			words = append(words, fmt.Sprintf(format, args...))
		}
	}
	add(n.gone, "gone")
	add(n.listWasAsked, "marked")
	if n.list != nil {
		at := n.list.at
		if at == nil {
			at = &native.SessionListBase{LogID: "nowhere"}
		}
		add(true, "%s", listText(at.LogID, at.ListSeq, n.list.topics...))
		for _, t := range slices.Sorted(maps.Keys(n.takenOn)) {
			add(true, "on %s %s", shortTopics(t), n.takenOn[t])
		}
		for _, t := range slices.Sorted(maps.Keys(n.takenOff)) {
			add(true, "off %s %s", shortTopics(t), n.takenOff[t])
		}
	}
	for _, a := range n.answered {
		word := map[bool]string{false: "followed", true: "ended"}[a.ends]
		if a.refused != nil {
			word = a.refused.Reason
		}
		add(true, "%s %s #%d", word, shortTopics(a.topic), a.number)
	}
	for _, c := range n.changes {
		add(true, "makes %s", shortTopics(c.topic))
	}
	add(n.gap != nil, "gap")
	add(n.followsSlept, "slept")
	add(n.listAskIsOver, "over")
	return "save " + strings.Join(words, ", ")
}

func TestFollows_FO4_AfterGoneTheOldListIsNoneToCompareWith(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l2", 0)
	r.brings("list start")
	r.hears(noList())
	r.brings("asks the host")
	r.f.hostList(nil, false, r.now)
	r.brings("save gone, marked")
	r.brings()
	r.saves()
	r.brings("list start, whole []")
	r.hears(storedList("l2", 6))
	r.brings("save l2:6 []")
	r.saves()
	r.beats("l2", 7)
	r.brings("list on l2:6")
	r.hears(changedList("l2", 7, topicB))
	r.brings("save l2:7 [b], on b changed_elsewhere")
}

func TestFollows_LO2_OnANewLogNoListAsksTheHostOnceItHasSaved(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC, topicB)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicB, topicA))
	r.brings("save l1:12 [c b a], " + followed)
	ended := r.wishes(topicB, true)
	r.beats("l2", 0)
	r.brings("list start")
	r.hears(noList())
	r.brings()
	r.saves()
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicC, false, 40), hostChange(topicA, false, 41), *r.f.pending(topicB)}, true, r.now)
	r.brings("list start, whole [c a]")
	r.hears(withGap(storedList("l2", 6, topicC, topicA)))
	r.brings("save l2:6 [c a], followed c #40, followed a #41, gap, slept, over", "list remove b, on l2:6")
	r.saves()
	r.hears(storedList("l2", 7, topicC, topicA))
	r.brings("save l2:7 [c a], " + ended)
}

func TestFollows_FO7_AfterTheLongCallFollowsGoTogetherAgain(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.wishes(topicB, false)
	ended := r.wishes(topicC, true)
	r.brings("list add a b, remove c, on l1:11")
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	r.brings("list remove c, on l1:11")
	r.hears(storedList("l1", 12))
	r.brings("save l1:12 [], "+ended, "list add a, on l1:12")
	r.hears(storedList("l1", 13, topicA))
	r.brings("list add b, on l1:13")
	r.hears(storedList("l1", 14, topicA, topicB))
	r.wishes(topicC, false)
	r.wishes(topicD, false)
	r.brings("list add c d, on l1:14")
}

func TestFollows_FO14_EachWordIsAnsweredWithTheNewestOne(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	words := []string{r.wishes(topicA, false)}
	r.brings("list add a, on l1:11")
	words = append(words, r.wishes(topicA, true), r.wishes(topicA, false))
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a]", "list add a, on l1:12")
	r.saves()
	words = append(words, r.wishes(topicA, false))
	r.hears(storedList("l1", 13, topicC, topicA))
	r.brings("save l1:13 [c a]", "list add a, on l1:13")
	r.saves()
	r.hears(storedList("l1", 14, topicC, topicA))
	r.brings("save l1:14 [c a], " + strings.Join(words, ", "))
	r.saves()
	r.brings()
}

func TestFollows_FO17_AHostsEndSettlesTheMadeFollowAfterACrash(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10), hostChange(topicC, false, 90), hostChange(topicC, true, 3))
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11))
	r.brings("save l1:11 []", "list remove c, on l1:11")
	r.saves()
	r.hears(storedList("l1", 12))
	r.brings("save l1:12 [], followed c #90, ended c #3")
}

func TestFollows_FO17_TheHostsTopicsOfAWholeListAreAnsweredOnce(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followed{})
	r.brings("list start")
	r.hears(noList())
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicC, false, 40), hostChange(topicA, false, 41), hostChange(topicB, false, 42)}, true, r.now)
	r.brings("list start, whole [c a b]")
	a := storedList("l1", 5, topicB)
	a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}
	a.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: "list_full"}}
	r.hears(a)
	r.brings("save l1:5 [b], list_full a #41, followed b #42")
	r.saves()
	r.now = r.now.Add(30*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add c, on l1:5")
	r.hears(storedList("l1", 6, topicB, topicC))
	r.brings("save l1:6 [b c], followed c #40")
}

func TestFollows_FO17_AFollowThatWaitsTakesThePlaceOfAMadeOne(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC, topicB)
	followed := r.wishes(topicC, false)
	a := storedList("l1", 12, topicB)
	a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}
	r.hears(a)
	r.brings("save l1:12 [b]")
	r.saves()
	r.now = r.now.Add(30*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add c, on l1:12")
	r.hears(storedList("l1", 13, topicB, topicC))
	r.brings("save l1:13 [b c], " + followed)
}

func TestFollows_FO17_AnEndWaitsForNoTopicInLater(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC, topicA, topicB)
	r.wishes(topicC, true)
	r.wishes(topicA, true)
	a := storedList("l1", 12, topicB)
	a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}
	a.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: "list_full"}}
	r.hears(a)
	r.brings("save l1:12 [b]", "list remove c a, on l1:12")
}

func TestFollows_FO17_AMadeFollowHasTheIdOfItsListAndTopic(t *testing.T) {
	t.Parallel()
	ids := map[string]string{}
	for _, run := range []struct{ list, topic, other string }{{"i1", topicC, topicB}, {"i2", topicC, topicB}, {"i1", topicB, topicC}} {
		r := sendsWhole(t, topicC, topicA, topicB)
		r.wishes(topicD, false)
		a := storedList("l1", 12, run.other)
		a.List.ListID = run.list
		a.Later = &native.SessionTopicsLater{Topics: []string{run.topic}, RetryAfterMs: 30000}
		a.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: "list_full"}}
		r.hears(a)
		topic := shortTopics(run.topic)
		r.brings("save "+listText("l1", 12, run.other)+", list_full a #0, makes "+topic, "list add d, on l1:12")
		id := r.f.news[0].changes[0].id
		if other, known := ids[id]; known {
			t.Errorf("the made follow of %+v has the id of %s", run, other)
		}
		ids[id] = fmt.Sprintf("%+v", run)
		r.now = r.now.Add(30 * time.Second)
		r.brings("list add " + topic + " d, on l1:12")
	}
}

func TestFollows_ThePathsWordGoesBackAsTheHostHasSavedIt(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC)
	saved.path = "7.l1"
	r := runsWith(t, saved)
	r.brings("list start, path 7.l1, on l1:10")
	a := storedList("l1", 11, topicC)
	a.PathChangeSaved = "8.l1"
	r.hears(a)
	r.beats("l1", 11, func(h *followBeat) { h.names = true })
	r.brings("save l1:11 [c]", "list start, path 7.l1, on l1:11")
	if got := r.f.news[0].list.path; got != "8.l1" {
		t.Fatalf("the word %q is saved, want the answer's 8.l1", got)
	}
	r.saves()
	r.hears(changedList("l1", 12, topicC))
	r.brings("save l1:12 [c]", "list start, path 8.l1, on l1:12")
	if got := r.f.news[0].list.path; got != "8.l1" {
		t.Fatalf("an answer without the word saves %q, want 8.l1 kept", got)
	}
}

func TestFollows_LO13_ChangedStoresNoNewRights(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.f.connect(true, r.now)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 12, topicC))
	r.brings("save l1:12 [c]", "list on l1:12")
	if r.f.mail().reads {
		t.Error("mail is read before a list stands under the new rights")
	}
	r.hears(storedList("l1", 13, topicC))
	if m := r.f.mail(); !m.reads || m.first != (listNumber{"l1", 13}) {
		t.Errorf("after the list under the new rights the mailbox gets %+v, want reads and the first list 13", m)
	}
}

func TestFollows_FO23_EachForeignListNeedsAFreshTokenForAChange(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.f.renewed("ours", r.now)
	r.brings("list on l1:11")
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	for seq := uint64(13); seq < 17; seq += 2 {
		foreign := changedList("l1", seq, topicC)
		foreign.ContextID = "theirs"
		r.hears(foreign)
		r.brings("asks for a token", "save "+listText("l1", seq, topicC))
		r.saves()
		r.brings()
		r.f.renewed("ours", r.now)
		r.brings("list on l1:" + fmt.Sprint(seq))
		r.hears(storedList("l1", seq+1, topicC))
		r.brings("save "+listText("l1", seq+1, topicC), fmt.Sprintf("list add a, on l1:%d", seq+1))
		r.saves()
	}
	r.hears(storedList("l1", 17, topicC, topicA))
	r.brings("save l1:17 [c a], " + followed)
	r.saves()
	r.brings()
}

func TestFollows_FO14_TheWholeListsRefusalIsNoAnswerToAWaitingWish(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC, topicA)
	followed := r.wishes(topicA, false)
	a := storedList("l1", 12, topicC)
	a.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: "list_full"}}
	r.hears(a)
	r.brings("save l1:12 [c], list_full a #0", "list add a, on l1:12")
	r.hears(storedList("l1", 13, topicC, topicA))
	r.saves()
	r.brings("save l1:13 [c a], " + followed)
}

func TestFollows_FO17_TheLibraryWakesForAFollowThatIsNotTaken(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	a := storedList("l1", 12, topicC)
	a.Later = &native.SessionTopicsLater{Topics: []string{topicA}, RetryAfterMs: 600000}
	r.hears(a)
	r.brings("save l1:12 [c]")
	r.saves()
	if at := r.f.wake(r.now); !at.Equal(r.now.Add(2 * time.Minute)) {
		t.Fatalf("the library wakes after %s, want 2m0s", at.Sub(r.now))
	}
	r.now = r.now.Add(2 * time.Minute)
	r.brings("a waits for 2m0s")
}

func TestFollows_FO21_AnOwnEndExplainsNoFollowFromElsewhere(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	ended := r.wishes(topicB, true)
	r.brings("list remove b, on l1:11")
	r.hears(changedList("l1", 12, topicB))
	r.brings("save l1:12 [b], on b changed_elsewhere, off c changed_elsewhere", "list remove b, on l1:12")
	r.saves()
	r.hears(storedList("l1", 13))
	r.brings("save l1:13 [], " + ended)
}

func TestFollows_FO12_OneHeartbeatsWordIsNoNewsInTheNext(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	takenOff := func(h *followBeat) { h.takenOff = map[string][]string{closedWord: {topicC}} }
	r.beats("l1", 11, takenOff)
	r.brings("save l1:11 [], off c private_project")
	r.beats("l1", 11, takenOff)
	r.saves()
	r.brings("list saved c, on l1:11")
	r.beats("l1", 11, takenOff)
	r.brings()
}

func TestFollows_FO21_WhatWaitsBehindASaveGoesInOne(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.f.listWasAsked = true
	first := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + first)
	second := r.wishes(topicB, false)
	r.brings("list add b, on l1:12")
	r.hears(storedList("l1", 13, topicC, topicA, topicB))
	r.wishes(topicC, false)
	r.brings("list add c, on l1:13")
	r.wishes(topicD, false)
	a := storedList("l1", 14, topicA, topicB, topicD, "notifications.e")
	a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}
	a.Added = []string{"notifications.e"}
	r.hears(a)
	r.f.firstPage(false, r.now)
	r.saves()
	r.brings("save l1:14 [a b d e], on e move, "+second+", over", "list add d, on l1:14")
}

func TestFollows_FO17_AMadeFollowWaitsBehindASaveWithItsList(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC, topicA, topicB)
	r.beats("l1", 10, func(h *followBeat) { h.takenOff = map[string][]string{closedWord: {topicA}} })
	r.brings("save l1:10 [c b], off a private_project")
	r.beats("l1", 10, func(h *followBeat) { h.takenOff = map[string][]string{closedWord: {topicA, topicB}} })
	a := storedList("l1", 12)
	a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}
	a.List.TakenOff = map[string][]string{closedWord: {topicA, topicB}}
	r.hears(a)
	r.saves()
	r.brings("save l1:12 [], off b private_project, makes c", "list saved a, on l1:12")
}

func TestFollows_FO21_OnlyTheWordForTheOpenSaveEndsIt(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	save := "save l1:12 [c a], " + followed
	r.brings(save)
	number := r.f.news[0].number
	r.f.isSaved(number-1, r.now)
	r.f.isPutOff(number, r.now)
	r.f.isSaved(number, r.now)
	r.now = r.now.Add(5 * time.Second)
	r.brings(save)
}

func TestFollows_FO31_OnlyAMarkedAnswersGapSaysThatTheFollowsSlept(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(withGap(storedList("l1", 12, topicC, topicA)))
	r.brings("save l1:12 [c a], " + followed + ", gap")
	r.saves()
	r.beats("l1", 13)
	r.brings("list on l1:12")
	r.hears(withGap(changedList("l1", 12, topicC, topicA)))
	r.brings("save l1:12 [c a]")
	r.saves()
	r.now = r.now.Add(5 * time.Second)
	r.beats("l1", 13)
	r.brings("list on l1:12")
	r.hears(withGap(changedList("l1", 13, topicC, topicA)))
	r.brings("save l1:13 [c a], gap")
}

func TestFollows_FO30_AGapAndAMarkHaveSavesOfTheirOwn(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	answers := func(topic string, a native.SessionListResult) (followed string) {
		followed = r.wishes(topic, false)
		r.f.next(r.now)
		r.hears(a)
		return followed
	}
	answers(topicA, storedList("l1", 12, topicC, topicA))
	b := answers(topicB, storedList("l1", 13, topicC, topicA, topicB))
	d := answers(topicD, withGap(storedList("l1", 14, topicC, topicA, topicB, topicD)))
	c := answers(topicC, storedList("l1", 15, topicC, topicA, topicB, topicD))
	r.beats("l1", 0)
	r.brings("list on l1:15")
	r.hears(noList())
	for _, want := range []string{"save l1:13 [c a b], " + b, "save l1:14 [c a b d], " + d + ", gap", "save l1:15 [c a b d], " + c, "save marked"} {
		r.saves()
		r.brings(want)
	}
	r.saves()
	r.brings("list start, whole [c a b d], on l1:15")
}

func TestFollows_FO6_ARestoredTopicHasASaveOfItsOwn(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC, topicA, topicB)
	saved.wasAsked = true
	r := runsWith(t, saved)
	r.brings("list start, on l1:10")
	takenOff := map[string][]string{closedWord: {topicA, topicB}}
	a := changedList("l2", 5)
	a.List.TakenOff = takenOff
	r.hears(a)
	r.brings("asks the host")
	r.beats("l1", 10, func(h *followBeat) { h.takenOff = map[string][]string{closedWord: {topicA}} })
	r.brings("save l1:10 [c b], off a private_project")
	r.beats("l1", 10, func(h *followBeat) { h.takenOff = takenOff })
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.saves()
	r.brings("save l1:10 [c], off b private_project")
	r.saves()
	r.brings("save l2:5 [], on c changed_elsewhere")
	r.saves()
	r.brings("list start, on l2:5")
}

func TestFollows_FO29_EachAnswersGapHasTheMarkUntilASaveEndsIt(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.hears(withGap(storedList("l1", 12, topicC)))
	r.brings("save l1:12 [c], gap, slept, over")
	r.f.sleptGapIsSaved(r.now)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(withGap(changedList("l1", 13, topicC)))
	r.saves()
	r.brings("save l1:13 [c], gap, slept, over", "list add a, on l1:13")
}

func TestFollows_FO5_TheMarkLastsToTheFirstPageWithoutAGap(t *testing.T) {
	t.Parallel()
	slept := func(r *followRun, want bool) {
		t.Helper()
		if got := r.f.mail().slept; got != want {
			t.Fatalf("a page's gap says that the follows slept %t, want %t", got, want)
		}
	}
	r := sendsWhole(t, topicC)
	r.f.firstPage(false, r.now)
	r.brings()
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	slept(r, true)
	r.f.firstPage(true, r.now)
	r.brings()
	slept(r, true)
	r.f.firstPage(false, r.now)
	r.brings("save over")
	slept(r, false)
	r.f.firstPage(false, r.now)
	r.saves()
	r.f.firstPage(false, r.now)
	r.brings()
	slept(r, false)
}

func TestFollows_FO5_ASleptGapsSaveEndsTheMark(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.hears(storedList("l1", 12, topicC))
	r.f.firstPage(true, r.now)
	r.f.sleptGapIsSaved(r.now)
	r.wishes(topicA, false)
	r.brings("save l1:12 [c]", "list add a, on l1:12")
	r.saves()
	r.hears(withGap(changedList("l1", 13, topicC)))
	r.brings("save l1:13 [c], gap", "list add a, on l1:13")
}

func TestFollows_FO5_AnEarlierGapsSaveLeavesTheMarkOfTheNextRecovery(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	r.f.firstPage(true, r.now)
	r.beats("l1", 0)
	r.brings("list on l1:12")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [c], on l1:12")
	r.hears(storedList("l1", 13, topicC))
	r.brings("save l1:13 [c]")
	r.saves()
	r.f.sleptGapIsSaved(r.now)
	r.brings("save marked")
	r.saves()
	r.f.firstPage(true, r.now)
	if !r.f.mail().slept {
		t.Fatal("the gap of the second recovery does not say that the follows slept")
	}
	r.f.sleptGapIsSaved(r.now)
	if r.f.mail().slept {
		t.Error("the mark outlives the gap of the second recovery")
	}
}

func TestFollows_FO30_AFirstPageEndsNoMarkWhileTheHostIsAsked(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(withGap(changedList("l1", 3)))
	r.brings("asks the host")
	if m := r.f.mail(); m.slept || !slices.Equal(m.answerGaps, []string{caseGap(7).GapID}) {
		t.Errorf("while the host is asked the mailbox gets %+v, want the answer's gap, and no word that the follows slept", m)
	}
	r.f.firstPage(false, r.now)
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.brings("save l1:3 [], on c changed_elsewhere, gap, slept, over")
}

func TestFollows_FO5_AWholeListWaitsForTheRenewedMark(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.f.sleptGapIsSaved(r.now)
	r.brings("save marked")
	r.brings()
	r.saves()
	r.brings("list start, whole [c], on l1:10")
}

func TestFollows_HB11_WhichHeartbeatConfirmsTheList(t *testing.T) {
	t.Parallel()
	confirms := func(*followRun, *followBeat) {}
	for name, run := range map[string]struct {
		set  func(*followRun, *followBeat)
		want bool
	}{
		"the saved list":        {confirms, true},
		"another log":           {func(_ *followRun, h *followBeat) { h.list.logID = "l2" }, false},
		"another number":        {func(_ *followRun, h *followBeat) { h.list.seq = 12 }, false},
		"another write":         {func(_ *followRun, h *followBeat) { h.write = callID(12) }, false},
		"fan-out has it not":    {func(_ *followRun, h *followBeat) { h.listRead = false }, false},
		"a gap":                 {func(_ *followRun, h *followBeat) { h.gaps = true }, false},
		"from before an answer": {func(_ *followRun, h *followBeat) { h.answers-- }, false},
		"a closed connection":   {func(r *followRun, _ *followBeat) { r.f.disconnect() }, false},
		"a list waits": {func(r *followRun, h *followBeat) {
			r.wishes(topicA, false)
			r.f.next(r.now)
			r.hears(storedList("l1", 12, topicC, topicA))
			h.answers++
		}, false},
		"the list that waits": {func(r *followRun, h *followBeat) {
			r.wishes(topicA, false)
			r.f.next(r.now)
			r.hears(storedList("l1", 12, topicC, topicA))
			h.answers++
			h.list.seq, h.write = 12, callID(12)
		}, false},
		"a lower list waits for the host": {func(r *followRun, h *followBeat) {
			r.wishes(topicA, false)
			r.f.next(r.now)
			r.hears(changedList("l1", 3))
			h.answers++
		}, false},
		"the mark waits": {func(r *followRun, h *followBeat) {
			r.beats("l1", 0)
			r.f.next(r.now)
			r.hears(noList())
			h.answers++
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			before := r.now
			h := followBeat{list: listNumber{"l1", 11}, write: callID(11), listRead: true, answers: r.f.answers, sent: before}
			if !r.f.beats(h, before.Add(time.Second)) {
				t.Fatal("the heartbeat before confirms nothing")
			}
			r.now = r.now.Add(time.Minute)
			h.sent = r.now
			run.set(r, &h)
			want := before
			if run.want {
				want = h.sent
			}
			if got := r.f.beats(h, h.sent.Add(time.Second)); got != run.want || !r.f.confirmedAt().Equal(want) {
				t.Errorf("the heartbeat confirms %t, and the list stands confirmed after %s, want %t after %s", got, r.f.confirmedAt().Sub(before), run.want, want.Sub(before))
			}
			h = followBeat{list: listNumber{"l1", 11}, write: callID(11), listRead: true, answers: r.f.answers, sent: before.Add(-time.Minute)}
			r.f.beats(h, r.now)
			if got := r.f.confirmedAt(); !got.Equal(want) {
				t.Errorf("an older heartbeat moves the time to %s, want %s", got.Sub(before), want.Sub(before))
			}
		})
	}
}

func TestFollows_FO29_WhenMailMayBeRead(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	shut := func(when string) {
		t.Helper()
		if r.f.mail().reads {
			t.Fatalf("mail may be read %s", when)
		}
	}
	reads := func(sign uint64, log string, seq uint64) {
		t.Helper()
		if m := r.f.mail(); !m.reads || m.sign != sign || m.first != (listNumber{log, seq}) {
			t.Fatalf("the mailbox gets %+v, want reads, the sign %d and the first list %s:%d", m, sign, log, seq)
		}
	}
	shut("before the start")
	r.brings("list start, on l1:10")
	shut("before the start is stored")
	r.hears(changedList("l1", 11, topicC))
	shut("after changed")
	r.brings("save l1:11 [c]", "list start, on l1:11")
	r.saves()
	r.hears(storedList("l1", 12, topicC))
	reads(1, "l1", 12)
	r.wishes(topicA, false)
	r.brings("save l1:12 [c]", "list add a, on l1:12")
	r.saves()
	r.hears(storedList("l1", 13, topicC, topicA))
	reads(1, "l1", 12)
	r.f.disconnect()
	shut("without a connection")
	r.f.connect(false, r.now)
	reads(1, "l1", 12)
	r.f.connect(true, r.now)
	shut("under new rights")
	r.f.next(r.now)
	r.saves()
	r.hears(storedList("l1", 14, topicC, topicA))
	reads(2, "l1", 14)
	r.brings("save l1:14 [c a]")
	r.saves()
	r.beats("l1", 0)
	r.brings("list on l1:14")
	r.hears(noList())
	shut("after no_list")
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [c a], on l1:14")
	shut("before the whole list is stored")
	r.hears(storedList("l1", 15, topicC, topicA))
	reads(3, "l1", 15)
	r.f.otherLog("l2")
	shut("after another log")
	r.now = r.now.Add(5 * time.Second)
	r.brings("save l1:15 [c a]", "list start")
	r.saves()
	r.hears(storedList("l2", 5, topicC, topicA))
	reads(4, "l2", 5)
	r.brings("save l2:5 [c a]")
	r.saves()
	r.wishes(topicB, false)
	r.brings("list add b, on l2:5")
	r.hears(changedList("l3", 90, topicC, topicA))
	shut("after changed under another log")
	r.brings("save l3:90 [c a]", "list start, on l3:90")
	r.hears(storedList("l3", 91, topicC, topicA))
	reads(5, "l3", 91)
	r.f.end(r.now)
	shut("after the end")
}

func TestFollows_LO3_ALogThatAnAnswerLeftStartsNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.hears(changedList("l2", 5, topicC))
	r.brings("save l2:5 [c]", "list start, on l2:5")
	r.saves()
	r.hears(storedList("l2", 6, topicC))
	r.brings("save l2:6 [c]")
	r.saves()
	r.f.otherLog("l1")
	r.brings()
}

func TestFollows_LO3_BeforeTheFirstListEachLogIsRight(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followed{})
	r.brings("list start")
	r.f.otherLog("l1")
	r.hears(storedList("l1", 5))
	r.brings("save l1:5 []")
	r.saves()
	r.brings()
}

func TestFollows_LO12_NothingStartsBesideARecovery(t *testing.T) {
	t.Parallel()
	noListWith := func(t *testing.T, cameBy uint64, want string) *followRun {
		t.Helper()
		r := runsWith(t, savedList(10, topicC))
		r.brings("list start, on l1:10")
		a := noList()
		a.CameBy = cameBy
		r.hears(a)
		r.brings(want)
		return r
	}
	for word, disturbs := range map[string]func(*followRun){
		"no list in force":       func(r *followRun) { r.beats("l1", 0) },
		"another log's copy":     func(r *followRun) { r.f.otherLog("l9") },
		"another log's list":     func(r *followRun) { r.beats("l9", 3) },
		"a list of another base": func(r *followRun) { r.beats("l1", 90) },
	} {
		for name, run := range map[string]func(*testing.T) (r *followRun, whole string){
			"the mark waits": func(t *testing.T) (*followRun, string) {
				r := noListWith(t, 0, "save marked")
				disturbs(r)
				r.brings()
				r.saves()
				return r, "[c]"
			},
			"the host is asked": func(t *testing.T) (*followRun, string) {
				r := noListWith(t, 7, "asks the host")
				disturbs(r)
				r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
				return r, "[c]"
			},
			"gone waits": func(t *testing.T) (*followRun, string) {
				r := noListWith(t, 7, "asks the host")
				r.f.hostList(nil, false, r.now)
				r.brings("save gone, marked")
				disturbs(r)
				r.brings()
				r.saves()
				return r, "[]"
			},
			"the whole list waits": func(t *testing.T) (*followRun, string) {
				r := noListWith(t, 0, "save marked")
				r.saves()
				return r, "[c]"
			},
		} {
			t.Run(name+"/"+word, func(t *testing.T) {
				t.Parallel()
				r, whole := run(t)
				r.brings("list start, whole " + whole + ", on l1:10")
				disturbs(r)
				r.brings()
				r.hears(storedList("l1", 12))
				r.f.next(r.now)
				r.saves()
				r.brings()
			})
		}
	}
}

func TestFollows_LO13_ARepeatedHeartbeatStartsOneListAlone(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.beats("l1", 12)
	r.brings()
	r.hears(changedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	r.brings()
}

func TestFollows_LO10_AnAnswerCountsByItsOwnRequest(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	a := storedList("l1", 12, topicC, topicA)
	r.f.answered(r.f.call.number, &native.SessionCallAnswer[native.SessionListResult]{RequestID: callID(99), Result: &a}, r.now)
	r.brings()
}

func TestFollows_HB4_AnAnswerSetsThePauseBack(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	for _, pause := range []time.Duration{5, 10} {
		r.now = r.now.Add(pause * time.Second)
		r.brings("list add a, on l1:11")
	}
	r.hears(storedList("l1", 12, topicC, topicA))
	r.wishes(topicB, false)
	r.brings("save l1:12 [c a], "+followed, "list add b, on l1:12")
	r.now = r.now.Add(5*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add b, on l1:12")
}

func TestFollows_HB5_ARefusalOfTheCallIsToldOnce(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	refuses := func(seq uint64, want ...string) {
		t.Helper()
		r.isRefused(native.SessionCallRefusalBadRequest, 0)
		r.brings(want...)
		r.beats("l1", seq)
	}
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	refuses(11, "refused: bad_request")
	r.brings("list add a, on l1:11")
	refuses(11)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + followed)
	r.saves()
	r.wishes(topicB, false)
	r.brings("list add b, on l1:12")
	refuses(12, "refused: bad_request")
}

func TestFollows_HB5_OtherRightsShortenNoNamedWait(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.isRefused(native.SessionCallRefusalUnavailable, 20000)
	r.f.renewed("other rights", r.now)
	r.f.connect(true, r.now)
	r.now = r.now.Add(20*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list on l1:11")
}

func TestFollows_EN3_NothingBringsAListAfterTheEnd(t *testing.T) {
	t.Parallel()
	for name, happens := range map[string]func(*followRun){
		"other rights":        func(r *followRun) { r.f.renewed("other rights", r.now) },
		"mail without a list": func(r *followRun) { r.f.mailHasNoList(r.now) },
		"a live copy's log":   func(r *followRun) { r.f.otherLog("l2") },
		"a change":            func(r *followRun) { r.wishes(topicA, false) },
		"the host's list": func(r *followRun) {
			r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
		},
		"a heartbeat": func(r *followRun) {
			r.beats("l2", 0, func(h *followBeat) {
				h.names, h.takenOff = true, map[string][]string{closedWord: {topicC}}
			})
		},
	} {
		for _, isOut := range []bool{false, true} {
			t.Run(fmt.Sprint(name, "/the end is out ", isOut), func(t *testing.T) {
				t.Parallel()
				r := signedInWith(t, topicC)
				r.f.end(r.now)
				if !isOut {
					happens(r)
				}
				r.brings("list end l1:11")
				if isOut {
					happens(r)
				}
				r.brings()
				r.hears(native.SessionListResult{Status: native.SessionListStatusEnded})
				happens(r)
				r.f.disconnect()
				r.f.connect(true, r.now)
				r.now = r.now.Add(time.Hour)
				r.brings()
			})
		}
	}
	t.Run("the host is still asked", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, followed{})
		r.brings("list start")
		r.hears(noList())
		r.f.end(r.now)
		r.brings()
	})
}

func TestFollows_EN3_ARefusedCallHoldsUpNoEnd(t *testing.T) {
	t.Parallel()
	for _, isEnd := range []bool{false, true} {
		t.Run(fmt.Sprint("of the end ", isEnd), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			if isEnd {
				r.f.end(r.now)
				r.now = r.now.Add(5 * time.Second)
				r.brings("list end l1:11")
			}
			r.isRefused(native.SessionCallRefusalBadRequest, 0)
			r.brings("refused: bad_request")
			if isEnd {
				r.beats("l1", 11)
			} else {
				r.f.end(r.now)
			}
			r.brings("list end l1:11")
		})
	}
}

func TestFollows_EN3_TheEndNamesTheListThatStands(t *testing.T) {
	t.Parallel()
	t.Run("the sign-in is out", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, savedList(10, topicC))
		r.brings("list start, on l1:10")
		r.f.end(r.now)
		r.brings()
		r.now = r.now.Add(5 * time.Second)
		r.brings("list start, on l1:10")
		r.hears(storedList("l1", 11, topicC))
		r.brings("list end l1:11")
	})
	t.Run("no list ever stood", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, followed{})
		r.f.end(r.now)
		r.brings()
	})
	t.Run("the list waits for a pause", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.f.mailHasNoList(r.now)
		r.f.end(r.now)
		r.brings("list end l1:11")
	})
}

func TestFollows_FO24_AnOwedListEndsThePassivePause(t *testing.T) {
	t.Parallel()
	theirs := func(seq uint64) native.SessionListResult {
		a := changedList("l1", seq, topicC)
		a.ContextID = "theirs"
		return a
	}
	for name, run := range map[string]struct {
		owes  func(*followRun)
		after time.Duration
		list  string
	}{
		"the names are wanted": {func(r *followRun) { r.beats("l1", 14, func(h *followBeat) { h.names = true }) }, 0, "list start, on l1:14"},
		"the mail has no list": {func(r *followRun) { r.f.mailHasNoList(r.now) }, 5 * time.Second, "list on l1:14"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.f.renewed("ours", r.now)
			r.brings("list on l1:11")
			r.hears(theirs(12))
			r.brings("asks for a token", "save l1:12 [c]")
			r.saves()
			r.f.renewed("ours", r.now)
			r.brings("list on l1:12")
			r.hears(storedList("l1", 13, topicC))
			r.brings("save l1:13 [c]")
			r.saves()
			r.beats("l1", 14)
			r.brings("list on l1:13")
			r.hears(theirs(14))
			r.brings("save l1:14 [c]")
			r.saves()
			r.now = r.now.Add(time.Minute)
			r.brings()
			run.owes(r)
			r.now = r.now.Add(run.after)
			r.brings("asks for a token")
			r.f.renewed("ours", r.now)
			r.brings(run.list)
		})
	}
}

func TestFollows_FO28_NoListOfAnotherStayAsksTheHost(t *testing.T) {
	t.Parallel()
	for _, stays := range [][2]uint64{{0, 0}, {7, 7}, {0, 7}, {5, 7}, {7, 0}} {
		saved := savedList(10, topicC)
		saved.cameBy = stays[0]
		r := runsWith(t, saved)
		r.brings("list start, on l1:10")
		a := noList()
		a.CameBy = stays[1]
		r.hears(a)
		want := "asks the host"
		if stays[0] == stays[1] {
			want = "save marked"
		}
		r.brings(want)
	}
}
