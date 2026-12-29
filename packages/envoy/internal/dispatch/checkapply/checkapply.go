package checkapply

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type branchSet interface {
	Matches(repo, branch string) bool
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

type Doc struct {
	checks []check
	named  branchSet
}

func DocOf(checks []Check) Doc {
	doc := Doc{checks: make([]check, 0, len(checks))}
	var named []string
	for _, input := range checks {
		repo, valid := RepoScope(input.CIRepo)
		doc.checks = append(doc.checks, check{
			id:          input.ID,
			when:        input.When,
			repo:        repo,
			valid:       valid,
			hasBranches: len(input.Branches) != 0,
			branches:    docs.CheckBranchScope(input.Branches),
		})
		for _, entry := range input.Branches {
			if !valid || repo == "" {
				named = append(named, entry)
				continue
			}
			entryRepo, _, qualified := strings.Cut(entry, ":")
			if !qualified {
				named = append(named, repo+":"+entry)
			} else if strings.EqualFold(entryRepo, repo) {
				named = append(named, entry)
			}
		}
	}
	doc.named = docs.CheckBranchScope(named)
	return doc
}

// ChecksForPR's headRepo and headBranch are red stubs for the readers' tests (INFRA-3663): today a
// check reads only repo and branch.
func ChecksForPR(doc Doc, repo, _, branch, _ string) []string {
	var applicable []string
	for _, c := range doc.checks {
		if c.when != docs.CheckWhenBeforeMerge {
			continue
		}
		if !c.valid {
			applicable = append(applicable, c.id)
			continue
		}
		if c.repo != "" && !strings.EqualFold(c.repo, repo) {
			continue
		}
		if c.hasBranches {
			if c.branches.Matches(repo, branch) {
				applicable = append(applicable, c.id)
			}
		} else {
			if !doc.named.Matches(repo, branch) {
				applicable = append(applicable, c.id)
			}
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
