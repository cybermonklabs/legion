package mergebot

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchsettings"
)

// The testers of a staging. A staging keeps the tester that started it, so a restart of the
// staging tests the same commit under that tester, and a change of tester affects only the next
// staging (spec R3, "The life of a group", step 2).
const (
	TesterGitHub = "github"
	TesterBuild  = "build"
)

// GroupTester tests a staging commit and advances the staging when it has a result.
type GroupTester interface {
	Kind() string
	step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error)
}

// ParseNewStagingTesters reads the setting that names the tester of each new staging, raw: one
// tester, github or build, for every repository, blank being github; or comma-separated
// `owner/name=<tester>` entries, each owner/name trimmed and lowercased as ParseModes reads it, one
// of repos and named once, and each tester github or build. With entries, a repository they do
// not name takes github. all is the tester of each repository byRepo does not name.
func ParseNewStagingTesters(raw string, repos []string) (all string, byRepo map[string]string, err error) {
	return parseNewStagingTesters(raw, repos, true)
}

// CheckNewStagingTesters reads raw as ParseNewStagingTesters does, withholding only repository
// membership.
func CheckNewStagingTesters(raw string) (all string, byRepo map[string]string, err error) {
	return parseNewStagingTesters(raw, nil, false)
}

func parseNewStagingTesters(raw string, repos []string, listed bool) (string, map[string]string, error) {
	raw = strings.TrimSpace(raw)
	switch raw {
	case "", TesterGitHub:
		return TesterGitHub, nil, nil
	case TesterBuild:
		return TesterBuild, nil, nil
	}
	if !strings.Contains(raw, "=") {
		return "", nil, fmt.Errorf("%q is neither github nor build, nor owner/name=<tester> entries", raw)
	}
	byRepo := map[string]string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return "", nil, fmt.Errorf("entry %q: want owner/name=<tester>", entry)
		}
		repo, tester := strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		switch {
		case tester != TesterGitHub && tester != TesterBuild:
			return "", nil, fmt.Errorf("entry %q: the tester must be github or build", entry)
		case !listed && dispatchsettings.CheckRepo(repo) != nil:
			return "", nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return "", nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := byRepo[repo]; named {
			return "", nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		byRepo[repo] = tester
	}
	return TesterGitHub, byRepo, nil
}

// NamesBuild reports whether a tester setting read by ParseNewStagingTesters gives build to any
// repository.
func NamesBuild(all string, byRepo map[string]string) bool {
	if all == TesterBuild {
		return true
	}
	for _, tester := range byRepo {
		if tester == TesterBuild {
			return true
		}
	}
	return false
}

// newStagingTester is the tester of repo's next new staging: its entry of NewStagingTesters, else
// NewStagingTester.
func (b *Bot) newStagingTester(repo string) (string, error) {
	tester := b.NewStagingTester
	if named, ok := b.NewStagingTesters[repo]; ok {
		tester = named
	}
	switch tester {
	case TesterBuild:
		if b.BuildTester == nil {
			return "", errBuildTesterMissing
		}
		return TesterBuild, nil
	case "", TesterGitHub:
		return TesterGitHub, nil
	}
	return "", fmt.Errorf("dispatch: merge bot: no tester %q", tester)
}

func (b *Bot) testerOf(s Staging) GroupTester {
	if s.Tester != TesterBuild {
		return githubGroupTester{}
	}
	if b.BuildTester == nil {
		return missingBuildTester{}
	}
	return b.BuildTester
}

type missingBuildTester struct{}

func (missingBuildTester) Kind() string { return TesterBuild }
func (missingBuildTester) step(context.Context, *Bot, Staging, StagingPush, time.Time, *causeCache) (bool, error) {
	return false, errBuildTesterMissing
}

type githubGroupTester struct{}

func (githubGroupTester) Kind() string { return TesterGitHub }
