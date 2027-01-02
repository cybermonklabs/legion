package natscensus_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsgrant"
)

// startConnzCluster is a census cluster whose census login may send CONNZ and nothing else, as the login of whoever needs only the
// connections.
func startConnzCluster(t *testing.T, extraAccounts string) *censusCluster {
	t.Helper()
	whole := permissionsOf(natsgrant.HoldCensus())
	connz := permissionsOf(natsgrant.Permissions{
		Publish:   []string{natsgrant.HoldCensusConnz},
		Subscribe: []string{natsgrant.HoldCensusInbox + ".>"},
	})
	return startCensusCluster(t, func(string) string {
		config := censusConfig("", extraAccounts)
		require.Contains(t, config, whole)
		return strings.Replace(config, whole, connz, 1)
	})
}

func TestTheConnectionsAloneAreReadWithTheRightToConnzAlone(t *testing.T) {
	t.Parallel()
	c := startConnzCluster(t, "")
	seen := make(chan *nats.Msg, 1<<10)
	sub, err := c.observer.ChanSubscribe("$SYS.REQ.SERVER.PING.*", seen)
	require.NoError(t, err)
	require.NoError(t, c.observer.Flush())

	read, err := natscensus.ReadConnections(testwait.Context(t), c.census, paged(c.options()))
	require.NoError(t, err)
	require.Equal(t, c.own(t), read)

	require.NoError(t, c.census.Flush())
	require.NoError(t, c.observer.Flush())
	require.NoError(t, sub.Unsubscribe())
	require.NoError(t, c.census.LastError())
	asked := 0
	for len(seen) > 0 {
		if msg := <-seen; strings.HasPrefix(msg.Reply, natsgrant.HoldCensusInbox+".") {
			require.Equal(t, natsgrant.HoldCensusConnz, msg.Subject)
			asked++
		}
	}
	require.Greater(t, asked, len(names), "a request to every server, and more than one page of at least one of them")
}

func TestTheConnectionsAloneNeedNoDeclaredAccount(t *testing.T) {
	t.Parallel()
	c := startConnzCluster(t, userAccount(gamma))
	c.client(t, c.member("n-2"), gamma, "gamma-client")
	o := c.options()
	o.Accounts = nil
	read, err := natscensus.ReadConnections(testwait.Context(t), c.census, o)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(read, func(held natscensus.Connection) bool {
		return held.Server == "n-2" && held.Account == gamma && held.ClientName == "gamma-client"
	}), "%+v", read)
}

func TestTheConnectionsOfAPartOfTheClusterAreRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		servers  []string
		arrange  func(t *testing.T, c *censusCluster)
		silent   bool
		mentions []string
	}{
		{name: "a server that does not answer", servers: names, silent: true, mentions: []string{"n-10"},
			arrange: func(t *testing.T, c *censusCluster) { c.stop(t, c.member("n-10")) }},
		{name: "a server that nobody declared", servers: []string{"n-1", "n-2"}, mentions: []string{"n-10"}},
		{name: "a server that answers twice", servers: names, mentions: []string{"n-2"},
			arrange: func(t *testing.T, c *censusCluster) {
				forge(t, c, natsgrant.HoldCensusConnz, "", c.member("n-2"), `{}`)
			}},
		{name: "the page of another server", servers: names, mentions: []string{"n-10"},
			arrange: func(t *testing.T, c *censusCluster) {
				forge(t, c, natsgrant.HoldCensusConnz, "n-2", c.member("n-10"), `{"auth":true}`)
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := startConnzCluster(t, "")
			if test.arrange != nil {
				test.arrange(t, c)
			}
			o := c.options()
			o.Servers = test.servers
			read, err := natscensus.ReadConnections(testwait.Context(t), c.census, o)
			require.Nil(t, read)
			if test.silent {
				requireSilent(t, err, test.mentions...)
				return
			}
			requirePartial(t, err, test.mentions...)
		})
	}
}

func TestTheConnectionsAloneNeedADeclaredServer(t *testing.T) {
	t.Parallel()
	_, err := natscensus.ReadConnections(testwait.Context(t), nil, natscensus.Options{Wait: wait})
	require.ErrorIs(t, err, natscensus.ErrNoServer)
}

func TestAServerThatRestartsWhileItsConnectionsAreReadIsReadAgain(t *testing.T) {
	t.Parallel()
	for restarts := 1; restarts <= 3; restarts++ {
		t.Run(fmt.Sprintf("%d times", restarts), func(t *testing.T) {
			t.Parallel()
			c := startConnzCluster(t, "")
			c.client(t, c.member("n-2"), alpha, "before-restart")
			seen := map[string]int{}
			read, err := natscensus.ReadConnections(testwait.Context(t), c.census,
				natscensus.WithSeam(paged(c.options()), restartAtSecondPage(t, c, restarts, seen)))
			require.Equal(t, map[string]int{"n-2": restarts}, seen)
			if restarts == 3 {
				requirePartial(t, err, "n-2")
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.own(t), read)
		})
	}
}
