package jsstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	marksTestID       = "marks-current"
	fanoutTestID      = "fanout-current"
	marksTestSession  = "ses_marked"
	marksTestMark     = native.MarkRecordKeyPrefix + marksTestSession
	marksTestHeld     = native.HeldKeyPrefix + marksTestSession
	marksTestStream   = "KV_" + native.MarksBucket
	marksTestPrefix   = "$KV." + native.MarksBucket + "."
	marksTestFence    = marksTestPrefix + rolelease.RolesFenceKey
	reconciledTestGet = "$JS.API.DIRECT.GET.KV_" + native.FanoutBucket + ".$KV." + native.FanoutBucket + "." + native.MarksReconciledKey
)

type marksFixture struct {
	reader *MarksReader
	conn   *nats.Conn
	js     jetstream.JetStream
}

func newMarksFixture(t *testing.T) marksFixture {
	t.Helper()
	conn := testConnection(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	for bucket, identity := range map[string]string{native.MarksBucket: marksTestID, native.FanoutBucket: fanoutTestID} {
		_, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
			Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, Metadata: map[string]string{bus.StreamIDMetadataKey: identity},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	reader, err := NewMarksReader(t.Context(), conn, fanoutTestIdentity)
	if err != nil {
		t.Fatal(err)
	}
	f := marksFixture{reader: reader, conn: conn, js: js}
	f.generation(t, 0, true)
	f.reconciled(t, marksTestID, fanoutTestID, 0)
	return f
}

func fanoutTestIdentity(ctx context.Context, conn *nats.Conn) (string, error) {
	captured, err := capture(ctx, conn)
	if err != nil {
		return "", err
	}
	page, err := captured.info(ctx, "KV_"+native.FanoutBucket, "", 0)
	if err != nil {
		return "", err
	}
	return page.Config.Metadata[bus.StreamIDMetadataKey], nil
}

func (f marksFixture) put(t *testing.T, bucket, key string, value []byte, headers nats.Header) uint64 {
	t.Helper()
	ack, err := f.js.PublishMsg(t.Context(), &nats.Msg{Subject: "$KV." + bucket + "." + key, Data: value, Header: headers})
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func (f marksFixture) generation(t *testing.T, generation uint64, ended bool) {
	t.Helper()
	value, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: generation, Ended: ended})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, native.MarksBucket, native.ReconcileGenKey, value, nil)
}

func (f marksFixture) reconciled(t *testing.T, marks, fanout string, generation uint64) {
	t.Helper()
	value, err := native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: marks, FanoutStreamID: fanout, Generation: generation})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, native.FanoutBucket, native.MarksReconciledKey, value, nil)
}

func (f marksFixture) mark(t *testing.T, ended bool) uint64 {
	t.Helper()
	at := time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC)
	record := native.MarkRecord{
		Owner: "theorem-session", Actor: "actor", BindingGeneration: 1, N: 7,
		PublicationID: "0123456789abcdef0123456789abcdef", Lane: "notifications.envoy.ownerwake.theorem-session",
		Source: native.MarkPosition{StreamID: "notifications-current", Seq: 19}, MarkedAt: at,
		Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: fanoutTestID},
	}
	if ended {
		record.Ended = &native.MarkEnded{
			Case: native.MarkEndCaseM, N: 7, At: at.Add(time.Second),
			Applied:  native.MarkPosition{StreamID: "notifications-current", Seq: 20},
			Snapshot: native.MarkPosition{StreamID: "contexts-current", Seq: 1},
		}
	}
	value, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	return f.put(t, native.MarksBucket, marksTestMark, value, nil)
}

