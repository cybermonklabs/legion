package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestMain(m *testing.M) {
	os.Exit(testnats.Main(m))
}

func testConnection(t *testing.T) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	return conn
}

func testBucket(t *testing.T) (*Bucket, *nats.Conn) {
	t.Helper()
	conn := testConnection(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "KV_" + rolelease.LeaseBucket, Subjects: []string{"$KV." + rolelease.LeaseBucket + ".>"},
		Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
		AllowDirect: true, AllowAtomicPublish: true, Metadata: map[string]string{"envoy_stream_id": "0123456789abcdef0123456789abcdef"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := NewBucket(t.Context(), conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	return bucket, conn
}

func apply(t *testing.T, bucket *Bucket, ops ...rolelease.KeyOp) rolelease.Applied {
	t.Helper()
	got, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, ops...))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAtomicMultiKeyConflictHasNoPartialEffect(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	first := apply(t, bucket, rolelease.CreateOp("a", []byte("a0")), rolelease.CreateOp("b", []byte("b0")))
	if !slices.Equal(first.Revisions, []uint64{1, 2}) {
		t.Fatalf("initial revisions = %v, want [1 2]", first.Revisions)
	}
	apply(t, bucket, rolelease.UpdateOp("b", []byte("b1"), 2))
	_, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil,
		rolelease.UpdateOp("a", []byte("partial"), 1), rolelease.UpdateOp("b", []byte("conflict"), 2)))
	if !errors.Is(err, rolelease.ErrConditionFailed) {
		t.Fatalf("conflicting batch = %v, want ErrConditionFailed", err)
	}
	for key, value := range map[string]string{"a": "a0", "b": "b1"} {
		got, err := bucket.Get(t.Context(), key)
		if err != nil || string(got.Value) != value {
			t.Fatalf("%s after conflict = %+v, %v, want %q", key, got, err, value)
		}
	}
	last := apply(t, bucket, rolelease.UpdateOp("a", []byte("a2"), 1), rolelease.UpdateOp("b", []byte("b2"), 3))
	if !slices.Equal(last.Revisions, []uint64{4, 5}) {
		t.Fatalf("landed revisions = %v, want [4 5]", last.Revisions)
	}
}

func TestDeleteMarkerDiffersFrom404AndCanBeCreatedAgain(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	if _, err := bucket.Get(t.Context(), "missing"); !errors.Is(err, rolelease.ErrNotFound) {
		t.Fatalf("missing get = %v", err)
	}
	if absent, err := bucket.Absent(t.Context(), "missing"); err != nil || !absent {
		t.Fatalf("confirmed absence = %v, %v", absent, err)
	}
	apply(t, bucket, rolelease.CreateOp("k", []byte("old")))
	apply(t, bucket, rolelease.DeleteOp("k", 1))
	got, err := bucket.Get(t.Context(), "k")
	if err != nil || !got.Deleted || got.Revision != 2 || got.UpTo != 2 {
		t.Fatalf("delete = %+v, %v, want marker at 2 reflected through 2", got, err)
	}
	if absent, err := bucket.Absent(t.Context(), "k"); err != nil || !absent {
		t.Fatalf("marker absence = %v, %v", absent, err)
	}
	apply(t, bucket, rolelease.CreateOp("k", []byte("new")))
	if absent, err := bucket.Absent(t.Context(), "k"); err != nil || absent {
		t.Fatalf("live value absence = %v, %v", absent, err)
	}
}

func TestAtomicAbsentDeleteGuardUpdatesLease(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.CreateOp("lease", []byte("pending")))
	got := apply(t, bucket,
		rolelease.UpdateOp("lease", []byte("cleared"), 1),
		rolelease.DeleteOp("send", 0))
	if !slices.Equal(got.Revisions, []uint64{2, 3}) {
		t.Fatalf("guarded batch revisions = %v, want [2 3]", got.Revisions)
	}
	lease, err := bucket.Get(t.Context(), "lease")
	if err != nil || lease.Deleted || lease.Revision != 2 || string(lease.Value) != "cleared" {
		t.Fatalf("lease after absent guard = %+v, %v", lease, err)
	}
	send, err := bucket.Get(t.Context(), "send")
	if err != nil || !send.Deleted || send.Revision != 3 || len(send.Value) != 0 {
		t.Fatalf("absent guard marker = %+v, %v", send, err)
	}
}

