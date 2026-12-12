package envoyload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/store"
)

// censusWorld is a fake of the listeners' observation control, their processes and scrapes, and
// the stream, census bucket and census durable the harness reads and changes. Its census counts
// as a listener's does in outline: while some listener runs and none is held at
// census-before-fetch, it classifies every sequence up to the stream's last, a missing one adding
// one to U, and commits a new nonce; a lost record with a surviving census durable starts again at
// the durable's floor, its baseline and its frontier both (docs/architecture.md, "A new baseline
// and a lost record"), with one reset, and a record lost with its durable starts at the
// stream's first sequence with none. calls is every change, in order.
type censusWorld struct {
	t     *testing.T
	clock *eventTestClock

	mu       sync.Mutex
	calls    []string
	stored   map[uint64]bool
	last     uint64
	bucket   *time.Time
	consumer bool
	fresh    bool // the census durable was made anew since the record was lost
	ackFloor uint64
	record   *censusWorldRecord
	revision uint64
	running  []string
	resets   map[string]int
	holds    map[string]string
	rows     map[string]store.Interest
	topics   map[string][]string
	private  PrivateStreamConfig
	nonces   int
	// created is the stream's creation; subjects each stored sequence's subject; recipients the
	// holder's session recipients by family, its envoy_stream_message_recipients count and sum;
	// counted each process generation's envoy_stream_messages_stored_total by family; objects
	// each raw read the case stored, by its name.
	created    time.Time
	subjects   map[uint64]string
	recipients map[string]RecipientTotals
	counted    map[string]map[string]float64
	objects    map[string][]byte

	// knobs
	publishTakes     time.Duration // each publish advances the clock this much
	moveFirstAtStart bool          // a restart removes the stream's first message: an unintended retention change
	staleRowHash     string        // the session whose cached row hash never matches what the harness stored
	knownReadmits    string        // the excluded session a known-session record keeps
	profileReset     bool          // the profile resets the census record
	failReads        []error       // the next reads of a removed sequence fail with these, in order
	recreateStream   bool          // a restart makes the stream anew
	topicOnly        bool          // the census counts every session whose stored row's topics match
}

type censusWorldRecord struct {
	baseline  uint64
	writtenAt time.Time
	frontier  uint64
	awaited   []uint64
	uncounted uint64
	nonce     string
}

func newCensusWorld(t *testing.T, clock *eventTestClock, listeners ...string) *censusWorld {
	w := &censusWorld{t: t, clock: clock, stored: map[uint64]bool{}, consumer: true, resets: map[string]int{},
		holds: map[string]string{}, rows: map[string]store.Interest{}, topics: map[string][]string{},
		private: PrivateStreamConfig{Name: "ENVOY_EXCEPTIONS_TEST", Subjects: []string{"notifications.envoy.exceptions.test"}, Retention: "limits", Storage: "file"}}
	w.running = append(w.running, listeners...)
	created := clock.Now().Add(-time.Hour)
	w.bucket, w.created, w.subjects, w.recipients = &created, created.Add(-time.Hour), map[uint64]string{}, map[string]RecipientTotals{}
	w.counted, w.objects = map[string]map[string]float64{}, map[string][]byte{}
	// A completed segment: ten messages, the fourth removed before the census read it.
	for range 10 {
		w.last++
		w.stored[w.last] = true
	}
	delete(w.stored, 4)
	w.record = &censusWorldRecord{baseline: 1, writtenAt: created.Add(time.Second), frontier: 10, awaited: []uint64{}, uncounted: 1, nonce: w.nonce()}
	w.ackFloor, w.revision = 10, 5
	return w
}

func (w *censusWorld) nonce() string {
	w.nonces++
	return fmt.Sprintf("%026s", strings.Repeat("A", 25)+string(rune('A'+w.nonces%26)))
}

func (w *censusWorld) call(format string, args ...any) {
	w.calls = append(w.calls, fmt.Sprintf(format, args...))
}

func (w *censusWorld) first() uint64 {
	for s := uint64(1); s <= w.last; s++ {
		if w.stored[s] {
			return s
		}
	}
	return w.last + 1
}

// advance runs the census as far as it can now.
func (w *censusWorld) advance() {
	if len(w.running) == 0 || len(w.holds) > 0 {
		return
	}
	now := w.clock.Now()
	if w.bucket == nil {
		w.bucket = new(now)
	}
	if !w.consumer {
		return
	}
	changed := false
	if w.record == nil {
		if w.fresh {
			first := w.first()
			w.record = &censusWorldRecord{baseline: first, writtenAt: now, frontier: first - 1, awaited: []uint64{}}
		} else {
			w.record = &censusWorldRecord{baseline: w.ackFloor, writtenAt: now, frontier: w.ackFloor, awaited: []uint64{}}
			w.resets[w.running[0]]++
		}
		w.fresh, changed = false, true
	}
	if w.record.frontier < w.last {
		for s := w.record.frontier + 1; s <= w.last; s++ {
			if !w.stored[s] {
				w.record.uncounted++
				continue
			}
			family := bus.SubjectFamily(w.subjects[s])
			t := w.recipients[family]
			t.Count, t.Sum = t.Count+1, t.Sum+w.recipientsOf(w.subjects[s])
			w.recipients[family] = t
			if w.counted[w.running[0]] == nil {
				w.counted[w.running[0]] = map[string]float64{}
			}
			w.counted[w.running[0]][family]++
		}
		w.record.frontier, w.ackFloor, changed = w.last, w.last, true
	}
	if changed {
		w.revision++
		w.record.nonce = w.nonce()
	}
}