func (f marksFixture) stream(t *testing.T, bucket string) jetstream.Stream {
	t.Helper()
	stream, err := f.js.Stream(t.Context(), "KV_"+bucket)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func (f marksFixture) remove(t *testing.T, bucket string, sequence uint64) {
	t.Helper()
	if err := f.stream(t, bucket).DeleteMsg(t.Context(), sequence); err != nil {
		t.Fatal(err)
	}
}

func (f marksFixture) configure(t *testing.T, bucket string, change func(*jetstream.StreamConfig)) jetstream.Stream {
	t.Helper()
	config := f.stream(t, bucket).CachedInfo().Config
	change(&config)
	stream, err := f.js.UpdateStream(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func (f marksFixture) identify(t *testing.T, bucket, identity string) {
	t.Helper()
	f.configure(t, bucket, func(config *jetstream.StreamConfig) {
		config.Metadata[bus.StreamIDMetadataKey] = identity
	})
}

func (f marksFixture) countFences() *int {
	fences := new(int)
	request := f.reader.connection.requests
	f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject == marksTestFence {
			*fences++
		}
		return request(ctx, msg)
	}
	return fences
}

func (f marksFixture) rewriteIndex(rewrite func(*streamPage)) {
	request := f.reader.connection.requests
	f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || msg.Subject != "$JS.API.STREAM.INFO."+marksTestStream {
			return answer, err
		}
		var req struct {
			Filter string `json:"subjects_filter"`
		}
		if err := json.Unmarshal(msg.Data, &req); err != nil || req.Filter == "" {
			return answer, err
		}
		var page streamPage
		if err := json.Unmarshal(answer.Data, &page); err != nil {
			return nil, err
		}
		rewrite(&page)
		answer.Data, err = json.Marshal(page)
		return answer, err
	}
}

type marksAnswer struct {
	omit         string
	upTo         uint64
	pending      uint64
	brokenMiddle bool
	brokenEnd    bool
	notFound     bool
}

func (f marksFixture) scriptDirect(t *testing.T, answer func(call int) marksAnswer) *atomic.Int32 {
	t.Helper()
	stream := f.stream(t, native.MarksBucket)
	stored := map[string]*jetstream.RawStreamMsg{}
	for _, key := range []string{native.ReconcileGenKey, rolelease.HoldBarrierKey, marksTestMark, marksTestHeld} {
		got, err := stream.GetLastMsgForSubject(t.Context(), marksTestPrefix+key)
		switch {
		case errors.Is(err, jetstream.ErrMsgNotFound):
		case err != nil:
			t.Fatal(err)
		default:
			stored[marksTestPrefix+key] = got
		}
	}
	f.configure(t, native.MarksBucket, func(config *jetstream.StreamConfig) { config.AllowDirect = false })
	var reconciledRead atomic.Bool
	request := f.reader.connection.requests
	f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		response, err := request(ctx, msg)
		if err == nil && msg.Subject == reconciledTestGet {
			reconciledRead.Store(true)
		}
		return response, err
	}
	calls := &atomic.Int32{}
	reply := func(msg *nats.Msg) bool {
		if err := f.conn.PublishMsg(msg); err != nil {
			t.Error(err)
			return false
		}
		return true
	}
	sub, err := f.conn.Subscribe("$JS.API.DIRECT.GET."+marksTestStream, func(msg *nats.Msg) {
		if !reconciledRead.Swap(false) {
			t.Error("the marks were read before marks-reconciled")
		}
		var req map[string][]string
		if err := json.Unmarshal(msg.Data, &req); err != nil {
			t.Errorf("the marks request %s does not decode: %v", msg.Data, err)
			return
		}
		want := []string{
			marksTestPrefix + "held.ses_marked", marksTestPrefix + "hold.barrier",
			marksTestPrefix + "mark.ses_marked", marksTestPrefix + "reconcile-gen",
		}
		if len(req) != 1 || !slices.Equal(slices.Sorted(slices.Values(req["multi_last"])), want) {
			t.Errorf("the marks request is %s", msg.Data)
		}
		row := answer(int(calls.Add(1)))
		if row.notFound {
			reply(&nats.Msg{Subject: msg.Reply, Header: nats.Header{"Status": {"404"}, "Description": {"No Results"}}})
			return
		}
		var page []*jetstream.RawStreamMsg
		for _, subject := range req["multi_last"] {
			if got, held := stored[subject]; held && subject != marksTestPrefix+row.omit {
				page = append(page, got)
			}
		}
		slices.SortFunc(page, func(x, y *jetstream.RawStreamMsg) int { return cmp.Compare(x.Sequence, y.Sequence) })
		var previous uint64
		for _, got := range page {
			headers := nats.Header{}
			headers.Set("Nats-Stream", marksTestStream)
			headers.Set("Nats-Subject", got.Subject)
			headers.Set("Nats-Sequence", strconv.FormatUint(got.Sequence, 10))
			headers.Set("Nats-Num-Pending", "0")
			headers.Set("Nats-Last-Sequence", strconv.FormatUint(previous, 10))
			if row.brokenMiddle {
				headers.Set("Nats-Last-Sequence", "999")
			}
			if operation := got.Header.Get("KV-Operation"); operation != "" {
				headers.Set("KV-Operation", operation)
			}
			if !reply(&nats.Msg{Subject: msg.Reply, Header: headers, Data: got.Data}) {
				return
			}
			previous = got.Sequence
		}
		if row.brokenEnd {
			previous = 999
		}
		headers := nats.Header{"Status": {"204"}, "Description": {"EOB"}}
		headers.Set("Nats-Last-Sequence", strconv.FormatUint(previous, 10))
		headers.Set("Nats-Num-Pending", strconv.FormatUint(row.pending, 10))
		headers.Set("Nats-UpTo-Sequence", strconv.FormatUint(row.upTo, 10))
		reply(&nats.Msg{Subject: msg.Reply, Header: headers})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := f.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return calls
}

func wantNoMarkEvidence(t *testing.T, got MarkEvidence, err error) {
	t.Helper()
	if !errors.Is(err, ErrMarksUnavailable) || got != (MarkEvidence{}) {
		t.Fatalf("unusable marks answered evidence: %+v, %v", got, err)
	}
}

func TestMarksReaderReadsStandingAndEndedMarksBehindItsOwnPlainFence(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	marked := f.mark(t, false)
	request := f.reader.connection.requests
	literalGets := 0
	f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject == reconciledTestGet {
			literalGets++
			if len(msg.Data) != 0 {
				t.Errorf("the get of marks-reconciled carries the body %s", msg.Data)
			}
		}
		if msg.Subject == marksTestFence && len(msg.Header) != 0 {
			t.Errorf("the fence put carries the headers %v", msg.Header)
		}
		return request(ctx, msg)
	}
	standing, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	if err != nil || standing.Record == nil || standing.Record.Ended != nil || standing.Record.N != 7 || standing.Absent {
		t.Fatalf("the standing mark = %+v, %v", standing, err)
	}
	want := MarkOrigin{
		MarksStreamID: marksTestID, FanoutStreamID: fanoutTestID, Fence: 3, Minimum: 3, UpTo: 3,
		ReconciledSequence: 1, ReconcileSequence: 1, MarkSequence: marked, HeldAbsenceSequence: 3,
	}
	if standing.Origin != want || literalGets != 1 {
		t.Fatalf("the standing origin = %+v and %d gets of marks-reconciled, want %+v and 1", standing.Origin, literalGets, want)
	}
	if standing.Record.Visibility().Known {
		t.Fatalf("a record with no visibility read as known: %+v", standing.Record.Visibility())
	}
	cached, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Mode: MarkReadCached})
	if err != nil || cached.Origin != want {
		t.Fatalf("the cached read = %+v, %v", cached, err)
	}
	ended := f.mark(t, true)
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	if err != nil || got.Record == nil || got.Record.Ended == nil || got.Record.Ended.Case != native.MarkEndCaseM {
		t.Fatalf("the ended mark = %+v, %v", got, err)
	}
	if got.Origin.MarkSequence != ended || got.Origin.Fence != 5 || got.Origin.UpTo != 5 {
		t.Fatalf("the ended origin = %+v", got.Origin)
	}
	fence, err := f.reader.marks.GetFromLeader(t.Context(), rolelease.RolesFenceKey)
	if err != nil || fence.Revision != 5 || fence.Deleted || len(fence.Value) != 0 {
		t.Fatalf("the stored fence = %+v, %v", fence, err)
	}
}

