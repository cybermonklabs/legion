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
// so no lane enables it. A merge group, a schedule, a dispatch and a local plan request it.
const workerImageSet = "worker-image/worker-image"

// runPolicy changes only membership. A requested target keeps its configuration's flags,
// tagged filter and environment in every event.
type runPolicy struct {
	// pullRequest is a pull_request or a trusted pull_request_review approval: the plan leaves
	// out workerImageSet.
	pullRequest bool
	// holdBack is a pull_request alone: the plan also leaves out each held-back suite's pattern
	// sets, except the sets of each suite whose lane is in lanes.
	holdBack bool
	lanes    map[string]bool
	// formalModelsDeep is a workflow_dispatch whose input formal-models-deep is true: the run
	// runs the formal models alone at the depth deep (ci.yaml's formal-models-deep job), so it
	// requests no target.
	formalModelsDeep bool
}

// readRunPolicy reads only the explicitly named event. Base and previous-build values still
// come from their own flags, never from the payload or the GitHub environment.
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
	var event struct {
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
	raw, err := os.ReadFile(fromWorkingDirectory(path))
	if err != nil {
		return runPolicy{}, fmt.Errorf("%s event: %w", name, err)
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return runPolicy{}, fmt.Errorf("%s event: %w", name, err)
	}
	if event.PullRequest == nil {
		return runPolicy{}, fmt.Errorf("%s event has no pull_request", name)
	}
	large := false
	policy := runPolicy{pullRequest: true, holdBack: true, lanes: map[string]bool{}}
	for _, label := range event.PullRequest.Labels {
		label := strings.ToLower(label.Name)
		large = large || label == "large-pr"
		if lane, ok := strings.CutPrefix(label, "lane:"); ok {
			policy.lanes[lane] = true
		}
	}
	if name == "pull_request" {
		return policy, nil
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
