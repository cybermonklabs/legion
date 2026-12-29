package nativeclient

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (w *followWorld) plays(t *testing.T, events ...string) {
	t.Helper()
	for _, e := range events {
		if !w.happens(e) {
			t.Fatalf("%q cannot happen here; calls %q, heard %q", e, w.calls, w.heard)
		}
	}
}

func (w *followWorld) follows(t *testing.T, topic string, want bool) {
	t.Helper()
	if got := slices.Contains(w.topics, topic); got != want {
		t.Errorf("the service follows %s %t in the end, want %t", topic, got, want)
	}
}

func (w *followWorld) sees(t *testing.T, calls, heard string) {
	t.Helper()
	split := func(s string) []string {
		return slices.DeleteFunc(strings.Split(s, "; "), func(s string) bool { return s == "" })
	}
	if want := split(calls); !slices.Equal(w.calls, want) {
		t.Errorf("the calls are\n%q, want\n%q", w.calls, want)
	}
	if want := split(heard); !slices.Equal(w.heard, want) {
		t.Errorf("the host heard\n%q, want\n%q", w.heard, want)
	}
	w.settles()
	if w.wrong != "" {
		t.Error(w.wrong)
	}
}

const signedIn = "start; start, on l1:10"

func signsIn(t *testing.T) *followWorld {
	t.Helper()
	w := newFollowWorld()
	w.plays(t, "the list is answered", "the list is answered")
	return w
}

func TestFollows_FO1_AStartWithoutAChange(t *testing.T) {
	t.Parallel()
	signsIn(t).sees(t, signedIn, "")
}

func TestFollows_FO2_ACrashBeforeTheAnswerIsSaved(t *testing.T) {
	t.Parallel()
	t.Run("before the answer", func(t *testing.T) {
		t.Parallel()
		w := signsIn(t)
		w.plays(t, "the agent follows A", "the request is lost", "the program starts again", "the list is answered", "the list is answered", "the host saves")
		w.sees(t, signedIn+"; add a, on l1:11; start, on l1:11; add a, on l1:12", "followed a")
	})
	t.Run("before the refusal is saved", func(t *testing.T) {
		t.Parallel()
		w := signsIn(t)
		w.plays(t, "A is closed", "the agent follows A", "the list is answered", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves")
		w.sees(t, signedIn+"; add a, on l1:11; start, on l1:11; start, on l1:12; add a, on l1:13", "refused a: private_project; refused a: private_project")
	})
}

func TestFollows_FO3_TwoProgramsChangeTheList(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "another program follows B", "the agent follows A", "the list is answered", "the list is answered", "the host saves", "the host saves")
	w.sees(t, signedIn+"; add a, on l1:11; add a, on l1:12", "taken on b: changed_elsewhere; followed a")
	w.follows(t, topicA, true)
	w.follows(t, topicB, true)
}

func TestFollows_TheHostHearsWhatAnotherProgramChanged(t *testing.T) {
	t.Parallel()
	const gone = "taken off c: changed_elsewhere"
	for name, run := range map[string]struct{ events, calls, heard []string }{
		"a follow": {
			[]string{"another program follows B", "the agent follows A", "the list is answered", "the host saves", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12"}, []string{"taken on b: changed_elsewhere", "followed a"},
		},
		"an end, and the topic comes back": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host saves", "another program follows C", "the list is answered", "the list is answered", "the host saves", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12", "add a, on l1:13"}, []string{gone, "taken on c: changed_elsewhere", "followed a"},
		},
		"an end, and the topic comes back before the host has saved it": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host puts it off", "another program follows C", "the list is answered", "the list is answered", "time passes", "the host saves", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12", "add a, on l1:13"}, []string{gone, gone, "taken on c: changed_elsewhere", "followed a"},
		},
		"an end of what the agent has just followed": {
			[]string{"the agent follows A", "the list is answered", "the host puts it off", "another program ends A", "the agent follows B", "the list is answered", "the list is answered", "time passes", "the host saves", "the host saves"},
			[]string{"add a, on l1:11", "add b, on l1:12", "add b, on l1:13"}, []string{"followed a", "followed a", "taken off a: changed_elsewhere", "followed b"},
		},
		"an end": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host saves", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12"}, []string{gone, "followed a"},
		},
		"an end, and the host cannot save it at first": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host puts it off", "the list is answered", "time passes", "the host saves", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12"}, []string{gone, gone, "followed a"},
		},
		"an end, and the program starts again before the host has saved it": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the program starts again", "the list is answered", "the host saves", "the list is answered", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12", "start, on l1:11", "start, on l1:12", "add a, on l1:13"}, []string{gone, gone, "followed a"},
		},
		"an end, and the program starts again after it": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host saves", "the program starts again", "the list is answered", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12", "start, on l1:12", "add a, on l1:13"}, []string{gone, "followed a"},
		},
		"no other program, and the host has not saved the agent's own follow": {
			[]string{"the agent follows A", "the list is answered", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "start, on l1:11", "start, on l1:12", "add a, on l1:13"}, []string{"followed a", "followed a"},
		},
		"no other program, and the host has not saved the agent's own end": {
			[]string{"the agent ends C", "the list is answered", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves"},
			[]string{"remove c, on l1:11", "start, on l1:11", "start, on l1:12", "remove c, on l1:13"}, []string{"ended c", "ended c"},
		},
		"an end that the agent wants too": {
			[]string{"another program ends C", "the agent ends C", "the list is answered", "the host saves", "the list is answered", "the host saves"},
			[]string{"remove c, on l1:11", "remove c, on l1:12"}, []string{"ended c"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signsIn(t)
			w.plays(t, run.events...)
			w.sees(t, strings.Join(append([]string{signedIn}, run.calls...), "; "), strings.Join(run.heard, "; "))
		})
	}
}

