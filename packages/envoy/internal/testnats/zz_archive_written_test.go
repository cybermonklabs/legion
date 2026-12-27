//go:build unix

package testnats

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/s2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats-server/v2/server/archive"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type writtenArchive struct {
	state     natsserver.StreamState
	consumers []natsserver.SnapshotConsumerState
	msgs      []proofMsg
	noEndMark bool
}

func putEntry(w *archive.Writer, name string, seq uint64, nanos int64, header, body []byte) error {
	if err := w.WriteHeader(&archive.Header{Name: name, Sequence: seq, Timestamp: nanos, HeaderSize: int64(len(header)), PayloadSize: int64(len(body))}); err != nil {
		return err
	}
	for _, part := range [][]byte{header, body} {
		if _, err := w.Write(part); err != nil {
			return err
		}
	}
	return nil
}

func putHead(w *archive.Writer, state natsserver.StreamState, consumers []natsserver.SnapshotConsumerState) error {
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	now := time.Now().UnixNano()
	if err := putEntry(w, "state.json", 0, now, nil, encoded); err != nil {
		return err
	}
	for _, c := range consumers {
		if encoded, err = json.Marshal(c); err != nil {
			return err
		}
		if err := putEntry(w, "consumers/"+c.Name, 0, now, nil, encoded); err != nil {
			return err
		}
	}
	return nil
}

func (a writtenArchive) encode(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	compressed := s2.NewWriter(&out)
	w := archive.NewWriter(compressed)
	err := putHead(w, a.state, a.consumers)
	for _, m := range a.msgs {
		if err == nil {
			err = putEntry(w, m.subject, m.seq, m.nanos, m.header, m.body)
		}
	}
	if err == nil && !a.noEndMark {
		err = putEntry(w, "", 0, 0, nil, nil)
	}
	if err == nil {
		err = w.Close()
	}
	if err == nil {
		err = compressed.Close()
	}
	if err != nil {
		t.Fatalf("write the archive: %v", err)
	}
	return out.Bytes()
}

func storedBytes(m proofMsg) uint64 {
	size := 22 + len(m.subject) + len(m.body) + 8
	if len(m.header) != 0 {
		size += 4 + len(m.header)
	}
	return uint64(size)
}

func stateOf(msgs []proofMsg, last uint64, consumers int) natsserver.StreamState {
	state := natsserver.StreamState{Msgs: uint64(len(msgs)), LastSeq: last, FirstSeq: last + 1, Consumers: consumers}
	for i, m := range msgs {
		if i == 0 {
			state.FirstSeq, state.FirstTime = m.seq, time.Unix(0, m.nanos).UTC()
		}
		state.LastTime = time.Unix(0, m.nanos).UTC()
		state.Bytes += storedBytes(m)
	}
	return state
}

type copiedPiece struct {
	from, to uint64
	data     []byte
}

func nextStored(t *testing.T, conn *natsgo.Conn, stream string, from uint64) (proofMsg, bool) {
	t.Helper()
	answer := must[*natsgo.Msg](t, "get the next message")(conn.Request("$JS.API.STREAM.MSG.GET."+stream, fmt.Appendf(nil, `{"seq":%d,"next_by_subj":">"}`, from), 10*time.Second))
	var got natsserver.JSApiMsgGetResponse
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != nil {
		if got.Error.ErrCode != uint16(natsserver.JSNoMessageFoundErr) {
			t.Fatalf("get the message after %d of %s: %v", from, stream, got.Error)
		}
		return proofMsg{}, false
	}
	m := got.Message
	return proofMsg{subject: m.Subject, seq: m.Sequence, header: m.Header, body: m.Data, nanos: m.Time.UnixNano()}, true
}

func copyPiece(t *testing.T, conn *natsgo.Conn, stream string, after uint64) copiedPiece {
	t.Helper()
	info, _ := infoOf(t, conn, stream)
	last := info.State.LastSeq
	var msgs []proofMsg
	for from := after + 1; from <= last; {
		m, found := nextStored(t, conn, stream, from)
		if !found || m.seq > last {
			break
		}
		msgs = append(msgs, m)
		from = m.seq + 1
	}
	piece := copiedPiece{from: after + 1, to: last, data: writtenArchive{state: stateOf(msgs, last, 0), msgs: msgs}.encode(t)}
	t.Logf("piece of %s: covers %d to %d, holds %d messages, %d bytes", stream, piece.from, piece.to, len(msgs), len(piece.data))
	return piece
}

func joinPieces(t *testing.T, pieces []copiedPiece, consumers ...natsserver.SnapshotConsumerState) writtenArchive {
	t.Helper()
	var msgs []proofMsg
	for i, p := range pieces {
		if i > 0 && p.from != pieces[i-1].to+1 {
			t.Fatalf("piece %d starts at %d, the one before ends at %d", i, p.from, pieces[i-1].to)
		}
		d := decodeArchive([][]byte{p.data})
		if d.err != nil || !d.endMark || uint64(len(d.msgs)) != d.state.Msgs {
			t.Fatalf("piece %d: %v, end mark %t, %d of %d messages", i, d.err, d.endMark, len(d.msgs), d.state.Msgs)
		}
		msgs = append(msgs, d.msgs...)
	}
	return writtenArchive{state: stateOf(msgs, pieces[len(pieces)-1].to, len(consumers)), consumers: consumers, msgs: msgs}
}

type streamReader struct {
	conn     *natsgo.Conn
	stream   string
	consumer jetstream.Consumer
	got      []proofMsg
	unsorted int
	fetchErr error
}

func readerOf(t *testing.T, conn *natsgo.Conn, js jetstream.JetStream, stream string, policy jetstream.DeliverPolicy) *streamReader {
	t.Helper()
	config := jetstream.ConsumerConfig{DeliverPolicy: policy, AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, Replicas: 1, InactiveThreshold: 5 * time.Minute}
	if policy == jetstream.DeliverLastPerSubjectPolicy {
		config.FilterSubject = must[jetstream.Stream](t, "open the stream")(js.Stream(Context(t), stream)).CachedInfo().Config.Subjects[0]
	}
	return &streamReader{conn: conn, stream: stream, consumer: must[jetstream.Consumer](t, "create the reader")(js.CreateConsumer(Context(t), stream, config))}
}