func TestAtomicAbsentDeleteGuardRefusesConcurrentSend(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted=%t", deleted), func(t *testing.T) {
			t.Parallel()
			bucket, conn := testBucket(t)
			writer, err := NewBucket(t.Context(), conn, rolelease.LeaseBucket)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, bucket,
				rolelease.CreateOp("lease", []byte("pending")),
				rolelease.CreateOp("other", []byte("old")))
			apply(t, bucket, rolelease.DeleteOp("other", 2))
			if absent, err := bucket.Absent(t.Context(), "send"); err != nil || !absent {
				t.Fatalf("initial SEND absence = %v, %v", absent, err)
			}
			request := bucket.connection.requests
			raced := false
			bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err == nil && !raced && msg.Header.Get("Nats-Batch-Sequence") == "1" {
					raced = true
					apply(t, writer, rolelease.CreateOp("send", []byte("concurrent")))
					if deleted {
						apply(t, writer, rolelease.DeleteOp("send", 4))
					}
				}
				return answer, err
			}
			_, err = bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil,
				rolelease.UpdateOp("lease", []byte("cleared"), 1),
				rolelease.DeleteOp("send", 0),
				rolelease.CreateOp("other", []byte("new"))))
			if !errors.Is(err, rolelease.ErrConditionFailed) {
				t.Fatalf("stale absence batch = %v, want ErrConditionFailed", err)
			}
			lease, err := bucket.Get(t.Context(), "lease")
			if err != nil || lease.Deleted || lease.Revision != 1 || string(lease.Value) != "pending" {
				t.Fatalf("lease after stale absence = %+v, %v", lease, err)
			}
			other, err := bucket.Get(t.Context(), "other")
			if err != nil || !other.Deleted || other.Revision != 3 {
				t.Fatalf("other member after stale absence = %+v, %v", other, err)
			}
			send, err := bucket.Get(t.Context(), "send")
			if err != nil {
				t.Fatal(err)
			}
			if deleted {
				if !send.Deleted || send.Revision != 5 || len(send.Value) != 0 {
					t.Fatalf("concurrent SEND marker = %+v", send)
				}
			} else if send.Deleted || send.Revision != 4 || string(send.Value) != "concurrent" {
				t.Fatalf("concurrent SEND = %+v", send)
			}
		})
	}
}

func TestAtomicAbsentDeleteGuardRequiresDeleteMarkerRevision(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket,
		rolelease.CreateOp("lease", []byte("pending")),
		rolelease.CreateOp("send", []byte("old")))
	apply(t, bucket, rolelease.DeleteOp("send", 2))
	_, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil,
		rolelease.UpdateOp("lease", []byte("cleared"), 1),
		rolelease.DeleteOp("send", 0)))
	if !errors.Is(err, rolelease.ErrConditionFailed) {
		t.Fatalf("zero guard over marker = %v, want ErrConditionFailed", err)
	}
	lease, err := bucket.Get(t.Context(), "lease")
	if err != nil || lease.Deleted || lease.Revision != 1 || string(lease.Value) != "pending" {
		t.Fatalf("lease after refused marker guard = %+v, %v", lease, err)
	}
	marker, err := bucket.Get(t.Context(), "send")
	if err != nil || !marker.Deleted || marker.Revision != 3 {
		t.Fatalf("marker after refused zero guard = %+v, %v", marker, err)
	}
	got := apply(t, bucket,
		rolelease.UpdateOp("lease", []byte("cleared"), 1),
		rolelease.DeleteOp("send", marker.Revision))
	if !slices.Equal(got.Revisions, []uint64{4, 5}) {
		t.Fatalf("marker guard batch revisions = %v, want [4 5]", got.Revisions)
	}
	lease, err = bucket.Get(t.Context(), "lease")
	if err != nil || lease.Deleted || lease.Revision != 4 || string(lease.Value) != "cleared" {
		t.Fatalf("lease after marker guard = %+v, %v", lease, err)
	}
	marker, err = bucket.Get(t.Context(), "send")
	if err != nil || !marker.Deleted || marker.Revision != 5 || len(marker.Value) != 0 {
		t.Fatalf("marker after revision guard = %+v, %v", marker, err)
	}
}

