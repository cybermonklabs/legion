package natsgrant_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
)

func levelDenies(t *testing.T) []natslevel.Deny {
	t.Helper()
	return natsgrant.LevelDenies(natsgrant.LevelExample())
}

func TestLoginLevelRecordNewest(t *testing.T) {
	records := natslevel.Records()
	newest := records[len(records)-1]
	require.Equal(t, levelRows(t, newest.Denies), levelRows(t, levelDenies(t)),
		"what this build denies is not what level %d's record holds: a change of a deny or of an exempt grant adds a level, with a record of its own", newest.Level)
}

func TestLoginLevelRecordOutlivesAGenerationOfTheStream(t *testing.T) {
	require.Equal(t, levelDenies(t), natsgrant.LevelDenies(natsgrant.AtNextRetentionGeneration(natsgrant.LevelExample())))
}

func levelRows(t *testing.T, denies []natslevel.Deny) []string {
	t.Helper()
	rows := make([]string, len(denies))
	for index, deny := range denies {
		row, err := json.Marshal(deny)
		require.NoError(t, err)
		rows[index] = string(row)
	}
	return rows
}
