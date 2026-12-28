package natslevel_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslevel"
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

		level, ok := natslevel.ParseQueue(row.queue)
		require.True(t, ok, row.queue)
		require.Equal(t, row.level, level)
		level, ok = natslevel.ParseUserName(row.user)
		require.True(t, ok, row.user)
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
	for _, user := range []string{"", "envoy-login-level", "envoy-login-level-", "envoy-login-level-01", "envoy-login-level--1", "envoy-login-level-x", "envoy-auth-1"} {
		_, ok := natslevel.ParseUserName(user)
		require.False(t, ok, "%q", user)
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
