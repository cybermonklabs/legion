//go:build natslive

package nativeaccounts_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// stored publishes data on subject as conn, with header, and waits for the stream's
// acknowledgement, failing the test where none comes or the stream refuses it. A publish the server
// refuses for want of a grant gets no answer, so the wait is bounded well above the milliseconds a
// stored publish takes on the rig.
func stored(t *testing.T, conn *natsgo.Conn, subject string, header natsgo.Header, data []byte) jetstream.PubAck {
	t.Helper()
	answer, err := conn.RequestMsg(&natsgo.Msg{Subject: subject, Header: header, Data: data}, 10*time.Second)
	if err != nil {
		t.Fatalf("store on %s: %v (last error %v)", subject, err, conn.LastError())
	}
	var ack struct {
		jetstream.PubAck
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &ack); err != nil || ack.Error != nil {
		t.Fatalf("store on %s: %s, %v", subject, answer.Data, err)
	}
	return ack.PubAck
}

// refused publishes on subject as conn and requires the server's permissions refusal of it.
func refused(t *testing.T, conn *natsgo.Conn, subject string) {
	t.Helper()
	if err := conn.Publish(subject, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the publish on %s: %v", subject, err)
	}
	if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
		t.Fatalf("the publish on %s answered %v, want its permissions refusal", subject, err)
	}
}

func msgID(id string) natsgo.Header {
	return natsgo.Header{jetstream.MsgIDHeader: []string{id}}
}

// Fan-out's storage user reaches the two mark stores and the owner lanes across its account's
// imports: it writes a record of envoy_session_marks by compare-and-set, reads the stream's
// information, the record at the leader and by a direct get, and deletes the record by its
// sequence; it reads envoy_session_ends' information, an owner's end key at the leader and through
// its partition's end durable, which it reads the information of and resets, and deletes the key by
// its sequence; and it stores an answer on the owner's lane. It publishes no mark.
func TestFanoutReachesTheMarkStoresTheEndDurableAndTheOwnerLanes(t *testing.T) {
	const sid = "ses_fanout_marks"
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true, Partitions: 1})
	ctx := testnats.Context(t)
	conn, _ := rig.ConnectFanout(t, 1)
	client := &bus.Client{Conn: conn}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open fan-out's JetStream: %v", err)
	}
	marks, ends := "KV_"+native.MarksBucket, "KV_"+native.EndsBucket

	record := "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid
	seq, err := client.PublishIfLastSubjectSequence(ctx, marks, bus.SubjectWrite{Subject: record, Data: []byte("{}")}, "", 0)
	if err != nil {
		t.Fatalf("write %s as fan-out's storage user: %v", record, err)
	}
	if status, err := client.StreamStatus(ctx, marks, ""); err != nil || status.LastSequence != seq {
		t.Fatalf("read %s's information as fan-out's storage user: %+v, %v; want %d last", marks, status, err, seq)
	}
	if msg, err := client.LastBySubject(ctx, marks, record); err != nil || msg.Sequence != seq {
		t.Fatalf("read %s at %s's leader as fan-out's storage user: %d, %v; want %d", record, marks, msg.Sequence, err, seq)
	}
	stream, err := js.Stream(ctx, marks)
	if err != nil {
		t.Fatalf("open %s as fan-out's storage user: %v", marks, err)
	}
	if !stream.CachedInfo().Config.AllowDirect {
		t.Fatalf("%s answers no direct get", marks)
	}
	if msg, err := stream.GetLastMsgForSubject(ctx, record); err != nil || msg.Sequence != seq {
		t.Fatalf("read %s by a direct get as fan-out's storage user: %v; want %d", record, err, seq)
	}
	if err := stream.DeleteMsg(ctx, seq); err != nil {
		t.Fatalf("delete %s's record at %d as fan-out's storage user: %v", marks, seq, err)
	}

	owner := rig.Connect(t, 0, rig.Owner)
	endKey := "$KV." + native.EndsBucket + "." + native.EndKeyPrefix + nativeaccounts.RigOwner + "." + sid
	endSeq := stored(t, owner, endKey, msgID(strings.Repeat("a", 32)), []byte("{}")).Sequence
	if status, err := client.StreamStatus(ctx, ends, ""); err != nil || status.LastSequence != endSeq {
		t.Fatalf("read %s's information as fan-out's storage user: %+v, %v; want %d last", ends, status, err, endSeq)
	}
	if msg, err := client.LastBySubject(ctx, ends, endKey); err != nil || msg.Sequence != endSeq {
		t.Fatalf("read %s at %s's leader as fan-out's storage user: %d, %v; want %d", endKey, ends, msg.Sequence, err, endSeq)
	}
	durable := scan.EndReaderConsumerConfig(0).Durable
	consumer, err := js.Consumer(ctx, ends, durable)
	if err != nil {
		t.Fatalf("read the end durable %s's information as fan-out's storage user: %v", durable, err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatalf("pull the end durable %s as fan-out's storage user: %v", durable, err)
	}
	var pulled []string
	for msg := range batch.Messages() {
		pulled = append(pulled, msg.Subject())
	}
	if batch.Error() != nil || !slices.Equal(pulled, []string{endKey}) {
		t.Fatalf("the end durable %s delivered %v, %v; want %s", durable, pulled, batch.Error(), endKey)
	}
	if _, err := js.ResetConsumerToSequence(ctx, ends, durable, endSeq); err != nil {
		t.Fatalf("reset the end durable %s as fan-out's storage user: %v", durable, err)
	}
	endsStream, err := js.Stream(ctx, ends)
	if err != nil {
		t.Fatalf("open %s as fan-out's storage user: %v", ends, err)
	}
	if err := endsStream.DeleteMsg(ctx, endSeq); err != nil {
		t.Fatalf("delete %s's end key at %d as fan-out's storage user: %v", ends, endSeq, err)
	}

	lane := native.OwnerWakePrefix + nativeaccounts.RigOwner
	if ack := stored(t, conn, lane, msgID(native.FanoutMsgIDPrefix+"lane-test"), []byte("{}")); ack.Stream != bus.Stream {
		t.Fatalf("fan-out's answer on %s was stored in %s, want %s", lane, ack.Stream, bus.Stream)
	}
	mark, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject: %v", err)
	}
	refused(t, conn, mark)
}

