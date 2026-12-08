package mergewindow_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// issueRank is the known rank of an issue of project at priority p (none for a negative p) and
// board rank board.
func issueRank(p int, project, board string) mergewindow.DeliveryRank {
	r := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: project + "-1", Project: project, BoardRank: board}
	if p >= 0 {
		r.Priority = &p
	}
	return r
}

// noIssue is the known rank of a pull request with no Dispatch issue.
var noIssue = mergewindow.DeliveryRank{Known: true}

// Each row compares a pair both ways, so a rule that answered the first order right and the
// second wrong fails: priority before board rank, board rank only within one project, an issue
// with no priority below P3 and above a pull request with no issue.
func TestDeliveryRank(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		a, b mergewindow.DeliveryRank
		want mergewindow.Order
	}{
		{"P0 above P1 whatever the board", issueRank(0, "INFRA", "V"), issueRank(1, "INFRA", "U"), mergewindow.Above},
		{"board rank orders one project", issueRank(1, "INFRA", "U"), issueRank(1, "INFRA", "V"), mergewindow.Above},
		{"board rank compares bytes", issueRank(1, "INFRA", "B"), issueRank(1, "INFRA", "a"), mergewindow.Above},
		{"two projects at one priority are equal", issueRank(1, "INFRA", "U"), issueRank(1, "LINUX", "V"), mergewindow.Equal},
		{"P3 above an issue with no priority", issueRank(3, "INFRA", "Z"), issueRank(-1, "INFRA", "A"), mergewindow.Above},
		{"an issue with no priority above no issue", issueRank(-1, "INFRA", "Z"), noIssue, mergewindow.Above},
		{"P3 above no issue", issueRank(3, "INFRA", "Z"), noIssue, mergewindow.Above},
		{"two with no issue are equal", noIssue, noIssue, mergewindow.Equal},
		{"one issue's two pull requests are equal", issueRank(2, "INFRA", "M"), issueRank(2, "INFRA", "M"), mergewindow.Equal},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := mergewindow.CompareRank(row.a, row.b); got != row.want {
				t.Fatalf("CompareRank(a, b) = %v, want %v", got, row.want)
			}
			reverse := map[mergewindow.Order]mergewindow.Order{mergewindow.Above: mergewindow.Below, mergewindow.Below: mergewindow.Above, mergewindow.Equal: mergewindow.Equal}[row.want]
			if got := mergewindow.CompareRank(row.b, row.a); got != reverse {
				t.Fatalf("CompareRank(b, a) = %v, want %v", got, reverse)
			}
		})
	}
}
