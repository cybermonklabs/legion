package topology_test

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const messageTooLong = nats.ErrorCode(10054)

func refusedAsTooLong(err error) bool {
	var refused *nats.APIError
	return errors.As(err, &refused) && refused.ErrorCode == messageTooLong
}

func headerBlockBytes(header nats.Header) int {
	n := len("NATS/1.0\r\n\r\n")
	for name, values := range header {
		for _, value := range values {
			n += len(name + ": " + value + "\r\n")
		}
	}
	return n
}

// Each form's largest write, with the header lines fan-out sends and the longest line its import
// adds, is stored under the row's own limits and read back whole, and takes the bytes its term
// counts. The sequences are zero-padded to a sequence's 20 digits, which nats-server reads as the
// number. The breaks it catches are a form whose header block or value outgrows max_msg_size, a
// limit with bytes to spare, a term that counts a record smaller than the stored one, and a row that
// refuses fan-out's per-message TTLs.
func TestTheFanoutRowHoldsTheLargestWriteOfEachForm(t *testing.T) {
	t.Parallel()
	const slice = native.FanoutSlices - 1
	session := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	row := rowNamed(t, "KV_"+topology.FanoutStateBucket)
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	config := row.Config()
	cluster.CreateStream(t, config)
	const tightBucket = "tight_fanout"
	if len(tightBucket) != len(topology.FanoutStateBucket) {
		t.Fatalf("the control's bucket %s is not as long as %s, so its headers differ in size", tightBucket, topology.FanoutStateBucket)
	}
	tight := config
	tight.Name, tight.Subjects = "KV_"+tightBucket, []string{"$KV." + tightBucket + ".>"}
	tight.MaxMsgSize--
	cluster.CreateStream(t, tight)

	conn, err := nats.Connect(cluster.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	subject := func(key string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return "$KV." + topology.FanoutStateBucket + "." + key
	}
	in := func(bucket, subject string) string {
		return strings.Replace(subject, topology.FanoutStateBucket, bucket, 1)
	}
	owner := subject(native.FanoutOwnerKey(slice))
	after := func(seq uint64, more ...string) nats.Header {
		header := nats.Header{"Nats-Expected-Last-Subject-Sequence": {fmt.Sprintf("%020d", seq)}}
		for i := 0; i < len(more); i += 2 {
			header[more[i]] = []string{more[i+1]}
		}
		return header
	}
	const onSubject = "Nats-Expected-Last-Subject-Sequence-Subject"
	put := func(subject string, header nats.Header, value []byte) (uint64, error) {
		msg := nats.NewMsg(subject)
		for name, values := range header {
			msg.Header[name] = values
		}
		msg.Header["Nats-Request-Info"] = []string{`{"acc":"CATCHUP_STORE","rtt":9223372036854775807}`}
		if added := headerBlockBytes(msg.Header) - headerBlockBytes(header); added != topology.RequestInfoHeaderMaxBytes {
			t.Fatalf("the import's line takes %d B, want the %d of RequestInfoHeaderMaxBytes", added, topology.RequestInfoHeaderMaxBytes)
		}
		msg.Data = value
		ack, err := js.PublishMsg(msg)
		if err != nil {
			return 0, err
		}
		return ack.Sequence, nil
	}
	stored := func() int {
		t.Helper()
		info, err := js.StreamInfo(config.Name)
		if err != nil {
			t.Fatal(err)
		}
		return int(info.State.Bytes)
	}
	filled := func(bytes int) []byte { return []byte(strings.Repeat("v", bytes)) }
	readBack := func(form, subject string, header nats.Header, value []byte) {
		t.Helper()
		got, err := js.GetLastMsg(config.Name, subject)
		if err != nil {
			t.Errorf("%s: read back: %v", form, err)
			return
		}
		if !reflect.DeepEqual(got.Header, header) || string(got.Data) != string(value) {
			t.Errorf("%s reads back with the headers %v and %d B, want %v and the %d B written", form, got.Header, len(got.Data), header, len(value))
		}
	}

	ownerSeq, err := put(owner, after(0), filled(native.FanoutOwnerMaxBytes))
	if err != nil {
		t.Fatalf("the row refuses the largest owner value: %v", err)
	}
	readBack("owner", owner, after(0), filled(native.FanoutOwnerMaxBytes))
	owned := after(ownerSeq, onSubject, owner)
	behind := subject(native.FanoutBehindKey(slice, session))
	ownerSize := stored()
	for _, form := range []struct {
		name, subject string
		header        nats.Header
		headerBytes   int
		value         int
	}{
		{"newest", subject(native.FanoutRowKey(slice, session)), after(0, "Nats-TTL", "144h"), 87, native.FanoutRowMaxBytes},
		{"behind", behind, owned, 142, native.FanoutBehindMaxBytes},
		{"place", subject(native.FanoutPlaceKey(slice)), owned, 142, native.FanoutPlaceMaxBytes},
		{"sign", subject(native.FanoutSignKey(slice)), owned, 142, native.FanoutSignMaxBytes},
		{"loss", subject(native.FanoutLossKey(native.FanoutLossStoreMailboxes)), after(0), 71, native.FanoutLossMaxBytes},
	} {
		if got := headerBlockBytes(form.header); got != form.headerBytes {
			t.Errorf("%s's header block takes %d B, want %d", form.name, got, form.headerBytes)
		}
		before := stored()
		if _, err := put(form.subject, form.header, filled(form.value)); err != nil {
			t.Errorf("the row refuses the largest %s value, %d B with a %d-byte header block: %v", form.name, form.value, form.headerBytes, err)
			continue
		}
		readBack(form.name, form.subject, form.header, filled(form.value))
		if got, counted := stored()-before, fanoutKeyBytes(t, row, form.name); got != counted {
			t.Errorf("the largest %s record takes %d B in the store, and the row counts %d", form.name, got, counted)
		}
	}
	if got := headerBlockBytes(after(0)); got != 71 {
		t.Errorf("owner's header block takes %d B, want 71", got)
	}
	if counted := fanoutKeyBytes(t, row, "owner"); ownerSize != counted {
		t.Errorf("the largest owner record takes %d B in the store, and the row counts %d", ownerSize, counted)
	}

	ended := after(ownerSeq, onSubject, owner, "KV-Operation", "DEL", "Nats-TTL", "1h")
	if got := headerBlockBytes(ended); got != 175 {
		t.Errorf("the header block of a behind mark's end takes %d B, want 175", got)
	}
	withMark := stored()
	if _, err := put(behind, ended, nil); err != nil {
		t.Fatalf("the row refuses the end of a behind mark: %v", err)
	}
	readBack("the end of a behind mark", behind, ended, nil)
	if now := stored(); now >= withMark {
		t.Errorf("the end of a behind mark leaves %d B in the store, no less than the %d with the mark", now, withMark)
	}

	tightSeq, err := put(in(tightBucket, owner), after(0), filled(native.FanoutOwnerMaxBytes))
	if err != nil {
		t.Fatalf("control: with one byte less the bucket refuses the largest owner value: %v", err)
	}
	if _, err := put(in(tightBucket, behind), after(tightSeq, onSubject, in(tightBucket, owner)), filled(native.FanoutBehindMaxBytes)); !refusedAsTooLong(err) {
		t.Errorf("control: with one byte less in max_msg_size the largest behind mark is answered %v, want the refusal %d", err, messageTooLong)
	}
}

func fanoutKeyBytes(t *testing.T, row topology.Store, form string) int {
	t.Helper()
	for _, term := range row.Sizing.Terms {
		if !strings.Contains(term.What, "`"+form+".") {
			continue
		}
		bytes, err := strconv.Atoi(term.Size.Value)
		if err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	t.Fatalf("%s counts no %s keys", row.Name(), form)
	return 0
}

func TestEachBucketWithAValueLimitTakesItsLargestValueAcrossItsImport(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartClusterConfig(t, 3, fmt.Sprintf("jetstream { max_file_store: %d }\n", int64(testnats.LargeFileStoreLimit))+`
accounts {
	STORE { jetstream: enabled, users: [{ user: store, password: store }], exports: [{ service: "$KV.>" }] }
	WRITER { users: [{ user: writer, password: writer }], imports: [{ service: { account: STORE, subject: "$KV.>" } }] }
}
no_auth_user: store
`)
	conn, err := nats.Connect(cluster.URL(), nats.UserInfo("writer", "writer"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		bucket        string
		value, header int
	}{
		{topology.FanoutStateBucket, native.FanoutBehindMaxBytes, 142},
		{native.TransfersBucket, 96 << 10, 71},
	} {
		config := rowNamed(t, "KV_"+row.bucket).Config()
		cluster.CreateStream(t, config)
		noRoom := config
		noRoom.Name, noRoom.Subjects = "KV_no_room_"+row.bucket, []string{"$KV.no_room_" + row.bucket + ".>"}
		noRoom.MaxMsgSize -= int32(topology.RequestInfoHeaderMaxBytes)
		cluster.CreateStream(t, noRoom)
		put := func(bucket string, value int) error {
			msg := nats.NewMsg("$KV." + bucket + ".key")
			msg.Header.Set("Pad", strings.Repeat("p", row.header-len("NATS/1.0\r\nPad: \r\n\r\n")))
			msg.Data = make([]byte, value)
			_, err := js.PublishMsg(msg)
			return err
		}
		if err := put(row.bucket, row.value); err != nil {
			t.Errorf("%s refuses its largest value, %d B, with a %d-byte header block, across the import: %v", config.Name, row.value, row.header, err)
		}
		if err := put(row.bucket, row.value+topology.RequestInfoHeaderMaxBytes); !refusedAsTooLong(err) {
			t.Errorf("%s answers a value longer by the import's whole header %v, want the refusal %d", config.Name, err, messageTooLong)
		}
		if err := put("no_room_"+row.bucket, row.value); !refusedAsTooLong(err) {
			t.Errorf("control: %s, with no room for the import's header, answers the largest value %v, want the refusal %d", noRoom.Name, err, messageTooLong)
		}
	}
}
