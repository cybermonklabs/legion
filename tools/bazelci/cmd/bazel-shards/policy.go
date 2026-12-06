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
	pullRequest bool
	lanes       map[string]bool
}

// readRunPolicy reads only the explicitly named event. Base and previous-build values still
// come from their own flags, never from the payload or the GitHub environment.
func readRunPolicy(name, path string) (runPolicy, error) {
	switch name {
	case "", "merge_group", "schedule", "workflow_dispatch":
		return runPolicy{}, nil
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
	policy := runPolicy{pullRequest: true, lanes: map[string]bool{}}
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
	return runPolicy{}, nil
}