func readerOn(t *testing.T, conn *natsgo.Conn, js jetstream.JetStream, stream, member string) *streamReader {
	t.Helper()
	for range 60 {
		reader := readerOf(t, conn, js, stream, jetstream.DeliverAllPolicy)
		info := reader.consumer.CachedInfo()
		if info.Cluster != nil && info.Cluster.Leader == member {
			return reader
		}
		if err := js.DeleteConsumer(Context(t), stream, info.Name); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("no reader of %s came to %s", stream, member)
	return nil
}

func (r *streamReader) read(t *testing.T, n int, wait time.Duration) int {
	t.Helper()
	before := len(r.got)
	batch := must[jetstream.MessageBatch](t, "fetch")(r.consumer.Fetch(n, jetstream.FetchMaxWait(wait)))
	for m := range batch.Messages() {
		meta := must[*jetstream.MsgMetadata](t, "read the metadata")(m.Metadata())
		var header []byte
		if len(m.Headers()) != 0 {
			var encoded bytes.Buffer
			encoded.WriteString("NATS/1.0\r\n")
			if err := http.Header(m.Headers()).Write(&encoded); err != nil {
				t.Fatal(err)
			}
			encoded.WriteString("\r\n")
			header = encoded.Bytes()
		}
		if meta.Sequence.Stream <= r.highest() {
			r.unsorted++
		}
		r.got = append(r.got, proofMsg{subject: m.Subject(), seq: meta.Sequence.Stream, header: header, body: m.Data(), nanos: meta.Timestamp.UnixNano()})
	}
	r.fetchErr = batch.Error()
	return len(r.got) - before
}

func (r *streamReader) highest() uint64 {
	if len(r.got) == 0 {
		return 0
	}
	return r.got[len(r.got)-1].seq
}

func (r *streamReader) drained(t *testing.T) (pending uint64, all bool) {
	t.Helper()
	info := must[*jetstream.ConsumerInfo](t, "read the reader's state")(r.consumer.Info(Context(t)))
	return info.NumPending, info.NumPending == 0 && info.Delivered.Consumer == uint64(len(r.got))
}

func highestHeld(state natsserver.StreamState) uint64 {
	for seq := state.LastSeq; seq > 0 && state.Msgs > 0; seq-- {
		if !goneFrom(state, seq) {
			return seq
		}
	}
	return 0
}

func (r *streamReader) untilCaughtUp(t *testing.T, batch int) (natsserver.StreamState, uint64) {
	t.Helper()
	for {
		info, _ := infoOf(t, r.conn, r.stream)
		for {
			if _, all := r.drained(t); all {
				break
			}
			r.read(t, batch, 250*time.Millisecond)
		}
		if r.highest() >= highestHeld(info.State) {
			return info.State, max(info.State.LastSeq, r.highest())
		}
	}
}

func headersInOrder(t *testing.T, m proofMsg) proofMsg {
	t.Helper()
	if len(m.header) == 0 {
		return m
	}
	lines := must[natsgo.Header](t, "decode a header")(natsgo.DecodeHeadersMsg(m.header))
	var encoded bytes.Buffer
	encoded.WriteString("NATS/1.0\r\n")
	if err := http.Header(lines).Write(&encoded); err != nil {
		t.Fatal(err)
	}
	encoded.WriteString("\r\n")
	m.header = encoded.Bytes()
	return m
}

func newestOfEach(msgs []proofMsg) []proofMsg {
	newest := map[string]uint64{}
	for _, m := range msgs {
		newest[m.subject] = max(newest[m.subject], m.seq)
	}
	return slices.DeleteFunc(slices.Clone(msgs), func(m proofMsg) bool { return newest[m.subject] != m.seq })
}

func TestWrittenArchiveOfABucket(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	for _, copies := range []int{1, 3} {
		t.Run(fmt.Sprintf("into_%d_copies", copies), func(t *testing.T) { restoreABucket(t, cluster, conn, js, copies) })
	}
}

func restoreABucket(t *testing.T, cluster *Cluster, conn *natsgo.Conn, js jetstream.JetStream, copies int) {
	ctx := Context(t)
	bucket := fmt.Sprintf("watched%d", copies)
	stream, prefix := "KV_"+bucket, "$KV."+bucket+"."
	kv := must[jetstream.KeyValue](t, "create the bucket")(js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3, Storage: jetstream.FileStorage, LimitMarkerTTL: time.Hour}))
	key := func(i int) string { return fmt.Sprintf("k%02d", i) }
	put := func(i int) uint64 {
		return must[uint64](t, "put")(kv.Put(ctx, key(i), fmt.Appendf(nil, "value of %d at %d", i, time.Now().UnixNano())))
	}
	purgeWithNoTrace := func(i int) {
		_ = must[*natsgo.Msg](t, "purge a key's subject")(conn.Request("$JS.API.STREAM.PURGE."+stream, fmt.Appendf(nil, `{"filter":%q}`, prefix+key(i)), 5*time.Second))
	}
	const keys, shortLived = 40, 12 * time.Second
	began := time.Now()
	for i := 1; i <= keys; i++ {
		if i == 3 {
			_ = must[uint64](t, "create a key with a TTL")(kv.Create(ctx, key(i), []byte("short"), jetstream.KeyTTL(shortLived)))
			continue
		}
		put(i)
	}
	if err := kv.Delete(ctx, key(4)); err != nil {
		t.Fatal(err)
	}
	if err := kv.Purge(ctx, key(5)); err != nil {
		t.Fatal(err)
	}
	atStart, _ := infoOf(t, conn, stream)
	naive := readerOf(t, conn, js, stream, jetstream.DeliverLastPerSubjectPolicy)
	reader := readerOf(t, conn, js, stream, jetstream.DeliverLastPerSubjectPolicy)
	reader.read(t, 18, time.Second)
	naive.read(t, 18, time.Second)
	t.Logf("the bucket holds %s; both readers have read up to %d", stateLine(atStart.State), reader.highest())
	t.Logf("then: k06, already read, is put again as %d; k31, not read yet, as %d", put(6), put(31))
	for i, change := range map[int]func(context.Context, string, ...jetstream.KVDeleteOpt) error{32: kv.Delete, 33: kv.Purge} {
		if err := change(ctx, key(i)); err != nil {
			t.Fatal(err)
		}
	}
	purgeWithNoTrace(7)
	purgeWithNoTrace(34)
	lastPut := put(35)
	purgeWithNoTrace(35)
	t.Logf("k32 is deleted and k33 purged, each with its marker; k07, already read, and k34 are purged with no marker; k35 is put as %d and purged with no marker", lastPut)

	for naive.highest() < atStart.State.LastSeq && naive.read(t, 1, time.Second) > 0 {
	}
	live := map[string]proofMsg{}
	state, last := reader.untilCaughtUp(t, 5)
	otherOrder := 0
	for _, m := range readStored(t, conn, stream, 1, state.LastSeq) {
		live[m.subject] = headersInOrder(t, m)
		if !live[m.subject].equal(m) {
			otherOrder++
		}
	}
	t.Logf("%d messages of the bucket hold their header lines in an order other than the sorted one", otherOrder)
	lacking := func(msgs []proofMsg) []string {
		held := map[string]proofMsg{}
		for _, m := range newestOfEach(msgs) {
			held[m.subject] = m
		}
		var wrong []string
		for i := 1; i <= keys; i++ {
			want, stored := live[prefix+key(i)]
			got, copied := held[prefix+key(i)]
			switch {
			case stored && !copied:
				wrong = append(wrong, key(i)+" is missing")
			case stored && got.seq != want.seq:
				wrong = append(wrong, fmt.Sprintf("%s is an old value (%d for %d)", key(i), got.seq, want.seq))
			case stored && !got.equal(want):
				wrong = append(wrong, key(i)+" differs")
			case !stored && copied:
				wrong = append(wrong, fmt.Sprintf("%s is there (%d) though the bucket has dropped it", key(i), got.seq))
			}
		}
		return wrong
	}
	t.Logf("a reader that stops at %d, the last number at its start: %v", naive.highest(), lacking(naive.got))
	verify(t, len(lacking(naive.got)) > 1, "stopping at the first number at or above the last one read before is not caught up")
	t.Logf("the reader that goes on until nothing is pending ends at %d and got %d messages, %d of them out of number order: %v", last, len(reader.got), reader.unsorted, lacking(reader.got))
	verify(t, reader.unsorted == 0, "the messages arrive in number order")
	verify(t, last == lastPut && reader.highest() < last, "the bucket's last number %d belongs to no message any more; the highest that arrived is %d", last, reader.highest())
	newest := newestOfEach(reader.got)
	kept := slices.DeleteFunc(slices.Clone(newest), func(m proofMsg) bool { return goneFrom(state, m.seq) })
	verify(t, slices.Equal(lacking(newest), []string{"k07 is there (7) though the bucket has dropped it"}), "the newest of each key is right, but a key purged with no marker after it was read stays in the copy: %v", lacking(newest))
	verify(t, len(lacking(kept)) == 0 && len(kept) == len(live), "without the numbers that STREAM.INFO, read before the last wait, lists as deleted, the copy is the bucket: %d keys and markers", len(kept))
	verify(t, state.LastSeq == last, "the bucket did not change after that")

	time.Sleep(time.Until(began.Add(shortLived + 2*time.Second)))
	info, _ := infoOf(t, conn, stream)
	t.Logf("the bucket at the restore: %s: the short-lived key has left, and the server has written a marker for it", stateLine(info.State))
	config := configWith(t, info.Config, func(c *natsserver.StreamConfig) { c.Replicas = copies })
	for _, turn := range []struct {
		name string
		msgs []proofMsg
	}{{"every message that arrived, old numbers included", reader.got}, {"the newest of each key that is still there", kept}} {
		deleteStream(t, js, stream)
		archived := writtenArchive{state: stateOf(turn.msgs, last, 0), msgs: turn.msgs}
		restored, apiErr := restoreWritten(t, conn, stream, config, archived)
		if apiErr != nil {
			t.Fatalf("restore %s: %v", turn.name, apiErr)
		}
		_, old := getStored(t, conn, stream, 6)
		t.Logf("restore of %s: state.json counts %d, the stream then holds %s; number 6, k06's old one: %v", turn.name, archived.state.Msgs, stateLine(restored.State), old)
		verify(t, old != nil && restored.State.LastSeq == last, "the restore keeps one value for k06, the newest, and the last number %d", restored.State.LastSeq)
	}

	if copies == 3 {
		AwaitStreamCopies(t, legacy(t, conn), stream, 3)
	}
	kv = must[jetstream.KeyValue](t, "open the restored bucket")(js.KeyValue(ctx, bucket))
	for i := range copies {
		where := "one copy"
		if copies == 3 {
			leadBy(t, conn, stream, cluster.Name(i))
			where = "led by " + cluster.Name(i)
		}
		wrong := 0
		for subject, want := range live {
			got, apiErr := getStored(t, conn, stream, want.seq)
			if subject != prefix+key(3) && (apiErr != nil || !headersInOrder(t, got).equal(want)) {
				wrong++
			}
		}
		_, short := getStored(t, conn, stream, 3)
		verify(t, wrong == 0 && short != nil, "%s: each of the %d values and markers has its old number, time, headers and body; k03, whose TTL ended before the restore, is not there (%v)", where, len(live)-1, short)
	}
	entry := must[jetstream.KeyValueEntry](t, "get k10")(kv.Get(ctx, key(10)))
	verify(t, entry.Revision() == live[prefix+key(10)].seq && entry.Created().UnixNano() == live[prefix+key(10)].nanos, "k10 reads with its old revision %d and its old time", entry.Revision())
	for _, i := range []int{3, 4, 5, 7, 32, 33, 34, 35} {
		if _, err := kv.Get(ctx, key(i)); !errors.Is(err, jetstream.ErrKeyNotFound) {
			t.Errorf("FAILS  %s reads %v, want it not found", key(i), err)
		}
	}
	_, stale := kv.Update(ctx, key(6), []byte("stale"), 6)
	_, taken := kv.Create(ctx, key(10), []byte("taken"))
	verify(t, stale != nil && taken != nil, "compare-and-set: k06 at its old number 6 is refused (%v), a create of k10 is refused (%v)", stale, taken)
	next, err := kv.Update(ctx, key(6), []byte("right"), live[prefix+key(6)].seq)
	verify(t, err == nil && next == last+1, "compare-and-set: k06 at its newest number %d is taken, as %d, the next after the bucket's last %d (%v)", live[prefix+key(6)].seq, next, last, err)
	overMarker, err := kv.Create(ctx, key(4), []byte("again"))
	verify(t, err == nil && overMarker == last+2, "a create over k04's delete marker is taken, as %d (%v)", overMarker, err)
	fresh, err := kv.Create(ctx, key(34), []byte("again"))
	verify(t, err == nil && fresh == last+3, "a create of k34, purged with no marker, is taken, as %d (%v)", fresh, err)
}

