package topology_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

func TestARowTakesAnotherNumberOfCopiesAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	for i, row := range topology.Declared() {
		declared := topology.Declared()[i]
		require.Equal(t, declared, row.WithCopies(0), row.Name())

		want := declared.Config()
		want.Replicas = 1
		single := row.WithCopies(1)
		require.Equal(t, want, single.Config(), row.Name())
		require.Equal(t, declared, row, "%s: the row it was made from changed", row.Name())
		for j, reader := range single.Consumers {
			wantReader := declared.Consumers[j].Config
			wantReader.Replicas = min(wantReader.Replicas, 1)
			require.Equal(t, wantReader, reader.Config, "%s: %s", row.Name(), reader.Config.Durable)
		}
	}
}
