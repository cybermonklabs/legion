package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// liveRules is GitHub's answer to the bot's read of the rules of the default branch now
// (Bot.Rules): rules, or err where the read fails. It counts the reads, and keeps the caller each
// read's context names (githubrate.CallerOf), whom GitHub's rate limit counts it under.
type liveRules struct {
	mu      sync.Mutex
	rules   mergewindow.BranchRules
	err     error
	reads   int
	callers []string
}

func (l *liveRules) ReadBranchRules(ctx context.Context, repo, branch string) (mergewindow.GitHubReadinessRules, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	l.callers = append(l.callers, githubrate.CallerOf(ctx))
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

func (l *liveRules) readCallers() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.callers)
}

// judgedRules answers a staging rig's bot's read of the rules of the default branch now with the
// rules the rig's window judges under (r.readiness): the rules did not change since the judgment.
type judgedRules struct{ r *stagingRig }

func (j judgedRules) ReadBranchRules(_ context.Context, _, branch string) (mergewindow.GitHubReadinessRules, error) {
	return mergewindow.GitHubReadinessRules{Ref: branch, Checks: j.r.readiness.Snapshot.Rules}, nil
}

// pastRulesRetry moves the clock of r's bot two minutes on, past the time a failed read of the
// rules stores for the next one (the bot asks again only from that time), which is a minute at
// most where no rate limit set it.
func pastRulesRetry(r *stagingRig) {
	r.b.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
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
// Once the read answers the judged rules, the next step reads again and starts the staging; after a
// failed read, that is a step at or after the retry time the failure stored (pastRulesRetry).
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
			pastRulesRetry(r)
			r.step(t)
			if reads, all := live.count(), r.all(t); reads != 2 || len(all) != 1 {
				t.Fatalf("after the read answered the judged rules: %d reads and %d stagings, want 2 and one: logs=%s", reads, len(all), r.logs.String())
			}
		})
	}
}

// The bot lands a passed staging only where the rules GitHub applies to the default branch now are
// the rules the window judged under: a failed read or changed rules leave the staging in flight and
// merge nothing. Once the read answers the judged rules, the same staging lands; after a failed
// read, from the retry time the failure stored (pastRulesRetry).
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
			pastRulesRetry(r)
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

// The bot reads the rules again at each guard of a landing, before each merge-bot post and before
// the merge: rules that change after its first success post (a cutover rolled back) stop the merge,
// the success it posted is taken back, and the passed staging stays in flight. Once the read answers
// the judged rules again, the staging lands.
//
// Fails where the guards of a landing reuse the first read of its step, so a change after the first
// post reaches GitHub's merge.
func TestMergeBotReadsTheRulesAgainBeforeEachLandingWrite(t *testing.T) {
	r, g := newLandingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	live := &liveRules{rules: rulesAt("v1")}
	r.b.Rules = live
	var rolledBack sync.Once
	g.mu.Lock()
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.Conclusion == "success" {
			rolledBack.Do(func() { live.answer(rulesAt("v2"), nil) })
		}
	}
	g.mu.Unlock()
	r.step(t)
	r.step(t)
	if posts, merges := g.posts(), g.merges(); len(posts) == 0 || posts[0] != "post #1 head-1 success" || len(merges) != 0 {
		t.Fatalf("under rules that changed after its first post the bot posted %v and merged %v; want the first success and no merge", posts, merges)
	}
	if check := g.check("head-1"); check == "success" {
		t.Fatalf("the success on head-1, which did not merge, stands after the rules changed: posts=%v", g.posts())
	}
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() {
		t.Fatalf("the passed staging left flight: staging=%+v logs=%s", s, r.logs.String())
	}
	g.mu.Lock()
	g.onPost = nil
	g.mu.Unlock()
	live.answer(rulesAt("v1"), nil)
	r.landSteps(t, g, 4)
	if want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}; !slices.Equal(g.merges(), want) || !landed(t, r) {
		t.Fatalf("under the judged rules the bot merged %v, want %v: logs=%s", g.merges(), want, r.logs.String())
	}
}

