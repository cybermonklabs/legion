package topology_test

import (
	"reflect"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestTheIdentityOfTheSessionRecords(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	h := &identityHub{conn: conn, js: js, row: withStream(rowNamed(t, "KV_"+topology.SessionRecordsBucket), func(c *nats.StreamConfig) { c.Replicas, c.MaxBytes = 1, 1<<20 })}
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"IsMadeWithTheStoreAndKeptByTheNextApply", h.madeAndKept},
		{"IsMadeByCreateOnly", h.madeByCreateOnly},
		{"StaysWithTheRecoveryKeysAndNoOtherUndeclaredOne", h.staysWithTheRecoveryKeys},
		{"IsGivenBesideARecord", h.givenBesideARecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Cleanup(func() { h.remove(t) })
			row.run(t)
		})
	}
}

func (h *identityHub) givenBesideARecord(t *testing.T) {
	h.makeWithout(t)
	if _, err := h.js.Publish("$KV."+topology.SessionRecordsBucket+".session.one", []byte("written before the identity")); err != nil {
		t.Fatalf("write a record: %v", err)
	}
	before, last := h.entries(t)
	h.apply(t, h.changed(identityField))
	h.identity(t)
	after, lastAfter := h.entries(t)
	if len(before) != 1 || !reflect.DeepEqual(after, before) || lastAfter != last {
		t.Fatalf("after Apply the store holds %v up to %d, want the one record %v up to %d", after, lastAfter, before, last)
	}
}
