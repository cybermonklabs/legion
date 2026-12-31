package mergewindow

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// BranchRulesReader reads the rules GitHub applies to branch of repo now. A read that fails returns
// an error and no rules: the caller then decides nothing that depends on them.
type BranchRulesReader interface {
	ReadBranchRules(ctx context.Context, repo, branch string) (GitHubReadinessRules, error)
}

// BranchRulesRecorder records rules a read of branch answered on repo's row of
// merge_window_repositories in tx (delivery.RecordBranchRules), against the fence of the latest
// ruleset wake, which delivery writes too. The evaluator records the rules it reads where its
// BranchRulesReader is one; where it is not, the row keeps the rules it holds, unread after a wake.
type BranchRulesRecorder interface {
	RecordBranchRules(ctx context.Context, tx pgx.Tx, repo, branch string, rules GitHubReadinessRules, started time.Time) error
}

// UnreadBranchRules is the window's unread fact while the rules of its default branch could not be
// read.
func UnreadBranchRules(branch string) string {
	return "the rules GitHub applies to " + branch
}

// RulesSettle is how long after a ruleset delivery (the merge window's readiness wake) a read of a
// branch's rules may still answer the rules from before the change: GitHub can send the delivery
// before its rules endpoint answers the changed rules. It is a margin chosen well above the lag
// expected, not a lag GitHub states or one measured: until it has passed, no readiness read stores
// facts (delivery's storeReadinessSubject), and a record of the rules does not make the
// repository's rules read (delivery.RecordBranchRules).
const RulesSettle = 10 * time.Second

// RulesetWakeFenceID is the ruleset id of a repository's ruleset wake in
// merge_window_readiness_policy_fences, recorded with the witness {"action":"deleted","id":<it>}.
// This build reads only the row's time. The release before this one (legion-envoy-v67.4.1) reads
// each row as a ruleset policy GitHub delivered and leaves a pull request's facts unread until the
// branch's effective rules show that policy; it refuses a ruleset id of 0 or below. It accepts a
// deleted ruleset whose id no effective rule names, and GitHub gives no ruleset this id, so a
// rollback to that release reads the rules over a wake's row as it reads them over no row.
const RulesetWakeFenceID int64 = math.MaxInt64

// WithBranchRules is s judged under rules, the rules GitHub applies to its default branch now, or
// under no rules where err says that read failed.
//
// After a read, the required checks and the rules of s are the ones read, Version included. Each
// pull request's GitHub observation stays as it was read: GitHub's review decision and the check
// runs the read kept answer the rules read with them, so the window judges a pull request only
// where those rules, of the same branch (a stack layer's come from its trunk), are the rules read
// now (sameRequirements: the same Version, where the read now gives one). Where they differ, the
// pull request's rules are unread (UnreadReviewRules) until a readiness read under the rules GitHub
// applies now: an approval under a rule of one approval says nothing of a rule of two, nor an
// approval of one reviewer team of a rule that requires another, and the read kept no run of a check
// its rules did not require.
//
// After a failed read, s keeps no rules and its Unread names them, so the window judges no pull
// request and the merge bot starts and lands nothing: an unread rule is unknown, not a pass.
func (s Snapshot) WithBranchRules(rules GitHubReadinessRules, err error) Snapshot {
	s.rulesRead = true
	if err != nil || !rules.Checks.Read || rules.Ref != s.DefaultBranch {
		s.Rules = BranchRules{}
		if s.Unread == "" {
			s.Unread = UnreadBranchRules(s.DefaultBranch)
		}
		return s
	}
	s.RequiredChecks = slices.Clone(rules.Required)
	s.Rules = rules.Checks
	prs := slices.Clone(s.PullRequests)
	for i, p := range prs {
		o := p.GitHubReadiness
		if o == nil || o.Rules == nil || o.Rules.Ref != rules.Ref || sameRequirements(*o.Rules, rules) {
			continue
		}
		prs[i].Unread = append(slices.Clone(p.Unread), UnreadReviewRules)
		causes := maps.Clone(p.UnreadCauses)
		if causes == nil {
			causes = map[string]string{}
		}
		causes[UnreadReviewRules] = "its GitHub facts were read under other rules than the rules GitHub applies to " + rules.Ref + " now"
		prs[i].UnreadCauses = causes
	}
	s.PullRequests = prs
	return s
}

