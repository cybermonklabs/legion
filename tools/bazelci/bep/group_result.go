package bep

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// GroupResult records the part of bazel-shards run that build events cannot report.
// Each kept invocation has result.json after Bundle has completed or failed.
type GroupResult struct {
	ExitCode int  `json:"exit_code"`
	BundleOK bool `json:"bundle_ok"`
}

// WriteGroupResult keeps Bazel's actual exit code and collection outcome beside its native logs.
func WriteGroupResult(dir string, result GroupResult) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "result.json"), append(data, '\n'), 0o644)
}

// ReadGroupResult reads a kept result.json; an absent or unreadable record is an error.
func ReadGroupResult(dir string) (GroupResult, error) {
	var result GroupResult
	data, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(data, &result)
	return result, err
}