func TestWrittenArchiveOfABucketUnderWrites(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	_, writerJS := proofConn(t, cluster.URL())
	ctx := Context(t)
	for _, history := range []uint8{1, 3} {
		for round := range 4 {
			bucket := fmt.Sprintf("storm%d_%d", history, round)
			stream, prefix := "KV_"+bucket, "$KV."+bucket+"."
			kv := must[jetstream.KeyValue](t, "create the bucket")(writerJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3, History: history, Storage: jetstream.FileStorage}))
			const keys, changes = 400, 1500
			writes := map[string][]uint64{}
			for i := range keys {
				k := strconv.Itoa(i)
				writes[k] = append(writes[k], must[uint64](t, "put")(kv.Put(ctx, k, noise(uint64(i), 200))))
			}
			atStart, _ := infoOf(t, conn, stream)
			random := rand.New(rand.NewPCG(uint64(round), uint64(history)))
			done := make(chan error, 1)
			go func() {
				for range changes {
					k := strconv.Itoa(random.IntN(keys))
					msg := &natsgo.Msg{Subject: prefix + k, Data: noise(random.Uint64(), 200)}
					switch kind := random.IntN(10); kind {
					case 0, 1:
						msg.Data, msg.Header = nil, natsgo.Header{"KV-Operation": {"DEL"}}
					case 2:
						msg.Data, msg.Header = nil, natsgo.Header{"KV-Operation": {"PURGE"}, "Nats-Rollup": {"sub"}}
					}
					ack, err := writerJS.PublishMsg(ctx, msg)
					if err != nil {
						done <- err
						return
					}
					writes[k] = append(writes[k], ack.Sequence)
				}
				done <- nil
			}()
			reader := readerOf(t, conn, js, stream, jetstream.DeliverLastPerSubjectPolicy)
			reached := 0
			for reached == 0 {
				reader.read(t, 10, time.Second)
				if reader.highest() >= atStart.State.LastSeq {
					reached = len(reader.got)
				}
			}
			atFirstReach := slices.Clone(reader.got[:reached])
			firstReach := reader.highest()
			_, last := reader.untilCaughtUp(t, 10)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			wrongAt := func(msgs []proofMsg, at uint64) (missing, old int) {
				held := map[string]uint64{}
				for _, m := range newestOfEach(msgs) {
					held[strings.TrimPrefix(m.subject, prefix)] = m.seq
				}
				for k, seqs := range writes {
					var want uint64
					for _, seq := range seqs {
						if seq <= at {
							want = seq
						}
					}
					if got, ok := held[k]; !ok {
						missing++
					} else if got != want {
						old++
					}
				}
				return missing, old
			}
			missing, old := wrongAt(reader.got, last)
			early, earlyOld := wrongAt(atFirstReach, firstReach)
			end, _ := infoOf(t, conn, stream)
			t.Logf("history %d, round %d: the reader got %d messages while %d changes ran, caught up at %d; the bucket ended at %d. At the first number at or above %d (%d) it lacked %d keys and had %d old ones",
				history, round, len(reader.got), changes, last, end.State.LastSeq, atStart.State.LastSeq, firstReach, early, earlyOld)
			verify(t, missing == 0 && old == 0 && reader.unsorted == 0, "history %d, round %d: caught up at %d, no key is missing (%d), none has a value older than its newest at that number (%d), and the order is by number", history, round, last, missing, old)
			deleteStream(t, js, stream)
		}
	}
}

func TestReaderJustCreated(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	healthy := damage{name: "FRESH"}
	fillDamaged(t, cluster, js, healthy)
	const readers = 150
	empty := map[string]int{}
	for range readers {
		reader := readerOf(t, conn, js, healthy.name, jetstream.DeliverAllPolicy)
		if reader.read(t, 10, time.Second) == 0 {
			pending, _ := reader.drained(t)
			empty[fmt.Sprintf("%d pending, the client says %v", pending, reader.fetchErr)]++
			verify(t, reader.read(t, 10, time.Second) == 10, "the next fetch of that reader gets its messages")
		}
		if err := js.DeleteConsumer(Context(t), healthy.name, reader.consumer.CachedInfo().Name); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d new readers of a whole stream; the first fetch gave nothing for: %v", readers, empty)
}

func TestReaderOverDamage(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	cases := damages()
	leaders := map[string]*Server{}
	for _, d := range cases {
		fillDamaged(t, cluster, js, d)
		info := AwaitStreamCopies(t, legacy(t, conn), d.name, 3)
		leaders[d.name] = cluster.Servers[cluster.Member(info.Cluster.Leader)]
	}
	time.Sleep(15 * time.Second)
	for _, d := range cases {
		damageMiddle(t, leaders[d.name], d)
	}
	readFrom := func(d damage, member *Server, what string) {
		since := len(member.Log())
		reader := readerOn(t, conn, js, d.name, member.Name())
		for empty := 0; empty < 3; {
			if reader.read(t, 100, 2*time.Second) > 0 {
				empty = 0
				continue
			}
			empty++
			if pending, _ := reader.drained(t); pending > 0 {
				t.Logf("%s, %s: a fetch after %d messages gives nothing while %d are pending; the client says: %v", d.name, what, len(reader.got), pending, reader.fetchErr)
			}
		}
		pending, all := reader.drained(t)
		held := map[uint64]bool{}
		for _, m := range reader.got {
			held[m.seq] = true
		}
		var missing []uint64
		for seq := uint64(1); seq <= damagedCount; seq++ {
			if !held[seq] {
				missing = append(missing, seq)
			}
		}
		detailed, _ := infoOf(t, conn, d.name)
		answer := must[*natsgo.Msg](t, "read the plain state")(conn.Request("$JS.API.STREAM.INFO."+d.name, nil, 5*time.Second))
		var plain natsserver.JSApiStreamInfoResponse
		if err := json.Unmarshal(answer.Data, &plain); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s, %s: reads %d of %d, missing %s, of them not in the stream's own deletions %s; pending %d, caught up %t\n      STREAM.INFO from %s with deleted_details: %s\n      STREAM.INFO from %s without:              %s\n      the reader's server logs: %s",
			d.name, what, len(reader.got), damagedCount, ranges(missing), ranges(notRemoved(detailed.State, missing)), pending, all, detailed.Cluster.Leader, stateLine(detailed.State), plain.Cluster.Leader, stateLine(plain.State), serverLines(member, since))
		verify(t, plain.State.Lost == nil, "%s, %s: STREAM.INFO without deleted_details names nothing as lost", d.name, what)
	}
	for _, d := range cases {
		damaged := leaders[d.name]
		healthy := cluster.Servers[(cluster.Member(damaged.Name())+1)%len(cluster.Servers)]
		readFrom(d, healthy, "reader on a healthy member, stream led by the damaged one")
		readFrom(d, damaged, "reader on the damaged member, which leads the stream")
		leadBy(t, conn, d.name, healthy.Name())
		readFrom(d, damaged, "reader on the damaged member, stream led by a healthy one")
	}
}

