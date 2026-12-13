package handover_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// markedBucket is the bucket the marked-write rows write: one of the two the hand-over's reader
// reads, made from the declaration.
const markedBucket = bus.WebhookRedeliveryBucket

// quiet is how long a second connection hears nothing more once a call has returned before it
// takes what it heard as all the call sent: what the call sent has reached the server by then.
const quiet = 500 * time.Millisecond

// markedRig is one row's stores, made from the declaration on a NATS account of their own, with
// the processor's marked handle of markedBucket, the unmarked handle it was marked from, and a
// second connection that hears the account and reads the bucket's stream from its leader.
type markedRig struct {
	conn          *natsgo.Conn
	wire          *natsgo.Conn
	reads         natsgo.JetStreamContext
	plain, marked bus.KeyValue
}

func newMarkedRig(t *testing.T) *markedRig {
	t.Helper()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	intaketest.MakeStores(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	plain, err := bus.OpenKeyValue(t.Context(), conn, js, markedBucket)
	require.NoError(t, err, "open %s", markedBucket)
	wire := testnats.Connect(t, uri)
	reads, err := wire.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return &markedRig{conn: conn, wire: wire, reads: reads, plain: plain, marked: plain.MarkedBy(bus.IntakeProcessorMark)}
}

// stored is the message the bucket's stream stores at revision, with the headers it stores, read
// from the stream's leader.
func (r *markedRig) stored(t *testing.T, revision uint64) *natsgo.RawStreamMsg {
	t.Helper()
	msg, err := r.reads.GetMsg("KV_"+markedBucket, revision)
	require.NoError(t, err, "read the message at %d", revision)
	return msg
}

// newest is key's newest message in the bucket's stream, with the headers it stores, read from the
// stream's leader.
func (r *markedRig) newest(t *testing.T, key string) *natsgo.RawStreamMsg {
	t.Helper()
	msg, err := r.reads.GetLastMsg("KV_"+markedBucket, testnats.KVSubject(markedBucket, key))
	require.NoError(t, err, "read the newest message of %s", key)
	return msg
}

// sent is each message the second connection hears published to key's subject while call runs, up
// to a quiet once call has returned: each write and delete of key the call sent.
func (r *markedRig) sent(t *testing.T, key string, call func()) []*natsgo.Msg {
	t.Helper()
	sub, err := r.wire.SubscribeSync(testnats.KVSubject(markedBucket, key))
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, r.wire.Flush())
	call()
	var sent []*natsgo.Msg
	for {
		msg, err := sub.NextMsg(quiet)
		if errors.Is(err, natsgo.ErrTimeout) {
			return sent
		}
		require.NoError(t, err, "hear the writes of %s", key)
		sent = append(sent, msg)
	}
}

// wantMarked fails the test unless header, a write's headers as it was sent or stored, names the
// processor as its writer, the KV operation op ("" for a put) and the expected last subject
// sequence fence, or none where fence is "".
func wantMarked(t *testing.T, what string, header natsgo.Header, op, fence string) {
	t.Helper()
	require.Equal(t, "intake-processor", header.Get(bus.WriterHeader), "%s: the writer's mark", what)
	require.Equal(t, op, header.Get("KV-Operation"), "%s: the KV operation", what)
	require.Equal(t, fence, header.Get(natsgo.ExpectedLastSubjSeqHdr), "%s: the revision the write names", what)
}

func revisionOf(revision uint64) string { return strconv.FormatUint(revision, 10) }