func TestMarksReaderConfirmsAbsenceUnlessItOnlyWithholdsWork(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	if err != nil || got.Record != nil || !got.Absent || got.Origin.MarkAbsenceSequence != 2 || got.Origin.HeldAbsenceSequence != 2 {
		t.Fatalf("the confirmed absence = %+v, %v", got, err)
	}
	request := f.reader.connection.requests
	f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if strings.HasPrefix(msg.Subject, "$JS.API.STREAM.INFO.") && strings.Contains(string(msg.Data), marksTestPrefix+"mark.") {
			return nil, errors.New("the leader does not answer for the mark")
		}
		return request(ctx, msg)
	}
	got, err = f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Mode: MarkReadWithhold})
	if err != nil || got.Record != nil || got.Absent || got.Origin.MarkAbsenceSequence != 0 {
		t.Fatalf("the withholding read = %+v, %v", got, err)
	}
	got, err = f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Mode: MarkReadCached})
	wantNoMarkEvidence(t, got, err)
}

func TestMarksReaderTakesAnAbsentGenerationOnlyFromTheLeader(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.remove(t, native.MarksBucket, 1)
	f.mark(t, false)
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	if err != nil || got.Record == nil || got.Origin.Generation != 0 || got.Origin.ReconcileSequence != 0 || got.Origin.ReconcileAbsenceSequence != 3 {
		t.Fatalf("the read with no reconcile-gen = %+v, %v", got, err)
	}
	f.reconciled(t, marksTestID, fanoutTestID, 1)
	got, err = f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	wantNoMarkEvidence(t, got, err)
}

