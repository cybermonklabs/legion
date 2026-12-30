package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// liveRules is GitHub's answer to the bot's read of the rules of the default branch now
// (Bot.Rules): rules, or err where the read fails. It counts the reads.
type liveRules struct {
	mu    sync.Mutex
	rules mergewindow.BranchRules
	err   error
	reads int
}

func (l *liveRules) ReadBranchRules(_ context.Context, repo, branch string) (mergewindow.GitHubReadinessRules, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	if repo != stagingRepo || branch != botBranch {
		return mergewindow.GitHubReadinessRules{}, fmt.Errorf("the bot read the rules of %s %s", repo, branch)
	}
	if l.err != nil {
		return mergewindow.GitHubReadinessRules{}, l.err
	}
	return mergewindow.GitHubReadinessRules{Ref: botBranch, Required: []string{"ci-ok"}, Checks: l.rules}, nil
}

func (l *liveRules) answer(rules mergewindow.BranchRules, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rules, l.err = rules, err
}

func (l *liveRules) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

func rulesAt(version string) mergewindow.BranchRules {
	rules := cutOverRules()
	rules.Version = version
	return rules
}

var errRulesRead = errors.New("GitHub answered 502 to the rules read")

// The bot starts a staging only where the rules GitHub applies to the default branch now are the
// rules the window judged under: a read that fails is unknown, and rules of another version changed
// since the judgment, so in each the bot starts nothing and says why, and reads once in the step.
// Once the read answers the judged rules, the next step reads again and starts the staging.
//
// Fails where the bot starts a staging on a failed read, on changed rules, or on the judged rules
// without the read.
func TestMergeBotStartsAStagingOnlyUnderTheRulesItJudged(t *testing.T) {
	for _, row := range []struct {
		name string
		live mergewindow.BranchRules
		err  error
		log  string
	}{
		{"the read fails", mergewindow.BranchRules{}, errRulesRead, "the rules of the default branch could not be read"},
		{"the rules changed since the judgment", rulesAt("v2"), nil, "the rules of the default branch changed since it judged"},
		{"control: the live rules are the judged ones", rulesAt("v1"), nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.readiness.Snapshot.Rules = rulesAt("v1")
			live := &liveRules{rules: row.live, err: row.err}
			r.b.Rules = live
			r.step(t)
			if reads := live.count(); reads != 1 {
				t.Fatalf("the step read the rules %d times, want once", reads)
			}
			all := r.all(t)
			if row.log == "" {
				if len(all) != 1 {
					t.Fatalf("under the judged rules the bot started %d stagings, want one: logs=%s", len(all), r.logs.String())
				}
				return
			}
			if len(all) != 0 || !strings.Contains(r.logs.String(), row.log) {
				t.Fatalf("the bot started %d stagings and logged %s; want none and %q", len(all), r.logs.String(), row.log)
			}
			live.answer(rulesAt("v1"), nil)
			r.step(t)
			if reads, all := live.count(), r.all(t); reads != 2 || len(all) != 1 {
				t.Fatalf("after the read answered the judged rules: %d reads and %d stagings, want 2 and one: logs=%s", reads, len(all), r.logs.String())
			}
		})
	}
}

// The bot lands a passed staging only where the rules GitHub applies to the default branch now are
// the rules the window judged under: a failed read or changed rules leave the staging in flight and
// merge nothing. Once the read answers the judged rules, the same staging lands.
//
// Fails where the bot lands on a failed read or on rules that changed since the judgment.
func TestMergeBotLandsOnlyUnderTheRulesItJudged(t *testing.T) {
	for _, row := range []struct {
		name string
		live mergewindow.BranchRules
		err  error
	}{
		{"the read fails", mergewindow.BranchRules{}, errRulesRead},
		{"the rules changed since the judgment", rulesAt("v2"), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			r.readiness.Snapshot.Rules = rulesAt("v1")
			live := &liveRules{rules: row.live, err: row.err}
			r.b.Rules = live
			r.step(t)
			r.step(t)
			if merges := g.merges(); len(merges) != 0 {
				t.Fatalf("the bot merged %v under rules it did not judge", merges)
			}
			if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || live.count() == 0 {
				t.Fatalf("the passed staging left flight or the bot read no rules: staging=%+v reads=%d logs=%s", s, live.count(), r.logs.String())
			}
			live.answer(rulesAt("v1"), nil)
			r.landSteps(t, g, 4)
			if want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}; !slices.Equal(g.merges(), want) || !landed(t, r) {
				t.Fatalf("under the judged rules the bot merged %v, want %v: logs=%s", g.merges(), want, r.logs.String())
			}
		})
	}
}