// The bot starts a staging only while it holds the window's current judgment. A later judgment that
// chose the same group keeps the group's row, recorded by an earlier judgment, so the row's judgment
// is no newer than the one the bot holds; yet the later judgment, judged under rules the bot did not
// compare with the rules GitHub applies now, is the one the store's start answers to. A bot that
// holds an older judgment starts nothing; once it holds the current one, it starts the group.
//
// Fails where the store starts a reused group for a bot that holds an older judgment than the
// current one.
func TestMergeBotStartsAReusedGroupOnlyUnderTheCurrentJudgement(t *testing.T) {
	r := newStagingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	live := &liveRules{rules: rulesAt("v1")}
	r.b.Rules = live
	held := r.readiness.Evaluation.Judgement
	recorded, err := r.s.RecordGroup(t.Context(), r.nextGroup(t))
	if err != nil || recorded {
		t.Fatalf("setup: the later judgement's unchanged group = %t, %v; want the earlier row kept", recorded, err)
	}
	current := r.readiness.Evaluation.Judgement
	if latest, err := r.s.LatestJudgement(t.Context(), stagingRepo); err != nil || latest != current || current <= held {
		t.Fatalf("setup: the store's latest judgement = %d, %v; want %d, after the held %d", latest, err, current, held)
	}
	r.readiness.Evaluation.Judgement = held
	r.step(t)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("holding judgement %d, older than the current %d, the bot started %+v: logs=%s", held, current, all, r.logs.String())
	}
	r.readiness.Evaluation.Judgement = current
	r.step(t)
	if all := r.all(t); len(all) != 1 || len(all[0].Members) != 4 {
		t.Fatalf("holding the current judgement the bot started %+v, want one staging of four: logs=%s", all, r.logs.String())
	}
}

// judgedFacts stores the GitHub facts of each pull request of r's judgment, and makes the judgment
// and the bot's read of the rules now the rules those facts were read under, as the window judges a
// pull request only under the rules its facts were read under (mergewindow.WithBranchRules). It
// answers the Version of those rules.
func judgedFacts(t *testing.T, r *stagingRig) string {
	t.Helper()
	version := ""
	for _, p := range r.readiness.Snapshot.PullRequests {
		if _, err := r.p.Exec(t.Context(), `insert into pull_request_window_facts (repo,number,head_sha,github_readiness)
			values ($1,$2,$3,$4) on conflict (repo,number) do update set head_sha=excluded.head_sha, github_readiness=excluded.github_readiness`,
			stagingRepo, p.Number, p.Head, p.GitHubReadiness); err != nil {
			t.Fatal(err)
		}
		if v := p.GitHubReadiness.Rules.Checks.Version; version == "" {
			version = v
		} else if v != version {
			t.Fatalf("setup: the judged pull requests' facts were read under the rules %s and %s", version, v)
		}
	}
	if version == "" {
		t.Fatal("setup: the judged pull requests' facts carry no Version of their rules")
	}
	r.readiness.Snapshot.Rules = rulesAt(version)
	r.b.Rules = &liveRules{rules: rulesAt(version)}
	return version
}

// A ruleset delivery after the window's judgment drops the rules each pull request's GitHub facts
// were read under (the merge window's readiness wake). The bot starts no staging while a member's
// stored facts hold no rules: the judgment it holds read them under rules that may have changed.
// Once the facts are read again, it starts the group.
//
// Fails where the store starts a staging of a member whose rules a ruleset wake dropped.
func TestMergeBotStartsNoStagingOfAMemberWhoseRulesAWakeDropped(t *testing.T) {
	r := newStagingRig(t)
	judgedFacts(t, r)
	if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{rules}', 'null')
		where repo = $1 and number = 2`, stagingRepo); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("with #2's rules dropped by a ruleset wake the bot started %+v: logs=%s", all, r.logs.String())
	}
	i := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness = $2 where repo = $1 and number = 2`,
		stagingRepo, r.readiness.Snapshot.PullRequests[i].GitHubReadiness); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 1 || len(all[0].Members) != 4 {
		t.Fatalf("with #2's facts read again the bot started %+v, want one staging of four: logs=%s", all, r.logs.String())
	}
}

