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