func TestMarksReaderRetakesItsFenceAfterANewIdentityAndAHold(t *testing.T) {
	for _, bucket := range []string{native.MarksBucket, native.FanoutBucket} {
		t.Run(bucket, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			fences := f.countFences()
			cached := MarkReadOptions{Mode: MarkReadCached}
			for range 2 {
				if _, err := f.reader.Read(t.Context(), marksTestSession, cached); err != nil || *fences != 1 {
					t.Fatalf("the reads under one identity put %d fences: %v", *fences, err)
				}
			}
			f.identify(t, bucket, "replaced")
			got, err := f.reader.Read(t.Context(), marksTestSession, cached)
			wantNoMarkEvidence(t, got, err)
			marks, fanout := "replaced", fanoutTestID
			if bucket == native.FanoutBucket {
				marks, fanout = marksTestID, "replaced"
			}
			f.reconciled(t, marks, fanout, 0)
			got, err = f.reader.Read(t.Context(), marksTestSession, cached)
			if err != nil || *fences != 2 || got.Origin.MarksStreamID != marks || got.Origin.FanoutStreamID != fanout {
				t.Fatalf("the read under the new identity = %+v, %v, %d fences", got, err, *fences)
			}
			barrier := f.put(t, native.MarksBucket, rolelease.HoldBarrierKey, []byte("hold-1"), nil)
			got, err = f.reader.Read(t.Context(), marksTestSession, cached)
			wantNoMarkEvidence(t, got, err)
			f.remove(t, native.MarksBucket, barrier)
			got, err = f.reader.Read(t.Context(), marksTestSession, cached)
			if err != nil || *fences != 3 || got.Origin.Fence <= barrier {
				t.Fatalf("the read after the hold = %+v, %v, %d fences", got, err, *fences)
			}
		})
	}
}

func TestMarksReaderStartsAgainWhenAnIdentityChangesDuringTheRead(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	reads := 0
	f.reader.identity = func(ctx context.Context, conn *nats.Conn) (string, error) {
		if reads++; reads == 2 {
			f.identify(t, native.FanoutBucket, "replaced")
			f.reconciled(t, marksTestID, "replaced", 0)
		}
		return fanoutTestIdentity(ctx, conn)
	}
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	if err != nil || !got.Absent || got.Origin.FanoutStreamID != "replaced" || got.Origin.Fence != 3 {
		t.Fatalf("the read across an identity change = %+v, %v", got, err)
	}
}