// The owner stand-in, in an account of its own, stores a mark on its own mark subject and puts its
// own end key, and reads its lane through its durable by pull, acknowledging what it takes; it may
// not publish another owner's mark, put the operator's end key, or store on its lane. The operator
// stand-in, in ENDTOOL, puts an operator's end key by compare-and-set and nothing else. The role
// service stand-in stores on an owner lane and reads a record of envoy_session_marks at the
// stream's leader. The test writer stores neither a mark nor a lane message.
func TestTheOwnerAndTheOperatorReachOnlyTheirOwnMarkSubjects(t *testing.T) {
	const sid = "ses_owner_marks"
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true, Partitions: 1})
	ctx := testnats.Context(t)
	lane := native.OwnerWakePrefix + nativeaccounts.RigOwner

	owner := rig.Connect(t, 1, rig.Owner)
	mark, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject: %v", err)
	}
	if ack := stored(t, owner, mark, msgID(strings.Repeat("b", 32)), []byte("{}")); ack.Stream != bus.Stream {
		t.Fatalf("the owner's mark was stored in %s, want %s", ack.Stream, bus.Stream)
	}
	endKey := "$KV." + native.EndsBucket + "." + native.EndKeyPrefix + nativeaccounts.RigOwner + "." + sid
	stored(t, owner, endKey, msgID(strings.Repeat("c", 32)), []byte("{}"))

	conn, _ := rig.ConnectFanout(t, 1)
	answer := stored(t, conn, lane, msgID(native.FanoutMsgIDPrefix+"owner-test"), []byte("{}"))
	js, err := jetstream.New(owner)
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	consumer, err := js.Consumer(ctx, bus.Stream, nativeaccounts.OwnerLaneDurable(nativeaccounts.RigOwner))
	if err != nil {
		t.Fatalf("read the owner's lane durable as the owner: %v", err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatalf("pull the owner's lane as the owner: %v", err)
	}
	var taken []uint64
	for msg := range batch.Messages() {
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatalf("the lane message's metadata: %v", err)
		}
		taken = append(taken, meta.Sequence.Stream)
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge the lane message as the owner: %v", err)
		}
	}
	if batch.Error() != nil || !slices.Equal(taken, []uint64{answer.Sequence}) {
		t.Fatalf("the owner's lane delivered %v, %v; want the answer at %d", taken, batch.Error(), answer.Sequence)
	}
	other, err := native.MarkSubject("another-owner", sid)
	if err != nil {
		t.Fatalf("another owner's mark subject: %v", err)
	}
	for _, subject := range []string{other, endKey + native.EndOperatorSuffix, lane} {
		refused(t, rig.Connect(t, 1, rig.Owner), subject)
	}

	endTool := rig.Connect(t, 1, rig.EndTool)
	op := endKey + native.EndOperatorSuffix
	opAck := stored(t, endTool, op, natsgo.Header{jetstream.ExpectedLastSubjSeqHeader: []string{"0"}}, []byte("{}"))
	if opAck.Stream != "KV_"+native.EndsBucket {
		t.Fatalf("the operator's end key was stored in %s, want KV_%s", opAck.Stream, native.EndsBucket)
	}
	for _, subject := range []string{endKey, mark, lane} {
		refused(t, rig.Connect(t, 1, rig.EndTool), subject)
	}

	role := rig.Connect(t, 1, rig.RoleService)
	stored(t, role, lane, msgID("envoy-roles:role_wake:"+strings.Repeat("d", 64)), []byte("{}"))
	record := "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid
	put, err := ops.JetStream("KV_"+native.MarksBucket).Publish(ctx, record, []byte("{}"))
	if err != nil {
		t.Fatalf("store %s as the operator: %v", record, err)
	}
	if msg, err := (&bus.Client{Conn: role}).LastBySubject(ctx, "KV_"+native.MarksBucket, record); err != nil || msg.Sequence != put.Sequence {
		t.Fatalf("read %s at the leader as the role service: %d, %v; want %d", record, msg.Sequence, err, put.Sequence)
	}

	for _, subject := range []string{mark, lane} {
		refused(t, rig.Connect(t, 1, rig.Writer), subject)
	}
	if got := testnats.ConnAccount(t, owner); got != nativeaccounts.OwnerAccount {
		t.Fatalf("the owner stand-in connects into %s, want %s, an account of its own", got, nativeaccounts.OwnerAccount)
	}
}

