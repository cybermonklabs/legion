package fanouttest

import (
	"bytes"
	"testing"
)

func TestSocketTraceDeliveriesRetainRawFramesAndConnections(t *testing.T) {
	s := &SocketTrace{conns: 2}
	first := []byte("HMSG $KV.fixture.key 1 18 21\r\nNATS/1.0\r\nX: a\r\n\r\nabc\r\n")
	s.record(1, true, first[:19])
	s.record(2, true, []byte("MSG $KV.fixture.other 2 2\r\nxy\r\n"))
	s.record(1, true, first[19:])
	s.record(1, true, []byte("MSG $KV.fixture.partial 1 3\r\na"))
	got := s.Deliveries()
	if len(got) != 2 || got[0].Conn != 2 || got[0].Subject != "$KV.fixture.other" || string(got[0].Data) != "xy" || got[1].Conn != 1 || got[1].Subject != "$KV.fixture.key" || string(got[1].Header) != "NATS/1.0\r\nX: a\r\n\r\n" || string(got[1].Data) != "abc" || got[0].Read >= got[1].Read {
		t.Fatalf("complete deliveries = %+v", got)
	}
	got[1].Header[0] = 'x'
	if !bytes.Equal(s.Deliveries()[1].Header, []byte("NATS/1.0\r\nX: a\r\n\r\n")) {
		t.Fatal("delivery evidence aliases its reader")
	}
	before := len(s.Deliveries())
	s.record(1, true, []byte("bc\r\n"))
	got = s.Deliveries()
	if len(got) != before+1 || got[2].Subject != "$KV.fixture.partial" || string(got[2].Data) != "abc" {
		t.Fatalf("completed split delivery = %+v", got)
	}
}

func TestSocketTraceBarrierClosesExactReceivedPrefix(t *testing.T) {
	s := &SocketTrace{conns: 1}
	s.record(1, false, []byte("PING\r\n"))
	s.record(1, true, []byte("PONG\r\n"))
	mark := s.Mark()
	s.record(1, false, []byte("PUB request reply 6\r\nPONG\r\n\r\nPING\r\n"))
	first := []byte("MSG before 1 1\r\na\r\nPONG\r\n")
	s.record(1, true, first[:len(first)-2])
	if _, err := s.Barrier(mark); err == nil {
		t.Fatal("an incomplete PONG closed the prefix")
	}
	s.record(1, true, append(first[len(first)-2:], []byte("MSG after 1 3\r\nx")...))
	barrier, err := s.Barrier(mark)
	if err != nil || barrier.Conn != 1 || barrier.Wrote != 2 || barrier.Read != 4 || barrier.ReceivedBytes != 6+len(first) {
		t.Fatalf("exact barrier = %+v: %v", barrier, err)
	}
	s.record(1, true, []byte("yz\r\n"))
	deliveries := s.Deliveries()
	if len(deliveries) != 2 || deliveries[0].End >= barrier.ReceivedBytes || deliveries[1].End <= barrier.ReceivedBytes {
		t.Fatalf("deliveries did not retain both sides of the closed prefix: %+v", deliveries)
	}
	s.conns++
	if _, err := s.Barrier(mark); err == nil {
		t.Fatal("a reconnected trace qualified one ordered connection")
	}
}

func TestSocketTraceBarrierCannotUsePayloadControlWords(t *testing.T) {
	s := &SocketTrace{conns: 1}
	s.record(1, false, []byte("PUB subject reply 6\r\nPING\r\n\r\n"))
	s.record(1, true, []byte("MSG subject 1 6\r\nPONG\r\n\r\n"))
	if _, err := s.Barrier(0); err == nil {
		t.Fatal("message payload control words fabricated a barrier")
	}
}
