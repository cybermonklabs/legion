// Package verification holds the setting of the repositories where Dispatch writes its own
// verification check, Dispatch verification (spec R23).
package verification

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// RepoEntry binds a repository to the Dispatch project that owns its pull requests no issue owns.
type RepoEntry struct {
	Repo, Project string
}

// RepoEntries holds the repositories where Dispatch writes its verification check, in input order.
// Nil, from a blank setting, is no repository: the writer writes no check anywhere.
type RepoEntries []RepoEntry

// Project returns the configured project for repo, ignoring the case of the repository name.
func (r RepoEntries) Project(repo string) (string, bool) {
	for _, entry := range r {
		if strings.EqualFold(entry.Repo, repo) {
			return entry.Project, true
		}
	}
	return "", false
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// ParseRepoEntries reads DISPATCH_VERIFICATION_REPOS, comma-separated owner/name=PROJECT entries.
// It trims both parts and lower-cases repository names. Each entry needs a valid GitHub repository
// that windowRepos holds (matched without case) and a valid Dispatch project key, even where the
// repository already appeared. It keeps the first entry of each repository, in input order. A
// blank setting returns no entries; an empty or invalid entry in a nonblank setting is an error.
func ParseRepoEntries(raw string, windowRepos []string) (RepoEntries, error) {
	return parseRepoEntries(raw, func(repo string) bool {
		return slices.ContainsFunc(windowRepos, func(r string) bool { return strings.EqualFold(r, repo) })
	})
}

// CheckRepoEntries refuses raw where ParseRepoEntries refuses it whatever the window's repository
// list: an empty entry, one with no PROJECT, an invalid repository name or an invalid project key.
// It reads no repository list, for a caller whose list was itself refused.
func CheckRepoEntries(raw string) error {
	_, err := parseRepoEntries(raw, nil)
	return err
}

// parseRepoEntries is ParseRepoEntries, with inWindow, where it is not nil, the rule an entry's
// repository keeps.
func parseRepoEntries(raw string, inWindow func(repo string) bool) (RepoEntries, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var entries RepoEntries
	seen := make(map[string]bool)
	for value := range strings.SplitSeq(raw, ",") {
		entry := strings.TrimSpace(value)
		repo, project, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("entry %q must be owner/name=PROJECT", entry)
		}
		repo = strings.ToLower(strings.TrimSpace(repo))
		if err := conflicts.CheckRepo(repo); err != nil {
			return nil, fmt.Errorf("entry %q: repository %q: %w", entry, repo, err)
		}
		if inWindow != nil && !inWindow(repo) {
			return nil, fmt.Errorf("entry %q: repository %q is not in DISPATCH_MERGE_WINDOW_REPOS", entry, repo)
		}
		project = strings.TrimSpace(project)
		if !projectKey.MatchString(project) {
			return nil, fmt.Errorf("entry %q: %q is not a Dispatch project key", entry, project)
		}
		if !seen[repo] {
			seen[repo] = true
			entries = append(entries, RepoEntry{Repo: repo, Project: project})
		}
	}
	return entries, nil
}
