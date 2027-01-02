package natsgrant_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

const (
	scopedAccount         = "system:serviceaccount:example:daemon-acme"
	reachingPublishDeny   = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.>"
	reachingSubscribeDeny = "_INBOX.>"
	apartPublishDeny      = "notifications.dispatch.>"
	apartSubscribeDeny    = "notifications.ci.>"
)

var scopedProjects = []string{"ACME"}

func reaches(allows []string, deny string) bool {
	return slices.ContainsFunc(allows, func(allow string) bool { return natsserver.SubjectsCollide(allow, deny) })
}

func withDenies(grant natsgrant.Permissions, publish, subscribe []string) natsgrant.Permissions {
	grant.PublishDeny = slices.Concat(grant.PublishDeny, publish)
	grant.SubscribeDeny = slices.Concat(grant.SubscribeDeny, subscribe)
	return grant
}

func scopedFixture(t *testing.T) natsgrant.Permissions {
	t.Helper()
	scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), scopedProjects, scopedAccount)
	require.NoError(t, err)
	require.True(t, reaches(scoped.Publish, reachingPublishDeny), "no scoped publish row reaches %s", reachingPublishDeny)
	require.True(t, reaches(scoped.Subscribe, reachingSubscribeDeny), "no scoped subscribe row reaches %s", reachingSubscribeDeny)
	require.False(t, reaches(scoped.Publish, apartPublishDeny), "a scoped publish row reaches %s", apartPublishDeny)
	require.False(t, reaches(scoped.Subscribe, apartSubscribeDeny), "a scoped subscribe row reaches %s", apartSubscribeDeny)
	return scoped
}

func TestWithinProjectsNeedsNoSourceDenyItsRowsMiss(t *testing.T) {
	t.Parallel()
	plain := scopedFixture(t)
	got, err := natsgrant.WithinProjects(withDenies(natsgrant.Daemon(), []string{apartPublishDeny}, []string{apartSubscribeDeny}), scopedProjects, scopedAccount)
	require.NoError(t, err)
	require.Equal(t, plain, got)
}

func TestWithinProjectsAcceptsASourceHoldingBuiltsDenies(t *testing.T) {
	t.Parallel()
	scopedFixture(t)
	every := natsgrant.WithRoleLeaseKeyDeny(natsgrant.WithFlowControlDeny(natsgrant.Permissions{Subscribe: []string{"_INBOX.>"}})).PublishDeny
	require.NotEmpty(t, every, "the two rules add no deny to a grant that allows every subject")
	got, err := natsgrant.WithinProjects(withDenies(natsgrant.Daemon(), every, nil), scopedProjects, scopedAccount)
	require.NoError(t, err)
	for _, deny := range every {
		if reaches(got.Publish, deny) {
			require.Contains(t, got.PublishDeny, deny, "the scoped grant reaches %s and does not deny it", deny)
		}
	}
}

func TestWithinProjectsRefusesASourceDenyItWouldDrop(t *testing.T) {
	t.Parallel()
	scopedFixture(t)
	for name, row := range map[string]struct{ publish, subscribe, named []string }{
		"publish":   {publish: []string{reachingPublishDeny}, named: []string{reachingPublishDeny}},
		"subscribe": {subscribe: []string{reachingSubscribeDeny}, named: []string{reachingSubscribeDeny}},
		"both, beside apart denies": {
			publish:   []string{apartPublishDeny, reachingPublishDeny},
			subscribe: []string{apartSubscribeDeny, reachingSubscribeDeny},
			named:     []string{reachingPublishDeny, reachingSubscribeDeny},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := natsgrant.WithinProjects(withDenies(natsgrant.Daemon(), row.publish, row.subscribe), scopedProjects, scopedAccount)
			for _, deny := range row.named {
				require.ErrorContains(t, err, strconv.Quote(deny), "WithinProjects dropped the source deny %q without naming it, and returned %+v", deny, got)
			}
			require.Equal(t, natsgrant.Permissions{}, got)
			for _, deny := range []string{apartPublishDeny, apartSubscribeDeny} {
				require.NotContains(t, err.Error(), strconv.Quote(deny), "the refusal names %s, which no scoped row reaches", deny)
			}
		})
	}
}

