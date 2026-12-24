package delivery

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type TimeWindow struct {
	Start, End time.Time
}

func (w TimeWindow) Contains(t time.Time) bool {
	return !t.Before(w.Start) && t.Before(w.End)
}

type RawPullRequest struct {
	Repo     string
	Number   int
	Title    string
	Author   string
	Labels   []string
	MergedAt time.Time
}

var fixTitle = regexp.MustCompile(`(?i)^(fix|revert|hotfix)\b`)

var revertTitle = regexp.MustCompile(`(?i)^revert\b`)

// IsPopulationPR reports whether pr belongs to LEGION-294's population: pr.Repo is not one of
// settings.ExcludedRepos, pr.Author is one of settings.PopulationAuthors (exact string match --
// the caller is responsible for passing author strings in GitHub's own form, [bot] suffix
// included where GitHub adds one, matching settings.PopulationAuthors entries exactly), and pr is
// not a task PR per IsTaskPR for the configured deploy repo.
func IsPopulationPR(pr RawPullRequest, settings DeliverySettings) (bool, error) {
	for _, excluded := range settings.ExcludedRepos {
		if pr.Repo == excluded {
			return false, nil
		}
	}

	authorInPopulation := false
	for _, author := range settings.PopulationAuthors {
		if pr.Author == author {
			authorInPopulation = true
			break
		}
	}
	if !authorInPopulation {
		return false, nil
	}

	isTask, err := IsTaskPR(pr.Repo, pr.Number, pr.Labels, settings)
	if err != nil {
		return false, err
	}
	return !isTask, nil
}

// errUnclassifiedPullRequest is IsTaskPR's refusal of a pull request of the deploy repository that
// carries neither the task nor the non-task label. Only a label added at GitHub changes it, so the
// intake saves such a merge for the reconcile at once rather than handing it back
// (handBackOrOweDelivery).
var errUnclassifiedPullRequest = errors.New("has neither task nor non-task label")

func IsTaskPR(repo string, number int, labels []string, settings DeliverySettings) (bool, error) {
	if !strings.EqualFold(repo, settings.DeployRepo) {
		return false, nil
	}

	hasTask := false
	hasNonTask := false
	for _, label := range labels {
		switch label {
		case "task":
			hasTask = true
		case "non-task":
			hasNonTask = true
		}
	}

	if hasTask {
		return true, nil
	}
	if hasNonTask {
		return false, nil
	}

	return false, fmt.Errorf("delivery: unclassified pull request %s#%d %w", repo, number, errUnclassifiedPullRequest)
}

func IsRework(title string) bool {
	return fixTitle.MatchString(strings.TrimSpace(title))
}

func RevertKind(title string) string {
	if revertTitle.MatchString(strings.TrimSpace(title)) {
		return "revert"
	}
	return "fix"
}