func TestAtomicAbsentDeleteGuardSurvivesGuardedCreateRecheck(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	writer, err := NewBucket(t.Context(), conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, bucket,
		rolelease.CreateOp("lease", []byte("pending")),
		rolelease.CreateOp("other", []byte("old")))
	apply(t, bucket, rolelease.DeleteOp("other", 2))
	request := bucket.connection.requests
	raced := false
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err == nil && !raced && msg.Header.Get("Nats-Batch-Sequence") == "1" {
			raced = true
			apply(t, writer, rolelease.CreateOp("other", []byte("concurrent")))
			apply(t, writer, rolelease.DeleteOp("other", 4))
		}
		return answer, err
	}
	got := apply(t, bucket,
		rolelease.UpdateOp("lease", []byte("cleared"), 1),
		rolelease.DeleteOp("send", 0),
		rolelease.CreateOp("other", []byte("new")))
	if !slices.Equal(got.Revisions, []uint64{6, 7, 8}) {
		t.Fatalf("rechecked batch revisions = %v, want [6 7 8]", got.Revisions)
	}
	for _, row := range []struct {
		key      string
		value    string
		revision uint64
		deleted  bool
	}{
		{"lease", "cleared", 6, false},
		{"send", "", 7, true},
		{"other", "new", 8, false},
	} {
		entry, err := bucket.Get(t.Context(), row.key)
		if err != nil || entry.Deleted != row.deleted || entry.Revision != row.revision || string(entry.Value) != row.value {
			t.Fatalf("%s after guarded-create recheck = %+v, %v", row.key, entry, err)
		}
	}
}

func TestAtomicUpdateWithoutRevisionRefusesWholeBatch(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.CreateOp("lease", []byte("pending")))
	_, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil,
		rolelease.UpdateOp("lease", []byte("cleared"), 1),
		rolelease.UpdateOp("send", []byte("unexpected"), 0)))
	if err == nil {
		t.Fatal("zero-revision update was accepted")
	}
	lease, err := bucket.Get(t.Context(), "lease")
	if err != nil || lease.Deleted || lease.Revision != 1 || string(lease.Value) != "pending" {
		t.Fatalf("lease after zero-revision update = %+v, %v", lease, err)
	}
	if send, err := bucket.Get(t.Context(), "send"); !errors.Is(err, rolelease.ErrNotFound) {
		t.Fatalf("zero-revision update left SEND = %+v, %v", send, err)
	}
}

