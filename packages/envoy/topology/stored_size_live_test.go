//go:build natslive

package topology_test

import (
	"encoding/json"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// Each message a file-store stream stores grows the stream's stored bytes by StoredRecordBytes of
// its subject, its header block as the stream stores it and its data: with no header, with a header
// and a body, and with a header and no body, as a fan-out marker is stored.
func TestTheStoredSizeMatchesTheBytesTheServerStores(t *testing.T) {
	t.Parallel()
	const stream = "STORED_SIZE"
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	s, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{Name: stream, Subjects: []string{"stored.>"}, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("create %s: %v", stream, err)
	}
	storedBytes := func() uint64 {
		t.Helper()
		info, err := s.Info(testnats.Context(t))
		if err != nil {
			t.Fatalf("read %s's information: %v", stream, err)
		}
		return info.State.Bytes
	}
	for _, row := range []struct {
		name    string
		subject string
		header  natsgo.Header
		data    []byte
	}{
		{name: "no header and no body", subject: "stored.empty"},
		{name: "no header and a body", subject: "stored.body", data: []byte(strings.Repeat("b", 1024))},
		{name: "a header and a body", subject: "stored.header.body", header: natsgo.Header{"Nats-Msg-Id": {"copy-1"}, "Envoy-Marker": {"registration"}}, data: []byte(`{"v":1}`)},
		{name: "a header and no body", subject: "stored.session." + strings.Repeat("s", 200) + ".ctx", header: natsgo.Header{"Envoy-Marker": {"term"}, "Envoy-Fence-Seq": {"18446744073709551615"}, "Envoy-Nonce": {strings.Repeat("0", 32)}}},
	} {
		before := storedBytes()
		ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: row.subject, Header: row.header, Data: row.data})
		if err != nil {
			t.Fatalf("%s: store the message: %v", row.name, err)
		}
		grew := storedBytes() - before
		header, data := storedRecord(t, conn, stream, ack.Sequence)
		if (len(row.header) == 0) != (len(header) == 0) {
			t.Fatalf("%s: the stream stored a header block of %d bytes for a message with %d header keys", row.name, len(header), len(row.header))
		}
		if want := topology.StoredRecordBytes(len(row.subject), len(header), len(data)); grew != uint64(want) {
			t.Errorf("%s: the stream's stored bytes grew by %d for a %d-byte subject, a %d-byte header block and %d data bytes; StoredRecordBytes counts %d",
				row.name, grew, len(row.subject), len(header), len(data), want)
		}
	}
}

// storedRecord is the header block and the data of the message at seq in stream, as the stream
// stores them, read through STREAM.MSG.GET, whose answer carries both unparsed.
func storedRecord(t *testing.T, conn *natsgo.Conn, stream string, seq uint64) (header, data []byte) {
	t.Helper()
	request, err := json.Marshal(map[string]uint64{"seq": seq})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := conn.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.MSG.GET."+stream, request)
	if err != nil {
		t.Fatalf("get message %d of %s: %v", seq, stream, err)
	}
	var answer struct {
		Message *struct {
			Header []byte `json:"hdrs"`
			Data   []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Message == nil {
		t.Fatalf("message %d of %s: answer %s: %v", seq, stream, reply.Data, err)
	}
	return answer.Message.Header, answer.Message.Data
}