// recipientsOf is the session recipients the world's census counts of a message on subject: each
// session that registered subject as a topic, and with topicOnly each whose stored row's topics
// match it too.
func (w *censusWorld) recipientsOf(subject string) float64 {
	n := 0.0
	for session, topics := range w.topics {
		match := slices.Contains(topics, subject)
		if !match && w.topicOnly {
			match = slices.ContainsFunc(w.rows[session].Topics, func(topic string) bool {
				return matchAPISubjectTokens(strings.Split(topic, "."), strings.Split(subject, "."))
			})
		}
		if match {
			n++
		}
	}
	return n
}

func (w *censusWorld) isRunning(instance string) bool { return slices.Contains(w.running, instance) }

// Control.

func (w *censusWorld) Arm(_ context.Context, instance, barrier string, selector listenertest.Selector) (listenertest.Hold, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if barrier != listenertest.BarrierCensusBeforeFetch || selector != (listenertest.Selector{}) || !w.isRunning(instance) {
		return listenertest.Hold{}, fmt.Errorf("unexpected arm of %s at %s for %+v", instance, barrier, selector)
	}
	id := "hold-" + instance
	w.holds[instance] = id
	return listenertest.Hold{ID: id, Barrier: barrier}, nil
}

func (w *censusWorld) Release(_ context.Context, instance, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holds[instance] != id {
		return fmt.Errorf("%s holds no %s", instance, id)
	}
	delete(w.holds, instance)
	return nil
}

func (w *censusWorld) Seq(context.Context, string) (uint64, error) { return 1, nil }

func (w *censusWorld) Await(ctx context.Context, instance string, _ uint64, match func(listenertest.Event) bool) (listenertest.Event, error) {
	w.mu.Lock()
	holder := len(w.running) > 0 && w.running[0] == instance
	event := listenertest.Event{Seq: 2, Kind: listenertest.EventReached, Barrier: listenertest.BarrierCensusBeforeFetch, Hold: w.holds[instance]}
	w.mu.Unlock()
	if holder && match(event) {
		return event, nil
	}
	<-ctx.Done()
	return listenertest.Event{}, ctx.Err()
}

func (w *censusWorld) Events(context.Context, string, uint64) ([]listenertest.Event, error) {
	return nil, nil
}

func (w *censusWorld) CensusRecord(_ context.Context, instance string) (listenertest.CensusRecord, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	if w.record == nil || w.bucket == nil {
		return listenertest.CensusRecord{Served: true}, nil
	}
	return listenertest.CensusRecord{Served: true, Epoch: 1, Bucket: new(*w.bucket), Record: &listenertest.CensusFrontier{
		Revision: w.revision, Nonce: w.record.nonce, Stream: "stream-a", BaselineSequence: w.record.baseline,
		BaselineWrittenAt: w.record.writtenAt, Frontier: w.record.frontier, Awaited: w.record.awaited, Uncounted: w.record.uncounted,
	}}, nil
}

func (w *censusWorld) RecipientRowObserved(_ context.Context, instance, sessionID, subject string) (listenertest.RecipientRow, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	row, ok := w.rows[sessionID]
	if !ok || !w.isRunning(instance) {
		return listenertest.RecipientRow{SessionID: sessionID, Subject: subject}, nil
	}
	value, err := json.Marshal(row)
	if err != nil {
		return listenertest.RecipientRow{}, err
	}
	sum := sha256.Sum256(value)
	report := listenertest.RecipientRow{SessionID: sessionID, Subject: subject, Row: &row, RowSHA256: hex.EncodeToString(sum[:]), Known: true, KnownTopics: w.topics[sessionID]}
	if sessionID == w.staleRowHash {
		report.RowSHA256 = strings.Repeat("0", 64)
	}
	literal := slices.Contains(w.topics[sessionID], subject)
	report.RowKeeps, report.KnownKeeps, report.Counted = new(literal), new(literal || sessionID == w.knownReadmits), new(literal)
	if literal {
		report.Filter = []string{subject}
	}
	return report, nil
}

// Processes.

