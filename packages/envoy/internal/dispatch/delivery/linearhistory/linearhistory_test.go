package linearhistory

import (
	"strings"
	"testing"
)

// A deploy records its run's head as its commit where the head is a whole commit: 40 hex digits in
// a repository whose objects GitHub names in SHA-1, 64 in one it names in SHA-256. Any other head
// records the run id, padded to 40.
func TestADeployRecordsAWholeHeadOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for _, head := range []string{strings.Repeat("c3", 20), strings.Repeat("c3", 32)} {
		if got := deployCommit(head, 7); got != head {
			t.Errorf("deployCommit(a %d-digit head) = %q, want the head", len(head), got)
		}
	}
	for _, head := range []string{"", "main", strings.Repeat("c", 63), strings.Repeat("C", 40)} {
		if got, want := deployCommit(head, 255), strings.Repeat("0", 38)+"ff"; got != want {
			t.Errorf("deployCommit(%q) = %q, want the run id padded to 40, %q", head, got, want)
		}
	}
}
