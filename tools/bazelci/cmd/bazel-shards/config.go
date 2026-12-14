package main

import (
	"encoding/json"
	"fmt"
	"os"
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
	if depth, ok := payload.Inputs["lean-cores-depth"]; ok {
		switch depth {
		case "ci", "deep":
			if only != "" {
				return "", false, fmt.Errorf("lean-cores-depth and two-builds-previous are exclusive")
			}
			only = "lean-cores"
		case "", nil:
		default:
			return "", false, fmt.Errorf("lean-cores-depth must be empty, ci or deep")
		}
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
		return "", false, fmt.Errorf("formal-models-deep runs alone, without two-builds-previous or lean-cores-depth")
	}
	return only, deep, nil
}
