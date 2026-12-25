package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newTesterFenceRigWith is newTesterFenceRig with the interest bucket's writes behind interests and
// the known-session bucket's behind known, where either is given.
func newTesterFenceRigWith(t *testing.T, interests, known *bucketWriteProbe) *testerFenceRig {
	t.Helper()
	reads := &testerFenceReads{}
	wrap := reads.wrap
	if interests != nil {
		wrap = func(kv bus.KeyValue) bus.KeyValue { return reads.wrap(interests.wrap(kv)) }
	}
	cfg := causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(wrap)}}
	if known != nil {
		cfg.knownOptions = []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(known.wrap)}
	}
	return &testerFenceRig{c: newCauseCase(t, cfg), reads: reads}
}

func testerKnownBucket(t *testing.T, url string) natsgo.KeyValue {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	return kv
}

func testerRowTopics(t *testing.T, url, sessionID string) []string {
	t.Helper()
	entry, err := openInterestBucket(t, url).Get(sessionID)
	if err != nil {
		return nil
	}
	var row struct {
		Topics []string `json:"topics"`
	}
	_ = json.Unmarshal(entry.Value(), &row)
	return row.Topics
}

// testerAnswerWithin sends call and answers its status, or 0 where it has not answered within wait;
// its answer then arrives on late.
func testerAnswerWithin(wait time.Duration, call func() int) (int, chan int) {
	late := make(chan int, 1)
	go func() { late <- call() }()
	select {
	case code := <-late:
		return code, nil
	case <-time.After(wait):
		return 0, late
	}
}

// Deep review (A) at #12513's e443618b: a first registration held behind an admin delete over no
// record commits its record, but the bucket's answer is lost (ErrTimeout after the write). The
// listener sends the write again, meets the record that stands (ErrRecordStands) and answers 200
// on that path, which runs no fence. The record must not hold the deleted topic. Controls: the lost
// answer with no delete (the record holds T, 200); the delete with the answer kept (the PR's row).
func TestTesterAttackALostAnswerOnAHeldFirstRegistrationLeavesNoDeletedTopic(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-lost-kept", "notifications.team.tester-lost-t"
	for _, tc := range []struct {
		name      string
		del, lose bool
	}{
		{"answer_lost_after_the_delete", true, true},
		{"control_answer_lost_no_delete", false, true},
		{"control_delete_answer_kept", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "lost_answer")
			var armed, fired atomic.Bool
			known := &bucketWriteProbe{}
			known.answer = func(w observedBucketWrite) error {
				if w.key == s.id && w.kind != "Delete" && armed.CompareAndSwap(true, false) {
					fired.Store(true)
					return natsgo.ErrTimeout
				}
				return nil
			}
			r := newTesterFenceRigWith(t, nil, known)
			reached, release := r.holdWrites(t, s.id, 1, func() {
				armed.Store(tc.lose)
				r.reads.arm(s.id, nil, nil, nil)
			})
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "the first registration's record write", reached)
			if tc.del {
				if code := r.adminDelete(t, s.id); code >= http.StatusMultipleChoices {
					t.Fatalf("setup: the delete answered %d", code)
				}
			}
			close(release)
			got := testwait.Receive(t, "the first registration's answer", answer)
			topics, found := r.record(t, s.id)
			t.Logf("OBSERVE %s: the loss fired %t; the registration answered %d %s; the fence's read ran %d times; the record holds %v (found %t); the record-stands WARN logged %d; the row holds %v",
				tc.name, fired.Load(), got.Code, strings.TrimSpace(got.Body.String()), r.reads.hits.Load(), topics, found,
				r.c.a.logCount("the record that stands names this registration's principal", s.id), testerRowTopics(t, r.c.url, s.id))
			if tc.lose && !fired.Load() {
				t.Fatalf("setup: no write of %s's record had its answer lost", s.id)
			}
			if !tc.del {
				if got.Code != http.StatusOK || !found || !slices.Contains(topics, topicT) {
					t.Errorf("control: with no delete the registration answered %d and the record holds %v (found %t); want 200 and %s", got.Code, topics, found, topicT)
				}
				return
			}
			if got.Code != http.StatusOK && got.Code != http.StatusServiceUnavailable {
				t.Errorf("the registration answered %d %s; want 200 or 503", got.Code, got.Body.String())
			}
			if found && slices.Contains(topics, topicT) {
				t.Errorf("after the delete the record holds %v; want no %s", topics, topicT)
			}
		})
	}
}

