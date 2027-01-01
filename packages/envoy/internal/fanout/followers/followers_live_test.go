//go:build natslive

package followers

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	topic = "notifications.dispatch.issue.OPEN-1"
	owner = "legion-open"
)

var everything = native.FanoutRequester{Sees: native.FanoutSeesAll}

func TestEachSliceAnswersForItsOwnSessions(t *testing.T) {
	t.Parallel()
	r := newRig(t, newMemory(0, 1, 2, 3), newMemory(4, 5, 6, 7))
	var own []string
	for slice := range 8 {
		own = append(own, sessionOf(slice, "own"))
		r.list(listOf(own[slice], owner, []string{"OPEN"}, []string{topic}))
	}
	answers := r.ask(native.FanoutQuestion{Requester: everything, Topic: topic})
	for _, answer := range answers {
		if answer.LogID != rigLog || answer.LogSeq != 8 || len(answer.Incomplete) != 0 || answer.Refusal != nil {
			t.Fatalf("slice %d answered %+v, want a whole answer at message 8", answer.Slice, answer)
		}
		if !slices.Equal(followersOf([]native.FanoutAnswer{answer}), own[answer.Slice:answer.Slice+1]) {
			t.Fatalf("slice %d names the followers %v, want its own session %s", answer.Slice, answer.Followers, own[answer.Slice])
		}
	}
	if missing := native.MissingFanoutSlices(answers); len(answers) != 8 || len(missing) != 0 {
		t.Fatalf("%d answers, without slices %v, want one from each of 8", len(answers), missing)
	}
}

func TestASliceThatIsNotOwnedGivesNoAnswer(t *testing.T) {
	t.Parallel()
	first, second := newMemory(0, 1, 2, 3), newMemory(4, 5, 6, 7)
	r := newRig(t, first, second)
	session := sessionOf(2, "lost")
	r.list(listOf(session, owner, []string{"OPEN"}, []string{topic}))
	question := native.FanoutQuestion{Requester: everything, Topic: topic}
	if answers := r.ask(question); len(native.MissingFanoutSlices(answers)) != 0 || !slices.Equal(followersOf(answers), []string{session}) {
		t.Fatalf("while every slice is owned: %+v", answers)
	}
	first.with(func() {
		first.onRead = func(slice int) {
			if slice == 2 {
				delete(first.slices, slice)
			}
		}
	})
	answers := r.ask(question)
	if missing := native.MissingFanoutSlices(answers); !slices.Equal(missing, []int{2}) {
		t.Fatalf("slice 2 lost its owner while it answered: the result lacks slices %v, want [2]", missing)
	}
	if followers := followersOf(answers); len(followers) != 0 {
		t.Fatalf("another slice answered for the lost one: %v", followers)
	}
	r.servers[1].Close()
	r.servers = r.servers[:1]
	if missing := native.MissingFanoutSlices(r.ask(question)); !slices.Equal(missing, []int{2, 4, 5, 6, 7}) {
		t.Fatalf("one server stopped: the result lacks slices %v, want [2 4 5 6 7]", missing)
	}
}

func TestOnlyAListInForceMakesAFollower(t *testing.T) {
	t.Parallel()
	m := newMemory(3)
	r := newRig(t, m)
	listed := func(name string, topics ...string) string {
		session := sessionOf(3, name)
		r.list(listOf(session, owner, []string{"OPEN"}, topics))
		return session
	}
	end := func(session, kind string) {
		entry := listOf(session, owner, []string{"OPEN"}, nil)
		entry.Kind = kind
		if kind == route.EntryHandover {
			entry.Successor = sessionOf(3, "successor")
		}
		r.list(entry)
	}
	follows := listed("follows", topic)
	listed("left", topic)
	listed("left", "notifications.dispatch.issue.OPEN-2")
	end(listed("ended", topic), route.EntryOwnEnd)
	end(listed("moved-back", topic), route.EntryMoveBackEnd)
	end(listed("replaced", topic), route.EntryHandover)
	question := native.FanoutQuestion{Requester: everything, Topic: topic}
	answers := r.ask(question)
	if got := followersOf(answers); !slices.Equal(got, []string{follows}) || len(answers) != 1 || len(answers[0].Incomplete) != 0 {
		t.Fatalf("%+v, want one whole answer with the follower %s alone", answers, follows)
	}
	unknown := listed("unknown", topic)
	m.with(func() { m.slices[3].unknown[unknown] = true })
	answers = r.ask(question)
	if got := followersOf(answers); !slices.Equal(got, []string{follows}) || !slices.Equal(answers[0].Incomplete, []string{native.FanoutIncompleteListUnresolved}) {
		t.Fatalf("%+v, want the follower %s alone, and that a list is not known", answers, follows)
	}
}

