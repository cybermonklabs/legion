package topology_test

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// The retirement bucket, as the provisioning makes it from its row and as it corrects a plain
// bucket of the same name, keeps the record its key holds: the hub refuses the key a second write
// and a delete or purge marker, from a user that may publish anything, and refuses the stream a
// purge. The control is the plain bucket itself, whose key takes a second write.
func TestTheRetirementBucketKeepsTheRecordItsKeyHolds(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	row := rowNamed(t, "KV_"+topology.RetirementsBucket)
	plain := row
	plain.WriteOnce = false
	key := "$KV." + topology.RetirementsBucket + "." + topology.RetirementKey
	js := jetStreamOn(t, h.cluster.URL())
	publish := func(value string, header nats.Header) error {
		t.Helper()
		_, err := js.PublishMsg(&nats.Msg{Subject: key, Data: []byte(value), Header: header})
		return err
	}
	requireKept := func(value string) {
		t.Helper()
		for name, header := range map[string]nats.Header{
			"a second write":  nil,
			"a delete marker": {"KV-Operation": {"DEL"}},
			"a purge marker":  {"KV-Operation": {"PURGE"}, nats.MsgRollup: {nats.MsgRollupSubject}},
		} {
			if err := publish("another", header); err == nil {
				t.Errorf("the bucket took %s of its key", name)
			}
		}
		if err := js.PurgeStream(row.Name()); err == nil {
			t.Error("the bucket's stream took a purge")
		}
		held, err := js.GetLastMsg(row.Name(), key, nats.DirectGet())
		if err != nil || string(held.Data) != value {
			t.Fatalf("a direct get of the key = %v, %v; want %q", held, err, value)
		}
		if differences := h.check(t, []topology.Store{row}); len(differences) > 0 {
			t.Fatalf("the hub's bucket differs from its row: %v", differences)
		}
	}

	h.applied(t, []topology.Store{row})
	if err := publish("retired", nil); err != nil {
		t.Fatalf("the key's one write: %v", err)
	}
	requireKept("retired")

	h.deleteStream(t, row.Name())
	h.applied(t, []topology.Store{plain})
	for _, value := range []string{"first", "second"} {
		if err := publish(value, nil); err != nil {
			t.Fatalf("control: the plain bucket refused its key's %s write: %v", value, err)
		}
	}
	h.applied(t, []topology.Store{row})
	requireKept("second")
}
