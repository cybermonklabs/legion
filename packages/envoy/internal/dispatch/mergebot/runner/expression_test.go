package runner

import "testing"

func TestAdmitsEvent(t *testing.T) {
	for _, row := range []struct {
		expr  string
		event string
		want  bool
	}{
		{"github.event_name == 'pull_request' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "push", false},
		{"github.event_name == 'pull_request' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "merge_group", false},
		{"github.event_name != 'workflow_dispatch' && github.event_name != 'push' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "push", false},
		{"github.event_name != 'workflow_dispatch' && github.event_name != 'push' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "merge_group", true},
		{"${{ !cancelled() && (github.event_name == 'schedule' && github.ref == 'refs/heads/main' || inputs.daily-comparison == true) }}", "push", false},
		{"${{ !cancelled() && needs.targets.result == 'success' && (github.event_name != 'workflow_dispatch' || inputs.job == 'test-arm64') }}", "push", true},
		{"((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'", "push", true},
		{"github.event_name == 'workflow_dispatch' && startsWith(github.ref, 'refs/heads/force-march/')", "merge_group", false},
		{"", "push", true},
		{"a expression this reader cannot read <", "push", true},
		{"(inputs.job || 'all') == 'all'", "push", true},
		{"(github.event_name == 'push' && 'group' || 'other') == 'group'", "push", true},
		{"(github.event_name || 'none') == 'push'", "push", true},
		{"(github.event_name == 'merge_group' && 'group' || 'other') == 'group'", "push", false},
		{"github.event_name == 'pull_request", "push", true},
		{"'", "push", true},
		{"false && 'unclosed", "push", true},
	} {
		if got := AdmitsEvent(row.expr, row.event); got != row.want {
			t.Errorf("AdmitsEvent(%q, %s) = %v, want %v", row.expr, row.event, got, row.want)
		}
	}
}

func TestParseWorkflowWaitSteps(t *testing.T) {
	for _, row := range []struct {
		name, steps string
		labels      []string
		wantError   bool
	}{
		{"unnamed wait", "      - wait: free-disk\n", []string{"wait free-disk"}, false},
		{"distinct waits", "      - wait: free-disk\n      - wait: toolchain\n", []string{"wait free-disk", "wait toolchain"}, false},
		{"named wait", "      - name: Wait for disk space\n        wait: free-disk\n", []string{"Wait for disk space"}, false},
		{"wait with id", "      - id: disk-ready\n        wait: free-disk\n", []string{"wait free-disk #disk-ready"}, false},
		{"duplicate waits", "      - wait: free-disk\n      - wait: free-disk\n", nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			workflow, err := ParseWorkflow([]byte("jobs:\n  ci:\n    steps:\n" + row.steps))
			if (err != nil) != row.wantError {
				t.Fatalf("ParseWorkflow error = %v, want error %v", err, row.wantError)
			}
			if row.wantError {
				return
			}
			job := workflow.Job("ci")
			if job == nil || len(job.Steps) != len(row.labels) {
				t.Fatalf("parsed job %+v, want %d steps", job, len(row.labels))
			}
			for i, label := range row.labels {
				if job.Steps[i].Label != label {
					t.Errorf("step %d label = %q, want %q", i+1, job.Steps[i].Label, label)
				}
			}
		})
	}
}
