package roleepoch_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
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
}

func replayMarkTrace(t *testing.T, states []decodedState) {
	t.Helper()
	fixture := newMarkReaderFixture(t)
	w, err := newLRWorld(states, lrReal())
	if err != nil {
		t.Fatal(err)
	}
	ageMarkSteps(w)
	copies := map[int64]rolelease.StoredCopy{}
	owners := map[string]int{}
	for w.k = 1; w.k < len(states); w.k++ {
		state := w.state()
		e := state.Replicas.Marks.Last
		fixture.applyLog(w.before().Replicas.Marks, state.Replicas.Marks)
		var evidence rolelease.MarkEvidence
		if e.Read.Taken {
			if evidence, err = fixture.read(e); err != nil {
				t.Fatalf("state %d (%s): %v", state.index, e.Kind, err)
			}
		}
		result, decided, err := markDecision(w, e, evidence, copies)
		if err != nil {
			t.Fatalf("state %d (%s): %v", state.index, e.Kind, err)
		}
		switch {
		case decided && result != e.Result:
			t.Fatalf("state %d (%s): the code answered %s, the model %s", state.index, e.Kind, result, e.Result)
		case slices.Contains(markOwnerSteps, e.Kind):
			owners[e.Kind]++
		}
		if err := compareMarkWorld(w); err != nil {
			t.Fatalf("state %d (%s): %v", state.index, e.Kind, err)
		}
	}
	t.Logf("no code decides the owner's steps, which the trace holds %v times", owners)
}

var (
	markOwnerSteps = []string{"noneWaits", "markLearn", "markMinute"}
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
		_, _, err = w.send(e.Pub, lrProject(e.Project), w.now())
	case "markCopy":
		result = "copied"
		copies[e.Pub], err = markCopyDecision(w, e)
	case "markIndex":
		result = "indexed"
		err = markIndexDecision(w, e, copies[e.Pub])
	case "markStored":
		result, err = markStoredDecision(w, e, copies[e.Pub])
	case "markHandle":
		o := w.state().Outcome
		var d rolelease.ReceiptDecision
		d, err = w.settleReceipt(w.receiptRequest(o.Who, o.Pair, o.Seq), rolelease.DecideReceipt, rolelease.PrefixScan{}, lrReceiptPages)
		result = lrReceiptResult(d)
	case "markExpire":
		result, err = markExpiryDecision(w, e)
	default:
		if !slices.Contains(markOwnerSteps, e.Kind) && !slices.Contains(markStoreSteps, e.Kind) {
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
	return string(d.Outcome), w.apply(d.Write)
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

func markStoredDecision(w *lrWorld, e markEvent, copy rolelease.StoredCopy) (string, error) {
	key := w.records[e.Pub]
	record, read, err := w.admission(key)
	if err != nil {
		return "", err
	}
	wantIndex, err := rolelease.IndexWrite(key, record, copy)
	if err != nil {
		return "", err
	}
	index, err := w.leases.Get(w.ctx, wantIndex.Ops[0].Key)
	if err != nil {
		return "", err
	}
	_, batch, err := rolelease.MarkStored(key, read, copy, index, fmt.Sprintf("%032x", copy.Sequence+0x7000))
	if err != nil {
		return "", err
	}
	if err := w.apply(&batch); err != nil {
		return "", err
	}
	return w.answerSend(key, lrProject(e.Project), w.now())
}

func markExpiryDecision(w *lrWorld, e markEvent) (string, error) {
	copy, err := w.mailbox.Get(w.ctx, uint64(w.state().Outcome.Seq))
	if err != nil {
		return "", err
	}
	record, err := w.findRecord(e.Pub)
	if err != nil {
		return "", err
	}
	d, err := rolelease.DecideExpiry(w.read(), copy, record, w.now())
	if err != nil {
		return "", err
	}
	if d.Outcome != rolelease.ExpiryDecided {
		return string(d.Outcome), nil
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