// Each write of bus.KeyValue on the processor's marked path lands with the processor's mark, its
// KV operation and, where its call names one, the revision it names, read back from the bucket's
// stream; or it is refused before anything is sent. The inventory is the handle's whole method
// set: every method is a write a row below makes, a read, a handle a marked one answers nil for,
// or a fact of the handle, so a write added to bus.KeyValue fails the test until it has a row, and
// PurgeDeletes, which leaves no message to mark, is no method at all. The rows: a put of each kind;
// a Create of a new key at revision 0, one over a delete marker and one over a purge marker each at
// the marker's revision, and one over a live value refused with nats.ErrKeyExists; an Update at the
// key's revision and a stale one refused; a Delete and a Purge with no option; a stale DeleteExact
// that leaves the newer record and returns its conflict, and one at the newest revision; DeleteAt
// and DeleteAtRead at the revision read; DeleteAt's recovery of a record the server stored by a
// RePublish, both its deletes marked, each at its own revision; the calls under a context, a
// PutWithin, a CreateWithin of a new key, one over a live value refused and one over DeleteWithin's
// marker, an UpdateWithin and a stale one refused, and a stale DeleteExactWithin and one at the
// newest revision; and the refusals of a Delete and a Purge given a nats.DeleteOpt, of a
// DeleteWithin given a jetstream.KVDeleteOpt and of a DeleteExact and a DeleteExactWithin at
// revision 0, none of them sent.
func TestEveryWriteOfTheProcessorCarriesItsMark(t *testing.T) {
	t.Parallel()
	writes := []string{"Create", "CreateWithin", "Delete", "DeleteAt", "DeleteAtRead", "DeleteExact", "DeleteExactWithin", "DeleteWithin",
		"Purge", "Put", "PutString", "PutWithin", "Update", "UpdateWithin"}
	reads := []string{"Get", "GetFromLeader", "GetLatest", "GetLatestFromLeader", "GetRevision", "GetRevisionFromLeader", "GetWithin", "HeldEntries",
		"NewestFromLeader", "NextFromLeader", "ReadFromLeader", "ReadHistory", "ReadStored", "ReadStreamState", "RefusesDelete", "RefusesRead", "RefusesWrite",
		"Status", "StoredKeys", "VisitStoredKeys", "WatchFilteredKeys", "WatchKeys"}
	unmarkedHandles := []string{"Legacy", "Streams", "WatchHandle"}
	facts := []string{"Bucket", "Conn", "Mark", "MarkedBy", "MaxPayload", "Opened"}
	handle := reflect.TypeFor[bus.KeyValue]()
	for i := range handle.NumMethod() {
		name := handle.Method(i).Name
		classes := 0
		for _, class := range [][]string{writes, reads, unmarkedHandles, facts} {
			if slices.Contains(class, name) {
				classes++
			}
		}
		require.Equal(t, 1, classes, "bus.KeyValue.%s is in %d classes of the inventory, want exactly one", name, classes)
	}
	for _, class := range [][]string{writes, reads, unmarkedHandles, facts} {
		for _, name := range class {
			_, ok := handle.MethodByName(name)
			require.True(t, ok, "the inventory names bus.KeyValue.%s, which is no method", name)
		}
	}
	_, purgesDeletes := handle.MethodByName("PurgeDeletes")
	require.False(t, purgesDeletes, "bus.KeyValue has PurgeDeletes, which removes markers and stores no message to mark")

	r := newMarkedRig(t)
	kv := r.marked
	require.Equal(t, "intake-processor", bus.IntakeProcessorMark.String())
	require.Equal(t, bus.IntakeProcessorMark, kv.Mark())
	require.Equal(t, bus.WriterMark{}, r.plain.Mark(), "the handle the marked one was made from marks nothing")
	for _, unmarked := range []struct {
		name          string
		marked, plain any
	}{
		{"Legacy", kv.Legacy(), r.plain.Legacy()},
		{"WatchHandle", kv.WatchHandle(), r.plain.WatchHandle()},
		{"Streams", kv.Streams(), r.plain.Streams()},
	} {
		require.Nil(t, unmarked.marked, "the marked handle's %s, whose writes are unmarked", unmarked.name)
		require.NotNil(t, unmarked.plain, "control: the unmarked handle's %s", unmarked.name)
	}
	value := []byte(`{"delivery":"example"}`)
	covered := map[string]bool{}

	revision, err := kv.Put("marked_put", value)
	require.NoError(t, err)
	wantMarked(t, "Put", r.stored(t, revision).Header, "", "")
	revision, err = kv.PutString("marked_put_string", string(value))
	require.NoError(t, err)
	wantMarked(t, "PutString", r.stored(t, revision).Header, "", "")
	covered["Put"], covered["PutString"] = true, true

	created, err := kv.Create("marked_create", value)
	require.NoError(t, err)
	wantMarked(t, "Create of a new key", r.stored(t, created).Header, "", "0")
	_, err = kv.Create("marked_create", value)
	require.ErrorIs(t, err, natsgo.ErrKeyExists, "a Create over a live value")
	require.True(t, bus.IsCASConflict(err))
	require.Equal(t, created, r.newest(t, "marked_create").Sequence, "a Create over a live value stored nothing")
	updated, err := kv.Update("marked_create", value, created)
	require.NoError(t, err)
	wantMarked(t, "Update", r.stored(t, updated).Header, "", revisionOf(created))
	_, err = kv.Update("marked_create", value, created)
	require.ErrorIs(t, err, natsgo.ErrKeyExists, "a stale Update")
	require.True(t, bus.IsCASConflict(err))
	require.Equal(t, updated, r.newest(t, "marked_create").Sequence, "a stale Update stored nothing")
	covered["Create"], covered["Update"] = true, true

	for _, over := range []struct {
		name, op string
		remove   func(key string) error
	}{
		{"Delete", "DEL", func(key string) error { return kv.Delete(key) }},
		{"Purge", "PURGE", func(key string) error { return kv.Purge(key) }},
	} {
		key := "marked_" + over.op
		_, err := kv.Put(key, value)
		require.NoError(t, err)
		require.NoError(t, over.remove(key), "%s(%s)", over.name, key)
		marker := r.newest(t, key)
		wantMarked(t, over.name, marker.Header, over.op, "")
		if over.op == "PURGE" {
			require.Equal(t, natsgo.MsgRollupSubject, marker.Header.Get(natsgo.MsgRollup), "a purge rolls the key's earlier messages up")
		}
		recreated, err := kv.Create(key, value)
		require.NoError(t, err, "a Create over the %s marker", over.op)
		wantMarked(t, "a Create over the "+over.op+" marker", r.stored(t, recreated).Header, "", revisionOf(marker.Sequence))
		covered[over.name] = true
	}

	answered, err := kv.Put("marked_exact", value)
	require.NoError(t, err)
	newer, err := kv.Put("marked_exact", []byte(`{"delivery":"newer"}`))
	require.NoError(t, err)
	err = kv.DeleteExact("marked_exact", answered)
	require.True(t, bus.IsCASConflict(err), "a stale DeleteExact = %v, want its conflict", err)
	require.ErrorIs(t, err, natsgo.ErrKeyRevisionMismatch)
	require.Equal(t, newer, r.newest(t, "marked_exact").Sequence, "a stale DeleteExact took the newer record")
	require.NoError(t, kv.DeleteExact("marked_exact", newer))
	wantMarked(t, "DeleteExact", r.newest(t, "marked_exact").Header, "DEL", revisionOf(newer))
	covered["DeleteExact"] = true

	read, err := kv.Put("marked_at", value)
	require.NoError(t, err)
	deletedAt, err := kv.DeleteAt(t.Context(), "marked_at", read)
	require.NoError(t, err)
	require.Equal(t, read, deletedAt)
	wantMarked(t, "DeleteAt", r.newest(t, "marked_at").Header, "DEL", revisionOf(read))
	read, err = kv.Put("marked_at_read", value)
	require.NoError(t, err)
	deleted, err := kv.DeleteAtRead(t.Context(), "marked_at_read")
	require.NoError(t, err)
	require.Equal(t, bus.LeaderEntry{Kind: bus.LeaderPut, Revision: read, Value: value}, deleted)
	wantMarked(t, "DeleteAtRead", r.newest(t, "marked_at_read").Header, "DEL", revisionOf(read))

	read, err = kv.Put("marked_at_server", value)
	require.NoError(t, err)
	republished := testnats.RepublishesKey(t, r.conn, markedBucket, "marked_at_server", value)
	require.NotEmpty(t, r.stored(t, republished).Header.Get(natsgo.JSSequence), "the RePublish stores the server's headers")
	sent := r.sent(t, "marked_at_server", func() { deletedAt, err = kv.DeleteAt(t.Context(), "marked_at_server", read) })
	require.NoError(t, err, "DeleteAt over the server's message")
	require.Equal(t, republished, deletedAt, "DeleteAt's recovery deletes the server's message at the sequence it is stored at")
	require.Len(t, sent, 2, "DeleteAt over the server's message sends the delete at the read and its recovery's")
	for i, fence := range []uint64{read, republished} {
		wantMarked(t, "DeleteAt's delete "+strconv.Itoa(i+1), sent[i].Header, "DEL", revisionOf(fence))
	}
	wantMarked(t, "DeleteAt's recovery", r.newest(t, "marked_at_server").Header, "DEL", revisionOf(republished))
	covered["DeleteAt"], covered["DeleteAtRead"] = true, true

	revision, err = kv.PutWithin(t.Context(), "marked_put_within", value)
	require.NoError(t, err)
	wantMarked(t, "PutWithin", r.stored(t, revision).Header, "", "")
	created, err = kv.CreateWithin(t.Context(), "marked_within", value)
	require.NoError(t, err)
	wantMarked(t, "CreateWithin of a new key", r.stored(t, created).Header, "", "0")
	_, err = kv.CreateWithin(t.Context(), "marked_within", value)
	require.ErrorIs(t, err, natsgo.ErrKeyExists, "a CreateWithin over a live value")
	require.True(t, bus.IsCASConflict(err))
	require.Equal(t, created, r.newest(t, "marked_within").Sequence, "a CreateWithin over a live value stored nothing")
	updated, err = kv.UpdateWithin(t.Context(), "marked_within", value, created)
	require.NoError(t, err)
	wantMarked(t, "UpdateWithin", r.stored(t, updated).Header, "", revisionOf(created))
	_, err = kv.UpdateWithin(t.Context(), "marked_within", value, created)
	require.ErrorIs(t, err, natsgo.ErrKeyExists, "a stale UpdateWithin")
	require.True(t, bus.IsCASConflict(err))
	require.Equal(t, updated, r.newest(t, "marked_within").Sequence, "a stale UpdateWithin stored nothing")
	require.NoError(t, kv.DeleteWithin(t.Context(), "marked_within"))
	marker := r.newest(t, "marked_within")
	wantMarked(t, "DeleteWithin", marker.Header, "DEL", "")
	recreated, err := kv.CreateWithin(t.Context(), "marked_within", value)
	require.NoError(t, err, "a CreateWithin over DeleteWithin's marker")
	wantMarked(t, "a CreateWithin over DeleteWithin's marker", r.stored(t, recreated).Header, "", revisionOf(marker.Sequence))
	newer, err = kv.PutWithin(t.Context(), "marked_within", []byte(`{"delivery":"newer"}`))
	require.NoError(t, err)
	err = kv.DeleteExactWithin(t.Context(), "marked_within", recreated)
	require.True(t, bus.IsCASConflict(err), "a stale DeleteExactWithin = %v, want its conflict", err)
	require.ErrorIs(t, err, natsgo.ErrKeyRevisionMismatch)
	require.Equal(t, newer, r.newest(t, "marked_within").Sequence, "a stale DeleteExactWithin took the newer record")
	require.NoError(t, kv.DeleteExactWithin(t.Context(), "marked_within", newer))
	wantMarked(t, "DeleteExactWithin", r.newest(t, "marked_within").Header, "DEL", revisionOf(newer))
	covered["PutWithin"], covered["CreateWithin"], covered["UpdateWithin"] = true, true, true
	covered["DeleteWithin"], covered["DeleteExactWithin"] = true, true

	kept, err := kv.Put("marked_refused", value)
	require.NoError(t, err)
	var deleteErr, purgeErr, exactErr, withinErr, exactWithinErr error
	sent = r.sent(t, "marked_refused", func() {
		deleteErr = kv.Delete("marked_refused", natsgo.LastRevision(kept))
		purgeErr = kv.Purge("marked_refused", natsgo.LastRevision(kept))
		exactErr = kv.DeleteExact("marked_refused", 0)
		withinErr = kv.DeleteWithin(t.Context(), "marked_refused", jetstream.LastRevision(kept))
		exactWithinErr = kv.DeleteExactWithin(t.Context(), "marked_refused", 0)
	})
	for _, refused := range []struct {
		name      string
		err, want error
	}{
		{"a Delete given a nats.DeleteOpt", deleteErr, bus.ErrUnmarkable},
		{"a Purge given a nats.DeleteOpt", purgeErr, bus.ErrUnmarkable},
		{"a DeleteExact at revision 0", exactErr, bus.ErrNoRevision},
		{"a DeleteWithin given a jetstream.KVDeleteOpt", withinErr, bus.ErrUnmarkable},
		{"a DeleteExactWithin at revision 0", exactWithinErr, bus.ErrNoRevision},
	} {
		require.ErrorIs(t, refused.err, refused.want, refused.name)
		require.ErrorIs(t, refused.err, bus.ErrRefused, refused.name)
	}
	require.Empty(t, sent, "a refused write sent something")
	require.Equal(t, kept, r.newest(t, "marked_refused").Sequence, "a refused write changed the key")

	for _, name := range writes {
		require.True(t, covered[name], "no row writes through bus.KeyValue.%s", name)
	}
}