func (w *censusWorld) StartReplacement(_ context.Context, old ReplicaProcess, instance string) (ReplicaProcess, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("start %s", instance)
	w.running = append(w.running, instance)
	if !w.consumer {
		w.consumer, w.fresh, w.ackFloor = true, true, 0
	}
	if w.moveFirstAtStart {
		delete(w.stored, w.first())
	}
	if w.recreateStream {
		w.created = w.clock.Now()
	}
	return ReplicaProcess{MachineID: old.MachineID, InstanceID: instance}, nil
}

func (w *censusWorld) WaitReady(context.Context, ReplicaProcess) error { return nil }

func (w *censusWorld) SIGKILL(_ context.Context, p ReplicaProcess) error {
	return fmt.Errorf("unexpected SIGKILL of %s", p.InstanceID)
}

func (w *censusWorld) SIGTERM(_ context.Context, p ReplicaProcess) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("sigterm %s", p.InstanceID)
	w.running = slices.DeleteFunc(w.running, func(i string) bool { return i == p.InstanceID })
	delete(w.holds, p.InstanceID)
	return nil
}

func (w *censusWorld) Wait(_ context.Context, p ReplicaProcess) (ReplicaWaitResult, error) {
	return ReplicaWaitResult{InstanceID: p.InstanceID, Signal: "SIGTERM", StdoutEOF: true, StderrEOF: true}, nil
}

func (w *censusWorld) AssignedSessions(context.Context, ReplicaProcess) ([]string, error) {
	return nil, nil
}

// Scrapes and registrations.

func (w *censusWorld) Scrape(_ context.Context, instance string) (CensusScrape, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	if !w.isRunning(instance) {
		return CensusScrape{}, fmt.Errorf("%s is not running", instance)
	}
	now := w.clock.Now()
	o := CensusObservation{InstanceID: instance, Kind: CensusNormal, ScrapeStartedAt: now, ScrapeCompletedAt: new(now),
		Uncounted: absentSample(), BaselineSequence: absentSample(), BaselineTimestamp: absentSample()}
	if w.record != nil {
		o.Uncounted = presentSample(float64(w.record.uncounted))
		o.BaselineSequence = presentSample(float64(w.record.baseline))
		o.BaselineTimestamp = presentSample(float64(w.record.writtenAt.UnixNano()) / 1e9)
	}
	totals, counted := map[string]RecipientTotals{}, map[string]float64{}
	for _, family := range bus.SubjectFamilies() {
		totals[family], counted[family] = RecipientTotals{}, w.counted[instance][family]
		if instance == w.running[0] {
			totals[family] = w.recipients[family]
		}
	}
	return CensusScrape{Observation: o, Resets: presentSample(float64(w.resets[instance])), Stored: counted, SessionRecipients: totals}, nil
}

func (w *censusWorld) Register(_ context.Context, instance string, r CaseRegistration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("register %s at %s", r.SessionID, instance)
	if !r.SelfSubscribed {
		return errors.New("a fixture registered without its own inbox")
	}
	w.topics[r.SessionID] = slices.Clone(r.Topics)
	w.rows[r.SessionID] = store.Interest{SessionID: r.SessionID, MachineID: "m0", Topics: slices.Clone(r.Topics), UpdatedAt: w.clock.Now().UnixMilli()}
	return nil
}

func (w *censusWorld) Profile(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for range 5 {
		w.last++
		w.stored[w.last] = true
	}
	if w.profileReset {
		w.record = nil
	}
	return nil
}

// Stream, bucket and durable.

func (w *censusWorld) Publish(_ context.Context, subject string, _ []byte) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("publish %s", subject)
	w.last++
	w.stored[w.last] = true
	w.subjects[w.last] = subject
	_ = w.clock.Sleep(context.Background(), w.publishTakes)
	return w.last, nil
}

func (w *censusWorld) DeleteMessage(_ context.Context, seq uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("delete_message %d", seq)
	if !w.stored[seq] {
		return fmt.Errorf("no message %d", seq)
	}
	delete(w.stored, seq)
	return nil
}

func (w *censusWorld) PurgeBelow(_ context.Context, seq uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("purge_prefix %d", seq)
	for s := range w.stored {
		if s < seq {
			delete(w.stored, s)
		}
	}
	return nil
}

func (w *censusWorld) Bounds(context.Context) (StreamBounds, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := StreamBounds{ReadAt: w.clock.Now(), FirstSeq: w.first(), LastSeq: w.last, Created: w.created}
	b.Raw = fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_info_response","created":%q,"state":{"first_seq":%d,"last_seq":%d}}`,
		w.created.Format(time.RFC3339Nano), b.FirstSeq, b.LastSeq)
	return b, nil
}