// Deep review (B): the fence against a later registration. The session's interests are deleted
// while first registration A's record write is held; A's record lands and its fence reads the row
// from the leader; then, before A's fence writes, registration B of the same session through
// another listener adds U and commits. The record must hold U while the row holds it. Where the
// head runs no fence read (main), B registers after A's answer. Control: no B.
func TestTesterAttackAFenceWriteOverALaterRegistrationKeepsItsTopic(t *testing.T) {
	t.Parallel()
	const kept, topicT, topicU = "notifications.team.tester-later-kept", "notifications.team.tester-later-t", "notifications.team.tester-later-u"
	for _, later := range []bool{true, false} {
		name := "b_registers_u_after_the_fences_read"
		if !later {
			name = "control_no_later_registration"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "fence_later")
			b := r.c.second(t, causeRigConfig{})
			bBody := maps.Clone(s.body)
			bBody["topics"] = []string{topicU}
			bEncoded := s.encoded(t, bBody)
			var bCode atomic.Int32
			var bRan atomic.Bool
			registerB := func() {
				if later && bRan.CompareAndSwap(false, true) {
					bCode.Store(int32(b.send(http.MethodPost, "/v1/interests/subscribe", bEncoded, nil).Code))
				}
			}
			reached, release := r.holdWrites(t, s.id, 1, func() { r.reads.arm(s.id, nil, registerB, nil) })
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "A's record write", reached)
			if code := r.adminDelete(t, s.id); code >= http.StatusMultipleChoices {
				t.Fatalf("setup: the delete answered %d", code)
			}
			close(release)
			got := testwait.Receive(t, "A's answer", answer)
			inFence := bRan.Load()
			registerB()
			topics, found := r.record(t, s.id)
			row := testerRowTopics(t, r.c.url, s.id)
			t.Logf("OBSERVE %s: B ran inside A's fence read %t (fence reads %d); A answered %d %s; B answered %d; the row holds %v; the record holds %v (found %t)",
				name, inFence, r.reads.hits.Load(), got.Code, strings.TrimSpace(got.Body.String()), bCode.Load(), row, topics, found)
			if found && slices.Contains(topics, topicT) {
				t.Errorf("after the delete the record holds %v; want no %s", topics, topicT)
			}
			if !later {
				return
			}
			if bCode.Load() != http.StatusOK {
				t.Fatalf("setup: B's registration answered %d", bCode.Load())
			}
			if slices.Contains(row, topicU) && (!found || !slices.Contains(topics, topicU)) {
				t.Errorf("the row holds %v but the record holds %v (found %t); want %s, which B registered after A's fence read the row", row, topics, found, topicU)
			}
		})
	}
}

