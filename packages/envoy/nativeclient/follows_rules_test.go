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

func savedList(seq uint64, topics ...string) followRecord {
	return followRecord{followed: followed{topics: topics, at: &native.SessionListBase{LogID: "l1", ListSeq: seq, Write: callID(seq)}}}
}

func runsWith(t *testing.T, saved followRecord, changes ...followChange) *followRun {
	t.Helper()
	r := &followRun{t, newFollows(me, followSearchLimits(), false, saved, changes), boxStart}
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

func (r *followRun) isOvertaken(a native.SessionListResult, pause time.Duration) {
	r.Helper()
	r.hears(a)
	if waits := max(0, r.f.pauses.until.Sub(r.now)); waits != pause {
		r.Fatalf("the list goes again after %s, want %s", waits, pause)
	}
	r.now = r.now.Add(pause)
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
	h := followBeat{list: listNumber{logID, seq}, write: callID(seq), answers: r.f.answers, saves: r.f.saves, sent: r.now}
	for _, change := range more {
		change(&h)
	}
	r.f.beats(h, r.now)
}

func (r *followRun) brings(want ...string) {
	r.Helper()
	due := r.f.next(r.now, false)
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
		if a.isRemoved {
			word = "removed"
		}
		add(true, "%s %s #%d", word, shortTopics(a.topic), a.number)
	}
	for _, c := range n.changes {
		add(true, "makes %s", shortTopics(c.topic))
	}
	for _, r := range n.replaced {
		add(r.By == "", "%s %s", shortSessions(r.Session)[0], r.Answer)
		add(r.By != "", "%s %s by %s", shortSessions(r.Session)[0], r.Answer, shortSessions(r.By)[0])
	}
	if l := n.leavesOut; l != nil {
		add(true, "%d left out since %d", l.Count, l.Since)
	}
	add(n.gap != nil, "gap")
	add(n.followsSlept, "slept")
	add(n.listAskIsOver, "over")
	return "save " + strings.Join(words, ", ")
}

func noListIn(cameBy uint64) native.SessionListResult {
	return native.SessionListResult{Status: native.SessionListStatusNoList, CameBy: cameBy}
}

func changedIn(cameBy, seq uint64, topics ...string) native.SessionListResult {
	return native.SessionListResult{Status: native.SessionListStatusChanged, List: listIn("l2", seq, cameBy, topics...)}
}

func followsNone(t *testing.T, stay uint64, topics ...string) *followRun {
	t.Helper()
	r := runsWith(t, followRecord{})
	if len(topics) != 0 {
		r = signedInWith(t, topics...)
		r.beats("l2", 0)
	}
	r.brings("list start")
	r.hears(noListIn(stay))
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.f.hostList(nil, false, r.now)
	r.brings("save gone")
	r.saves()
	return r
}

func TestFollows_FO4_GoneEmptiesTheSavedList(t *testing.T) {
	t.Parallel()
	const isBack = "on b changed_elsewhere, on c changed_elsewhere"
	for name, run := range map[string]struct {
		saved []string
		stay  uint64
		whole string
	}{
		"with a saved list":                 {[]string{topicC, topicB}, 0, "list start, whole []"},
		"without a saved list":              {nil, 0, "list start, whole []"},
		"with a saved list of another stay": {[]string{topicC, topicB}, 7, "list start, whole [], since the move 7"},
	} {
		t.Run("the service has a list after all, "+name, func(t *testing.T) {
			t.Parallel()
			r := followsNone(t, run.stay, run.saved...)
			r.brings(run.whole)
			r.hears(changedIn(run.stay, 5, topicC, topicB))
			r.brings("save l2:5 [c b], "+isBack, "list start, on l2:5")
			r.saves()
			r.isOvertaken(changedIn(9, 6, topicA), 5*time.Second)
			r.brings("asks the host")
			r.f.hostList(nil, false, r.now)
			r.brings("save l2:6 [a]", "list start, on l2:6")
		})
	}
	restarts := func(t *testing.T) *followRun {
		t.Helper()
		r := runsWith(t, followRecord{followed: followsNone(t, 0, topicC, topicB).f.known.followed, wasAsked: true})
		r.brings("list start, on l1:11")
		return r
	}
	t.Run("the program stops, and the service has a list after all", func(t *testing.T) {
		t.Parallel()
		r := restarts(t)
		r.hears(changedList("l1", 12, topicC, topicB))
		r.brings("save l1:12 [c b], "+isBack, "list start, on l1:12")
	})
	t.Run("the program stops, and nobody has a list", func(t *testing.T) {
		t.Parallel()
		r := restarts(t)
		r.hears(noList())
		r.brings("list start, whole [], on l1:11")
	})
}

func TestFollows_MV3_AWordFromBeforeAMoveCountsNoMore(t *testing.T) {
	t.Parallel()
	for name, saved := range map[string][]string{"with a saved list": {topicC}, "without a saved list": nil} {
		followsD := func(r *followRun) {
			r.brings("asks the host")
			r.f.hostList([]followChange{hostChange(topicD, false, 40)}, true, r.now)
		}
		t.Run("nobody has a list, "+name, func(t *testing.T) {
			t.Parallel()
			r := followsNone(t, 7, saved...)
			r.brings("list start, whole [], since the move 7")
			r.hears(noListIn(9))
			followsD(r)
			r.brings("list start, whole [d], since the move 9")
			r.hears(noListIn(9))
			r.brings("list start, whole [d], since the move 9")
			r.hears(noListIn(11))
			followsD(r)
			r.brings("list start, whole [d], since the move 11")
			r.hears(noListIn(0))
			followsD(r)
			r.brings("list start, whole [d]")
		})
		t.Run("the service has a list, "+name, func(t *testing.T) {
			t.Parallel()
			r := followsNone(t, 7, saved...)
			r.brings("list start, whole [], since the move 7")
			r.hears(changedIn(9, 5, topicD))
			followsD(r)
			r.brings("save l2:5 [d]", "list start, on l2:5")
		})
	}
}

