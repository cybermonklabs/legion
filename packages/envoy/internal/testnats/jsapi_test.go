package testnats

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A request sent as soon as RecordJSAPI returns is recorded under its program's prefix: the wrapper
// starts the recorder on a connection of its own before it returns. The recorder's own attribution
// rules are jsapitap's, and its tests hold them.
func TestARequestSentOnceRecordJSAPIReturnsIsRecorded(t *testing.T) {
	t.Parallel()
	_, uri := Start(t)
	recorder := RecordJSAPI(t, uri, "_INBOX.one")
	conn, err := nats.Connect(uri, nats.CustomInboxPrefix("_INBOX.one"))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	_, err = conn.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(Context(t)))
	require.NoError(t, recorder.Flush(testwait.Context(t)))
	require.Equal(t, map[string]int{"_INBOX.one": 1, "unattributed": 0}, recorder.Counts())
}
