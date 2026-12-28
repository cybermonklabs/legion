package linearhistory

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"
)

func TestADeployRecordsAWholeHeadOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for _, head := range []string{strings.Repeat("c3", 20), strings.Repeat("c3", 32)} {
		if got := deployCommit(head, 7, commitid.SHA1); got != head {
			t.Errorf("deployCommit(a %d-digit head) = %q, want the head", len(head), got)
		}
	}
	for _, head := range []string{"", "main", strings.Repeat("c", 63), strings.Repeat("C", 40)} {
		if got, want := deployCommit(head, 255, commitid.SHA1), strings.Repeat("0", 38)+"ff"; got != want {
			t.Errorf("deployCommit(%q) = %q, want the run id padded to 40, %q", head, got, want)
		}
	}
}
