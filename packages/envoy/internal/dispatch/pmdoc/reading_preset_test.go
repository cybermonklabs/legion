//go:build testhooks

package pmdoc

import "testing"

func TestTheSearchFromTheChainsAgreedPairsReadsTheWholeSearchesReadings(t *testing.T) {
	t.Parallel()
	compared := 0
	for _, s := range alignSamples() {
		compare := func(unrestricted bool) (*alignedUpload, int) {
			live, next := s.trees(t)
			presets := 0
			got := alignProbedForTest(live, next, writtenBlockIDs(next), 4*alignBudget,
				alignOptions{unrestricted: unrestricted, preset: func(pairs int) { presets += pairs }})
			return got, presets
		}
		got, presets := compare(false)
		if presets == 0 {
			continue
		}
		whole, _ := compare(true)
		if !alignedComplete(whole) {
			continue
		}
		compared++
		if !alignedComplete(got) {
			t.Errorf("%s: the preset search did not complete where the whole search did: prepared %t, fell back %t, %d parts degraded", s.name, got.prepared, got.fellBack, got.degraded)
			continue
		}
		if failure := alignedPairsDiffer(got, whole); failure != "" {
			t.Errorf("%s: %s", s.name, failure)
		}
	}
	t.Logf("compared %d uploads that read the search from agreed pairs", compared)
	if compared < 20 {
		t.Errorf("only %d uploads read the search from agreed pairs", compared)
	}
}