func configWith(t *testing.T, config natsserver.StreamConfig, change func(*natsserver.StreamConfig)) json.RawMessage {
	t.Helper()
	if change != nil {
		change(&config)
	}
	return must[[]byte](t, "encode the configuration")(json.Marshal(config))
}

func restoreWritten(t *testing.T, conn *natsgo.Conn, stream string, config json.RawMessage, a writtenArchive) (*natsserver.StreamInfo, *natsserver.ApiError) {
	t.Helper()
	state := must[[]byte](t, "encode the state")(json.Marshal(a.state))
	return restoreArchive(t, conn, stream, config, state, rechunk(a.encode(t)), endOfData)
}

func consumerInfoOf(t *testing.T, conn *natsgo.Conn, stream, name string) natsserver.ConsumerInfo {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		answer, err := conn.Request("$JS.API.CONSUMER.INFO."+stream+"."+name, nil, 3*time.Second)
		if err != nil {
			continue
		}
		var got natsserver.JSApiConsumerInfoResponse
		if err := json.Unmarshal(answer.Data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Error == nil {
			return *got.ConsumerInfo
		}
	}
	t.Fatalf("consumer %s of %s never answered", name, stream)
	return natsserver.ConsumerInfo{}
}

func positionLine(c natsserver.ConsumerInfo) string {
	return fmt.Sprintf("delivered %d/%d, ack floor %d/%d, ack pending %d, redelivered %d, unprocessed %d",
		c.Delivered.Consumer, c.Delivered.Stream, c.AckFloor.Consumer, c.AckFloor.Stream, c.NumAckPending, c.NumRedelivered, c.NumPending)
}

type delivery struct {
	seq, count uint64
}

func fetchFrom(t *testing.T, js jetstream.JetStream, stream, name string, n int, wait time.Duration, each func(jetstream.Msg, *jetstream.MsgMetadata)) []delivery {
	t.Helper()
	consumer := must[jetstream.Consumer](t, "open the consumer")(js.Consumer(Context(t), stream, name))
	var got []delivery
	for m := range must[jetstream.MessageBatch](t, "fetch")(consumer.Fetch(n, jetstream.FetchMaxWait(wait))).Messages() {
		meta := must[*jetstream.MsgMetadata](t, "read the metadata")(m.Metadata())
		got = append(got, delivery{meta.Sequence.Stream, meta.NumDelivered})
		if each != nil {
			each(m, meta)
		}
	}
	return got
}

func TestWrittenArchiveOfThreePieces(t *testing.T) {
	cluster := StartCluster(t, 3)
	for _, copies := range []int{1, 3} {
		t.Run(fmt.Sprintf("into_%d_copies", copies), func(t *testing.T) { restoreThreePieces(t, cluster, copies) })
	}
}