func TestFollows_FO4_AfterGoneTheOldListIsNoneToCompareWith(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l2", 0)
	r.brings("list start")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.f.hostList(nil, false, r.now)
	r.brings("save gone")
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
	r.brings("save marked")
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
	r := runsWith(t, followRecord{})
	r.brings("list start")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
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
	for i, pause := range []time.Duration{0, 5 * time.Second} {
		seq := uint64(13 + 2*i)
		foreign := changedList("l1", seq, topicC)
		foreign.ContextID = "theirs"
		r.isOvertaken(foreign, pause)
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

// The service stores nothing for a call that only asks for topics in `later`, so `stored` names the list of the base again.
func TestFollows_FO17_AnAnswerThatStoredNothingBringsNoCallBeforeItsTime(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	for range 2 {
		r.hears(inLater(storedList("l1", 11, topicC), topicA))
		r.brings("save l1:11 [c]")
		r.saves()
		r.beats("l1", 11)
		r.now = r.now.Add(30*time.Second - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings("list add a, on l1:11")
	}
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + followed)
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
	r.saves()
	r.brings("save l1:14 [a b d e], on e move, "+second, "list add d, on l1:14")
}

func TestFollows_FO17_AMadeFollowWaitsBehindASaveWithItsList(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.beats("l1", 10, func(h *followBeat) { h.takenOff = map[string][]string{closedWord: {topicA}} })
	r.brings("save l1:10 [c], off a private_project")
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
		r.f.next(r.now, false)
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
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(withGap(changedList("l1", 13, topicC)))
	r.saves()
	r.brings("save l1:13 [c], gap, slept, over", "list add a, on l1:13")
}

func TestFollows_FO30_NoPageEndsTheMarkWhileTheHostIsAsked(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(withGap(changedList("l1", 3)))
	r.brings("asks the host")
	if m := r.f.mail(); !m.slept || !slices.Equal(m.answerGaps, []string{caseGap(7).GapID}) {
		t.Errorf("while the host is asked the mailbox gets %+v, want the answer's gap, and that the follows slept", m)
	}
	r.f.recordIsRead(true)
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.brings("save l1:3 [], on c changed_elsewhere, gap, slept, over")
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
			r.f.next(r.now, false)
			r.hears(storedList("l1", 12, topicC, topicA))
			h.answers++
		}, false},
		"the list that waits": {func(r *followRun, h *followBeat) {
			r.wishes(topicA, false)
			r.f.next(r.now, false)
			r.hears(storedList("l1", 12, topicC, topicA))
			h.answers++
			h.list.seq, h.write = 12, callID(12)
		}, false},
		"a lower list waits for the host": {func(r *followRun, h *followBeat) {
			r.wishes(topicA, false)
			r.f.next(r.now, false)
			r.hears(changedList("l1", 3))
			h.answers++
		}, false},
		"the mark waits": {func(r *followRun, h *followBeat) {
			r.beats("l1", 0)
			r.f.next(r.now, false)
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
	r.f.next(r.now, false)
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
	reads(3, "l1", 14)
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
	r.ends()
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
	r := runsWith(t, followRecord{})
	r.brings("list start")
	r.f.otherLog("l1")
	r.hears(storedList("l1", 5))
	r.brings("save l1:5 []")
	r.saves()
	r.brings()
}

func TestFollows_LO12_NothingStartsBesideARecovery(t *testing.T) {
	t.Parallel()
	noListWith := func(t *testing.T, cameBy uint64) *followRun {
		t.Helper()
		r := runsWith(t, savedList(10, topicC))
		r.brings("list start, on l1:10")
		a := noList()
		a.CameBy = cameBy
		r.hears(a)
		r.brings("save marked")
		return r
	}
	asksWith := func(t *testing.T) *followRun {
		t.Helper()
		r := noListWith(t, 7)
		r.saves()
		r.brings("asks the host")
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
				r := noListWith(t, 0)
				disturbs(r)
				r.brings()
				r.saves()
				return r, "[c]"
			},
			"the host is asked": func(t *testing.T) (*followRun, string) {
				r := asksWith(t)
				disturbs(r)
				r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
				return r, "[c], since the move 7"
			},
			"gone waits": func(t *testing.T) (*followRun, string) {
				r := asksWith(t)
				r.f.hostList(nil, false, r.now)
				r.brings("save gone")
				disturbs(r)
				r.brings()
				r.saves()
				return r, "[], since the move 7"
			},
			"the whole list waits": func(t *testing.T) (*followRun, string) {
				r := noListWith(t, 0)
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
				r.f.next(r.now, false)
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
	for _, pause := range []time.Duration{10, 20} {
		r.now = r.now.Add(pause * time.Second)
		r.brings("list add a, on l1:11")
	}
	r.hears(storedList("l1", 12, topicC, topicA))
	r.wishes(topicB, false)
	r.brings("save l1:12 [c a], "+followed, "list add b, on l1:12")
	r.now = r.now.Add(10*time.Second - time.Millisecond)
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
		r.brings()
		r.f.freed(r.now)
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
				r.ends()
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
		r := runsWith(t, followRecord{})
		r.brings("list start")
		r.hears(noList())
		r.ends()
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
				r.ends()
				r.brings("list end l1:11")
			}
			r.isRefused(native.SessionCallRefusalBadRequest, 0)
			r.brings("refused: bad_request")
			if isEnd {
				r.f.freed(r.now)
			} else {
				r.ends()
			}
			r.brings("list end l1:11")
		})
	}
}

func (r *followRun) ends() {
	r.f.end(r.now.Add(10*time.Second), endPauseMost)
}

func (r *followRun) isOver() {
	r.Helper()
	r.brings()
	if !r.f.closing || !r.f.ended {
		r.Fatalf("the end of the presence alone is to go out, and the core is closing %t, ended %t", r.f.closing, r.f.ended)
	}
	r.now = r.now.Add(time.Hour)
	r.brings()
}

func (r *followRun) waitsToEnd(d time.Duration) {
	r.Helper()
	r.now = r.now.Add(d)
	r.brings()
	if r.f.closing {
		r.Fatal("the end does not wait for the sign-in that is out")
	}
}

func TestFollows_FO18_NoPauseHoldsTheEnd(t *testing.T) {
	t.Parallel()
	overtaken := func(lists int) func(t *testing.T) *followRun {
		return func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.contends(lists, contested("l1", "", topicC))
			r.hears(changedList("l1", 90, topicC))
			return r
		}
	}
	passive := func(a *native.SessionCallAnswer[native.SessionListResult]) func(t *testing.T) *followRun {
		return func(t *testing.T) *followRun {
			r := holdsAForeignList(t)
			r.beats("l1", 0)
			r.brings("asks for a token")
			r.f.renewed("ours", r.now)
			r.brings("list on l1:14")
			r.f.answered(r.f.call.number, a, r.now)
			return r
		}
	}
	others := foreignList(15)
	refused := func(code string) func(t *testing.T) *followRun {
		return func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.f.next(r.now, false)
			r.isRefused(code, 20000)
			return r
		}
	}
	for name, begins := range map[string]func(t *testing.T) *followRun{
		"one changed":                      overtaken(1),
		"two of them":                      overtaken(2),
		"five of them":                     overtaken(5),
		"a passive list was changed":       passive(&native.SessionCallAnswer[native.SessionListResult]{Result: &others}),
		"a passive list had no answer":     passive(nil),
		"the service names a wait":         refused(native.SessionCallRefusalUnavailable),
		"the next heartbeat would free it": refused(native.SessionCallRefusalBadRequest),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := begins(t)
			r.f.end(r.now.Add(4*time.Second), endPauseMost)
			if due := r.f.next(r.now, false); due.list == nil || due.list.End == "" {
				t.Fatalf("after the host's word %+v goes, want the end of the list", due.list)
			}
		})
	}
}

func TestFollows_FO18_TheEndWaitsForTheSignInThatIsOut(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		starts func(*testing.T) *followRun
		answer native.SessionListResult
		want   string
	}{
		"the first list": {func(t *testing.T) *followRun {
			r := runsWith(t, savedList(10, topicC))
			r.brings("list start, on l1:10")
			return r
		}, storedList("l1", 11, topicC), "list end l1:11"},
		"another sign-in, with another id": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.beats("l1", 11, func(h *followBeat) { h.names = true })
			r.brings("list start, on l1:11")
			return r
		}, storedList("l1", 12, topicC), "list end l1:12"},
		"a list of another program": {func(t *testing.T) *followRun {
			r := runsWith(t, savedList(10, topicC))
			r.brings("list start, on l1:10")
			return r
		}, changedList("l1", 14, topicC), "list end l1:14"},
		"a sign-in that a live copy's log has overtaken": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.beats("l1", 11, func(h *followBeat) { h.names = true })
			r.brings("list start, on l1:11")
			r.f.otherLog("l2")
			return r
		}, storedList("l2", 5, topicC), "list end l2:5"},
		"a whole list that is taken": {func(t *testing.T) *followRun { return sendsWhole(t, topicC) }, storedList("l1", 12, topicC), "list end l1:12"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := run.starts(t)
			answers := r.f.answers
			r.ends()
			r.waitsToEnd(0)
			r.waitsToEnd(9 * time.Second)
			r.hears(run.answer)
			r.brings(run.want)
			if r.f.answers != answers || !r.f.closing {
				t.Fatalf("the answer after the host's word counts for more than the end's name: %d answers, had %d", r.f.answers, answers)
			}
			r.hears(native.SessionListResult{Status: native.SessionListStatusEnded})
			r.isOver()
		})
	}
}