// Deep review (C): a replayed unsubscribe. The session's record stands; a registration adding T is
// held at its record write; the unsubscribe of T commits on the row but the bucket's answer is lost
// (ErrTimeout after the write), so the route's retry, or the client's second request where the route
// answered an error, finds T already gone (TookTopic false). The held registration must not land T.
// Control: the same with the unsubscribe's answer kept.
func TestTesterAttackAReplayedUnsubscribeFencesAHeldRegistration(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-replay-kept", "notifications.team.tester-replay-t"
	for _, lose := range []bool{true, false} {
		name := "removal_answer_lost"
		if !lose {
			name = "control_removal_answered"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "replayed")
			var armed, fired atomic.Bool
			interests := &bucketWriteProbe{}
			interests.answer = func(w observedBucketWrite) error {
				if w.key == s.id && w.kind != "Delete" && armed.CompareAndSwap(true, false) {
					fired.Store(true)
					return natsgo.ErrTimeout
				}
				return nil
			}
			r := newTesterFenceRigWith(t, interests, nil)
			if got := testwait.Receive(t, "the first registration's answer", r.register(t, s, kept)); got.Code != http.StatusOK {
				t.Fatalf("setup: the first registration answered %d %s", got.Code, got.Body.String())
			}
			if _, found := r.record(t, s.id); !found {
				t.Fatalf("setup: the first registration left no record")
			}
			reached, release := r.holdWrites(t, s.id, 1, nil)
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "the registration adding T's record write", reached)
			armed.Store(lose)
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, topicT)
			send := func() int { return r.c.a.send(http.MethodPost, "/v1/interests/unsubscribe", unsubscribe, nil).Code }
			first, late := testerAnswerWithin(5*time.Second, send)
			again := 0
			if late == nil && first >= http.StatusMultipleChoices {
				again, late = testerAnswerWithin(5*time.Second, send)
			}
			close(release)
			got := testwait.Receive(t, "the registration adding T's answer", answer)
			if late != nil {
				code := testwait.Receive(t, "the unsubscribe's late answer", late)
				if again == 0 && first == 0 {
					first = code
				} else {
					again = code
				}
			}
			topics, found := r.record(t, s.id)
			t.Logf("OBSERVE %s: the loss fired %t; the unsubscribe answered %d, sent again %d; the held registration answered %d %s; the row holds %v; the record holds %v (found %t)",
				name, fired.Load(), first, again, got.Code, strings.TrimSpace(got.Body.String()), testerRowTopics(t, r.c.url, s.id), topics, found)
			if lose && !fired.Load() {
				t.Fatalf("setup: no write of %s's row had its answer lost", s.id)
			}
			if found && slices.Contains(topics, topicT) {
				t.Errorf("after the unsubscribe of %s the record holds %v; want it fenced", topicT, topics)
			}
		})
	}
}

// Deep review (D): an undecodable known-session record at admission. A value this build cannot
// decode is stored as the session's record; its first registration is held at the record write;
// the session's interests are deleted; the write is let go. The record must not hold the deleted
// topic. Control: no delete.
func TestTesterAttackAnUndecodableKnownRecordAtAdmissionLandsNoDeletedTopic(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-undecodable-kept", "notifications.team.tester-undecodable-t"
	for _, del := range []bool{true, false} {
		name := "undecodable_record_then_delete_during_the_hold"
		if !del {
			name = "control_undecodable_record_no_delete"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "undecodable_known")
			if _, err := testerKnownBucket(t, r.c.url).Put(s.id, []byte("not a known-session record")); err != nil {
				t.Fatalf("setup: store the undecodable record: %v", err)
			}
			reached, release := r.holdWrites(t, s.id, 1, func() { r.reads.arm(s.id, nil, nil, nil) })
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "the registration's record write", reached)
			delCode := 0
			if del {
				delCode = r.adminDelete(t, s.id)
			}
			close(release)
			got := testwait.Receive(t, "the registration's answer", answer)
			record, found, err := r.c.a.known.Read(testwait.Context(t), s.id)
			t.Logf("OBSERVE %s: the delete answered %d; the registration answered %d %s; the fence's read ran %d times; the record holds %v (found %t, %v); the row holds %v",
				name, delCode, got.Code, strings.TrimSpace(got.Body.String()), r.reads.hits.Load(), record.Topics, found, err, testerRowTopics(t, r.c.url, s.id))
			if del && delCode >= http.StatusMultipleChoices {
				t.Fatalf("setup: the delete answered %d", delCode)
			}
			if del && err == nil && found && slices.Contains(record.Topics, topicT) {
				t.Errorf("after the delete the record holds %v; want no %s", record.Topics, topicT)
			}
		})
	}
}