func (w *censusWorld) HasMessage(_ context.Context, seq uint64) (bool, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.failReads) > 0 {
		err := w.failReads[0]
		w.failReads = w.failReads[1:]
		return false, nil, err
	}
	if w.stored[seq] {
		return true, fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","message":{"seq":%d}}`, seq), nil
	}
	return false, []byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`), nil
}

// StoreObject keeps data as the object name and answers its reference.
func (w *censusWorld) StoreObject(_ context.Context, name string, data []byte) (ObjectRef, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, taken := w.objects[name]; taken {
		return ObjectRef{}, fmt.Errorf("the object %s is written twice", name)
	}
	w.objects[name] = slices.Clone(data)
	return ObjectRef{Object: name, Bytes: uint64(len(data)), SHA256: sha256Hex(data), ObjectGeneration: "1"}, nil
}

func (w *censusWorld) CensusConsumer(context.Context) (CensusPin, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	pin := CensusPin{ReadAt: w.clock.Now(), Found: w.consumer, AckFloorStream: w.ackFloor}
	if len(w.running) > 0 {
		pin.PinnedClient = "pin-" + w.running[0]
	}
	return pin, nil
}

func (w *censusWorld) DeleteCensusBucket(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("delete_census_bucket")
	w.bucket, w.record = nil, nil
	return nil
}

func (w *censusWorld) DeleteCensusConsumer(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("delete_census_consumer")
	w.consumer = false
	return nil
}

func (w *censusWorld) ReadCommitted(context.Context) (CensusCommitted, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	if w.bucket == nil || w.record == nil {
		return CensusCommitted{}, ErrNoCensusRecord
	}
	r := w.record
	raw := fmt.Appendf(nil, `{"version":1,"key":"census/frontier","stream":"stream-a","nonce":%q,"baseline_sequence":%d,"baseline_written_at":%q,"frontier":%d,"awaited":[],"uncounted":%d}`,
		r.nonce, r.baseline, r.writtenAt.Format(time.RFC3339Nano), r.frontier, r.uncounted)
	return CensusCommitted{ReadAt: w.clock.Now(), StreamIdentity: "stream-a", BucketIncarnation: *w.bucket, BaselineSequence: r.baseline,
		BaselineWrittenAt: r.writtenAt, Frontier: r.frontier, Awaited: slices.Clone(r.awaited), CommittedUncounted: r.uncounted,
		CommitRevision: w.revision, Nonce: r.nonce, Raw: raw}, nil
}

func (w *censusWorld) InterestRow(_ context.Context, sessionID string) (store.Interest, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	row, ok := w.rows[sessionID]
	return row, ok, nil
}

func (w *censusWorld) PutInterestRow(_ context.Context, row store.Interest) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("put_interest_row %s", row.SessionID)
	w.rows[row.SessionID] = row
	return json.Marshal(row)
}

func (w *censusWorld) PrivateStream(context.Context) (PrivateStreamConfig, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.private
	c.Subjects = slices.Clone(c.Subjects)
	return c, nil
}

func (w *censusWorld) AddPrivateSubject(_ context.Context, subject string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("add_private_subject %s", subject)
	w.private.Subjects = append(w.private.Subjects, subject)
	return nil
}

// censusCaseRun is a run of the case on the world, its two listeners l0 and l1 restarted as
// l0.g1 and l1.g1, its producers stopped a minute before.
func censusCaseRun(world *censusWorld, name string) *CensusCaseRun {
	return &CensusCaseRun{
		Case:      name,
		Listeners: []ReplicaProcess{{MachineID: "m0", InstanceID: "l0"}, {MachineID: "m1", InstanceID: "l1"}},
		NextInstance: func(old ReplicaProcess) string {
			return strings.TrimSuffix(old.InstanceID, ".g1") + ".g1"
		},
		Control: world, Stream: world, Processes: world, Scrape: world.Scrape, Register: world.Register, Profile: world.Profile,
		Subject: "notifications.census.case", ControllerLane: "notifications.legion.pub.controller",
		PinnedTTL: 30 * time.Second, Bound: 30 * time.Second, Build: CensusTagged, StoreObject: world.StoreObject,
		ProducersStopped: world.clock.Now().Add(-time.Minute), Now: world.clock.Now, Sleep: world.clock.Sleep,
	}
}

// TestCensusReaderCasesKeepTheirScopedMutations holds the census reader cases' setups (H10B,
// C0, C1, C3, C4 and C5) on fakes of the listeners' control and the stream: each case makes the
// changes its row names and no other, only once the profile's producers have stopped; its holds
// end within the pin's TTL; an unintended change of the stream's first sequence across a restart
// fails it; its committed records, observations, pins, removals and identities are kept
// explicitly; and C1's readiness, read from both tagged listeners, comes before its publishes.
func TestCensusReaderCasesKeepTheirScopedMutations(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	run := func(t *testing.T, name string, knobs func(*censusWorld, *CensusCaseRun)) (CensusCaseRecord, *censusWorld) {
		t.Helper()
		clock := &eventTestClock{at: t0}
		world := newCensusWorld(t, clock, "l0", "l1")
		r := censusCaseRun(world, name)
		if knobs != nil {
			knobs(world, r)
		}
		return r.Run(context.Background()), world
	}
	requirePass := func(t *testing.T, rec CensusCaseRecord) {
		t.Helper()
		if rec.Verdict != VerdictPass || len(rec.Problems) != 0 {
			t.Fatalf("%s: verdict %s, problems %v", rec.Case, rec.Verdict, rec.Problems)
		}
	}
	// requireMutations requires each change rec's record names, in order, to be want's.
	requireMutations := func(t *testing.T, rec CensusCaseRecord, want ...[]string) {
		t.Helper()
		var got []string
		for _, s := range rec.Steps {
			if s.Mutation {
				got = append(got, s.Op)
			}
		}
		if w := slices.Concat(want...); !slices.Equal(got, w) {
			t.Fatalf("%s's changes are\n%v\nwant\n%v", rec.Case, got, w)
		}
	}
	repeat := func(op string, n int) []string { return slices.Repeat([]string{op}, n) }

	t.Run("C0 makes no change and keeps the census stable across the profile", func(t *testing.T) {
		t.Parallel()
		rec, world := run(t, CensusCaseStableProfile, func(_ *censusWorld, r *CensusCaseRun) { r.Build, r.ProducersStopped = CensusNormal, time.Time{} })
		requirePass(t, rec)
		requireMutations(t, rec)
		if len(world.calls) != 0 || len(rec.Committed) != 2 || len(rec.Observations) != 2 {
			t.Fatalf("calls %v, committed %d, observations %d; want none, and the record and both listeners read before and after", world.calls, len(rec.Committed), len(rec.Observations))
		}
	})

	t.Run("C0 with a reset during the profile is incomplete, never an allowance", func(t *testing.T) {
		t.Parallel()
		rec, _ := run(t, CensusCaseStableProfile, func(w *censusWorld, r *CensusCaseRun) { r.Build, w.profileReset = CensusNormal, true })
		if rec.Verdict != VerdictIncomplete || !slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, "reset") || strings.Contains(p, "baseline") }) {
			t.Fatalf("verdict %s, problems %v; want incomplete naming the reset", rec.Verdict, rec.Problems)
		}
	})

	t.Run("C1 registers, seeds the old rows, adds the exception subject, proves readiness on both listeners, declares, then publishes", func(t *testing.T) {
		t.Parallel()
		rec, world := run(t, CensusCaseStoredRowEligibility, nil)
		requirePass(t, rec)
		fixtures := C1Fixtures("notifications.legion.pub.controller")
		var excluded int
		for _, f := range fixtures {
			if len(f.RowTopics) > 0 {
				excluded++
			}
		}
		requireMutations(t, rec, repeat(MutationRegister, len(fixtures)), repeat(MutationPutInterestRow, excluded),
			[]string{MutationAddSubject}, repeat(MutationPublish, 3))
		e := rec.Eligibility
		if e == nil || len(e.Readiness) != 2*len(fixtures) || len(e.Declared) != len(fixtures) || len(e.Published) != 3 {
			t.Fatalf("eligibility %+v, want each fixture ready on both listeners, declared and its subject published", e)
		}
		lastReady := e.Readiness[len(e.Readiness)-1].At
		if e.DeclaredAt.Before(lastReady) || e.Published[0].At.Before(e.DeclaredAt) {
			t.Fatalf("declared at %s, last readiness %s, first publish %s; want readiness, then the declaration, then the publishes", e.DeclaredAt, lastReady, e.Published[0].At)
		}
		for _, f := range fixtures {
			if len(f.RowTopics) > 0 && e.SeededSHA256[f.SessionID] == "" {
				t.Fatalf("%s's seeded row has no hash", f.SessionID)
			}
			if topics := world.topics[f.SessionID]; len(topics) != 1 || topics[0] != f.RegisterTopic {
				t.Fatalf("%s registered %v, want only its own inbox and %s", f.SessionID, topics, f.RegisterTopic)
			}
		}
		if !slices.Contains(world.private.Subjects, "notifications.envoy.exceptions.foo.bar") {
			t.Fatalf("the private stream's subjects %v lack the exception subject", world.private.Subjects)
		}
		// Each published message's session recipients, as the census observed them once its count
		// covered the message: the literal positive control alone of the team subject and of the
		// exception subject, none of the controller lane; the deltas are read after the declaration.
		sums := map[string]float64{eligibilityTeamSubject: 1, "notifications.legion.pub.controller": 0, eligibilityExceptionSubject: 1}
		if len(e.Messages) != len(e.Published) || e.FirstMetricReadAt == nil || e.FirstMetricReadAt.Before(e.DeclaredAt) || e.FirstMetricReadAt.After(e.Published[0].At) {
			t.Fatalf("messages %+v, first metric read %v; want one observation of each publish, read after the declaration at %s", e.Messages, e.FirstMetricReadAt, e.DeclaredAt)
		}
		for i, m := range e.Messages {
			p := e.Published[i]
			if m.Subject != p.Subject || m.StreamSeq != p.StreamSeq || m.Family != bus.SubjectFamily(p.Subject) || m.CountDelta == nil || *m.CountDelta != 1 ||
				m.SumDelta == nil || *m.SumDelta != sums[p.Subject] {
				t.Fatalf("the message on %s is %+v (count %s, sum %s), want one observation of %v session recipients in its family", p.Subject, m, ptrString(m.CountDelta), ptrString(m.SumDelta), sums[p.Subject])
			}
		}
	})

	t.Run("C1 on a census that counts a topic match keeps the excluded rows in its deltas", func(t *testing.T) {
		t.Parallel()
		rec, _ := run(t, CensusCaseStoredRowEligibility, func(w *censusWorld, _ *CensusCaseRun) { w.topicOnly = true })
		requirePass(t, rec)
		i := slices.IndexFunc(rec.Eligibility.Messages, func(m EligibilityMessage) bool { return m.Subject == eligibilityTeamSubject })
		if i < 0 || rec.Eligibility.Messages[i].SumDelta == nil || *rec.Eligibility.Messages[i].SumDelta != 3 {
			t.Fatalf("the team message is %+v, want the two excluded rows and the positive control counted", rec.Eligibility.Messages)
		}
	})

	t.Run("C3 records each removal read that proved nothing, with its answer, and still proves the removal", func(t *testing.T) {
		t.Parallel()
		rec, _ := run(t, CensusCaseRecordOnlyLoss, func(w *censusWorld, _ *CensusCaseRun) {
			w.failReads = []error{context.DeadlineExceeded, nats.ErrPermissionViolation, errors.New("nats: connection closed")}
		})
		requirePass(t, rec)
		first := rec.Identities["first_batch"]
		want := []string{RemovalAnswerTimeout, RemovalAnswerDenied, RemovalAnswerError}
		if len(rec.FailedReads) != len(want) {
			t.Fatalf("failed reads %+v, want the timeout, the denial and the error", rec.FailedReads)
		}
		for i, f := range rec.FailedReads {
			if f.Seq != first[1] || f.Answer != want[i] || f.Error == "" || f.ReadAt.IsZero() {
				t.Fatalf("failed read %d is %+v, want %s of %d", i, f, want[i], first[1])
			}
		}
		if len(rec.Removals) == 0 || rec.Removals[0].Seq != first[1] || rec.Removals[0].ProvedAt.Before(rec.FailedReads[2].ReadAt) {
			t.Fatalf("removals %+v, want %d proved after its failed reads", rec.Removals, first[1])
		}
	})

	t.Run("C3 starts each generation's resets where it begins following it", func(t *testing.T) {
		t.Parallel()
		rec, _ := run(t, CensusCaseRecordOnlyLoss, nil)
		requirePass(t, rec)
		want := []CensusResetStart{{InstanceID: "l0"}, {InstanceID: "l1"}, {InstanceID: "l0.g1", Started: true}, {InstanceID: "l1.g1", Started: true}}
		if len(rec.ResetStarts) != len(want) {
			t.Fatalf("reset starts %+v, want l0 and l1 read at the case's start and l0.g1 and l1.g1 at 0 where the case started them", rec.ResetStarts)
		}
		for i, s := range rec.ResetStarts {
			if s.InstanceID != want[i].InstanceID || s.Started != want[i].Started || !s.Value.equals(0) || s.At.IsZero() {
				t.Fatalf("reset start %d is %+v, want %s at 0, started by the case %t", i, s, want[i].InstanceID, want[i].Started)
			}
		}
	})

	t.Run("each stream read keeps the stream's creation time, and a stream made anew across a restart fails the row", func(t *testing.T) {
		t.Parallel()
		rec, world := run(t, CensusCaseSameSequenceNewTime, func(w *censusWorld, _ *CensusCaseRun) { w.publishTakes = 0 })
		requirePass(t, rec)
		if len(rec.Bounds) == 0 || slices.ContainsFunc(rec.Bounds, func(b StreamBounds) bool { return b.Created.IsZero() || !b.Created.Equal(world.created) }) {
			t.Fatalf("bounds %+v, want each with the stream's creation %s", rec.Bounds, world.created)
		}
		rec, _ = run(t, CensusCaseSameSequenceNewTime, func(w *censusWorld, _ *CensusCaseRun) { w.publishTakes, w.recreateStream = 0, true })
		if rec.Verdict != VerdictFail || !slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, "made anew") }) {
			t.Fatalf("verdict %s, problems %v; want failed naming the stream made anew", rec.Verdict, rec.Problems)
		}
	})

	for _, row := range []struct {
		name  string
		knobs func(*censusWorld, *CensusCaseRun)
		want  string
	}{
		{"a cached row whose hash differs from the row stored", func(w *censusWorld, _ *CensusCaseRun) { w.staleRowHash = "ses_c1_any_team" }, "hash"},
		{"a known-session record that keeps an excluded fixture", func(w *censusWorld, _ *CensusCaseRun) { w.knownReadmits = "ses_c1_all_notifications" }, "known"},
	} {
		t.Run("C1 with "+row.name+" fails before any publish", func(t *testing.T) {
			t.Parallel()
			rec, world := run(t, CensusCaseStoredRowEligibility, row.knobs)
			if rec.Verdict != VerdictFail || !slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, row.want) }) {
				t.Fatalf("verdict %s, problems %v; want failed naming the %s", rec.Verdict, rec.Problems, row.want)
			}
			if slices.ContainsFunc(world.calls, func(c string) bool { return strings.HasPrefix(c, "publish") }) {
				t.Fatalf("calls %v publish before readiness", world.calls)
			}
		})
	}

	t.Run("C3 deletes the bucket only, removes a message below the floor and counts one reset", func(t *testing.T) {
		t.Parallel()
		rec, world := run(t, CensusCaseRecordOnlyLoss, nil)
		requirePass(t, rec)
		requireMutations(t, rec,
			repeat(MutationHold, 2), repeat(MutationPublish, 3), []string{MutationDeleteMessage}, repeat(MutationRelease, 2),
			repeat(MutationStop, 2), []string{MutationDeleteBucket, MutationDeleteMessage}, repeat(MutationStart, 2), []string{MutationPublish},
			repeat(MutationHold, 2), repeat(MutationPublish, 3), []string{MutationDeleteMessage}, repeat(MutationRelease, 2),
			repeat(MutationHold, 2), repeat(MutationStop, 2))
		if slices.Contains(world.calls, "delete_census_consumer") {
			t.Fatalf("calls %v delete the census durable", world.calls)
		}
		first, below, second := rec.Identities["first_batch"], rec.Identities["below_floor_removed"], rec.Identities["second_batch"]
		if len(first) != 3 || len(second) != 3 || len(below) != 1 || below[0] != first[0] || second[0] <= first[2] {
			t.Fatalf("identities %v, want two explicit batches of three and the first batch's first removed below the floor", rec.Identities)
		}
		var newRecord *CensusCommitted
		for i := range rec.Committed {
			if !rec.Committed[i].BucketIncarnation.Equal(rec.Committed[0].BucketIncarnation) {
				newRecord = &rec.Committed[i]
				break
			}
		}
		if newRecord == nil || newRecord.CommittedUncounted != 0 || newRecord.BaselineSequence != first[2] {
			t.Fatalf("the first record of the new incarnation is %+v, want U 0 from the saved floor %d", newRecord, first[2])
		}
		if final := rec.Committed[len(rec.Committed)-1]; final.CommittedUncounted != 1 || !final.Covers(second[2]) {
			t.Fatalf("the final record %+v, want U 1 covering the second batch", final)
		}
		// Each new generation's last read of its census reset counter, at its stop.
		last := map[string]float64{}
		for _, r := range rec.Resets {
			if strings.HasSuffix(r.InstanceID, ".g1") && r.Value.Present {
				last[r.InstanceID] = *r.Value.Value
			}
		}
		var resets float64
		for _, v := range last {
			resets += v
		}
		proved := []uint64{first[1], below[0], second[1]}
		if resets != 1 || len(rec.Pins) == 0 || len(rec.Removals) != len(proved) {
			t.Fatalf("resets %v, pins %v, removals %v; want one summed reset, the saved floor and a proof of each removal", resets, rec.Pins, rec.Removals)
		}
		for i, removal := range rec.Removals {
			if removal.Seq != proved[i] || removal.Kind != RemovalNoMessage {
				t.Fatalf("removal %d is %+v, want %d proved by no message", i, removal, proved[i])
			}
		}
	})

	t.Run("C4 deletes the bucket and the durable, keeps 258 retained and 6 fresh, and counts no reset", func(t *testing.T) {
		t.Parallel()
		rec, world := run(t, CensusCaseFullErasure, nil)
		requirePass(t, rec)
		requireMutations(t, rec, repeat(MutationPublish, 300), repeat(MutationStop, 2),
			[]string{MutationDeleteBucket, MutationDeleteConsumer, MutationPurgePrefix}, repeat(MutationPublish, 7), []string{MutationDeleteMessage},
			repeat(MutationStart, 2), repeat(MutationHold, 2), repeat(MutationStop, 2))
		if got := len(rec.Identities["retained"]); got != 258 {
			t.Fatalf("%d retained identities, want 258", got)
		}
		if got := len(rec.Identities["fresh"]); got != 6 || len(rec.Identities["fresh_removed"]) != 1 {
			t.Fatalf("fresh %v and removed %v, want six fresh and one interior removal", rec.Identities["fresh"], rec.Identities["fresh_removed"])
		}
		final := rec.Committed[len(rec.Committed)-1]
		if final.CommittedUncounted != 1 || final.BaselineSequence != rec.Identities["retained"][0] {
			t.Fatalf("the final record %+v, want U 1 from the first retained fixture %d", final, rec.Identities["retained"][0])
		}
		for _, r := range rec.Resets {
			if r.Value.Present && *r.Value.Value != 0 {
				t.Fatalf("reset %+v, want none after a full erasure", r)
			}
		}
		if slices.ContainsFunc(world.calls, func(c string) bool { return strings.HasPrefix(c, "release") }) {
			t.Fatalf("calls %v", world.calls)
		}
	})

	t.Run("C5 removes no stream message and serves the same sequence at a new time within its host bracket", func(t *testing.T) {
		t.Parallel()
		rec, world := run(t, CensusCaseSameSequenceNewTime, func(w *censusWorld, _ *CensusCaseRun) { w.publishTakes = 0 })
		requirePass(t, rec)
		requireMutations(t, rec, repeat(MutationStop, 2), []string{MutationDeleteBucket, MutationDeleteConsumer},
			repeat(MutationStart, 2), repeat(MutationHold, 2), repeat(MutationStop, 2))
		if slices.ContainsFunc(world.calls, func(c string) bool {
			return strings.HasPrefix(c, "delete_message") || strings.HasPrefix(c, "purge") || strings.HasPrefix(c, "publish")
		}) {
			t.Fatalf("calls %v change the stream", world.calls)
		}
		before, after := rec.Committed[0], rec.Committed[len(rec.Committed)-1]
		b := rec.HostBracket
		if b == nil || after.BaselineSequence != before.BaselineSequence || after.BaselineWrittenAt.Before(b.T1) || after.BaselineWrittenAt.After(b.T2) || !after.BaselineWrittenAt.After(before.BaselineWrittenAt) {
			t.Fatalf("before %+v, after %+v, bracket %+v; want the same sequence at a later writer time within [T1, T2]", before, after, b)
		}
	})

	t.Run("a change before the profile's producers stop is refused before it is made", func(t *testing.T) {
		t.Parallel()
		rec, world := run(t, CensusCaseRecordOnlyLoss, func(_ *censusWorld, r *CensusCaseRun) { r.ProducersStopped = time.Time{} })
		if rec.Verdict != VerdictFail || len(world.calls) != 0 || len(world.holds) != 0 {
			t.Fatalf("verdict %s, calls %v, holds %v; want failed with nothing changed", rec.Verdict, world.calls, world.holds)
		}
	})

	t.Run("a changing case on listeners without the observation build is refused before any change", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{CensusCaseStoredRowEligibility, CensusCaseRecordOnlyLoss, CensusCaseFullErasure, CensusCaseSameSequenceNewTime} {
			rec, world := run(t, name, func(_ *censusWorld, r *CensusCaseRun) { r.Build = CensusNormal })
			if rec.Verdict != VerdictFail || len(world.calls) != 0 || len(world.holds) != 0 ||
				!slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, "envoy_observation_test") }) {
				t.Fatalf("%s: verdict %s, problems %v, calls %v; want failed with nothing changed", name, rec.Verdict, rec.Problems, world.calls)
			}
		}
	})

	t.Run("a change outside the case's row is refused before it is made", func(t *testing.T) {
		t.Parallel()
		clock := &eventTestClock{at: t0}
		world := newCensusWorld(t, clock, "l0", "l1")
		c := newCensusCase(censusCaseRun(world, CensusCaseSameSequenceNewTime))
		called := false
		if err := c.mutate(MutationDeleteMessage, "", "7", func() error { called = true; return nil }); err == nil || called {
			t.Fatalf("C5's message delete answered %v (made %t), want refused before it is made", err, called)
		}
		if err := c.mutate(MutationDeleteBucket, "", "", func() error { return nil }); err != nil {
			t.Fatalf("C5's bucket delete was refused: %v", err)
		}
	})

	t.Run("a hold that reaches the pin's TTL fails the case", func(t *testing.T) {
		t.Parallel()
		rec, _ := run(t, CensusCaseRecordOnlyLoss, func(w *censusWorld, _ *CensusCaseRun) { w.publishTakes = 11 * time.Second })
		if rec.Verdict != VerdictFail || !slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, "TTL") }) {
			t.Fatalf("verdict %s, problems %v; want failed naming the pin's TTL", rec.Verdict, rec.Problems)
		}
	})

	t.Run("an unintended change of the stream's first sequence across a restart fails the row", func(t *testing.T) {
		t.Parallel()
		rec, _ := run(t, CensusCaseSameSequenceNewTime, func(w *censusWorld, _ *CensusCaseRun) { w.moveFirstAtStart = true })
		if rec.Verdict != VerdictFail || !slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, "first sequence") }) {
			t.Fatalf("verdict %s, problems %v; want failed naming the first sequence", rec.Verdict, rec.Problems)
		}
	})
}