// A ruleset wake that has dropped the members' rules and not yet committed holds a staging's start:
// the start waits for the wake, then reads the dropped rules and starts nothing. The wake is the
// intake's own (delivery.ApplyWindowEnvelope of a repository_ruleset delivery), held before its
// commit by a transaction that holds the repository's fence row, the wake's write after it drops
// the rules.
//
// Fails where the start reads the members' facts unlocked, as they were before the wake.
func TestMergeBotStagingStartWaitsForARulesetWakeOfAMember(t *testing.T) {
	ctx := t.Context()
	r := newStagingRig(t)
	judgedFacts(t, r)
	owner, name, _ := strings.Cut(stagingRepo, "/")
	envelope, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "repository_ruleset",
		Delivery: "ruleset-delivery", EventID: "ruleset-event", TraceID: "ruleset-trace",
		Body: map[string]any{"action": "edited", "repository_ruleset": map[string]any{"id": float64(71), "target": "branch"},
			"repository": map[string]any{"full_name": stagingRepo, "name": name, "owner": map[string]any{"login": owner}}}})
	if !ok {
		t.Fatal("setup: the ruleset delivery made no readiness envelope")
	}
	if _, err := r.p.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ($1, $2, clock_timestamp() - interval '1 hour', '{}')`, stagingRepo, mergewindow.RulesetWakeFenceID); err != nil {
		t.Fatal(err)
	}
	fence, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := fence.Exec(ctx, `select from merge_window_readiness_policy_fences where repo = $1 and ruleset_id = $2 for update`,
		stagingRepo, mergewindow.RulesetWakeFenceID); err != nil {
		t.Fatal(err)
	}
	woke := make(chan error, 1)
	go func() { woke <- delivery.ApplyWindowEnvelope(ctx, r.p, []string{stagingRepo}, envelope) }()
	queued := testwait.Until(t, "the ruleset wake to queue behind the held fence row, or to end (the count of waiters)", func() (int, bool) {
		if len(woke) > 0 {
			return 0, true
		}
		n, err := storetest.LockWaiters(ctx, fence)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	if queued == 0 {
		t.Fatalf("setup: the ruleset wake ended without waiting for the held fence row: %v", <-woke)
	}
	r.evaluate(t, r.b)
	stepped := make(chan struct{})
	go func() {
		defer close(stepped)
		mergebot.StagingStepForTest(ctx, r.b, r.group.Repo)
	}()
	waiting := testwait.Until(t, "the staging step to queue behind the wake, or to end (the count of waiters behind the fence row)", func() (int, bool) {
		select {
		case <-stepped:
			return 0, true
		default:
		}
		n, err := storetest.LockWaiters(ctx, fence)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 1
	})
	if waiting < 2 {
		t.Fatalf("the staging step ended without waiting for the uncommitted ruleset wake, and started %+v: logs=%s", r.all(t), r.logs.String())
	}
	if err := fence.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the fence row is released", woke); err != nil {
		t.Fatalf("the ruleset wake: %v", err)
	}
	testwait.Receive(t, "the staging step after the wake commits", stepped)
	var dropped int
	if err := r.p.QueryRow(ctx, `select count(*) from pull_request_window_facts where repo = $1 and github_readiness->'rules' = 'null'::jsonb`,
		stagingRepo).Scan(&dropped); err != nil || dropped != len(r.group.Members) {
		t.Fatalf("control: the wake dropped the rules of %d members' facts (%v), want each of the %d", dropped, err, len(r.group.Members))
	}
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("a start that met an uncommitted ruleset wake started %+v: logs=%s", all, r.logs.String())
	}
}

// A readiness read can store a member's facts again under the rules GitHub applies after a ruleset
// change, between the bot's read of the rules, which still answered the judged ones, and its start
// of the staging. The bot starts no staging of a member whose stored facts were read under rules of
// another Version than the judgment it holds: that judgment chose the group by other facts. Once
// the member's facts are of the judged rules again, it starts the group.
//
// Fails where the start checks only that each member's facts hold rules, not that they are the
// judged ones.
func TestMergeBotStartsNoStagingOfAMemberReadAgainUnderOtherRules(t *testing.T) {
	r := newStagingRig(t)
	version := judgedFacts(t, r)
	if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness, '{rules,checks,Version}', to_jsonb($2::text))
		where repo = $1 and number = 2`, stagingRepo, version+"-changed"); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("with #2's facts read again under other rules than the judged %s the bot started %+v: logs=%s", version, all, r.logs.String())
	}
	if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness, '{rules,checks,Version}', to_jsonb($2::text))
		where repo = $1 and number = 2`, stagingRepo, version); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 1 || len(all[0].Members) != 4 {
		t.Fatalf("with #2's facts of the judged rules again the bot started %+v, want one staging of four: logs=%s", all, r.logs.String())
	}
}

// A member whose facts row holds no GitHub facts at all (github_readiness null) has no facts the
// window can judge now, as a member whose facts hold no rules has none: the bot starts no staging
// of it. Once its facts are stored again, it starts the group.
//
// Fails where the store's start counts as unread only facts that hold a null rules key, so a
// member whose facts are null passes (bool_or skips SQL null).
func TestMergeBotStartsNoStagingOfAMemberWithNoFacts(t *testing.T) {
	r := newStagingRig(t)
	judgedFacts(t, r)
	if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness = null where repo = $1 and number = 2`,
		stagingRepo); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("with no facts stored for #2 the bot started %+v: logs=%s", all, r.logs.String())
	}
	i := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness = $2 where repo = $1 and number = 2`,
		stagingRepo, r.readiness.Snapshot.PullRequests[i].GitHubReadiness); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 1 || len(all[0].Members) != 4 {
		t.Fatalf("with #2's facts stored again the bot started %+v, want one staging of four: logs=%s", all, r.logs.String())
	}
}

// A bot with no reader of the rules of the default branch (Bot.Rules nil) holds those rules never
// current, whatever rules the window judged under: it starts no staging and lands no passed
// staging, which stays in flight. A bot that reads them (the control) starts and lands.
//
// Fails where a bot with no reader takes the rules the window judged under as current.
func TestAMergeBotWithNoRulesReaderStartsAndLandsNothing(t *testing.T) {
	r := newStagingRig(t)
	r.b.Rules = nil
	r.step(t)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("with no reader of the rules the bot started %+v: logs=%s", all, r.logs.String())
	}
	landing, g := newLandingRig(t)
	reader := landing.b.Rules
	landing.b.Rules = nil
	landing.step(t)
	landing.step(t)
	if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
		t.Fatalf("with no reader of the rules the bot posted %v and merged %v", posts, merges)
	}
	if s := landing.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() {
		t.Fatalf("the passed staging left flight: staging=%+v logs=%s", s, landing.logs.String())
	}
	landing.b.Rules = reader
	landing.landSteps(t, g, 4)
	if want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}; !slices.Equal(g.merges(), want) || !landed(t, landing) {
		t.Fatalf("control: with its reader the bot merged %v, want %v: logs=%s", g.merges(), want, landing.logs.String())
	}
}

// After a read of the rules of the default branch fails, the bot asks again only at the retry time
// it stored for that failure, not at each step: each failure in a row stores a longer wait than the
// one before, as the window's own read of the rules does, and a rate limit's answer sets the wait.
// Steps before the stored time make no request; the first step at that time makes one. Once a read
// answers the judged rules, the bot keeps no retry time and starts the staging.
//
// Fails where the bot reads the rules again at each step after a failure, where the waits do not
// grow, or where a rate limit's answer does not set the wait.
func TestMergeBotAsksForFailedRulesAgainOnlyAtTheStoredRetryTime(t *testing.T) {
	r := newStagingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	live := &liveRules{err: errRulesRead}
	r.b.Rules = live
	now := time.Now().UTC()
	r.b.Now = func() time.Time { return now }
	failedAt, previous := now, time.Duration(0)
	for failure := 1; failure <= 4; failure++ {
		r.step(t)
		retryAt := mergebot.RulesRetryAtForTest(r.b, stagingRepo)
		if reads, wait := live.count(), retryAt.Sub(failedAt); reads != failure || wait <= previous {
			t.Fatalf("failure %d: %d reads, and the bot asks again %s after it; want %d reads and a wait longer than %s", failure, reads, wait, failure, previous)
		}
		now = retryAt.Add(-time.Nanosecond)
		r.step(t)
		r.step(t)
		if reads := live.count(); reads != failure {
			t.Fatalf("after failure %d, two steps before its stored time %s made %d requests, want none", failure, retryAt, reads-failure)
		}
		now, failedAt, previous = retryAt, retryAt, retryAt.Sub(failedAt)
	}
	live.answer(mergewindow.BranchRules{}, &githubapp.RateLimitError{Status: http.StatusForbidden, Wait: 7 * time.Minute})
	r.step(t)
	if reads, retryAt := live.count(), mergebot.RulesRetryAtForTest(r.b, stagingRepo); reads != 5 || !retryAt.Equal(now.Add(7*time.Minute)) {
		t.Fatalf("a read GitHub's rate limit refused: %d reads and the retry time %s, want 5 and the limit's wait, %s", reads, retryAt, now.Add(7*time.Minute))
	}
	live.answer(rulesAt("v1"), nil)
	now = now.Add(7*time.Minute - time.Nanosecond)
	r.step(t)
	if reads, all := live.count(), r.all(t); reads != 5 || len(all) != 0 {
		t.Fatalf("before the rate limit's wait ended: %d reads and %d stagings, want 5 and none", reads, len(all))
	}
	now = now.Add(time.Nanosecond)
	r.step(t)
	if reads, all := live.count(), r.all(t); reads != 6 || len(all) != 1 {
		t.Fatalf("at the rate limit's retry time: %d reads and %d stagings, want 6 and one: logs=%s", reads, len(all), r.logs.String())
	}
	if retryAt := mergebot.RulesRetryAtForTest(r.b, stagingRepo); !retryAt.IsZero() {
		t.Fatalf("after a read that answered the bot keeps the retry time %s", retryAt)
	}
}

// Each read the bot makes of the rules of the default branch counts as the merge bot's GitHub call
// (githubrate.WithCaller with GitHubCaller), as its other reads do: the read before it starts a
// staging and each read of a landing's guard.
//
// Fails where a read carries no caller, as the read before a staging start did, so GitHub's rate
// limit counts it under no caller.
func TestMergeBotRulesReadsCountAsTheMergeBots(t *testing.T) {
	r := newStagingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	start := &liveRules{rules: rulesAt("v1")}
	r.b.Rules = start
	r.step(t)
	landing, g := newLandingRig(t)
	landing.readiness.Snapshot.Rules = rulesAt("v1")
	guards := &liveRules{rules: rulesAt("v1")}
	landing.b.Rules = guards
	landing.landSteps(t, g, 4)
	if all := r.all(t); len(all) != 1 || !landed(t, landing) {
		t.Fatalf("setup: the bot started %d stagings, want one, and landed %t: logs=%s %s", len(all), landed(t, landing), r.logs.String(), landing.logs.String())
	}
	for _, reads := range []struct {
		what    string
		callers []string
	}{{"the read before the staging start", start.readCallers()}, {"the reads of the landing's guards", guards.readCallers()}} {
		if len(reads.callers) == 0 || slices.ContainsFunc(reads.callers, func(caller string) bool { return caller != mergebot.GitHubCaller }) {
			t.Errorf("%s counted under %v, want each under %s", reads.what, reads.callers, mergebot.GitHubCaller)
		}
	}
}

// A merge-bot success that a landing posted is taken back also once the bot may no longer land.
// The landing posts success on head-1; the ruleset then drops squash and still requires merge-bot,
// so the guard stops the merge, and the failure post that takes the success back fails once. The
// window judges again under the rules without squash, which do not let the bot land
// (rulesetCutOver); the bot's next step still settles the landing's recorded merge: it posts that
// failure, and merges nothing.
//
// Fails where settling a landing's recorded merges waits for a judgment that lets the bot land, so
// the success on head-1, which did not merge, stands.
func TestMergeBotTakesBackALandingsSuccessUnderAJudgmentThatStopsIt(t *testing.T) {
	r, g := newLandingRig(t)
	r.readiness.Snapshot.Rules = rulesAt("v1")
	live := &liveRules{rules: rulesAt("v1")}
	r.b.Rules = live
	noSquash := rulesAt("v2")
	noSquash.MergeMethods = []string{"merge", "rebase"}
	failures := 0
	g.mu.Lock()
	g.failPostFor["failure"] = true
	g.onPost = func(post githubapp.CheckRunPost) {
		switch post.Conclusion {
		case "success":
			live.answer(noSquash, nil)
		case "failure":
			if failures++; failures > 1 {
				delete(g.failPostFor, "failure")
			}
		}
	}
	g.mu.Unlock()
	r.step(t)
	r.step(t)
	if check, merges := g.check("head-1"), g.merges(); check != "success" || failures != 1 || len(merges) != 0 {
		t.Fatalf("setup: head-1's check is %q after %d failure posts, and the bot merged %v; want the success standing after one failed post and no merge: posts=%v logs=%s",
			check, failures, merges, g.posts(), r.logs.String())
	}
	r.readiness.Snapshot.Rules = noSquash
	// The failed post's retry waits until a lost create would show (mergewindow.CheckCreateSettledAfter).
	r.b.Now = func() time.Time { return time.Now().Add(mergewindow.CheckCreateSettledAfter + time.Minute) }
	r.step(t)
	if check, merges := g.check("head-1"), g.merges(); check != "failure" || len(merges) != 0 {
		t.Fatalf("under a judgment that stops the landing head-1's check is %q and the bot merged %v; want failure and no merge: posts=%v logs=%s",
			check, merges, g.posts(), r.logs.String())
	}
}
