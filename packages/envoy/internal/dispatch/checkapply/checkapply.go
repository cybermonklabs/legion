package checkapply

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type branchSet interface {
	Matches(repo, branch string) bool
	MatchesQualified(repo, branch string) bool
}

type Check struct {
	ID, When, CIRepo string
	Branches         []string
}

type check struct {
	id, when, repo string
	valid          bool
	hasBranches    bool
	branches       branchSet
}

// Doc is a document's checks as ChecksForPR reads them. written is each check's entries with its
// ci_repo, which decides whether an entry counts as named at a head (Table B).
type Doc struct {
	checks  []check
	written []check
}

func DocOf(checks []Check) Doc {
	doc := Doc{checks: make([]check, 0, len(checks))}
	for _, input := range checks {
		repo, valid := RepoScope(input.CIRepo)
		c := check{
			id:          input.ID,
			when:        input.When,
			repo:        repo,
			valid:       valid,
			hasBranches: len(input.Branches) != 0,
			branches:    docs.CheckBranchScope(input.Branches),
		}
		doc.checks = append(doc.checks, c)
		if c.hasBranches {
			doc.written = append(doc.written, c)
		}
	}
	return doc
}

// scoped is whether c's ci_repo lets its entries match at a head of repo whose head is headRepo's:
// none, invalid, or naming either repository (refs.NamesEither).
func (c check) scoped(repo, headRepo string) bool {
	return !c.valid || c.repo == "" || refs.NamesEither(repo, headRepo, c.repo)
}

// matches is Table B's rule line for c's entries: an unqualified or repo-qualified entry matches
// branch (the ApplicabilityBranch), and an entry qualified with headRepo, where it is not repo,
// matches headBranch, the real head branch.
func (c check) matches(repo, headRepo, branch, headBranch string) bool {
	if c.branches.Matches(repo, branch) {
		return true
	}
	return headRepo != "" && !strings.EqualFold(headRepo, repo) && c.branches.MatchesQualified(headRepo, headBranch)
}

// ChecksForPR is the checks of doc that apply to a pull request of repo whose head is headRepo's
// on headBranch, branch being its ApplicabilityBranch (Table B): "X applies" and "counts as named"
// are one rule. A check whose ci_repo is invalid applies to every pull request; one whose ci_repo
// names another repository than either applies to none; one with branches applies where an entry
// matches; one with none applies where no entry of a scoped check counts as named.
func ChecksForPR(doc Doc, repo, headRepo, branch, headBranch string) []string {
	named := false
	for _, w := range doc.written {
		if w.scoped(repo, headRepo) && w.matches(repo, headRepo, branch, headBranch) {
			named = true
			break
		}
	}
	var applicable []string
	for _, c := range doc.checks {
		if c.when != docs.CheckWhenBeforeMerge {
			continue
		}
		if !c.valid {
			applicable = append(applicable, c.id)
			continue
		}
		if !c.scoped(repo, headRepo) {
			continue
		}
		if c.hasBranches {
			if c.matches(repo, headRepo, branch, headBranch) {
				applicable = append(applicable, c.id)
			}
		} else if !named {
			applicable = append(applicable, c.id)
		}
	}
	return applicable
}

func RepoScope(ciRepo string) (string, bool) {
	trimmed := strings.TrimSpace(ciRepo)
	if trimmed == "" {
		return "", true
	}
	owner, name, err := refs.SplitGitHubRepo(trimmed)
	if err != nil {
		return strings.ToLower(trimmed), false
	}
	return refs.ExternalRepo(owner, name), true
}
