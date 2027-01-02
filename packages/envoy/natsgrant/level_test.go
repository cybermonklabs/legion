package natsgrant_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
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

// From its level on, each record denies a family that neither the log takes without a level nor a bucket
// holds to every grant but its writers'. A deployment adds such a capture once every server reports that
// level. The breaks it catches are a family with no level and a record that exempts another grant.
func TestTheLevelOfAFamilyDeniesItToAllButItsWriters(t *testing.T) {
	t.Parallel()
	carried := func(family string) bool {
		return slices.ContainsFunc(bus.StreamCarriedSubjects(), func(subject string) bool {
			return subject != bus.PrivateLegionWakeSubjects() && contracts.FilterCovers(subject, family)
		})
	}
	judged := 0
	for _, row := range natsgrant.ProtectedFamilies() {
		if carried(row.Capture) || strings.HasPrefix(row.Capture, "$KV.") {
			continue
		}
		judged++
		require.Positive(t, row.Level, "no level denies %s", row.Capture)
		for _, record := range natslevel.Records()[row.Level-1:] {
			var exempt map[string]bool
			for _, deny := range record.Denies {
				if deny.Example || !contracts.FilterCovers(deny.Subject, row.Capture) {
					continue
				}
				if exempt == nil {
					exempt = map[string]bool{}
					for _, name := range deny.Exempt {
						exempt[name] = true
					}
				}
				maps.DeleteFunc(exempt, func(name string, _ bool) bool { return !slices.Contains(deny.Exempt, name) })
			}
			require.NotNil(t, exempt, "level %d does not deny %s", record.Level, row.Capture)
			require.Subset(t, row.Writers, slices.Collect(maps.Keys(exempt)), "level %d exempts a grant that is no writer of %s", record.Level, row.Capture)
		}
	}
	require.Positive(t, judged, "no family is judged")
}
