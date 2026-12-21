package verification

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type RepoEntry struct {
	Repo, Project string
}

type RepoEntries []RepoEntry

func (r RepoEntries) Project(repo string) (string, bool) {
	for _, entry := range r {
		if strings.EqualFold(entry.Repo, repo) {
			return entry.Project, true
		}
	}
	return "", false
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func ParseRepoEntries(raw string, windowRepos []string) (RepoEntries, error) {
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
		if !slices.ContainsFunc(windowRepos, func(r string) bool { return strings.EqualFold(r, repo) }) {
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
