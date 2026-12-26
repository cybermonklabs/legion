//go:build unix

package testnats

import (
	"bytes"
	"testing"
	"time"
)

func TestPublishBoundaryRetainsCompleteHeldFrames(t *testing.T) {
	proxy := &Proxy{}
	held := proxy.Withhold("$KV.fixture.key", "")
	queue := &relayQueue{chunks: make(chan proxyChunk, 4)}
	operations := &clientOperations{}
	wire := []byte("HPUB $KV.fixture.key reply.1 18 21\r\nNATS/1.0\r\nX: a\r\n\r\nabc\r\n")
	for _, piece := range [][]byte{wire[:13], wire[13:41], wire[41:]} {
		if got := operations.split(piece, []*Withheld{held}, queue, time.Time{}); len(got) != 0 {
			t.Fatalf("held frame escaped: %q", got)
		}
	}
	got, err := held.PublishEvidence()
	if err != nil || len(got) != 1 || got[0].Subject != "$KV.fixture.key" || got[0].Reply != "reply.1" || string(got[0].Header) != "NATS/1.0\r\nX: a\r\n\r\n" || string(got[0].Data) != "abc" {
		t.Fatalf("held publish = %+v, %v", got, err)
	}
	got[0].Data[0] = 'z'
	got, err = held.PublishEvidence()
	if err != nil || string(got[0].Data) != "abc" {
		t.Fatal("held evidence aliases its reader")
	}
	held.Release()
	if released := <-queue.chunks; !bytes.Equal(released.data, wire) {
		t.Fatalf("released frame = %q, want %q", released.data, wire)
	}
	got, err = held.PublishEvidence()
	if err != nil || len(got) != 0 {
		t.Fatal("released work still appears held")
	}
	bad := &Withheld{ops: []withheldOp{{data: []byte("HPUB broken\r\n")}}}
	if _, err := bad.PublishEvidence(); err == nil {
		t.Fatal("accepted a malformed held frame")
	}
}

func TestPublishBoundaryPairsCompleteEvidenceWithoutChangingLegacyRecords(t *testing.T) {
	proxy := &Proxy{}
	complete := proxy.RecordPublishEvidence("$KV.fixture.")
	legacy := proxy.RecordPublishes("$KV.fixture.")
	queue := &relayQueue{chunks: make(chan proxyChunk, 8)}
	client := &clientOperations{}
	wire := append([]byte("HPUB $KV.fixture.key reply.1 12 14\r\nNATS/1.0\r\n\r\n"), 0, 255, '\r', '\n')
	wire = append(wire, []byte("PUB $KV.fixture.other reply.2 3\r\nxyz\r\n")...)
	var crossed []byte
	for _, piece := range [][]byte{wire[:17], wire[17:52], wire[52:]} {
		_, rules := proxy.relaying(false)
		crossed = append(crossed, client.split(piece, rules, queue, time.Time{})...)
	}
	if !bytes.Equal(crossed, wire) {
		t.Fatalf("recording changed client frames: %q", crossed)
	}
	if len(complete.Evidence()) != 2 || len(complete.Evidence()[0].Replies) != 0 {
		t.Fatal("complete requests were not recorded before their replies")
	}
	server := &clientOperations{server: true, inbox: func([]byte) string { return "" }}
	replies := []byte("MSG reply.2 1 9\r\n{\"seq\":8}\r\nMSG unrelated 1 1\r\nx\r\nMSG reply.1 1 9\r\n{\"seq\":7}\r\n")
	crossed = nil
	for _, piece := range [][]byte{replies[:19], replies[19:28], replies[28:50], replies[50:]} {
		_, rules := proxy.relaying(true)
		crossed = append(crossed, server.split(piece, rules, queue, time.Time{})...)
	}
	if !bytes.Equal(crossed, replies) {
		t.Fatalf("recording changed server frames: %q", crossed)
	}
	got := complete.Evidence()
	if len(got) != 2 || !bytes.Equal(got[0].Data, []byte{0, 255}) || got[0].Reply != "reply.1" || len(got[0].Replies) != 1 || string(got[0].Replies[0].Data) != `{"seq":7}` ||
		string(got[1].Data) != "xyz" || got[1].Reply != "reply.2" || len(got[1].Replies) != 1 || string(got[1].Replies[0].Data) != `{"seq":8}` {
		t.Fatalf("complete request/reply evidence = %+v", got)
	}
	got[0].Replies[0].Data[0] = 'x'
	if string(complete.Evidence()[0].Replies[0].Data) != `{"seq":7}` {
		t.Fatal("reply evidence aliases its reader")
	}
	for _, p := range legacy.Evidence() {
		if len(p.Data) != 0 || p.Reply != "" || len(p.Replies) != 0 {
			t.Fatal("legacy header recorder changed its payload or reply behavior")
		}
	}
}
