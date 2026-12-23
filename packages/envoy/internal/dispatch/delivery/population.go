package delivery

import (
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

func IsPopulationPR(pr RawPullRequest, settings DeliverySettings, window TimeWindow) (bool, error) {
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

	if !window.Contains(pr.MergedAt) {
		return false, nil
	}

	isTask, err := IsTaskPR(pr.Repo, pr.Number, pr.Labels, settings)
	if err != nil {
		return false, err
	}
	return !isTask, nil
}

func IsTaskPR(repo string, number int, labels []string, settings DeliverySettings) (bool, error) {
	if repo != settings.DeployRepo {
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

	return false, fmt.Errorf("delivery: unclassified pull request %s#%d has neither task nor non-task label", repo, number)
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