func TestFollows_AnotherListHasTheNumberOfALostOne(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.topics, w.wants = []string{topicB}, map[string]bool{topicB: true}
	w.plays(t, "the agent follows A", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; add a, on l1:11", "taken on b: changed_elsewhere; taken off c: changed_elsewhere; followed a")
}

func TestFollows_FO4_TheHostKnowsFewerTopics(t *testing.T) {
	t.Parallel()
	t.Run("the service has the list", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld()
		w.disk.saved = followed{}
		w.starts()
		w.calls = nil
		w.plays(t, "the list is answered", "the list is answered")
		w.sees(t, "start, on l1:10", "")
		w.follows(t, topicC, true)
	})
	t.Run("nobody has it", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld()
		w.disk.saved = followed{}
		w.core.known, w.core.latest = followed{}, followed{}
		w.plays(t, "the service has no list any more", "the list is answered", "the host knows no list")
		w.sees(t, "start", "gone")
		if !slices.Equal(w.calls[:2], []string{"start", "start, whole []"}) {
			t.Errorf("the calls are %q, want an empty whole list once the host has saved that its follows are gone", w.calls)
		}
	})
	t.Run("nobody has it, and the program crashes", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld()
		w.disk.saved = followed{}
		w.plays(t, "the service has no list any more", "the list is answered", "the host knows no list", "the program starts again", "the list is answered", "the host knows no list")
		w.sees(t, "start; start", "gone; gone")
	})
}

func TestFollows_FO6_TwoWholeLists(t *testing.T) {
	t.Parallel()
	w := newFollowWorld()
	w.plays(t, "the service has no list any more", "the list is answered", "the host gives its list")
	w.has, w.topics, w.wants[topicB], w.wholeWanted = true, []string{topicB}, true, false
	w.plays(t, "the list is answered")
	if w.air != nil {
		t.Fatal("sign-in passed the restored-topic save")
	}
	w.plays(t, "the host saves", "the list is answered", "the list is answered", "the host saves")
	w.sees(t, "start; start, whole [c]; start, on l1:10; add c, on l1:11", "taken on b: changed_elsewhere; taken on c: changed_elsewhere; followed c")
	w.follows(t, topicB, true)
	w.follows(t, topicC, true)
}

func TestFollows_FO7_OneTopicTooMany(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.room = 1
	w.agentAlone(topicC, true)
	w.agentAlone(topicA, false)
	w.agentAlone(topicB, false)
	w.pump()
	w.plays(t, "the list is answered", "the list is answered", "the list is answered")
	w.room = 0
	w.plays(t, "the list is answered", "the host saves", "the host saves")
	w.sees(t, signedIn+"; add a b, remove c, on l1:11; remove c, on l1:11; add a, on l1:12; add b, on l1:13", "ended c; followed a; refused b: list_too_large")
	w.follows(t, topicA, true)
	w.follows(t, topicC, false)
}

func TestFollows_FO8_AMoveHasAddedTwoTopics(t *testing.T) {
	t.Parallel()
	moves := func() *followWorld {
		w := newFollowWorld()
		w.moved, w.wants[topicA], w.wants[topicB] = []string{topicA, topicB}, true, true
		w.plays(t, "the list is answered", "the list is answered")
		return w
	}
	w := moves()
	w.plays(t, "the host saves", "the list is answered")
	w.sees(t, signedIn+"; saved a b, on l1:11", "taken on a: move; taken on b: move")
	w.follows(t, topicA, true)

	w = moves()
	w.plays(t, "the agent ends A", "the answer is lost", "the host saves", "time passes", "the list is answered", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; remove a, on l1:11; remove a, saved b, on l1:11; remove a, saved b, on l1:12", "taken on a: move; taken on b: move; ended a")
	w.follows(t, topicA, false)
	w.follows(t, topicB, true)
}

func TestFollows_ATopicIsChangedBeforeItIsNamedAsSaved(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "C is closed", "a heartbeat goes out", "the heartbeat is answered", "the host saves", "the agent ends C", "the request is lost", "time passes", "the list is answered", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; on l1:11; remove c, on l1:11; remove c, on l1:12", "taken off c: private_project; ended c")
}

func TestFollows_TheHostIsAskedForItsListOnceItHasSaved(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the agent follows A", "the list is answered", "the service has no list any more", "the agent follows B", "the list is answered")
	if w.asked {
		t.Error("the host is asked for its list before it has saved the last answer")
	}
	w.plays(t, "the host saves", "the host saves", "the list is answered", "the list is answered", "the host saves")
	w.follows(t, topicA, true)
	w.follows(t, topicB, true)
}

func TestFollows_FO9_AnEarlierHeartbeatShowsNoList(t *testing.T) {
	t.Parallel()
	w := newFollowWorld()
	w.plays(t, "the service has no list any more", "a heartbeat goes out", "the list is answered", "the host gives its list", "the list is answered", "the heartbeat is answered")
	w.sees(t, "start; start, whole [c]", "followed c")
}

func TestFollows_FO10_MailHasNoListAlthoughItIsStored(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	at := w.now
	for range 5 {
		w.core.mailHasNoList(w.now)
		w.pump()
		w.plays(t, "time passes", "the list is answered")
	}
	if got, want := w.now.Sub(at), (5+10+20+30+30)*time.Second; got != want {
		t.Errorf("five lists go out within %s, want %s", got, want)
	}
	if len(w.calls) != 7 {
		t.Errorf("the calls are %q, want one more after each answer", w.calls)
	}
}

func TestFollows_FO11_ThreeAnswersInOne(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.closed[topicA], w.instead, w.leaves = true, "notifications.other", map[string][]string{topicB: {"ci_events"}}
	w.agentAlone(topicA, false)
	w.agentAlone(topicB, false)
	w.pump()
	w.plays(t, "the list is answered", "the host saves", "the program starts again", "the list is answered")
	w.sees(t, signedIn+"; add a b, on l1:11; start, on l1:12",
		"b leaves out ci_events; refused a: private_project, instead notifications.other; followed b")
}

func TestFollows_FO12_ATopicIsTakenOff(t *testing.T) {
	t.Parallel()
	for name, events := range map[string][]string{
		"by a heartbeat":               {"a heartbeat goes out", "the heartbeat is answered", "the agent follows A", "the list is answered", "the list is answered"},
		"and the host is slow to save": {"a heartbeat goes out", "the heartbeat is answered", "a heartbeat goes out", "the heartbeat is answered", "the agent follows A", "the list is answered", "the list is answered"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signsIn(t)
			w.plays(t, "C is closed")
			w.plays(t, events...)
			w.plays(t, "the host saves", "the list is answered", "the host saves")
			w.sees(t, signedIn+"; on l1:11; add a, on l1:12; saved c, on l1:13", "taken off c: private_project; followed a")
			w.follows(t, topicC, false)
			w.follows(t, topicA, true)
		})
	}
}

