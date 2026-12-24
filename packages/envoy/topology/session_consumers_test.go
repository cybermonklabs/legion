package topology_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/topology"
)

// The session consumers' row takes a key TTL, the 30 days envoy_known_sessions keeps a session
// (session.KnownSessionRetention), which consumernames writes on every record (RecordTTL) and
// renews at half of (RecordRenewAge): its rendered stream allows a per-message TTL, with no age and
// no subject delete-marker TTL, and is the only row that does; consumernames creates the bucket
// with the row's own configuration (SessionBucketConfig, as the topology apply makes it). Run with
// the row before this change, which allowed no per-message TTL, or a consumernames that writes
// another TTL, the test fails.
func TestTheSessionConsumersRowTakesAThirtyDayKeyTTL(t *testing.T) {
	t.Parallel()
	if consumernames.RecordTTL != session.KnownSessionRetention || 2*consumernames.RecordRenewAge != consumernames.RecordTTL {
		t.Fatalf("consumernames writes a record TTL of %s, renewed at %s; want session.KnownSessionRetention, %s, renewed at half of it",
			consumernames.RecordTTL, consumernames.RecordRenewAge, session.KnownSessionRetention)
	}
	name := "KV_" + topology.SessionConsumersBucket
	row := rowNamed(t, name)
	config := row.Config()
	if !config.AllowMsgTTL || config.MaxAge != 0 || config.SubjectDeleteMarkerTTL != 0 {
		t.Fatalf("%s renders a per-message TTL %v, an age %s and a delete-marker TTL %s; want true, 0 and 0", name, config.AllowMsgTTL, config.MaxAge, config.SubjectDeleteMarkerTTL)
	}
	for _, store := range topology.Declared() {
		if store.Name() != name && store.Config().AllowMsgTTL {
			t.Errorf("%s renders a per-message TTL, which only %s's writers set", store.Name(), name)
		}
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	var want jetstream.StreamConfig
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if made := consumernames.SessionBucketConfig(config.Replicas); !reflect.DeepEqual(made, want) {
		t.Fatalf("consumernames creates %s with\n%+v\nthe row renders\n%+v", name, made, want)
	}
}

// The session consumers' row sizes each record of a session or a listener durable by consumernames'
// own bounds: the subject of the longest key, a listener durable's (DurableKey of a 223-byte
// machine id escaped in three), the expected-revision header with the Nats-TTL of RecordTTL, and a
// value of at most MaxRecordBytes, in nats-server 2.15.3's file store record; it counts them only
// once the writer cutoff read passes, as 10 × 35,413 session records and 29,140 listener durables'
// records; and it names the topology apply as the bucket's maker and every listener as a writer.
// Run with a MaxRecordBytes or a TTL the row does not state, or the row's earlier writer text ("the
// operator alone"), the test fails.
func TestTheSessionConsumersRowSizesItsRecordsByConsumernamesBounds(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "KV_"+topology.SessionConsumersBucket)
	key := consumernames.DurableKey("listener-" + strings.Repeat("#", 223))
	subject := len("$KV." + topology.SessionConsumersBucket + "." + key)
	header := len("NATS/1.0\r\n") + len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n") + len("Nats-TTL: "+consumernames.RecordTTL.String()+"\r\n") + len("\r\n")
	want := strconv.Itoa(22 + subject + 4 + header + consumernames.MaxRecordBytes + 8)
	records := row.Sizing.Terms[0]
	if records.Size.Value != want {
		t.Errorf("the row sizes a record at %q bytes, want %s from consumernames' key, TTL and MaxRecordBytes", records.Size.Value, want)
	}
	if records.Count == nil || records.Count.Value != "" || !strings.Contains(records.Count.Owed, "writer cutoff") ||
		!strings.Contains(records.Count.Owed, "10 × 35,413") || !strings.Contains(records.Count.Owed, "29,140") {
		t.Errorf("the row's record count is %+v, want it owed to the writer cutoff read, then 10 × 35,413 plus 29,140", records.Count)
	}
	if len(row.Sizing.Terms) != 3 || row.Sizing.Terms[1].Count == nil || row.Sizing.Terms[1].Count.Value != "1" {
		t.Errorf("the row states %d terms; want the records, the one sentinel and the barrier", len(row.Sizing.Terms))
	}
	if strings.Contains(row.Writer, "the operator alone") || !strings.Contains(row.Writer, "every listener") || !strings.Contains(row.Writer, "topology apply makes the bucket") {
		t.Errorf("the row names its writer %q, want every listener writing keys and the topology apply making the bucket", row.Writer)
	}
}