// Deep review (E), bounded: a damaged known-session head naming another record's chunk generation,
// whose principal is another's, then a registration of the session by a different principal (the
// principal clear). A chunk key under that generation, which this session's record never wrote,
// must survive. A second row names a large but safe chunk count with no chunks and counts the chunk
// deletes the listener sends. Reported: the answers, the deletes and the time.
func TestTesterObserveAForgedHeadAtAPrincipalClear(t *testing.T) {
	t.Parallel()
	const kept = "notifications.team.tester-forged-kept"
	const generation = "VICTIMCHUNKVICTIMCHUNKVICT"
	for _, tc := range []struct {
		name   string
		chunks int
		victim bool
	}{
		{"another_records_generation", 1, true},
		{"a_large_bounded_count", 5000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var deletes atomic.Int64
			known := &bucketWriteProbe{}
			known.after = func(w observedBucketWrite) {
				if w.kind == "Delete" && kvchunk.IsChunkKey(w.key) {
					deletes.Add(1)
				}
			}
			r := newTesterFenceRigWith(t, nil, known)
			s := newCauseSession(t, "forged_head")
			if got := testwait.Receive(t, "the first registration's answer", r.register(t, s, kept)); got.Code != http.StatusOK {
				t.Fatalf("setup: the first registration answered %d %s", got.Code, got.Body.String())
			}
			kv := testerKnownBucket(t, r.c.url)
			victimKey := kvchunk.Prefix + generation + ".0"
			if tc.victim {
				if _, err := kv.Put(victimKey, []byte("another record's chunk")); err != nil {
					t.Fatalf("setup: store the other record's chunk: %v", err)
				}
			}
			whole, err := kv.Get(s.id)
			if err != nil {
				t.Fatalf("setup: read the record: %v", err)
			}
			var fields map[string]any
			if err := json.Unmarshal(whole.Value(), &fields); err != nil {
				t.Fatalf("setup: decode the record: %v", err)
			}
			fields["principal"], fields["principal_recorded"] = "person:mallory@example.com", true
			rest, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			head := fmt.Sprintf(`{"chunked":{"generation":%q,"chunks":%d,"bytes":%d,"sha256":%q},%s`,
				generation, tc.chunks, max(len(rest), tc.chunks), strings.Repeat("0", 64), rest[1:])
			if _, err := kv.Put(s.id, []byte(head)); err != nil {
				t.Fatalf("setup: store the forged head: %v", err)
			}
			before := deletes.Load()
			began := time.Now()
			got := testwait.Receive(t, "the second registration's answer", r.register(t, s, kept))
			took := time.Since(began)
			_, victimErr := kv.Get(victimKey)
			record, found, readErr := r.c.a.known.Read(testwait.Context(t), s.id)
			t.Logf("OBSERVE %s: the registration answered %d %s in %s; it sent %d chunk deletes; the other record's chunk reads %v; the record holds principal %q recorded %t topics %v (found %t, %v)",
				tc.name, got.Code, strings.TrimSpace(got.Body.String()), took.Round(time.Millisecond), deletes.Load()-before, victimErr, record.Principal, record.PrincipalRecorded, record.Topics, found, readErr)
			if tc.victim && victimErr != nil {
				t.Errorf("the registration over the forged head deleted %s, a chunk of another record (%v)", victimKey, victimErr)
			}
		})
	}
}

