package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestAScopedDaemonHasTheRoleServiceRightsOfItsProjectsAlone(t *testing.T) {
	rights := func(grant natsgrant.Permissions) (found []string) {
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			if natsgrant.SubjectsOverlap(entry, "envoy.roles.v1.>") || strings.HasPrefix(entry, natsgrant.ReplyRoot+".") {
				found = append(found, entry)
			}
		}
		return found
	}
	scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"LEGION", "CAPTURE"}, scopedAccount)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{
		"envoy.roles.v1.send.daemon.capture", "envoy.roles.v1.read.daemon.capture", "_INBOX_envoy.daemon.capture.roles.>",
		"envoy.roles.v1.send.daemon.legion", "envoy.roles.v1.read.daemon.legion", "_INBOX_envoy.daemon.legion.roles.>",
	}, rights(scoped))
	require.Empty(t, rights(natsgrant.Daemon()))
}