// observation is what a reader of the bucket reads of a key after one write of it: the value
// Dispatch's and the listener's nats.KeyValue Get answers, whether it answers no key, and whether
// the revision it answers is the one the write answered.
type observation struct {
	value     string
	absent    bool
	revisions bool
}

// A marked put, update and delete read as an unmarked one does through every reader of the bucket
// that is not the hand-over's: Dispatch's and the listener's legacy nats.KeyValue Get, at the
// revision each write answered and as no key once deleted; the listener's watch of the bucket
// (bus.KeyValue.WatchKeys, which kvwatch follows it with), each change with its operation and its
// value; and GetLatest's marker read, which answers the delete marker's revision. The same writes
// of a key through an unmarked handle are the control: each reading of the two keys is the same.
func TestAMarkedWriteReadsTheSameThroughTheKeyValueAPI(t *testing.T) {
	t.Parallel()
	r := newMarkedRig(t)
	legacy, err := r.reads.KeyValue(markedBucket)
	require.NoError(t, err)
	listener, err := bus.OpenKeyValue(t.Context(), r.wire, r.reads, markedBucket)
	require.NoError(t, err)
	watching, cancel := context.WithCancel(t.Context())
	defer cancel()
	watcher, err := listener.WatchKeys(watching, "same.*", jetstream.UpdatesOnly())
	require.NoError(t, err)
	defer func() {
		_ = watcher.Stop()
		bus.DrainWatcher(watcher)
	}()

	observe := func(key string, answered uint64) observation {
		entry, err := legacy.Get(key)
		if errors.Is(err, natsgo.ErrKeyNotFound) {
			return observation{absent: true}
		}
		require.NoError(t, err, "Get(%s)", key)
		return observation{value: string(entry.Value()), revisions: entry.Revision() == answered}
	}
	type change struct {
		op    jetstream.KeyValueOp
		value string
	}
	nextChange := func(key string) change {
		entry := testwait.Receive(t, "the watch's next change of "+key, watcher.Updates())
		require.NotNil(t, entry, "a watch of updates only delivers no end of its first reading")
		require.Equal(t, key, entry.Key(), "the watch delivered another key")
		return change{op: entry.Operation(), value: string(entry.Value())}
	}
	// markedBucket keeps History=1, so each write must be observed by the watch before the next
	// write overwrites and evicts it from the stream.
	writeAndRead := func(kv bus.KeyValue, key string) ([]observation, []change, uint64) {
		var seen []observation
		var changes []change
		put, err := kv.Put(key, []byte("put"))
		require.NoError(t, err, "put %s", key)
		seen = append(seen, observe(key, put))
		changes = append(changes, nextChange(key))
		updated, err := kv.Update(key, []byte("updated"), put)
		require.NoError(t, err, "update %s", key)
		seen = append(seen, observe(key, updated))
		changes = append(changes, nextChange(key))
		require.NoError(t, kv.DeleteExact(key, updated), "delete %s", key)
		seen = append(seen, observe(key, 0))
		changes = append(changes, nextChange(key))
		latest, err := listener.GetLatest(key)
		require.ErrorIs(t, err, natsgo.ErrKeyNotFound, "GetLatest(%s) after its delete", key)
		return seen, changes, latest.Revision
	}
	unmarked, unmarkedChanges, unmarkedMarker := writeAndRead(r.plain, "same.plain")
	marked, markedChanges, markedMarker := writeAndRead(r.marked, "same.marked")
	require.Equal(t, []observation{{value: "put", revisions: true}, {value: "updated", revisions: true}, {absent: true}}, unmarked,
		"control: the unmarked writes as Get reads them")
	require.Equal(t, unmarked, marked, "the marked writes as Get reads them")
	for key, marker := range map[string]uint64{"same.plain": unmarkedMarker, "same.marked": markedMarker} {
		require.Equal(t, r.newest(t, key).Sequence, marker, "GetLatest(%s) answers the delete marker's revision", key)
	}

	want := []change{{jetstream.KeyValuePut, "put"}, {jetstream.KeyValuePut, "updated"}, {jetstream.KeyValueDelete, ""}}
	require.Equal(t, want, unmarkedChanges, "control: the unmarked changes as the watch delivers them")
	require.Equal(t, want, markedChanges, "the marked changes as the watch delivers them")
}
