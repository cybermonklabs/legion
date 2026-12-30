package roleepoch_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	markReplayStream        = "KV_" + native.MarksBucket
	markReplayPrefix        = "$KV." + native.MarksBucket + "."
	markReplayFanoutStream  = "KV_" + native.FanoutBucket
	markReplayFanoutPrefix  = "$KV." + native.FanoutBucket + "."
	markReplayFanoutID      = "fanout-model-1"
	markReplayOwner         = "theorem-session"
	markReplaySession       = "s1"
	markReplaysEachScenario = 2
)

type markReplayCut struct {
	kind    string
	upTo    uint64
	entries map[string]*nats.RawStreamMsg
}

type markReaderFixture struct {
	t          *testing.T
	conn       *nats.Conn
	js         nats.JetStreamContext
	readers    [2]*jsstore.MarksReader
	marksID    string
	generation uint64

	mu         sync.Mutex
	active     int64
	views      map[int64]markReplayCut
	unreadable bool
}

func newMarkReaderFixture(t *testing.T) *markReaderFixture {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	f := &markReaderFixture{t: t, conn: conn, js: js, marksID: "marks-model-1", views: map[int64]markReplayCut{}}
	f.createMarks()
	if _, err := js.AddStream(&nats.StreamConfig{
		Name: markReplayFanoutStream, Subjects: []string{markReplayFanoutPrefix + ">"}, Storage: nats.MemoryStorage,
		MaxMsgsPerSubject: 1, AllowDirect: true, Metadata: map[string]string{bus.StreamIDMetadataKey: markReplayFanoutID},
	}); err != nil {
		t.Fatal(err)
	}
	f.putGeneration(true)
	f.putReconciled()
	for i := range f.readers {
		physical := testnats.Connect(t, testnats.URL(t), nats.ReconnectBufSize(-1))
		t.Cleanup(physical.Close)
		if f.readers[i], err = jsstore.NewMarksReader(t.Context(), physical); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := conn.Subscribe("$JS.API.DIRECT.GET."+markReplayStream, f.direct)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return f
}

func markSessionKey(prefix string) string { return prefix + lrSession(markReplaySession) }

func (f *markReaderFixture) context() nats.ContextOpt { return nats.Context(f.t.Context()) }

func (f *markReaderFixture) createMarks() {
	f.t.Helper()
	if _, err := f.js.AddStream(&nats.StreamConfig{
		Name: markReplayStream, Subjects: []string{markReplayPrefix + ">"}, Storage: nats.MemoryStorage,
		MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, Metadata: map[string]string{bus.StreamIDMetadataKey: f.marksID},
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *markReaderFixture) deleteMarks() {
	f.t.Helper()
	if err := f.js.DeleteStream(markReplayStream, f.context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *markReaderFixture) marksInfo() *nats.StreamInfo {
	f.t.Helper()
	info, err := f.js.StreamInfo(markReplayStream, f.context())
	if err != nil {
		f.t.Fatal(err)
	}
	return info
}

func (f *markReaderFixture) put(subject string, body []byte) {
	f.t.Helper()
	if _, err := f.js.Publish(subject, body, f.context()); err != nil {
		f.t.Fatalf("put %s: %v", subject, err)
	}
}

func (f *markReaderFixture) putGeneration(ended bool) {
	f.t.Helper()
	body, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: f.generation, Ended: ended})
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(markReplayPrefix+native.ReconcileGenKey, body)
}

func (f *markReaderFixture) putReconciled() {
	f.t.Helper()
	body, err := native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: f.marksID, FanoutStreamID: markReplayFanoutID, Generation: f.generation})
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(markReplayFanoutPrefix+native.MarksReconciledKey, body)
}

func (f *markReaderFixture) putMark(m suspendMark) {
	f.t.Helper()
	key := markSessionKey(native.MarkRecordKeyPrefix)
	if m.State == "absent" {
		f.remove(key)
		return
	}
	projects := make([]string, 0, len(m.Projects))
	for _, p := range m.Projects {
		projects = append(projects, lrProject(p))
	}
	slices.Sort(projects)
	record := native.MarkRecord{
		Owner: markReplayOwner, Actor: "model-owner", BindingGeneration: uint64(m.Binding), N: uint64(m.N),
		PublicationID: fmt.Sprintf("%032x", m.Binding*16+m.N), Lane: native.OwnerWakePrefix + markReplayOwner,
		Source: native.MarkPosition{StreamID: "notifications-model", Seq: uint64(m.N)}, MarkedAt: lrBase,
		StoredVisibility: &native.Visibility{Known: true, Projects: projects},
		Version:          1, Term: native.MarkTerm{Counter: 1, StreamID: markReplayFanoutID},
	}
	if m.State == "ended" {
		record.Ended = &native.MarkEnded{
			Case: native.MarkEndCaseM, N: uint64(m.N), Applied: native.MarkPosition{StreamID: "notifications-model", Seq: uint64(m.N + 10)},
			At: lrBase.Add(time.Second), Snapshot: native.MarkPosition{StreamID: "contexts-model", Seq: 1},
		}
	}
	body, err := native.EncodeMarkRecord(record)
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(markReplayPrefix+key, body)
}

func (f *markReaderFixture) last(key string) (*nats.RawStreamMsg, error) {
	msg, err := f.js.GetLastMsg(markReplayStream, markReplayPrefix+key, f.context())
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nil
	}
	return msg, err
}

