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

// A source deny that no scoped row reaches refuses nothing the scoped grant allows, so the scoped
// grant need not hold it.
func TestWithinProjectsNeedsNoSourceDenyItsRowsMiss(t *testing.T) {
	t.Parallel()
	plain := scopedFixture(t)
	got, err := natsgrant.WithinProjects(withDenies(natsgrant.Daemon(), []string{apartPublishDeny}, []string{apartSubscribeDeny}), scopedProjects, scopedAccount)
	require.NoError(t, err)
	require.Equal(t, plain, got)
}

// Every deny built() can add, which it adds to Daemon() too once its allows reach one, never
// refuses the scoped grant: built() adds each again wherever a scoped row reaches it.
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

// A source deny that a scoped row reaches would, if dropped, let the scoped grant allow a subject
// the source refuses. WithinProjects refuses that source and names each such deny, publish and
// subscribe alike, and names no deny its rows miss.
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

// The check passes a reaching deny that the scoped grant holds, and names one it lacks: it reads
// the scoped grant's own denies, on each side.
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

// Grants lists each scoped daemon grant for the table's projects, so every test that walks the
// table walks them too: WithinProjects of Daemon(), and DaemonGenerationGrant for each consumer
// name of each project but the reader of its public wakes, whose changing names no daemon opens.
// The reader of its private wakes is among them, since an earlier daemon opens its changing names.
func TestGrantsListsTheScopedDaemonGrants(t *testing.T) {
	t.Parallel()
	grants := grantTable(t)
	list := strings.Join(tableProjects, ", ")
	scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), tableProjects, tableDaemonAccount)
	require.NoError(t, err)
	key := "WithinProjects(Daemon(), " + list + ", " + tableDaemonAccount + ")"
	require.Contains(t, grants, key)
	require.Equal(t, scoped, grants[key])
	want := map[string]natsgrant.Permissions{}
	for _, project := range tableProjects {
		rows, err := natsgrant.DaemonConsumers(project)
		require.NoError(t, err)
		for _, row := range rows {
			connection := row.Name + "/" + tableGeneration
			grant, err := natsgrant.DaemonGenerationGrant(tableProjects, tableDaemonAccount, connection)
			if strings.Contains(row.Name, "-wake-project") {
				require.ErrorContains(t, err, "fixed name", "%s", row.Name)
				continue
			}
			require.NoError(t, err)
			want["DaemonGenerationGrant("+list+", "+tableDaemonAccount+", "+connection+")"] = grant
		}
	}
	for _, project := range tableProjects {
		private := "legion-go-" + project + "-private-wake"
		require.Contains(t, want["DaemonGenerationGrant("+list+", "+tableDaemonAccount+", "+private+"/"+tableGeneration+")"].Publish,
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS."+private+"~"+tableGeneration)
		require.Contains(t, scoped.Publish, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS."+private)
	}
	got := map[string]natsgrant.Permissions{}
	for name, grant := range grants {
		if strings.HasPrefix(name, "DaemonGenerationGrant(") {
			got[name] = grant
		}
	}
	require.Equal(t, want, got)
}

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
	for name, grant := range grantTable(t) {
		if strings.HasPrefix(name, "DaemonGenerationGrant(") {
			require.Empty(t, rights(grant), name)
		}
	}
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
