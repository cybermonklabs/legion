//go:build unix

package wirerecord_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

const (
	announcedSubject = "notifications.dispatch.server.started"
	headCommit       = "8900f2795b5c39a0f3c8861ce75fc7e0cceeef2d"
	baseCommit       = "473b73fb91abd3069cfa7be8e4a2255702d5d6bc"
	notifications    = "stream ENVOY_NOTIFICATIONS"
	listenerDurable  = "consumer ENVOY_NOTIFICATIONS/listener-wire"
	idleDurable      = "consumer ENVOY_NOTIFICATIONS/idle"
)

// announcement is commit's start announcement of row seq as envoy-dispatch publishes it. Its
// payload holds bytes that are not UTF-8, so a size taken from decoded text, not from the stored
// bytes, comes out different.
func announcement(commit string, seq int, headered bool) *natsgo.Msg {
	id := fmt.Sprintf("dispatch-server-started-%s-%d", commit, seq)
	msg := natsgo.NewMsg(announcedSubject)
	msg.Data = append([]byte(`{"event_id":"`+id+`","note":"`), 0xff, 0xfe, '"', '}')
	if headered {
		msg.Header.Set("Nats-Msg-Id", id)
	}
	return msg
}

// fileStoreSize is the size nats-server v2.15.1's file store counts for msg, written out from
// fileStoreMsgSizeRaw (server/filestore.go): 30 bytes and the subject and data, or 34 bytes and the
// subject, the header block and the data where msg has headers.
func fileStoreSize(msg *natsgo.Msg, headered bool) int64 {
	if !headered {
		return int64(30 + len(msg.Subject) + len(msg.Data))
	}
	block := "NATS/1.0\r\nNats-Msg-Id: " + msg.Header.Get("Nats-Msg-Id") + "\r\n\r\n"
	return int64(34 + len(msg.Subject) + len(block) + len(msg.Data))
}

func publishing(msgs ...*natsgo.Msg) func(context.Context, jetstream.JetStream) error {
	return func(ctx context.Context, js jetstream.JetStream) error {
		for _, msg := range msgs {
			if _, err := js.PublishMsg(ctx, msg); err != nil {
				return fmt.Errorf("publish on %s: %w", msg.Subject, err)
			}
		}
		return nil
	}
}

// restart is one real server's store read before and after a head start, and the records
// CompareStore reads beside the reads.
type restart struct {
	before, base, head wirerecord.StoreSnapshot
	starts             wirerecord.StoreStarts
}

// restartOn starts a server whose ENVOY_NOTIFICATIONS, kept in storage, holds a team message and
// the base commit's announcement. It has three durables: listener-wire, which has read and
// acknowledged every dispatch notification so far; idle, which takes every notification and reads
// none; and team, which takes no announcement. That is x0, and xb, since the base's restart changes
// nothing. Then start publishes as envoy-dispatch, stamped with the head commit, through a
// recording proxy, and listener-wire reads and acknowledges its next message there. x1 is read, and
// then the leader's reads of each message past xb.
func restartOn(t *testing.T, storage jetstream.StorageType, start func(context.Context, jetstream.JetStream) error) restart {
	t.Helper()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	ctx := testnats.Context(t)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, Storage: storage, Metadata: map[string]string{"envoy_stream_id": "notifications"}}
	if _, err := js.CreateStream(ctx, stream); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	if err := publishing(&natsgo.Msg{Subject: "notifications.team.wire", Data: []byte("team")}, announcement(baseCommit, 1, true))(ctx, js); err != nil {
		t.Fatal(err)
	}
	for _, config := range []jetstream.ConsumerConfig{
		{Durable: "listener-wire", FilterSubject: "notifications.dispatch.>", AckPolicy: jetstream.AckExplicitPolicy},
		{Durable: "idle", FilterSubject: "notifications.>", AckPolicy: jetstream.AckExplicitPolicy},
		{Durable: "team", FilterSubject: "notifications.team.>", AckPolicy: jetstream.AckExplicitPolicy},
	} {
		if _, err := js.CreateConsumer(ctx, stream.Name, config); err != nil {
			t.Fatalf("create the durable %s: %v", config.Durable, err)
		}
	}
	listener, err := js.Consumer(ctx, stream.Name, "listener-wire")
	if err != nil {
		t.Fatalf("bind listener-wire: %v", err)
	}
	acknowledge(t, ctx, listener, 1)
	before := storeRead(t, ctx, admin)

	recorder := wirerecord.NewRecorder()
	proxy := testnats.StartProxy(t, uri, recorder.Record("envoy-dispatch"))
	conn, err := natsgo.Connect(proxy.URL(), natsgo.Name("dispatch legion@"+headCommit), natsgo.NoReconnect())
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	headJS, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the head's JetStream: %v", err)
	}
	if err := start(ctx, headJS); err != nil {
		t.Fatalf("start the head: %v", err)
	}
	headListener, err := headJS.Consumer(ctx, stream.Name, "listener-wire")
	if err != nil {
		t.Fatalf("bind listener-wire through the proxy: %v", err)
	}
	acknowledge(t, ctx, headListener, 1)
	head := storeRead(t, ctx, admin)
	reads, err := wirerecord.ReadStoredPast(ctx, admin, before, head)
	if err != nil {
		t.Fatalf("read the messages past xb: %v", err)
	}
	return restart{before: before, base: before, head: head, starts: wirerecord.StoreStarts{HeadCommit: headCommit, Head: recorder.Capture(), Reads: reads}}
}

