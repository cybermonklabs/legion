//go:build unix

package testnats

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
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

const (
	maxBytesThatMakes32kBBlocks = 100_000
	slowChunk                   = 64 << 10
)

type proofMsg struct {
	subject string
	seq     uint64
	header  []byte
	body    []byte
	nanos   int64
}

func (m proofMsg) equal(o proofMsg) bool {
	return m.subject == o.subject && m.seq == o.seq && m.nanos == o.nanos &&
		bytes.Equal(m.header, o.header) && bytes.Equal(m.body, o.body)
}

type takenSnapshot struct {
	config, state json.RawMessage
	chunks        [][]byte
	end           natsgo.Header
	took          time.Duration
}

func (s takenSnapshot) status() string {
	if len(s.end) == 0 {
		return "no header"
	}
	return strings.TrimSpace(s.end.Get("Status") + " " + s.end.Get("Description"))
}

type decodedArchive struct {
	state     natsserver.StreamState
	consumers map[string]natsserver.SnapshotConsumerState
	msgs      []proofMsg
	names     []string
	endMark   bool
	afterEnd  int
	err       error
}

func (d decodedArchive) bySeq() map[uint64]proofMsg {
	held := make(map[uint64]proofMsg, len(d.msgs))
	for _, m := range d.msgs {
		held[m.seq] = m
	}
	return held
}

func (d decodedArchive) last() uint64 {
	if len(d.msgs) == 0 {
		return 0
	}
	return d.msgs[len(d.msgs)-1].seq
}

type snapshotAsk struct {
	noConsumers, check bool
	chunk, window      int
	beforeAck          func(chunk int)
}

func verify(t *testing.T, holds bool, format string, args ...any) {
	t.Helper()
	if holds {
		t.Logf("HOLDS  "+format, args...)
		return
	}
	t.Errorf("FAILS  "+format, args...)
}

func must[T any](t *testing.T, what string) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return v
	}
}

