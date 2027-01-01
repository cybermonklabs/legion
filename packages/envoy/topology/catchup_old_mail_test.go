package topology_test

import (
	"reflect"
	"slices"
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
	carried := func(rows ...topology.Store) bool {
		return !slices.ContainsFunc(rows, func(row topology.Store) bool {
			return row.Name() == native.MailboxStream && !slices.ContainsFunc(row.Consumers, func(consumer topology.Consumer) bool {
				return reflect.DeepEqual(consumer, topology.CatchupOldMail())
			})
		})
	}
	bare := topology.Store{Stream: &nats.StreamConfig{Name: native.MailboxStream}}
	require.False(t, carried(bare), "control: a row without the reader")
	with := bare
	with.Consumers = []topology.Consumer{topology.CatchupOldMail()}
	require.True(t, carried(with), "control: a row with the reader")
	require.True(t, carried(topology.Declared()...))
}