func (f *markReaderFixture) remove(key string) {
	f.t.Helper()
	msg, err := f.last(key)
	if err != nil {
		f.t.Fatal(err)
	}
	if msg == nil {
		return
	}
	if err := f.js.DeleteMsg(markReplayStream, msg.Sequence, f.context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *markReaderFixture) freeze(replica int64, kind string) {
	f.t.Helper()
	cut := markReplayCut{kind: kind, upTo: f.marksInfo().State.LastSeq, entries: map[string]*nats.RawStreamMsg{}}
	for _, key := range []string{
		native.ReconcileGenKey, rolelease.HoldBarrierKey, markSessionKey(native.MarkRecordKeyPrefix), markSessionKey(native.HeldKeyPrefix),
	} {
		msg, err := f.last(key)
		if err != nil {
			f.t.Fatal(err)
		}
		cut.entries[key] = msg
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views[replica] = cut
}

func (f *markReaderFixture) direct(request *nats.Msg) {
	f.mu.Lock()
	view, frozen := f.views[f.active]
	unreadable := f.unreadable
	f.mu.Unlock()
	if unreadable {
		f.answer(request, &nats.Msg{Header: nats.Header{"Status": {"503"}}})
		return
	}
	var body struct {
		Multi []string `json:"multi_last"`
	}
	if err := json.Unmarshal(request.Data, &body); err != nil {
		f.t.Errorf("decode the direct get %s: %v", request.Data, err)
		return
	}
	stale := frozen && view.kind != "snapshot"
	upTo := view.upTo
	if !stale {
		info, err := f.js.StreamInfo(markReplayStream, f.context())
		if err != nil {
			f.t.Errorf("read the marks stream: %v", err)
			return
		}
		upTo = info.State.LastSeq
	}
	var entries []*nats.RawStreamMsg
	for _, subject := range body.Multi {
		key := strings.TrimPrefix(subject, markReplayPrefix)
		msg, err := view.entries[key], error(nil)
		if !stale {
			msg, err = f.last(key)
		}
		if err != nil {
			f.t.Errorf("read %s: %v", subject, err)
			return
		}
		uncaught := frozen && view.kind == "snapshot" && strings.HasPrefix(key, native.MarkRecordKeyPrefix)
		if msg != nil && !uncaught {
			entries = append(entries, msg)
		}
	}
	slices.SortFunc(entries, func(a, b *nats.RawStreamMsg) int { return cmp.Compare(a.Sequence, b.Sequence) })
	var previous uint64
	for i, entry := range entries {
		header := nats.Header{
			"Nats-Stream": {markReplayStream}, "Nats-Subject": {entry.Subject}, "Nats-Sequence": {strconv.FormatUint(entry.Sequence, 10)},
			"Nats-Num-Pending": {strconv.Itoa(len(entries) - i - 1)}, "Nats-Last-Sequence": {strconv.FormatUint(previous, 10)},
		}
		f.answer(request, &nats.Msg{Header: header, Data: entry.Data})
		previous = entry.Sequence
	}
	f.answer(request, &nats.Msg{Header: nats.Header{
		"Status": {"204"}, "Description": {"EOB"}, "Nats-Num-Pending": {"0"},
		"Nats-Last-Sequence": {strconv.FormatUint(previous, 10)}, "Nats-UpTo-Sequence": {strconv.FormatUint(upTo, 10)},
	}})
}

func (f *markReaderFixture) answer(request, reply *nats.Msg) {
	reply.Subject = request.Reply
	if err := f.conn.PublishMsg(reply); err != nil {
		f.t.Errorf("answer the direct get: %v", err)
	}
}

func (f *markReaderFixture) setFull(full bool) {
	f.t.Helper()
	if full {
		f.remove(rolelease.RolesFenceKey)
	}
	info := f.marksInfo()
	config := info.Config
	config.MaxBytes = -1
	if full {
		config.MaxBytes = int64(info.State.Bytes)
	}
	if _, err := f.js.UpdateStream(&config, f.context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *markReaderFixture) setUnreadable(unreadable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unreadable = unreadable
}

func (f *markReaderFixture) applyLog(before, after markState) {
	f.t.Helper()
	switch e := after.Last; e.Kind {
	case "markApply", "markRewrite", "markEnd", "markAbsent", "markWriteback":
		f.putMark(after.Log.Record)
	case "markView":
		f.freeze(e.Replica, e.Result)
	case "markCatchUp":
		f.mu.Lock()
		delete(f.views, e.Replica)
		f.mu.Unlock()
	case "markFull":
		f.setFull(after.Log.Full)
	case "markCause":
		f.breakReads(e.Result)
	case "markRepairDelete":
		f.deleteMarks()
	case "markRepairRestore":
		f.marksID = fmt.Sprintf("marks-model-%d", after.Log.Identity)
		f.generation++
		f.createMarks()
		f.putGeneration(false)
		f.putReconciled()
	case "markReadable":
		if !before.Log.Present {
			f.createMarks()
		}
		f.setFull(false)
		f.setUnreadable(false)
		f.remove(rolelease.HoldBarrierKey)
		f.remove(markSessionKey(native.HeldKeyPrefix))
		f.putGeneration(true)
		f.putMark(after.Log.Record)
		f.putReconciled()
	}
}

func (f *markReaderFixture) breakReads(cause string) {
	f.t.Helper()
	switch cause {
	case "missing":
		f.deleteMarks()
	case "barrier":
		f.put(markReplayPrefix+rolelease.HoldBarrierKey, []byte("hold"))
	case "held":
		f.put(markReplayPrefix+markSessionKey(native.HeldKeyPrefix), nil)
	case "reconcile":
		f.putGeneration(false)
	case "undecodable":
		f.put(markReplayPrefix+markSessionKey(native.MarkRecordKeyPrefix), []byte("{}"))
	case "unreadable":
		f.setUnreadable(true)
	default:
		f.t.Fatalf("the replay has no way to break mark reads by %q", cause)
	}
}

func (f *markReaderFixture) read(e markEvent) (rolelease.MarkEvidence, error) {
	mode, basis := jsstore.MarkReadFresh, rolelease.MarkDecisionFence
	switch e.Read.Mode {
	case "cached":
		mode, basis = jsstore.MarkReadCached, rolelease.MarkFenced
	case "withhold":
		mode, basis = jsstore.MarkReadWithhold, rolelease.MarkFenced
	}
	f.mu.Lock()
	f.active = e.Replica
	f.mu.Unlock()
	got, err := f.readers[e.Replica].Read(f.t.Context(), lrSession(markReplaySession), jsstore.MarkReadOptions{Mode: mode})
	if err != nil && !errors.Is(err, jsstore.ErrMarksUnavailable) {
		return rolelease.MarkEvidence{}, err
	}
	state, qualified := "unknown", rolelease.MarkUnknown
	switch {
	case err != nil:
	case got.Record != nil && got.Record.Ended != nil:
		state, qualified = "ended", rolelease.MarkEnded
	case got.Record != nil:
		state, qualified = "standing", rolelease.MarkStanding
	case got.Absent:
		state, qualified = "absent", rolelease.MarkAbsentConfirmed
	}
	if state != e.Read.State {
		return rolelease.MarkEvidence{}, fmt.Errorf("the %s read of replica %d found the mark %s (%v), the model %s", e.Read.Mode, e.Replica, state, err, e.Read.State)
	}
	if state == "unknown" {
		return rolelease.MarkEvidence{}, nil
	}
	if state != "absent" {
		var want []string
		for _, p := range e.Read.Record.Projects {
			want = append(want, lrProject(p))
		}
		slices.Sort(want)
		if projects := got.Record.Visibility().Projects; !slices.Equal(projects, want) || got.Record.N != uint64(e.Read.Record.N) || got.Record.BindingGeneration != uint64(e.Read.Record.Binding) {
			return rolelease.MarkEvidence{}, fmt.Errorf("replica %d read binding %d's mark %d for %v, the model %+v", e.Replica, got.Record.BindingGeneration, got.Record.N, projects, e.Read.Record)
		}
	}
	return rolelease.MarkEvidence{Session: lrSession(markReplaySession), State: qualified, Basis: basis}, nil
}

type markPresenceRead struct {
	now time.Time
	age string
}

func (p markPresenceRead) Read(_ context.Context, session, instance string) (rolelease.PresenceRecord, error) {
	if p.age == "missing" || p.age == "gone" {
		return rolelease.PresenceRecord{}, rolelease.ErrNotFound
	}
	seconds, err := strconv.Atoi(p.age)
	if err != nil {
		return rolelease.PresenceRecord{}, err
	}
	return rolelease.PresenceRecord{Session: session, ClientInstanceID: instance, StoredAt: p.now.Add(-time.Duration(seconds) * time.Second)}, nil
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelSuspendMarks(t *testing.T) {
	t.Parallel()
	replayMarkCorpus(t, "suspend")
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelMarkReads(t *testing.T) {
	t.Parallel()
	replayMarkCorpus(t, "markread")
}

func replayMarkCorpus(t *testing.T, focus string) {
	t.Helper()
	traces := markTraces(t, focus)
	for _, scenario := range slices.Sorted(maps.Keys(traces)) {
		for i, states := range traces[scenario][:min(len(traces[scenario]), markReplaysEachScenario)] {
			t.Run(fmt.Sprintf("scenario %d trace %d", scenario, i), func(t *testing.T) { replayMarkTrace(t, states) })
		}
	}
	if focus == "markread" {
		t.Run("snapshot leader bracket control", func(t *testing.T) {
			states := traces[2][0]
			fixture := newMarkReaderFixture(t)
			w, err := newLRWorld(states, lrReal())
			if err != nil {
				t.Fatal(err)
			}
			ageMarkSteps(w)
			engine := newMarkEngineReplay(t, w, fixture)
			copies := map[int64]rolelease.StoredCopy{}
			for w.k = 1; w.k < len(states); w.k++ {
				e := w.state().Replicas.Marks.Last
				fixture.applyLog(w.before().Replicas.Marks, w.state().Replicas.Marks)
				engine.applyInput(e)
				if e.Kind == "noneWaits" {
					if _, err := engine.invoke(e); err != nil {
						t.Fatal(err)
					}
					rejected := engine.calls[len(engine.calls)-1]
					if rejected.err == nil || rejected.owedAfter == 0 {
						t.Fatalf("incomplete snapshot supplied an answer without debt: %+v", *rejected)
					}
					engine.leaseMu.Lock()
					engine.omitLeaderMail = true
					engine.leaseMu.Unlock()
					if _, err := engine.invoke(e); err != nil {
						t.Fatal(err)
					}
					unbracketed := engine.calls[len(engine.calls)-1]
					if unbracketed.err != nil || unbracketed.owedAfter != 0 {
						t.Fatalf("removing the leader's omission evidence did not expose the false empty answer: %+v", *unbracketed)
					}
					var answers int
					for _, stored := range w.notes.Stored() {
						if stored.Subject != native.OwnerWakePrefix+markReplayOwner {
							continue
						}
						message, err := native.DecodeLaneMessage(stored.Body)
						if err != nil {
							t.Fatal(err)
						}
						if message.NoneWaits != nil {
							answers++
						}
					}
					if answers != 1 {
						t.Fatalf("unbracketed snapshot stored %d none-waits answers, want one false answer over pre-mark mail", answers)
					}
					return
				}
				if e.Kind == "markStored" {
					if _, err := engine.invoke(e); err != nil {
						t.Fatal(err)
					}
					continue
				}
				var evidence rolelease.MarkEvidence
				if e.Read.Taken {
					evidence, err = fixture.read(e)
					if err != nil {
						t.Fatal(err)
					}
				}
				if _, _, err := markDecision(w, e, evidence, copies); err != nil {
					t.Fatal(err)
				}
			}
			t.Fatal("snapshot scenario never invoked none-waits")
		})
	}
}

type markEngineClock struct{ w *lrWorld }

func (c markEngineClock) Now() time.Time { return c.w.now() }

type markEngineObject struct {
	*leasetest.GenerationObject
	w *lrWorld
}

func (o markEngineObject) Anchor(ctx context.Context, read rolelease.GenerationCopy) (time.Time, error) {
	current, err := o.w.object.Read(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if current.Token != read.Token {
		return time.Time{}, rolelease.ErrObjectConflict
	}
	return o.w.times.at[0], nil
}

type markEngineMailbox struct {
	*leasetest.Mailbox
	w      *lrWorld
	replay *markEngineReplay
}

func (m markEngineMailbox) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	copies, err := m.Copies(ctx, subject, 0, lrMaxCopies)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if len(copies) == 0 {
		return rolelease.MailboxCopy{}, rolelease.ErrNotFound
	}
	return copies[len(copies)-1], nil
}

func (m markEngineMailbox) RecoveryRecord(context.Context) (string, error) {
	return m.w.mailboxRecord, nil
}

func (m markEngineMailbox) Delete(_ context.Context, copy rolelease.MailboxCopy) error {
	return m.Mailbox.Delete(copy.Sequence)
}

func (m markEngineMailbox) Range(context.Context, uint64, ...string) (jsstore.MailboxRange, error) {
	return jsstore.MailboxRange{}, errors.New("the mark corpus makes no move, which alone scans the old lanes")
}

func (m markEngineMailbox) Subjects(context.Context, string) ([]string, error) {
	return nil, errors.New("the mark corpus makes no move, which alone lists the fence subjects")
}

func (m markEngineMailbox) Publish(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
	m.NextStoredAt(m.w.now())
	before, _ := m.Mailbox.Info(ctx)
	ack, err := m.Mailbox.Publish(ctx, p)
	after, _ := m.Mailbox.Info(ctx)
	if m.Mailbox == m.w.mailbox && after.LastSequence > before.LastSequence {
		if stored, readErr := m.Mailbox.Get(ctx, after.LastSequence); readErr == nil {
			m.w.place(stored.Sequence, stored.StoredAt)
			m.w.cut()
		}
	}
	m.replay.observePublish(m.Mailbox, p, after.LastSequence > before.LastSequence, err)
	return ack, err
}

type markEngineStore struct {
	*leasetest.Bucket
	replica int64
	replay  *markEngineReplay
}

func (s markEngineStore) Info(context.Context) (jsstore.BucketInfo, error) {
	return jsstore.BucketInfo{StreamID: s.replay.w.bucketID, LastSequence: s.Bucket.LastSequence()}, nil
}

func (s markEngineStore) Leader(context.Context) (rolelease.LeaderRead, error) {
	return s.replay.w.leaderRead()
}

func (s markEngineStore) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	var entry rolelease.Entry
	var err error
	if s.replica < 0 {
		entry, err = s.Bucket.Get(ctx, key)
	} else {
		s.replay.setLeaseReader(s.replica)
		entry, err = s.replay.leaseReaders[s.replica].Get(ctx, key)
	}
	if call := s.replay.call; call != nil && call.kind == "markMinute" {
		call.storeReads = append(call.storeReads, markStoreRead{key: key, entry: entry, err: err})
	}
	return entry, err
}

func (s markEngineStore) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	if s.replica < 0 {
		return s.Bucket.List(ctx, filters...)
	}
	s.replay.setLeaseReader(s.replica)
	listing, err := s.replay.leaseReaders[s.replica].List(ctx, filters...)
	if call := s.replay.call; call != nil {
		call.listings = append(call.listings, listing)
		if call.kind == "markMinute" {
			call.storeReads = append(call.storeReads, markStoreRead{filters: slices.Clone(filters), listing: listing, err: err})
		}
	}
	return listing, err
}

func (s markEngineStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	before := s.Bucket.LastSequence()
	applied, err := s.Bucket.Apply(ctx, batch)
	s.replay.observeBatch(batch, s.Bucket.LastSequence() > before, err)
	return applied, err
}

type markLeaseView struct {
	kind  string
	store *leasetest.Bucket
}

type markEngineRead struct {
	replica  int64
	recovery bool
	evidence jsstore.MarkEvidence
	err      error
}

type markEngineInvocation struct {
	step       int
	kind       string
	replica    int64
	work       markWork
	reads      []markEngineRead
	orders     []uint64
	listings   []rolelease.Listing
	owedAfter  int64
	err        error
	durable    []markDurable
	storeReads []markStoreRead
	initial    markSnapshot
	control    func(*markEngineInvocation)
}

type markEngineReplay struct {
	t              *testing.T
	w              *lrWorld
	fixture        *markReaderFixture
	engines        [2]*roleservice.Engine
	histories      [2]roleservice.MarksHistory
	leaseViews     map[int64]markLeaseView
	leaseReaders   [2]*jsstore.Bucket
	leaseConn      *nats.Conn
	leaseMu        sync.Mutex
	leaseReader    int64
	leaseFrozen    bool
	omitLeaderMail bool
	calls          []*markEngineInvocation
	call           *markEngineInvocation
	marksReader    int64
	wakeKey        []byte
	answerIDs      map[string]native.RoleNoneWaits
	restoreIDs     map[string]native.RoleWake
	lastWoken      [2]*markExpectedWake
	firstWakeAt    map[string]uint64
	checkedCalls   int
	beforeMinute   func()
	minuteControl  func(*markEngineInvocation)
}

type markExpectedWake struct {
	binding, n, pub int64
	interval        uint64
}

const markLeaseStreamID = "11111111111111111111111111111111"
const markRestoreInterval = 12 * time.Hour

func newMarkEngineReplay(t *testing.T, w *lrWorld, fixture *markReaderFixture) *markEngineReplay {
	t.Helper()
	r := &markEngineReplay{
		t: t, w: w, fixture: fixture, leaseViews: map[int64]markLeaseView{},
		wakeKey:     bytes.Repeat([]byte{0x42}, native.WakeKeyBytes),
		answerIDs:   map[string]native.RoleNoneWaits{},
		restoreIDs:  map[string]native.RoleWake{},
		firstWakeAt: map[string]uint64{},
	}
	r.startLeaseReads()
	mail := markEngineMailbox{Mailbox: w.mailbox, w: w, replay: r}
	notes := markEngineMailbox{Mailbox: w.notes, w: w, replay: r}
	for i := range r.engines {
		store := markEngineStore{Bucket: w.leases, replica: int64(i), replay: r}
		driver := generation.New(markEngineObject{GenerationObject: w.object, w: w}, markEngineStore{Bucket: w.leases, replica: -1, replay: r}, mail, notes, generation.Sources{
			Succession: leasetest.NewBucket(rolelease.SuccessionBucket, nil), Claims: leasetest.NewBucket("envoy_roles", nil), Presence: w.presence,
			Action: func(ctx context.Context, key string, record rolelease.SendRecord, now time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error) {
				return roleservice.ActionEvidence(ctx, notes, key, record, now)
			},
			Unattributed: func(context.Context, string, uint64) {},
		}, markEngineClock{w})
		t.Cleanup(driver.Invalidate)
		started, err := driver.Start(t.Context())
		if err != nil || !started.Serving() {
			t.Fatalf("replica %d generation start: %+v, %v", i, started, err)
		}
		r.engines[i], err = roleservice.New(roleservice.Config{
			Attempt: t.Context(), Generation: driver, Store: store, Mailbox: mail, Notifications: notes,
			Presence: w.presence, Clock: markEngineClock{w}, StoreTimeout: time.Second,
			Legacy: func(context.Context, string) (*rolelease.HolderSnapshot, error) { return nil, nil },
			Budget: func(context.Context, string) (bool, time.Duration, error) { return true, 0, nil },
			Execute: func(context.Context, native.RoleExecuteRequest) error {
				return errors.New("the mark corpus has no legacy execution")
			},
			Wake: func(context.Context, rolelease.SendRecord) (string, []byte, error) {
				return lrWakeTopic, nil, nil
			},
			MarkApplies: r.applicability,
			OwnerMarks: &roleservice.OwnerMarksConfig{
				ReadMark: r.readMark, ReadMarkForRecovery: r.readRecovery,
				ListRecoverySessions: func(context.Context) ([]string, error) {
					return []string{lrSession(markReplaySession)}, nil
				},
				PutRolesFence: func(context.Context) (uint64, error) {
					before := w.leases.LastSequence()
					order := w.leases.Put(rolelease.RolesFenceKey, nil)
					r.observeFence()
					if order <= before {
						return 0, fmt.Errorf("lease fence %d did not follow %d", order, before)
					}
					r.call.orders = append(r.call.orders, order)
					return order, nil
				},
				LeaseStreamID: func(context.Context) (string, error) { return markLeaseStreamID, nil },
				WakeKey:       func(context.Context) ([]byte, error) { return r.wakeKey, nil },
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	r.adoptHistory()
	return r
}

func (r *markEngineReplay) startLeaseReads() {
	_, url := testnats.StartConfig(r.t, "", nil, true)
	conn, err := nats.Connect(url, nats.NoReconnect(), nats.ReconnectBufSize(-1))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(conn.Close)
	r.leaseConn = conn
	for _, request := range []struct {
		subject string
		handle  nats.MsgHandler
	}{
		{"$JS.API.STREAM.INFO.KV_" + rolelease.LeaseBucket, r.leaseInfo},
		{"$JS.API.DIRECT.GET.KV_" + rolelease.LeaseBucket, r.leaseDirect},
		{"$JS.API.STREAM.MSG.GET.KV_" + rolelease.LeaseBucket, r.leaseGet},
	} {
		sub, err := conn.Subscribe(request.subject, request.handle)
		if err != nil {
			r.t.Fatal(err)
		}
		r.t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	for i := range r.leaseReaders {
		conn, err := nats.Connect(url, nats.NoReconnect(), nats.ReconnectBufSize(-1))
		if err != nil {
			r.t.Fatal(err)
		}
		r.t.Cleanup(conn.Close)
		var readerErr error
		r.leaseReaders[i], readerErr = jsstore.NewBucket(r.t.Context(), conn, rolelease.LeaseBucket)
		if readerErr != nil {
			r.t.Fatal(readerErr)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *markEngineReplay) leaseAnswer(request, answer *nats.Msg) {
	answer.Subject = request.Reply
	if err := r.leaseConn.PublishMsg(answer); err != nil {
		r.t.Error(err)
	}
}

func (r *markEngineReplay) setLeaseReader(replica int64) {
	r.leaseMu.Lock()
	r.leaseReader = replica
	r.leaseFrozen = r.call != nil && (r.call.kind == "noneWaits" || r.call.kind == "markMinute")
	r.leaseMu.Unlock()
}

func (r *markEngineReplay) leaseReadStore() (*leasetest.Bucket, uint64) {
	r.leaseMu.Lock()
	defer r.leaseMu.Unlock()
	if view, frozen := r.leaseViews[r.leaseReader]; frozen && r.leaseFrozen {
		if view.kind == "snapshot" {
			return view.store, r.w.leases.LastSequence()
		}
		return view.store, view.store.LastSequence()
	}
	return r.w.leases, r.w.leases.LastSequence()
}

func (r *markEngineReplay) leaseInfo(request *nats.Msg) {
	var input struct {
		Filter string `json:"subjects_filter"`
		Offset int    `json:"offset"`
	}
	if err := json.Unmarshal(request.Data, &input); err != nil {
		r.t.Error(err)
		return
	}
	filter := strings.TrimPrefix(input.Filter, "$KV."+rolelease.LeaseBucket+".")
	var filters []string
	if filter != "" {
		filters = []string{filter}
	}
	store := r.w.leases
	r.leaseMu.Lock()
	view, frozen := r.leaseViews[r.leaseReader]
	if frozen && r.leaseFrozen && view.kind == "deposed" {
		store = view.store
	}
	omitMail := r.omitLeaderMail
	r.leaseMu.Unlock()
	listing, err := store.List(r.t.Context(), filters...)
	if err != nil {
		r.t.Error(err)
		return
	}
	if omitMail {
		listing.Entries = slices.DeleteFunc(listing.Entries, func(entry rolelease.Entry) bool {
			return strings.HasPrefix(entry.Key, "adm.") || strings.HasPrefix(entry.Key, "seq.")
		})
	}
	subjects := make(map[string]uint64, len(listing.Entries))
	for i, entry := range listing.Entries {
		if i >= input.Offset {
			subjects["$KV."+rolelease.LeaseBucket+"."+entry.Key] = 1
		}
	}
	body, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"created": r.w.times.at[0], "total": len(listing.Entries), "offset": input.Offset,
		"config": map[string]any{"name": "KV_" + rolelease.LeaseBucket, "metadata": map[string]string{bus.StreamIDMetadataKey: markLeaseStreamID}},
		"state":  map[string]any{"last_seq": listing.LastSequence, "subjects": subjects},
	})
	if err != nil {
		r.t.Error(err)
		return
	}
	r.leaseAnswer(request, &nats.Msg{Data: body})
}

func (r *markEngineReplay) leaseDirect(request *nats.Msg) {
	var input struct {
		Multi []string `json:"multi_last"`
	}
	if err := json.Unmarshal(request.Data, &input); err != nil {
		r.t.Error(err)
		return
	}
	store, upTo := r.leaseReadStore()
	var entries []rolelease.Entry
	for _, subject := range input.Multi {
		key := strings.TrimPrefix(subject, "$KV."+rolelease.LeaseBucket+".")
		entry, err := store.Get(r.t.Context(), key)
		if errors.Is(err, rolelease.ErrNotFound) {
			continue
		}
		if err != nil {
			r.t.Error(err)
			return
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		r.leaseAnswer(request, &nats.Msg{Header: nats.Header{"Status": {"404"}}})
		return
	}
	slices.SortFunc(entries, func(a, b rolelease.Entry) int { return cmp.Compare(a.Revision, b.Revision) })
	var previous uint64
	for i, entry := range entries {
		header := nats.Header{
			"Nats-Stream": {"KV_" + rolelease.LeaseBucket}, "Nats-Subject": {"$KV." + rolelease.LeaseBucket + "." + entry.Key},
			"Nats-Sequence": {strconv.FormatUint(entry.Revision, 10)}, "Nats-Last-Sequence": {strconv.FormatUint(previous, 10)},
			"Nats-Num-Pending": {strconv.Itoa(len(entries) - i - 1)},
		}
		if entry.Deleted {
			header.Set("KV-Operation", "DEL")
		}
		r.leaseAnswer(request, &nats.Msg{Header: header, Data: entry.Value})
		previous = entry.Revision
	}
	r.leaseAnswer(request, &nats.Msg{Header: nats.Header{
		"Status": {"204"}, "Description": {"EOB"}, "Nats-Num-Pending": {"0"},
		"Nats-Last-Sequence": {strconv.FormatUint(previous, 10)}, "Nats-UpTo-Sequence": {strconv.FormatUint(upTo, 10)},
	}})
}

func (r *markEngineReplay) leaseGet(request *nats.Msg) {
	var input struct {
		Last string `json:"last_by_subj"`
		Seq  uint64 `json:"seq"`
	}
	if err := json.Unmarshal(request.Data, &input); err != nil {
		r.t.Error(err)
		return
	}
	store := r.w.leases
	key := strings.TrimPrefix(input.Last, "$KV."+rolelease.LeaseBucket+".")
	entry, err := store.Get(r.t.Context(), key)
	if input.Last == "" {
		listing, listErr := store.List(r.t.Context())
		err = listErr
		entry = rolelease.Entry{}
		for _, candidate := range listing.Entries {
			if candidate.Revision == input.Seq {
				entry = candidate
			}
		}
		if entry.Key == "" {
			err = rolelease.ErrNotFound
		}
	}
	var body []byte
	if errors.Is(err, rolelease.ErrNotFound) {
		body = []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)
	} else if err != nil {
		r.t.Error(err)
		return
	} else {
		message := map[string]any{
			"subject": "$KV." + rolelease.LeaseBucket + "." + entry.Key, "seq": entry.Revision,
			"data": entry.Value, "time": r.w.times.at[0],
		}
		if entry.Deleted {
			message["hdrs"] = []byte("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n")
		}
		body, err = json.Marshal(map[string]any{"message": message})
		if err != nil {
			r.t.Error(err)
			return
		}
	}
	r.leaseAnswer(request, &nats.Msg{Data: body})
}

func (r *markEngineReplay) applicability(_ context.Context, session, project string) (rolelease.MarkApplicability, error) {
	state := rolelease.ApplicabilityExcluded
	for _, p := range r.w.state().Replicas.Marks.Log.Owner.Projects {
		if lrProject(p) == project && session == lrSession(markReplaySession) {
			state = rolelease.ApplicabilityIncluded
		}
	}
	return rolelease.MarkApplicability{Session: session, Project: project, State: state}, nil
}

func (r *markEngineReplay) adoptHistory() {
	if !r.w.state().Replicas.Marks.Log.Present {
		return
	}
	info := r.fixture.marksInfo()
	for i, engine := range r.engines {
		r.histories[i] = engine.AdoptMarksHistory(r.fixture.marksID, info.Created)
	}
}

func (r *markEngineReplay) applyInput(e markEvent) {
	switch e.Kind {
	case "markView":
		store := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		store.Restore(r.w.leases.Cut())
		r.leaseMu.Lock()
		r.leaseViews[e.Replica] = markLeaseView{kind: e.Result, store: store}
		r.leaseMu.Unlock()
	case "markCatchUp":
		r.leaseMu.Lock()
		delete(r.leaseViews, e.Replica)
		r.leaseMu.Unlock()
	case "markRepairRestore", "markReadable":
		r.adoptHistory()
	}
}

func (r *markEngineReplay) readMark(ctx context.Context, sid string, options jsstore.MarkReadOptions) (jsstore.MarkEvidence, error) {
	r.fixture.mu.Lock()
	r.fixture.active = r.marksReader
	r.fixture.mu.Unlock()
	evidence, err := r.fixture.readers[r.marksReader].Read(ctx, sid, options)
	r.call.reads = append(r.call.reads, markEngineRead{replica: r.marksReader, evidence: evidence, err: err})
	return evidence, err
}

func (r *markEngineReplay) readRecovery(ctx context.Context, sid string, observed native.MarkPosition) (jsstore.MarkEvidence, error) {
	evidence, err := r.fixture.readers[r.marksReader].ReadForWakeRecovery(ctx, sid, observed)
	r.call.reads = append(r.call.reads, markEngineRead{replica: r.marksReader, recovery: true, evidence: evidence, err: err})
	return evidence, err
}

func markLeaseReplica(before markState, e markEvent) int64 {
	if e.Kind == "noneWaits" && before.Corpus == "markread" && before.Scenario <= 3 && before.Phase == 7 {
		return 1
	}
	return e.Replica
}

func (r *markEngineReplay) invoke(e markEvent) (string, error) {
	replica := markLeaseReplica(r.w.before().Replicas.Marks, e)
	r.marksReader = replica
	if e.Kind == "noneWaits" {
		r.marksReader = 0
	}
	owner := r.w.state().Replicas.Marks.Log.Owner
	kind, pub := "wake", e.Pub
	if e.Kind == "noneWaits" {
		kind, pub = "answer", 0
	}
	call := &markEngineInvocation{
		step: r.w.k, kind: e.Kind, replica: replica,
		work: markWork{Kind: kind, Pub: pub, Binding: owner.Binding, N: owner.N},
	}
	r.call = call
	if e.Kind == "markMinute" {
		call.initial = r.snapshot()
		call.control = r.minuteControl
	}
	defer func() {
		call.owedAfter = r.engines[replica].MarkDecisionsOwed()
		r.calls = append(r.calls, call)
		r.call = nil
	}()
	var observed native.MarkPosition
	if r.w.state().Replicas.Marks.Log.Present {
		msg, err := r.fixture.last(markSessionKey(native.MarkRecordKeyPrefix))
		if err != nil {
			return "", err
		}
		if msg != nil {
			observed = native.MarkPosition{StreamID: r.fixture.marksID, Seq: msg.Sequence}
		}
	}
	switch e.Kind {
	case "markStored":
		scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{lrProject("a"), lrProject("b")}}
		caller := roleservice.Caller{
			Outer: native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: lrSender, ContextID: lrContext(lrSender)},
			Effective: native.VerifiedDelegatedCaller{
				Kind: native.RoleCallerSession, Identity: lrCaller().Identity, Session: lrSender, Scope: scope,
			},
		}
		answer, err := r.engines[replica].HandleSend(r.t.Context(), caller, native.RoleSendRequest{
			PublicationID: lrPub(e.Pub), Role: lrRoleName, Project: lrProject(e.Project),
			Envelope: []byte(lrEnvelope), DeliveryMode: "ordinary", Authority: native.RoleRequestAuthority{Scope: &scope},
		})
		call.err = err
		if err != nil {
			return "", err
		}
		return answer.Outcome, nil
	case "noneWaits":
		call.err = r.engines[replica].ReconcileNoneWaits(r.t.Context(), lrSession(markReplaySession), r.histories[replica], observed)
	case "markLearn":
		call.err = r.engines[replica].ReconcileMarkLearned(r.t.Context(), lrSession(markReplaySession), r.histories[replica], observed)
	case "markMinute":
		if r.beforeMinute != nil {
			r.beforeMinute()
		}
		call.err = r.engines[replica].Pass(r.t.Context())
	default:
		return "", fmt.Errorf("no Engine owner operation %q", e.Kind)
	}
	if r.t.Context().Err() != nil {
		return "", r.t.Context().Err()
	}
	return "", nil
}

func (r *markEngineReplay) compare(e markEvent) error {
	if err := r.compareCalls(e); err != nil {
		return err
	}
	if err := r.compareWork(); err != nil {
		return err
	}
	if e.Kind == "markMinute" {
		if err := r.compareMinute(r.calls[len(r.calls)-1]); err != nil {
			return err
		}
	}
	return r.compareMessages()
}

func (r *markEngineReplay) compareCalls(e markEvent) error {
	for _, call := range r.calls[r.checkedCalls:] {
		for _, read := range call.reads {
			if read.err != nil {
				continue
			}
			origin := read.evidence.Origin
			if origin.UpTo < origin.Minimum || !read.recovery && (origin.Fence == 0 || origin.UpTo < origin.Fence) {
				return fmt.Errorf("replica %d accepted mark evidence below its physical fence: %+v", read.replica, origin)
			}
		}
		if e.Read.Taken {
			if len(call.reads) == 0 {
				return fmt.Errorf("%s made no real mark read", e.Kind)
			}
			read := call.reads[0]
			state := "unknown"
			if read.err == nil {
				switch {
				case read.evidence.Record != nil && read.evidence.Record.Ended != nil:
					state = "ended"
				case read.evidence.Record != nil:
					state = "standing"
				case read.evidence.Absent:
					state = "absent"
				}
			}
			if state != e.Read.State {
				return fmt.Errorf("%s replica %d read mark %s, model %s", e.Kind, read.replica, state, e.Read.State)
			}
			if rec := read.evidence.Record; rec != nil {
				var projects []string
				for _, project := range e.Read.Record.Projects {
					projects = append(projects, lrProject(project))
				}
				slices.Sort(projects)
				if rec.N != uint64(e.Read.Record.N) || rec.BindingGeneration != uint64(e.Read.Record.Binding) || !slices.Equal(rec.Visibility().Projects, projects) {
					return fmt.Errorf("%s accepted another mark binding, N or scope: %+v, model %+v", e.Kind, *rec, e.Read.Record)
				}
			}
		}
		if call.err != nil && call.owedAfter == 0 && call.kind != "markMinute" {
			return fmt.Errorf("%s replica %d failed without retaining its decision: %v", call.kind, call.replica, call.err)
		}
		if call.kind == "noneWaits" && !slices.Contains(r.w.before().Replicas.Marks.Settled, call.work) && slices.Contains(r.w.state().Replicas.Marks.Settled, call.work) && call.owedAfter != 0 {
			return fmt.Errorf("replica %d still owes settled invocation %+v: %d", call.replica, call.work, call.owedAfter)
		}
		if call.kind == "noneWaits" && e.Result == "none" {
			if call.err != nil || len(call.orders) != 1 || len(call.listings) < 2 {
				return fmt.Errorf("none-waits answer lacks its own fence and complete reads: %+v", *call)
			}
			order := call.orders[0]
			for _, listing := range call.listings {
				if listing.LastSequence < order {
					return fmt.Errorf("none-waits lease listing %d is below physical order %d", listing.LastSequence, order)
				}
				for _, entry := range listing.Entries {
					if entry.UpTo < order {
						return fmt.Errorf("none-waits entry %s is below physical order %d", entry.Key, order)
					}
				}
			}
			answer := native.RoleNoneWaits{Session: lrSession(markReplaySession), N: uint64(call.work.N), Order: order}
			id, err := native.RoleNoneWaitsMsgID(r.wakeKey, answer.Session, native.OwnerWakePrefix+markReplayOwner, answer.N, answer.Order, markLeaseStreamID)
			if err != nil {
				return err
			}
			r.answerIDs[id] = answer
		}
		if err := r.expectRestoreWake(call, e); err != nil {
			return err
		}
	}
	r.checkedCalls = len(r.calls)
	return nil
}

func markRestoreIndex(at time.Time) uint64 {
	return uint64(max(int64(0), at.Unix()) / int64(markRestoreInterval/time.Second))
}

func (r *markEngineReplay) expectRestoreWake(call *markEngineInvocation, e markEvent) error {
	after := r.w.state().Replicas.Marks
	var readState string
	var readMark suspendMark
	accepted := true
	switch call.kind {
	case "markStored", "markLearn":
		readState, readMark = e.Read.State, e.Read.Record
	case "noneWaits":
		readState, readMark = e.Read.State, e.Read.Record
		accepted = r.w.before().Replicas.Marks.Views[call.replica].Kind == "leader"
	case "markMinute":
		if e.Result != "readable" {
			return nil
		}
		readState, readMark = after.Log.Record.State, after.Log.Record
	default:
		return nil
	}
	if readState == "unknown" || !accepted {
		return nil
	}
	if readState != "standing" {
		r.lastWoken[call.replica] = nil
		return nil
	}
	var oldestPub int64
	var oldestAt time.Time
	var oldestSeq uint64
	if r.w.state().Lease.Holder == markReplaySession {
		for pub, mail := range after.Mail {
			progress := r.w.state().Lease.Projects[mail.Project]
			if mail.Stage != "stored" || mail.Seq <= max(progress.Handled, progress.Floor) || !slices.Contains(readMark.Projects, mail.Project) {
				continue
			}
			copy, err := r.w.mailbox.Get(r.w.ctx, uint64(mail.Seq))
			if err != nil {
				return err
			}
			if oldestPub == 0 || copy.StoredAt.Before(oldestAt) || copy.StoredAt.Equal(oldestAt) && copy.Sequence < oldestSeq {
				oldestPub, oldestAt, oldestSeq = pub, copy.StoredAt, copy.Sequence
			}
		}
	}
	if oldestPub == 0 {
		r.lastWoken[call.replica] = nil
		return nil
	}
	interval := markRestoreIndex(r.w.now())
	prior := r.lastWoken[call.replica]
	if prior != nil && prior.binding == readMark.Binding && prior.n == readMark.N && prior.pub == oldestPub {
		if interval > prior.interval {
			id, err := native.RoleRestoreWakeMsgID(r.wakeKey, lrSession(markReplaySession), native.OwnerWakePrefix+markReplayOwner, uint64(readMark.N), interval)
			if err != nil {
				return err
			}
			r.restoreIDs[id] = native.RoleWake{Session: lrSession(markReplaySession), OldestWaitingAt: oldestAt}
			prior.interval = interval
		}
		return nil
	}
	record, err := r.w.findRecord(oldestPub)
	if err != nil {
		return err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return err
	}
	wakeID, err := native.RoleWakeMsgID(r.wakeKey, lrSession(markReplaySession), native.OwnerWakePrefix+markReplayOwner, uint64(readMark.N), digest.String())
	if err != nil {
		return err
	}
	if first, seen := r.firstWakeAt[wakeID]; seen {
		interval = min(interval, first)
	} else {
		r.firstWakeAt[wakeID] = interval
	}
	r.lastWoken[call.replica] = &markExpectedWake{binding: readMark.Binding, n: readMark.N, pub: oldestPub, interval: interval}
	return nil
}

func (r *markEngineReplay) compareWork() error {
	before, after := r.w.before().Replicas.Marks, r.w.state().Replicas.Marks
	for _, work := range after.Withheld {
		if slices.Contains(before.Withheld, work) {
			continue
		}
		var invocation *markEngineInvocation
		for _, call := range r.calls {
			if call.step == r.w.k && call.work == work {
				invocation = call
			}
		}
		if invocation == nil {
			return fmt.Errorf("withheld model work %+v has no actual Engine invocation", work)
		}
		if !slices.Contains(after.Settled, work) && invocation.owedAfter == 0 {
			return fmt.Errorf("replica %d dropped model work %+v at its invocation", invocation.replica, work)
		}
	}
	for _, work := range after.Settled {
		if work.Kind != "answer" || slices.Contains(before.Settled, work) || after.Last.Kind != "markMinute" {
			continue
		}
		for _, call := range r.calls {
			if call.kind != "noneWaits" || call.work != work || call.owedAfter == 0 {
				continue
			}
			if call.replica != after.Last.Replica {
				continue
			}
			minute := r.calls[len(r.calls)-1]
			if minute.owedAfter != 0 {
				return fmt.Errorf("replica %d still owes work after model answer settlement %+v: %d", call.replica, work, minute.owedAfter)
			}
			if after.Log.Record.State != "standing" || after.Log.Record.Binding != work.Binding || after.Log.Record.N != work.N {
				continue
			}
			waiting := false
			for _, mail := range after.Mail {
				progress := r.w.state().Lease.Projects[mail.Project]
				if r.w.state().Lease.Holder == markReplaySession && mail.Stage == "stored" && mail.Seq > max(progress.Handled, progress.Floor) && slices.Contains(after.Log.Record.Projects, mail.Project) {
					waiting = true
				}
			}
			if waiting {
				continue
			}
			if minute.err != nil || len(minute.orders) != 1 {
				return fmt.Errorf("model minute gave answer %+v without a successful fresh-fenced invocation: %+v", work, *minute)
			}
			answer := native.RoleNoneWaits{Session: lrSession(markReplaySession), N: uint64(work.N), Order: minute.orders[0]}
			id, err := native.RoleNoneWaitsMsgID(r.wakeKey, answer.Session, native.OwnerWakePrefix+markReplayOwner, answer.N, answer.Order, markLeaseStreamID)
			if err != nil {
				return err
			}
			r.answerIDs[id] = answer
		}
	}
	return nil
}

func (r *markEngineReplay) compareMessages() error {
	return r.compareMessagesThrough(true)
}

func (r *markEngineReplay) compareMessagesThrough(complete bool) error {
	expected := make(map[string]native.LaneMessage, len(r.answerIDs)+len(r.restoreIDs)+len(r.w.state().Replicas.Marks.Wakes))
	for id, answer := range r.answerIDs {
		copy := answer
		expected[id] = native.LaneMessage{NoneWaits: &copy}
	}
	for id, wake := range r.restoreIDs {
		copy := wake
		expected[id] = native.LaneMessage{Wake: &copy}
	}
	for _, wake := range r.w.state().Replicas.Marks.Wakes {
		digest := lrDigest(wake.Pub)
		mail := r.w.state().Replicas.Marks.Mail[wake.Pub]
		copy, err := r.w.mailbox.Get(r.w.ctx, uint64(mail.Seq))
		if err != nil {
			return err
		}
		id, err := native.RoleWakeMsgID(r.wakeKey, lrSession(markReplaySession), native.OwnerWakePrefix+markReplayOwner, uint64(wake.N), digest)
		if err != nil {
			return err
		}
		if _, collision := expected[id]; collision {
			return fmt.Errorf("model wake binding %d N %d pub %d reuses another logical owner identity %s", wake.Binding, wake.N, wake.Pub, id)
		}
		expected[id] = native.LaneMessage{Wake: &native.RoleWake{Session: lrSession(markReplaySession), OldestWaitingAt: copy.StoredAt}}
	}
	seen := map[string]bool{}
	for _, stored := range r.w.notes.Stored() {
		if !strings.HasPrefix(stored.Subject, native.OwnerWakePrefix) {
			continue
		}
		if stored.Subject != native.OwnerWakePrefix+markReplayOwner {
			return fmt.Errorf("owner message escaped its mark's lane: %s", stored.Subject)
		}
		message, err := native.DecodeLaneMessage(stored.Body)
		if err != nil {
			return err
		}
		want, found := expected[stored.MsgID]
		if !found || seen[stored.MsgID] {
			return fmt.Errorf("extra owner message %s at physical sequence %d: %+v", stored.MsgID, stored.Sequence, message)
		}
		seen[stored.MsgID] = true
		switch {
		case want.Wake != nil:
			if message.Wake == nil || message.NoneWaits != nil || message.Wake.Session != want.Wake.Session || !message.Wake.OldestWaitingAt.Equal(want.Wake.OldestWaitingAt) {
				return fmt.Errorf("owner wake %s is %+v, want %+v", stored.MsgID, message, want)
			}
		case want.NoneWaits != nil:
			if message.NoneWaits == nil || message.Wake != nil || *message.NoneWaits != *want.NoneWaits {
				return fmt.Errorf("none-waits message %s is %+v, want %+v", stored.MsgID, message, want)
			}
		}
	}
	for id := range expected {
		_, answer := r.answerIDs[id]
		_, restore := r.restoreIDs[id]
		if !seen[id] && (complete || !answer && !restore) {
			return fmt.Errorf("missing stored owner message %s: %+v", id, expected[id])
		}
	}
	return nil
}

func replayMarkTrace(t *testing.T, states []decodedState) {
	t.Helper()
	if err := replayMarkTraceObserved(t, states, nil); err != nil {
		t.Fatal(err)
	}
}

func replayMarkTraceObserved(t *testing.T, states []decodedState, configure func(*markEngineReplay)) error {
	t.Helper()
	fixture := newMarkReaderFixture(t)
	w, err := newLRWorld(states, lrReal())
	if err != nil {
		return err
	}
	ageMarkSteps(w)
	copies := map[int64]rolelease.StoredCopy{}
	engine := newMarkEngineReplay(t, w, fixture)
	if configure != nil {
		configure(engine)
	}
	for w.k = 1; w.k < len(states); w.k++ {
		state := w.state()
		e := state.Replicas.Marks.Last
		if broken := checkMarkBaseline(state.modelState); broken != "" {
			return fmt.Errorf("state %d (%s): %s", state.index, e.Kind, broken)
		}
		fixture.applyLog(w.before().Replicas.Marks, state.Replicas.Marks)
		engine.applyInput(e)
		var evidence rolelease.MarkEvidence
		if e.Read.Taken && e.Kind != "markStored" && e.Kind != "noneWaits" && e.Kind != "markLearn" {
			if evidence, err = fixture.read(e); err != nil {
				return fmt.Errorf("state %d (%s): %w", state.index, e.Kind, err)
			}
		}
		var result string
		var decided bool
		switch e.Kind {
		case "markStored", "noneWaits", "markLearn", "markMinute":
			result, err = engine.invoke(e)
			decided = e.Kind == "markStored"
		default:
			result, decided, err = markDecision(w, e, evidence, copies)
		}
		if err != nil {
			return fmt.Errorf("state %d (%s): %w", state.index, e.Kind, err)
		}
		if decided && result != e.Result {
			return fmt.Errorf("state %d (%s): the code answered %s, the model %s", state.index, e.Kind, result, e.Result)
		}
		if err := engine.compare(e); err != nil {
			return fmt.Errorf("state %d (%s): %w", state.index, e.Kind, err)
		}
		if err := compareMarkWorld(w); err != nil {
			return fmt.Errorf("state %d (%s): %w", state.index, e.Kind, err)
		}
	}
	return nil
}

var (
	markStoreSteps = []string{
		"markApply", "markRewrite", "markEnd", "markAbsent", "markWriteback", "markView", "markCatchUp", "markFull", "markCause",
		"markRepairDelete", "markRepairRestore", "markReadable", "markRead", "markPresence", "markIdle",
	}
)

func ageMarkSteps(w *lrWorld) {
	least := func(k int, from time.Time, age time.Duration) {
		late := from.Add(age).Sub(w.times.at[k])
		for j := k; late > 0 && j < len(w.times.at); j++ {
			w.times.at[j] = w.times.at[j].Add(late)
		}
	}
	copied := map[int64]int{}
	for k := 1; k < len(w.states); k++ {
		switch e := w.states[k].Replicas.Marks.Last; {
		case e.Kind == "markHandBack" || e.Kind == "markClaim" && e.Who == e.Holder && e.RequestedProcess != e.Process:
			least(k, w.times.at[0], rolelease.LiveWindow)
		case e.Kind == "markCopy":
			copied[e.Pub] = k
		case e.Kind == "markExpire":
			least(k, w.times.at[copied[e.Pub]], rolelease.ExpiryWindow)
		}
	}
}

func compareMarkWorld(w *lrWorld) error {
	if err := w.compare(); err != nil {
		return err
	}
	for pub, mail := range w.state().Replicas.Marks.Mail {
		if slices.Contains(w.state().Bucket.Purged, pub) {
			continue
		}
		record, err := w.findRecord(pub)
		if err != nil {
			return err
		}
		stored := record.State == rolelease.SendStored || record.State == rolelease.SendSettled
		if stored != (mail.Stage == "stored") || stored != (record.Copy != nil) {
			return fmt.Errorf("the record of message %d is %s with the copy %+v, the model's message %s", pub, record.State, record.Copy, mail.Stage)
		}
	}
	return nil
}

func markDecision(w *lrWorld, e markEvent, evidence rolelease.MarkEvidence, copies map[int64]rolelease.StoredCopy) (result string, decided bool, err error) {
	presence := markPresenceRead{now: w.now(), age: e.Presence}
	switch e.Kind {
	case "markClaim":
		result, err = markClaimDecision(w, e, evidence, presence)
	case "markReap":
		var d rolelease.ReapDecision
		if d, err = rolelease.DecideReap(w.ctx, w.read(), presence, evidence, w.now()); err != nil {
			return "", true, err
		}
		result = string(d.Outcome)
		if d.Outcome == rolelease.ReapReaped {
			result = "released"
		}
		err = w.apply(d.Write)
	case "markGone":
		var a *rolelease.Active
		if a, err = w.active(); err != nil || a.Holder == nil {
			return "vacant", true, err
		}
		var state rolelease.HolderState
		state, err = rolelease.HolderStateOf(w.ctx, *a.Holder, presence, evidence, w.now())
		result = string(state)
	case "markRelease":
		result, err = w.releaseStep(w.state().Outcome)
	case "markHandBack":
		result, err = w.handBackStep(w.state().Outcome)
	case "markAdmit":
		result = "admitted"
		var lookup rolelease.SendLookup
		lookup, err = w.lookUp(e.Pub, []string{lrProject(e.Project)})
		if err == nil {
			_, _, err = w.send(e.Pub, lrProject(e.Project), lookup, w.now())
		}
	case "markCopy":
		result = "copied"
		copies[e.Pub], err = markCopyDecision(w, e)
	case "markIndex":
		result = "indexed"
		err = markIndexDecision(w, e, copies[e.Pub])
	case "markHandle":
		o := w.state().Outcome
		var d rolelease.ReceiptDecision
		d, err = w.settleReceipt(w.receiptRequest(o.Who, o.Pair, o.Seq), rolelease.DecideReceipt, rolelease.PrefixScan{}, lrReceiptPages)
		result = lrReceiptResult(d)
	case "markExpire":
		result, err = markExpiryDecision(w, e)
	default:
		if !slices.Contains(markStoreSteps, e.Kind) {
			return "", false, fmt.Errorf("the replay has no step %q", e.Kind)
		}
		return "", false, nil
	}
	return result, true, err
}

func markClaimDecision(w *lrWorld, e markEvent, evidence rolelease.MarkEvidence, presence rolelease.Presence) (string, error) {
	req := w.claimRequest(e.Who)
	req.ClientInstanceID, req.Mode = lrProcess(e.RequestedProcess), rolelease.ClaimMode(e.Mode)
	if e.Who == e.Holder {
		req.Context = lrContext(e.Who + e.RequestedProcess)
		if e.Process == e.RequestedProcess {
			a, err := w.active()
			if err != nil {
				return "", err
			}
			req.Context = a.Holder.LivePushContext
		}
	}
	d, err := rolelease.DecideClaim(w.ctx, w.read(), req, presence, evidence, w.now(), false)
	if err != nil {
		return "", err
	}
	if err := w.apply(d.Write); err != nil {
		return "", err
	}
	if d.Outcome == rolelease.ClaimGranted && d.Write != nil {
		w.facts.held[w.gen] = lrHeld{push: req.Context, at: w.now()}
	}
	return string(d.Outcome), nil
}

func markCopyDecision(w *lrWorld, e markEvent) (rolelease.StoredCopy, error) {
	record, err := w.findRecord(e.Pub)
	if err != nil {
		return rolelease.StoredCopy{}, err
	}
	p, err := rolelease.SendCopy(record, w.streamID(), w.lastOn(w.mailbox, lrSubject(lrProject(e.Project))))
	if err != nil {
		return rolelease.StoredCopy{}, err
	}
	w.mailbox.NextStoredAt(w.now())
	published, err := w.mailbox.Publish(w.ctx, p)
	if err != nil {
		return rolelease.StoredCopy{}, err
	}
	stored, err := w.mailbox.Get(w.ctx, published.Sequence)
	if err != nil {
		return rolelease.StoredCopy{}, err
	}
	w.place(published.Sequence, stored.StoredAt)
	w.cut()
	return rolelease.VerifyRoleCopy(record, published, stored)
}

func markIndexDecision(w *lrWorld, e markEvent, copy rolelease.StoredCopy) error {
	record, err := w.findRecord(e.Pub)
	if err != nil {
		return err
	}
	index, err := rolelease.IndexWrite(w.records[e.Pub], record, copy)
	if err != nil {
		return err
	}
	return w.apply(&index)
}

func markExpiryDecision(w *lrWorld, e markEvent) (string, error) {
	d, refused, err := w.decideExpiry(w.state().Outcome)
	if err != nil || refused != "" {
		return refused, err
	}
	return "expired", w.apply(d.Write)
}

func TestMarkEvidenceOfAnotherSessionOrFenceTakesNoRole(t *testing.T) {
	t.Parallel()
	held := rolelease.Lease{Generation: 1, Role: lrRole, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 1, Count: 1}, Side: rolelease.SideRoleService,
		Holder: &rolelease.Holder{
			Session: lrSession("s1"), ClientInstanceID: lrProcess("p1"), LivePushContext: lrContext("s1"), ClaimedAt: rolelease.RecordTime(lrBase.Add(-2 * time.Hour)),
		},
		Projects: map[string]rolelease.ProjectState{},
	}}
	key, err := held.Key()
	if err != nil {
		t.Fatal(err)
	}
	value, err := rolelease.EncodeLease(held)
	if err != nil {
		t.Fatal(err)
	}
	read := rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: value, Revision: 1}}
	claim := rolelease.ClaimRequest{
		Session: lrSession("s2"), ClientInstanceID: lrProcess("p1"), Context: lrContext("s2"), Projects: []string{lrProject("a")},
		Mode: rolelease.ClaimSoft, Coordinator: true,
	}
	for name, evidence := range map[string]rolelease.MarkEvidence{
		"another session's ended mark":     {Session: lrSession("s2"), State: rolelease.MarkEnded, Basis: rolelease.MarkDecisionFence},
		"an absence behind a cached fence": {Session: lrSession("s1"), State: rolelease.MarkAbsentConfirmed, Basis: rolelease.MarkFenced},
	} {
		d, err := rolelease.DecideClaim(t.Context(), read, claim, markPresenceRead{now: lrBase, age: "missing"}, evidence, lrBase, false)
		if err != nil {
			t.Fatal(err)
		}
		if d.Outcome != rolelease.ClaimUnavailable || d.Write != nil {
			t.Errorf("on %s, a soft claim answered %s with the write %v, want unavailable with none", name, d.Outcome, d.Write)
		}
	}
}

type markSnapshot struct {
	leases   leasetest.BucketCut
	mailbox  leasetest.MailboxCut
	notes    leasetest.MailboxCut
	object   rolelease.GenerationCopy
	mailInfo rolelease.MailboxInfo
	noteInfo rolelease.MailboxInfo
	facts    lrFacts
}

type markDurable struct {
	batch   *rolelease.Batch
	publish *rolelease.Publish
	fence   bool
	landed  bool
	err     error
	state   markSnapshot
}

type markStoreRead struct {
	key     string
	entry   rolelease.Entry
	filters []string
	listing rolelease.Listing
	err     error
}

func (r *markEngineReplay) snapshot() markSnapshot {
	object, err := r.w.object.Read(r.w.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	mailInfo, err := r.w.mailbox.Info(r.w.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	noteInfo, err := r.w.notes.Info(r.w.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return markSnapshot{
		leases: r.w.leases.Cut(), mailbox: r.w.mailbox.Cut(), notes: r.w.notes.Cut(), object: object,
		mailInfo: mailInfo, noteInfo: noteInfo, facts: r.w.facts.clone(),
	}
}

func (r *markEngineReplay) observeBatch(batch rolelease.Batch, landed bool, err error) {
	if r.call == nil || r.call.kind != "markMinute" {
		return
	}
	batch.Kinds, batch.Ops = slices.Clone(batch.Kinds), slices.Clone(batch.Ops)
	r.call.durable = append(r.call.durable, markDurable{batch: &batch, landed: landed, err: err, state: r.snapshot()})
}

func (r *markEngineReplay) observePublish(mailbox *leasetest.Mailbox, publish rolelease.Publish, landed bool, err error) {
	if r.call == nil || r.call.kind != "markMinute" {
		return
	}
	if mailbox != r.w.mailbox && mailbox != r.w.notes {
		r.t.Fatal("minute observer received an unknown mailbox")
	}
	publish.Headers, publish.Body = slices.Clone(publish.Headers), slices.Clone(publish.Body)
	r.call.durable = append(r.call.durable, markDurable{publish: &publish, landed: landed, err: err, state: r.snapshot()})
}

func (r *markEngineReplay) observeFence() {
	if r.call != nil && r.call.kind == "markMinute" {
		r.call.durable = append(r.call.durable, markDurable{fence: true, landed: true, state: r.snapshot()})
	}
}

func (r *markEngineReplay) snapshotWorld(snapshot markSnapshot, expected modelState) *lrWorld {
	view := *r.w
	view.states = slices.Clone(r.w.states)
	view.states[view.k].modelState = expected
	view.facts = snapshot.facts.clone()
	view.placed = maps.Clone(r.w.placed)
	view.leases = leasetest.NewBucket(rolelease.LeaseBucket, nil)
	view.leases.Restore(snapshot.leases)
	view.mailbox = leasetest.NewMailbox(native.MailboxStream, snapshot.mailInfo.StreamID, nil)
	view.mailbox.Restore(snapshot.mailbox, snapshot.mailInfo.StreamID)
	view.notes = leasetest.NewMailbox(bus.Stream, snapshot.noteInfo.StreamID, nil)
	view.notes.Restore(snapshot.notes, snapshot.noteInfo.StreamID)
	return &view
}

func (r *markEngineReplay) comparePassStarts(call *markEngineInvocation) error {
	var listed *markStoreRead
	var position int
	wantFilter := fmt.Sprintf("adm.%d.*", r.w.gen)
	for i := range call.storeReads {
		read := &call.storeReads[i]
		if slices.Equal(read.filters, []string{wantFilter}) {
			listed, position = read, i
		}
	}
	if listed == nil {
		return errors.New("minute pass made no initial admission listing")
	}
	if listed.err != nil {
		if call.err == nil || !errors.Is(call.err, listed.err) {
			return fmt.Errorf("minute pass lost its initial admission listing error: %v", listed.err)
		}
		for _, op := range call.durable {
			if op.batch != nil || op.publish != nil && !strings.HasPrefix(op.publish.Subject, native.OwnerWakePrefix) {
				return errors.New("minute pass continued admission work after its initial listing failed")
			}
		}
		return nil
	}
	before := r.w.before()
	leader := before.Replicas.Marks.Views[call.replica].Kind == "leader"
	seen := map[int64]bool{}
	for _, entry := range listed.listing.Entries {
		if entry.Deleted {
			continue
		}
		position++
		if position >= len(call.storeReads) {
			return fmt.Errorf("minute pass has no start read for listed admission %s", entry.Key)
		}
		start := call.storeReads[position]
		if start.key != entry.Key || start.err != nil {
			return fmt.Errorf("minute pass start read for %s is %+v", entry.Key, start)
		}
		admitted, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
		if err != nil || admitted.Send == nil {
			return fmt.Errorf("minute pass listed a non-SEND admission %s: %v", entry.Key, err)
		}
		begun, err := rolelease.DecodeAdmissionRecord(start.key, start.entry.Value)
		if err != nil || begun.Send == nil {
			return fmt.Errorf("minute pass start read has no SEND at %s: %v", start.key, err)
		}
		pub := r.w.modelPub(admitted.Send.PublicationID)
		seen[pub] = true
		if !leader {
			continue
		}
		mail, known := before.Replicas.Marks.Mail[pub]
		record, held := before.Bucket.Records[pub]
		if !known || !held {
			return fmt.Errorf("minute listing includes unrepresented admission %s", entry.Key)
		}
		if begun.Send.WakePending != mail.WakePending {
			return fmt.Errorf("minute start wake pending for %s is %t, model %t", entry.Key, begun.Send.WakePending, mail.WakePending)
		}
		open := begun.Send.State == rolelease.SendAccepting || begun.Send.State == rolelease.SendUncertain
		if open != (mail.Stage != "stored") {
			return fmt.Errorf("minute start open for %s is %t, model stage %s", entry.Key, open, mail.Stage)
		}
		if record.Ended {
			at, known := r.w.facts.answered[pub]
			if !known || at.IsZero() {
				return fmt.Errorf("minute listed settled admission %s has no first-answer time", entry.Key)
			}
			elapsed := !r.w.now().Before(at.Add(rolelease.AnswerWindow))
			if elapsed != mail.AnswerEnded {
				return fmt.Errorf("minute first-answer retention for %s at %s, first answer %s: elapsed %t, model %t", entry.Key, r.w.now(), at, elapsed, mail.AnswerEnded)
			}
		}
	}
	if leader {
		for pub := range before.Bucket.Records {
			if !seen[pub] {
				return fmt.Errorf("minute initial listing omitted model admission %s", lrPub(pub))
			}
		}
	}
	return nil
}

func (op markDurable) step() (string, error) {
	if op.fence {
		return "", nil
	}
	if p := op.publish; p != nil {
		switch p.Kind {
		case rolelease.WriteExpiryMarker, rolelease.WriteLossMarker, rolelease.WriteDeadLetter:
			return "storeMarker", nil
		case rolelease.WriteSenderNotice:
			return "storeNotice", nil
		case rolelease.WriteRoleWake:
			if !strings.HasPrefix(p.Subject, native.OwnerWakePrefix) {
				return "", fmt.Errorf("minute pass published an unrepresented ordinary SEND wake %s", p.MsgID)
			}
			return "", nil
		default:
			return "", fmt.Errorf("minute pass published unrepresented operation %s on %s", p.Kind, p.Subject)
		}
	}
	if batch := op.batch; batch != nil {
		if slices.Contains(batch.Kinds, rolelease.WritePendingSlot) || slices.Contains(batch.Kinds, rolelease.WriteRefusalClear) {
			if len(batch.Ops) != 2 {
				return "", fmt.Errorf("minute slot clear has %d operations, want one atomic lease/admission pair", len(batch.Ops))
			}
			return "clearSlot", nil
		}
		if slices.Equal(batch.Kinds, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}) {
			return "purgeAdmission", nil
		}
		if slices.Equal(batch.Kinds, []rolelease.WriteKind{rolelease.WriteIndexKey}) && !op.landed {
			return "", nil
		}
		if !op.landed && errors.Is(op.err, rolelease.ErrConditionFailed) {
			return "", nil
		}
		return "", fmt.Errorf("minute pass applied unrepresented batch %+v", *batch)
	}
	return "", errors.New("minute observer recorded no operation")
}

func (r *markEngineReplay) compareMinute(call *markEngineInvocation) error {
	if call.control != nil {
		call.control(call)
	}
	if err := r.comparePassStarts(call); err != nil {
		return err
	}
	witness := r.w.state().Replicas.Marks.Witness
	if len(witness) == 0 || witness[0].Step != "passStart" {
		return errors.New("minute pass has no full-state starting witness")
	}
	expected := witness[0].state(r.w.state().modelState)
	if err := r.snapshotWorld(call.initial, expected).compare(); err != nil {
		return fmt.Errorf("minute starting state: %w", err)
	}
	next := 1
	previous := call.initial
	for i, op := range call.durable {
		step, err := op.step()
		if err != nil {
			return fmt.Errorf("minute durable operation %d: %w", i, err)
		}
		if op.publish != nil && strings.HasPrefix(op.publish.Subject, native.OwnerWakePrefix) && next < len(witness) && witness[next].Step == "ownerWake" {
			added := witness[next].Wakes
			for _, wake := range added {
				if slices.Contains(expected.Replicas.Marks.Wakes, wake) {
					continue
				}
				id, err := native.RoleWakeMsgID(r.wakeKey, lrSession(markReplaySession), native.OwnerWakePrefix+markReplayOwner, uint64(wake.N), lrDigest(wake.Pub))
				if err != nil {
					return err
				}
				if id == op.publish.MsgID {
					step = "ownerWake"
				}
			}
		}
		if op.landed && step != "" {
			if next >= len(witness) || witness[next].Step != step {
				return fmt.Errorf("minute durable operation %d is %s, next model witness %d of %d", i, step, next, len(witness))
			}
			expected = witness[next].state(r.w.state().modelState)
			next++
		}
		view := r.snapshotWorld(op.state, expected)
		if err := view.compare(); err != nil {
			return fmt.Errorf("minute durable operation %d (%s), witness %d: %w", i, step, next-1, err)
		}
		if err := r.compareMinuteOwner(op.state, expected); err != nil {
			return fmt.Errorf("minute durable operation %d (%s): %w", i, step, err)
		}
		if !op.landed && !reflect.DeepEqual(previous, op.state) {
			return fmt.Errorf("minute operation %d reported no landed write but changed durable state", i)
		}
		if op.state.object.Token != call.initial.object.Token || !reflect.DeepEqual(op.state.object.Body, call.initial.object.Body) {
			return fmt.Errorf("minute operation %d changed the generation object", i)
		}
		previous = op.state
	}
	if next != len(witness) {
		return fmt.Errorf("minute pass omitted model durable witness %d (%s) of %d", next, witness[next].Step, len(witness))
	}
	final := witness[len(witness)-1].state(r.w.state().modelState)
	end := r.w.state().modelState
	if !reflect.DeepEqual(final.Lease, end.Lease) || !reflect.DeepEqual(final.Bucket, end.Bucket) ||
		!reflect.DeepEqual(final.Mailbox, end.Mailbox) || !reflect.DeepEqual(final.World, end.World) ||
		!reflect.DeepEqual(final.Ledger, end.Ledger) || !reflect.DeepEqual(final.Forward, end.Forward) {
		return errors.New("minute final witness differs from the outer full-world endpoint")
	}
	return nil
}

func (r *markEngineReplay) compareMinuteOwner(snapshot markSnapshot, expected modelState) error {
	observer := &markEngineReplay{
		w:          r.snapshotWorld(snapshot, expected),
		wakeKey:    r.wakeKey,
		answerIDs:  r.answerIDs,
		restoreIDs: r.restoreIDs,
	}
	return observer.compareMessagesThrough(false)
}

func TestMinuteWitnessObservesLostAnswersAndRejectsMissingBoundaries(t *testing.T) {
	states := markTraces(t, "markread")[14][0]
	t.Run("landed marker despite lost answer", func(t *testing.T) {
		armed := false
		err := replayMarkTraceObserved(t, states, func(r *markEngineReplay) {
			r.beforeMinute = func() {
				if !armed && r.w.before().Lease.Projects["a"].Slot.Kind != "" {
					armed = true
					r.w.mailbox.LoseNextAnswer()
				}
			}
		})
		if err != nil || !armed {
			t.Fatalf("lost marker answer armed %t: %v", armed, err)
		}
	})
	t.Run("omitted marker snapshot", func(t *testing.T) {
		removed := false
		err := replayMarkTraceObserved(t, states, func(r *markEngineReplay) {
			r.minuteControl = func(call *markEngineInvocation) {
				if removed {
					return
				}
				for i, op := range call.durable {
					if op.publish != nil && op.publish.Kind == rolelease.WriteExpiryMarker && op.landed {
						call.durable = slices.Delete(call.durable, i, i+1)
						removed = true
						return
					}
				}
			}
		})
		if !removed || err == nil || !strings.Contains(err.Error(), "next model witness") {
			t.Fatalf("omitted marker snapshot removed %t: %v", removed, err)
		}
		t.Log(err)
	})
	t.Run("clear before sender notice snapshot", func(t *testing.T) {
		reordered := false
		err := replayMarkTraceObserved(t, states, func(r *markEngineReplay) {
			r.minuteControl = func(call *markEngineInvocation) {
				if reordered {
					return
				}
				for i := 1; i < len(call.durable); i++ {
					prior, current := call.durable[i-1], call.durable[i]
					if prior.publish != nil && prior.publish.Kind == rolelease.WriteSenderNotice && current.batch != nil && slices.Contains(current.batch.Kinds, rolelease.WritePendingSlot) {
						call.durable[i-1], call.durable[i] = current, prior
						reordered = true
						return
					}
				}
			}
		})
		if !reordered || err == nil || !strings.Contains(err.Error(), "next model witness") {
			t.Fatalf("clear reordered %t: %v", reordered, err)
		}
		t.Log(err)
	})
	t.Run("intermediate generation changes and returns", func(t *testing.T) {
		for _, state := range states {
			witness := state.Replicas.Marks.Witness
			if len(witness) < 3 {
				continue
			}
			changed := state.modelState
			changed.Replicas.Marks.Witness = slices.Clone(witness)
			changed.Replicas.Marks.Witness[1].World.Object.Generation++
			broken := checkMarkBaseline(changed)
			if !strings.Contains(broken, "generation") {
				t.Fatalf("intermediate generation change with unchanged endpoints was not rejected: %q", broken)
			}
			return
		}
		t.Fatal("scenario had no intermediate durable witness")
	})
}
