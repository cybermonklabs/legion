package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// workerImageSet is the pattern set of the worker image's targets, //packages/daemon:worker_image
// and //.github/ci/jobs:worker-image_steps, which the configuration x86-64-worker-image holds. No
// plan of a pull request requests it: not a pull_request, whatever its labels, and not a trusted
// pull_request_review approval, which requests every held-back suite. It is no held-back suite,
// and no label adds it to such a plan. A merge group, a schedule, a dispatch of main and a local
// plan request it, and so does a request of its source job, worker-image, at a pull request's
// head too.
const workerImageSet = "worker-image/worker-image"

// runPolicy changes only membership. A requested target keeps its configuration's flags,
// tagged filter and environment in every event.
type runPolicy struct {
	// pullRequest is a pull_request or a trusted pull_request_review approval: the plan leaves
	// out workerImageSet.
	pullRequest bool
	// holdBack is a pull_request alone: the plan also leaves out every pattern set of a source the
	// configuration file's held_back_suites names. No label enables one.
	holdBack bool
	// formalModelsDeep is a workflow_dispatch whose input formal-models-deep is true: the run
	// runs the formal models alone at the depth deep (ci.yaml's formal-models-deep job), so it
	// requests no target.
	formalModelsDeep bool
	// sources are the only source jobs whose pattern sets the run plans; nil plans every source.
	sources []string
}

// readRunPolicy reads only the explicitly named event. Base and previous-build values still
// come from their own flags, never from the payload or the GitHub environment. A pull request's
// labels select nothing: lane:, full-ci and large-pr hold back exactly what no label does.
func readRunPolicy(name, path string) (runPolicy, error) {
	switch name {
	case "", "merge_group", "schedule":
		return runPolicy{}, nil
	case "workflow_dispatch":
		return readDispatchPolicy(path)
	case "pull_request", "pull_request_review":
	default:
		return runPolicy{}, fmt.Errorf("unsupported run policy event %q", name)
	}
	event, err := readPullRequestEvent(name, path)
	if err != nil {
		return runPolicy{}, err
	}
	if name == "pull_request" {
		return runPolicy{pullRequest: true, holdBack: true}, nil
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
	// A trusted approval requests every held-back suite, and still not the worker image.
	return runPolicy{pullRequest: true}, nil
}

// readDispatchPolicy reads a workflow_dispatch payload's input formal-models-deep, a boolean that
// GitHub writes as a JSON boolean or as the string "true" or "false". A dispatch whose payload is
// not named requests every target, as a local plan does.
func readDispatchPolicy(path string) (runPolicy, error) {
	if path == "" {
		return runPolicy{}, nil
	}
	var event struct {
		Inputs map[string]json.RawMessage `json:"inputs"`
	}
	raw, err := os.ReadFile(fromWorkingDirectory(path))
	if err != nil {
		return runPolicy{}, fmt.Errorf("workflow_dispatch event: %w", err)
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return runPolicy{}, fmt.Errorf("workflow_dispatch event: %w", err)
	}
	deep, ok := event.Inputs["formal-models-deep"]
	if !ok {
		return runPolicy{}, nil
	}
	switch string(deep) {
	case `true`, `"true"`:
		return runPolicy{formalModelsDeep: true}, nil
	case `false`, `"false"`, `null`:
		return runPolicy{}, nil
	}
	return runPolicy{}, fmt.Errorf("workflow_dispatch event: input formal-models-deep is %s, not a boolean", deep)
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
// replacement, deep or refused, and the job it names: the source job in a request or an off-main
// deep request, no job on main's deep dispatch, and the lost unit in a replacement. Off a
// workflow_dispatch both are empty, and on one the mode never is.
type runMode struct {
	mode string
	job  string
}

// replays says whether the run is a replacement of a unit but changes, which replays the replaced
// run's plan (--replaces-plan) for its unit; a replacement of changes plans the whole run again.
func (r runMode) replays() bool {
	return r.mode == "replacement" && r.job != "changes"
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
	if err := checkDispatchMode(mode, job); err != nil {
		return runMode{}, err
	}
	switch mode {
	case "release":
		if previous == "" {
			return runMode{}, fmt.Errorf("the release comparison takes the previous build as --two-builds-previous")
		}
	case "request":
		if previous != "" {
			return runMode{}, fmt.Errorf("a request of %s takes no --two-builds-previous: the release comparison names no job", job)
		}
	case "replacement":
		if job == "changes" && replaces != "" {
			return runMode{}, fmt.Errorf("a replacement of changes plans the whole run again, and takes no --replaces-plan")
		}
		if job != "changes" && replaces == "" {
			return runMode{}, fmt.Errorf("a replacement of %s takes the replaced run's plan as --replaces-plan", job)
		}
		if previous != "" {
			return runMode{}, fmt.Errorf("a replacement takes no --two-builds-previous: it replays the replaced run's")
		}
	}
	return runMode{mode: mode, job: job}, nil
}

// checkDispatchMode checks a workflow_dispatch's mode and the job it names, as plan and
// report-skips both read them: all and release name no job, a request names its source job, a
// replacement its lost unit (replacementUnit), and deep and refused are taken with or without a
// job; any other mode is refused. Each reader then checks its own flags against the mode.
func checkDispatchMode(mode, job string) error {
	switch mode {
	case "all", "release":
		if job != "" {
			return fmt.Errorf("a dispatch of %s names no job, and --requested-job is %q", mode, job)
		}
	case "request":
		if job == "" {
			return fmt.Errorf("a request takes its source job as --requested-job")
		}
	case "replacement":
		if !replacementUnit(job) {
			return fmt.Errorf("a replacement takes its lost unit as --requested-job: shard:<entry>, browser:<entry>, lint:<entry>, browser-report, priority-conflicts or changes, not %q", job)
		}
	case "deep", "refused":
	default:
		return fmt.Errorf("a workflow_dispatch takes --dispatch-mode all, request, release, replacement, deep or refused, not %q", mode)
	}
	return nil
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
	switch r.mode {
	case "request":
		event.sources = []string{r.job}
	case "release":
		event.sources = releaseSources
	}
	return event
}
