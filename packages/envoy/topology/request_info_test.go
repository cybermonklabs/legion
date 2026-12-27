package topology_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

var longestMachineID = strings.Repeat("m", 246)

func fastBatchReply(machineID, batch, tail string) string {
	return "_INBOX_envoy.dispatch." + machineID + ".outbox." + batch + tail
}

// The longest Nats-Request-Info lines a publish carries into a store through one service import, as
// nats-server v2.15.4 writes them for a client that shares nothing: the longest importing account's
// name and a round-trip time at an int64's 19 digits, and for a fast batch's message the longest
// reply subject of Dispatch's outbox too. The break it catches is a machine id a listener accepts
// that is longer than the bound's.
func TestTheRequestInfoHeaderVectors(t *testing.T) {
	t.Parallel()
	if err := bus.CheckListenerMachineID(longestMachineID); err != nil {
		t.Fatalf("a machine id of %d bytes: %v", len(longestMachineID), err)
	}
	if bus.CheckListenerMachineID(longestMachineID+"m") == nil {
		t.Fatalf("a machine id of %d bytes names a listener, so the bound takes too short an id", len(longestMachineID)+1)
	}
	value := `{"acc":"CATCHUP_STORE","rtt":9223372036854775807`
	reply := fastBatchReply(longestMachineID, strings.Repeat("N", 22), ".65535.fail.18446744073709551615.4.$FI")
	for _, row := range []struct {
		name, line string
		bound      int
	}{
		{"RequestInfoHeaderMaxBytes", "Nats-Request-Info: " + value + "}\r\n", topology.RequestInfoHeaderMaxBytes},
		{"FastBatchRequestInfoHeaderMaxBytes", "Nats-Request-Info: " + value + `,"reply":"` + reply + `"}` + "\r\n", topology.FastBatchRequestInfoHeaderMaxBytes},
	} {
		if row.bound != len(row.line) {
			t.Errorf("%s is %d, want the %d bytes of %q", row.name, row.bound, len(row.line), row.line)
		}
	}
}

// On three servers, and through a service import, a stream at ENVOY_NOTIFICATIONS' declared
// max_msg_size stores the largest source, a context head's 83,183-byte body under its 4,608-byte
// header block, sent as a fast batch with the longest machine id in its reply, and refuses one
// longer by that import header's bound with 10054. Its control is the limit with room for the
// shorter line alone, which refuses the largest source.
func TestTheNotificationLimitTakesAFastBatchsLargestSourceAcrossItsImport(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartClusterConfig(t, 3, `
accounts {
	JETSTREAM { jetstream: enabled, users: [{ user: store, password: store }], exports: [{ service: "notifications.>", response_type: stream }] }
	CLIENTS { users: [{ user: dispatch, password: dispatch }], imports: [{ service: { account: JETSTREAM, subject: "notifications.>" } }] }
}
no_auth_user: store
`)
	connect := func(options ...nats.Option) *nats.Conn {
		conn, err := nats.Connect(cluster.URL(), options...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	store, err := jetstream.New(connect())
	if err != nil {
		t.Fatal(err)
	}
	dispatch := connect(nats.UserInfo("dispatch", "dispatch"))
	const (
		header, body = 4_608, 83_183
		tooLong      = 10054
	)
	declared := rowNamed(t, topology.Stream).MaxMsgSizeOwed.Floor
	longer := topology.FastBatchRequestInfoHeaderMaxBytes
	for _, row := range []struct {
		name  string
		limit int32
		body  int
		want  int
	}{
		{"the largest source", declared, body, 0},
		{"a source longer by the import's whole header", declared, body + longer, tooLong},
		{"control: the largest source at a limit with room for no reply", declared - int32(longer-topology.RequestInfoHeaderMaxBytes), body, tooLong},
	} {
		family := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' {
				return r
			}
			return -1
		}, row.name)
		config := nats.StreamConfig{Name: family, Subjects: []string{"notifications." + family}, Storage: nats.MemoryStorage, Replicas: 3, MaxMsgSize: row.limit}
		cluster.CreateStream(t, config)
		if _, err := store.UpdateStream(testwait.Context(t), jetstream.StreamConfig{
			Name: config.Name, Subjects: config.Subjects, Storage: jetstream.MemoryStorage, Replicas: config.Replicas, MaxMsgSize: config.MaxMsgSize, AllowBatchPublish: true,
		}); err != nil {
			t.Fatalf("allow fast batches on %s: %v", config.Name, err)
		}
		batch := (family + strings.Repeat("N", 22))[:22]
		answers, err := dispatch.SubscribeSync(fastBatchReply(longestMachineID, batch, ".>"))
		if err != nil {
			t.Fatal(err)
		}
		msg := nats.NewMsg(config.Subjects[0])
		msg.Reply = fastBatchReply(longestMachineID, batch, ".65535.fail.1.2.$FI")
		msg.Header.Set("Pad", strings.Repeat("p", header-len("NATS/1.0\r\nPad: \r\n\r\n")))
		msg.Data = make([]byte, row.body)
		if err := dispatch.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
		answer, err := answers.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("%s: no answer to its batch: %v", row.name, err)
		}
		var ack struct {
			Sequence uint64 `json:"seq"`
			Batch    string `json:"batch"`
			Error    struct {
				Code int `json:"err_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(answer.Data, &ack); err != nil {
			t.Fatalf("%s: the answer %q: %v", row.name, answer.Data, err)
		}
		if stored := ack.Sequence == 1 && ack.Batch == batch; ack.Error.Code != row.want || stored != (row.want == 0) {
			t.Errorf("%s, %d B with a %d-byte header block at a limit of %d, is answered %s; want error code %d", row.name, row.body, header, row.limit, answer.Data, row.want)
		}
	}
}