func TestFollows_FO14_AnOlderAnswerIsNoneToANewerWish(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the agent follows A", "the agent ends A", "the list is answered", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; add a, on l1:11; remove a, on l1:12", "ended a")
	w.follows(t, topicA, false)

	w = signsIn(t)
	w.plays(t, "the agent follows A", "the agent ends A", "the agent follows A", "the list is answered", "the list is answered", "the host saves", "the host saves", "the program starts again", "the list is answered")
	w.sees(t, signedIn+"; add a, on l1:11; add a, on l1:12; start, on l1:13", "followed a")
	w.follows(t, topicA, true)
}

func TestFollows_FO15_TheFirstListHasNoAnswer(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"the connection breaks", "the rights change"} {
		w := newFollowWorld()
		w.plays(t, "the list is answered", "the request is lost", event, "the list is answered")
		w.sees(t, "start; start, on l1:10; start, on l1:10", "")
	}
}

func TestFollows_FO16_ANewSessionIsSaidUntilItsFirstList(t *testing.T) {
	t.Parallel()
	w := newFollowWorld()
	w.has, w.topics, w.disk.saved, w.wants, w.calls = false, nil, followed{}, map[string]bool{}, nil
	w.core = newFollows(followSearchLimits(), true, followed{}, nil)
	w.air = nil
	w.core.connect(true, w.now)
	w.pump()
	w.plays(t, "the list is answered", "the host gives its list", "the answer is lost", "time passes", "the list is answered", "the list is answered",
		"the service has no list any more", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves", "the list is answered")
	w.sees(t, "start, new; start, new, whole []; start, new, whole []; start, new, on l1:11; on l1:12; start, whole [], on l1:12", "")
}

func TestFollows_FO17_ATopicThatCannotBeJudged(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.unjudged[topicA] = true
	w.agentAlone(topicA, false)
	w.agentAlone(topicB, false)
	w.pump()
	w.plays(t, "the list is answered", "the host saves")
	w.follows(t, topicB, true)
	for range 4 {
		w.plays(t, "time passes", "the list is answered")
	}
	delete(w.unjudged, topicA)
	w.plays(t, "time passes", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; add a b, on l1:11; add a, on l1:12; add a, on l1:13; add a, on l1:14; add a, on l1:15; add a, on l1:16", "followed b; a waits for 2m0s; followed a")
	w.follows(t, topicA, true)

	w = signsIn(t)
	w.unjudged[topicA] = true
	w.plays(t, "the agent follows A", "the list is answered", "the agent follows B", "the list is answered", "the host saves")
	if want := strings.Split(signedIn+"; add a, on l1:11; add b, on l1:12", "; "); !slices.Equal(w.calls, want) {
		t.Errorf("beside a topic that waits the calls are\n%q, want\n%q", w.calls, want)
	}

	w = newFollowWorld()
	w.unjudged[topicC] = true
	w.plays(t, "the service has no list any more", "the list is answered", "the host gives its list", "the list is answered", "the host saves")
	if !w.core.listed {
		t.Error("a topic of the whole list that cannot be judged holds up the sign-in")
	}
	w.plays(t, "the program starts again", "the list is answered", "the list is answered")
	delete(w.unjudged, topicC)
	w.plays(t, "time passes", "the list is answered", "the host saves")
	w.sees(t, "start; start, whole [c]; start, on l1:11; add c, on l1:12; add c, on l1:13", "followed c")
	w.follows(t, topicC, true)
}

func TestFollows_FO18_AnEndedSessionStaysEnded(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "a heartbeat goes out", "the host ends the session", "the list is answered", "the heartbeat is answered")
	w.sees(t, signedIn+"; end i1", "")
}

func TestFollows_FO19_TheWholeListIsTooLong(t *testing.T) {
	t.Parallel()
	w := newFollowWorld()
	w.disk.saved.topics = []string{topicC, topicA, topicB}
	w.wants[topicA], w.wants[topicB], w.room = true, true, 2
	w.plays(t, "the service has no list any more", "the list is answered", "the host gives its list", "the list is answered", "the host saves")
	w.sees(t, "start; start, whole [c a b]", "followed c; followed a; refused b: list_full")
	w.follows(t, topicA, true)
	w.follows(t, topicB, false)
}

func TestFollows_LO2_TheLogIsRestored(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "another program ends C", "the agent follows A", "the request is lost", "the log is restored", "a heartbeat goes out", "the heartbeat is answered",
		"time passes", "the list is answered", "the list is answered", "the host saves", "the list is answered", "the host saves")
	w.follows(t, topicC, false)
	w.follows(t, topicA, true)
	w.sees(t, signedIn+"; add a, on l1:11; start; start, on l2:5; add a, on l2:6", "taken off c: changed_elsewhere; followed a")
}

func TestFollows_LO2_AnAnswerNamesTheNewLog(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the agent follows A", "the log is restored", "the list is answered", "the list is answered", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; add a, on l1:11; start, on l2:5; add a, on l2:6", "followed a")
}

