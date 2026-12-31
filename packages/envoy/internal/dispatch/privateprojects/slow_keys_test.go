//go:build unix

package privateprojects

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func TestADeletedKeyGetsItsFirstWriteWhenEachAnswerTakesSevenTenths(t *testing.T) {
	r := newPublicRig(t)
	stored := func(key string) *nats.RawStreamMsg {
		t.Helper()
		message, err := r.admin.GetLastMsg("KV_"+topology.PrivateProjectsBucket,
			testnats.KVSubject(topology.PrivateProjectsBucket, key), nats.Context(testnats.Context(t)))
		require.NoError(t, err, "read %s from the private-projects stream's leader", key)
		return message
	}
	r.setVisibility(t, "ONE", "private")
	r.finishSwitch(t, "ONE")
	writer := r.restarted(t)
	writer.pass(t.Context())
	r.setVisibility(t, "ONE", "public")
	writer.pass(t.Context())
	deleted := stored("ONE")
	require.Equal(t, "DEL", deleted.Header.Get("KV-Operation"), "the public switch did not delete the old private entry")
	start := time.Now()
	r.setVisibility(t, "ONE", "private")
	row := r.newestRow(t, "ONE")
	proxy := testnats.StartProxy(t, r.server)
	r.server = proxy.URL()
	r.bucket = r.connect(t, "slow-delete-marker")
	writer = r.restarted(t)
	proxy.SetLatency(700 * time.Millisecond)
	writer.pass(t.Context())
	written := stored("ONE")
	require.Empty(t, written.Header.Get("KV-Operation"), "the first pass left the key deleted")
	require.Greater(t, written.Sequence, deleted.Sequence, "the first pass did not replace the deleted entry")
	require.Equal(t, row+" []", string(written.Data), "the first pass wrote a different switch or Slack channels")
	require.LessOrEqual(t, time.Since(start), 10*time.Second, "the deleted key's first write exceeded ten seconds after the switch")
	marker := stored(envoybustest.PrivateProjectsSyncedKey)
	require.Empty(t, marker.Header.Get("KV-Operation"), "the first pass left the list without its completion marker")
	require.Greater(t, marker.Sequence, written.Sequence, "the first pass did not complete the deleted key's write within its write window")
	require.Equal(t, row, r.newestRow(t, "ONE"), "an older deletion unnecessarily restarted the fresh switch")
}
