package rolelease_test

import (
	"cmp"
	"errors"
	"math"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/rolelease"
)

type pairOrderRow struct {
	name      string
	low, high rolelease.Pair
}

var pairOrderRows = []pairOrderRow{
	{"a higher generation orders above a higher count", rolelease.Pair{Generation: 1, Count: 9}, rolelease.Pair{Generation: 2, Count: 0}},
	{"a higher generation orders above the largest count", rolelease.Pair{Generation: 3, Count: rolelease.MaxCounter}, rolelease.Pair{Generation: 4, Count: 1}},
	{"within one generation the count orders", rolelease.Pair{Generation: 3, Count: 3}, rolelease.Pair{Generation: 3, Count: 4}},
	{"a legacy epoch orders below generation 1", rolelease.LegacyPair(rolelease.MaxCounter), rolelease.Pair{Generation: 1, Count: 0}},
}

func misorderedPairRows(compare func(a, b rolelease.Pair) int) map[string]bool {
	failed := map[string]bool{}
	for _, row := range pairOrderRows {
		if compare(row.low, row.high) >= 0 || compare(row.high, row.low) <= 0 {
			failed[row.name] = true
		}
	}
	return failed
}

func TestAnEpochPairOrdersByGenerationThenCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if failed := misorderedPairRows(rolelease.Pair.Compare); len(failed) > 0 {
			t.Fatalf("Pair.Compare misorders the rows %v", failed)
		}
		for _, row := range pairOrderRows {
			if !row.low.Less(row.high) || row.high.Less(row.low) {
				t.Errorf("%s: Less does not put %+v below %+v", row.name, row.low, row.high)
			}
		}
		for _, pair := range []rolelease.Pair{{}, {Generation: 5, Count: 7}, {Generation: rolelease.MaxCounter, Count: rolelease.MaxCounter}} {
			if c := pair.Compare(pair); c != 0 || pair.Less(pair) {
				t.Errorf("%+v compares %d with itself, or orders below itself", pair, c)
			}
		}

		countFirst := func(a, b rolelease.Pair) int {
			if c := cmp.Compare(a.Count, b.Count); c != 0 {
				return c
			}
			return cmp.Compare(a.Generation, b.Generation)
		}
		if failed := misorderedPairRows(countFirst); !failed["a higher generation orders above a higher count"] {
			t.Errorf("the fault that compares the count before the generation passes the higher-generation row; it fails only %v", failed)
		}
	})
}

func TestTheFirstLeaseEpochIsAboveTodaysClaimEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key, value := firstActiveLeaseVector(t)
		lease, err := rolelease.DecodeLease(key, value)
		if err != nil {
			t.Fatalf("the first Active lease does not decode: %v", err)
		}
		first := lease.Active.Pair
		for _, epoch := range []uint64{0, 1, 1 << 40, rolelease.MaxCounter, math.MaxUint64} {
			if legacy := rolelease.LegacyPair(epoch); !legacy.Less(first) {
				t.Errorf("the legacy claim epoch %d, %+v, is not below the first Active pair %+v", epoch, legacy, first)
			}
		}

		var refused *rolelease.DecodeError
		_, err = rolelease.DecodeLease(key, setLeaseMember(t, value, "/active/holder_generation", 0))
		if !errors.As(err, &refused) || refused.Kind != rolelease.KindLease {
			t.Fatalf("an Active lease whose pair has generation 0 decodes, or refuses with another kind: %v", err)
		}
		lease.Active.Pair.Generation = 0
		if _, err := rolelease.EncodeLease(lease); !errors.Is(err, rolelease.ErrMalformed) {
			t.Fatalf("an Active lease whose pair has generation 0 encodes: %v", err)
		}
	})
}