func TestFollows_LO3_ALiveCopyOfAnotherLog(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the log is restored", "a live copy comes")
	if w.core.listed {
		t.Error("the session counts as signed in although the log is another one")
	}
	w.plays(t, "the list is answered", "the list is answered", "a live copy of the old log comes")
	w.sees(t, signedIn+"; start; start, on l2:5", "")
}

func TestFollows_LO7_ALowerNumberOfANewLog(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the log is restored", "a live copy comes", "the list is answered", "the list is answered")
	if want := (listNumber{"l2", 6}); w.core.first != want {
		t.Errorf("live copies count from %+v on, want %+v", w.core.first, want)
	}
}

func TestFollows_LO9_TheNamesAreWanted(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the names are wanted", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "a heartbeat goes out", "the heartbeat is answered")
	w.sees(t, signedIn+"; start, on l1:11", "")
}

func TestFollows_LO9_TheNamesAreWantedWhileACallIsOpen(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the agent follows A", "the names are wanted", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves", "the list is answered")
	w.sees(t, signedIn+"; add a, on l1:11; start, on l1:12", "followed a")
}

func TestFollows_LO3_TheOldLogsAnswerIsNoSignIn(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the agent follows A")
	number, answer := w.air.number, w.serves(w.air.request)
	w.plays(t, "the log is restored", "a live copy comes")
	w.core.answered(number, &answer, w.now)
	if w.core.listed {
		t.Error("the session counts as signed in by an answer from before the restore")
	}
	w.air, w.early = nil, nil
	w.pump()
	w.settles()
	w.sees(t, signedIn+"; add a, on l1:11; start; start, on l2:5; add a, on l2:6", "followed a")
	if w.wrong != "" || !slices.Contains(w.topics, topicA) {
		t.Errorf("%s; the service follows %q, want A too", w.wrong, w.topics)
	}
}

func TestFollows_RI1_NewRightsWithoutAChange(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the agent follows A", "the request is lost", "the rights change", "the list is answered", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; add a, on l1:11; on l1:11; add a, on l1:12", "followed a")
}

func TestFollows_AnAnswerThatLeadsNowhereIsNoReasonToHurry(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		events []string
		answer func(*followWorld) native.SessionListResult
	}{
		"another list on the same base": {nil, func(w *followWorld) native.SessionListResult {
			return native.SessionListResult{Status: native.SessionListStatusChanged, List: &native.SessionList{SessionListBase: *w.air.request.Base, ListID: "i1", Topics: w.topics}}
		}},
		"no list after the whole one": {
			[]string{"the service has no list any more", "the list is answered", "the host saves"},
			func(*followWorld) native.SessionListResult {
				return native.SessionListResult{Status: native.SessionListStatusNoList}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signsIn(t)
			w.plays(t, "the agent follows A")
			w.plays(t, run.events...)
			calls, result := len(w.calls), run.answer(w)
			w.core.answered(w.air.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &result}, w.now)
			w.air = nil
			w.pump()
			if len(w.calls) != calls || w.asked {
				t.Errorf("the next call goes at once, or the host is asked again %t: %q", w.asked, w.calls)
			}
			w.plays(t, "time passes")
			if len(w.calls) != calls+1 {
				t.Errorf("after the pause the calls are %q, want one more than %d", w.calls, calls)
			}
		})
	}
}

func TestFollows_LO10_TheListsNumberFalls(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the log loses its end", "a heartbeat goes out", "the heartbeat is answered")
	if want := (listNumber{"l1", 11}); w.core.first != want {
		t.Errorf("heartbeat changed threshold to %+v, want %+v", w.core.first, want)
	}
	w.plays(t, "the agent follows A", "a heartbeat goes out", "the list is answered", "the heartbeat is answered", "the host saves", "the list is answered", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; on l1:11; start, whole [c], on l1:11; add a, on l1:8", "followed a")
}

func TestFollows_HB5_ANamedWaitIsNeverShortened(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"the connection breaks", "the rights change", "the agent follows A", "the host ends the session"} {
		w := signsIn(t)
		w.plays(t, "the agent follows B", "the list is told to wait", event)
		if len(w.calls) != 3 {
			t.Errorf("%s: a list goes out before the service's wait is over: %q", event, w.calls)
		}
	}
	w := signsIn(t)
	w.plays(t, "the agent follows A")
	w.core.answered(w.air.number, &native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: "bad_request"}}, w.now)
	w.air = nil
	w.pump()
	w.plays(t, "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves")
	w.sees(t, signedIn+"; add a, on l1:11; add a, on l1:11", "the call is refused: bad_request; followed a")
}

func TestFollows_LO11_AHeartbeatNeverReplacesTheOwnBase(t *testing.T) {
	for _, seq := range []uint64{0, 7, 90} {
		t.Run(callID(seq), func(t *testing.T) {
			w := signsIn(t)
			base, first := *w.core.base, w.core.first
			h := followBeat{list: listNumber{"l1", seq}, answers: w.core.answers}
			w.core.beats(h, w.now)
			due := w.core.next(w.now)
			if w.core.base == nil || *w.core.base != base || w.core.first != first {
				t.Fatalf("heartbeat replaced own position or threshold: %+v, %+v", w.core.base, w.core.first)
			}
			if due.list == nil || due.list.Start || due.list.Whole || due.list.Base == nil || *due.list.Base != base {
				t.Fatalf("reconciliation = %+v, want own base without start or whole", due.list)
			}
			w.core.beats(h, w.now)
			if next := w.core.next(w.now); next.list != nil || next.asksHost {
				t.Fatalf("repeated heartbeat starts another recovery: %+v", next)
			}
		})
	}
}

func TestFollows_LO13_HeartbeatOnlyChangedDoesNotWrite(t *testing.T) {
	w := signsIn(t)
	w.plays(t, "another program follows B", "a heartbeat goes out", "the heartbeat is answered")
	if w.air == nil || w.air.request.Start || w.air.request.Whole {
		t.Fatalf("heartbeat reconciliation = %+v", w.air)
	}
	w.plays(t, "the list is answered")
	if w.air != nil {
		t.Fatalf("changed started an acknowledgement write: %+v", w.air.request)
	}
}