func storeRead(t *testing.T, ctx context.Context, conn *natsgo.Conn) wirerecord.StoreSnapshot {
	t.Helper()
	short, err := wirerecord.AwaitPendingCounted(ctx, conn)
	if err != nil {
		t.Fatalf("read the durables' pending counts: %v", err)
	}
	if len(short) != 0 {
		t.Logf("pending counts still short when the wait ended: %v", short)
	}
	read, err := wirerecord.Snapshot(ctx, conn)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	return read
}

func (r restart) compare(t *testing.T) []wirerecord.Difference {
	t.Helper()
	return wirerecord.CompareStore(r.before, r.base, r.head, r.starts)
}

// streamBytes is the bytes of ENVOY_NOTIFICATIONS as a snapshot read them.
func streamBytes(t *testing.T, snapshot wirerecord.StoreSnapshot) int64 {
	t.Helper()
	for _, stream := range snapshot.Streams {
		if stream.Name == "ENVOY_NOTIFICATIONS" {
			var info jetstream.StreamInfo
			if err := json.Unmarshal(stream.Info, &info); err != nil {
				t.Fatalf("decode the stream's info: %v", err)
			}
			return int64(info.State.Bytes)
		}
	}
	t.Fatal("the snapshot holds no ENVOY_NOTIFICATIONS")
	return 0
}

// moved is snapshot with the number at path in the info of ENVOY_NOTIFICATIONS, or of its durable
// consumer where consumer is not "", moved by by.
func moved(t *testing.T, snapshot wirerecord.StoreSnapshot, consumer, path string, by int64) wirerecord.StoreSnapshot {
	t.Helper()
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("encode the snapshot: %v", err)
	}
	var copied wirerecord.StoreSnapshot
	if err := json.Unmarshal(encoded, &copied); err != nil {
		t.Fatalf("copy the snapshot: %v", err)
	}
	for i, stream := range copied.Streams {
		if stream.Name != "ENVOY_NOTIFICATIONS" {
			continue
		}
		info := &copied.Streams[i].Info
		if consumer != "" {
			j := slices.IndexFunc(stream.Consumers, func(c wirerecord.ConsumerSnapshot) bool { return c.Name == consumer })
			if j < 0 {
				t.Fatalf("the snapshot holds no durable %s", consumer)
			}
			info = &copied.Streams[i].Consumers[j].Info
		}
		decoder := json.NewDecoder(bytes.NewReader(*info))
		decoder.UseNumber()
		var object map[string]any
		if err := decoder.Decode(&object); err != nil {
			t.Fatalf("decode the info: %v", err)
		}
		names := strings.Split(path, ".")
		parent := object
		for _, name := range names[:len(names)-1] {
			parent = parent[name].(map[string]any)
		}
		last := names[len(names)-1]
		value, err := parent[last].(json.Number).Int64()
		if err != nil {
			t.Fatalf("%s is no number: %v", path, err)
		}
		parent[last] = json.Number(strconv.FormatInt(value+by, 10))
		if *info, err = json.Marshal(object); err != nil {
			t.Fatalf("encode the info: %v", err)
		}
		return copied
	}
	t.Fatal("the snapshot holds no ENVOY_NOTIFICATIONS")
	return wirerecord.StoreSnapshot{}
}

