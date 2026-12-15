package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// eventScope preserves existing specialized dispatches. A train is an ordinary
// workflow_dispatch and therefore has the full population unless its real inputs request one
// of these existing single-purpose modes. No event is forged to obtain a broader plan.
func eventScope(event, path string) (only string, deep bool, err error) {
	if event != "workflow_dispatch" {
		return "", false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	var payload struct {
		Inputs map[string]any `json:"inputs"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", false, err
	}
	if labels, ok := payload.Inputs["as-pull-request-labels"]; ok && fmt.Sprint(labels) != "" {
		return "", false, fmt.Errorf("label-based dispatch admission is retired")
	}
	if previous, ok := payload.Inputs["two-builds-previous"]; ok && fmt.Sprint(previous) != "" {
		only = "dispatch-two-builds"
	}
	if value, ok := payload.Inputs["formal-models-deep"]; ok {
		switch value {
		case true, "true":
			deep = true
		case false, "false", "":
		default:
			return "", false, fmt.Errorf("formal-models-deep must be boolean")
		}
	}
	if deep && only != "" {
		return "", false, fmt.Errorf("formal-models-deep and two-builds-previous are exclusive")
	}
	// flake-drill runs the flake drill's configuration alone (docs/testing/the-flaky-test-record.md).
	if value, ok := payload.Inputs["flake-drill"]; ok {
		switch value {
		case "", "none":
		case "run", "break":
			if deep || only != "" {
				return "", false, fmt.Errorf("flake-drill runs alone, without formal-models-deep or two-builds-previous")
			}
			only = "flake-drill"
		default:
			return "", false, fmt.Errorf("flake-drill must be none, run or break")
		}
	}
	return only, deep, nil
}

// evidenceRun says the run takes the catalog's evidence attempt: a merge-group run, the merge bot's
// staging dispatch (its merge-bot-staging input true, which ci.yaml declares once the bot's staging
// lands), a dispatch of a branch under one of branches (the merge train's), or the flake drill's
// dispatch, which exercises the attempt as those runs take it.
func evidenceRun(event, path string, branches []string) (bool, error) {
	switch event {
	case "merge_group":
		return true, nil
	case "workflow_dispatch":
	default:
		return false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var payload struct {
		Ref    string         `json:"ref"`
		Inputs map[string]any `json:"inputs"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false, err
	}
	if value := payload.Inputs["merge-bot-staging"]; value == true || value == "true" {
		return true, nil
	}
	if value := payload.Inputs["flake-drill"]; value == "run" || value == "break" {
		return true, nil
	}
	branch, ok := strings.CutPrefix(payload.Ref, "refs/heads/")
	if !ok {
		return false, nil
	}
	for _, prefix := range branches {
		if strings.HasPrefix(branch, prefix) {
			return true, nil
		}
	}
	return false, nil
}