func TestFollows_FO18_WithoutAnAnswerTheEndNamesTheNewestList(t *testing.T) {
	t.Parallel()
	first := func(t *testing.T) *followRun {
		r := runsWith(t, followRecord{})
		r.brings("list start")
		return r
	}
	restarted := func(t *testing.T) *followRun {
		r := runsWith(t, savedList(10, topicC))
		r.brings("list start, on l1:10")
		return r
	}
	again := func(t *testing.T) *followRun {
		r := signedInWith(t, topicC)
		r.beats("l1", 11, func(h *followBeat) { h.names = true })
		r.brings("list start, on l1:11")
		return r
	}
	whole := func(t *testing.T) *followRun { return sendsWhole(t, topicC) }
	wholeAgain := func(t *testing.T) *followRun {
		r := again(t)
		r.hears(noList())
		r.brings("save marked")
		r.saves()
		r.brings("list start, whole [c], on l1:11")
		return r
	}
	silent := func(r *followRun) { r.waitsToEnd(10*time.Second - 1); r.now = r.now.Add(1) }
	noListed := func(r *followRun) { r.hears(noList()) }
	tryAgain := func(r *followRun) { r.isRefused(native.SessionCallRefusalUnavailable, 12000) }
	unread := func(r *followRun) { r.f.answered(r.f.call.number, nil, r.now) }
	tooLarge := func(r *followRun) { r.isRefused(native.SessionCallRefusalListTooLarge, 0) }
	broken := func(r *followRun) { r.f.disconnect(); r.f.connect(false, r.now) }
	for name, run := range map[string]struct {
		starts  func(*testing.T) *followRun
		happens func(*followRun)
		named   string
	}{
		"the first list, silent":              {first, silent, ""},
		"the first list, try again":           {first, tryAgain, ""},
		"the first list, unreadable":          {first, unread, ""},
		"the first list, no connection":       {first, broken, ""},
		"after a restart, silent":             {restarted, silent, ""},
		"after a restart, no list":            {restarted, noListed, ""},
		"a whole list, no list":               {whole, noListed, ""},
		"a whole list, too large":             {whole, tooLarge, ""},
		"a second sign-in, silent":            {again, silent, "l1:11"},
		"a second sign-in, try again":         {again, tryAgain, "l1:11"},
		"a second sign-in, no list":           {again, noListed, "l1:11"},
		"a second sign-in, no connection":     {again, broken, "l1:11"},
		"a whole list after a loss, no list":  {wholeAgain, noListed, "l1:11"},
		"a whole list after a loss, too much": {wholeAgain, tooLarge, "l1:11"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := run.starts(t)
			r.ends()
			r.waitsToEnd(0)
			run.happens(r)
			due := r.f.next(r.now, false)
			if !r.f.closing || r.f.ended != (run.named == "") {
				t.Fatalf("the core is closing %t, ended %t", r.f.closing, r.f.ended)
			}
			if due.list == nil && run.named != "" || due.list != nil && due.list.End != run.named {
				t.Fatalf("%+v goes, want the end of %q", due.list, run.named)
			}
		})
	}
}

func TestFollows_FO18_WithoutAnyListOnlyThePresenceEnds(t *testing.T) {
	t.Parallel()
	for _, saved := range []followRecord{{}, savedList(10, topicC)} {
		r := runsWith(t, saved)
		r.ends()
		r.isOver()
	}
}

func TestFollows_FO18_TheEndWaitsForTheLastTryThatIsOut(t *testing.T) {
	t.Parallel()
	for name, happens := range map[string]func(r *followRun, older, newer uint64) (last uint64){
		"the newer one is told to wait": func(r *followRun, older, newer uint64) uint64 {
			r.isRefusedOf(newer, native.SessionCallRefusalUnavailable, time.Second)
			return older
		},
		"the older one is told to wait": func(r *followRun, older, newer uint64) uint64 {
			r.isRefusedOf(older, native.SessionCallRefusalUnavailable, time.Second)
			return newer
		},
		"the newer one is refused": func(r *followRun, older, newer uint64) uint64 {
			r.isRefusedOf(newer, native.SessionCallRefusalBadRequest, 0)
			r.brings("refused: bad_request")
			return older
		},
		"the newer one is refused after a live copy's log": func(r *followRun, older, newer uint64) uint64 {
			r.f.otherLog("l2")
			r.f.answered(newer, nil, r.now)
			return older
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicC))
			r.brings("list start, on l1:10")
			older := r.f.call.number
			r.now = r.now.Add(10 * time.Second)
			r.brings("list start, on l1:10")
			newer := r.f.call.number
			r.ends()
			last := happens(r, older, newer)
			r.waitsToEnd(2 * time.Second)
			r.hearsOf(last, storedList("l1", 11, topicC))
			r.now = r.now.Add(time.Second)
			r.brings("list end l1:11")
		})
	}
}

func TestFollows_FO18_TheEndWaitsForNothingElse(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		starts func(*testing.T) *followRun
		want   string
	}{
		"a question to the host": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			a := changedList("l1", 9)
			a.List.ListID = "another list"
			r.hears(a)
			r.brings("asks the host")
			return r
		}, "list end another list"},
		"a pause of its own": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.f.mailHasNoList(r.now)
			return r
		}, "list end l1:11"},
		"a save": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			r.hears(changedList("l1", 12))
			return r
		}, "list end l1:12"},
		"a change that is out": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			return r
		}, "list end l1:11"},
		"a new token": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			a := changedList("l1", 12, topicC, topicA)
			a.ContextID = "other rights"
			r.hears(a)
			r.f.next(r.now, false)
			if r.f.given {
				r.saves()
			}
			r.f.next(r.now, false)
			if !r.f.tokenAsked {
				t.Fatal("the core asks for no token")
			}
			return r
		}, "list end l1:12"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := run.starts(t)
			r.ends()
			r.brings(run.want)
			for n := range r.f.call.number {
				r.hearsOf(n, storedList("l1", 99, topicC))
			}
			r.brings()
			r.now = r.now.Add(5 * time.Second)
			r.brings(run.want)
		})
	}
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

func TestFollows_FO24_AHeartbeatWithoutAListEndsThePassivePause(t *testing.T) {
	t.Parallel()
	theirs := func(seq uint64) native.SessionListResult {
		a := changedList("l1", seq, topicC)
		a.ContextID = "theirs"
		return a
	}
	holdsTheirs := func(t *testing.T) *followRun {
		t.Helper()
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
		r.now = r.now.Add(2 * time.Minute)
		r.brings()
		return r
	}
	t.Run("no list is in force", func(t *testing.T) {
		t.Parallel()
		r := holdsTheirs(t)
		r.beats("l1", 0)
		r.brings("asks for a token")
		r.f.renewed("ours", r.now)
		r.brings("list on l1:14")
		r.hears(noList())
		r.brings("save marked")
		r.saves()
		r.brings("list start, whole [c], on l1:14")
		r.hears(storedList("l1", 15, topicC))
		r.brings("save l1:15 [c]")
		r.saves()
		r.brings()
	})
	t.Run("another list is in force", func(t *testing.T) {
		t.Parallel()
		r := holdsTheirs(t)
		r.beats("l1", 15)
		r.now = r.now.Add(8*time.Minute - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings("asks for a token")
	})
	t.Run("the pause after another program's list holds", func(t *testing.T) {
		t.Parallel()
		r := holdsTheirs(t)
		r.now = r.now.Add(8 * time.Minute)
		r.brings("asks for a token")
		r.f.renewed("ours", r.now)
		r.brings("list on l1:14")
		seq := uint64(14)
		for _, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second} {
			seq++
			r.hears(theirs(seq))
			r.brings("save " + listText("l1", seq, topicC))
			r.saves()
			r.now = r.now.Add(pause)
			r.brings(fmt.Sprintf("list on l1:%d", seq))
		}
		r.hears(theirs(18))
		r.brings("save l1:18 [c]")
		r.saves()
		r.beats("l1", 0)
		r.now = r.now.Add(30*time.Second - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings("list on l1:18")
	})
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
		r.brings("save marked")
		r.saves()
		want := "asks the host"
		if stays[0] == stays[1] {
			want = map[uint64]string{0: "list start, whole [c], on l1:10", 7: "list start, whole [c], since the move 7, on l1:10"}[stays[1]]
		}
		r.brings(want)
	}
}

