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
	if value := payload.Inputs["download-retry"]; (value == true || value == "true") && payload.Inputs["download-retry-scope"] == "omp-payload" {
		if deep || only != "" || payload.Inputs["every-job"] == true || payload.Inputs["every-job"] == "true" {
			return "", false, fmt.Errorf("omp-payload runs alone, without every-job, two-builds-previous or formal-models-deep")
		}
		// This proof has no configured caller: keep every ordinary entry unselected and
		// record the explicit scope in the immutable plan.
		only = "omp-payload"
	}
	return only, deep, nil
}