func TestStableListingSplitsMultiLastPagesAndCapturesFencedUpTo(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	apply(t, bucket, rolelease.PutOp(rolelease.StampKey, []byte("stamp")))
	for start := 0; start < 1030; start += 515 {
		ops := make([]rolelease.KeyOp, 0, 515)
		for i := start; i < start+515; i++ {
			ops = append(ops, rolelease.PutOp(fmt.Sprintf("lease.1.%04d", i), []byte("value")))
		}
		apply(t, bucket, ops...)
	}
	watch, err := conn.SubscribeSync("$JS.API.DIRECT.GET.KV_" + rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Unsubscribe()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	listing, err := bucket.List(t.Context(), "lease.1.>")
	if err != nil || len(listing.Entries) != 1030 || listing.LastSequence != 1031 {
		t.Fatalf("listing = %d entries through %d, %v", len(listing.Entries), listing.LastSequence, err)
	}
	for _, entry := range listing.Entries {
		if entry.UpTo < 1031 {
			t.Fatalf("%s reflected only through %d", entry.Key, entry.UpTo)
		}
	}
	sizes := make([]int, 0, 2)
	for range 2 {
		msg, err := watch.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		var req struct {
			Multi []string `json:"multi_last"`
			UpTo  uint64   `json:"up_to_seq"`
		}
		if err := json.Unmarshal(msg.Data, &req); err != nil || req.UpTo != 0 {
			t.Fatalf("direct request = %s, %v", msg.Data, err)
		}
		sizes = append(sizes, len(req.Multi))
	}
	if !slices.Equal(sizes, []int{1024, 8}) {
		t.Fatalf("direct page sizes = %v, want [1024 8] (stamp included)", sizes)
	}
}

func TestLeaderReadAcceptsTheRealLoneServer(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	leader, err := bucket.Leader(t.Context())
	if err != nil || leader.LastSequence != 0 || !leader.StampAbsent {
		t.Fatalf("empty leader = %+v, %v", leader, err)
	}
	apply(t, bucket, rolelease.PutOp(rolelease.StampKey, []byte("stamp")))
	leader, err = bucket.Leader(t.Context())
	if err != nil || leader.LastSequence != 1 || leader.StampAbsent {
		t.Fatalf("leader = %+v, %v", leader, err)
	}
}

func TestMailboxPersistsExactSequenceHeadersPublicationAndServerTime(t *testing.T) {
	t.Parallel()
	conn := testConnection(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef0123456789abcdef"
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.role.>"},
		Storage: jetstream.MemoryStorage, Metadata: map[string]string{"envoy_stream_id": id}, AllowMsgTTL: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := NewMailbox(t.Context(), conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	const subject = "notifications.envoy.mailbox.role.INFRA.reviewer"
	headers, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject: "roles.INFRA.reviewer", Sender: "ses_sender", PublicationID: native.MsgIDPublicationID("pub-1"),
		OriginProject: "INFRA", MailboxSubject: subject, MailboxStreamID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	headers = append(headers, native.HeaderField{Name: "X-Trace", Value: "first"}, native.HeaderField{Name: "X-Trace", Value: "second"})
	body, err := rolelease.EncodeStoredRoleCopy([]byte(`{"topic":"roles.INFRA.reviewer","payload":"body"}`), rolelease.StoredRoleWrapper{
		PublicationID: "pub-1", Role: "INFRA.reviewer", Project: "INFRA", SenderKind: rolelease.CallerSession,
		Route: rolelease.RouteListener, Caller: &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: "ses_sender"},
		Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
	})
	if err != nil {
		t.Fatal(err)
	}
	publish := rolelease.NewSendCopy(subject, header(headers, native.HeaderNatsMsgID), headers, body, time.Now()).WithExpectedLastSubjectSequence(0)
	publish.PublicationID = "pub-1"
	ack, err := mailbox.Publish(t.Context(), publish)
	if err != nil || ack.Sequence != 1 || ack.StreamID != id || ack.StoredAt.IsZero() || ack.Duplicate {
		t.Fatalf("publish = %+v, %v", ack, err)
	}
	got, err := mailbox.Get(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := stream.GetMsg(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != subject || got.Sequence != 1 || got.StreamID != id || got.PublicationID != "pub-1" ||
		got.MsgID != publish.MsgID || !got.StoredAt.Equal(raw.Time) || !got.StoredAt.Equal(ack.StoredAt) ||
		!slices.Equal(got.Body, body) || got.Digest.String() != header(headers, native.HeaderPublicationDigest) {
		t.Fatalf("stored copy = %+v; server time %s", got, raw.Time)
	}
	if !reflect.DeepEqual(got.Headers.Map(), map[string][]string(raw.Header)) {
		t.Fatalf("headers = %#v, server = %#v", got.Headers.Map(), raw.Header)
	}
	if header(got.Headers, native.HeaderOriginSubject) != "roles.INFRA.reviewer" || header(got.Headers, native.HeaderNatsTTL) != "never" ||
		!slices.Equal(got.Headers.Map()["X-Trace"], []string{"first", "second"}) {
		t.Fatalf("lost native headers: %#v", got.Headers)
	}
	copies, err := mailbox.Copies(t.Context(), subject, 0, 10)
	if err != nil || len(copies) != 1 || copies[0].Sequence != 1 {
		t.Fatalf("copies = %+v, %v", copies, err)
	}
	duplicate, err := mailbox.Publish(t.Context(), publish)
	if err != nil || !duplicate.Duplicate || duplicate.Sequence != 1 {
		t.Fatalf("duplicate = %+v, %v", duplicate, err)
	}
	wrong := publish
	wrong.MsgID = "different"
	wrong.Headers = nil
	if _, err := mailbox.Publish(t.Context(), wrong); !errors.Is(err, rolelease.ErrConditionFailed) {
		t.Fatalf("wrong predecessor = %v", err)
	}
	stopped := rolelease.NewSendCopy(subject, "stopped", nil, []byte("late"), time.Now().Add(-rolelease.CopyWindow))
	if _, err := mailbox.Publish(t.Context(), stopped); !errors.Is(err, rolelease.ErrCopyStopped) {
		t.Fatalf("late copy = %v", err)
	}
	info, err := mailbox.Info(t.Context())
	if err != nil || info.FirstSequence != 1 || info.LastSequence != 1 {
		t.Fatalf("refused publications changed stream: %+v, %v", info, err)
	}
}

func TestCancellationAndDisconnectRefuseLateWrites(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	attempt, cancel := context.WithCancel(t.Context())
	captured, err := NewBucket(attempt, conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := captured.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp("late", []byte("bad")))); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled helper wrote: %v", err)
	}
	if absent, err := bucket.Absent(t.Context(), "late"); err != nil || !absent {
		t.Fatalf("canceled write left data: %v, %v", absent, err)
	}
	conn.Close()
	if _, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp("closed", nil))); err == nil {
		t.Fatal("closed connection accepted a write")
	}
}