func restoreThreePieces(t *testing.T, cluster *Cluster, copies int) {
	conn, js := proofConn(t, cluster.URL())
	ctx := Context(t)
	stream := fmt.Sprintf("PIECES%d", copies)
	subject := fmt.Sprintf("pieces%d.", copies)
	handle := must[jetstream.Stream](t, "create the stream")(js.CreateStream(ctx, jetstream.StreamConfig{
		Name: stream, Subjects: []string{subject + ">"}, Replicas: 3, Duplicates: 5 * time.Minute, AllowMsgTTL: true, Metadata: map[string]string{"purpose": "written archive"},
	}))
	put := func(from, n int) {
		publishAll(t, js, n, func(i int) *natsgo.Msg {
			i += from
			m := &natsgo.Msg{Subject: subject + strconv.Itoa(i%6), Data: noise(uint64(i), 300+i)}
			if i%4 != 0 {
				m.Header = natsgo.Header{"Nats-Msg-Id": {fmt.Sprintf("id-%d", i)}}
			}
			if i%9 == 1 && m.Header != nil {
				m.Header.Add("X-Twice", "a")
				m.Header.Add("X-Twice", "b")
			}
			return m
		})
	}
	drop := func(seqs ...uint64) {
		for _, seq := range seqs {
			if err := handle.DeleteMsg(ctx, seq); err != nil {
				t.Fatal(err)
			}
		}
	}

	put(1, 120)
	if err := handle.Purge(ctx, jetstream.WithPurgeSequence(11)); err != nil {
		t.Fatal(err)
	}
	const ackWait = 30 * time.Second
	for _, name := range []string{"exact", "from_info"} {
		_ = must[jetstream.Consumer](t, "create the consumer")(js.CreateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait}))
	}
	known := natsserver.ConsumerState{Pending: map[uint64]*natsserver.Pending{}, Redelivered: map[uint64]uint64{}}
	first := func(name string, track bool) {
		fetchFrom(t, js, stream, name, 20, 5*time.Second, func(m jetstream.Msg, meta *jetstream.MsgMetadata) {
			i := meta.Sequence.Consumer
			switch {
			case i <= 8 || i == 10 || i == 12:
				if err := m.DoubleAck(ctx); err != nil {
					t.Fatal(err)
				}
				return
			case i == 9 || i == 11:
				if err := m.Nak(); err != nil {
					t.Fatal(err)
				}
			}
			if track {
				known.Pending[meta.Sequence.Stream] = &natsserver.Pending{Sequence: i, Timestamp: time.Now().UnixNano()}
			}
		})
		again := fetchFrom(t, js, stream, name, 2, 5*time.Second, func(_ jetstream.Msg, meta *jetstream.MsgMetadata) {
			if track {
				known.Pending[meta.Sequence.Stream].Timestamp = time.Now().UnixNano()
				known.Redelivered[meta.Sequence.Stream] = meta.NumDelivered - 1
			}
		})
		t.Logf("%s: delivered a second time before the copy: %v", name, again)
	}
	first("exact", true)
	first("from_info", false)
	ackDeadline := time.Now().Add(ackWait)

	pieces := []copiedPiece{copyPiece(t, conn, stream, 0)}
	put(121, 80)
	drop(50, 51)
	drop(130, 131, 132, 133, 134, 135, 136, 137, 138, 139)
	pieces = append(pieces, copyPiece(t, conn, stream, pieces[0].to))
	put(201, 60)
	drop(201, 260)

	exactBefore, infoBefore := consumerInfoOf(t, conn, stream, "exact"), consumerInfoOf(t, conn, stream, "from_info")
	known.Delivered = natsserver.SequencePair{Consumer: exactBefore.Delivered.Consumer, Stream: exactBefore.Delivered.Stream}
	known.AckFloor = natsserver.SequencePair{Consumer: exactBefore.AckFloor.Consumer, Stream: exactBefore.AckFloor.Stream}
	floor := natsserver.SequencePair{Consumer: infoBefore.AckFloor.Consumer, Stream: infoBefore.AckFloor.Stream}
	pieces = append(pieces, copyPiece(t, conn, stream, pieces[1].to))

	before, _ := infoOf(t, conn, stream)
	t.Logf("stream before: %s, deleted %s", stateLine(before.State), ranges(before.State.Deleted))
	joined := joinPieces(t, pieces,
		natsserver.SnapshotConsumerState{ConsumerConfig: exactBefore.Config, ConsumerState: &known},
		natsserver.SnapshotConsumerState{ConsumerConfig: infoBefore.Config, ConsumerState: &natsserver.ConsumerState{Delivered: floor, AckFloor: floor}})
	t.Logf("joined archive, state.json: %s", stateLine(joined.state))
	deleteStream(t, js, stream)
	config := configWith(t, before.Config, func(c *natsserver.StreamConfig) { c.Replicas = copies })
	restored, apiErr := restoreWritten(t, conn, stream, config, joined)
	if apiErr != nil {
		t.Fatalf("the server refuses the written archive: %v", apiErr)
	}
	t.Logf("restore's answer: %s", stateLine(restored.State))

	exact, fromInfo := consumerInfoOf(t, conn, stream, "exact"), consumerInfoOf(t, conn, stream, "from_info")
	t.Logf("exact before:     %s", positionLine(exactBefore))
	t.Logf("exact after:      %s", positionLine(exact))
	t.Logf("from_info before: %s", positionLine(infoBefore))
	t.Logf("from_info after:  %s", positionLine(fromInfo))
	verify(t, exact.Delivered.Consumer == exactBefore.Delivered.Consumer && exact.Delivered.Stream == exactBefore.Delivered.Stream &&
		exact.AckFloor.Consumer == exactBefore.AckFloor.Consumer && exact.AckFloor.Stream == exactBefore.AckFloor.Stream &&
		exact.NumAckPending == exactBefore.NumAckPending && exact.NumRedelivered == exactBefore.NumRedelivered,
		"4: a consumer whose pending messages are in the archive stands where it stood")
	inTime := time.Now().Before(ackDeadline)
	next := fetchFrom(t, js, stream, "exact", 1, 5*time.Second, nil)
	verify(t, inTime && slices.Equal(next, []delivery{{exactBefore.Delivered.Stream + 1, 1}}), "4: before the ack wait ends its next delivery is a new message: %v", next)
	rewound := fetchFrom(t, js, stream, "from_info", 3, 5*time.Second, nil)
	verify(t, len(rewound) == 3 && rewound[0] == delivery{floor.Stream + 1, 1} && rewound[1] == delivery{floor.Stream + 2, 1},
		"4: a consumer built from CONSUMER.INFO starts after its ack floor %d and counts from 1 again: %v, an acknowledged message included", floor.Stream, rewound)

	after, _ := infoOf(t, conn, stream)
	wantDeleted := []uint64{130, 131, 132, 133, 134, 135, 136, 137, 138, 139, 201, 260}
	t.Logf("stream after:  %s, deleted %s", stateLine(after.State), ranges(after.State.Deleted))
	verify(t, after.State.FirstSeq == 11 && after.State.LastSeq == 260 && after.State.Msgs == uint64(len(joined.msgs)), "2: first %d, last %d, %d messages", after.State.FirstSeq, after.State.LastSeq, after.State.Msgs)
	verify(t, slices.Equal(after.State.Deleted, wantDeleted), "3: the gaps read as deleted: %s; 50 and 51, deleted after piece 1 was read, are back", ranges(after.State.Deleted))
	_, gap := getStored(t, conn, stream, 135)
	verify(t, gap != nil, "3: a get of 135 answers %v", gap)

	readAll := func(where string) {
		differing := 0
		for _, m := range joined.msgs {
			if got, apiErr := getStored(t, conn, stream, m.seq); apiErr != nil || !got.equal(m) {
				differing++
			}
		}
		verify(t, differing == 0, "%s: all %d messages have their number, time, subject, headers and body", where, len(joined.msgs))
	}
	readAll("1")
	if copies == 3 {
		AwaitStreamCopies(t, legacy(t, conn), stream, 3)
		awaitCopies(t, cluster, stream, "the same", func(own natsserver.StreamDetail) bool {
			return own.State.Msgs == after.State.Msgs && own.State.FirstSeq == 11 && own.State.LastSeq == 260 && own.State.NumDeleted == len(wantDeleted) && own.State.Bytes == after.State.Bytes
		})
		logCopies(t, cluster, stream, "after the restore")
		for i := range cluster.Servers {
			leadBy(t, conn, stream, cluster.Name(i))
			readAll("6: led by " + cluster.Name(i))
		}
	}

	duplicate := must[*jetstream.PubAck](t, "publish an old id")(js.PublishMsg(ctx, &natsgo.Msg{Subject: subject + "x", Data: []byte("again"), Header: natsgo.Header{"Nats-Msg-Id": {"id-255"}}}))
	verify(t, duplicate.Duplicate && duplicate.Sequence == 255, "the duplicate window is rebuilt: id-255 again answers sequence %d, duplicate %t", duplicate.Sequence, duplicate.Duplicate)
	fresh := must[*jetstream.PubAck](t, "publish")(js.Publish(ctx, subject+"x", []byte("fresh")))
	verify(t, fresh.Sequence == 261, "2: the next publish gets %d", fresh.Sequence)

	time.Sleep(time.Until(ackDeadline.Add(2 * time.Second)))
	var late []delivery
	for end := time.Now().Add(20 * time.Second); len(late) < len(known.Pending) && time.Now().Before(end); {
		late = append(late, fetchFrom(t, js, stream, "exact", len(known.Pending)-len(late), 3*time.Second, func(m jetstream.Msg, _ *jetstream.MsgMetadata) {
			if err := m.DoubleAck(ctx); err != nil {
				t.Fatal(err)
			}
		})...)
	}
	slices.SortFunc(late, func(a, b delivery) int { return int(a.seq) - int(b.seq) })
	var want []delivery
	for seq := range known.Pending {
		want = append(want, delivery{seq, known.Redelivered[seq] + 2})
	}
	slices.SortFunc(want, func(a, b delivery) int { return int(a.seq) - int(b.seq) })
	verify(t, slices.Equal(late, want), "4: after the ack wait the pending messages come again, each with its count one higher: %v", late)
	final := consumerInfoOf(t, conn, stream, "exact")
	t.Logf("exact after these acknowledgements: %s", positionLine(final))
	verify(t, final.AckFloor.Stream == exactBefore.Delivered.Stream && final.NumAckPending == 1, "4: with them acknowledged the ack floor reaches %d and only the new message is pending", final.AckFloor.Stream)
}

func TestWrittenArchiveKeepsTheAge(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	ctx := Context(t)
	const age = 45 * time.Second
	streams := map[string]int{"AGE1": 1, "AGE3": 3}
	born := map[string]time.Time{}
	archives := map[string]writtenArchive{}
	configs := map[string]json.RawMessage{}
	for stream, copies := range streams {
		_ = must[jetstream.Stream](t, "create the stream")(js.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"}, Replicas: 3, MaxAge: age, Duplicates: time.Second}))
		publishAll(t, js, 5, func(i int) *natsgo.Msg { return &natsgo.Msg{Subject: stream + ".old", Data: noise(uint64(i), 100)} })
		m, _ := getStored(t, conn, stream, 5)
		born[stream] = time.Unix(0, m.nanos)
		configs[stream] = configWith(t, func() natsserver.StreamConfig { info, _ := infoOf(t, conn, stream); return info.Config }(), func(c *natsserver.StreamConfig) { c.Replicas = copies })
	}
	time.Sleep(15 * time.Second)
	restoredAt := map[string]time.Time{}
	for stream := range streams {
		publishAll(t, js, 5, func(i int) *natsgo.Msg { return &natsgo.Msg{Subject: stream + ".young", Data: noise(uint64(i), 100)} })
		archives[stream] = joinPieces(t, []copiedPiece{copyPiece(t, conn, stream, 0)})
		deleteStream(t, js, stream)
		info, apiErr := restoreWritten(t, conn, stream, configs[stream], archives[stream])
		if apiErr != nil {
			t.Fatalf("restore %s: %v", stream, apiErr)
		}
		restoredAt[stream] = time.Now()
		verify(t, info.State.Msgs == 10, "5: %s restored with %d messages, %s after the old ones were stored", stream, info.State.Msgs, time.Since(born[stream]).Round(100*time.Millisecond))
	}
	left := map[string]time.Time{}
	for end := time.Now().Add(80 * time.Second); len(left) < len(streams) && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		for stream := range streams {
			if _, done := left[stream]; done {
				continue
			}
			if info, apiErr := infoOf(t, conn, stream); apiErr == nil && info.State.FirstSeq > 5 {
				left[stream] = time.Now()
				t.Logf("%s when the old ones are gone: %s", stream, stateLine(info.State))
			}
		}
	}
	for stream := range streams {
		sinceBirth, sinceRestore := left[stream].Sub(born[stream]), left[stream].Sub(restoredAt[stream])
		verify(t, sinceBirth >= age && sinceBirth < age+3*time.Second, "5: %s with max_age %s: the old messages left %s after they were stored and %s after the restore", stream, age, sinceBirth.Round(100*time.Millisecond), sinceRestore.Round(100*time.Millisecond))
	}
}