func TestFollows_AWishMadeWhileTheListWaitsExplainsIt(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		topic  string
		ends   bool
		topics []string
		says   string
		goes   string
	}{
		{topicB, false, []string{topicC, topicA, topicB}, "save l1:13 [c a b]", "list add b, on l1:13"},
		{topicC, true, []string{topicA}, "save l1:13 [a]", "list remove c, on l1:13"},
		{topicD, false, []string{topicC, topicA, topicB}, "save l1:13 [c a b], on b changed_elsewhere", "list add d, on l1:13"},
	} {
		t.Run(run.says+", "+run.goes, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			a := r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			r.hears(storedList("l1", 12, topicC, topicA))
			r.brings("save l1:12 [c a], " + a)
			r.beats("l1", 13)
			r.brings("list on l1:12")
			r.hears(changedList("l1", 13, run.topics...))
			r.wishes(run.topic, run.ends)
			r.brings(run.goes)
			r.saves()
			r.brings(run.says)
		})
	}
}

func TestFollows_FO7_AfterACallThatWasTooLongEachFollowGoesAlone(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicB, false)
	r.brings("list add b, on l1:11")
	r.wishes(topicB, false)
	a := r.wishes(topicA, false)
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	r.brings("list add b, on l1:11")
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	r.f.next(r.now, false)
	r.saves()
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + a)
}

func TestFollows_FO18_NoWaitOfAnotherCallHoldsTheEnd(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.isRefused(native.SessionCallRefusalUnavailable, 12000)
	r.brings()
	r.ends()
	r.brings("list end l1:11")
	r.isRefused(native.SessionCallRefusalUnavailable, 30000)
	r.now = r.now.Add(time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list end l1:11")
	r.f.disconnect()
	r.f.connect(false, r.now)
	r.brings()
	r.now = r.now.Add(time.Second)
	r.brings("list end l1:11")
}

func TestFollows_LO9_TheStartThatIsOutSignsInForTheNames(t *testing.T) {
	t.Parallel()
	named := func(h *followBeat) { h.names = true }
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.beats("l1", 10, named)
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	r.saves()
	r.brings()
	r.beats("l1", 11, named)
	r.brings("list start, on l1:11")
}

func TestFollows_FO17_ANewFollowTakesOverTheTimeOfTheOlderOne(t *testing.T) {
	t.Parallel()
	waits := func(t *testing.T) *followRun {
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		a := storedList("l1", 12, topicC)
		a.Later = &native.SessionTopicsLater{Topics: []string{topicA}, RetryAfterMs: 30000}
		r.hears(a)
		r.brings("save l1:12 [c]")
		r.saves()
		r.now = r.now.Add(16 * time.Second)
		return r
	}
	for name, wishes := range map[string]func(r *followRun){
		"a follow":                     func(r *followRun) { r.wishes(topicA, false) },
		"an end, and a follow at once": func(r *followRun) { r.wishes(topicA, true); r.wishes(topicA, false) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := waits(t)
			wishes(r)
			r.now = r.now.Add(14*time.Second - time.Millisecond)
			r.brings()
			r.now = r.now.Add(time.Millisecond)
			r.brings("list add a, on l1:12")
		})
	}
	t.Run("an end alone", func(t *testing.T) {
		t.Parallel()
		r := waits(t)
		r.wishes(topicA, true)
		r.brings("list remove a, on l1:12")
	})
}

func TestFollows_HB7_AFollowSaidAgainWaitsSinceTheFirstOne(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.isRefused(native.SessionCallRefusalBadRequest, 0)
	r.brings("refused: bad_request")
	for range 3 {
		r.now = r.now.Add(39 * time.Second)
		r.wishes(topicA, false)
		r.brings()
	}
	r.now = r.now.Add(3 * time.Second)
	r.brings("a waits for 2m0s")
	r.wishes(topicA, false)
	r.now = r.now.Add(3 * time.Minute)
	r.brings()
}

func wantsNames(h *followBeat) { h.names = true }

func TestFollows_LO12_NothingStartsBesideTheRecoveryOfARunningProgram(t *testing.T) {
	t.Parallel()
	hearsNoList := func(t *testing.T, cameBy uint64) *followRun {
		t.Helper()
		r := signedInWith(t, topicC)
		r.beats("l1", 11, wantsNames)
		r.brings("list start, on l1:11")
		r.hears(noListIn(cameBy))
		r.brings("save marked")
		return r
	}
	asksWith := func(t *testing.T) *followRun {
		t.Helper()
		r := hearsNoList(t, 7)
		r.saves()
		r.brings("asks the host")
		return r
	}
	for word, disturbs := range map[string]func(*followRun){
		"no list in force":       func(r *followRun) { r.beats("l1", 0) },
		"another log's copy":     func(r *followRun) { r.f.otherLog("l9") },
		"another log's list":     func(r *followRun) { r.beats("l9", 3) },
		"a list of another base": func(r *followRun) { r.beats("l1", 90) },
	} {
		for name, run := range map[string]struct {
			waits  func(t *testing.T) *followRun
			goesOn func(*followRun)
			topics []string
			since  string
			says   string
		}{
			"the mark waits": {
				func(t *testing.T) *followRun { return hearsNoList(t, 0) }, func(r *followRun) { r.saves() }, []string{topicC}, "", "",
			},
			"the host is asked": {
				asksWith, func(r *followRun) { r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now) }, []string{topicC}, "since the move 7, ", ", followed c #40",
			},
			"gone waits": {func(t *testing.T) *followRun {
				r := asksWith(t)
				r.f.hostList(nil, false, r.now)
				r.brings("save gone")
				return r
			}, func(r *followRun) { r.saves() }, nil, "since the move 7, ", ""},
		} {
			t.Run(name+"/"+word, func(t *testing.T) {
				t.Parallel()
				r := run.waits(t)
				disturbs(r)
				r.brings()
				run.goesOn(r)
				r.brings("list start, whole [" + shortTopics(run.topics...) + "], " + run.since + "on l1:11")
				disturbs(r)
				r.brings()
				r.hears(storedList("l1", 12, run.topics...))
				r.brings("save " + listText("l1", 12, run.topics...) + run.says)
				r.saves()
				r.brings()
			})
		}
	}
}

func TestFollows_RI5_AConnectionInPlaceOfAStandingOneGivesUpItsCalls(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	old := r.f.call.number
	r.f.connect(false, r.now)
	r.brings("list add a, on l1:11")
	r.hearsOf(old, storedList("l1", 12, topicC, topicA))
	r.brings()
}

func TestFollows_FO21_AWishFromTheTimeOfAnAnswerExplainsItAlsoInAJoinedSave(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicB)
	first := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicB, topicA))
	r.brings("save l1:12 [b a], " + first)
	second := r.wishes(topicD, false)
	r.brings("list add d, on l1:12")
	r.hears(storedList("l1", 13, topicB, topicA, topicD))
	third := r.wishes(topicC, false)
	r.brings("list add c, on l1:13")
	r.hears(changedList("l1", 14, topicB, topicA, topicD, topicC))
	r.brings("list add c, on l1:14")
	r.hears(withGap(storedList("l1", 15, topicB, topicA, topicD, topicC)))
	r.saves()
	r.brings("save l1:14 [b a d c], " + second)
	r.saves()
	r.brings("save l1:15 [b a d c], " + third + ", gap")
}

func TestFollows_FO18_MailWithoutAListHoldsUpNoSecondEnd(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.ends()
	r.brings("list end l1:11")
	r.f.mailHasNoList(r.now)
	r.now = r.now.Add(time.Second)
	r.brings("list end l1:11")
}

func TestFollows_FO18_AnAnswerOfTheHostAfterTheEndHurriesNoSecondEnd(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11")
	r.hears(noListIn(7))
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.ends()
	r.brings("list end l1:11")
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.brings()
}

func TestFollows_FO18_NoRemovalIsToldAfterTheEnd(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.ends()
	r.beats("l1", 11, namesGone(topicC))
	r.brings("list end l1:11")
}

func TestFollows_FO18_OneDefiniteAnswerEndsTheWaitForAllTries(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	first := r.f.call.number
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:10")
	r.ends()
	r.waitsToEnd(0)
	r.hearsOf(first, storedList("l1", 11, topicC))
	r.brings("list end l1:11")
}

