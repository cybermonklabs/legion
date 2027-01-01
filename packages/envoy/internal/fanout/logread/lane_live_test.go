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

func TestLiveReaderTellsTheFirstNameAndARoleCopyBothWays(t *testing.T) {
	rig := newLiveRig(t)
	const agent, event = "notifications.agent.ses_c", "notifications.dispatch.issue.PRIV.PRIV-1.updated"
	stored := []struct {
		header   nats.Header
		first    string
		roleCopy bool
	}{
		{nil, agent, false},
		{nats.Header{"Envoy-Origin-Subject": {event}, "Envoy-Role-Copy": {"1"}}, event, true},
		{nats.Header{nats.MsgIdHdr: {agent + ":handover:evt-1"}}, "", false},
	}
	for _, row := range stored {
		if _, err := rig.js.PublishMsg(testwait.Context(t), &nats.Msg{Subject: agent, Header: row.header, Data: []byte("body")}); err != nil {
			t.Fatal(err)
		}
	}
	r := openReader(t, rig, 1)
	for i, row := range stored {
		delivered, err := r.Next(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		read, err := r.Get(testwait.Context(t), uint64(i+1))
		if err != nil {
			t.Fatal(err)
		}
		if delivered.First != row.first || delivered.RoleCopy != row.roleCopy || read.First != row.first || read.RoleCopy != row.roleCopy {
			t.Errorf("message %d under %v: first name %q and role copy %t when delivered, %q and %t when read; want %q and %t",
				i+1, row.header, delivered.First, delivered.RoleCopy, read.First, read.RoleCopy, row.first, row.roleCopy)
		}
	}
}
