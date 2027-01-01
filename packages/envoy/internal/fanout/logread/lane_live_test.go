//go:build natslive

package logread

import (
	"bytes"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestLiveReaderReadsStoredLaneHeaderBlock(t *testing.T) {
	rig := newLiveRig(t)
	seed, _ := testnats.User(t)
	block := []byte("NATS/1.0\r\nNats-Msg-Id: planted\r\n\r\nNats-Stream: PLANTED\r\n\r\n")
	rig.publish(t, 1)
	testnats.PublishHeaderBlock(t, rig.conn.ConnectedUrl(), seed, "notifications.envoy.notice.project.session", block, []byte("body"))
	after, err := rig.js.PublishMsg(testwait.Context(t), &nats.Msg{Subject: "notifications.normal", Data: []byte("ordinary")})
	if err != nil {
		t.Fatal(err)
	}
	if after.Sequence != 3 {
		t.Fatalf("the message after the lane's has number %d, want 3: the stream has not stored the lane's", after.Sequence)
	}
	r := openReader(t, rig, 2)
	got, err := r.Next(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.HeaderBlock, block) {
		t.Fatalf("stored header block = %q, want %q", got.HeaderBlock, block)
	}
	if got.Header["Nats-Stream"] != nil {
		t.Fatalf("delivered headers were replaced by a stored decode: %v", got.Header)
	}
	got, err = r.Next(testwait.Context(t))
	if err != nil || got.HeaderBlock != nil {
		t.Fatalf("ordinary message carries stored block: %+v %v", got, err)
	}
}