func TestFollows_FO24_TheListUnderNewRightsBeginsThePauseOfItsPair(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.f.renewed("theirs", r.now)
	r.brings("list on l1:11")
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	r.f.renewed("ours", r.now)
	r.brings("list on l1:12")
	r.hears(storedList("l1", 13, topicC))
	r.brings("save l1:13 [c]")
	r.saves()
	r.beats("l1", 14)
	r.brings("list on l1:13")
	foreign := changedList("l1", 14, topicC)
	foreign.ContextID = "theirs"
	r.hears(foreign)
	r.brings("save l1:14 [c]")
	r.saves()
	r.now = r.now.Add(10*time.Minute - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("asks for a token")
}

func TestFollows_FO4_TheEmptyListCountsInItsOwnStayAndUntilTheNextList(t *testing.T) {
	t.Parallel()
	hostHasNone := func(r *followRun) {
		r.brings("asks the host")
		r.f.hostList(nil, true, r.now)
	}
	starts := func(t *testing.T) *followRun {
		r := followsNone(t, 7)
		r.brings("list start, whole [], since the move 7")
		return r
	}
	t.Run("the answer is of another stay", func(t *testing.T) {
		t.Parallel()
		r := starts(t)
		r.hears(changedIn(9, 5, topicB))
		hostHasNone(r)
		r.brings("save l2:5 [b]", "list start, on l2:5")
	})
	t.Run("the session has moved before the answer", func(t *testing.T) {
		t.Parallel()
		r := starts(t)
		r.hears(noListIn(9))
		hostHasNone(r)
		r.brings("list start, whole [], since the move 9")
		r.hears(changedIn(9, 5, topicB))
		r.brings("save l2:5 [b]", "list start, on l2:5")
	})
	t.Run("a list has been taken in since", func(t *testing.T) {
		t.Parallel()
		r := starts(t)
		r.hears(changedIn(9, 5, topicB))
		hostHasNone(r)
		r.brings("save l2:5 [b]", "list start, on l2:5")
		r.saves()
		r.isOvertaken(changedIn(7, 6, topicC), 5*time.Second)
		hostHasNone(r)
		r.brings("save l2:6 [c]", "list start, on l2:6")
	})
}

func recoversWithTheMark(t *testing.T) *followRun {
	t.Helper()
	r := sendsWhole(t, topicC, topicB)
	r.hears(storedList("l1", 12, topicC, topicB))
	r.brings("save l1:12 [c b]")
	r.saves()
	return r
}

func TestFollows_FO5_ASecondRecoveryWaitsOnlyForSavesThatEndTheMark(t *testing.T) {
	t.Parallel()
	asks := func(r *followRun, goes string) {
		r.beats("l1", 0)
		r.brings(goes)
		r.hears(noList())
	}
	t.Run("a removal waits for its save", func(t *testing.T) {
		t.Parallel()
		r := recoversWithTheMark(t)
		r.beats("l1", 12, namesGone(topicC))
		r.brings("save l1:12 [b], " + cGone)
		asks(r, "list on l1:12")
		r.brings("list start, whole [b], on l1:12")
		r.hears(storedList("l1", 13, topicB))
		r.saves()
		r.brings("save l1:13 [b]", "list saved c, on l1:13")
	})
	t.Run("the save fails, and two more wait", func(t *testing.T) {
		t.Parallel()
		r := recoversWithTheMark(t)
		followed := r.wishes(topicA, false)
		r.brings("list add a, on l1:12")
		r.hears(storedList("l1", 13, topicC, topicB, topicA))
		save := "save l1:13 [c b a], " + followed
		r.brings(save)
		r.beats("l1", 13, namesGone(topicC))
		r.brings()
		r.f.isPutOff(r.f.news[0].number, r.now)
		asks(r, "list on l1:13")
		r.brings("list start, whole [b a], on l1:13")
		r.hears(storedList("l1", 14, topicB, topicA))
		r.brings()
		r.now = r.now.Add(5 * time.Second)
		r.brings(save)
		r.saves()
		r.brings("save l1:14 [b a], " + cGone)
	})
	t.Run("an answer's gap ends the mark", func(t *testing.T) {
		t.Parallel()
		r := recoversWithTheMark(t)
		followed := r.wishes(topicA, false)
		r.brings("list add a, on l1:12")
		r.hears(withGap(storedList("l1", 13, topicC, topicB, topicA)))
		r.brings("save l1:13 [c b a], " + followed + ", gap, slept, over")
		asks(r, "list on l1:13")
		r.brings()
		r.saves()
		r.brings("save marked")
		r.saves()
		r.brings("list start, whole [c b a], on l1:13")
	})
	t.Run("another save waits before the one that ends the mark", func(t *testing.T) {
		t.Parallel()
		r := recoversWithTheMark(t)
		first := r.wishes(topicA, false)
		r.brings("list add a, on l1:12")
		r.hears(storedList("l1", 13, topicC, topicB, topicA))
		r.brings("save l1:13 [c b a], " + first)
		second := r.wishes(topicD, false)
		r.brings("list add d, on l1:13")
		r.hears(withGap(storedList("l1", 14, topicC, topicB, topicA, topicD)))
		asks(r, "list on l1:14")
		r.brings()
		r.saves()
		r.brings("save l1:14 [c b a d], " + second + ", gap, slept, over")
		r.saves()
		r.brings("save marked")
		r.saves()
		r.brings("list start, whole [c b a d], on l1:14")
	})
}

func inLater(a native.SessionListResult, topics ...string) native.SessionListResult {
	a.Later = &native.SessionTopicsLater{Topics: topics, RetryAfterMs: 30000}
	return a
}

func offAndOnAgain(t *testing.T) *followRun {
	t.Helper()
	r := recoversWithTheMark(t)
	r.beats("l1", 12, namesGone(topicC))
	r.brings("save l1:12 [b], " + cGone)
	r.beats("l1", 13)
	r.brings("list on l1:12")
	r.hears(changedList("l1", 13, topicC, topicB))
	r.follows(topicC, true)
	r.beats("l1", 0)
	r.brings("list on l1:13")
	r.hears(noList())
	r.brings("list start, whole [c b], on l1:13")
	return r
}

func TestFollows_FO17_ATopicThatIsOnAgainKeepsItsPlaceInTheWholeList(t *testing.T) {
	t.Parallel()
	r := offAndOnAgain(t)
	r.saves()
	r.brings("save l1:13 [c b], on c changed_elsewhere")
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, whole [c b], on l1:13")
}

func TestFollows_FO17_TheLibraryAsksAgainForATopicThatIsOnAgain(t *testing.T) {
	t.Parallel()
	for _, isRepeated := range []bool{false, true} {
		t.Run(fmt.Sprintf("a second heartbeat comes %t", isRepeated), func(t *testing.T) {
			t.Parallel()
			r := offAndOnAgain(t)
			r.hears(inLater(storedList("l1", 14, topicB), topicC))
			r.saves()
			r.brings("save l1:14 [b], makes c")
			made := r.f.news[0].changes[0].number
			r.saves()
			r.now = r.now.Add(30*time.Second - time.Millisecond)
			r.brings()
			r.now = r.now.Add(time.Millisecond)
			r.brings("list add c, on l1:14")
			r.hears(storedList("l1", 15, topicB, topicC))
			r.brings(fmt.Sprintf("save l1:15 [b c], followed c #%d", made))
			r.saves()
			r.now = r.now.Add(time.Hour)
			r.brings()
		})
	}
}

func TestFollows_FO17_TheLibraryAsksNoMoreForATopicThatIsOff(t *testing.T) {
	t.Parallel()
	r := recoversWithTheMark(t)
	r.beats("l1", 0)
	r.brings("list on l1:12")
	r.hears(noList())
	r.beats("l1", 12, namesGone(topicC))
	r.brings("save l1:12 [b], "+cGone, "list start, whole [c b], on l1:12")
	r.hears(inLater(storedList("l1", 13, topicB), topicC))
	r.saves()
	r.brings("save l1:13 [b]")
	r.saves()
	r.now = r.now.Add(time.Hour)
	r.brings()
}

func TestFollows_FO17_ANoticeNamesTheHostsFollowBesideTheLibrarysOwn(t *testing.T) {
	t.Parallel()
	r := recoversWithTheMark(t)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(storedList("l1", 13, topicC, topicB, topicA))
	r.f.next(r.now, false)
	r.beats("l1", 13, namesGone(topicC))
	r.beats("l1", 14)
	r.brings("list on l1:13")
	r.hears(changedList("l1", 14, topicC, topicB, topicA))
	marked := r.follows(topicC, true)
	r.beats("l1", 0)
	r.brings("list on l1:14")
	r.hears(noList())
	r.brings("list start, whole [c b a], on l1:14")
	r.hears(inLater(storedList("l1", 15, topicB, topicA), topicC))
	r.saves()
	r.brings(fmt.Sprintf("save l1:13 [b a], %s, removed c #%d", cGone, marked))
	r.saves()
	r.brings("save l1:15 [b a], makes c")
}

func TestFollows_FO12_AChangeThatTheJoinedSaveAnswersExplainsNothing(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		had, has []string
		ends     bool
		says     string
	}{
		"followed, ended, and followed by another program": {[]string{topicB}, []string{topicB, topicC}, false, "save l1:15 [b c], on c changed_elsewhere, "},
		"ended, followed, and ended by another program":    {[]string{topicB, topicC}, []string{topicB}, true, "save l1:15 [b], off c changed_elsewhere, "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicB, topicC)
			if len(run.had) == 1 {
				r = signedInWith(t, topicB)
			}
			slow := r.wishes(topicA, false)
			r.f.next(r.now, false)
			r.hears(storedList("l1", 12, run.had...))
			if n := r.f.next(r.now, false).news; n == nil {
				t.Fatalf("the save that is slow does not go: %s", slow)
			}
			first := r.wishes(topicC, run.ends)
			r.f.next(r.now, false)
			r.hears(storedList("l1", 13, run.has...))
			second := r.wishes(topicC, !run.ends)
			r.f.next(r.now, false)
			r.hears(storedList("l1", 14, run.had...))
			r.wishes(topicD, false)
			r.brings("list add d, on l1:14")
			r.hears(changedList("l1", 15, run.has...))
			r.saves()
			r.brings(run.says+first+", "+second, "list add d, on l1:15")
		})
	}
}