// The head commit's own announcement, stored right after xb's last message, moves the stream by
// its one message and by exactly the size v2.15.1's file store counts for it, in either form; the
// durable that read and acknowledged it in the head's transcript moves to it, and the durable
// that read nothing holds it pending.
func TestTheStoredSizeOfAReadMessageIsTheStreamsByteGrowth(t *testing.T) {
	t.Parallel()
	for _, headered := range []bool{true, false} {
		t.Run(fmt.Sprintf("headered=%t", headered), func(t *testing.T) {
			t.Parallel()
			msg := announcement(headCommit, 2, headered)
			r := restartOn(t, jetstream.FileStorage, publishing(msg))
			if grown, want := streamBytes(t, r.head)-streamBytes(t, r.base), fileStoreSize(msg, headered); grown != want {
				t.Fatalf("the server's stream grew by %d bytes, want %d", grown, want)
			}
			if r.starts.Reads.ServerVersion != "2.15.1" {
				t.Fatalf("the leader reads came from server version %q, want the INFO of the pinned 2.15.1", r.starts.Reads.ServerVersion)
			}
			if len(r.starts.Reads.Reads) != 1 || !bytes.Contains(r.starts.Reads.Reads[0].Response, []byte(`"seq":3`)) {
				t.Fatalf("the leader reads past xb are %s, want the read of message 3 kept whole", r.starts.Reads.Reads)
			}
			var before, after jetstream.StreamInfo
			if err := json.Unmarshal(r.base.Streams[0].Info, &before); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(r.head.Streams[0].Info, &after); err != nil {
				t.Fatal(err)
			}
			if before.State.NumSubjects != after.State.NumSubjects {
				t.Fatalf("num_subjects changed from %d to %d: the base's announcement subject must already exist", before.State.NumSubjects, after.State.NumSubjects)
			}
			if differences := r.compare(t); len(differences) != 0 {
				t.Fatalf("the head commit's announcement compared as %v, want it accounted", differences)
			}
		})
	}
}

func TestCompareStoreFailsOnStreamBytesThatDifferFromTheComputedSize(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	for _, by := range []int64{1, -1} {
		r := r
		r.head = moved(t, r.head, "", "state.bytes", by)
		if differences := r.compare(t); !hasDifference(differences, notifications, "state.bytes") {
			t.Errorf("stream bytes %+d from the computed size compared as %v", by, differences)
		}
	}
}

// A size computed with the other form of the stored-size formula differs from the bytes a real
// server counts, for each form, so the comparison tells them apart.
func TestCompareStoreFailsOnASizeOfTheOtherForm(t *testing.T) {
	t.Parallel()
	for _, headered := range []bool{true, false} {
		t.Run(fmt.Sprintf("headered=%t", headered), func(t *testing.T) {
			t.Parallel()
			msg := announcement(headCommit, 2, headered)
			r := restartOn(t, jetstream.FileStorage, publishing(msg))
			other := int64(30 + len(msg.Subject) + len(msg.Data))
			if !headered {
				other = int64(34 + len(msg.Subject) + len(msg.Data))
			}
			r.head = moved(t, r.head, "", "state.bytes", other-fileStoreSize(msg, headered))
			if differences := r.compare(t); !hasDifference(differences, notifications, "state.bytes") {
				t.Fatalf("a stream grown by the other form's size compared as %v", differences)
			}
		})
	}
}

func TestCompareStoreRefusesToAccountAMemoryStream(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.MemoryStorage, publishing(announcement(headCommit, 2, true)))
	differences := r.compare(t)
	if !hasDifference(differences, notifications, "does not account") || !hasDifference(differences, notifications, "Memory") {
		t.Fatalf("a memory stream compared as %v, want the announcement refused", differences)
	}
}

func TestCompareStoreRefusesToAccountReadsOfAnotherServerVersion(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	r.starts.Reads.ServerVersion = "2.15.0"
	if differences := r.compare(t); !hasDifference(differences, notifications, `does not account envoy-dispatch's start announcement: the leader reads came from nats-server "2.15.0"`) {
		t.Fatalf("reads of another server version compared as %v, want the announcement refused", differences)
	}
}

