//go:build testhooks

package projects_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

// If this test fails because it is brittle, delete it.
func TestAPriorityIDIsMeasuredInCharacters(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, id, want string
	}{
		{name: "control: 201 Latin letters", id: strings.Repeat("a", 201), want: "an id is at most 200 characters, and this one is 201"},
		{name: "201 accented letters", id: strings.Repeat("é", 201), want: "an id is at most 200 characters, and this one is 201"},
		{name: "150 accented letters", id: strings.Repeat("é", 150), want: "is no priority id: an id is lowercase letters and digits"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := issues.PriorityIDRefusalForTest(row.id); !strings.Contains(got, row.want) {
				t.Fatalf("priorityIDRefusal of %d characters (%d bytes) = %q, want it to say %q",
					len([]rune(row.id)), len(row.id), got, row.want)
			}
		})
	}
}
