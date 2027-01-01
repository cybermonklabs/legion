package outbox

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnatsstream"
)

func dumpLateStream(t *testing.T, conn *natsgo.Conn) {
	time.Sleep(5 * time.Second)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Logf("DIAG jetstream: %v", err)
		return
	}
	stream, err := js.Stream(t.Context(), testnatsstream.NotificationsStream)
	if err != nil {
		t.Logf("DIAG stream: %v", err)
		return
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Logf("DIAG info: %v", err)
		return
	}
	t.Logf("DIAG last seq %d", info.State.LastSeq)
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := stream.GetMsg(t.Context(), seq)
		if err != nil {
			t.Logf("DIAG seq %d: %v", seq, err)
			continue
		}
		t.Logf("DIAG seq %d subject %s msgid %q batch %q/%q len %d", seq, msg.Subject, msg.Header.Get("Nats-Msg-Id"), msg.Header.Get("Nats-Batch-Id"), msg.Header.Get("Nats-Batch-Sequence"), len(msg.Data))
	}
}