func TestCompareStoreFailsOnAnExtraStoredMessage(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true), &natsgo.Msg{Subject: "notifications.team.extra", Data: []byte("extra")}))
	if differences := r.compare(t); !hasDifference(differences, notifications, "state.messages") || !hasDifference(differences, notifications, "state.last_seq") {
		t.Fatalf("an extra stored message compared as %v", differences)
	}
}

func TestCompareStoreFailsOnAnAnnouncementOfAnotherCommit(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(baseCommit, 2, true)))
	differences := r.compare(t)
	if !hasDifference(differences, notifications, "names no head commit") || !hasDifference(differences, notifications, "state.messages") {
		t.Fatalf("an announcement of another commit compared as %v", differences)
	}
}

func TestCompareStoreFailsOnASecondHeadCommitAnnouncement(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true), announcement(headCommit, 3, true)))
	differences := r.compare(t)
	if !hasDifference(differences, notifications, "announced its commit 2 times") || !hasDifference(differences, notifications, "state.messages") {
		t.Fatalf("a second announcement of the head commit compared as %v", differences)
	}
}

func TestCompareStoreFailsOnAnAnnouncementTheBaseRestartPublishedToo(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	r.starts.Base = r.starts.Head
	if differences := r.compare(t); !hasDifference(differences, notifications, "the base restart's transcript holds a publication") {
		t.Fatalf("an announcement the base restart published too compared as %v", differences)
	}
}

func TestCompareStoreRefusesWithoutTheLeaderRead(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	r.starts.Reads.Reads = nil
	if differences := r.compare(t); !hasDifference(differences, notifications, "no leader read of sequence 3") {
		t.Fatalf("an announcement with no leader read compared as %v", differences)
	}
}

// A durable that takes the subject moves by exactly the one accounted message: no further, and no
// less.
func TestCompareStoreFailsOnAConsumerBeyondTheAccountedCount(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	for _, row := range []struct {
		where, consumer, path string
		by                    int64
	}{
		{listenerDurable, "listener-wire", "delivered.consumer_seq", 1},
		{listenerDurable, "listener-wire", "delivered.consumer_seq", -1},
		{listenerDurable, "listener-wire", "ack_floor.stream_seq", -1},
		{idleDurable, "idle", "num_pending", 1},
		{idleDurable, "idle", "num_pending", -1},
	} {
		changed := r
		changed.head = moved(t, r.head, row.consumer, row.path, row.by)
		if differences := changed.compare(t); !hasDifference(differences, row.where, row.path) {
			t.Errorf("%s %s %+d compared as %v", row.consumer, row.path, row.by, differences)
		}
	}
}

// A durable's move to the announcement needs its delivery and +ACK in the head's transcript;
// without the +ACK only its pending count may grow.
func TestCompareStoreFailsOnAMoveTheHeadTranscriptDoesNotShow(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	operations := slices.DeleteFunc(slices.Clone(r.starts.Head.Programs["envoy-dispatch"]), func(operation wirerecord.Operation) bool {
		return operation.Payload == "+ACK"
	})
	r.starts.Head = wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-dispatch": operations}}
	differences := r.compare(t)
	if !hasDifference(differences, listenerDurable, "delivered.stream_seq") || !hasDifference(differences, listenerDurable, "num_pending: xb 0 and the accounted announcement make 1, x1 0") {
		t.Fatalf("a move with no +ACK in the head's transcript compared as %v", differences)
	}
}

func TestCompareStoreRefusesAnAnnouncementNotNamingThePassedHeadCommit(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	r.starts.HeadCommit = baseCommit
	if differences := r.compare(t); !hasDifference(differences, notifications, "names no head commit") {
		t.Fatalf("an event id naming the CONNECT stamp but not the supplied head commit compared as %v", differences)
	}
}

func TestCompareStoreFailsOnAChangedSubjectCount(t *testing.T) {
	t.Parallel()
	r := restartOn(t, jetstream.FileStorage, publishing(announcement(headCommit, 2, true)))
	r.head = moved(t, r.head, "", "state.num_subjects", 1)
	if differences := r.compare(t); !hasDifference(differences, notifications, "state.num_subjects") {
		t.Fatalf("a changed subject count compared as %v", differences)
	}
}