func takeSnapshot(t *testing.T, conn *natsgo.Conn, stream string, ask snapshotAsk) takenSnapshot {
	t.Helper()
	inbox := natsgo.NewInbox()
	sub := must[*natsgo.Subscription](t, "subscribe to the chunks")(conn.SubscribeSync(inbox))
	defer func() { _ = sub.Unsubscribe() }()
	if err := sub.SetPendingLimits(-1, -1); err != nil {
		t.Fatal(err)
	}
	request := must[[]byte](t, "encode the snapshot request")(json.Marshal(natsserver.JSApiStreamSnapshotRequest{
		DeliverSubject: inbox, NoConsumers: ask.noConsumers, CheckMsgs: ask.check, ChunkSize: ask.chunk, WindowSize: ask.window,
	}))
	began := time.Now()
	answer := must[*natsgo.Msg](t, "ask for the snapshot of "+stream)(conn.Request("$JS.API.STREAM.SNAPSHOT."+stream, request, 10*time.Second))
	var started struct {
		Config json.RawMessage      `json:"config"`
		State  json.RawMessage      `json:"state"`
		Error  *natsserver.ApiError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil {
		t.Fatalf("the snapshot of %s did not start: %v %s", stream, err, answer.Data)
	}
	taken := takenSnapshot{config: started.Config, state: started.State}
	for {
		msg, err := sub.NextMsg(20 * time.Second)
		if err != nil {
			t.Fatalf("chunk %d of %s: %v", len(taken.chunks), stream, err)
		}
		if len(msg.Data) == 0 {
			taken.end, taken.took = msg.Header, time.Since(began)
			return taken
		}
		if len(msg.Header) != 0 {
			t.Logf("chunk %d of %s carries the header %v", len(taken.chunks), stream, msg.Header)
		}
		taken.chunks = append(taken.chunks, msg.Data)
		if ask.beforeAck != nil {
			ask.beforeAck(len(taken.chunks))
		}
		if msg.Reply != "" {
			if err := conn.Publish(msg.Reply, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func decodeArchive(chunks [][]byte) decodedArchive {
	d := decodedArchive{consumers: map[string]natsserver.SnapshotConsumerState{}}
	r := archive.NewReader(s2.NewReader(bytes.NewReader(bytes.Join(chunks, nil))))
	for {
		h, err := r.Next()
		if err == io.EOF {
			return d
		}
		if err != nil {
			d.err = err
			return d
		}
		if d.endMark {
			d.afterEnd++
		}
		body, err := io.ReadAll(r)
		if err != nil {
			d.err = fmt.Errorf("entry %q seq %d: %w", h.Name, h.Sequence, err)
			return d
		}
		switch {
		case h.Sequence != 0:
			d.msgs = append(d.msgs, proofMsg{subject: h.Name, seq: h.Sequence, header: body[:h.HeaderSize:h.HeaderSize], body: body[h.HeaderSize:], nanos: h.Timestamp})
		case h.Name == "" && h.Timestamp == 0 && h.HeaderSize == 0 && h.PayloadSize == 0:
			d.endMark = true
		case h.Name == "state.json":
			d.names = append(d.names, h.Name)
			if d.err = json.Unmarshal(body, &d.state); d.err != nil {
				return d
			}
		case strings.HasPrefix(h.Name, "consumers/"):
			d.names = append(d.names, h.Name)
			var consumer natsserver.SnapshotConsumerState
			if d.err = json.Unmarshal(body, &consumer); d.err != nil {
				return d
			}
			d.consumers[strings.TrimPrefix(h.Name, "consumers/")] = consumer
		default:
			d.names = append(d.names, h.Name)
		}
	}
}

func getStored(t *testing.T, conn *natsgo.Conn, stream string, seq uint64) (proofMsg, *natsserver.ApiError) {
	t.Helper()
	answer := must[*natsgo.Msg](t, "get a message")(conn.Request("$JS.API.STREAM.MSG.GET."+stream, fmt.Appendf(nil, `{"seq":%d}`, seq), 10*time.Second))
	var got natsserver.JSApiMsgGetResponse
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != nil {
		return proofMsg{}, got.Error
	}
	m := got.Message
	return proofMsg{subject: m.Subject, seq: m.Sequence, header: m.Header, body: m.Data, nanos: m.Time.UnixNano()}, nil
}

func readStored(t *testing.T, conn *natsgo.Conn, stream string, first, last uint64) map[uint64]proofMsg {
	t.Helper()
	held := map[uint64]proofMsg{}
	for seq := first; seq <= last; seq++ {
		if m, apiErr := getStored(t, conn, stream, seq); apiErr == nil {
			held[seq] = m
		} else if apiErr.ErrCode != uint16(natsserver.JSNoMessageFoundErr) {
			t.Fatalf("get %d of %s: %v", seq, stream, apiErr)
		}
	}
	return held
}

func infoOf(t *testing.T, conn *natsgo.Conn, stream string) (*natsserver.StreamInfo, *natsserver.ApiError) {
	t.Helper()
	var got natsserver.JSApiStreamInfoResponse
	for range 20 {
		answer, err := conn.Request("$JS.API.STREAM.INFO."+stream, []byte(`{"deleted_details":true}`), 3*time.Second)
		if err != nil {
			continue
		}
		if err := json.Unmarshal(answer.Data, &got); err != nil {
			t.Fatal(err)
		}
		return got.StreamInfo, got.Error
	}
	t.Fatalf("stream %s: no server answers STREAM.INFO", stream)
	return nil, nil
}

func stateLine(s natsserver.StreamState) string {
	lost := "none"
	if s.Lost != nil {
		lost = ranges(s.Lost.Msgs)
	}
	return fmt.Sprintf("messages %d, first %d, last %d, num_deleted %d, consumers %d, lost %s", s.Msgs, s.FirstSeq, s.LastSeq, s.NumDeleted, s.Consumers, lost)
}

func ranges(seqs []uint64) string {
	if len(seqs) == 0 {
		return "none"
	}
	sorted := slices.Sorted(slices.Values(seqs))
	var parts []string
	for i := 0; i < len(sorted); {
		j := i
		for j+1 < len(sorted) && sorted[j+1] == sorted[j]+1 {
			j++
		}
		if i == j {
			parts = append(parts, strconv.FormatUint(sorted[i], 10))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", sorted[i], sorted[j]))
		}
		i = j + 1
	}
	if len(parts) > 12 {
		parts = append(parts[:12], fmt.Sprintf("... %d ranges", len(parts)))
	}
	return fmt.Sprintf("%d (%s)", len(seqs), strings.Join(parts, ","))
}

func missingFrom(want, held map[uint64]proofMsg) []uint64 {
	var missing []uint64
	for seq := range want {
		if _, ok := held[seq]; !ok {
			missing = append(missing, seq)
		}
	}
	slices.Sort(missing)
	return missing
}

func noise(seed uint64, size int) []byte {
	var key [32]byte
	binary.LittleEndian.PutUint64(key[:], seed+1)
	b := make([]byte, size)
	_, _ = rand.NewChaCha8(key).Read(b)
	return b
}

func makeStream(t *testing.T, cluster *Cluster, js jetstream.JetStream, config jetstream.StreamConfig) {
	t.Helper()
	ctx := Context(t)
	config.Storage, config.Replicas = jetstream.FileStorage, 3
	config.MaxBytes = maxBytesThatMakes32kBBlocks
	if _, err := js.CreateStream(ctx, config); err != nil {
		t.Fatalf("create %s: %v", config.Name, err)
	}
	config.MaxBytes = -1
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("lift the limit of %s: %v", config.Name, err)
	}
	awaitCopies(t, cluster, config.Name, "to have no byte limit", func(own natsserver.StreamDetail) bool {
		return own.Config != nil && own.Config.MaxBytes == -1
	})
}

func awaitCopies(t *testing.T, cluster *Cluster, stream, what string, holds func(natsserver.StreamDetail) bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var short []string
		for _, member := range cluster.Servers {
			info := must[*natsserver.JSInfo](t, "read a member's streams")(member.natsServer().Jsz(&natsserver.JSzOptions{Account: "$G", Streams: true, Config: true}))
			ready := false
			for _, account := range info.AccountDetails {
				for _, own := range account.Streams {
					ready = ready || own.Name == stream && holds(own)
				}
			}
			if !ready {
				short = append(short, member.Name())
			}
		}
		if len(short) == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s: every member's copy is %s, but not on %v", stream, what, short)
		}
	}
}

func publishAll(t *testing.T, js jetstream.JetStream, n int, message func(i int) *natsgo.Msg) []uint64 {
	t.Helper()
	futures := make([]jetstream.PubAckFuture, n)
	for i := range n {
		futures[i] = must[jetstream.PubAckFuture](t, "publish")(js.PublishMsgAsync(message(i), jetstream.WithStallWait(30*time.Second)))
	}
	seqs := make([]uint64, n)
	for i, future := range futures {
		select {
		case ack := <-future.Ok():
			seqs[i] = ack.Sequence
		case err := <-future.Err():
			t.Fatalf("publish %d: %v", i, err)
		case <-time.After(30 * time.Second):
			t.Fatalf("publish %d: no answer", i)
		}
	}
	return seqs
}

func proofConn(t *testing.T, uri string) (*natsgo.Conn, jetstream.JetStream) {
	t.Helper()
	conn := Connect(t, uri)
	t.Cleanup(conn.Close)
	return conn, must[jetstream.JetStream](t, "open JetStream")(jetstream.New(conn, jetstream.WithPublishAsyncMaxPending(512)))
}

func legacy(t *testing.T, conn *natsgo.Conn) natsgo.JetStreamContext {
	t.Helper()
	return must[natsgo.JetStreamContext](t, "open JetStream")(conn.JetStream(natsgo.MaxWait(10 * time.Second)))
}

func leadBy(t *testing.T, conn *natsgo.Conn, stream, member string) {
	t.Helper()
	js := legacy(t, conn)
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); {
		info := AwaitStreamCopies(t, js, stream, 3)
		if info.Cluster.Leader == member {
			return
		}
		_ = askStepDown(conn, stream, info.Cluster.Leader, stepDownRequest(t, member), stepDownRetry)
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s never led %s", member, stream)
}

func (s *Server) messagesDir(stream string) string {
	return filepath.Join(s.store, "jetstream", "$G", "streams", stream, "msgs")
}

func (s *Server) blockFiles(t *testing.T, stream string) []int {
	t.Helper()
	var blocks []int
	for _, e := range must[[]os.DirEntry](t, "list the blocks")(os.ReadDir(s.messagesDir(stream))) {
		if name, ok := strings.CutSuffix(e.Name(), ".blk"); ok {
			blocks = append(blocks, must[int](t, "read a block's name")(strconv.Atoi(name)))
		}
	}
	slices.Sort(blocks)
	return blocks
}

type blockRecord struct {
	seq             uint64
	at, size        int64
	bodyAt, bodyLen int64
}

func blockRecords(t *testing.T, file string) []blockRecord {
	t.Helper()
	const header, hash = 22, 8
	buf := must[[]byte](t, "read a block")(os.ReadFile(file))
	var records []blockRecord
	for at := 0; at < len(buf); {
		length := binary.LittleEndian.Uint32(buf[at:])
		size := int(length &^ (1 << 31))
		body := at + header + int(binary.LittleEndian.Uint16(buf[at+20:]))
		if length&(1<<31) != 0 {
			body += 4 + int(binary.LittleEndian.Uint32(buf[body:]))
		}
		records = append(records, blockRecord{
			seq: binary.LittleEndian.Uint64(buf[at+4:]), at: int64(at), size: int64(size),
			bodyAt: int64(body), bodyLen: int64(at + size - hash - body),
		})
		at += size
	}
	return records
}

func flipBytes(t *testing.T, file string, at, n int64) {
	t.Helper()
	f := must[*os.File](t, "open a block")(os.OpenFile(file, os.O_RDWR, 0))
	defer func() { _ = f.Close() }()
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, at); err != nil {
		t.Fatal(err)
	}
	for i := range buf {
		buf[i] ^= 0xff
	}
	if _, err := f.WriteAt(buf, at); err != nil {
		t.Fatal(err)
	}
}

func from(records []blockRecord, i int) []uint64 {
	var seqs []uint64
	for _, r := range records[i:] {
		seqs = append(seqs, r.seq)
	}
	return seqs
}

type restoreEnd int

const (
	endOfData restoreEnd = iota
	goSilent
)

func restoreArchive(t *testing.T, conn *natsgo.Conn, stream string, config, state json.RawMessage, chunks [][]byte, end restoreEnd) (*natsserver.StreamInfo, *natsserver.ApiError) {
	t.Helper()
	request := must[[]byte](t, "encode the restore request")(json.Marshal(map[string]any{"config": config, "state": state}))
	answer := must[*natsgo.Msg](t, "ask for the restore")(conn.Request("$JS.API.STREAM.RESTORE."+stream, request, 20*time.Second))
	var started struct {
		DeliverSubject string               `json:"deliver_subject"`
		Error          *natsserver.ApiError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil {
		t.Fatal(err)
	}
	if started.Error != nil {
		return nil, started.Error
	}
	for i, chunk := range chunks {
		if got := sendRestoreChunk(t, conn, stream, started.DeliverSubject, chunk, i); len(got.Data) != 0 {
			t.Logf("the server answers chunk %d of the restore of %s: %s", i, stream, got.Data)
		}
	}
	if end == goSilent {
		time.Sleep(8 * time.Second)
		return nil, nil
	}
	got := must[*natsgo.Msg](t, "end the restore")(conn.Request(started.DeliverSubject, nil, 60*time.Second))
	var done natsserver.JSApiStreamCreateResponse
	if err := json.Unmarshal(got.Data, &done); err != nil {
		t.Fatal(err)
	}
	return done.StreamInfo, done.Error
}

func sendRestoreChunk(t *testing.T, conn *natsgo.Conn, stream, subject string, chunk []byte, i int) *natsgo.Msg {
	t.Helper()
	refused, began := 0, time.Now()
	for {
		got, err := conn.Request(subject, chunk, 20*time.Second)
		if err == nil {
			if refused > 0 {
				t.Logf("chunk %d of the restore of %s had no receiver %d times, then was taken after %s", i, stream, refused, time.Since(began).Round(100*time.Microsecond))
			}
			return got
		}
		if !errors.Is(err, natsgo.ErrNoResponders) || time.Since(began) > 10*time.Second {
			t.Fatalf("chunk %d of the restore of %s after %d tries without a receiver in %s: %v", i, stream, refused, time.Since(began).Round(time.Millisecond), err)
		}
		refused++
		time.Sleep(time.Millisecond)
	}
}

func TestArchiveRestoredManyTimes(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	ctx := Context(t)
	const stream, restores = "AGAIN", 40
	_ = must[jetstream.Stream](t, "create the stream")(js.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{"again"}, Replicas: 3}))
	_ = must[*jetstream.PubAck](t, "publish")(js.Publish(ctx, "again", []byte("one")))
	taken := takeSnapshot(t, conn, stream, snapshotAsk{noConsumers: true})
	for i := range restores {
		deleteStream(t, js, stream)
		info, apiErr := restoreArchive(t, conn, stream, taken.config, taken.state, taken.chunks, endOfData)
		if apiErr != nil || info.State.Msgs != 1 || info.State.LastSeq != 1 {
			t.Fatalf("restore %d: %v %v", i, apiErr, info)
		}
	}
	t.Logf("%d restores right after a delete, each whole", restores)
}