// A step that starts and lands nothing reads no rules: the bot reads them only where it acts, so a
// staging in flight, or a group it already staged, costs GitHub no call.
//
// Fails where the bot reads the rules at each step, as a timer would.
func TestAMergeBotStepThatDoesNotActReadsNoRules(t *testing.T) {
	r := newStagingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	live := &liveRules{rules: rulesAt("v1")}
	r.b.Rules = live
	r.step(t)
	if reads, all := live.count(), r.all(t); reads != 1 || len(all) != 1 {
		t.Fatalf("the first step: %d reads and %d stagings, want one of each: logs=%s", reads, len(all), r.logs.String())
	}
	for range 3 {
		r.step(t)
	}
	if reads := live.count(); reads != 1 {
		t.Fatalf("three steps that started and landed nothing read the rules %d more times, want none", reads-1)
	}
}

// The bot starts only a group of the judgment it holds, or of an earlier judgment that the store
// keeps for each later one that chose the same group: a group another replica recorded from a later
// judgment, which may have read other rules, waits until this replica holds that judgment, and the
// bot reads no rules for it.
//
// Fails where the bot starts a later judgment's group under the rules of the judgment it holds.
func TestMergeBotStartsNoGroupOfALaterJudgement(t *testing.T) {
	r := newStagingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	live := &liveRules{rules: rulesAt("v1")}
	r.b.Rules = live
	earlier := r.readiness.Evaluation.Judgement
	r.group.Members = r.group.Members[:3]
	r.recordGroup(t)
	later := r.readiness.Evaluation.Judgement
	r.readiness.Evaluation.Judgement = earlier
	r.step(t)
	if reads, all := live.count(), r.all(t); reads != 0 || len(all) != 0 {
		t.Fatalf("holding judgement %d, the bot read the rules %d times and started %d stagings of judgement %d's group; want none: logs=%s",
			earlier, reads, len(all), later, r.logs.String())
	}
	r.readiness.Evaluation.Judgement = later
	r.step(t)
	if reads, all := live.count(), r.all(t); reads != 1 || len(all) != 1 || len(all[0].Members) != 3 {
		t.Fatalf("holding the group's judgement: %d reads and stagings %+v, want one read and one staging of three: logs=%s", reads, all, r.logs.String())
	}
}

// The bot reads the rules for a landing after it takes the merge call's grant, before its first
// merge-bot post: rules that change while it takes the grant stop the posts and the merges, and the
// passed staging stays in flight. Once the read answers the judged rules again, the staging lands.
//
// Fails where the bot reads the rules before it takes the grant, so a change while it waits for the
// grant reaches GitHub's merge.
func TestMergeBotReadsTheRulesForALandingAfterItsMergeGrant(t *testing.T) {
	r, g := newLandingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	live := &liveRules{rules: rulesAt("v1")}
	r.b.Rules = live
	r.b.Writes = preparedThen{landingGitHub: g, then: func() { live.answer(rulesAt("v2"), nil) }}
	r.step(t)
	r.step(t)
	if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
		t.Fatalf("under rules that changed while the bot took the grant it posted %v and merged %v", posts, merges)
	}
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || live.count() == 0 {
		t.Fatalf("the passed staging left flight or the bot read no rules: staging=%+v reads=%d logs=%s", s, live.count(), r.logs.String())
	}
	r.b.Writes = g
	live.answer(rulesAt("v1"), nil)
	r.landSteps(t, g, 4)
	if want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}; !slices.Equal(g.merges(), want) || !landed(t, r) {
		t.Fatalf("under the judged rules the bot merged %v, want %v: logs=%s", g.merges(), want, r.logs.String())
	}
}
