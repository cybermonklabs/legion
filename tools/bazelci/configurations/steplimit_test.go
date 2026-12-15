package configurations

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStepLimitIsTheBazelTestStepsOwnOrItsJobs(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "w.yaml")
	workflow := `jobs:
  go:
    timeout-minutes: 89
    steps:
      - uses: ./.github/actions/bazel-test
        timeout-minutes: 8
        with:
          unit: merge-order
      - uses: ./.github/actions/bazel-test
        with:
          unit: race
  plain:
    steps:
      - uses: ./.github/actions/bazel-test
        with:
          unit: u
`
	if err := os.WriteFile(path, []byte(workflow), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		job, unit string
		want      time.Duration
	}{
		{"go", "merge-order", 8 * time.Minute},
		{"go", "race", 89 * time.Minute},
		{"plain", "u", 360 * time.Minute},
	} {
		if got, err := StepLimit(path, c.job, c.unit); err != nil || got != c.want {
			t.Errorf("%s/%s: %v, %v; want %v", c.job, c.unit, got, err, c.want)
		}
	}
	if _, err := StepLimit(path, "gone", "u"); err == nil {
		t.Error("a job the workflow does not hold: no error")
	}
}
