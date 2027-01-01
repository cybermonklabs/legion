//go:build natslive

package kvpublish_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestARepeatOfAMessageIDIsStoredOnce(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1))
	js, err := bus.JetStreamOn(conn)
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "ONCE", Subjects: []string{"once.>"}, Replicas: 3})
	require.NoError(t, err)
	cluster.AwaitInterest(t, "once.a")
	once := func(id, value string) uint64 {
		t.Helper()
		seq, err := kvpublish.Once(testnats.Context(t), conn, "ONCE", "once.a", id, []byte(value))
		require.NoError(t, err)
		return seq
	}
	require.Equal(t, uint64(1), once("word.1", "first"))
	require.Equal(t, uint64(1), once("word.1", "first"))
	require.Equal(t, uint64(2), once("word.2", "first"), "another id on a subject that holds a message")
	require.Equal(t, uint64(1), once("word.1", "first"), "a repeat behind a later message")
	stored, err := js.GetMsg("ONCE", 1)
	require.NoError(t, err)
	require.Equal(t, nats.Header{nats.MsgIdHdr: {"word.1"}}, stored.Header)
	require.Equal(t, "first", string(stored.Data))

	_, err = kvpublish.Once(testnats.Context(t), conn, "ONCE", "once.a", "", []byte("without an id"))
	require.Error(t, err)
	info, err := js.StreamInfo("ONCE")
	require.NoError(t, err)
	require.Equal(t, uint64(2), info.State.LastSeq)
}