func TestWrittenArchiveThatIsWrong(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	ctx := Context(t)
	const stream = "WRONG"
	base := func() writtenArchive {
		var msgs []proofMsg
		began := time.Now().Add(-time.Minute)
		for seq := uint64(11); seq <= 22; seq++ {
			if seq == 17 || seq == 18 {
				continue
			}
			msgs = append(msgs, proofMsg{subject: "wrong.a", seq: seq, header: []byte("NATS/1.0\r\nX-Seq: " + strconv.FormatUint(seq, 10) + "\r\n\r\n"), body: fmt.Appendf(nil, "body %d", seq), nanos: began.Add(time.Duration(seq) * time.Second).UnixNano()})
		}
		return writtenArchive{state: stateOf(msgs, 22, 0), msgs: msgs}
	}
	config := must[[]byte](t, "encode")(json.Marshal(map[string]any{"name": stream, "subjects": []string{"wrong.>"}, "storage": "file", "num_replicas": 3, "retention": "limits", "discard": "old", "max_msgs": -1, "max_bytes": -1, "max_consumers": -1, "max_msgs_per_subject": -1, "max_msg_size": -1}))
	withConsumer := func(a *writtenArchive, state natsserver.ConsumerState) {
		a.consumers = []natsserver.SnapshotConsumerState{{
			ConsumerConfig: &natsserver.ConsumerConfig{Durable: "reader", Name: "reader", AckPolicy: natsserver.AckExplicit, AckWait: 30 * time.Second, MaxDeliver: -1, MaxAckPending: 1000, MaxWaiting: 512, Replicas: 3},
			ConsumerState:  &state,
		}}
		a.state.Consumers = 1
	}
	for _, wrong := range []struct {
		name    string
		change  func(*writtenArchive)
		bend    func([]byte) []byte
		refused bool
	}{
		{name: "nothing wrong (control)", change: func(*writtenArchive) {}},
		{name: "no end mark", change: func(a *writtenArchive) { a.noEndMark = true }, refused: true},
		{name: "15 and 16 swapped", change: func(a *writtenArchive) { a.msgs[4], a.msgs[5] = a.msgs[5], a.msgs[4] }, refused: true},
		{name: "15 twice", change: func(a *writtenArchive) { a.msgs = slices.Insert(a.msgs, 5, a.msgs[4]) }, refused: true},
		{name: "count 12 for 10 messages", change: func(a *writtenArchive) { a.state.Msgs = 12 }},
		{name: "count 3 for 10 messages", change: func(a *writtenArchive) { a.state.Msgs = 3 }},
		{name: "count 13, more than the range holds", change: func(a *writtenArchive) { a.state.Msgs = 13 }, refused: true},
		{name: "message 15 left out, count right for it", change: func(a *writtenArchive) { a.msgs = slices.Delete(a.msgs, 4, 5) }},
		{name: "last 16, the messages go to 22", change: func(a *writtenArchive) { a.state.LastSeq, a.state.Msgs = 16, 6 }},
		{name: "last 100, the messages end at 22", change: func(a *writtenArchive) { a.state.LastSeq = 100 }},
		{name: "first 15, the messages start at 11", change: func(a *writtenArchive) { a.state.FirstSeq, a.state.Msgs = 15, 6 }, refused: true},
		{name: "first 1, the messages start at 11", change: func(a *writtenArchive) { a.state.FirstSeq = 1 }},
		{name: "a consumer, and state.json counts none", change: func(a *writtenArchive) { withConsumer(a, natsserver.ConsumerState{}); a.state.Consumers = 0 }, refused: true},
		{name: "no consumer, and state.json counts one", change: func(a *writtenArchive) { a.state.Consumers = 1 }, refused: true},
		{name: "consumer ahead, all acknowledged to 500", change: func(a *writtenArchive) {
			withConsumer(a, natsserver.ConsumerState{Delivered: natsserver.SequencePair{Consumer: 400, Stream: 500}, AckFloor: natsserver.SequencePair{Consumer: 400, Stream: 500}})
		}},
		{name: "consumer ahead, 14 and 400 pending", change: func(a *writtenArchive) {
			now := time.Now().UnixNano()
			withConsumer(a, natsserver.ConsumerState{Delivered: natsserver.SequencePair{Consumer: 400, Stream: 500}, AckFloor: natsserver.SequencePair{Consumer: 3, Stream: 13},
				Pending: map[uint64]*natsserver.Pending{14: {Sequence: 4, Timestamp: now}, 400: {Sequence: 300, Timestamp: now}}})
		}},
		{name: "consumer with its ack floor above its delivered", change: func(a *writtenArchive) {
			withConsumer(a, natsserver.ConsumerState{Delivered: natsserver.SequencePair{Consumer: 2, Stream: 12}, AckFloor: natsserver.SequencePair{Consumer: 5, Stream: 15}})
		}, refused: true},
		{name: "another body under 15", change: func(a *writtenArchive) { a.msgs[4].body = []byte("not it") }},
		{name: "a subject that the stream does not take", change: func(a *writtenArchive) { a.msgs[4].subject = "elsewhere" }},
		{name: "a time an hour ahead under 15", change: func(a *writtenArchive) { a.msgs[4].nanos = time.Now().Add(time.Hour).UnixNano() }},
		{name: "one byte flipped in the compressed archive", change: func(*writtenArchive) {}, bend: func(b []byte) []byte { b[len(b)/2] ^= 0xff; return b }, refused: true},
	} {
		a := base()
		wrong.change(&a)
		data := a.encode(t)
		if wrong.bend != nil {
			data = wrong.bend(data)
		}
		state := must[[]byte](t, "encode the state")(json.Marshal(a.state))
		_, apiErr := restoreArchive(t, conn, stream, config, state, rechunk(data), endOfData)
		if apiErr != nil {
			verify(t, wrong.refused, "7: %s: refused: %v", wrong.name, apiErr)
			deleteStream(t, js, stream)
			continue
		}
		info, _ := infoOf(t, conn, stream)
		m, getErr := getStored(t, conn, stream, 15)
		line := fmt.Sprintf("%s, deleted %s; 15 reads %q on %s (%v)", stateLine(info.State), ranges(info.State.Deleted), m.body, m.subject, getErr)
		if len(a.consumers) > 0 {
			line += "; consumer: " + positionLine(consumerInfoOf(t, conn, stream, "reader"))
		}
		ack, err := js.Publish(ctx, "wrong.a", []byte("next"))
		if err != nil {
			t.Fatalf("%s: publish: %v", wrong.name, err)
		}
		line += fmt.Sprintf("; the next publish gets %d", ack.Sequence)
		if len(a.consumers) > 0 {
			line += fmt.Sprintf("; the consumer then gets (sequence, count) %v", fetchFrom(t, js, stream, "reader", 5, 2*time.Second, nil))
			line += "; " + positionLine(consumerInfoOf(t, conn, stream, "reader"))
		}
		verify(t, !wrong.refused, "7: %s: taken in silence: %s", wrong.name, line)
		deleteStream(t, js, stream)
	}
}

func stopAll(t *testing.T, cluster *Cluster) {
	t.Helper()
	for _, server := range cluster.Servers {
		server.Stop(t)
	}
}

func startAll(t *testing.T, cluster *Cluster) {
	t.Helper()
	for _, server := range cluster.Servers {
		server.Start(t)
	}
	cluster.AwaitReady(t)
}

