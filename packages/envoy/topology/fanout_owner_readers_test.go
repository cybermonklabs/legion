package topology_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

func TestFanoutOwnerReadersKeepEachOwnersMailPrivate(t *testing.T) {
	t.Parallel()
	all, err := topology.Readers([]string{"alpha", "beta"})
	require.NoError(t, err)
	readers := slices.DeleteFunc(all, func(reader topology.OwnerReader) bool {
		return !strings.HasPrefix(reader.Consumer.Config.Durable, "marks-")
	})
	require.Len(t, readers, 2)
	for i, owner := range []string{"alpha", "beta"} {
		require.Equal(t, "KV_envoy_fanout", readers[i].Stream)
		require.Equal(t, "marks-"+owner, readers[i].Consumer.Config.Durable)
		require.Equal(t, []string{"$KV.envoy_fanout.mail." + owner + ".*"}, readers[i].Consumer.Config.FilterSubjects)
	}
	empty, err := topology.Readers(nil)
	require.NoError(t, err)
	require.False(t, slices.ContainsFunc(empty, func(reader topology.OwnerReader) bool {
		return strings.HasPrefix(reader.Consumer.Config.Durable, "marks-")
	}))
	for _, owners := range [][]string{{"alpha", "alpha"}, {"alpha.*"}, {""}} {
		readers, err := topology.Readers(owners)
		require.Error(t, err)
		require.Empty(t, readers)
	}
}

// Of the joined readers, fan-out's are its eight row readers and its sixteen log readers, each owner's
// mail reader names that owner, and every other declared consumer is neither.
func TestReadersNameFanoutsReadersAndEachOwnersMailReader(t *testing.T) {
	t.Parallel()
	all, err := topology.Readers([]string{"alpha", "beta"})
	require.NoError(t, err)
	var fanout, owners, others []string
	for _, reader := range all {
		name := reader.Stream + "." + reader.Consumer.Config.Durable
		owner, mail := topology.MailOwner(reader)
		switch {
		case topology.FanoutReads(reader):
			require.False(t, mail, name)
			fanout = append(fanout, name)
		case mail:
			require.Equal(t, "KV_envoy_fanout.marks-"+owner, name)
			owners = append(owners, owner)
		default:
			others = append(others, name)
		}
	}
	var want []string
	for slice := range 8 {
		want = append(want, "KV_envoy_fanout.fanout-rows-"+strconv.Itoa(slice),
			"ENVOY_NOTIFICATIONS.fanout-log-"+strconv.Itoa(slice), "ENVOY_NOTIFICATIONS.fanout-oldlog-"+strconv.Itoa(slice))
	}
	require.ElementsMatch(t, want, fanout)
	require.Equal(t, []string{"alpha", "beta"}, owners)
	require.Contains(t, others, "ENVOY_CI_EVENTS.clickhouse-ci")
}

// IsFanoutLogReader holds for exactly the sixteen names of FanoutLogReaders, and for no other slice's
// number, row reader, prefix or longer name.
func TestIsFanoutLogReaderNamesTheSixteenLogReadersAlone(t *testing.T) {
	t.Parallel()
	var names []string
	for _, reader := range topology.FanoutLogReaders() {
		names = append(names, reader.Consumer.Config.Durable)
	}
	require.Len(t, names, 16)
	for _, row := range []struct {
		durable string
		want    bool
	}{
		{"fanout-log-0", true},
		{"fanout-log-7", true},
		{"fanout-oldlog-0", true},
		{"fanout-oldlog-7", true},
		{"fanout-log-8", false},
		{"fanout-oldlog-8", false},
		{"fanout-log--1", false},
		{"fanout-log-07", false},
		{"fanout-log-", false},
		{"fanout-log", false},
		{"fanout-log-0x", false},
		{"fanout-log-0~0123", false},
		{"fanout-oldlog-7~0123", false},
		{"fanout-rows-0", false},
		{"marks-alpha", false},
		{"", false},
	} {
		require.Equal(t, row.want, topology.IsFanoutLogReader(row.durable), row.durable)
	}
	for _, name := range names {
		require.True(t, topology.IsFanoutLogReader(name), name)
	}
}

// ParseMarkOwners reads ENVOY_MARK_OWNERS' commas, the empty value as no owner, returns the owners
// sorted, and refuses a malformed or repeated owner; FixedReaders for the owners it reads holds the
// sixteen log readers and each owner's mail reader, and no consumer of a declared row.
func TestParseMarkOwnersAndFixedReaders(t *testing.T) {
	t.Parallel()
	var declared []string
	for _, store := range topology.Declared() {
		for _, consumer := range store.Consumers {
			declared = append(declared, store.Name()+"."+consumer.Config.Durable)
		}
	}
	require.Contains(t, declared, "KV_envoy_fanout.fanout-rows-0")
	var logs []string
	for _, reader := range topology.FanoutLogReaders() {
		logs = append(logs, reader.Stream+"."+reader.Consumer.Config.Durable)
	}
	for _, row := range []struct {
		name, value string
		owners      []string
		refused     bool
	}{
		{"empty", "", nil, false},
		{"two-owners", "alpha,beta", []string{"alpha", "beta"}, false},
		{"sorted", "b,a", []string{"a", "b"}, false},
		{"malformed", "alpha,beta.*", nil, true},
		{"empty-entry", "alpha,", nil, true},
		{"duplicate", "alpha,alpha", nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			owners, err := topology.ParseMarkOwners(row.value)
			if row.refused {
				require.Error(t, err)
				require.Nil(t, owners)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.owners, owners)
			readers, err := topology.FixedReaders(owners)
			require.NoError(t, err)
			var got []string
			for _, reader := range readers {
				got = append(got, reader.Stream+"."+reader.Consumer.Config.Durable)
			}
			want := slices.Clone(logs)
			for _, owner := range row.owners {
				want = append(want, "KV_envoy_fanout.marks-"+owner)
			}
			require.Equal(t, want, got)
			for _, name := range declared {
				require.NotContains(t, got, name)
			}
		})
	}
	_, err := topology.FixedReaders([]string{"alpha", "alpha"})
	require.Error(t, err)
}