func TestFollows_FO17_ATopicInLaterIsNotGoneInAJoinedSave(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC, topicB)
	r.beats("l1", 10, namesGone(topicA))
	r.brings("save l1:10 [c b], off a private_project")
	r.hears(inLater(storedList("l1", 12, topicB), topicC))
	r.wishes(topicD, false)
	r.f.next(r.now, false)
	r.hears(storedList("l1", 13, topicB, topicD))
	r.saves()
	if n := r.f.next(r.now, false).news; n == nil || n.takenOff[topicC] != "" || len(n.changes) != 1 {
		t.Fatalf("the host is to save %+v, want the library's own follow of c and no word that c is gone", n)
	}
}

func holdsAForeignList(t *testing.T) *followRun {
	t.Helper()
	r := signedInWith(t, topicC)
	r.f.renewed("ours", r.now)
	r.brings("list on l1:11")
	r.hears(foreignList(12))
	r.brings("asks for a token", "save l1:12 [c]")
	r.saves()
	r.f.renewed("ours", r.now)
	r.brings("list on l1:12")
	r.hears(storedList("l1", 13, topicC))
	r.brings("save l1:13 [c]")
	r.saves()
	r.beats("l1", 14)
	r.brings("list on l1:13")
	r.hears(foreignList(14))
	r.brings("save l1:14 [c]")
	r.saves()
	r.now = r.now.Add(2 * time.Minute)
	r.brings()
	return r
}

func foreignList(seq uint64) native.SessionListResult {
	a := changedList("l1", seq, topicC)
	a.ContextID = "theirs"
	return a
}

func TestFollows_FO24_TheNewestHeartbeatDecidesOnThePassivePause(t *testing.T) {
	t.Parallel()
	t.Run("another number, and then no list", func(t *testing.T) {
		t.Parallel()
		r := holdsAForeignList(t)
		r.beats("l1", 15)
		r.brings()
		r.beats("l1", 0)
		r.brings("asks for a token")
		r.f.renewed("ours", r.now)
		r.brings("list on l1:14")
	})
	t.Run("another number, and then another log", func(t *testing.T) {
		t.Parallel()
		r := holdsAForeignList(t)
		r.beats("l1", 15)
		r.brings()
		r.beats("l2", 3)
		r.brings("asks for a token")
		r.f.renewed("ours", r.now)
		r.brings("list start")
	})
	t.Run("the same number with another write", func(t *testing.T) {
		t.Parallel()
		r := holdsAForeignList(t)
		r.beats("l1", 14, func(h *followBeat) { h.write = callID(99) })
		r.now = r.now.Add(8*time.Minute - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings("asks for a token")
	})
}

func TestFollows_FO12_ARunningProgramHearsOfARemovalAlsoWithoutABase(t *testing.T) {
	t.Parallel()
	for _, answer := range []listNumber{{"l2", 5}, {"l1", 8}} {
		at := fmt.Sprintf("%s:%d", answer.logID, answer.seq)
		t.Run("stored as "+at, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC, topicB)
			r.beats("l2", 0)
			r.brings("list start")
			r.hears(noListIn(7))
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			r.beats("l2", 4, namesGone(topicC))
			r.brings("save l1:11 [b], " + cGone)
			r.f.hostList([]followChange{hostChange(topicC, false, 40), hostChange(topicB, false, 41)}, true, r.now)
			r.brings("list start, whole [c b], since the move 7")
			r.hears(storedList(answer.logID, answer.seq, topicC, topicB))
			r.brings()
			r.saves()
			r.brings("save " + at + " [c b], followed c #40, followed b #41")
			r.saves()
			r.beats(answer.logID, 0)
			r.brings("list on " + at)
			r.hears(noList())
			r.brings("list start, whole [c b], on " + at)
		})
	}
}

func TestFollows_FO24_AHeartbeatWithoutAListLeavesTheOtherPauses(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		happens func(r *followRun)
		pause   time.Duration
		list    string
	}{
		"after changed for the fourth time": {func(r *followRun) {
			seq := uint64(14)
			for _, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second} {
				seq++
				r.hears(foreignList(seq))
				r.brings("save " + listText("l1", seq, topicC))
				r.saves()
				r.now = r.now.Add(pause)
				r.brings(fmt.Sprintf("list on l1:%d", seq))
			}
			r.hears(foreignList(18))
			r.brings("save l1:18 [c]")
			r.saves()
		}, 30 * time.Second, "list on l1:18"},
		"a wait that the service names": {func(r *followRun) { r.isRefused(native.SessionCallRefusalUnavailable, 60000) }, time.Minute, "list on l1:14"},
		"no answer":                     {func(*followRun) {}, 10 * time.Second, "list on l1:14"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := holdsAForeignList(t)
			r.beats("l1", 0)
			r.brings("asks for a token")
			r.f.renewed("ours", r.now)
			r.brings("list on l1:14")
			run.happens(r)
			r.beats("l1", 0)
			r.now = r.now.Add(run.pause - time.Millisecond)
			r.brings()
			r.now = r.now.Add(time.Millisecond)
			r.brings(run.list)
		})
	}
}

func TestFollows_FO24_AFollowThatAWaitingNoticeEndsIsNoChangeOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, isMarked := range []bool{true, false} {
		t.Run(fmt.Sprintf("marked %t", isMarked), func(t *testing.T) {
			t.Parallel()
			r := holdsAForeignList(t)
			r.beats("l1", 14, namesGone(topicC))
			r.brings("save l1:14 [], " + cGone)
			r.follows(topicC, isMarked)
			if isMarked {
				r.brings()
				return
			}
			r.brings("asks for a token")
		})
	}
}