func TestMarksReaderRequiresAProvenFanoutIdentity(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	if _, err := NewMarksReader(t.Context(), f.conn, nil); err == nil {
		t.Fatal("a reader was built with no source of the identity")
	}
	unread := errors.New("the identity cannot be read")
	for _, row := range []struct {
		identity string
		err      error
	}{{identity: ""}, {identity: "another-stream"}, {identity: fanoutTestID, err: unread}} {
		f.reader.identity = func(_ context.Context, conn *nats.Conn) (string, error) {
			if conn != f.conn {
				t.Error("the identity source was given another connection")
			}
			return row.identity, row.err
		}
		got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
		wantNoMarkEvidence(t, got, err)
		if row.err != nil && !errors.Is(err, row.err) {
			t.Fatalf("the unread identity lost its cause: %v", err)
		}
	}
}

func TestMarksReaderRefusesBadInputBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	fences := f.countFences()
	for _, row := range []struct {
		sid     string
		options MarkReadOptions
	}{
		{sid: ""},
		{sid: "ses_*"},
		{sid: marksTestSession, options: MarkReadOptions{Mode: MarkReadWithhold + 1}},
		{sid: marksTestSession, options: MarkReadOptions{Observed: native.MarkPosition{Seq: 1}}},
		{sid: marksTestSession, options: MarkReadOptions{Observed: native.MarkPosition{StreamID: marksTestID}}},
	} {
		if _, err := f.reader.Read(t.Context(), row.sid, row.options); err == nil || errors.Is(err, ErrMarksUnavailable) || *fences != 0 {
			t.Fatalf("the read of %q with %+v = %v, %d fences", row.sid, row.options, err, *fences)
		}
	}
}

func TestMarksReaderRefusesAReconnectableConnection(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	if _, err := NewMarksReader(t.Context(), conn, fanoutTestIdentity); err == nil {
		t.Fatal("the marks reader accepted a connection that can reconnect")
	}
}

func TestMarksReaderEndsWithItsAttemptAndConnection(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	attempt, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, err := NewMarksReader(attempt, f.conn, fanoutTestIdentity)
	if err != nil {
		t.Fatal(err)
	}
	fences := marksFixture{reader: reader}.countFences()
	request := reader.connection.requests
	reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if *fences == 1 {
			cancel()
		}
		return answer, err
	}
	for range 2 {
		got, err := reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
		wantNoMarkEvidence(t, got, err)
		if !errors.Is(err, context.Canceled) || *fences != 1 {
			t.Fatalf("the read of an ended attempt = %v, %d fences", err, *fences)
		}
	}
	f.conn.Close()
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	wantNoMarkEvidence(t, got, err)
	if !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the read over a closed connection = %v", err)
	}
}

func TestMarksReaderAStalledReadDoesNotBlockAnotherDecision(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	f.reader.identity = func(ctx context.Context, conn *nats.Conn) (string, error) {
		if !held.Swap(true) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return fanoutTestIdentity(ctx, conn)
	}
	running := make(chan error, 1)
	go func() {
		_, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
		running <- err
	}()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("the running read never reached its identity source")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := f.reader.Read(ctx, marksTestSession, MarkReadOptions{})
	close(release)
	if err != nil || !got.Absent {
		t.Fatalf("another read blocked behind the stalled identity source: %+v, %v", got, err)
	}
	if err := <-running; err != nil {
		t.Fatalf("the running read = %v", err)
	}
}

func TestMarksReaderAHoldInvalidatesAFenceAnotherReadIsUsing(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	f.reader.identity = func(ctx context.Context, conn *nats.Conn) (string, error) {
		if reads.Add(1) == 2 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return fanoutTestIdentity(ctx, conn)
	}
	type result struct {
		evidence MarkEvidence
		err      error
	}
	running := make(chan result, 1)
	go func() {
		evidence, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Mode: MarkReadCached})
		running <- result{evidence: evidence, err: err}
	}()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("the running read never reached its closing identity read")
	}
	barrier := f.put(t, native.MarksBucket, rolelease.HoldBarrierKey, []byte("hold-1"), nil)
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Mode: MarkReadCached})
	f.remove(t, native.MarksBucket, barrier)
	close(release)
	wantNoMarkEvidence(t, got, err)
	resumed := <-running
	if resumed.err != nil || !resumed.evidence.Absent || resumed.evidence.Origin.Fence <= barrier {
		t.Fatalf("the running read kept its pre-hold fence: %+v, %v", resumed.evidence, resumed.err)
	}
}