func TestConsumerPastTheEndOfItsStream(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	shapes := []struct {
		stream           string
		copies, consumer int
	}{{"PAST_R1", 1, 1}, {"PAST_R3_C1", 3, 1}, {"PAST_R3_C3", 3, 3}}
	publish := func(js jetstream.JetStream, stream string) uint64 {
		return must[*jetstream.PubAck](t, "publish")(js.Publish(Context(t), stream+".a", []byte("next"))).Sequence
	}
	for _, s := range shapes {
		var msgs []proofMsg
		for seq := uint64(11); seq <= 22; seq++ {
			msgs = append(msgs, proofMsg{subject: s.stream + ".a", seq: seq, body: []byte("old"), nanos: time.Now().UnixNano()})
		}
		position := natsserver.SequencePair{Consumer: 400, Stream: 500}
		a := writtenArchive{state: stateOf(msgs, 22, 1), msgs: msgs, consumers: []natsserver.SnapshotConsumerState{{
			ConsumerConfig: &natsserver.ConsumerConfig{Durable: "reader", Name: "reader", AckPolicy: natsserver.AckExplicit, AckWait: 30 * time.Second, MaxDeliver: -1, MaxAckPending: 1000, MaxWaiting: 512, Replicas: s.consumer},
			ConsumerState:  &natsserver.ConsumerState{Delivered: position, AckFloor: position},
		}}}
		config := configWith(t, natsserver.StreamConfig{Name: s.stream, Subjects: []string{s.stream + ".>"}, Storage: natsserver.FileStorage, Replicas: s.copies, MaxMsgs: -1, MaxBytes: -1, MaxConsumers: -1, MaxMsgsPer: -1, MaxMsgSize: -1}, nil)
		if _, apiErr := restoreWritten(t, conn, s.stream, config, a); apiErr != nil {
			t.Fatalf("restore %s: %v", s.stream, apiErr)
		}
		_ = consumerInfoOf(t, conn, s.stream, "reader")
		seq := publish(js, s.stream)
		got := fetchFrom(t, js, s.stream, "reader", 5, 2*time.Second, nil)
		verify(t, len(got) == 0, "%s: %d is published; the consumer, %s, gets %v", s.stream, seq, positionLine(consumerInfoOf(t, conn, s.stream, "reader")), got)
	}
	conn.Close()
	stopAll(t, cluster)
	startAll(t, cluster)
	conn, js = proofConn(t, cluster.URL())
	for _, s := range shapes {
		AwaitStreamCopies(t, legacy(t, conn), s.stream, s.copies)
		after := consumerInfoOf(t, conn, s.stream, "reader")
		seq := publish(js, s.stream)
		got := fetchFrom(t, js, s.stream, "reader", 5, 2*time.Second, nil)
		t.Logf("%s after a restart of all three servers: %s; %d is published; it gets %v", s.stream, positionLine(after), seq, got)
		verify(t, (len(got) > 0) == (s.consumer == 1), "%s: a restart moves back a consumer of one copy, and no other", s.stream)
		if len(got) > 0 {
			continue
		}
		answer := must[*natsgo.Msg](t, "reset the consumer")(conn.Request("$JS.API.CONSUMER.RESET."+s.stream+".reader", []byte(`{"seq":23}`), 10*time.Second))
		t.Logf("%s: CONSUMER.RESET to 23 answers %.260s", s.stream, answer.Data)
		got = fetchFrom(t, js, s.stream, "reader", 5, 3*time.Second, nil)
		verify(t, slices.Equal(got, []delivery{{23, 1}, {24, 1}}), "%s: after the reset it gets %v", s.stream, got)
	}
}

func checksum(m proofMsg) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%d\x00", m.subject, len(m.header))
	_, _ = h.Write(m.header)
	_, _ = h.Write(m.body)
	return fmt.Sprintf("%x", h.Sum(nil)[:6])
}

func TestWrittenArchiveAfterALostTail(t *testing.T) {
	cluster := StartCluster(t, 3)
	const stream, lost = "TAIL", uint64(80)
	conn, js := proofConn(t, cluster.URL())
	created := must[jetstream.Stream](t, "create the stream")(js.CreateStream(Context(t), jetstream.StreamConfig{Name: stream, Subjects: []string{"tail.>"}, Replicas: 3}))
	put := func(js jetstream.JetStream, who string, n int) {
		publishAll(t, js, n, func(i int) *natsgo.Msg {
			return &natsgo.Msg{Subject: "tail." + who, Data: fmt.Appendf(nil, "%s %d", who, i)}
		})
	}
	put(js, "first", int(lost))
	awaitCopies(t, cluster, stream, "whole", func(own natsserver.StreamDetail) bool { return own.State.LastSeq == lost })
	conn.Close()
	stopAll(t, cluster)
	older := t.TempDir()
	for _, server := range cluster.Servers {
		if err := os.CopyFS(filepath.Join(older, server.Name()), os.DirFS(server.StoreDir())); err != nil {
			t.Fatal(err)
		}
	}
	startAll(t, cluster)

	conn, js = proofConn(t, cluster.URL())
	AwaitStreamCopies(t, legacy(t, conn), stream, 3)
	put(js, "lost", 20)
	one := copyPiece(t, conn, stream, 0)
	n := one.to
	copied := decodeArchive([][]byte{one.data}).bySeq()
	conn.Close()
	stopAll(t, cluster)
	for _, server := range cluster.Servers {
		if err := os.RemoveAll(server.StoreDir()); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(server.StoreDir(), os.DirFS(filepath.Join(older, server.Name()))); err != nil {
			t.Fatal(err)
		}
	}
	startAll(t, cluster)

	conn, js = proofConn(t, cluster.URL())
	AwaitStreamCopies(t, legacy(t, conn), stream, 3)
	back, _ := infoOf(t, conn, stream)
	verify(t, back.State.LastSeq == lost && back.State.LastSeq < n, "the three servers come back from the older copy with last %d, below N %d; the stream's creation time is the same: %t", back.State.LastSeq, n, back.Created.Equal(created.CachedInfo().Created))
	_, none := getStored(t, conn, stream, n)
	t.Logf("before the stream passes N: a get of N answers %v, and the last number is %d", none, back.State.LastSeq)

	put(js, "new", 40)
	two := copyPiece(t, conn, stream, n)
	joined := joinPieces(t, []copiedPiece{one, two})
	var wrong []uint64
	for _, m := range joined.msgs {
		if live, apiErr := getStored(t, conn, stream, m.seq); apiErr != nil || !live.equal(m) {
			wrong = append(wrong, m.seq)
		}
	}
	info, _ := infoOf(t, conn, stream)
	verify(t, uint64(len(joined.msgs)) == joined.state.LastSeq && joined.state.Msgs == info.State.Msgs && joined.state.LastSeq == info.State.LastSeq,
		"(a) the joined archive has no hole: %d messages from 1 to %d, the same count and last number as the stream", len(joined.msgs), joined.state.LastSeq)
	verify(t, len(wrong) == int(n-lost), "(a) and yet it holds other messages than the stream under %s", ranges(wrong))

	report := func(what string, seq uint64) bool {
		live, apiErr := getStored(t, conn, stream, seq)
		if apiErr != nil {
			t.Logf("%s: %d in the copy: %s, %s; in the stream: %v", what, seq, time.Unix(0, copied[seq].nanos).UTC().Format(time.RFC3339Nano), checksum(copied[seq]), apiErr)
			return false
		}
		t.Logf("%s: %d in the copy: %s, %s; in the stream: %s, %s", what, seq, time.Unix(0, copied[seq].nanos).UTC().Format(time.RFC3339Nano), checksum(copied[seq]), time.Unix(0, live.nanos).UTC().Format(time.RFC3339Nano), checksum(live))
		return live.equal(copied[seq])
	}
	verify(t, !report("(b) N", n), "(b) reading N again tells the loss: its time and its checksum differ")
	verify(t, report("(b) the last number that was not lost", lost), "(b) %d, below the loss, is the same in both", lost)

	config := configWith(t, info.Config, nil)
	whole := joinPieces(t, []copiedPiece{copyPiece(t, conn, stream, 0)})
	live := readStored(t, conn, stream, 1, info.State.LastSeq)
	for _, turn := range []struct {
		name string
		from writtenArchive
		want int
	}{{"the joined pieces", joined, int(n - lost)}, {"a whole copy taken after the check", whole, 0}} {
		deleteStream(t, js, stream)
		if _, apiErr := restoreWritten(t, conn, stream, config, turn.from); apiErr != nil {
			t.Fatalf("restore %s: %v", turn.name, apiErr)
		}
		other := 0
		for seq, m := range readStored(t, conn, stream, 1, info.State.LastSeq) {
			if !m.equal(live[seq]) {
				other++
			}
		}
		verify(t, other == turn.want, "a restore of %s is accepted and brings %d messages that the stream did not hold", turn.name, other)
	}

	handle := must[jetstream.Stream](t, "open the stream")(js.Stream(Context(t), stream))
	if err := handle.DeleteMsg(Context(t), n); err != nil {
		t.Fatal(err)
	}
	report("N deleted since", n)
	highest := func() uint64 {
		for seq := n; seq > 0; seq-- {
			if _, apiErr := getStored(t, conn, stream, seq); apiErr == nil {
				return seq
			}
		}
		return 0
	}
	verify(t, highest() == n-1 && !report("the highest copied number that is still there", highest()), "with N gone, the highest copied number that is still there tells the loss")
	for seq := lost + 1; seq < n; seq++ {
		if err := handle.DeleteMsg(Context(t), seq); err != nil {
			t.Fatal(err)
		}
	}
	gone, _ := infoOf(t, conn, stream)
	verify(t, highest() == lost && report("every number of the loss deleted since", highest()), "with every number of the loss gone (deleted %s), that comparison is equal and says nothing: the copy still holds the lost messages", ranges(gone.State.Deleted))
}

