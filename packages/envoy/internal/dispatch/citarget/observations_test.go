package citarget

import "testing"

func TestIsFailureStatus(t *testing.T) {
	t.Parallel()
	// Bazel's TestStatus enum: https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/buildeventstream/proto/build_event_stream.proto#L689-L699
	for _, row := range []struct {
		status string
		want   bool
	}{
		{"NO_STATUS", false},
		{"PASSED", false},
		{"FLAKY", false},
		{"TIMEOUT", true},
		{"FAILED", true},
		{"INCOMPLETE", true},
		{"REMOTE_FAILURE", true},
		{"FAILED_TO_BUILD", true},
		{"TOOL_HALTED_BEFORE_TESTING", true},
		{"", false},
		{"UNRECOGNIZED", false},
	} {
		if got := IsFailureStatus(row.status); got != row.want {
			t.Errorf("IsFailureStatus(%q) = %t, want %t", row.status, got, row.want)
		}
	}
}