func TestMarksReaderFullBucketRefusesTheFreshFenceAlone(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	if _, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{}); err != nil {
		t.Fatal(err)
	}
	f.remove(t, native.MarksBucket, 2)
	info, err := f.stream(t, native.MarksBucket).Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.configure(t, native.MarksBucket, func(config *jetstream.StreamConfig) { config.MaxBytes = int64(info.State.Bytes) })
	fences := f.countFences()
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
	wantNoMarkEvidence(t, got, err)
	if !errors.Is(err, rolelease.ErrStoreFull) || *fences != 1 {
		t.Fatalf("the fresh read at a full bucket = %v, %d fences", err, *fences)
	}
	got, err = f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Mode: MarkReadCached})
	if err != nil || !got.Absent || got.Origin.Fence != 2 || *fences != 1 {
		t.Fatalf("the cached read at a full bucket = %+v, %v, %d fences", got, err, *fences)
	}
}

func TestMarksReaderHeldAndUnreadableStateIsUnavailable(t *testing.T) {
	marker := nats.Header{"KV-Operation": {"DEL"}}
	for name, arrange := range map[string]func(*testing.T, marksFixture){
		"held":                func(t *testing.T, f marksFixture) { f.put(t, native.MarksBucket, marksTestHeld, nil, nil) },
		"held delete marker":  func(t *testing.T, f marksFixture) { f.put(t, native.MarksBucket, marksTestHeld, nil, marker) },
		"held with a body":    func(t *testing.T, f marksFixture) { f.put(t, native.MarksBucket, marksTestHeld, []byte("x"), nil) },
		"mark undecodable":    func(t *testing.T, f marksFixture) { f.put(t, native.MarksBucket, marksTestMark, []byte("{}"), nil) },
		"mark delete marker":  func(t *testing.T, f marksFixture) { f.put(t, native.MarksBucket, marksTestMark, nil, marker) },
		"generation bad":      func(t *testing.T, f marksFixture) { f.put(t, native.MarksBucket, native.ReconcileGenKey, []byte("{}"), nil) },
		"generation marker":   func(t *testing.T, f marksFixture) { f.put(t, native.MarksBucket, native.ReconcileGenKey, nil, marker) },
		"reconcile running":   func(t *testing.T, f marksFixture) { f.generation(t, 0, false) },
		"generation ahead":    func(t *testing.T, f marksFixture) { f.generation(t, 1, true) },
		"reconciled bad":      func(t *testing.T, f marksFixture) { f.put(t, native.FanoutBucket, native.MarksReconciledKey, []byte("{}"), nil) },
		"reconciled marker":   func(t *testing.T, f marksFixture) { f.put(t, native.FanoutBucket, native.MarksReconciledKey, nil, marker) },
		"reconciled no marks": func(t *testing.T, f marksFixture) { f.reconciled(t, "", fanoutTestID, 0) },
		"reconciled absent":   func(t *testing.T, f marksFixture) { f.remove(t, native.FanoutBucket, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			arrange(t, f)
			for _, mode := range []MarkReadMode{MarkReadFresh, MarkReadCached, MarkReadWithhold} {
				got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Mode: mode})
				wantNoMarkEvidence(t, got, err)
			}
		})
	}
}

