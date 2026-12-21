//go:build natslive

package testnats

import (
	"context"
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRestoreStreamRetriesAnUndeliveredChunkAndRestoresTheSnapshot(t *testing.T) {
	const stream = "RESTORE_RETRY"
	conn, js, snap := snapshotForRestore(t, stream)
	if err := js.DeleteStream(stream); err != nil {
		t.Fatal(err)
	}
	_, server, accountName := connectedServer(t, conn)
	account, err := server.LookupAccount(accountName)
	if err != nil {
		t.Fatal(err)
	}
	// Mapping the upload away from its real subscription makes the server reject the
	// first chunk without consuming it; replacing an accepted chunk's reply would duplicate it.
	upload := "$JS.SNAPSHOT.RESTORE." + stream + ".*"
	if err := account.AddMapping(upload, "restore.no.responders"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { account.RemoveMapping(upload) })

	proxy := StartProxy(t, URL(t))
	through := Connect(t, proxy.URL())
	recorded := proxy.RecordAnswers("", "")
	ctx := Context(t)
	finished := make(chan error, 1)
	go func() { finished <- RestoreStream(ctx, through, stream, snap) }()
	answers := testwait.Until(t, "the server to reject the first restore chunk without delivering it", func() ([]Answer, bool) {
		answers := recorded.Answers()
		return answers, len(answers) >= 2
	})
	header, err := natsgo.DecodeHeadersMsg(answers[1].Header)
	if err != nil || header.Get("Status") != "503" || len(answers[1].Data) != 0 {
		t.Fatalf("first chunk reply: headers %q, body %q, decode error %v; want no responders", answers[1].Header, answers[1].Data, err)
	}
	account.RemoveMapping(upload)
	if err := testwait.Receive(t, "the restore to finish after its upload subject becomes reachable", finished); err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 || info.State.FirstSeq != 41 || info.State.LastSeq != 41 {
		t.Fatalf("restored state: %+v; want one message at sequence 41", info.State)
	}
	msg, err := js.GetMsg(stream, 41)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Sequence != 41 || msg.Subject != "restore.body" || string(msg.Data) != "the snapshotted body" {
		t.Fatalf("restored message: %+v; want restore.body at sequence 41 holding the snapshotted body", msg)
	}
	ack, err := js.Publish("restore.body", []byte("after the restore"))
	if err != nil || ack.Sequence != 42 {
		t.Fatalf("publish after the restore: %+v, %v; want sequence 42", ack, err)
	}
}

func TestRestoreStreamReturnsRefusalsAndUnansweredChunkFailuresWithoutRetrying(t *testing.T) {
	t.Run("an existing stream is refused", func(t *testing.T) {
		const stream = "RESTORE_REFUSED"
		_, js, snap := snapshotForRestore(t, stream)
		proxy := StartProxy(t, URL(t), ProxyRecordSubjects())
		through := Connect(t, proxy.URL())
		proxy.TakeSubjects(t)
		err := RestoreStream(Context(t), through, stream, snap)
		if err == nil || !strings.Contains(err.Error(), `"err_code":10130`) {
			t.Fatalf("restore over an existing stream: %v; want the server's stream-name-in-use refusal", err)
		}
		if subjects := proxy.TakeSubjects(t); len(subjects) != 1 || subjects[0] != "$JS.API.STREAM.RESTORE."+stream {
			t.Fatalf("restore requests: %v; want one refused start and no upload", subjects)
		}
		msg, err := js.GetMsg(stream, 41)
		if err != nil {
			t.Fatal(err)
		}
		if msg.Sequence != 41 || string(msg.Data) != "the snapshotted body" {
			t.Fatalf("message after the refused restore: %+v; want the original body at sequence 41", msg)
		}
	})

	t.Run("a chunk refusal ends the upload", func(t *testing.T) {
		const stream = "RESTORE_CHUNK_REFUSED"
		_, js, snap := snapshotForRestore(t, stream)
		if err := js.DeleteStream(stream); err != nil {
			t.Fatal(err)
		}
		proxy := StartProxy(t, URL(t), ProxyRecordSubjects())
		through := Connect(t, proxy.URL())
		proxy.TakeSubjects(t)
		proxy.StaleAnswers("", string(snap.chunks[0]), 1, Answer{
			Data: []byte(`{"type":"io.nats.jetstream.api.v1.stream_create_response","error":{"code":500,"err_code":10062,"description":"restore failed: snapshot storage unavailable"}}`),
		})
		err := RestoreStream(Context(t), through, stream, snap)
		if err == nil || !strings.Contains(err.Error(), "snapshot storage unavailable") {
			t.Fatalf("restore whose chunk was refused: %v; want the chunk's restore error", err)
		}
		if err := through.FlushWithContext(Context(t)); err != nil {
			t.Fatal(err)
		}
		subjects := proxy.TakeSubjects(t)
		if len(subjects) != 2 || subjects[0] != "$JS.API.STREAM.RESTORE."+stream || !strings.HasPrefix(subjects[1], "$JS.SNAPSHOT.RESTORE."+stream+".") {
			t.Fatalf("restore requests: %v; want one start and one refused chunk, with no retransmission or end of data", subjects)
		}
	})

	t.Run("a consumed chunk with a lost acknowledgement is not sent again", func(t *testing.T) {
		const stream = "RESTORE_UNANSWERED"
		_, js, snap := snapshotForRestore(t, stream)
		if err := js.DeleteStream(stream); err != nil {
			t.Fatal(err)
		}
		proxy := StartProxy(t, URL(t), ProxyRecordSubjects())
		through := Connect(t, proxy.URL())
		proxy.TakeSubjects(t)
		lost := proxy.LoseAnswers("", string(snap.chunks[0]), 1, 0)
		ctx, cancel := context.WithCancel(Context(t))
		defer cancel()
		finished := make(chan error, 1)
		go func() { finished <- RestoreStream(ctx, through, stream, snap) }()
		testwait.Receive(t, "the proxy to drop the consumed chunk's acknowledgement", lost.Lost())
		cancel()
		if err := testwait.Receive(t, "the unanswered restore to return its context error", finished); !errors.Is(err, context.Canceled) {
			t.Fatalf("restore with a lost chunk acknowledgement: %v; want context canceled", err)
		}
		if err := through.FlushWithContext(Context(t)); err != nil {
			t.Fatal(err)
		}
		subjects := proxy.TakeSubjects(t)
		if len(subjects) != 2 || subjects[0] != "$JS.API.STREAM.RESTORE."+stream || !strings.HasPrefix(subjects[1], "$JS.SNAPSHOT.RESTORE."+stream+".") {
			t.Fatalf("restore requests: %v; want one start and one chunk, with no retransmission or end of data", subjects)
		}
	})
}

func snapshotForRestore(t *testing.T, stream string) (*natsgo.Conn, natsgo.JetStreamContext, StreamSnapshot) {
	t.Helper()
	conn := Connect(t, URL(t))
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: stream, Subjects: []string{"restore.body"}, Storage: natsgo.FileStorage, FirstSeq: 41,
	}); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish("restore.body", []byte("the snapshotted body"))
	if err != nil || ack.Sequence != 41 {
		t.Fatalf("publish the snapshot's message: %+v, %v; want sequence 41", ack, err)
	}
	snap, err := SnapshotStream(Context(t), conn, stream)
	if err != nil {
		t.Fatal(err)
	}
	return conn, js, snap
}
