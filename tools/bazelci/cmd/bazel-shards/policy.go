package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// runPolicy changes only membership. A requested target keeps its configuration's flags,
// tagged filter and environment in every event.
type runPolicy struct {
	// pullRequest holds back every pattern set of a source the configuration file's
	// held_back_suites names. No label enables one.
	pullRequest bool
	// sources are the only source jobs whose pattern sets the run plans; nil plans every source.
	sources []string
}

// readRunPolicy reads only the explicitly named event. Base and previous-build values still
// come from their own flags, never from the payload or the GitHub environment. A pull request's
// labels select nothing: lane:, full-ci and large-pr hold back exactly what no label does.
func readRunPolicy(name, path string) (runPolicy, error) {
	switch name {
	case "", "merge_group", "schedule", "workflow_dispatch":
		return runPolicy{}, nil
	case "pull_request":
		if _, err := readPullRequestEvent(name, path); err != nil {
			return runPolicy{}, err
		}
		return runPolicy{pullRequest: true}, nil
	case "pull_request_review":
	default:
		return runPolicy{}, fmt.Errorf("unsupported run policy event %q", name)
	}
	event, err := readPullRequestEvent(name, path)
	if err != nil {
		return runPolicy{}, err
	}
	large := false
	for _, label := range event.PullRequest.Labels {
		large = large || strings.EqualFold(label.Name, "large-pr")
	}
	// Match large-pr-lanes.yaml's existing trust gate, including installed review Apps.
	review := event.Review
	trusted := strings.EqualFold(review.User.Type, "Bot") ||
		strings.EqualFold(review.Association, "OWNER") ||
		strings.EqualFold(review.Association, "MEMBER") ||
		strings.EqualFold(review.Association, "COLLABORATOR")
	if !strings.EqualFold(review.State, "approved") || event.PullRequest.Draft || !large || !trusted {
		return runPolicy{}, fmt.Errorf("pull_request_review is not a trusted approval of a non-draft large-pr")
	}
	return runPolicy{}, nil
}

// pullRequestEvent is what the policy reads of a pull_request or pull_request_review payload.
type pullRequestEvent struct {
	PullRequest *struct {
		Draft  bool `json:"draft"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	} `json:"pull_request"`
	Review struct {
		State       string `json:"state"`
		Association string `json:"author_association"`
		User        struct {
			Type string `json:"type"`
		} `json:"user"`
	} `json:"review"`
}

// readPullRequestEvent reads the payload at path, which must carry a pull request.
func readPullRequestEvent(name, path string) (*pullRequestEvent, error) {
	raw, err := os.ReadFile(fromWorkingDirectory(path))
	if err != nil {
		return nil, fmt.Errorf("%s event: %w", name, err)
	}
	var event pullRequestEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return nil, fmt.Errorf("%s event: %w", name, err)
	}
	if event.PullRequest == nil {
		return nil, fmt.Errorf("%s event has no pull_request", name)
	}
	return &event, nil
}

// releaseSources are the source jobs the release comparison plans.
var releaseSources = []string{"dispatch-two-builds", "lint"}

// runMode is what selects a run's work beside its event's payload: on a workflow_dispatch, the
// normalized mode the changes job's admission (.github/scripts/ci-request.sh) or replacement
// selector (.github/scripts/ci-replacement.sh) published, which is all, request, release,
// replacement, deep or refused, and the job it names, which is a source job in a request and the
// lost unit in a replacement.
type runMode struct {
	dispatch bool
	mode     string
	job      string
}

// readRunMode checks the dispatch flags against the event, before any query: --dispatch-mode is
// required on a workflow_dispatch and refused on any other event or none, so a local plan reads
// no GitHub variable; --requested-job is required by a request and a replacement and refused
// beside all and release; the release comparison requires --two-builds-previous, which a request
// and a replacement refuse; --replaces-plan is the replaced run's plan, which a replacement of
// every unit but changes requires and every other run refuses.
func readRunMode(event, mode, job, replaces, previous string) (runMode, error) {
	if event != "workflow_dispatch" {
		if mode != "" || job != "" || replaces != "" {
			return runMode{}, fmt.Errorf("--dispatch-mode, --requested-job and --replaces-plan describe a workflow_dispatch, and the event is %q", event)
		}
		return runMode{}, nil
	}
	if replaces != "" && mode != "replacement" {
		return runMode{}, fmt.Errorf("--replaces-plan is a replacement's, and the dispatch's mode is %q", mode)
	}
	switch mode {
	case "all", "release":
		if job != "" {
			return runMode{}, fmt.Errorf("a dispatch of %s names no job, and --requested-job is %q", mode, job)
		}
		if mode == "release" && previous == "" {
			return runMode{}, fmt.Errorf("the release comparison takes the previous build as --two-builds-previous")
		}
	case "request":
		if job == "" {
			return runMode{}, fmt.Errorf("a request takes its source job as --requested-job")
		}
		if previous != "" {
			return runMode{}, fmt.Errorf("a request of %s takes no --two-builds-previous: the release comparison names no job", job)
		}
	case "replacement":
		if !replacementUnit(job) {
			return runMode{}, fmt.Errorf("a replacement takes its lost unit as --requested-job: shard:<entry>, browser:<entry>, lint:<entry>, browser-report, priority-conflicts or changes, not %q", job)
		}
		if job == "changes" && replaces != "" {
			return runMode{}, fmt.Errorf("a replacement of changes plans the whole run again, and takes no --replaces-plan")
		}
		if job != "changes" && replaces == "" {
			return runMode{}, fmt.Errorf("a replacement of %s takes the replaced run's plan as --replaces-plan", job)
		}
		if previous != "" {
			return runMode{}, fmt.Errorf("a replacement takes no --two-builds-previous: it replays the replaced run's")
		}
	case "deep", "refused":
	default:
		return runMode{}, fmt.Errorf("a workflow_dispatch takes --dispatch-mode all, request, release, replacement, deep or refused, not %q", mode)
	}
	return runMode{dispatch: true, mode: mode, job: job}, nil
}

// replacementUnit says whether unit names a unit a replacement replays: an entry of a matrix as
// <job>:<entry>, the job browser-report or priority-conflicts, or changes.
func replacementUnit(unit string) bool {
	switch unit {
	case "browser-report", "priority-conflicts", "changes":
		return true
	}
	job, name, ok := strings.Cut(unit, ":")
	return ok && jobs[job] && name != ""
}

// policy is the run policy of a dispatch of this mode over its event's: a request plans only its
// source job's pattern sets, the release comparison only those of dispatch-two-builds and lint,
// and every other mode the event's policy.
func (r runMode) policy(event runPolicy) runPolicy {
	switch {
	case r.dispatch && r.mode == "request":
		event.sources = []string{r.job}
	case r.dispatch && r.mode == "release":
		event.sources = releaseSources
	}
	return event
}