func TestMarksReaderRefusesAFenceItsStreamDidNotPlainlyAcknowledge(t *testing.T) {
	for name, ack := range map[string]string{
		"another stream": `{"stream":"KV_other","seq":2}`,
		"a duplicate":    `{"stream":"KV_envoy_session_marks","seq":2,"duplicate":true}`,
		"a batch":        `{"stream":"KV_envoy_session_marks","seq":2,"batch":"b","count":1}`,
		"sequence zero":  `{"stream":"KV_envoy_session_marks","seq":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			request := f.reader.connection.requests
			puts := 0
			f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if msg.Subject == marksTestFence {
					puts++
					return &nats.Msg{Data: []byte(ack)}, nil
				}
				return request(ctx, msg)
			}
			got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
			wantNoMarkEvidence(t, got, err)
			if !errors.Is(err, rolelease.ErrAnswerLost) || puts != 1 {
				t.Fatalf("the unacknowledged fence = %v, %d puts", err, puts)
			}
		})
	}
}

func TestMarksReaderReadsUnusableAnswersAgainWithinItsBound(t *testing.T) {
	observed := MarkReadOptions{Observed: native.MarkPosition{StreamID: marksTestID, Seq: 9}}
	for name, row := range map[string]struct {
		bad     marksAnswer
		options MarkReadOptions
	}{
		"below the fence":    {bad: marksAnswer{upTo: 1}},
		"below the observed": {bad: marksAnswer{upTo: 8}, options: observed},
		"pending":            {bad: marksAnswer{upTo: 10, pending: 1}},
		"a broken chain":     {bad: marksAnswer{upTo: 10, brokenMiddle: true}},
		"a broken end":       {bad: marksAnswer{upTo: 10, brokenEnd: true}},
		"no results":         {bad: marksAnswer{notFound: true}},
	} {
		for _, recovers := range []bool{true, false} {
			t.Run(name+"/recovers="+strconv.FormatBool(recovers), func(t *testing.T) {
				t.Parallel()
				f := newMarksFixture(t)
				calls := f.scriptDirect(t, func(call int) marksAnswer {
					if recovers && call == 2 {
						return marksAnswer{upTo: 10}
					}
					return row.bad
				})
				f.rewriteIndex(func(page *streamPage) { page.State.LastSeq = 10 })
				fences := f.countFences()
				got, err := f.reader.Read(t.Context(), marksTestSession, row.options)
				if *fences != 1 {
					t.Fatalf("one decision put %d fences", *fences)
				}
				if !recovers {
					wantNoMarkEvidence(t, got, err)
					if calls.Load() != 3 {
						t.Fatalf("the unusable answer was read %d times", calls.Load())
					}
					return
				}
				if err != nil || !got.Absent || got.Origin.UpTo != 10 || calls.Load() != 2 {
					t.Fatalf("the read after an unusable answer = %+v, %v, %d reads", got, err, calls.Load())
				}
			})
		}
	}
}

func TestMarksReaderIgnoresASequenceObservedUnderAnotherIdentity(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{Observed: native.MarkPosition{StreamID: "marks-before", Seq: 900}})
	if err != nil || !got.Absent || got.Origin.Minimum != 2 {
		t.Fatalf("the read after an older history's record = %+v, %v", got, err)
	}
}

func TestMarksReaderActsOnNoAbsenceTheLeaderDoesNotConfirm(t *testing.T) {
	for name, row := range map[string]struct {
		omit    string
		rewrite func(*streamPage)
	}{
		"the mark is hidden":       {omit: marksTestMark},
		"the held key is hidden":   {omit: marksTestHeld},
		"the generation is hidden": {omit: native.ReconcileGenKey},
		"the leader is below U":    {rewrite: func(page *streamPage) { page.State.LastSeq = 9 }},
		"the group has no leader":  {rewrite: func(page *streamPage) { page.Cluster = &jetstream.ClusterInfo{} }},
		"the leader is a replica": {rewrite: func(page *streamPage) {
			page.Cluster = &jetstream.ClusterInfo{Leader: "n1", Replicas: []*jetstream.PeerInfo{{Name: "n1"}}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			switch row.omit {
			case marksTestMark:
				f.mark(t, false)
			case native.ReconcileGenKey:
				f.mark(t, false)
			case marksTestHeld:
				f.mark(t, false)
				f.put(t, native.MarksBucket, marksTestHeld, nil, nil)
			}
			calls := f.scriptDirect(t, func(int) marksAnswer { return marksAnswer{omit: row.omit, upTo: 10} })
			f.rewriteIndex(func(page *streamPage) {
				page.State.LastSeq = 10
				if row.rewrite != nil {
					row.rewrite(page)
				}
			})
			got, err := f.reader.Read(t.Context(), marksTestSession, MarkReadOptions{})
			wantNoMarkEvidence(t, got, err)
			if calls.Load() != 3 {
				t.Fatalf("the unconfirmed absence was read %d times", calls.Load())
			}
		})
	}
}