// sameRequirements reports whether read, the rules a pull request's GitHub facts were read under,
// are live, the rules read now. Where live carries a Version, the Versions answer: a Version counts
// each rule's parameters, such as the team a review rule requires, which the rules' fields do not
// hold, so rules of another Version are other rules, and so are rules read with no Version (by a
// release before the rules had one), whose fields cannot show such a change either. Where live has
// none (a reader that gives no Version), read must require what live requires of the checks and the
// reviews: the same required checks, the same Apps of each required check (a pin of a check no rule
// requires asks nothing), and the same review rule.
func sameRequirements(read, live GitHubReadinessRules) bool {
	if live.Checks.Version != "" {
		return read.Checks.Version == live.Checks.Version
	}
	sorted := func(names []string) []string {
		names = slices.Clone(names)
		slices.Sort(names)
		return slices.Compact(names)
	}
	required := sorted(live.Required)
	if read.Reviews != live.Reviews || !slices.Equal(sorted(read.Required), required) {
		return false
	}
	for _, name := range required {
		a, b := slices.Clone(read.Checks.CheckApps[name]), slices.Clone(live.Checks.CheckApps[name])
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			return false
		}
	}
	return true
}

// ReadBranchRules is s, the snapshot of repo, judged under the rules GitHub applies to its default
// branch now (WithBranchRules), read once from e.Rules: Load calls it where what Load derives from
// the rules must see them, and snapshot calls it for each Load that did not, so each decision pass
// reads the rules once. Where e.Rules is nil, s keeps the rules that Load gave it.
//
// A read that fails makes s unread and sets the next try of the call, a stored time of the pass
// (classify): each failure in a row waits longer, as a failed token mint does, and a rate limit's
// answer sets the wait. Until that time no pass of this evaluator reads the rules again, whatever
// wakes it, and none decides (classify holds it): another replica may have read the rules since the
// failure and decided under them, which unread rules of this one would replace. A read that answers
// records the rules on the repository's row, where the intake reads which checks are required
// (recordBranchRules).
func (e *Evaluator) ReadBranchRules(ctx context.Context, repo string, s Snapshot) Snapshot {
	if e.Rules == nil || s.rulesRead || s.DefaultBranch == "" {
		return s
	}
	e.mu.Lock()
	failed := e.rulesFailures[repo]
	e.mu.Unlock()
	if failed.err != nil && e.clock().Now().Before(failed.until) {
		s = s.WithBranchRules(GitHubReadinessRules{}, failed.err)
		s.rulesRetryAt, s.rulesWaiting = failed.until, true
		return s
	}
	// The record judges the read's start against the latest ruleset wake's fence, which the
	// database's clock times, so the start is read on that clock before the read (recordBranchRules).
	var started time.Time
	var startErr error
	if e.Pool != nil {
		startErr = e.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started)
	}
	rules, err := e.Rules.ReadBranchRules(ctx, repo, s.DefaultBranch)
	if err != nil {
		e.log().Warn("dispatch: merge window decides nothing: the rules of the default branch could not be read",
			"repository", repo, "branch", s.DefaultBranch, "error", err)
		s = s.WithBranchRules(rules, err)
		s.rulesRetryAt = e.boundRulesFailure(repo, err, e.clock().Now())
		return s
	}
	e.mu.Lock()
	delete(e.rulesFailures, repo)
	e.mu.Unlock()
	if startErr != nil {
		e.log().Warn("dispatch: merge window records no rules of the default branch: the database's clock could not be read before the read",
			"repository", repo, "error", startErr)
	} else if err := e.recordBranchRules(ctx, repo, s.DefaultBranch, rules, started); err != nil {
		e.log().Warn("dispatch: merge window: record the rules of the default branch", "repository", repo, "error", err)
	}
	return s.WithBranchRules(rules, nil)
}

// boundRulesFailure records another failed read of repo's rules at now, and answers when to try
// again.
func (e *Evaluator) boundRulesFailure(repo string, err error, now time.Time) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	failed := e.rulesFailures[repo]
	wait := passRetryAfter(failed.tries)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		wait = limited.Wait
	}
	if e.rulesFailures == nil {
		e.rulesFailures = map[string]mintFailure{}
	}
	e.rulesFailures[repo] = mintFailure{err: err, until: now.Add(wait), tries: failed.tries + 1}
	return now.Add(wait)
}

// recordBranchRules records rules on repo's row of merge_window_repositories through the reader
// (BranchRulesRecorder), which judges the read's start against the latest ruleset wake. The write is
// fenced by the generation of the lease of the pass that read the rules (duty.WriteFenced), so a
// holder that lost the lease does not replace the rules its successor recorded. A reader that is no
// BranchRulesRecorder is a wrong wiring: the row's rules then stay unread after a wake, and the
// error says so.
func (e *Evaluator) recordBranchRules(ctx context.Context, repo, branch string, rules GitHubReadinessRules, started time.Time) error {
	if e.Pool == nil {
		return nil
	}
	recorder, ok := e.Rules.(BranchRulesRecorder)
	if !ok {
		return fmt.Errorf("the rules reader %T records no rules (it is no BranchRulesRecorder), so the repository's recorded rules stay unread after a ruleset wake", e.Rules)
	}
	return duty.WriteFenced(ctx, e.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return recorder.RecordBranchRules(ctx, tx, repo, branch, rules, started)
	})
}
