package topology_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

func TestARowTakesAnotherNumberOfCopiesAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	for i, row := range topology.Declared() {
		require.Equal(t, topology.Declared()[i], row.WithCopies(0), row.Name())
		for _, copies := range []int{1, 5} {
			want := topology.Declared()[i]
			switch {
			case want.Bucket != nil:
				want.Bucket.Replicas = copies
			case want.Object != nil:
				want.Object.Replicas = copies
			default:
				want.Stream.Replicas = copies
			}
			for j := range want.Consumers {
				want.Consumers[j].Config.Replicas = 0
				if copies == 1 {
					want.Consumers[j].Config.MemoryStorage = false
				}
			}
			require.Equal(t, want, row.WithCopies(copies), row.Name())
			require.Equal(t, topology.Declared()[i], row, "%s: the row it was made from changed", row.Name())
		}
	}
}