func deleteStream(t *testing.T, js jetstream.JetStream, stream string) {
	t.Helper()
	if err := js.DeleteStream(Context(t), stream); err != nil {
		t.Fatalf("delete %s: %v", stream, err)
	}
}

func rechunk(data []byte) [][]byte {
	return slices.Collect(slices.Chunk(data, slowChunk))
}

func TestArchiveHoldsMessagesAndNoFiles(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	ctx := Context(t)
	const stream, count = "HOLDS", 400
	makeStream(t, cluster, js, jetstream.StreamConfig{
		Name: stream, Subjects: []string{"holds.>"}, AllowMsgTTL: true, Metadata: map[string]string{"purpose": "archive proof"},
	})
	seqs := publishAll(t, js, count, func(i int) *natsgo.Msg {
		m := &natsgo.Msg{Subject: "holds." + strconv.Itoa(i%7), Data: noise(uint64(i), 900+i%200), Header: natsgo.Header{}}
		if i%3 == 0 {
			m.Header.Set("Nats-Msg-Id", "id-"+strconv.Itoa(i))
			m.Header.Set("X-Proof", strings.Repeat("h", i%50))
		}
		switch {
		case i == 210:
			m.Header.Set("Nats-TTL", "60s")
		case i == 220:
			m.Header.Set("Nats-TTL", "10s")
		case i%10 == 0:
			m.Header.Set("Nats-TTL", "1h")
		}
		return m
	})
	shortLived, soonGone := seqs[210], seqs[220]
	published := time.Now()
	handle := must[jetstream.Stream](t, "open the stream")(js.Stream(ctx, stream))
	deleted := []uint64{1, 2, 3, 100, 101, 102, 103, 104, 150, 151, 200, count}
	for _, seq := range deleted {
		if err := handle.DeleteMsg(ctx, seq); err != nil {
			t.Fatal(err)
		}
	}

	consumer := must[jetstream.Consumer](t, "create the consumer")(js.CreateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable: "worker", AckPolicy: jetstream.AckExplicitPolicy, AckWait: 10 * time.Minute, MaxDeliver: 5, Metadata: map[string]string{"owner": "proof"},
	}))
	batch := must[jetstream.MessageBatch](t, "fetch")(consumer.Fetch(30))
	var delivered []uint64
	for m := range batch.Messages() {
		meta := must[*jetstream.MsgMetadata](t, "read the metadata")(m.Metadata())
		delivered = append(delivered, meta.Sequence.Stream)
		if n := meta.Sequence.Consumer; n <= 10 || n == 12 || n == 14 {
			if err := m.DoubleAck(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := must[*jetstream.ConsumerInfo](t, "read the consumer")(consumer.Info(ctx))
	t.Logf("consumer before: delivered %+v, ack floor %+v, ack pending %d, pending %d", before.Delivered, before.AckFloor, before.NumAckPending, before.NumPending)

	info, _ := infoOf(t, conn, stream)
	leader := cluster.Servers[cluster.Member(info.Cluster.Leader)]
	blocks := leader.blockFiles(t, stream)
	verify(t, len(blocks) >= 10, "the leader %s holds the stream in %d block files (%d to %d)", leader.Name(), len(blocks), blocks[0], blocks[len(blocks)-1])
	t.Logf("stream before: %s", stateLine(info.State))

	stored := readStored(t, conn, stream, 1, count)
	taken := takeSnapshot(t, conn, stream, snapshotAsk{chunk: slowChunk, window: slowChunk})
	d := decodeArchive(taken.chunks)
	t.Logf("archive: %d chunks, %d bytes, closing message %q; entries: %v, %d messages, end mark %t, entries after it %d, read error %v",
		len(taken.chunks), len(bytes.Join(taken.chunks, nil)), taken.status(), d.names, len(d.msgs), d.endMark, d.afterEnd, d.err)
	t.Logf("state.json: %s", stateLine(d.state))
	verify(t, slices.Equal(d.names, []string{"state.json", "consumers/worker"}), "the entries that are no message are state.json and consumers/worker: no *.blk, no index.db, no meta.inf")
	verify(t, d.endMark && d.afterEnd == 0 && d.err == nil, "the end mark is the last entry")
	var answered natsserver.StreamState
	if err := json.Unmarshal(taken.state, &answered); err != nil {
		t.Fatal(err)
	}
	verify(t, answered.Msgs == d.state.Msgs && answered.FirstSeq == d.state.FirstSeq && answered.LastSeq == d.state.LastSeq,
		"state.json names the same count, first and last as the answer to the request")
	archived := d.bySeq()
	differing := 0
	for seq, m := range stored {
		if !m.equal(archived[seq]) {
			differing++
			t.Errorf("sequence %d differs from what the stream answers", seq)
		}
	}
	verify(t, differing == 0 && len(archived) == len(stored) && len(d.msgs) == len(stored) && uint64(len(stored)) == d.state.Msgs,
		"%d archived messages equal the %d that the stream answers in sequence, subject, header, body and time; state.json counts %d", len(d.msgs), len(stored), d.state.Msgs)
	verify(t, d.last() == count-1 && d.state.LastSeq == count, "the last message was deleted: the last archived is %d, state.json's last is %d", d.last(), d.state.LastSeq)
	c := d.consumers["worker"]
	t.Logf("consumer in the archive: delivered %+v, ack floor %+v, pending %d, metadata %v", c.Delivered, c.AckFloor, len(c.Pending), c.Metadata)
	verify(t, before.NumAckPending > 0 && c.Delivered == c.AckFloor && c.AckFloor.Stream == before.AckFloor.Stream, "the archive rolls the consumer's delivered position %d back to its ack floor %d", before.Delivered.Stream, c.AckFloor.Stream)

	_ = must[jetstream.Stream](t, "create a small stream")(js.CreateStream(ctx, jetstream.StreamConfig{Name: "SMALL", Subjects: []string{"small"}, Replicas: 3}))
	_ = must[*jetstream.PubAck](t, "publish")(js.Publish(ctx, "small", []byte("one")))
	one := takeSnapshot(t, conn, "SMALL", snapshotAsk{})
	t.Logf("an archive below one chunk: %d chunk, closing message %q, end mark %t", len(one.chunks), one.status(), decodeArchive(one.chunks).endMark)

	deleteStream(t, js, stream)

	time.Sleep(time.Until(published.Add(12 * time.Second)))
	restored, apiErr := restoreArchive(t, conn, stream, taken.config, taken.state, taken.chunks, endOfData)
	if apiErr != nil {
		t.Fatalf("restore %s: %v", stream, apiErr)
	}
	t.Logf("restore's answer: %s", stateLine(restored.State))
	AwaitStreamCopies(t, legacy(t, conn), stream, 3)
	after, _ := infoOf(t, conn, stream)
	t.Logf("stream after:    %s", stateLine(after.State))
	verify(t, after.State.FirstSeq == info.State.FirstSeq && after.State.LastSeq == info.State.LastSeq, "first and last sequence come back: %d and %d", after.State.FirstSeq, after.State.LastSeq)
	verify(t, after.State.Msgs == info.State.Msgs-1, "the count is %d, the archive's %d less the message whose TTL ended before the restore", after.State.Msgs, d.state.Msgs)
	wantDeleted := slices.Sorted(slices.Values(append(slices.Clone(info.State.Deleted), soonGone)))
	verify(t, slices.Equal(after.State.Deleted, wantDeleted), "deleted sequences after the restore: %s; before: %s", ranges(after.State.Deleted), ranges(info.State.Deleted))
	back := readStored(t, conn, stream, 1, count)
	differing = 0
	for seq, m := range back {
		if !m.equal(stored[seq]) {
			differing++
		}
	}
	verify(t, differing == 0 && slices.Equal(missingFrom(stored, back), []uint64{soonGone}), "%d restored messages equal the originals in every field, time and Nats-TTL header included", len(back))
	t.Logf("metadata before %v, after %v", info.Config.Metadata, after.Config.Metadata)
	verify(t, maps.Equal(info.Config.Metadata, after.Config.Metadata), "the stream's metadata comes back")
	configBefore, configAfter := must[[]byte](t, "encode")(json.Marshal(info.Config)), must[[]byte](t, "encode")(json.Marshal(after.Config))
	verify(t, bytes.Equal(configBefore, configAfter), "the stream's whole configuration comes back; created was %s, is %s", info.Created.Format(time.RFC3339), after.Created.Format(time.RFC3339))

	var again jetstream.Consumer
	for range 40 {
		var err error
		if again, err = js.Consumer(ctx, stream, "worker"); err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if again == nil {
		t.Fatal("the consumer did not come back")
	}
	position := again.CachedInfo()
	t.Logf("consumer after: delivered %+v, ack floor %+v, ack pending %d, pending %d, metadata %v", position.Delivered, position.AckFloor, position.NumAckPending, position.NumPending, position.Config.Metadata)
	var redelivered []uint64
	for m := range must[jetstream.MessageBatch](t, "fetch")(again.Fetch(6)).Messages() {
		redelivered = append(redelivered, must[*jetstream.MsgMetadata](t, "read the metadata")(m.Metadata()).Sequence.Stream)
	}
	verify(t, slices.Equal(redelivered, delivered[10:16]), "the restored consumer delivers %v again; %d and %d of them were acknowledged before the snapshot", redelivered, delivered[11], delivered[13])

	time.Sleep(time.Until(published.Add(65 * time.Second)))
	_, short := getStored(t, conn, stream, shortLived)
	_, long := getStored(t, conn, stream, seqs[230])
	verify(t, short != nil && long == nil, "a restored message with a 60 s TTL left at its original time (%v), one with 1 h stays", short)

	cuts(t, cluster, conn, js, stream, taken, d)
}

func cuts(t *testing.T, cluster *Cluster, conn *natsgo.Conn, js jetstream.JetStream, stream string, taken takenSnapshot, d decodedArchive) {
	t.Helper()
	deleteStream(t, js, stream)
	whole := bytes.Join(taken.chunks, nil)
	plain := must[[]byte](t, "decompress the archive")(io.ReadAll(s2.NewReader(bytes.NewReader(whole))))
	compress := func(b []byte) []byte {
		var out bytes.Buffer
		w := s2.NewWriter(&out)
		_ = must[int](t, "compress")(w.Write(b))
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	const endMarkBytes = 5
	for _, cut := range []struct {
		name string
		data []byte
		end  restoreEnd
	}{
		{"half of the compressed bytes, then the end of the data", whole[:len(whole)/2], endOfData},
		{"half of the messages, then the end of the data", compress(plain[:len(plain)/2]), endOfData},
		{"every message and no end mark, then the end of the data", compress(plain[:len(plain)-endMarkBytes]), endOfData},
		{"half of the messages, then silence", compress(plain[:len(plain)/2]), goSilent},
	} {
		part := decodeArchive(rechunk(cut.data))
		t.Logf("cut: %s: the reader gets %d of %d messages, end mark %t, error %v", cut.name, len(part.msgs), len(d.msgs), part.endMark, part.err)
		verify(t, !part.endMark, "a cut archive has no end mark")
		info, apiErr := restoreArchive(t, conn, stream, taken.config, taken.state, rechunk(cut.data), cut.end)
		t.Logf("cut: %s: the server answers %v (stream %v)", cut.name, apiErr, info)
		if cut.end == endOfData {
			verify(t, apiErr != nil, "the restore of a cut archive is refused")
		}
		answered := time.Now()
		for _, after := range []time.Duration{3 * time.Second, 15 * time.Second} {
			time.Sleep(time.Until(answered.Add(after)))
			names := slices.Sorted(maps.Keys(streamNames(t, js)))
			left, leftErr := infoOf(t, conn, stream)
			if leftErr != nil {
				t.Logf("cut: %s: %s later STREAM.INFO answers %v; STREAM.NAMES lists %v", cut.name, after, leftErr, names)
				continue
			}
			leader := "nobody"
			if left.Cluster != nil {
				leader = left.Cluster.Leader
			}
			t.Logf("cut: %s: %s later STREAM.INFO answers a stream led by %q: %s; STREAM.NAMES lists %v", cut.name, after, leader, stateLine(left.State), names)
		}
		answer := must[*natsgo.Msg](t, "publish into the refused name")(conn.Request("holds.after", []byte("after"), 3*time.Second))
		verify(t, string(answer.Data) == `{"stream":"HOLDS","seq":1}`, "cut: %s: the name of a refused restore then takes a write as its first sequence: %s", cut.name, answer.Data)
		for _, member := range cluster.Servers {
			own, held, err := ownStream(member.natsServer(), "$G", stream)
			t.Logf("cut: %s: member %s holds a copy %t: %s (%v)", cut.name, member.Name(), held, stateLine(own.State), err)
		}
		_, second := restoreArchive(t, conn, stream, taken.config, taken.state, nil, goSilent)
		verify(t, second != nil, "a second restore into the name is refused until the name is deleted: %v", second)
		deleteStream(t, js, stream)
	}
}

func streamNames(t *testing.T, js jetstream.JetStream) map[string]bool {
	t.Helper()
	lister := js.StreamNames(Context(t))
	names := map[string]bool{}
	for name := range lister.Name() {
		names[name] = true
	}
	return names
}

type damage struct {
	name     string
	compress bool
	noIndex  bool
	apply    func(t *testing.T, file string, records []blockRecord) (gone []uint64)

	failsWhileRunning, silentAfterRestart bool
}

const victimRecord = 5

func damages() []damage {
	return []damage{
		{name: "FLIP_BODY", apply: func(t *testing.T, file string, r []blockRecord) []uint64 {
			flipBytes(t, file, r[victimRecord].bodyAt+r[victimRecord].bodyLen/2, 8)
			return []uint64{r[victimRecord].seq}
		}},
		{name: "FLIP_LENGTH", apply: func(t *testing.T, file string, r []blockRecord) []uint64 {
			flipBytes(t, file, r[victimRecord].at+1, 2)
			return from(r, victimRecord)
		}},
		{name: "TRUNCATE", apply: func(t *testing.T, file string, r []blockRecord) []uint64 {
			if err := os.Truncate(file, r[victimRecord].at+r[victimRecord].size/2); err != nil {
				t.Fatal(err)
			}
			return from(r, victimRecord)
		}},
		{name: "DIRECTORY", failsWhileRunning: true, apply: func(t *testing.T, file string, r []blockRecord) []uint64 {
			if err := errors.Join(os.Remove(file), os.Mkdir(file, 0o700)); err != nil {
				t.Fatal(err)
			}
			return from(r, 0)
		}},
		{name: "NO_PERMISSION", failsWhileRunning: true, apply: func(t *testing.T, file string, r []blockRecord) []uint64 {
			if err := os.Chmod(file, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := os.ReadFile(file); err == nil {
				t.Fatal("this user reads a file of mode 0")
			}
			return from(r, 0)
		}},
		{name: "NO_FILE", failsWhileRunning: true, silentAfterRestart: true, apply: func(t *testing.T, file string, r []blockRecord) []uint64 {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			return from(r, 0)
		}},
		{name: "FLIP_COMPRESSED", compress: true, failsWhileRunning: true, apply: func(t *testing.T, file string, _ []blockRecord) []uint64 {
			stat := must[os.FileInfo](t, "stat the block")(os.Stat(file))
			flipBytes(t, file, stat.Size()/2, 8)
			return nil
		}},
	}
}

const damagedCount = 300

func fillDamaged(t *testing.T, cluster *Cluster, js jetstream.JetStream, d damage) {
	t.Helper()
	config := jetstream.StreamConfig{Name: d.name, Subjects: []string{d.name + ".>"}}
	if d.compress {
		config.Compression = jetstream.S2Compression
	}
	makeStream(t, cluster, js, config)
	publishAll(t, js, damagedCount, func(i int) *natsgo.Msg {
		body := noise(uint64(i), 1000)
		if d.compress {
			body = []byte(strings.Repeat(fmt.Sprintf("message %d ", i), 100))
		}
		return &natsgo.Msg{Subject: d.name + "." + strconv.Itoa(i%5), Data: body}
	})
	awaitCopies(t, cluster, d.name, "to hold every message", func(own natsserver.StreamDetail) bool { return own.State.Msgs == damagedCount })
}

func damageMiddle(t *testing.T, server *Server, d damage) (int, []uint64) {
	t.Helper()
	blocks := server.blockFiles(t, d.name)
	block := blocks[len(blocks)/2]
	file := filepath.Join(server.messagesDir(d.name), strconv.Itoa(block)+".blk")
	var records []blockRecord
	if !d.compress {
		records = blockRecords(t, file)
	}
	gone := d.apply(t, file, records)
	if d.noIndex {
		if err := os.Remove(filepath.Join(server.messagesDir(d.name), "index.db")); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%s: %d blocks, block %d damaged on %s; it holds %s; damaged from %s", d.name, len(blocks), block, server.Name(), ranges(from(records, 0)), ranges(gone))
	return block, gone
}

func serverLines(server *Server, since int) string {
	var lines []string
	for line := range strings.SplitSeq(server.Log()[since:], "\n") {
		for _, word := range []string{"corrupt", "checksum", "loadBlock", "napshot of", "napshot for", "Filestore", "Partial cache", "no cache"} {
			if strings.Contains(line, word) {
				lines = append(lines, line)
				break
			}
		}
	}
	return strings.Join(lines, "\n      ")
}

func snapshotDamaged(t *testing.T, conn *natsgo.Conn, server *Server, d damage, turn string, wantGone []uint64) decodedArchive {
	t.Helper()
	since := len(server.Log())
	taken := takeSnapshot(t, conn, d.name, snapshotAsk{check: true, noConsumers: true})
	a := decodeArchive(taken.chunks)
	held := a.bySeq()
	var missing []uint64
	for seq := uint64(1); seq <= damagedCount; seq++ {
		if _, ok := held[seq]; !ok {
			missing = append(missing, seq)
		}
	}
	time.Sleep(200 * time.Millisecond)
	info, _ := infoOf(t, conn, d.name)
	t.Logf("%s %s from %s: closing message %q, end mark %t, read error %v; state.json messages %d last %d, archive holds %d, missing %s, of them not in the stream's own deletions %s\n      stream info after: %s\n      server log: %s",
		d.name, turn, info.Cluster.Leader, taken.status(), a.endMark, a.err, a.state.Msgs, a.state.LastSeq, len(a.msgs), ranges(missing), ranges(notRemoved(info.State, missing)), stateLine(info.State), serverLines(server, since))
	if wantGone != nil && a.endMark {
		verify(t, slices.Equal(missing, wantGone), "%s %s: the missing messages are exactly the damaged ones", d.name, turn)
	}
	return a
}

func TestArchiveOfADamagedLeader(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	cases := damages()
	leaders := map[string]*Server{}
	for _, d := range cases {
		fillDamaged(t, cluster, js, d)
		info := AwaitStreamCopies(t, legacy(t, conn), d.name, 3)
		leaders[d.name] = cluster.Servers[cluster.Member(info.Cluster.Leader)]
	}
	t.Log("wait for the 10 s after which the server drops a block's cache")
	time.Sleep(15 * time.Second)
	gone := map[string][]uint64{}
	for _, d := range cases {
		_, gone[d.name] = damageMiddle(t, leaders[d.name], d)
	}
	for _, d := range cases {
		server := leaders[d.name]
		want := gone[d.name]
		if d.name == "FLIP_BODY" {
			_, apiErr := getStored(t, conn, d.name, want[0])
			t.Logf("%s: a read of %d by sequence answers %v", d.name, want[0], apiErr)
		}
		first := snapshotDamaged(t, conn, server, d, "first snapshot", want)
		verify(t, first.endMark == !d.failsWhileRunning, "%s: the first snapshot ends with the end mark: %t", d.name, first.endMark)
		if !d.failsWhileRunning {
			verify(t, first.state.Msgs-uint64(len(first.msgs)) == uint64(len(want)), "%s: state.json counts %d more than the archive holds", d.name, first.state.Msgs-uint64(len(first.msgs)))
		}
		second := snapshotDamaged(t, conn, server, d, "second snapshot", want)
		t.Logf("%s: second snapshot: end mark %t, state.json less archived %d", d.name, second.endMark, int(second.state.Msgs)-len(second.msgs))
		logCopies(t, cluster, d.name, "after two snapshots")
		if d.name == "NO_PERMISSION" {
			blocks := server.blockFiles(t, d.name)
			_ = os.Chmod(filepath.Join(server.messagesDir(d.name), strconv.Itoa(blocks[len(blocks)/2])+".blk"), 0o600)
			healed := snapshotDamaged(t, conn, server, d, "snapshot after the permission is back", nil)
			verify(t, healed.endMark && len(healed.msgs) == damagedCount, "%s: with the file readable again the archive is whole", d.name)
		}
	}

	short := takeSnapshot(t, conn, "FLIP_BODY", snapshotAsk{noConsumers: true})
	deleteStream(t, js, "FLIP_BODY")
	restored, apiErr := restoreArchive(t, conn, "FLIP_BODY", short.config, short.state, short.chunks, endOfData)
	if apiErr != nil {
		t.Fatalf("restore: %v", apiErr)
	}
	verify(t, restored.State.Msgs == damagedCount-1 && restored.State.LastSeq == damagedCount,
		"the server restores the archive that lacks a message with no error: state.json counts %d, the stream holds %s", decodeArchive(short.chunks).state.Msgs, stateLine(restored.State))
}

func TestArchiveOfAFollowerDamagedAndRestarted(t *testing.T) {
	cluster := StartCluster(t, 3)
	const damaged, healthy = 0, 1
	conn, js := proofConn(t, cluster.Servers[healthy].URL())
	cases := damages()
	crashed := cases[0]
	crashed.name, crashed.noIndex = "FLIP_BODY_NO_INDEX", true
	crashed.apply = func(t *testing.T, file string, r []blockRecord) []uint64 {
		cases[0].apply(t, file, r)
		return from(r, victimRecord)
	}
	cases = append(cases, crashed)
	for _, d := range cases {
		fillDamaged(t, cluster, js, d)
		leadBy(t, conn, d.name, cluster.Name(healthy))
	}
	server := cluster.Servers[damaged]
	server.Stop(t)
	gone := map[string][]uint64{}
	for _, d := range cases {
		_, gone[d.name] = damageMiddle(t, server, d)
	}
	server.Start(t)
	cluster.AwaitReady(t)
	for _, d := range cases {
		leadBy(t, conn, d.name, cluster.Name(healthy))
		whole := snapshotDamaged(t, conn, cluster.Servers[healthy], d, "snapshot with the damage on a follower only", nil)
		verify(t, whole.endMark && len(whole.msgs) == damagedCount && whole.state.Msgs == damagedCount, "%s: the leader's archive is whole while only a follower is damaged", d.name)
		leadBy(t, conn, d.name, cluster.Name(damaged))
		first := snapshotDamaged(t, conn, server, d, "snapshot after the damaged follower leads", gone[d.name])
		verify(t, first.endMark == (!d.failsWhileRunning || d.silentAfterRestart), "%s: the archive of the restarted, damaged leader has the end mark: %t", d.name, first.endMark)
		snapshotDamaged(t, conn, server, d, "second snapshot", gone[d.name])
		logCopies(t, cluster, d.name, "after the damaged follower led")
	}

	server.Stop(t)
	server.Start(t)
	cluster.AwaitReady(t)
	for _, d := range cases {
		if d.failsWhileRunning && !d.silentAfterRestart {
			continue
		}
		leadBy(t, conn, d.name, cluster.Name(damaged))
		again := snapshotDamaged(t, conn, server, d, "snapshot after one more clean restart of the damaged leader", gone[d.name])
		t.Logf("%s: after one more clean restart: end mark %t, state.json less archived %d", d.name, again.endMark, int(again.state.Msgs)-len(again.msgs))
		logCopies(t, cluster, d.name, "after one more restart")
	}
	time.Sleep(20 * time.Second)
	for _, d := range cases {
		logCopies(t, cluster, d.name, "20 s later")
	}
	for _, member := range cluster.Servers {
		for line := range strings.SplitSeq(member.Log(), "\n") {
			if strings.Contains(line, "atchup") || strings.Contains(line, "Resetting") || strings.Contains(line, "mismatch") || strings.Contains(line, "Error applying") {
				t.Logf("%s's log: %s", member.Name(), line)
			}
		}
	}
}

func logCopies(t *testing.T, cluster *Cluster, stream, when string) {
	t.Helper()
	for _, member := range cluster.Servers {
		own, _, err := ownStream(member.natsServer(), "$G", stream)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: member %s's own copy %s: %s", stream, member.Name(), when, stateLine(own.State))
	}
}

type slowCase struct {
	t       *testing.T
	conn    *natsgo.Conn
	js      jetstream.JetStream
	stream  string
	cluster *Cluster
}

type slowResult struct {
	taken   takenSnapshot
	archive decodedArchive
	missing []uint64
}

func (c slowCase) leader() *Server {
	info, _ := infoOf(c.t, c.conn, c.stream)
	return c.cluster.Servers[c.cluster.Member(info.Cluster.Leader)]
}

func goneFrom(state natsserver.StreamState, seq uint64) bool {
	_, deleted := slices.BinarySearch(state.Deleted, seq)
	return deleted || seq < state.FirstSeq
}

func notRemoved(state natsserver.StreamState, missing []uint64) []uint64 {
	return slices.DeleteFunc(slices.Clone(missing), func(seq uint64) bool { return goneFrom(state, seq) })
}

func (c slowCase) run(name string, atStart map[uint64]proofMsg, beforeAck func(chunk int)) slowResult {
	t := c.t
	t.Helper()
	server := c.leader()
	blocksBefore := server.blockFiles(t, c.stream)
	taken := takeSnapshot(t, c.conn, c.stream, snapshotAsk{noConsumers: true, chunk: slowChunk, window: slowChunk, beforeAck: beforeAck})
	info, _ := infoOf(t, c.conn, c.stream)
	blocksAfter := server.blockFiles(t, c.stream)
	a := decodeArchive(taken.chunks)
	held := a.bySeq()
	missing := missingFrom(atStart, held)
	var stillStored []uint64
	for _, seq := range missing {
		if _, apiErr := getStored(t, c.conn, c.stream, seq); apiErr == nil {
			stillStored = append(stillStored, seq)
		}
	}
	archivedAndGone := 0
	for seq := range held {
		if goneFrom(info.State, seq) {
			archivedAndGone++
		}
	}
	var blocksGone []uint64
	for _, b := range blocksBefore {
		if !slices.Contains(blocksAfter, b) {
			blocksGone = append(blocksGone, uint64(b))
		}
	}
	t.Logf("%s: %d chunks in %s, closing message %q, end mark %t, read error %v\n      state.json: %s\n      archive: %d messages, highest %d; missing of the %d stored at the start: %s; archived and removed since: %d\n      stream after: %s\n      block files: %d before, %d of them gone after: %s",
		name, len(taken.chunks), taken.took.Round(time.Millisecond), taken.status(), a.endMark, a.err, stateLine(a.state), len(a.msgs), a.last(), len(atStart), ranges(missing), archivedAndGone,
		stateLine(info.State), len(blocksBefore), len(blocksGone), ranges(blocksGone))
	verify(t, a.endMark && a.err == nil, "%s: the archive is complete by its end mark", name)
	verify(t, a.last() <= a.state.LastSeq, "%s: no archived message is above state.json's last sequence %d", name, a.state.LastSeq)
	unexplained := notRemoved(info.State, missing)
	verify(t, len(stillStored) == 0 && len(unexplained) == 0, "%s: missing messages that a get still answers: %s; that are neither below the stream's first sequence nor in its deleted list: %s", name, ranges(stillStored), ranges(unexplained))
	verify(t, int(a.state.Msgs)-len(a.msgs) == len(missing), "%s: state.json's count less the archived messages is %d, the number removed before the server read them", name, int(a.state.Msgs)-len(a.msgs))
	differing := 0
	for seq, m := range held {
		if want, ok := atStart[seq]; !ok || want.subject != m.subject || !bytes.Equal(want.body, m.body) {
			differing++
		}
	}
	verify(t, differing == 0, "%s: every archived message has the subject and body that were published", name)
	return slowResult{taken: taken, archive: a, missing: missing}
}

func (c slowCase) restore(name string, r slowResult, config json.RawMessage) {
	t := c.t
	t.Helper()
	deleteStream(t, c.js, c.stream)
	info, apiErr := restoreArchive(t, c.conn, c.stream, config, r.taken.state, r.taken.chunks, endOfData)
	if apiErr != nil {
		t.Fatalf("restore of %s: %v", name, apiErr)
	}
	verify(t, info.State.LastSeq == r.archive.state.LastSeq, "%s restored: last sequence %d is state.json's", name, info.State.LastSeq)
	t.Logf("%s restored: %s; the archive's first message is %d and it holds %d", name, stateLine(info.State), r.archive.msgs[0].seq, len(r.archive.msgs))
	differing, absent := 0, []uint64{}
	for _, m := range r.archive.msgs {
		got, apiErr := getStored(t, c.conn, c.stream, m.seq)
		switch {
		case apiErr != nil:
			absent = append(absent, m.seq)
		case !got.equal(m):
			differing++
		}
	}
	verify(t, differing == 0, "%s restored: every message that is there equals the archived one, time included; archived and not there: %s", name, ranges(absent))
}

func published(seqs []uint64, message func(i int) *natsgo.Msg) map[uint64]proofMsg {
	held := make(map[uint64]proofMsg, len(seqs))
	for i, seq := range seqs {
		m := message(i)
		held[seq] = proofMsg{subject: m.Subject, seq: seq, body: m.Data}
	}
	return held
}

func (c slowCase) purge(request string) {
	c.t.Helper()
	answer := must[*natsgo.Msg](c.t, "purge")(c.conn.Request("$JS.API.STREAM.PURGE."+c.stream, []byte(request), 4*time.Second))
	c.t.Logf("purge %s answers %s", request, answer.Data)
}

func without(held map[uint64]proofMsg, drop func(proofMsg) bool) map[uint64]proofMsg {
	left := map[uint64]proofMsg{}
	for seq, m := range held {
		if !drop(m) {
			left[seq] = m
		}
	}
	return left
}

const (
	slowCount = 4000
	slowBody  = 4000
)

func TestArchiveWhilePublishedAndPurged(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	c := slowCase{t: t, conn: conn, js: js, stream: "FLOW", cluster: cluster}
	makeStream(t, cluster, js, jetstream.StreamConfig{Name: c.stream, Subjects: []string{"flow.>"}})
	message := func(i int) *natsgo.Msg {
		subject := "flow." + string("abcd"[i%4])
		switch {
		case i >= 200 && i < 400:
			subject = "flow.early"
		case i >= 2500 && i < 2700:
			subject = "flow.middle"
		}
		return &natsgo.Msg{Subject: subject, Data: noise(uint64(i), slowBody)}
	}
	held := published(publishAll(t, js, slowCount, message), message)
	fresh := func(int) *natsgo.Msg { return &natsgo.Msg{Subject: "flow.new", Data: noise(1<<40, 500)} }

	var added []uint64
	r := c.run("PUBLISH", held, func(chunk int) {
		if chunk == 8 || chunk == 100 {
			added = append(added, publishAll(t, js, 300, fresh)...)
		}
	})
	verify(t, len(r.missing) == 0 && added[0] == slowCount+1, "PUBLISH: %s published during the snapshot are in the stream and none is in the archive", ranges(added))
	maps.Copy(held, published(added, fresh))

	r = c.run("PURGE_MIDDLE", held, func(chunk int) {
		switch chunk {
		case 8:
			c.purge(`{"filter":"flow.middle"}`)
		case 40:
			c.purge(`{"filter":"flow.early"}`)
		}
	})
	held = without(held, func(m proofMsg) bool { return m.subject == "flow.middle" || m.subject == "flow.early" })
	middle := r

	c.run("PURGE_SUBJECT", held, func(chunk int) {
		if chunk == 8 {
			c.purge(`{"filter":"flow.b"}`)
		}
	})
	held = without(held, func(m proofMsg) bool { return m.subject == "flow.b" })

	c.run("PURGE_START_READ_ONLY", held, func(chunk int) {
		if chunk == 8 {
			c.purge(`{"seq":150}`)
		}
	})
	held = without(held, func(m proofMsg) bool { return m.seq < 150 })

	c.run("PURGE_START", held, func(chunk int) {
		if chunk == 8 {
			c.purge(`{"seq":3000}`)
		}
	})
	held = without(held, func(m proofMsg) bool { return m.seq < 3000 })
	c.restore("PURGE_MIDDLE", middle, middle.taken.config)
}

func TestArchiveUnderRandomRemovals(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	c := slowCase{t: t, conn: conn, js: js, stream: "STORM", cluster: cluster}
	makeStream(t, cluster, js, jetstream.StreamConfig{Name: c.stream, Subjects: []string{"storm.>"}})
	message := func(i int) *natsgo.Msg {
		return &natsgo.Msg{Subject: "storm." + strconv.Itoa(i/8), Data: noise(uint64(i), slowBody)}
	}
	held := published(publishAll(t, js, slowCount, message), message)
	random := rand.New(rand.NewPCG(7052, 1))
	floor, purges := uint64(1), 0
	r := c.run("STORM", held, func(chunk int) {
		for range 2 {
			group := random.IntN(slowCount / 8)
			must[*natsgo.Msg](t, "purge")(conn.Request("$JS.API.STREAM.PURGE."+c.stream, fmt.Appendf(nil, `{"filter":"storm.%d"}`, group), 4*time.Second))
			purges++
		}
		if chunk%10 == 0 {
			floor += 40
			must[*natsgo.Msg](t, "purge")(conn.Request("$JS.API.STREAM.PURGE."+c.stream, fmt.Appendf(nil, `{"seq":%d}`, floor), 4*time.Second))
			purges++
			publishAll(t, js, 5, func(i int) *natsgo.Msg { return &natsgo.Msg{Subject: "storm.new", Data: []byte("new")} })
		}
	})
	t.Logf("STORM: %d purges ran during one snapshot", purges)
	c.restore("STORM", r, r.taken.config)
}

func TestArchiveWhileKeysAreReplaced(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	c := slowCase{t: t, conn: conn, js: js, stream: "KV_LAST", cluster: cluster}
	makeStream(t, cluster, js, jetstream.StreamConfig{Name: c.stream, Subjects: []string{"last.>"}, MaxMsgsPerSubject: 1})
	message := func(i int) *natsgo.Msg {
		return &natsgo.Msg{Subject: "last." + strconv.Itoa(i), Data: noise(uint64(i), slowBody)}
	}
	held := published(publishAll(t, js, slowCount, message), message)
	r := c.run("REPLACE_KEYS", held, func(chunk int) {
		if chunk != 8 {
			return
		}
		publishAll(t, js, 20, func(i int) *natsgo.Msg { return &natsgo.Msg{Subject: "last." + strconv.Itoa(i), Data: []byte("new")} })
		publishAll(t, js, 100, func(i int) *natsgo.Msg {
			return &natsgo.Msg{Subject: "last." + strconv.Itoa(3500+i), Data: []byte("new")}
		})
	})
	keys := map[string]bool{}
	for _, m := range r.archive.msgs {
		keys[m.subject] = true
	}
	lost := 0
	for i := range slowCount {
		if !keys["last."+strconv.Itoa(i)] {
			lost++
		}
	}
	info, _ := infoOf(t, conn, c.stream)
	verify(t, lost == 100 && info.State.Msgs == slowCount, "REPLACE_KEYS: the stream holds a value for each of its %d keys all the time, and the archive holds no value at all, old or new, for %d of them", info.State.Msgs, lost)
	c.restore("REPLACE_KEYS", r, r.taken.config)
}

func (c slowCase) holdUntil(until time.Time) func(int) {
	return func(chunk int) {
		if chunk > 8 && time.Now().Before(until) {
			time.Sleep(time.Second)
		}
	}
}

func TestArchiveWhileMessagesExpireByAge(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	c := slowCase{t: t, conn: conn, js: js, stream: "AGED", cluster: cluster}
	makeStream(t, cluster, js, jetstream.StreamConfig{Name: c.stream, Subjects: []string{"aged.>"}, Duplicates: time.Second})
	message := func(i int) *natsgo.Msg {
		return &natsgo.Msg{Subject: "aged." + strconv.Itoa(i%4), Data: noise(uint64(i), slowBody)}
	}
	began := time.Now()
	held := published(publishAll(t, js, slowCount/2, message), message)
	oldTook := time.Since(began)
	time.Sleep(15 * time.Second)
	second := func(i int) *natsgo.Msg { return message(i + slowCount/2) }
	maps.Copy(held, published(publishAll(t, js, slowCount/2, second), second))
	maxAge := time.Since(began) + 5*time.Second
	config := must[jetstream.Stream](t, "open the stream")(js.Stream(Context(t), c.stream)).CachedInfo().Config
	config.MaxAge = maxAge.Round(time.Millisecond)
	_ = must[jetstream.Stream](t, "set the age")(js.UpdateStream(Context(t), config))
	t.Logf("AGED: max_age %s: the older half, published in %s, expires from 5 s after the snapshot starts", config.MaxAge, oldTook.Round(time.Millisecond))
	r := c.run("AGED", held, c.holdUntil(time.Now().Add(5*time.Second+oldTook+2*time.Second)))
	verify(t, len(r.missing) > 0 && r.missing[len(r.missing)-1] <= slowCount/2, "AGED: messages expired before the server read them: %s", ranges(r.missing))

	var ageless map[string]any
	if err := json.Unmarshal(r.taken.config, &ageless); err != nil {
		t.Fatal(err)
	}
	ageless["max_age"] = 0
	c.restore("AGED with max_age 0", r, must[[]byte](t, "encode")(json.Marshal(ageless)))
	time.Sleep(time.Until(began.Add(maxAge + 40*time.Second)))
	c.restore("AGED with its own max_age, after every message is too old", r, r.taken.config)
	time.Sleep(2 * time.Second)
	info, _ := infoOf(t, conn, c.stream)
	t.Logf("AGED restored with its own max_age, 2 s later: %s", stateLine(info.State))
}

func TestArchiveWhileMessagesExpireByTTL(t *testing.T) {
	cluster := StartCluster(t, 3)
	conn, js := proofConn(t, cluster.URL())
	c := slowCase{t: t, conn: conn, js: js, stream: "LIVED", cluster: cluster}
	makeStream(t, cluster, js, jetstream.StreamConfig{Name: c.stream, Subjects: []string{"lived.>"}, AllowMsgTTL: true})
	plain := func(at int) func(int) *natsgo.Msg {
		return func(i int) *natsgo.Msg {
			return &natsgo.Msg{Subject: "lived." + strconv.Itoa(i%4), Data: noise(uint64(at+i), slowBody)}
		}
	}
	const ttl = 20 * time.Second
	mortal := func(at int) func(int) *natsgo.Msg {
		return func(i int) *natsgo.Msg {
			m := plain(at)(i)
			m.Header = natsgo.Header{"Nats-TTL": []string{ttl.String()}}
			return m
		}
	}
	held := map[uint64]proofMsg{}
	put := func(n int, message func(int) *natsgo.Msg) []uint64 {
		seqs := publishAll(t, js, n, message)
		maps.Copy(held, published(seqs, message))
		return seqs
	}
	put(100, plain(0))
	early := put(100, mortal(100))
	put(2300, plain(200))
	late := put(300, mortal(2500))
	put(1200, plain(2800))
	last := time.Now()
	r := c.run("TTL", held, c.holdUntil(last.Add(ttl+2*time.Second)))
	verify(t, slices.Equal(r.missing, late), "TTL: %s expired before the server read them and are missing; %s expired after and are in the archive", ranges(late), ranges(early))
	c.restore("TTL", r, r.taken.config)
}