func TestTheScopedGrantKeepsAReachingDenyItCarries(t *testing.T) {
	t.Parallel()
	scoped := scopedFixture(t)
	source := withDenies(natsgrant.Daemon(), []string{reachingPublishDeny}, []string{reachingSubscribeDeny})
	require.NoError(t, natsgrant.KeepsSourceDenies(source, withDenies(scoped, []string{reachingPublishDeny}, []string{reachingSubscribeDeny})))
	for name, row := range map[string]struct {
		carried natsgrant.Permissions
		lost    string
		kept    string
	}{
		"publish lost":   {withDenies(scoped, nil, []string{reachingSubscribeDeny}), reachingPublishDeny, reachingSubscribeDeny},
		"subscribe lost": {withDenies(scoped, []string{reachingPublishDeny}, nil), reachingSubscribeDeny, reachingPublishDeny},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := natsgrant.KeepsSourceDenies(source, row.carried)
			require.ErrorContains(t, err, strconv.Quote(row.lost), "the check passed a scoped grant that lacks the source deny %q", row.lost)
			require.NotContains(t, err.Error(), strconv.Quote(row.kept), "the check names %q, which the scoped grant holds", row.kept)
		})
	}
}

func TestGrantsListsTheScopedDaemonGrants(t *testing.T) {
	t.Parallel()
	grants := grantTable(t)
	list := strings.Join(tableProjects, ", ")
	scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), tableProjects, tableDaemonAccount)
	require.NoError(t, err)
	key := "WithinProjects(Daemon(), " + list + ", " + tableDaemonAccount + ")"
	require.Contains(t, grants, key)
	require.Equal(t, scoped, grants[key])
}

func TestAScopedDaemonHasItsProjectsRightsAtEachServiceAlone(t *testing.T) {
	rights := func(grant natsgrant.Permissions) (found []string) {
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			if natsgrant.SubjectsOverlap(entry, "envoy.roles.v1.>") || natsgrant.SubjectsOverlap(entry, "envoy.catchup.v1.>") || strings.HasPrefix(entry, natsgrant.ReplyRoot+".") {
				found = append(found, entry)
			}
		}
		return found
	}
	scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"LEGION", "CAPTURE"}, scopedAccount)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{
		"envoy.roles.v1.send.daemon.capture", "envoy.roles.v1.read.daemon.capture", "_INBOX_envoy.daemon.capture.roles.>",
		"envoy.catchup.v1.session_state.daemon.capture", "envoy.catchup.v1.session_stop.daemon.capture", "_INBOX_envoy.daemon.capture.catchup.>",
		"envoy.roles.v1.send.daemon.legion", "envoy.roles.v1.read.daemon.legion", "_INBOX_envoy.daemon.legion.roles.>",
		"envoy.catchup.v1.session_state.daemon.legion", "envoy.catchup.v1.session_stop.daemon.legion", "_INBOX_envoy.daemon.legion.catchup.>",
	}, rights(scoped))
	require.Empty(t, rights(natsgrant.Daemon()))
}

func TestAScopedDaemonPublishesTheLanesOfItsProjectsAlone(t *testing.T) {
	t.Parallel()
	lanes := func(grant natsgrant.Permissions) []string {
		return slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return !strings.HasPrefix(entry, "notifications.legion.") })
	}
	scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"LEGION", "CAPTURE"}, scopedAccount)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{
		"notifications.legion.capture.state", "notifications.legion.capture.worker",
		"notifications.legion.legion.state", "notifications.legion.legion.worker",
	}, lanes(scoped))
	require.ElementsMatch(t, []string{"notifications.legion.*.state", "notifications.legion.*.worker"}, lanes(natsgrant.Daemon()))
}

func TestAScopedDaemonReadsOfGitHubTheRepositoryCacheAlone(t *testing.T) {
	t.Parallel()
	const lane = "notifications.github.>"
	rows, err := natsgrant.DaemonConsumers(scopedProjects[0])
	require.NoError(t, err)
	for _, row := range rows {
		require.False(t, natsgrant.SubjectsOverlap(row.Filter, lane), "%s reads %s", row.Name, row.Filter)
	}
	heard := slices.DeleteFunc(scopedFixture(t).Subscribe, func(entry string) bool { return !natsgrant.SubjectsOverlap(entry, lane) })
	require.Equal(t, []string{"notifications.github.repository_cache"}, heard)
}