func TestAFollowersTopicsStandAsItsListWritesThem(t *testing.T) {
	t.Parallel()
	r := newRig(t, newMemory(3))
	matching := []string{"notifications.dispatch.issue.OPEN.OPEN-1", "notifications.dispatch.>", topic}
	several, wide := sessionOf(3, "several"), sessionOf(3, "wide")
	r.list(listOf(several, owner, []string{"OPEN"}, append([]string{"notifications.team.alpha"}, matching...)))
	r.list(listOf(wide, owner, []string{"OPEN"}, []string{"notifications.*.issue.>"}))
	want := map[string][]string{several: matching, wide: {"notifications.*.issue.>"}}
	got := map[string][]string{}
	answers := r.ask(native.FanoutQuestion{Requester: everything, Topic: topic})
	for _, answer := range answers {
		for _, follower := range answer.Followers {
			got[follower.Session] = follower.Topics
		}
	}
	if !maps.EqualFunc(got, want, slices.Equal) || len(followersOf(answers)) != len(want) {
		t.Fatalf("the followers' topics are %v, want each list's own matching ones, %v", answers, want)
	}
}

func TestAClosedLaneHasNoFollowers(t *testing.T) {
	t.Parallel()
	m := newMemory(3)
	r := newRig(t, m)
	wide := sessionOf(3, "wide")
	m.with(func() {
		m.wide = []Follower{{Session: wide, Topics: []string{"notifications.>"}, Projects: []string{"OPEN"}}}
		m.slices[3].unknown[sessionOf(3, "unknown")] = true
		m.private.Synced = false
	})
	for _, row := range []struct {
		topic      string
		followers  []string
		incomplete int
	}{
		{"notifications.role.reviewer", nil, 0},
		{"notifications.legion.wake", nil, 0},
		{"notifications.envoy.github_rate.open._", []string{wide}, 1},
	} {
		answers := r.ask(native.FanoutQuestion{Requester: everything, Topic: row.topic})
		if len(answers) != 1 {
			t.Fatalf("%s: %d answers, want one", row.topic, len(answers))
		}
		if got := followersOf(answers); !slices.Equal(got, row.followers) {
			t.Fatalf("%s: the followers are %v, want %v", row.topic, got, row.followers)
		}
		if got := answers[0].Incomplete; len(got) != row.incomplete {
			t.Fatalf("%s: the answer is incomplete for %v, want %d reasons", row.topic, got, row.incomplete)
		}
	}
}

func sorted(sessions ...string) []string { return slices.Sorted(slices.Values(sessions)) }

func TestTheRequesterSeesNoHiddenSession(t *testing.T) {
	t.Parallel()
	m := newMemory(6)
	r := newRig(t, m)
	m.with(func() { m.private.Projects = map[string]bool{"SECRET": true} })
	open, both, secret, none := sessionOf(6, "open"), sessionOf(6, "both"), sessionOf(6, "secret"), sessionOf(6, "none")
	r.list(listOf(open, owner, []string{"OPEN"}, []string{topic}))
	r.list(listOf(both, owner, []string{"OPEN", "SECRET"}, []string{topic}))
	r.list(listOf(secret, owner, []string{"SECRET"}, []string{topic}))
	r.list(listOf(none, owner, nil, []string{topic}))
	for _, row := range []struct {
		name      string
		requester native.FanoutRequester
		want      []string
	}{
		{"an open member", native.FanoutRequester{Sees: native.FanoutSeesPublic, Projects: []string{"OTHER"}}, sorted(open, both, none)},
		{"a member of the private project", native.FanoutRequester{Sees: native.FanoutSeesPublic, Projects: []string{"SECRET"}}, sorted(open, both, secret, none)},
		{"a member of listed projects", native.FanoutRequester{Sees: native.FanoutSeesListed, Projects: []string{"SECRET"}}, sorted(both, secret)},
		{"an asker that judges itself", everything, sorted(open, both, secret, none)},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers := r.ask(native.FanoutQuestion{Requester: row.requester, Topic: topic})
			if got := followersOf(answers); !slices.Equal(got, row.want) {
				t.Fatalf("the followers are %v, want %v", got, row.want)
			}
			if len(answers) != 1 || len(answers[0].Incomplete) != 0 {
				t.Fatalf("%+v, want one whole answer: a hidden session is no gap", answers)
			}
		})
	}
}

