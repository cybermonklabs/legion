package kvpublish_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestAConditionalPublishKeepsTheWritersHeaders(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1))
	js, err := bus.JetStreamOn(conn)
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "HEADERS", Subjects: []string{"list.>"}, Replicas: 3})
	require.NoError(t, err)
	cluster.AwaitInterest(t, "list.ses_a")
	header := map[string][]string{"Envoy-List-Write": {"0123456789abcdef0123456789abcdef"}, "Envoy-List-Before": {"0"}}
	seq, err := kvpublish.UpdateHeaders(testnats.Context(t), conn, "HEADERS", "list.ses_a", []byte(" {\"topics\":[]}\n"), header, 0)
	require.NoError(t, err)
	header["Envoy-List-Write"][0] = "changed"
	got, err := js.GetMsg("HEADERS", seq)
	require.NoError(t, err)
	require.Equal(t, "0123456789abcdef0123456789abcdef", got.Header.Get("Envoy-List-Write"))
	require.Equal(t, []byte(" {\"topics\":[]}\n"), got.Data)
	_, err = kvpublish.UpdateHeaders(testnats.Context(t), conn, "HEADERS", "list.ses_a", []byte("wrong"), nil, 0)
	require.ErrorIs(t, err, jetstream.ErrKeyRevisionMismatch)
	last, err := js.GetLastMsg("HEADERS", "list.ses_a")
	require.NoError(t, err)
	require.Equal(t, seq, last.Sequence)
}

func TestADeleteNamesTheRevisionItsCallerRead(t *testing.T) {
	require.ErrorContains(t, kvpublish.Delete(t.Context(), nil, "$KV.envoy_example.k1", 0), "at revision 0")
}

func TestCallerHeadersCannotChangeTheWriteCondition(t *testing.T) {
	for _, name := range []string{"Nats-Expected-Last-Subject-Sequence", "nats-expected-last-subject-sequence", "Nats-Rollup", "KV-Operation", "kv-operation"} {
		t.Run(name, func(t *testing.T) {
			_, err := kvpublish.UpdateHeaders(t.Context(), nil, "HEADERS", "list.ses_a", nil, map[string][]string{name: {"0"}}, 1)
			require.Error(t, err)
		})
	}
}
