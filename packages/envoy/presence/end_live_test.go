//go:build natslive

package presence_test

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/presence"
)

// A program that starts again under its stored id keeps its record when the goodbye of its last process comes late,
// and a goodbye after the newest record still removes it.
func TestALateGoodbyeSparesTheRecordOfTheNextProcess(t *testing.T) {
	t.Parallel()
	r := startRigOnOneServer(t)
	const sid, id = "ses_a", "kept-id"
	r.write(t, sid, id)
	heard := testwait.Now()
	next := r.write(t, sid, id)

	require.NoError(t, presence.End(testnats.Context(t), r.conn, sid, id, heard))
	session, err := presence.ReadSession(testnats.Context(t), r.js, sid)
	require.NoError(t, err)
	require.Len(t, session.Entries, 1, "the late goodbye removed the record of the next process")
	require.Equal(t, next.Revision, session.Entries[0].Revision)

	require.NoError(t, presence.End(testnats.Context(t), r.conn, sid, id, testwait.Now()))
	session, err = presence.ReadSession(testnats.Context(t), r.js, sid)
	require.NoError(t, err)
	require.Empty(t, session.Entries, "a goodbye after the newest record left it")
}

// A record that comes between the look and the delete of a goodbye stays: the delete names the record that the look
// saw, and the server's word that a newer one stands is no failure.
func TestAGoodbyeSparesARecordThatComesWhileItRuns(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", nil, true)
	stream, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(stream.Close)
	client, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(client.Close)
	const sid, id = "ses_a", "kept-id"
	message := processMessage(t, sid, id)
	answers := func(subject string, answer map[string]any) {
		t.Helper()
		raw, err := json.Marshal(answer)
		require.NoError(t, err)
		_, err = stream.Subscribe(subject, func(asked *natsgo.Msg) {
			if expected := asked.Header.Get(jetstream.ExpectedLastSubjSeqHeader); subject == message.Subject && expected != "7" {
				t.Errorf("the delete names the record %q, want the one that the look saw", expected)
			}
			_ = asked.Respond(raw)
		})
		require.NoError(t, err)
	}
	answers("$JS.API.STREAM.MSG.GET."+presenceStream, map[string]any{"message": map[string]any{
		"subject": message.Subject, "seq": 7, "data": message.Data, "time": testwait.Now().Add(-time.Minute),
	}})
	answers(message.Subject, map[string]any{"error": map[string]any{
		"code": 400, "err_code": jetstream.JSErrCodeStreamWrongLastSequence, "description": "wrong last sequence: 8",
	}})
	require.NoError(t, stream.FlushWithContext(testnats.Context(t)))

	require.NoError(t, presence.End(testnats.Context(t), client, sid, id, testwait.Now()))
}