func TestFollows_FO5_RememberedListWaitsForItsMark(t *testing.T) {
	w := signsIn(t)
	for w.news != nil {
		w.saves()
	}
	base := *w.core.base
	w.plays(t, "the service has no list any more", "a heartbeat goes out", "the heartbeat is answered", "the list is answered")
	if w.asked || w.air != nil || w.news == nil {
		t.Fatalf("remembered recovery asks host or sends before save: host=%t air=%+v news=%+v", w.asked, w.air, w.news)
	}
	w.saves()
	if w.air == nil || !w.air.request.Start || !w.air.request.Whole || w.air.request.Base == nil || *w.air.request.Base != base {
		t.Fatalf("whole list = %+v, want remembered base %+v", w.air, base)
	}
}

func TestFollows_FO6_AWholeListNeverIncludesUnansweredChanges(t *testing.T) {
	w := signsIn(t)
	for w.news != nil {
		w.saves()
	}
	w.plays(t, "the service has no list any more", "the agent follows A", "the list is answered")
	if w.asked {
		w.plays(t, "the host gives its list")
	}
	for w.air == nil && w.news != nil {
		w.saves()
	}
	if w.air == nil || !w.air.request.Whole || !slices.Equal(w.air.request.Add, []string{topicC}) {
		t.Fatalf("whole contains unanswered wishes: %+v", w.air)
	}
}

func TestFollows_FO20_SavedPositionStartsAndSurvivesNoList(t *testing.T) {
	base := &native.SessionListBase{LogID: "earlier", ListSeq: 90211, Write: callID(91)}
	f := newFollows(followSearchLimits(), false, followed{at: base, topics: []string{topicC}}, nil)
	f.connect(true, boxStart)
	first := f.next(boxStart).list
	if first == nil || first.Base == nil || *first.Base != *base || !first.Start || len(first.Add) != 0 {
		t.Fatalf("first request = %+v, want saved triple and no change", first)
	}
	f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusNoList}}, boxStart)
	if f.base == nil || *f.base != *base {
		t.Fatalf("no_list erased saved triple: %+v", f.base)
	}
}

func TestFollows_FO28_OnlyEqualStaysAreCompared(t *testing.T) {
	for _, pair := range [][2]uint64{{0, 0}, {7, 7}, {0, 7}, {5, 7}, {7, 0}} {
		t.Run(callID(pair[0])+"/"+callID(pair[1]), func(t *testing.T) {
			base := &native.SessionListBase{LogID: "l1", ListSeq: 10, Write: callID(10)}
			f := newFollows(followSearchLimits(), false, followed{at: base, topics: []string{topicC}, cameBy: pair[0]}, nil)
			f.connect(true, boxStart)
			f.next(boxStart)
			l := &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 11, Write: callID(11)}, CameBy: pair[1]}
			f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusChanged, List: l}}, boxStart)
			n := f.next(boxStart).news
			if n == nil || n.list == nil || n.list.cameBy != pair[1] {
				t.Fatalf("news lost service stay: %+v", n)
			}
			if got := n.takenOff[topicC] == changedElsewhere; got != (pair[0] == pair[1]) {
				t.Fatalf("external removal = %t for stays %v", got, pair)
			}
		})
	}
}

func TestFollows_FO29_AnswerGapAndMarkAreOneSave(t *testing.T) {
	for _, status := range []string{native.SessionListStatusStored, native.SessionListStatusChanged} {
		t.Run(status, func(t *testing.T) {
			w := signsIn(t)
			for w.news != nil {
				w.saves()
			}
			w.core.listWasAsked = true
			w.core.owes = followNeed{true, w.core.calls}
			r := w.core.next(w.now).list
			if r == nil {
				t.Fatal("no request")
			}
			g := &native.SessionMailPageGap{GapID: callID(99), Kind: "lost", Session: me, Since: 17}
			l := &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 40, Write: callID(40)}, Topics: []string{topicC}}
			w.core.answered(w.core.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: status, List: l, Gap: g}}, w.now)
			n := w.core.next(w.now).news
			if n == nil || n.list == nil || n.gap == nil || n.gap.GapID != g.GapID || !n.followsSlept || !n.listAskIsOver {
				t.Fatalf("gap not atomic with adopted list and mark: %+v", n)
			}
			if !slices.Contains(w.core.mail().answerGaps, g.GapID) || w.core.mail().slept {
				t.Fatal("pending answer gap not known, or page can end mark")
			}
			w.core.firstPage(false, w.now)
			if !w.core.listWasAsked {
				t.Fatal("page cleared pending mark")
			}
			w.core.isPutOff(n.number, w.now)
			again := w.core.next(w.now.Add(5 * time.Second)).news
			if again == nil || again.number != n.number {
				t.Fatal("retry changed answer identity")
			}
			w.core.isSaved(n.number, w.now.Add(5*time.Second))
			if w.core.listWasAsked {
				t.Fatal("successful atomic save retained mark")
			}
		})
	}
}

func TestFollows_HB11_OnlySavedNumberAndWriteConfirm(t *testing.T) {
	w := signsIn(t)
	for w.news != nil {
		w.saves()
	}
	for _, run := range []struct{ read, gaps, wrong bool }{{false, false, false}, {true, true, false}, {true, false, true}, {true, false, false}} {
		h := followBeat{list: listNumber{w.core.base.LogID, w.core.base.ListSeq}, write: w.core.base.Write, listRead: run.read, gaps: run.gaps, answers: w.core.answers, sent: w.now}
		if run.wrong {
			h.write = "other"
		}
		got := w.core.beats(h, w.now.Add(time.Hour))
		if want := run.read && !run.gaps && !run.wrong; got != want {
			t.Fatalf("confirmed %t for %+v", got, run)
		}
	}
	if !w.core.confirmedAt().Equal(w.now) {
		t.Fatalf("confirmation used answer time: %v", w.core.confirmedAt())
	}
}

