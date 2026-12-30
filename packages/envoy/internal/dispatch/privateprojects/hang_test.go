//go:build unix

package privateprojects

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

const hangSeenWithin = 20 * time.Second

func TestAHangOfAServerThatDoesNotLeadTheListIsSeen(t *testing.T) {
	t.Parallel()
	requireHangSeen(t, func(leader int) (still, asked int) { return (leader + 1) % 3, leader })
}

func TestAHangOfTheServerThatLeadsTheListIsSeen(t *testing.T) {
	t.Parallel()
	requireHangSeen(t, func(leader int) (still, asked int) { return leader, (leader + 1) % 3 })
}

func requireHangSeen(t *testing.T, choose func(leader int) (still, asked int)) {
	t.Helper()
	adminSeed, adminKey := testnats.User(t)
	seed, public := testnats.User(t)
	grant := dispatchAnswer()
	everything := testnats.GrantRules{Allow: []string{">"}}
	hub := processhub.Start(t, processhub.Config{
		Binaries: processhub.FindBinaries(t, filepath.Join("..", "..", "..")),
		Name:     "private-projects",
		Keys:     testnats.NewCalloutKeys(t),
		Authorization: testnats.GrantedAuthorization(
			testnats.GrantedUser{Public: adminKey, Grant: testnats.Grant{Publish: everything, Subscribe: everything}},
			testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}},
		),
		AdminSeed: adminSeed,
	})
	admin, err := testnats.ConnectSeed(t, hub.URLs[0], adminSeed, nats.Name(t.Name()+"/admin"))
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Replicas: 3})
	require.NoError(t, err, "the notification stream a bus client reads at connect")
	require.NoError(t, envoybustest.ProvisionPrivateProjects(js, 3))
	info := testnats.AwaitSettledStream(t, js, "KV_"+topology.PrivateProjectsBucket)
	leader := map[string]int{"n1": 0, "n2": 1, "n3": 2}[info.Cluster.Leader]
	still, asked := choose(leader)
	bucket := (&rig{server: hub.URLs[asked], seed: seed}).connect(t, "dispatch")
	count := NewCount(CountConfig{Bucket: bucket})
	count.follow([]string{"ONE"})
	await := func(what string, holds func(quiet) bool) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			count.askServers(t.Context())
			return fmt.Sprintf("the last answer and its error: %+v", count.quiet), holds(count.quiet)
		})
	}
	isQuiet := func(q quiet) bool { return q.failed == nil && !q.since.IsZero() }

	await("a quiet answer of the three servers at work", isQuiet)
	meter := testwait.StartStallMeter(t)
	stopped := testwait.Now()
	goOn := hub.StandStill(t, still)
	await("an answer that is not quiet", func(q quiet) bool { return q.failed == nil && q.since.IsZero() })
	testwait.OnTimeWithin(t, meter, "the first answer that shows the hang", stopped, hangSeenWithin, testwait.LateSlack)
	goOn()
	await("a quiet answer once the server goes on", isQuiet)
}