func TestFollows_FO12_ARemovalFromBeforeTheFirstListIsToldOnce(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC, topicB))
	r.brings("list start, on l1:10")
	r.beats("l1", 10, namesGone(topicC))
	r.brings("save l1:10 [b], " + cGone)
	r.hears(withoutTopic(storedList("l1", 11, topicB), topicC))
	r.saves()
	r.brings("save l1:11 [b]", "list saved c, on l1:11")
}

func TestFollows_LO10_AQuestionAboutTheOldLogEndsWithIt(t *testing.T) {
	t.Parallel()
	t.Run("a number of the new log is asked about", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 11, wantsNames)
		r.brings("list start, on l1:11")
		r.beats("l1", 12)
		r.hears(changedList("l2", 5, topicC))
		r.brings("save l2:5 [c]", "list start, on l2:5")
		r.saves()
		r.beats("l2", 9)
		r.hears(storedList("l2", 6, topicC))
		r.brings("save l2:6 [c]", "list on l2:6")
	})
	t.Run("the old log's number is not", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		followed := r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.beats("l1", 12)
		r.hears(storedList("l2", 5, topicC, topicA))
		r.brings("save l2:5 [c a], " + followed)
	})
}

func TestFollows_LO9_TheAnswerToAnOlderCallEndsNoSignIn(t *testing.T) {
	t.Parallel()
	signsInBeside := func(t *testing.T) (r *followRun, follow, signIn uint64, followed string) {
		t.Helper()
		r = signedInWith(t, topicC)
		followed = r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		follow = r.f.call.number
		r.beats("l1", 11, wantsNames)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list start, on l1:11")
		return r, follow, r.f.call.number, followed
	}
	t.Run("the sign-in is stored", func(t *testing.T) {
		t.Parallel()
		r, follow, signIn, _ := signsInBeside(t)
		r.hearsOf(follow, changedList("l1", 12, topicC))
		r.brings()
		r.hearsOf(signIn, storedList("l1", 12, topicC))
		r.brings("save l1:12 [c]", "list add a, on l1:12")
	})
	t.Run("the sign-in is answered with the follow's list", func(t *testing.T) {
		t.Parallel()
		r, follow, signIn, followed := signsInBeside(t)
		r.hearsOf(follow, storedList("l1", 12, topicC, topicA))
		r.brings()
		r.hearsOf(signIn, changedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a]", "list start, on l1:12")
		r.saves()
		r.hears(storedList("l1", 13, topicC, topicA))
		r.brings("save l1:13 [c a]", "list add a, on l1:13")
		r.saves()
		r.hears(storedList("l1", 14, topicC, topicA))
		r.brings("save l1:14 [c a], " + followed)
	})
	t.Run("the sign-in has no answer", func(t *testing.T) {
		t.Parallel()
		r, follow, _, _ := signsInBeside(t)
		r.hearsOf(follow, changedList("l1", 12, topicC))
		r.brings()
		r.now = r.now.Add(20*time.Second - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings("list start, on l1:11")
	})
}

func TestFollows_LO9_OneSignInAnswersTheNumberAndTheNames(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 12, wantsNames)
	r.brings("list start, on l1:11")
	r.beats("l1", 13, wantsNames)
	r.brings()
	r.hears(storedList("l1", 14, topicC))
	r.brings("save l1:14 [c]")
}

func TestFollows_FO18_AnotherLogLeavesTheEndItsNewestList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.f.otherLog("l2")
	r.ends()
	r.brings("list end l1:11")
}

func TestFollows_Tries_AnOlderTrysWaitTakesNoLongerOnesPlace(t *testing.T) {
	t.Parallel()
	r, first, second, _, _ := asksTwice(t)
	r.isRefusedOf(second, native.SessionCallRefusalUnavailable, time.Minute)
	r.isRefusedOf(first, native.SessionCallRefusalUnavailable, 20*time.Second)
	r.now = r.now.Add(time.Minute - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add a b, on l1:11")
}

func TestFollows_FO8_AJoinedSaveKeepsTheReasonOfATopicFromAMove(t *testing.T) {
	t.Parallel()
	for name, joins := range map[string]func(r *followRun){
		"another answer": func(r *followRun) {
			r.wishes(topicD, false)
			r.f.next(r.now, false)
			r.hears(changedList("l1", 14, topicB, topicA, topicC))
		},
		"a heartbeat": func(r *followRun) { r.beats("l1", 13, namesGone(topicB)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicB)
			r.wishes(topicA, false)
			r.f.next(r.now, false)
			r.hears(storedList("l1", 12, topicB, topicA))
			r.f.next(r.now, false)
			r.beats("l1", 12, wantsNames)
			r.brings("list start, on l1:12")
			a := storedList("l1", 13, topicB, topicA, topicC)
			a.Added = []string{topicC}
			r.hears(a)
			joins(r)
			r.saves()
			if n := r.f.next(r.now, false).news; n == nil || n.takenOn[topicC] != takenOnByMove {
				t.Fatalf("the host is to save %+v, want that c came by the move", n)
			}
		})
	}
}

func TestFollows_SU10_AHeartbeatThatWantsTheNamesAndNamesAnotherLogBringsAStartWithoutABase(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l2", 5, wantsNames)
	r.brings("list start")
	r.hears(changedList("l2", 5, topicC))
	r.brings("save l2:5 [c]", "list start, on l2:5")
}

func TestFollows_LO3_ALateCopyOfASecondOldLogHidesNoneOfTheFirst(t *testing.T) {
	t.Parallel()
	for _, returns := range []string{"l1", "l2"} {
		t.Run("the page names "+returns, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			for _, logID := range []string{"l2", "l3"} {
				r.beats(logID, 5)
				r.brings("list start")
				r.hears(storedList(logID, 6, topicC))
				r.brings("save " + listText(logID, 6, topicC))
				r.saves()
			}
			r.f.pageNames(returns)
			r.brings()
			r.f.otherLog("l1")
			r.f.otherLog("l2")
			r.f.pageNames("l3")
			r.brings()
			r.f.pageNames(returns)
			r.brings("list start")
			r.hears(storedList(returns, 7, topicC))
			r.brings("save " + listText(returns, 7, topicC))
			r.saves()
			for range 3 {
				for _, logID := range []string{"l1", "l2", "l3"} {
					r.f.pageNames(logID)
					r.brings()
				}
			}
		})
	}
}