func TestWrittenArchiveAtSize(t *testing.T) {
	gigabytes, err := strconv.ParseFloat(os.Getenv("ARCHIVE_PROOF_GB"), 64)
	if err != nil {
		t.Skip("ARCHIVE_PROOF_GB names no size")
	}
	copies := must[int](t, "read ARCHIVE_PROOF_COPIES")(strconv.Atoi(os.Getenv("ARCHIVE_PROOF_COPIES")))
	chunkSize := must[int](t, "read ARCHIVE_PROOF_CHUNK")(strconv.Atoi(os.Getenv("ARCHIVE_PROOF_CHUNK")))
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	const stream, body = "SIZED", 4000
	pool := noise(1, 64<<20)
	total := int(gigabytes * 1e9 / body)
	began := time.Now()
	oldest := began.Add(-70 * time.Hour)
	step := 69 * time.Hour / time.Duration(total)
	message := func(i int) proofMsg {
		at := (i * 4099) % (len(pool) - body)
		return proofMsg{subject: "sized." + strconv.Itoa(i%10_000), seq: uint64(i + 1), header: fmt.Appendf(nil, "NATS/1.0\r\nNats-Msg-Id: %032d\r\n\r\n", i), body: pool[at : at+body], nanos: oldest.Add(time.Duration(i) * step).UnixNano()}
	}
	state := natsserver.StreamState{Msgs: uint64(total), FirstSeq: 1, LastSeq: uint64(total)}
	for i := range total {
		state.Bytes += uint64(22+len("sized.")+len(strconv.Itoa(i%10_000))+4+len("NATS/1.0\r\nNats-Msg-Id: \r\n\r\n")+32+8) + body
	}
	config := must[[]byte](t, "encode")(json.Marshal(map[string]any{"name": stream, "subjects": []string{"sized.>"}, "storage": "file", "num_replicas": copies, "retention": "limits", "discard": "old", "max_msgs": -1, "max_bytes": -1, "max_consumers": -1, "max_msgs_per_subject": -1, "max_msg_size": -1, "max_age": 72 * time.Hour, "duplicate_window": 72 * time.Hour}))
	request := must[[]byte](t, "encode the request")(json.Marshal(map[string]any{"config": json.RawMessage(config), "state": state}))
	answer := must[*natsgo.Msg](t, "ask for the restore")(conn.Request("$JS.API.STREAM.RESTORE."+stream, request, 30*time.Second))
	var started natsserver.JSApiStreamRestoreResponse
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil {
		t.Fatalf("%v %s", err, answer.Data)
	}

	reader, writer := io.Pipe()
	go func() {
		compressed := s2.NewWriter(writer)
		w := archive.NewWriter(compressed)
		err := putHead(w, state, nil)
		for i := 0; i < total && err == nil; i++ {
			m := message(i)
			err = putEntry(w, m.subject, m.seq, m.nanos, m.header, m.body)
		}
		if err == nil {
			err = putEntry(w, "", 0, 0, nil, nil)
		}
		if err == nil {
			err = compressed.Close()
		}
		writer.CloseWithError(err)
	}()
	sending := time.Now()
	var sent int64
	var slowest time.Duration
	report := sending
	chunk := make([]byte, chunkSize)
	for i := 0; ; i++ {
		read, err := io.ReadFull(reader, chunk)
		if read > 0 {
			asked := time.Now()
			got := sendRestoreChunk(t, conn, stream, started.DeliverSubject, chunk[:read], i)
			slowest = max(slowest, time.Since(asked))
			if len(got.Data) != 0 {
				t.Fatalf("chunk %d after %s and %d bytes: %s", i, time.Since(sending), sent, got.Data)
			}
			sent += int64(read)
		}
		if time.Since(report) > 15*time.Second {
			report = time.Now()
			t.Logf("%s: %.1f GB sent, slowest chunk so far %s", time.Since(sending).Round(time.Second), float64(sent)/1e9, slowest.Round(time.Millisecond))
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	allSent := time.Now()
	finished := must[*natsgo.Msg](t, "end the restore")(conn.Request(started.DeliverSubject, nil, 20*time.Minute))
	var done natsserver.JSApiStreamCreateResponse
	if err := json.Unmarshal(finished.Data, &done); err != nil || done.Error != nil {
		t.Fatalf("the end of the restore: %v %.400s", err, finished.Data)
	}
	answered := time.Now()
	var ack *jetstream.PubAck
	for ack == nil {
		if ack, err = js.Publish(Context(t), "sized.after", []byte("after")); err != nil && time.Since(answered) > 10*time.Minute {
			t.Fatalf("no publish after the restore: %v", err)
		}
	}
	writable := time.Now()
	awaitLong(t, cluster, stream, copies, uint64(total)+1)
	settled := time.Now()
	t.Logf("SIZE %.1f GB, %d messages, %d copies, chunks of %d: sent in %s (%.0f MB/s), slowest chunk %s, last answer %s later, first publish %s later (sequence %d), every copy whole %s later; all %s",
		gigabytes, total, copies, chunkSize, allSent.Sub(sending).Round(100*time.Millisecond), float64(sent)/1e6/allSent.Sub(sending).Seconds(), slowest.Round(time.Millisecond),
		answered.Sub(allSent).Round(100*time.Millisecond), writable.Sub(answered).Round(10*time.Millisecond), ack.Sequence, settled.Sub(writable).Round(100*time.Millisecond), settled.Sub(sending).Round(100*time.Millisecond))
	info, _ := infoOf(t, conn, stream)
	verify(t, info.State.Msgs == uint64(total)+1 && info.State.LastSeq == uint64(total)+1, "the restored stream: %s", stateLine(info.State))
	for _, i := range []int{0, total / 2, total - 1} {
		got, apiErr := getStored(t, conn, stream, uint64(i+1))
		verify(t, apiErr == nil && got.equal(message(i)), "message %d is whole", i+1)
	}
	again := must[*jetstream.PubAck](t, "publish an old id")(js.PublishMsg(Context(t), &natsgo.Msg{Subject: "sized.x", Header: natsgo.Header{"Nats-Msg-Id": {fmt.Sprintf("%032d", 0)}}}))
	verify(t, again.Duplicate, "the id of message 1, 70 h old, is still refused as a duplicate")
}

func awaitLong(t *testing.T, cluster *Cluster, stream string, copies int, last uint64) {
	t.Helper()
	for end := time.Now().Add(40 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		whole := 0
		for _, member := range cluster.Servers {
			own, held, err := ownStream(member.natsServer(), "$G", stream)
			if err == nil && held && own.State.LastSeq >= last && own.State.Msgs >= last {
				whole++
			}
		}
		if whole == copies {
			return
		}
	}
	t.Fatalf("%s: not every copy is whole", stream)
}
