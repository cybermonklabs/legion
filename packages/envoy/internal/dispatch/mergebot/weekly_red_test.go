package mergebot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred"
)

const weeklyTestTarget = "//service:service_test"

func TestWeeklyRedStopsSuccessBeforeEitherWriteRoute(t *testing.T) {
	for _, route := range []struct {
		name   string
		layers []int
	}{
		{"squash", nil},
		{"stack", []int{1, 2}},
	} {
		t.Run(route.name, func(t *testing.T) {
			r, github := newLandingRig(t, route.layers...)
			set := oneWeeklyRed(r.b.Now)
			r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {Store: &weeklyTestStore{state: set}, Enforce: true, MaxAge: 8 * 24 * time.Hour}}
			r.step(t)
			if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
				t.Fatalf("weekly red allowed success or %s submission: posts %v writes %v", route.name, posts, writes)
			}
		})
	}
}

func TestWeeklyRedUnreadableStateHoldsAndShadowReportsWhatItWouldHold(t *testing.T) {
	for _, enforce := range []bool{true, false} {
		name := "shadow"
		if enforce {
			name = "enforce"
		}
		t.Run(name, func(t *testing.T) {
			r, github := newLandingRig(t)
			var status mergebot.WeeklyRedStatus
			r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
				Store: &weeklyTestStore{err: errors.New("receipt is unreadable")}, Enforce: enforce, MaxAge: 8 * 24 * time.Hour,
				Report: func(s mergebot.WeeklyRedStatus) { status = s },
			}}
			r.step(t)
			if !status.WouldHold || status.Enforcing != enforce {
				t.Fatalf("status = %+v; want an unreadable receipt hold in %s", status, name)
			}
			if posts, writes := github.posts(), github.merges(); enforce == (len(posts) > 0 || len(writes) > 0) {
				t.Fatalf("%s reported hold but wrote posts %v and merges %v", name, posts, writes)
			}
		})
	}
}

func TestWeeklyRedRechecksBaseBeforePostingSuccess(t *testing.T) {
	r, github := newLandingRig(t)
	state := oneWeeklyRed(r.b.Now)
	store := &weeklyTestStore{state: state}
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		ReadFix: func(_ context.Context, candidate weeklyred.Candidate, version int64) (weeklyred.Proof, error) {
			github.pushMain()
			return fixFrom(setRed(state), candidate, version), nil
		},
	}}
	r.step(t)
	if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
		t.Fatalf("base changed before submission: posted %v and submitted %v", posts, writes)
	}
}

func TestWeeklyRedPendingStackOrdersTheNextSubmission(t *testing.T) {
	r, github := newLandingRig(t, 1, 2)
	github.pending = 2
	store := &weeklyTestStore{state: oneWeeklyRed(r.b.Now)}
	store.state.Reds = nil
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour,
	}}
	r.step(t)
	r.step(t)
	if writes := github.merges(); len(writes) != 1 || writes[0] != "merge-async #2 head-2" {
		t.Fatalf("pending stack did not hold later submissions: %v", writes)
	}
	set := oneWeeklyRed(r.b.Now)
	set.Version = 2
	store.state = set
	r.step(t)
	if writes := github.merges(); len(writes) != 1 {
		t.Fatalf("next candidate passed after a red was published: %v", writes)
	}
}
func TestWeeklyRedPublishedDuringProofReadStopsSubmission(t *testing.T) {
	r, github := newLandingRig(t)
	state := oneWeeklyRed(r.b.Now)
	store := &weeklyTestStore{state: state}
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		ReadFix: func(_ context.Context, candidate weeklyred.Candidate, version int64) (weeklyred.Proof, error) {
			store.state.Version++
			return fixFrom(setRed(state), candidate, version), nil
		},
	}}
	r.step(t)
	if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
		t.Fatalf("publication won before admission: posted %v and submitted %v", posts, writes)
	}
}

func oneWeeklyRed(now func() time.Time) weeklyred.State {
	at := time.Now()
	if now != nil {
		at = now()
	}
	key := weeklyred.Key{Target: weeklyTestTarget, Configuration: "linux", Shard: 1, Classname: "service", Name: "TestRed"}
	return weeklyred.State{Version: 1, Latest: at, Reds: map[weeklyred.Key]weeklyred.Red{key: {Key: key, RunID: "week-1"}}}
}

func setRed(state weeklyred.State) weeklyred.Red {
	for _, red := range state.Reds {
		return red
	}
	panic("weekly test state has no red")
}

func fixFrom(red weeklyred.Red, candidate weeklyred.Candidate, version int64) weeklyred.Proof {
	return weeklyred.Proof{Candidate: candidate, Version: version, Fixes: []weeklyred.Fix{{
		Red: red, At: red.Key,
		Base: []weeklyred.Execution{{Uncached: true, Executed: true, Status: "FAILED"}},
		Tree: []weeklyred.Execution{{Uncached: true, Executed: true, Status: "PASSED"}},
	}}}
}

type weeklyTestStore struct {
	state weeklyred.State
	err   error
}

func (s *weeklyTestStore) WeeklyState(context.Context, string) (weeklyred.State, error) {
	return s.state, s.err
}

func (s *weeklyTestStore) SaveWeeklyState(_ context.Context, _ string, version int64, state weeklyred.State) (bool, error) {
	if s.state.Version != version {
		return false, nil
	}
	s.state = state
	return true, nil
}