// A second owner of the rig, beside nativeaccounts.RigOwner, sits in an account of its own
// (nativeaccounts.OwnerAccountOf): it stores a mark on its own mark subject and puts its own end
// key, and reads its own lane through its own durable by pull; it may not publish RigOwner's mark,
// put RigOwner's end key, pull RigOwner's lane durable or store on its own lane, and RigOwner may
// not publish its mark.
func TestASecondOwnerReachesOnlyItsOwnMarkSubjectsAndLane(t *testing.T) {
	t.Parallel()
	const sid, second = "ses_second_owner", "second-owner"
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1, Owners: []string{second}})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true, Partitions: 1, Owners: []string{second}})
	ctx := testnats.Context(t)
	lane := native.OwnerWakePrefix + second

	owner := rig.Connect(t, 1, rig.Owners[second])
	if got, want := testnats.ConnAccount(t, owner), nativeaccounts.OwnerAccountOf(second); got != want || got == nativeaccounts.OwnerAccount {
		t.Fatalf("the second owner connects into %s, want %s, an account of its own beside %s", got, want, nativeaccounts.OwnerAccount)
	}
	mark, err := native.MarkSubject(second, sid)
	if err != nil {
		t.Fatalf("the second owner's mark subject: %v", err)
	}
	if ack := stored(t, owner, mark, msgID(strings.Repeat("e", 32)), []byte("{}")); ack.Stream != bus.Stream {
		t.Fatalf("the second owner's mark was stored in %s, want %s", ack.Stream, bus.Stream)
	}
	stored(t, owner, "$KV."+native.EndsBucket+"."+native.EndKeyPrefix+second+"."+sid, msgID(strings.Repeat("f", 32)), []byte("{}"))

	conn, _ := rig.ConnectFanout(t, 1)
	answer := stored(t, conn, lane, msgID(native.FanoutMsgIDPrefix+"second-owner-test"), []byte("{}"))
	js, err := jetstream.New(owner)
	if err != nil {
		t.Fatalf("open the second owner's JetStream: %v", err)
	}
	consumer, err := js.Consumer(ctx, bus.Stream, nativeaccounts.OwnerLaneDurable(second))
	if err != nil {
		t.Fatalf("read the second owner's lane durable as that owner: %v", err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatalf("pull the second owner's lane as that owner: %v", err)
	}
	var taken []uint64
	for msg := range batch.Messages() {
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatalf("the lane message's metadata: %v", err)
		}
		taken = append(taken, meta.Sequence.Stream)
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge the lane message as the second owner: %v", err)
		}
	}
	if batch.Error() != nil || !slices.Equal(taken, []uint64{answer.Sequence}) {
		t.Fatalf("the second owner's lane delivered %v, %v; want the answer at %d", taken, batch.Error(), answer.Sequence)
	}

	rigMark, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the rig owner's mark subject: %v", err)
	}
	for _, subject := range []string{
		rigMark,
		"$KV." + native.EndsBucket + "." + native.EndKeyPrefix + nativeaccounts.RigOwner + "." + sid,
		"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + nativeaccounts.OwnerLaneDurable(nativeaccounts.RigOwner),
		lane,
	} {
		refused(t, rig.Connect(t, 1, rig.Owners[second]), subject)
	}
	refused(t, rig.Connect(t, 1, rig.Owner), mark)
}
