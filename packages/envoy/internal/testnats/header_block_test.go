package testnats_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type storedBlock struct {
	Subject string `json:"subject"`
	Header  []byte `json:"hdrs"`
	Data    []byte `json:"data"`
}

func (s storedBlock) String() string {
	return fmt.Sprintf("%s %q %q", s.Subject, s.Header, s.Data)
}

func TestPublishHeaderBlockStoresTheBlock(t *testing.T) {
	seed, public := testnats.User(t)
	_, uri := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: public})
	conn := testnats.Connect(t, uri, testnats.SeedOption(t, seed))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	const stream = "HEADER_BLOCKS"
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{"blocks.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create %s: %v", stream, err)
	}
	const subject = "blocks.planted"
	block := []byte("NATS/1.0\r\nNats-Msg-Id: planted\r\n\r\nX-Planted: 1\r\n\r\n")
	data := []byte("planted payload")

	testnats.PublishHeaderBlock(t, uri, seed, subject, block, data)

	stored := testwait.Until(t, stream+" to store the message published with a planted empty line", func() (storedBlock, bool) {
		reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+stream, []byte(`{"seq":1}`))
		if err != nil {
			return storedBlock{}, false
		}
		var answer struct {
			Message *storedBlock `json:"message"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Message == nil {
			return storedBlock{}, false
		}
		return *answer.Message, true
	})
	if stored.Subject != subject || !bytes.Equal(stored.Header, block) || !bytes.Equal(stored.Data, data) {
		t.Fatalf("%s stores %s, want %s %q %q", stream, stored, subject, block, data)
	}
}
