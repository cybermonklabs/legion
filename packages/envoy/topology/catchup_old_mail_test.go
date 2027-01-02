package topology_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestTheReaderOfOldMailIsDeclaredForThreeServersWithoutASearch(t *testing.T) {
	t.Parallel()
	require.Equal(t, nats.ConsumerConfig{
		Durable: "catchup-old-mail", DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy,
		ReplayPolicy: nats.ReplayInstantPolicy, Replicas: 3, MemoryStorage: true,
	}, topology.CatchupOldMail().Config)
}

func TestARowOfTheMailboxesCarriesTheReaderOfOldMail(t *testing.T) {
	t.Parallel()
	require.Equal(t, []topology.Consumer{topology.CatchupOldMail()}, rowNamed(t, native.MailboxStream).Consumers)
}