func TestAPrivateListThatDoesNotCountWithholdsWhatRestsOnIt(t *testing.T) {
	t.Parallel()
	m := newMemory(1)
	r := newRig(t, m)
	proven, partly, rests := sessionOf(1, "proven"), sessionOf(1, "partly"), sessionOf(1, "rests")
	r.list(listOf(proven, owner, []string{"OPEN"}, []string{topic}))
	r.list(listOf(partly, owner, []string{"OPEN", "OTHER"}, []string{topic}))
	r.list(listOf(rests, owner, []string{"OTHER"}, []string{topic}))
	now := Now()
	for _, row := range []struct {
		name, reason string
		list         PrivateList
	}{
		{"unreadable", native.FanoutIncompletePrivateListUnreadable, PrivateList{Synced: true, ReadStart: now}},
		{"unsynced", native.FanoutIncompletePrivateListUnsynced, PrivateList{Readable: true, ReadStart: now}},
		{"stale", native.FanoutIncompletePrivateListStale, PrivateList{Readable: true, Synced: true,
			ReadStart: Instant{Wall: now.Wall.Add(-61 * time.Second), Monotonic: now.Monotonic}}},
	} {
		m.with(func() { m.private = row.list })
		t.Run(row.name, func(t *testing.T) {
			answers := r.ask(native.FanoutQuestion{Requester: native.FanoutRequester{Sees: native.FanoutSeesPublic, Projects: []string{"OPEN"}}, Topic: topic})
			if got, want := followersOf(answers), sorted(proven, partly); !slices.Equal(got, want) {
				t.Fatalf("on a private list that does not count the followers are %v, want %v", got, want)
			}
			if !slices.Equal(answers[0].Incomplete, []string{row.reason}) {
				t.Fatalf("the answer calls itself incomplete for %v, want %s", answers[0].Incomplete, row.reason)
			}
		})
	}
	for _, requester := range []native.FanoutRequester{everything, {Sees: native.FanoutSeesListed, Projects: []string{"OTHER"}}} {
		answers := r.ask(native.FanoutQuestion{Requester: requester, Topic: topic})
		if !slices.Contains(followersOf(answers), rests) || len(answers[0].Incomplete) != 0 {
			t.Errorf("sees %q: %+v, want an answer that no private list touches", requester.Sees, answers)
		}
	}
}

func TestAQuestionWithoutAnAnswerIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t, newMemory(0, 7), newMemory())
	for i := range rigMaxPayload / 64 {
		r.list(listOf(sessionOf(7, fmt.Sprintf("wide%05d", i)), owner, []string{"OPEN"}, []string{topic}))
	}
	for _, text := range []string{
		`{"v":1,`,
		`{"v":1,"requester":{"sees":"all"},"topic":"a.b","ses_a":4}`,
		`{"v":1,"requester":{"sees":"all"},"topic":"notifications.ses_a.*"}`,
	} {
		refusals := r.askRaw([]byte(text))
		if len(refusals) != 2 {
			t.Fatalf("%s: %d answers, want a refusal of each of 2 servers", text, len(refusals))
		}
		for _, answer := range refusals {
			if answer.Refusal == nil || answer.Refusal.Code != native.FanoutRefusedBadRequest || strings.Contains(answer.Refusal.Reason, "ses_") {
				t.Errorf("%s: %+v, want the refusal %s with a reason that quotes nothing of it", text, answer, native.FanoutRefusedBadRequest)
			}
		}
	}
	answers := r.ask(native.FanoutQuestion{Requester: everything, Topic: topic})
	refused := slices.IndexFunc(answers, func(answer native.FanoutAnswer) bool { return answer.Refusal != nil })
	if len(answers) != 2 || refused < 0 || answers[refused].Refusal.Code != native.FanoutRefusedAnswerTooLarge {
		t.Fatalf("%d answers, one of them refused at %d, want slice 0's answer and slice 7's refusal answer_too_large", len(answers), refused)
	}
	if missing := native.MissingFanoutSlices(answers); !slices.Equal(missing, []int{1, 2, 3, 4, 5, 6, 7}) {
		t.Fatalf("the result lacks slices %v, want each but 0", missing)
	}
}