func TestFollows_FO23_ForeignRightsRefreshBeforeOwnChange(t *testing.T) {
	w := signsIn(t)
	for w.news != nil {
		w.saves()
	}
	w.core.context = "ours"
	w.plays(t, "the agent follows A")
	l := &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 50, Write: callID(50)}, Topics: []string{topicC}}
	w.core.answered(w.core.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusChanged, List: l, ContextID: "theirs"}}, w.now)
	d := w.core.next(w.now)
	if !d.token || d.list != nil {
		t.Fatalf("foreign rights wrote before refresh: %+v", d)
	}
	if !w.core.mail().reads {
		t.Fatal("foreign rights alone gated mail")
	}
	w.core.renewed("still different", w.now)
	d = w.core.next(w.now)
	if d.token || d.list == nil || d.list.Start || len(d.list.Add)+len(d.list.Remove) != 0 {
		t.Fatalf("restatement = %+v", d)
	}
}

func TestFollows_LO12_SearchRecoveryBoundaries(t *testing.T) {
	for _, events := range [][]string{
		{"C is closed", "the list is answered", "the service has no list any more"},
		{"the agent follows A", "the log loses its end", "the host ends the session"},
		{"the agent follows A", "the log loses its end", "another program follows B"},
		{"the agent follows A", "the log loses its end", "another program ends C"},
		{"the list is answered", "the log loses its end", "the host ends the session"},
		{"the list is answered", "the log loses its end", "another program ends C"},
		{"the list is answered", "the log is restored", "a live copy comes", "the list is told to wait"},
		{"the list is answered", "the log is restored", "a live copy comes", "the host ends the session"},
		{"another program follows B", "the list is answered", "the agent follows B", "the host puts it off"},
		{"another program follows B", "the list is answered", "the log loses its end", "the program starts again"},
		{"another program ends C", "the list is answered", "another program follows C", "the log loses its end"},
		{"another program ends C", "the list is answered", "the log loses its end", "the program starts again"},
		{"the agent ends C", "another program ends C", "the list is answered", "another program follows C"},
		{"the list is answered", "the log loses its end", "another program ends C", "the host ends the session"},
	} {
		w, _ := replayFollows(events)
		w.settles()
		if w.wrong != "" {
			t.Errorf("%v: %s; calls=%q heard=%q saved=%+v latest=%+v known=%+v", events, w.wrong, w.calls, w.heard, w.disk.saved, w.core.latest, w.core.known)
		}
	}
}

func TestFollows_FO5_ASecondRecoverySavesTheMarkAgain(t *testing.T) {
	for _, stage := range []string{"marker", "whole", "host", "adoption"} {
		t.Run(stage, func(t *testing.T) {
			w := signsIn(t)
			f := w.core
			f.listWasAsked = true
			switch stage {
			case "marker":
				has := f.latest
				f.tell(followNews{listWasAsked: true, marker: &has})
			case "whole":
				f.sendsWhole(f.latest.topics, w.now)
			case "host":
				f.asksHost = true
			case "adoption":
				f.adoption = &followAdoption{result: &native.SessionListResult{List: &native.SessionList{SessionListBase: *f.base}}}
				f.asksHost = true
			}
			f.sleptGapIsSaved(w.now)
			if !f.listWasAsked {
				t.Fatal("second recovery lost its in-memory mark")
			}
			d := f.next(w.now)
			if d.news == nil || !d.news.listWasAsked || d.list != nil {
				t.Fatalf("renewed mark must save before an unsent whole: %+v", d)
			}
			before := f.known
			before.wasAsked = false
			crashed := newFollows(followSearchLimits(), false, before, nil)
			if crashed.listWasAsked {
				t.Fatal("crash before renewed save invented durable mark")
			}
			f.isSaved(d.news.number, w.now)
			before.wasAsked = true
			crashed = newFollows(followSearchLimits(), false, before, nil)
			if !crashed.listWasAsked {
				t.Fatal("crash after renewed save lost durable mark")
			}
		})
	}
}

func TestFollows_FO31_CompletionSaveStopsSleptBeforeItFinishes(t *testing.T) {
	w := signsIn(t)
	f := w.core
	f.listWasAsked = true
	f.firstPage(false, w.now)
	if !f.listWasAsked || f.mail().slept {
		t.Fatal("pending completion save tags an unrelated later gap")
	}
}

func TestFollows_FO30_AnswerCounterAndNewsKeepTheirAnswer(t *testing.T) {
	w := signsIn(t)
	f := w.core
	start := f.answers
	f.wishes(topicA, false, false, w.now)
	r := f.next(w.now).list
	number := f.call.number
	result := &native.SessionListResult{Status: native.SessionListStatusStored, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 20, Write: callID(20)}, Topics: []string{topicA, topicC}}}
	a := &native.SessionCallAnswer[native.SessionListResult]{RequestID: r.RequestID, Result: result}
	f.answered(number, a, w.now)
	if f.answers != start+1 {
		t.Fatal("counted answer did not advance once")
	}
	f.answered(number, a, w.now)
	if f.answers != start+1 {
		t.Fatal("duplicate answer advanced counter")
	}
	f.wishes(topicB, false, false, w.now)
	d := f.next(w.now)
	r = d.list
	if d.news == nil {
		t.Fatal("first answer has no save")
	}
	f.isPutOff(d.news.number, w.now)
	number = f.call.number
	f.disconnect()
	f.answered(number, &native.SessionCallAnswer[native.SessionListResult]{RequestID: r.RequestID, Result: result}, w.now)
	if f.answers != start+1 {
		t.Fatal("earlier connection answer advanced counter")
	}
	f.connect(false, w.now)
	f.next(w.now)
	f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusChanged, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 21, Write: callID(21)}, Topics: []string{topicA, topicB, topicC}}}}, w.now)
	n := f.next(w.now.Add(5 * time.Second)).news
	if n == nil || n.answer != start+1 || n.list.at.ListSeq != 20 {
		t.Fatalf("failed save changed identity or list: %+v", n)
	}
	f.isSaved(n.number, w.now)
	n = f.next(w.now).news
	if n == nil || n.answer != f.answers || n.list.at.ListSeq != 21 {
		t.Fatalf("later answer lost its own save: %+v", n)
	}
	f.isSaved(n.number, w.now)
	f.wishes(topicA, false, false, w.now)
	f.next(w.now)
	f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusChanged, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 3, Write: callID(3)}, Topics: []string{topicC}}}}, w.now)
	answer := f.answers
	if !f.next(w.now).asksHost {
		t.Fatal("lower answer did not ask host")
	}
	f.hostList([]followChange{{topic: topicA, number: 90}}, true, w.now)
	n = f.next(w.now).news
	if n == nil || n.answer != answer {
		t.Fatalf("callback lost its original answer: %+v", n)
	}
}

