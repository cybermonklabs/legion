package delivery

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// BranchRulesReader reads the rules GitHub applies to a branch, from
// GET /repos/{owner}/{repo}/rules/branches/{branch}, which needs Metadata read alone and returns
// every active rule that applies, a ruleset of the organization's too. The merge window's reads, its
// judgment and the merge bot share one reader, so they share its validators.
//
// It keeps the last answer of each repository and branch with the answer's validator, and asks again
// with If-None-Match: a 304, which GitHub does not count against the primary rate limit, keeps the
// rules and their Version. GitHub gives each token its own ETag for the same rules, so the validator
// is kept with the token's installation (TokenScope): another installation reads the rules whole,
// and so does the first read after the installation's token is renewed, which GitHub answers 200
// for the old token's ETag. A read that fails returns its error and no rules; it never answers with
// the rules of an earlier read.
type BranchRulesReader struct {
	github *githubapp.Client
	clock  clock.Clock
	mu     sync.Mutex
	cache  map[branchRulesKey]branchRulesAnswer
}

type branchRulesKey struct{ repo, branch string }

type branchRulesAnswer struct {
	scope, etag string
	rules       mergewindow.GitHubReadinessRules
}

// NewBranchRulesReader builds a reader of github's branch rules whose page retries wait on clk, the
// real clock where clk is nil.
func NewBranchRulesReader(github *githubapp.Client, clk clock.Clock) *BranchRulesReader {
	if clk == nil {
		clk = clock.Real()
	}
	return &BranchRulesReader{github: github, clock: clk}
}

// ReadBranchRules reads the rules GitHub applies to branch of repo (owner/name) now.
func (r *BranchRulesReader) ReadBranchRules(ctx context.Context, repo, branch string) (mergewindow.GitHubReadinessRules, error) {
	setting, err := settingRepo(repo)
	if err != nil {
		return mergewindow.GitHubReadinessRules{}, err
	}
	return r.read(ctx, setting, branch, r.clock)
}

func (r *BranchRulesReader) read(ctx context.Context, repo windowRepo, branch string, clk clock.Clock) (mergewindow.GitHubReadinessRules, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return mergewindow.GitHubReadinessRules{}, err
	}
	scope := r.github.TokenScope(token)
	key := branchRulesKey{repo.full, branch}
	r.mu.Lock()
	cached, held := r.cache[key]
	r.mu.Unlock()
	if !held || scope == "" || scope != cached.scope {
		cached = branchRulesAnswer{}
	}
	result, err := r.github.BranchRuleChecks(ctx, token, repo.owner, repo.name, branch, windowRulePages, cached.etag, pageRetry(clk), func() {
		r.forget(key)
	})
	if err != nil && cached.etag != "" {
		return cached.rules, nil
	}
	if err != nil {
		return mergewindow.GitHubReadinessRules{}, err
	}
	if result.NotModified {
		return cached.rules, nil
	}
	rules := mergewindow.GitHubReadinessRules{Ref: branch, Required: result.Required, Reviews: mergewindow.ReviewRules(result.Reviews),
		Checks: mergewindow.BranchRules{Read: true, CheckApps: result.CheckApps, MergeQueue: result.MergeQueue,
			MergeMethods: result.MergeMethods, Version: result.Version}}
	if scope == "" || result.ETag == "" {
		r.forget(key)
		return rules, nil
	}
	r.mu.Lock()
	if r.cache == nil {
		r.cache = make(map[branchRulesKey]branchRulesAnswer)
	}
	r.cache[key] = branchRulesAnswer{scope: scope, etag: result.ETag, rules: rules}
	r.mu.Unlock()
	return rules, nil
}

func (r *BranchRulesReader) forget(key branchRulesKey) {
	r.mu.Lock()
	delete(r.cache, key)
	r.mu.Unlock()
}
