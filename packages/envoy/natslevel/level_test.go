package natslevel_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
)

func TestLevelNames(t *testing.T) {
	for _, row := range []struct {
		level            int
		queue, user, tag string
	}{
		{0, "envoy-auth", "envoy-login-level-0", "envoy-login-level:0"},
		{1, "envoy-auth-1", "envoy-login-level-1", "envoy-login-level:1"},
		{12, "envoy-auth-12", "envoy-login-level-12", "envoy-login-level:12"},
	} {
		require.Equal(t, row.queue, natslevel.Queue(row.level))
		require.Equal(t, row.user, natslevel.UserName(row.level))
		require.Equal(t, row.tag, natslevel.Tag(row.level))
		require.True(t, natslevel.IsTag(row.tag))

		level, ok := natslevel.ParseQueue(row.queue)
		require.True(t, ok, row.queue)
		require.Equal(t, row.level, level)
		level, ok = natslevel.ParseTags([]string{"another:tag", row.tag})
		require.True(t, ok, row.tag)
		require.Equal(t, row.level, level)
	}
}

func TestLevelNamesRefuseEveryOtherSpelling(t *testing.T) {
	for _, queue := range []string{"", "envoy-auth-", "envoy-auth-0", "envoy-auth-01", "envoy-auth-none", "envoy-auth-+1", "envoy-auth--1", "envoy-auth-1 ", "envoy-auth-99999999999999999999", "Envoy-auth", "envoy-authority"} {
		_, ok := natslevel.ParseQueue(queue)
		require.False(t, ok, "%q", queue)
	}
	for _, tags := range [][]string{
		nil,
		{"envoy-login-level"},
		{"envoy-login-level:"},
		{"envoy-login-level:x"},
		{"envoy-login-level:01"},
		{"envoy-login-level:1", "envoy-login-level:2"},
		{"envoy-login-level:1", "envoy-login-level:1"},
		{"envoy-login-level:1", "envoy-login-level:x"},
	} {
		_, ok := natslevel.ParseTags(tags)
		require.False(t, ok, "%q", tags)
	}
}

func TestTheJudgesQueueIsNoLevels(t *testing.T) {
	require.Equal(t, "envoy-auth-judge", natslevel.JudgeQueue)
	require.Equal(t, "envoy-login-judge", natslevel.JudgeName)
	_, ok := natslevel.ParseQueue(natslevel.JudgeQueue)
	require.False(t, ok)
	require.False(t, strings.HasPrefix(natslevel.JudgeName, natslevel.MetadataKey), "a reader of auth_users takes each such name for a level's")
}

func TestAConnectionNameSaysWhichLevelsItsServiceOffers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		lowest, highest int
		offers          bool
	}{
		{natslevel.OfferName("envoy-broker-callout", 0, 1), 0, 1, true},
		{natslevel.OfferName("envoy-broker-callout", 2, 2), 2, 2, true},
		{"envoy-broker-callout levels=0-1", 0, 1, true},
		{"envoy-auth 1.2.3 levels=1-3 hold-aware legion@0123456789abcdef0123456789abcdef01234567", 1, 3, true},
		{"envoy-broker-callout", 0, 0, false},
		{"<withheld>", 0, 0, false},
		{"envoy-broker-callout levels=1", 0, 0, false},
		{"envoy-broker-callout levels=0-01", 0, 0, false},
		{"envoy-broker-callout levels=2-1", 0, 0, false},
		{"envoy-broker-callout levels=0-1 levels=0-2", 0, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lowest, highest, offers := natslevel.ParseOffer(row.name)
			require.Equal(t, []any{row.lowest, row.highest, row.offers}, []any{lowest, highest, offers})
		})
	}
}
