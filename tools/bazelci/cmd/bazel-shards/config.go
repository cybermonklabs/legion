package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// eventScope keeps the release-comparison (two-builds-previous) and deep-model
// (formal-models-deep) dispatch modes. The router removes inputs from the owner's merge-train
// payload, so that dispatch needs no input and plans the full eligible population as a merge
// group does. The router's scope step narrows other dispatches off main to their named job
// through --jobs. No event is forged to obtain a broader plan.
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
	return only, deep, nil
}
