package proof

import (
	"testing"

	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

// TestExhaustiveShippedMatchesProvedRule gives every request of the bound to the shipped decision
// and to the proved rule, and fails on the first case they decide differently. It builds the proof
// while it walks, because the proved rule is asked only once the walk has gathered every line it
// does not already know.
func TestExhaustiveShippedMatchesProvedRule(t *testing.T) {
	t.Parallel()
	dir, workDir := t.TempDir(), t.TempDir()
	if err := MaterializeSources(dir); err != nil {
		t.Fatalf("materialize lean sources: %v", err)
	}
	type built struct {
		proof Built
		err   error
	}
	building := make(chan built, 1)
	go func() {
		proved, err := Build(t.Context(), dir, workDir)
		building <- built{proof: proved, err: err}
	}()
	walker, err := enum.New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	seen, err := walker.Compare(nil, func(lines []string) ([]enum.Outcome, error) {
		proved := <-building
		if proved.err != nil {
			return nil, proved.err
		}
		return NewOracle(proved.proof).Outcomes(t.Context(), lines)
	})
	if err != nil {
		t.Fatalf("after %d of %d requests: %v", seen.Requests, enum.Product, err)
	}
	if err := enum.CheckReasons(seen.Reasons); err != nil {
		t.Error(err)
	}
	for _, reason := range enum.RequiredReasons {
		t.Logf("reason %-44s %d", reason, seen.Reasons[reason])
	}
	t.Logf("%d requests, %d distinct oracle lines, 0 disagreements", seen.Requests, len(seen.Proved))
}