// Deep review (E) with a live victim: session V's record is stored chunked under the generation the
// forged head names (one chunk holding V's record, its head naming that chunk with the right hash),
// and the listener's copy holds it; then session S's head is forged to name the same generation
// with principal mallory and S registers again, clearing the principal. V's chunk must survive and
// V's record must still read whole. Control: S's head forged with a generation no record names.
func TestTesterAttackAForgedHeadNamingALiveRecordsGenerationLeavesItsChunks(t *testing.T) {
	t.Parallel()
	const kept = "notifications.team.tester-live-kept"
	const generation = "LIVEVICTIMLIVEVICTIMLIVEVI"
	for _, tc := range []struct {
		name, forged string
	}{
		{"forged_head_names_the_live_records_generation", generation},
		{"control_forged_head_names_another_generation", "UNNAMEDGENERATIONUNNAMEDGE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var deletes atomic.Int64
			known := &bucketWriteProbe{}
			known.after = func(w observedBucketWrite) {
				if w.kind == "Delete" && kvchunk.IsChunkKey(w.key) {
					deletes.Add(1)
				}
			}
			r := newTesterFenceRigWith(t, nil, known)
			v, s := newCauseSession(t, "live_victim"), newCauseSession(t, "live_forger")
			for _, who := range []*causeSession{v, s} {
				if got := testwait.Receive(t, "a registration's answer", r.register(t, who, kept)); got.Code != http.StatusOK {
					t.Fatalf("setup: the registration of %s answered %d %s", who.id, got.Code, got.Body.String())
				}
			}
			kv := testerKnownBucket(t, r.c.url)
			whole, err := kv.Get(v.id)
			if err != nil {
				t.Fatalf("setup: read V's record: %v", err)
			}
			var fields map[string]any
			if err := json.Unmarshal(whole.Value(), &fields); err != nil {
				t.Fatalf("setup: decode V's record: %v", err)
			}
			fields["title"] = "tester live victim, chunked"
			record, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(record)
			chunkKey := kvchunk.Prefix + generation + ".0"
			if _, err := kv.Put(chunkKey, record); err != nil {
				t.Fatalf("setup: store V's chunk: %v", err)
			}
			if _, err := kv.Put(v.id, []byte(fmt.Sprintf(`{"chunked":{"generation":%q,"chunks":1,"bytes":%d,"sha256":%q}}`, generation, len(record), hex.EncodeToString(sum[:])))); err != nil {
				t.Fatalf("setup: store V's chunked head: %v", err)
			}
			testwait.Eventually(t, "the listener's copy to hold V's chunked record", func() bool {
				held, ok := r.c.a.known.Get(v.id)
				return ok && held.Title == "tester live victim, chunked"
			})
			sWhole, err := kv.Get(s.id)
			if err != nil {
				t.Fatalf("setup: read S's record: %v", err)
			}
			var sFields map[string]any
			if err := json.Unmarshal(sWhole.Value(), &sFields); err != nil {
				t.Fatalf("setup: decode S's record: %v", err)
			}
			sFields["principal"], sFields["principal_recorded"] = "person:mallory@example.com", true
			rest, err := json.Marshal(sFields)
			if err != nil {
				t.Fatal(err)
			}
			head := fmt.Sprintf(`{"chunked":{"generation":%q,"chunks":1,"bytes":%d,"sha256":%q},%s`, tc.forged, len(rest), strings.Repeat("0", 64), rest[1:])
			if _, err := kv.Put(s.id, []byte(head)); err != nil {
				t.Fatalf("setup: store S's forged head: %v", err)
			}
			before := deletes.Load()
			got := testwait.Receive(t, "S's second registration's answer", r.register(t, s, kept))
			_, chunkErr := kv.Get(chunkKey)
			victim, found, readErr := r.c.a.known.Read(testwait.Context(t), v.id)
			t.Logf("OBSERVE %s: S's registration answered %d %s; it sent %d chunk deletes; V's chunk reads %v; V's record reads found %t title %q (%v)",
				tc.name, got.Code, strings.TrimSpace(firstLine(got.Body.String())), deletes.Load()-before, chunkErr, found, victim.Title, readErr)
			if chunkErr != nil || readErr != nil || !found || victim.Title != "tester live victim, chunked" {
				t.Errorf("after S's registration over a head naming %s, V's chunk reads %v and V's record found %t title %q (%v); want both whole", tc.forged, chunkErr, found, victim.Title, readErr)
			}
		})
	}
}
