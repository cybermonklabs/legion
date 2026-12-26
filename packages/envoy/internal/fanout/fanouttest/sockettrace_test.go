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
