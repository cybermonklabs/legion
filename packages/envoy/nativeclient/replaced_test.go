package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	sessionA, sessionB, sessionD = "01a2a80a-e8ad-7241-9081-00000000000a", "01a2a80a-e8ad-7241-9081-00000000000b", "01a2a80a-e8ad-7241-9081-00000000000d"
	sessionE                     = "01a2a80a-e8ad-7241-9081-00000000000e"
)

func shortSessions(sessions ...string) (short []string) {
	for _, s := range sessions {
		if name, is := strings.CutPrefix(s, "01a2a80a-e8ad-7241-9081-00000000000"); is {
			s = strings.ToUpper(name)
		}
		short = append(short, s)
	}
	return short
}

func isTaken(session string) ReplacedSession {
	return ReplacedSession{Session: session, Answer: ReplacedTaken}
}

func unanswered(sessions ...string) (all []ReplacedSession) {
	for _, s := range sessions {
		all = append(all, ReplacedSession{Session: s})
	}
	return all
}

func replaces(t *testing.T, names ...ReplacedSession) *followRun {
	t.Helper()
	saved := savedList(10, topicC)
	saved.replaced = names
	return runsWith(t, saved)
}

func says(a native.SessionListResult, words map[string]native.SessionReplaced) native.SessionListResult {
	a.Replaced = words
	return a
}

var (
	wordTaken = native.SessionReplaced{Status: native.SessionReplacedStatusTaken}
	wordLater = native.SessionReplaced{Status: native.SessionReplacedStatusLater}
	wordHeld  = native.SessionReplaced{Status: native.SessionReplacedStatusHeld, By: sessionE}
	wordAgain = native.SessionReplaced{Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: 5_000}
)

func TestFollows_SU6_EachAnswerToANameIsToldOnce(t *testing.T) {
	t.Parallel()
	r := replaces(t, unanswered(sessionB, sessionA, sessionD)...)
	r.brings("list start, on l1:10, replaces B A D")
	r.hears(says(storedList("l1", 11, topicC), map[string]native.SessionReplaced{sessionB: wordTaken, sessionA: wordLater, sessionD: wordHeld}))
	r.brings("save l1:11 [c], B taken, A later, D held by E")
	r.saves()
	r.brings()
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11, replaces B A D")
	r.hears(says(storedList("l1", 12, topicC), map[string]native.SessionReplaced{sessionB: wordTaken, sessionA: wordTaken, sessionD: wordHeld}))
	r.brings("save l1:12 [c], A taken")
	r.saves()
	r.beats("l1", 12)
	r.brings()
}

func TestFollows_SU34_ANameWithoutAnAnswerGoesAgainWithoutASignIn(t *testing.T) {
	t.Parallel()
	r := replaces(t, unanswered(sessionA, sessionB)...)
	r.brings("list start, on l1:10, replaces A B")
	r.hears(says(storedList("l1", 11, topicC), map[string]native.SessionReplaced{sessionA: wordTaken, sessionB: wordAgain}))
	r.brings("save l1:11 [c], A taken")
	r.saves()
	stored := r.now
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + followed)
	r.saves()
	for seq := uint64(13); r.now.Before(stored.Add(70 * time.Second)); seq++ {
		if until, want := r.f.mail().ownWaitsUntil, stored.Add(time.Minute); !until.Equal(want) {
			t.Fatalf("the own mail waits until %s, want %s", until, want)
		}
		r.now = r.now.Add(7 * time.Second)
		r.brings("list on l1:" + fmt.Sprint(seq-1) + ", replaces B")
		r.hears(says(storedList("l1", seq, topicC, topicA), map[string]native.SessionReplaced{sessionB: wordAgain}))
		r.brings("save l1:" + fmt.Sprint(seq) + " [c a]")
		r.saves()
		r.brings()
	}
	r.now = r.now.Add(7 * time.Second)
	due := r.f.next(r.now, false)
	if due.list == nil || !slices.Equal(due.list.Replaces, []string{sessionB}) {
		t.Fatalf("%+v goes", due.list)
	}
	r.hears(says(storedList("l1", 90, topicC, topicA), map[string]native.SessionReplaced{sessionB: wordTaken}))
	r.brings("save l1:90 [c a], B taken")
	if until := r.f.mail().ownWaitsUntil; !until.IsZero() {
		t.Errorf("each name has its answer, and the own mail waits until %s", until)
	}
}