func TestFollows_FO21_EachOwnAnswerComparesWithTheSavedList(t *testing.T) {
	w := signsIn(t)
	f := w.core
	f.wishes(topicA, false, false, w.now)
	f.next(w.now)
	f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusStored, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 30, Write: callID(30)}, Topics: []string{topicA, topicB}}}}, w.now)
	n := f.next(w.now).news
	if n == nil || n.takenOn[topicB] != changedElsewhere || n.takenOff[topicC] != changedElsewhere || n.takenOn[topicA] != "" {
		t.Fatalf("own stored comparison = %+v", n)
	}
	if len(f.saved) != 0 {
		t.Fatalf("external changes entered wire saved: %v", f.saved)
	}
}

func TestFollows_FO22_AnOwnEndRetainsTheSavedTriple(t *testing.T) {
	w := signsIn(t)
	base := *w.disk.saved.at
	w.plays(t, "the host ends the session", "the list is answered")
	if *w.disk.saved.at != base {
		t.Fatal("end changed saved triple")
	}
	w.over = false
	w.starts()
	if w.air == nil || w.air.request.Base == nil || *w.air.request.Base != base {
		t.Fatalf("reopen lost saved base: %+v", w.air)
	}
	w.plays(t, "the list is answered", "the host saves")
	first := w.air.request
	w.plays(t, "the agent follows A", "the connection breaks")
	if w.air == nil || !w.air.request.Whole || !w.air.request.Start || *w.air.request.Base != base || !slices.Equal(first.Add, w.air.request.Add) {
		t.Fatalf("repeated recovery changed base or whole: %+v", w.air)
	}
}

func TestFollows_FO24_PassiveRightsWaitIsPerPairAndNeverGatesReads(t *testing.T) {
	for _, obligation := range []string{"none", "wish", "saved", "new pair"} {
		t.Run(obligation, func(t *testing.T) {
			w := signsIn(t)
			f := w.core
			f.context = "ours"
			f.latest.context = "theirs"
			f.restated[followContexts{"ours", "theirs"}] = w.now
			f.reconcile = followNeed{true, f.calls}
			if d := f.next(w.now); d.token || d.list != nil {
				t.Fatalf("same pair did not pause: %+v", d)
			}
			if !f.mail().reads {
				t.Fatal("passive pause gated reads")
			}
			at := w.now.Add(10 * time.Minute)
			switch obligation {
			case "wish":
				f.wishes(topicA, false, false, w.now)
				at = w.now
			case "saved":
				f.saved = []string{topicC}
				at = w.now
			case "new pair":
				f.latest.context = "another"
				at = w.now
			}
			d := f.next(at)
			if !d.token || d.list != nil || !f.mail().reads {
				t.Fatalf("due passive/nonpassive token gated reads or vanished: %+v", d)
			}
			if d := f.next(at.Add(time.Hour)); d.token || d.list != nil || !f.mail().reads {
				t.Fatalf("waiting token gated reads or repeated: %+v", d)
			}
			f.renewed("ours", at)
			d = f.next(at)
			if d.list == nil || d.list.Start || len(d.list.Add)+len(d.list.Remove)+len(d.list.Saved) != 0 || !f.mail().reads {
				t.Fatalf("passive restatement = %+v", d)
			}
			if !f.mail().reads {
				t.Fatal("pending passive list gated reads")
			}
		})
	}
}

func TestFollows_FO25_EachOutgoingObligationChecksHeldRights(t *testing.T) {
	for _, saved := range []bool{false, true} {
		w := signsIn(t)
		f := w.core
		f.context = "ours"
		f.latest.context = "theirs"
		f.restated[followContexts{"ours", "theirs"}] = w.now
		if saved {
			f.saved = []string{topicC}
		} else {
			f.wishes(topicA, false, false, w.now)
		}
		d := f.next(w.now)
		if !d.token || d.list != nil {
			t.Fatalf("matching base wrote stale rights: %+v", d)
		}
		f.renewed("ours", w.now)
		d = f.next(w.now)
		if d.list == nil || len(d.list.Add)+len(d.list.Saved) != 0 {
			t.Fatalf("rights not separate: %+v", d)
		}
	}
}

func TestFollows_FO27_RenewalNeitherCreatesNorClearsStart(t *testing.T) {
	for _, run := range []string{"first", "running", "whole"} {
		t.Run(run, func(t *testing.T) {
			w := signsIn(t)
			f := w.core
			if run == "first" {
				f.signs = followNeed{true, f.calls}
				f.owes = followNeed{true, f.calls}
				f.listed = false
			}
			if run == "whole" {
				f.signs = followNeed{true, f.calls}
				f.owes = followNeed{true, f.calls}
				f.sendsWhole([]string{topicC}, w.now)
				f.listWasAsked = true
			}
			f.latest.context = "theirs"
			base := *f.base
			if !f.next(w.now).token {
				t.Fatal("mismatch did not ask fresh token")
			}
			f.renewed("still different", w.now)
			d := f.next(w.now)
			if d.list == nil || d.list.Start != (run != "running") || *d.list.Base != base || d.list.Whole != (run == "whole") || d.asksHost || d.token {
				t.Fatalf("renewed payload = %+v", d)
			}
		})
	}
}

