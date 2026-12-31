package topology_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func rowsThatOwnersRead() []topology.Store {
	bucket := func(name string, consumers ...topology.Consumer) topology.Store {
		return topology.Store{Bucket: &nats.KeyValueConfig{Bucket: name}, Consumers: consumers}
	}
	state := topology.Consumer{Config: nats.ConsumerConfig{Durable: "fanout-state", FilterSubjects: []string{"$KV.envoy_fanout.>"}}}
	return []topology.Store{
		bucket(bus.RoleSuccessionBucket),
		{Stream: &nats.StreamConfig{Name: topology.MeasureStream}},
		bucket(native.FanoutBucket, state),
		bucket(topology.SessionMarksBucket),
	}
}

func readersByStream(rows []topology.Store) map[string][]string {
	readers := map[string][]string{}
	for _, row := range rows {
		for _, consumer := range row.Consumers {
			readers[row.Name()] = append(readers[row.Name()], consumer.Config.Durable+": "+strings.Join(consumer.Config.FilterSubjects, " "))
		}
	}
	return readers
}

func TestEachMarkOwnersReadersJoinTheRowsOnceInAFixedOrder(t *testing.T) {
	t.Parallel()
	for _, owners := range [][]string{{"alpha", "beta"}, {"beta", "alpha"}} {
		rows, err := topology.WithMarkOwners(rowsThatOwnersRead(), owners)
		require.NoError(t, err)
		require.Equal(t, map[string][]string{
			"KV_envoy_role_succession": {
				"marks-alpha: $KV.envoy_role_succession.roles.alpha.*",
				"marks-beta: $KV.envoy_role_succession.roles.beta.*",
			},
			"KV_envoy_fanout": {
				"fanout-state: $KV.envoy_fanout.>",
				"marks-alpha: $KV.envoy_fanout.mail.alpha.*",
				"marks-beta: $KV.envoy_fanout.mail.beta.*",
			},
			"KV_envoy_session_marks": {
				"marks-alpha: $KV.envoy_session_marks.mark.alpha.* $KV.envoy_session_marks.complete.alpha",
				"marks-beta: $KV.envoy_session_marks.mark.beta.* $KV.envoy_session_marks.complete.beta",
			},
		}, readersByStream(rows), "owners given as %v", owners)
	}
}

func TestWithoutMarkOwnersTheTableStaysAsItIs(t *testing.T) {
	t.Parallel()
	for _, owners := range [][]string{nil, {}} {
		rows, err := topology.WithMarkOwners(topology.Declared(), owners)
		require.NoError(t, err)
		require.Equal(t, topology.Declared(), rows)
	}
}

func TestTheJoinOfMarkOwnersChangesNoInput(t *testing.T) {
	t.Parallel()
	given := rowsThatOwnersRead()
	for i := range given {
		given[i].Consumers = slices.Grow(given[i].Consumers, 4)
	}
	owners := []string{"beta", "alpha"}
	first, err := topology.WithMarkOwners(given, owners)
	require.NoError(t, err)
	require.Equal(t, []string{"beta", "alpha"}, owners)
	require.Equal(t, readersByStream(rowsThatOwnersRead()), readersByStream(given))

	joined := readersByStream(first)
	_, err = topology.WithMarkOwners(given, []string{"gamma"})
	require.NoError(t, err)
	require.Equal(t, joined, readersByStream(first), "a later join of the same rows changed the rows of an earlier one")
}

func TestAnInvalidOrRepeatedMarkOwnerIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		owners []string
		named  string
	}{
		{[]string{"alpha", "no.owner"}, `"no.owner"`},
		{[]string{"alpha", " beta"}, `" beta"`},
		{[]string{"alpha", ""}, `""`},
		{[]string{"alpha", "beta", "alpha"}, `"alpha"`},
	} {
		rows, err := topology.WithMarkOwners(rowsThatOwnersRead(), row.owners)
		require.ErrorContains(t, err, row.named, "owners %q", row.owners)
		require.Nil(t, rows)
	}
}

func TestAMarkOwnerIsRefusedWhereARowThatItReadsIsMissing(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"KV_envoy_session_marks", "KV_envoy_fanout", "KV_envoy_role_succession"} {
		given := slices.DeleteFunc(rowsThatOwnersRead(), func(row topology.Store) bool { return row.Name() == missing })
		rows, err := topology.WithMarkOwners(given, []string{"alpha"})
		require.ErrorContains(t, err, missing)
		require.Nil(t, rows)
	}
}