func TestFollows_SU34_AStartNamesEverySessionOrNone(t *testing.T) {
	t.Parallel()
	t.Run("one of two lacks its answer", func(t *testing.T) {
		t.Parallel()
		r := replaces(t, ReplacedSession{Session: sessionB}, isTaken(sessionA))
		r.brings("list start, on l1:10")
		r.hears(storedList("l1", 11, topicC))
		r.brings("save l1:11 [c]", "list on l1:11, replaces B")
		if until, want := r.f.mail().ownWaitsUntil, r.now.Add(time.Minute); !until.Equal(want) {
			t.Errorf("until B has its answer the own mail waits until %s, want %s", until, want)
		}
		r.saves()
		r.hears(says(storedList("l1", 12, topicC), map[string]native.SessionReplaced{sessionB: wordTaken}))
		r.brings("save l1:12 [c], B taken")
	})
	t.Run("one of two lacks its answer, and the records were restored", func(t *testing.T) {
		t.Parallel()
		r := replaces(t, ReplacedSession{Session: sessionB}, isTaken(sessionA))
		r.brings("list start, on l1:10")
		r.beats("l1", 10, wantsNames)
		r.hears(storedList("l1", 11, topicC))
		r.brings("save l1:11 [c]", "list start, on l1:11, replaces B A")
		r.saves()
		r.hears(says(storedList("l1", 12, topicC), map[string]native.SessionReplaced{sessionB: wordTaken, sessionA: wordTaken}))
		r.brings("save l1:12 [c], B taken")
		r.saves()
		r.brings()
	})
	t.Run("each has its answer", func(t *testing.T) {
		t.Parallel()
		r := replaces(t, isTaken(sessionB), isTaken(sessionA))
		r.brings("list start, on l1:10")
		r.hears(storedList("l1", 11, topicC))
		r.brings("save l1:11 [c]")
		r.saves()
		r.brings()
	})
	t.Run("the session has replaced none", func(t *testing.T) {
		t.Parallel()
		r := replaces(t)
		r.brings("list start, on l1:10")
		if sent := r.f.sent.request.Replaces; sent == nil || len(sent) != 0 {
			t.Errorf("the list replaces %q, want to say that there are none", sent)
		}
	})
}

func TestFollows_SU26_AWholeListNamesThemAll(t *testing.T) {
	t.Parallel()
	r := replaces(t, isTaken(sessionB), isTaken(sessionA))
	r.brings("list start, on l1:10")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [c], on l1:10, replaces B A")
	unknown := native.SessionReplaced{Status: "a word of a later release"}
	r.hears(says(storedList("l1", 12, topicC), map[string]native.SessionReplaced{sessionB: unknown, sessionA: wordTaken}))
	r.brings("save l1:12 [c], B unknown")
}

func TestFollows_SU37_ChangedAnswersNoName(t *testing.T) {
	t.Parallel()
	r := replaces(t, unanswered(sessionA)...)
	r.brings("list start, on l1:10, replaces A")
	r.hears(says(storedList("l1", 11, topicC), map[string]native.SessionReplaced{sessionA: wordAgain}))
	r.brings("save l1:11 [c]")
	r.saves()
	r.now = r.now.Add(7 * time.Second)
	r.brings("list on l1:11, replaces A")
	r.isOvertaken(changedList("l1", 12, topicC), 0)
	r.brings("save l1:12 [c]", "list on l1:12, replaces A")
	r.saves()
	r.isOvertaken(changedList("l1", 13, topicC), 5*time.Second)
	r.brings("save l1:13 [c]", "list on l1:13, replaces A")
}

func TestFollows_SU23_TheSessionsThatAreLeftOutAreToldOnceForEachCount(t *testing.T) {
	t.Parallel()
	leavesOut := func(a native.SessionListResult, count, since uint64) native.SessionListResult {
		a.List.LeftOut, a.List.LeftOutSince = count, since
		return a
	}
	r := replaces(t, isTaken(sessionA))
	r.brings("list start, on l1:10")
	r.hears(leavesOut(storedList("l1", 11, topicC), 12, 1_000))
	r.brings("save l1:11 [c], 12 left out since 1000")
	r.saves()
	for seq, run := range []struct {
		count, since uint64
		told         string
	}{{12, 1_000, ""}, {13, 2_000, ", 13 left out since 2000"}, {13, 2_000, ""}} {
		followed := r.wishes(topicB, seq%2 == 1)
		due := r.f.next(r.now, false)
		if due.list == nil {
			t.Fatal("no list goes")
		}
		topics := []string{topicC, topicB}
		if seq%2 == 1 {
			topics = topics[:1]
		}
		at := uint64(seq + 12)
		r.hears(leavesOut(storedList("l1", at, topics...), run.count, run.since))
		r.brings("save " + listText("l1", at, topics...) + ", " + followed + run.told)
		r.saves()
	}
}

func TestFollows_ANameThatNoListCanHoldIsLeftOut(t *testing.T) {
	t.Parallel()
	r := replaces(t, unanswered("no session", sessionA, me, sessionA)...)
	r.brings("save no session unknown", "list start, on l1:10, replaces A")
}

func TestFollows_SU34_NamesThatWaitGoTogetherInOneList(t *testing.T) {
	t.Parallel()
	again := func(wait uint64) native.SessionReplaced {
		return native.SessionReplaced{Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: wait}
	}
	r := replaces(t, unanswered(sessionA, sessionB, sessionD)...)
	r.brings("list start, on l1:10, replaces A B D")
	r.hears(says(storedList("l1", 11, topicC), map[string]native.SessionReplaced{sessionA: again(5_000), sessionB: again(40_000), sessionD: wordTaken}))
	r.brings("save l1:11 [c], D taken")
	r.saves()
	r.now = r.now.Add(39 * time.Second)
	r.brings()
	r.now = r.now.Add(11 * time.Second)
	r.brings("list on l1:11, replaces A B")
}

func TestFollows_ATopicGoesBetweenTwoListsWithNamesThatAreRefused(t *testing.T) {
	t.Parallel()
	r := replaces(t, ReplacedSession{Session: sessionB}, isTaken(sessionA))
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]", "list on l1:11, replaces B")
	r.saves()
	followed := r.wishes(topicA, false)
	r.isRefused(native.SessionCallRefusalUnavailable, 2_000)
	r.now = r.now.Add(3 * time.Second)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], "+followed, "list on l1:12, replaces B")
}
