package configurations

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// StepLimit is the time GitHub gives the bazel-test step of unit in the job of the workflow file:
// the step's timeout-minutes, or the job's where the step sets none, or GitHub's default of 360
// minutes where neither does.
func StepLimit(workflowPath, job, unit string) (time.Duration, error) {
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		return 0, err
	}
	var workflow struct {
		Jobs map[string]struct {
			Timeout yaml.Node `yaml:"timeout-minutes"`
			Steps   []struct {
				Uses    string    `yaml:"uses"`
				Timeout yaml.Node `yaml:"timeout-minutes"`
				With    struct {
					Unit string `yaml:"unit"`
				} `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		return 0, fmt.Errorf("%s: %w", workflowPath, err)
	}
	j, ok := workflow.Jobs[job]
	if !ok {
		return 0, fmt.Errorf("%s holds no job %q", workflowPath, job)
	}
	minutes := func(n yaml.Node) (int, bool, error) {
		if n.Kind == 0 {
			return 0, false, nil
		}
		value, err := strconv.Atoi(n.Value)
		if err != nil || n.Tag != "!!int" || value < 1 {
			return 0, false, fmt.Errorf("%s: job %s: timeout-minutes %q is no literal count of minutes", workflowPath, job, n.Value)
		}
		return value, true, nil
	}
	limit, set, err := minutes(j.Timeout)
	if err != nil {
		return 0, err
	}
	if !set {
		limit = 360
	}
	for _, step := range j.Steps {
		if step.Uses != testAction || step.With.Unit != unit {
			continue
		}
		if own, set, err := minutes(step.Timeout); err != nil {
			return 0, err
		} else if set {
			limit = min(limit, own)
		}
	}
	return time.Duration(limit) * time.Minute, nil
}