func TestConstructorsRefuseBufferedReconnectConnections(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	if _, err := NewBucket(t.Context(), conn, rolelease.LeaseBucket); err == nil {
		t.Fatal("constructor accepted the default reconnect buffer")
	}
	if _, err := NewMailbox(t.Context(), conn, native.MailboxStream); err == nil {
		t.Fatal("constructor accepted the default reconnect buffer")
	}
}

func TestStoreFullRefusesTheWholeAtomicBatch(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), "KV_"+rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.MaxBytes = 1024
	if _, err := js.UpdateStream(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	_, err = bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil,
		rolelease.PutOp("a", []byte("small")), rolelease.PutOp("b", []byte(strings.Repeat("b", 2048)))))
	if !errors.Is(err, rolelease.ErrStoreFull) {
		t.Fatalf("full batch = %v", err)
	}
	listing, err := bucket.List(t.Context())
	if err != nil || len(listing.Entries) != 0 {
		t.Fatalf("full batch had a partial effect: %+v, %v", listing, err)
	}
}

func TestListingNamesItsFiltersAndTheLeadersLastSequence(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp("adm.1.a", []byte("a")), rolelease.PutOp("adm.2.b", []byte("b")), rolelease.PutOp("lease.1.c", []byte("c")))
	last := apply(t, bucket, rolelease.PutOp("other", []byte("d"))).Revisions[0]
	for _, row := range []struct {
		filters []string
		keys    []string
	}{
		{nil, []string{"adm.1.a", "adm.2.b", "lease.1.c", "other"}},
		{[]string{"adm.1.*", "adm.>", "lease.1.>"}, []string{"adm.1.a", "adm.2.b", "lease.1.c"}},
		{[]string{"fwd.1"}, nil},
	} {
		asked := slices.Clone(row.filters)
		listing, err := bucket.List(t.Context(), asked...)
		if err != nil {
			t.Fatal(err)
		}
		clear(asked)
		var keys []string
		for _, entry := range listing.Entries {
			keys = append(keys, entry.Key)
		}
		if !slices.Equal(listing.Filters, row.filters) || !slices.Equal(keys, row.keys) || listing.LastSequence != last || listing.Tail != last {
			t.Fatalf("listing of %q = keys %q, filters %q, last %d, tail %d; want keys %q at %d", row.filters, keys, listing.Filters, listing.LastSequence, listing.Tail, row.keys, last)
		}
	}
}

func TestLeaderAbsenceRetries404AndPreservesUnreadable(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp("unreadable", []byte("live")))
	var calls atomic.Int32
	request := bucket.connection.requests
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if strings.Contains(msg.Subject, ".STREAM.MSG.GET.") {
			calls.Add(1)
			return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}, nil
		}
		return request(ctx, msg)
	}
	absent, err := bucket.Absent(t.Context(), "unreadable")
	if absent || !errors.Is(err, rolelease.ErrUnreadableSubject) || calls.Load() != 2 {
		t.Fatalf("listed unreadable = %v, %v, %d leader gets", absent, err, calls.Load())
	}
}
