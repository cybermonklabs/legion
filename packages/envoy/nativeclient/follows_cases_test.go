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
		w.plays(t, "the agent follows A", "the request is lost", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves")
		w.sees(t, signedIn+"; add a, on l1:11; start; start, on l1:11; add a, on l1:12", "followed a")
	})
	t.Run("before the refusal is saved", func(t *testing.T) {
		t.Parallel()
		w := signsIn(t)
		w.plays(t, "A is closed", "the agent follows A", "the list is answered", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves")
		w.sees(t, signedIn+"; add a, on l1:11; start; start, on l1:12; add a, on l1:13", "refused a: private_project; refused a: private_project")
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
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host puts it off", "another program follows C", "the list is answered", "the list is answered", "time passes", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12", "add a, on l1:13"}, []string{gone, "followed a"},
		},
		"an end of what the agent has just followed": {
			[]string{"the agent follows A", "the list is answered", "the host puts it off", "another program ends A", "the agent follows B", "the list is answered", "the list is answered", "time passes", "the host saves"},
			[]string{"add a, on l1:11", "add b, on l1:12", "add b, on l1:13"}, []string{"followed a", "taken off a: changed_elsewhere", "followed a", "followed b"},
		},
		"an end": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host saves", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12"}, []string{gone, "followed a"},
		},
		"an end, and the host cannot save it at first": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host puts it off", "the list is answered", "time passes", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12"}, []string{gone, gone, "followed a"},
		},
		"an end, and the program starts again before the host has saved it": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the program starts again", "the list is answered", "the host saves", "the list is answered", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12", "start", "start, on l1:12", "add a, on l1:13"}, []string{gone, gone, "followed a"},
		},
		"an end, and the program starts again after it": {
			[]string{"another program ends C", "the agent follows A", "the list is answered", "the host saves", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "add a, on l1:12", "start", "start, on l1:12", "add a, on l1:13"}, []string{gone, "followed a"},
		},
		"no other program, and the host has not saved the agent's own follow": {
			[]string{"the agent follows A", "the list is answered", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves"},
			[]string{"add a, on l1:11", "start", "start, on l1:12", "add a, on l1:13"}, []string{"followed a", "followed a"},
		},
		"no other program, and the host has not saved the agent's own end": {
			[]string{"the agent ends C", "the list is answered", "the program starts again", "the list is answered", "the list is answered", "the list is answered", "the host saves"},
			[]string{"remove c, on l1:11", "start", "start, on l1:12", "remove c, on l1:13"}, []string{"ended c", "ended c"},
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
		w.plays(t, "the list is answered", "the list is answered", "the host saves")
		w.sees(t, "start, on l1:10", "taken on c: changed_elsewhere")
		w.follows(t, topicC, true)
	})
	t.Run("nobody has it", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld()
		w.disk.saved = followed{}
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
	w.has, w.topics, w.wants[topicB] = true, []string{topicB}, true
	w.plays(t, "the list is answered", "the list is answered", "the host saves", "the list is answered", "the host saves")
	w.sees(t, "start; start, whole [c]; start, on l1:10; add c, on l1:11", "taken on b: changed_elsewhere; followed c")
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
	w.sees(t, signedIn+"; saved c, on l1:11; remove c, on l1:11; remove c, on l1:12", "taken off c: private_project; ended c")
}

func TestFollows_TheHostIsAskedForItsListOnceItHasSaved(t *testing.T) {
	t.Parallel()
	w := signsIn(t)
	w.plays(t, "the agent follows A", "the list is answered", "the service has no list any more", "the agent follows B", "the list is answered")
	if w.asked {
		t.Error("the host is asked for its list before it has saved the last answer")
	}
	w.plays(t, "the host saves", "the host gives its list", "the list is answered", "the host saves")
	w.follows(t, topicA, true)
	w.follows(t, topicB, true)
}

func TestFollows_FO9_AnEarlierHeartbeatShowsNoList(t *testing.T) {
	t.Parallel()
	w := newFollowWorld()
	w.plays(t, "the service has no list any more", "a heartbeat goes out", "the list is answered", "the host gives its list", "the list is answered", "the heartbeat is answered")
	w.sees(t, "start; start, whole [c]", "")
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
	w.plays(t, "the list is answered", "the host saves", "the program starts again", "the list is answered", "the list is answered")
	w.sees(t, signedIn+"; add a b, on l1:11; start; start, on l1:12",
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
			w.sees(t, signedIn+"; add a, on l1:11; add a, on l1:12; saved c, on l1:13", "taken off c: private_project; followed a")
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
	w.plays(t, "the agent follows A", "the agent ends A", "the agent follows A", "the list is answered", "the list is answered", "the host saves", "the host saves", "the program starts again", "the list is answered", "the list is answered")
	w.sees(t, signedIn+"; add a, on l1:11; add a, on l1:12; start; start, on l1:13", "followed a")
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
		"the service has no list any more", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host gives its list", "the list is answered")
	w.sees(t, "start, new; start, new, whole []; start, new, whole []; start, new, on l1:11; start; start, whole []", "")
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
	w.plays(t, "the program starts again", "the list is answered", "the list is answered", "the list is answered")
	delete(w.unjudged, topicC)
	w.plays(t, "time passes", "the list is answered", "the host saves")
	w.sees(t, "start; start, whole [c]; start; start, on l1:11; add c, on l1:12; add c, on l1:13", "followed c")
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
	w.sees(t, "start; start, whole [c a b]", "refused b: list_full")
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
			[]string{"the service has no list any more", "the list is answered", "the host gives its list"},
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
	if want := (listNumber{"l1", 7}); w.core.first != want {
		t.Errorf("live copies count from %+v on, want %+v", w.core.first, want)
	}
	w.plays(t, "the agent follows A", "a heartbeat goes out", "the list is answered", "the heartbeat is answered", "the host saves")
	w.sees(t, signedIn+"; add a, on l1:7", "followed a")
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
