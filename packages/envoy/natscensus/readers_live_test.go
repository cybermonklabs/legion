package natscensus_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	wholeJSZ         = "/jsz?accounts=true&streams=true&consumers=true&direct-consumers=true&config=true"
	jszWithoutDirect = "/jsz?accounts=true&streams=true&consumers=true&config=true"
)

func liveStores() []nats.StreamConfig {
	return []nats.StreamConfig{
		{Name: "ORDERS", Subjects: []string{"orders.>"}, Storage: nats.MemoryStorage, Replicas: 3},
		{Name: "AUDIT", Subjects: []string{"audit.*"}, Storage: nats.MemoryStorage, Replicas: 3},
	}
}

func startHub(t *testing.T) (*testnats.Cluster, *nats.Conn) {
	t.Helper()
	hub := testnats.StartCluster(t, 3)
	nc := testnats.Connect(t, hub.URL())
	t.Cleanup(nc.Close)
	for _, config := range liveStores() {
		testnats.CreateStreamOn(t, nc, config)
	}
	return hub, nc
}

func serversOf(hub *testnats.Cluster) []string {
	servers := make([]string, len(hub.Servers))
	for i := range hub.Servers {
		servers[i] = hub.Name(i)
	}
	return servers
}

func createReader(t *testing.T, nc *nats.Conn, config server.ConsumerConfig) {
	t.Helper()
	request, err := json.Marshal(server.CreateConsumerRequest{Stream: "ORDERS", Config: config})
	require.NoError(t, err)
	require.NoError(t, testnats.AwaitReply(t, "create the consumer "+config.Name, func(wait time.Duration) error {
		msg, err := nc.Request("$JS.API.CONSUMER.CREATE.ORDERS."+config.Name, request, wait)
		if err != nil {
			return err
		}
		var answer struct {
			Error *nats.APIError `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			return err
		}
		if answer.Error != nil {
			return answer.Error
		}
		return nil
	}))
}

func monitored(t *testing.T, hub *testnats.Cluster, query string) []natscensus.JSZ {
	t.Helper()
	answers := make([]natscensus.JSZ, len(hub.Servers))
	for i, member := range hub.Servers {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, member.MonitorURL()+query, nil)
		require.NoError(t, err)
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		data, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, http.StatusOK, response.StatusCode, "%s", data)
		answers[i] = natscensus.JSZ{Server: hub.Name(i), Data: data}
	}
	return answers
}

func onlyReader(t *testing.T, found natscensus.StoredReaders) natscensus.StoredReader {
	t.Helper()
	require.Len(t, found.Readers, 1)
	return found.Readers[0]
}

func TestALiveHubsReaderFromBeforeTheRuleIsFound(t *testing.T) {
	t.Parallel()
	hub, nc := startHub(t)
	createReader(t, nc, server.ConsumerConfig{Name: "inbox", Durable: "inbox", DeliverSubject: "_INBOX.reader.1"})
	found, err := natscensus.FindStoredReaders(serversOf(hub), monitored(t, hub, wholeJSZ), unchanged())
	require.NoError(t, err)
	require.Empty(t, found.Readers)
	require.Len(t, found.Servers, 3)
	for i, answered := range found.Servers {
		require.Equal(t, hub.Name(i), answered.Name)
		require.NotEmpty(t, answered.ID)
	}

	createReader(t, nc, server.ConsumerConfig{Name: "copier", Durable: "copier", DeliverSubject: "audit.in"})
	found, err = natscensus.FindStoredReaders(serversOf(hub), monitored(t, hub, wholeJSZ), unchanged())
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	reader := onlyReader(t, found)
	require.Contains(t, serversOf(hub), reader.Server)
	reader.Server = ""
	require.Equal(t, natscensus.StoredReader{Account: "$G", Stream: "ORDERS", Name: "copier", DeliverSubject: "audit.in", Store: "AUDIT"}, reader)
}

func TestALiveHubsDirectReaderIsKnownToOneServerAlone(t *testing.T) {
	t.Parallel()
	hub, nc := startHub(t)
	createReader(t, nc, server.ConsumerConfig{Name: "tap", DeliverSubject: "audit.in", Direct: true})
	answers := monitored(t, hub, wholeJSZ)
	knows := func(answer natscensus.JSZ) bool { return strings.Contains(string(answer.Data), `"tap"`) }
	holder := slices.IndexFunc(answers, knows)
	require.GreaterOrEqual(t, holder, 0, "no server knows the direct reader")
	others := slices.Delete(slices.Clone(answers), holder, holder+1)
	require.False(t, slices.ContainsFunc(others, knows), "more than one server knows the direct reader")

	found, err := natscensus.FindStoredReaders(serversOf(hub), answers, unchanged())
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	require.Equal(t, natscensus.StoredReader{
		Server: hub.Name(holder), Account: "$G", Stream: "ORDERS", Name: "tap", DeliverSubject: "audit.in", Store: "AUDIT", Direct: true,
	}, onlyReader(t, found))

	_, err = natscensus.FindStoredReaders(serversOf(hub), others, unchanged())
	requireSilent(t, err, hub.Name(holder))
	_, err = natscensus.FindStoredReaders([]string{others[0].Server}, others[:1], unchanged())
	requirePartial(t, err, others[0].Server)
}

func TestALiveHubsReaderEndsByTheOperatorsPage(t *testing.T) {
	t.Parallel()
	hub, nc := startHub(t)
	createReader(t, nc, server.ConsumerConfig{Name: "copier", Durable: "copier", DeliverSubject: "audit.in"})
	createReader(t, nc, server.ConsumerConfig{Name: "tap", DeliverSubject: "audit.in", Direct: true})
	js, err := nc.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, js.DeleteConsumer("ORDERS", "copier"))
	require.ErrorIs(t, js.DeleteConsumer("ORDERS", "tap"), nats.ErrConsumerNotFound)
	hub.AwaitMetaApplied(t)
	found, err := natscensus.FindStoredReaders(serversOf(hub), monitored(t, hub, wholeJSZ), unchanged())
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	reader := onlyReader(t, found)
	require.Equal(t, "tap", reader.Name)

	holder := hub.Servers[hub.Member(reader.Server)]
	holder.Stop(t)
	holder.Start(t)
	hub.AwaitReady(t)
	found, err = natscensus.FindStoredReaders(serversOf(hub), monitored(t, hub, wholeJSZ), unchanged())
	require.NoError(t, err)
	require.Empty(t, found.Readers)
}

func TestALiveServersAnswerDoesNotShowThatDirectReadersWereLeftOut(t *testing.T) {
	t.Parallel()
	hub, nc := startHub(t)
	createReader(t, nc, server.ConsumerConfig{Name: "tap", DeliverSubject: "audit.in", Direct: true})
	_, err := natscensus.FindStoredReaders(serversOf(hub), monitored(t, hub, wholeJSZ), unchanged())
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	for _, answer := range monitored(t, hub, jszWithoutDirect) {
		var info server.JSInfo
		require.NoError(t, json.Unmarshal(answer.Data, &info))
		require.Zero(t, info.Consumers, "%s now counts a direct reader, so FindStoredReaders can refuse an answer that leaves it out", answer.Server)
	}
}

func TestALiveHubsDirectReaderIsFoundWhereOnlyTheDeployTakesItsSubject(t *testing.T) {
	t.Parallel()
	hub, nc := startHub(t)
	_, err := nc.SubscribeSync("ledger.in")
	require.NoError(t, err)
	createReader(t, nc, server.ConsumerConfig{Name: "tap", DeliverSubject: "ledger.in", Direct: true})
	answers := monitored(t, hub, wholeJSZ)
	require.True(t, slices.ContainsFunc(answers, func(answer natscensus.JSZ) bool { return strings.Contains(string(answer.Data), `"tap"`) }))

	found, err := natscensus.FindStoredReaders(serversOf(hub), answers, unchanged())
	require.NoError(t, err, "control: no store takes the subject before the deploy")
	require.Empty(t, found.Readers)

	found, err = natscensus.FindStoredReaders(serversOf(hub), answers, []natscensus.Store{{Account: "$G", Name: "AUDIT", Subjects: []string{"audit.*", "ledger.>"}}})
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	reader := onlyReader(t, found)
	require.True(t, reader.AfterDeploy)
	require.True(t, reader.Direct)
	require.Equal(t, "tap", reader.Name)
	require.Equal(t, "AUDIT", reader.Store)
}

func TestTheCensusLoginsAnswersKeepTheAccountsApart(t *testing.T) {
	t.Parallel()
	hub := testnats.StartClusterConfig(t, 3, fmt.Sprintf(`accounts {
  "$SYS" { users = [ { user: %q, password: %q, permissions: %s } ] }
  %s { jetstream: enabled, users = [ { user: "alpha", password: %q } ] }
  %s { jetstream: enabled, users = [ { user: "beta", password: %q } ] }
}
no_auth_user: "alpha"
`, censusUser, fixturePassword, permissionsOf(natsgrant.HoldCensus()), alpha, fixturePassword, beta, fixturePassword))
	stores := liveStores()
	inAlpha := testnats.Connect(t, hub.URL(), nats.UserInfo("alpha", fixturePassword))
	t.Cleanup(inAlpha.Close)
	inBeta := testnats.Connect(t, hub.URL(), nats.UserInfo("beta", fixturePassword))
	t.Cleanup(inBeta.Close)
	testnats.CreateStreamOn(t, inAlpha, stores[0])
	testnats.CreateStreamOn(t, inBeta, stores[0])
	testnats.CreateStreamOn(t, inBeta, stores[1])
	createReader(t, inAlpha, server.ConsumerConfig{Name: "in-alpha", Durable: "in-alpha", DeliverSubject: "audit.in"})
	declared := []natscensus.Store{{Account: beta, Name: "AUDIT", Subjects: []string{"audit.*"}}}

	census, err := nats.Connect(hub.Servers[0].URL(), nats.NoReconnect(), nats.UserInfo(censusUser, fixturePassword), nats.CustomInboxPrefix(natsgrant.HoldCensusInbox))
	require.NoError(t, err)
	t.Cleanup(census.Close)
	answers := pinged(t, census, len(hub.Servers))
	require.True(t, slices.ContainsFunc(answers, func(answer natscensus.JSZ) bool { return strings.Contains(string(answer.Data), `"in-alpha"`) }))
	found, err := natscensus.FindStoredReaders(serversOf(hub), answers, declared)
	require.NoError(t, err)
	require.Empty(t, found.Readers)

	createReader(t, inBeta, server.ConsumerConfig{Name: "in-beta", DeliverSubject: "audit.in", Direct: true})
	found, err = natscensus.FindStoredReaders(serversOf(hub), pinged(t, census, len(hub.Servers)), declared)
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	reader := onlyReader(t, found)
	require.Equal(t, beta, reader.Account)
	require.Equal(t, "in-beta", reader.Name)
	require.True(t, reader.Direct)
}

func pinged(t *testing.T, census *nats.Conn, servers int) []natscensus.JSZ {
	t.Helper()
	request, err := json.Marshal(server.JSzOptions{Accounts: true, Streams: true, Consumer: true, DirectConsumer: true, Config: true})
	require.NoError(t, err)
	inbox := census.NewInbox()
	sub, err := census.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, census.PublishRequest(natsgrant.HoldCensusJsz, inbox, request))
	answers := make([]natscensus.JSZ, servers)
	for i := range answers {
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err, "answer %d of %d", i+1, servers)
		var answer struct {
			Server struct {
				Name string `json:"name"`
			} `json:"server"`
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer))
		answers[i] = natscensus.JSZ{Server: answer.Server.Name, Data: answer.Data}
	}
	return answers
}