func TestFollows_LO3_ALiveCopyOfAnotherLogSignsInAlsoWhileTheHostIsAsked(t *testing.T) {
	t.Parallel()
	asked := func(t *testing.T) *followRun {
		t.Helper()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(changedList("l1", 9, topicC))
		r.brings("asks the host")
		return r
	}
	answers := func(r *followRun) {
		r.brings()
		r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	}
	t.Run("a live copy", func(t *testing.T) {
		t.Parallel()
		r := asked(t)
		r.f.otherLog("l2")
		if r.f.mail().reads {
			t.Error("mail is read, and a sign-in is owed for the new log")
		}
		answers(r)
		r.brings("save l1:9 [c]", "list start")
		r.saves()
		r.isOvertaken(changedList("l2", 5, topicC), 5*time.Second)
		r.brings("save l2:5 [c]", "list start, on l2:5")
	})
	t.Run("a live copy of the log of the list that waits", func(t *testing.T) {
		t.Parallel()
		r := sendsWhole(t, topicC)
		r.hears(changedList("l2", 5, topicC))
		r.brings("asks the host")
		r.f.otherLog("l2")
		answers(r)
		r.brings("save l2:5 [c]", "list start, on l2:5")
	})
	t.Run("a heartbeat's log and number", func(t *testing.T) {
		t.Parallel()
		for _, names := range []listNumber{{"l2", 3}, {"l1", 90}, {"l1", 0}} {
			r := asked(t)
			r.beats(names.logID, names.seq)
			answers(r)
			r.brings("save l1:9 [c]", "list add a c, on l1:9")
		}
	})
	t.Run("a heartbeat's other words", func(t *testing.T) {
		t.Parallel()
		r := asked(t)
		r.beats("l2", 3, wantsNames, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
		answers(r)
		r.brings("list start, on l1:9")
	})
}

func TestFollows_LO9_AHeartbeatFromAfterTheLastSignInAsksForTheNames(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	early := followBeat{list: listNumber{"l1", 10}, write: callID(10), answers: r.f.answers, saves: r.f.saves, sent: r.now, names: true}
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	r.saves()
	r.f.beats(early, r.now)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	late := early
	late.answers = r.f.answers
	r.hears(storedList("l1", 12, topicC, topicA))
	r.f.beats(late, r.now)
	r.brings("save l1:12 [c a], "+followed, "list start, on l1:12")
}

func TestFollows_FO12_ASecondRemovalIsToldAndNamedAsSavedWhileAnOlderAnswerComes(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.brings("list saved c, on l1:11")
	r.hears(storedList("l1", 12))
	r.brings("save l1:12 []")
	r.saves()
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.beats("l1", 14)
	r.beats("l1", 15, namesGone(topicC))
	r.brings("save l1:12 [], " + cGone)
	r.saves()
	r.hears(storedList("l1", 13, topicA))
	r.brings("save l1:13 [a], "+followed, "list saved c, on l1:13")
	r.saves()
	r.hears(withoutTopic(storedList("l1", 15, topicA), topicC))
	r.brings("save l1:15 [a]")
	r.saves()
	r.now = r.now.Add(5 * time.Second)
	r.brings("list saved c, on l1:15")
}

func TestFollows_LO11_ALowerOwnListIsTheFirstOneOnlyUnderNewRights(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.f.next(r.now, false)
	r.hears(storedList("l1", 8, topicC, topicA))
	if first := r.f.mail().first; first != (listNumber{"l1", 11}) {
		t.Fatalf("after a lower own list the first one is %+v, want 11", first)
	}
	r.f.next(r.now, false)
	r.saves()
	r.f.disconnect()
	r.f.connect(true, r.now)
	r.brings("list on l1:8")
	r.hears(storedList("l1", 8, topicC, topicA))
	if first := r.f.mail().first; first != (listNumber{"l1", 8}) {
		t.Fatalf("under new rights the first list is %+v, want 8", first)
	}
}

func TestFollows_LO16_WhileTheHostIsAskedNoHeartbeatsNumberCounts(t *testing.T) {
	t.Parallel()
	for _, isLive := range []bool{false, true} {
		t.Run(fmt.Sprintf("a live copy of another log %t", isLive), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 0)
			r.brings("list on l1:11")
			r.hears(noListIn(7))
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			if isLive {
				r.f.otherLog("l2")
			} else {
				r.beats("l2", 4)
				r.brings()
				r.beats("l1", 90)
				r.brings()
				r.beats("l1", 0)
				r.brings()
				r.beats("l1", 11, wantsNames)
			}
			r.brings()
			if r.f.mail().reads {
				t.Error("mail is read, and a sign-in is owed")
			}
			r.now = r.now.Add(3 * time.Minute)
			r.brings()
			given := hostChange(topicC, false, 40)
			given.since = r.now
			r.f.hostList([]followChange{given}, true, r.now)
			r.brings("list start, whole [c], since the move 7, on l1:11")
			r.hears(storedList("l2", 5, topicC))
			r.brings("save l2:5 [c], followed c #40")
			r.saves()
			r.beats("l2", 6)
			r.brings("list on l2:5")
		})
	}
}

func TestFollows_FO12_AnOwnEndThatIsStoredLeavesNoNoticeToBeNamedAsSaved(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	ended := r.wishes(topicC, true)
	r.brings("list remove c, on l1:11")
	r.hears(storedList("l1", 12))
	r.saves()
	r.brings("save l1:12 [], " + ended)
	r.saves()
	r.brings()
}

func behindASlowSave(t *testing.T, topics ...string) *followRun {
	t.Helper()
	r := signedInWith(t, topics...)
	r.beats("l1", 11, namesGone(topicA))
	r.brings("save " + listText("l1", 11, topics...) + ", off a private_project")
	return r
}

func TestFollows_FO21_AWishThatWasAnsweredBehindASlowSaveExplainsNothing(t *testing.T) {
	t.Parallel()
	brings := func(r *followRun, a native.SessionListResult) {
		r.Helper()
		if due := r.f.next(r.now, false); due.list == nil || due.news != nil {
			r.Fatalf("%+v comes, want a list behind the slow save", due)
		}
		r.hears(a)
	}
	t.Run("an end, a follow, and an end by another program", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB, topicC)
		ended := r.wishes(topicC, true)
		brings(r, changedList("l1", 13, topicB, topicC))
		brings(r, storedList("l1", 14, topicB))
		followed := r.wishes(topicC, false)
		brings(r, storedList("l1", 15, topicB, topicC))
		r.wishes(topicD, false)
		brings(r, changedList("l1", 16, topicB))
		r.now = r.now.Add(5 * time.Second)
		r.saves()
		r.brings("save l1:16 [b], off c changed_elsewhere, "+ended+", "+followed, "list add d, saved a, on l1:16")
	})
	t.Run("a refusal, and a follow by another program", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB)
		followed := r.wishes(topicC, false)
		a := storedList("l1", 13, topicB)
		a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: closedWord}}
		brings(r, a)
		r.wishes(topicD, false)
		brings(r, changedList("l1", 14, topicB, topicC))
		r.saves()
		r.brings("save l1:14 [b c], on c changed_elsewhere, "+strings.Replace(followed, "followed", closedWord, 1), "list add d, saved a, on l1:14")
	})
	t.Run("a follow that is too long alone, and a follow by another program", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB)
		followed := r.wishes(topicC, false)
		brings(r, changedList("l1", 13, topicB))
		if due := r.f.next(r.now, false); due.list == nil || !slices.Equal(due.list.Add, []string{topicC}) {
			t.Fatalf("%+v comes, want the follow once more", due)
		}
		r.isRefused(native.SessionCallRefusalListTooLarge, 0)
		r.wishes(topicD, false)
		brings(r, changedList("l1", 14, topicB, topicC))
		r.now = r.now.Add(5 * time.Second)
		r.saves()
		r.brings("save l1:14 [b c], on c changed_elsewhere, "+strings.Replace(followed, "followed", native.SessionCallRefusalListTooLarge, 1), "list add d, saved a, on l1:14")
	})
	t.Run("a time in later, a follow, and an end by another program", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB)
		followed := r.wishes(topicC, false)
		brings(r, inLater(storedList("l1", 13, topicB), topicC))
		r.now = r.now.Add(30 * time.Second)
		brings(r, storedList("l1", 14, topicB, topicC))
		r.wishes(topicD, false)
		brings(r, changedList("l1", 15, topicB))
		r.saves()
		r.brings("save l1:15 [b], off c changed_elsewhere, "+followed, "list add d, saved a, on l1:15")
	})
}

func TestFollows_LO9_AnOlderCallsListOfAnotherLogChangesNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	query := r.f.call.number
	r.beats("l1", 12, wantsNames)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:11")
	signIn := r.f.call.number
	r.hearsOf(query, changedList("l2", 5, topicC))
	r.brings()
	r.hearsOf(signIn, changedList("l2", 5, topicC))
	r.brings("save l2:5 [c]", "list start, on l2:5")
}

func TestFollows_HB4_OnlyTheEndOfAHostsWishSettles(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	before := r.f.settled
	r.f.answersChange(&followNews{}, &followChange{topic: topicB, number: madeHere | 1}, nil)
	if r.f.settled != before {
		t.Fatal("the end of a wish that the library made itself settles something")
	}
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	if r.f.settled != before+1 {
		t.Fatalf("%d answers have settled something, want one for the host's wish", r.f.settled-before)
	}
	r.brings("save l1:12 [c a], followed a #2")
	r.saves()
	r.beats("l1", 12, namesGone(topicC))
	r.brings("save l1:12 [a], off c private_project")
	r.saves()
	r.brings("list saved c, on l1:12")
	r.hears(storedList("l1", 13, topicA))
	if r.f.removals[topicC] != nil || r.f.settled != before+1 {
		t.Fatalf("the removal stands as %+v after its confirmation, which settles %d answers, want neither", r.f.removals[topicC], r.f.settled-before-1)
	}
}
