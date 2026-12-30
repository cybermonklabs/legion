package mergewindow

import (
	"context"
	"slices"
)

// BranchRulesReader reads the rules GitHub applies to branch of repo now. A read that fails returns
// an error and no rules: the caller then decides nothing that depends on them.
type BranchRulesReader interface {
	ReadBranchRules(ctx context.Context, repo, branch string) (GitHubReadinessRules, error)
}

// UnreadBranchRules is the window's unread fact while the rules of its default branch could not be
// read.
func UnreadBranchRules(branch string) string {
	return "the rules GitHub applies to " + branch
}

// WithBranchRules is s once the window has read the rules of its default branch for this judgment:
// rules, or err where that read failed.
//
// After a read, the required checks and the rules of s are the ones read, Version included. A pull
// request's GitHub observation whose rules came from the same branch (a stack layer's come from its
// trunk) under another Version keeps no rules and no checks: it was read under rules that GitHub no
// longer applies, so its admission is unread until the readiness reader reads it again.
//
// After a failed read, s keeps no rules and its Unread names them, so the window judges no pull
// request and the merge bot starts and lands nothing: an unread rule is unknown, not a pass.
func (s Snapshot) WithBranchRules(rules GitHubReadinessRules, err error) Snapshot {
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
		if o == nil || o.Rules == nil || o.Rules.Ref != rules.Ref || o.Rules.Checks.Version == rules.Checks.Version {
			continue
		}
		stale := *o
		stale.Rules, stale.HeadChecks, stale.MergeChecks = nil, nil, nil
		prs[i].GitHubReadiness = &stale
	}
	s.PullRequests = prs
	return s
}
