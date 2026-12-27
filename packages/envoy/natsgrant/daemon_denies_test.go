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
	scopedAccount = "system:serviceaccount:example:daemon-acme"
	// Each reaches a row the scoped grant keeps: the delete of the project's earlier consumer,
	// and the account's own reply inbox.
	reachingPublishDeny   = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.>"
	reachingSubscribeDeny = "_INBOX.>"
	// Each lies outside every row the scoped grant keeps.
	apartPublishDeny   = "notifications.dispatch.>"
	apartSubscribeDeny = "notifications.ci.>"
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

// scopedFixture is the scoped grant of a source with no deny, after checking that each reaching
// deny reaches one of its rows and each apart deny none, by the server's own matcher, so the
// refusals and acceptances below are judged on the subjects they name.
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
// name of each project.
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
			require.NoError(t, err)
			want["DaemonGenerationGrant("+list+", "+tableDaemonAccount+", "+connection+")"] = grant
		}
	}
	require.NotEmpty(t, want, "the table's projects name no daemon consumer, so nothing was compared")
	got := map[string]natsgrant.Permissions{}
	for name, grant := range grants {
		if strings.HasPrefix(name, "DaemonGenerationGrant(") {
			got[name] = grant
		}
	}
	require.Equal(t, want, got)
}