func TestFollows_FO30_RememberedDeferredFollowIsAtomicAndStable(t *testing.T) {
	for _, newerEnd := range []bool{false, true} {
		w := signsIn(t)
		f := w.core
		f.signs = followNeed{true, f.calls}
		f.owes = followNeed{true, f.calls}
		f.listWasAsked = true
		f.sendsWhole([]string{topicC}, w.now)
		f.next(w.now)
		result := &native.SessionListResult{Status: native.SessionListStatusStored, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 30, Write: callID(30)}, ListID: "stable"}, Later: &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}}
		number := f.call.number
		f.answered(number, &native.SessionCallAnswer[native.SessionListResult]{Result: result}, w.now)
		n := f.next(w.now).news
		if n == nil || n.list == nil || len(n.changes) != 1 || n.changes[0].topic != topicC || n.changes[0].id == "" || n.takenOff[topicC] != "" {
			t.Fatalf("deferred follow not atomic: %+v", n)
		}
		id := n.changes[0].id
		f.answered(number, &native.SessionCallAnswer[native.SessionListResult]{Result: result}, w.now)
		if len(f.changes) != 1 {
			t.Fatal("duplicate answer created another change")
		}
		changes := slices.Clone(n.changes)
		if newerEnd {
			changes = append(changes, followChange{topic: topicC, ends: true, number: 400, id: "host-end"})
		}
		restarted := newFollows(followSearchLimits(), false, *n.list, changes)
		restarted.connect(true, w.now)
		r := restarted.next(w.now).list
		if r == nil || len(r.Add)+len(r.Remove) != 0 {
			t.Fatal("restart change preceded sign-in")
		}
		restarted.answered(restarted.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: &native.SessionListResult{Status: native.SessionListStatusStored, List: result.List}}, w.now)
		r = restarted.next(w.now.Add(30 * time.Second)).list
		if r == nil || newerEnd && !slices.Equal(r.Remove, []string{topicC}) || !newerEnd && !slices.Equal(r.Add, []string{topicC}) {
			t.Fatalf("restart lost deferred intent %q: %+v", id, r)
		}
		other := signsIn(t).core
		n2 := followNews{}
		other.deferred(&n2, "stable", topicC, w.now, w.now)
		if n2.changes[0].id != id {
			t.Fatal("same list and topic changed identity")
		}
	}
}

func TestFollows_LO11_LowerChangedWaitsForHostAndRestoredNotice(t *testing.T) {
	for _, sign := range []bool{false, true} {
		for _, base := range []uint64{90211, 5000000} {
			w := signsIn(t)
			f := w.core
			f.base = &native.SessionListBase{LogID: "l1", ListSeq: base, Write: callID(base)}
			f.known.at = f.base
			f.latest.at = f.base
			if sign {
				f.signs = followNeed{true, f.calls}
				f.owes = followNeed{true, f.calls}
				f.listed = false
			} else {
				f.wishes(topicA, false, false, w.now)
			}
			f.next(w.now)
			result := &native.SessionListResult{Status: native.SessionListStatusChanged, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l1", ListSeq: 90180, Write: callID(90180)}, ListID: "lower"}}
			f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Result: result}, w.now)
			d := f.next(w.now)
			if !d.asksHost || d.news != nil || d.list != nil || f.known.at.ListSeq != base {
				t.Fatalf("lower adoption preceded host save: %+v", d)
			}
			f.hostList([]followChange{{topic: topicC, number: 500, id: "host-c"}}, true, w.now)
			d = f.next(w.now)
			if d.news == nil || d.news.takenOn[topicC] != changedElsewhere || len(d.news.takenOff) != 0 || d.list != nil {
				t.Fatalf("lower restored save = %+v", d)
			}
			if f.known.at.ListSeq != base {
				t.Fatal("pending save replaced durable baseline")
			}
			f.isSaved(d.news.number, w.now)
			d = f.next(w.now)
			if d.list == nil || d.list.Base.ListSeq != 90180 || d.list.Start != sign || sign && len(d.list.Add) != 0 || !sign && !slices.Contains(d.list.Add, topicC) {
				t.Fatalf("lower recovery order = %+v", d)
			}
		}
	}
}

func TestFollows_LO14_WriteIdentityAndUnreadableBase(t *testing.T) {
	w := signsIn(t)
	f := w.core
	base := *f.base
	h := followBeat{list: listNumber{base.LogID, base.ListSeq}, write: "different", listRead: true, sent: w.now, answers: f.answers}
	if f.beats(h, w.now) {
		t.Fatal("equal number with different write confirmed")
	}
	d := f.next(w.now)
	if d.list == nil || *d.list.Base != base || d.list.Start || d.list.Whole {
		t.Fatalf("write reconciliation = %+v", d)
	}
	f.answered(f.call.number, &native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1000}}, w.now)
	if *f.base != base || f.next(w.now).asksHost {
		t.Fatal("unreadable base adopted or started whole recovery")
	}
}

func TestFollows_LO15_StartupBaseAndRunningNewLogAreDifferent(t *testing.T) {
	base := &native.SessionListBase{LogID: "old", ListSeq: 90, Write: callID(90)}
	f := newFollows(followSearchLimits(), false, followed{at: base, topics: []string{topicC}}, nil)
	f.connect(true, boxStart)
	r := f.next(boxStart).list
	if r == nil || r.Base == nil || *r.Base != *base || r.Whole {
		t.Fatalf("startup did not send old proof: %+v", r)
	}
	w := signsIn(t)
	w.core.beats(followBeat{list: listNumber{"new", 5}, write: callID(5), answers: w.core.answers}, w.now)
	r = w.core.next(w.now).list
	if r == nil || r.Base != nil || !r.Start || r.Whole || len(r.Add) != 0 {
		t.Fatalf("running new-log sign-in used old proof: %+v", r)
	}
}
