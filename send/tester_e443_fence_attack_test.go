package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testerFenceReads runs hooks around the next leader read of one session's interest row once it is
// armed: the read a first registration's fence makes after its record lands (answerRegistration,
// followRowAfterFirstRecord). It disarms before it runs a hook, so a hook's own reads pass through.
type testerFenceReads struct {
	natsgo.KeyValue
	inner bus.KeyValue

	mu            sync.Mutex
	key           string
	before, after func()
	fail          error
	hits          atomic.Int32
}

func (r *testerFenceReads) wrap(kv bus.KeyValue) bus.KeyValue {
	r.KeyValue = kv.Legacy()
	r.inner = kv
	return bus.NewKeyValue(r, kv.WatchHandle(), kv.Streams())
}

func (r *testerFenceReads) arm(key string, before, after func(), fail error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.key, r.before, r.after, r.fail = key, before, after, fail
}

func (r *testerFenceReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	r.mu.Lock()
	armed := r.key != "" && key == r.key
	before, after, fail := r.before, r.after, r.fail
	if armed {
		r.key = ""
	}
	r.mu.Unlock()
	if !armed {
		return r.inner.NewestFromLeader(ctx, key)
	}
	r.hits.Add(1)
	if before != nil {
		before()
	}
	if fail != nil {
		return nil, fail
	}
	entry, err := r.inner.NewestFromLeader(ctx, key)
	if after != nil {
		after()
	}
	return entry, err
}

var errTesterFenceRead = errors.New("tester: the fence's leader read failed")

const testerFenceWarn = "listener could not take the topics its interest row lost off a first registration's known-session record"

// testerFenceRig is a cause rig whose interest bucket runs reads, and whose known-session store
// holds the first `holds` record writes of one session until release is closed; armOnRelease arms
// reads once a held write is let go, so the next leader read of the row is the fence's.
type testerFenceRig struct {
	c     *causeCase
	reads *testerFenceReads
}

func newTesterFenceRig(t *testing.T) *testerFenceRig {
	t.Helper()
	reads := &testerFenceReads{}
	return &testerFenceRig{c: newCauseCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(reads.wrap)}}), reads: reads}
}

func (r *testerFenceRig) holdWrites(t *testing.T, target string, holds int32, afterRelease func()) (reached chan int32, release chan struct{}) {
	t.Helper()
	reached, release = make(chan int32, holds), make(chan struct{})
	var n atomic.Int32
	r.c.a.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
		if sessionID != target {
			return nil
		}
		k := n.Add(1)
		if k > holds {
			return nil
		}
		reached <- k
		<-release
		if afterRelease != nil {
			afterRelease()
		}
		return nil
	})
	t.Cleanup(func() { r.c.a.known.SetRegistrationWriteFault(nil) })
	return reached, release
}

func (r *testerFenceRig) register(t *testing.T, s *causeSession, topics ...string) chan *httptest.ResponseRecorder {
	t.Helper()
	body := maps.Clone(s.body)
	body["topics"] = slices.Clone(topics)
	encoded := s.encoded(t, body)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- r.c.a.send(http.MethodPost, "/v1/interests/subscribe", encoded, nil) }()
	return answer
}

func (r *testerFenceRig) adminDelete(t *testing.T, target string) int {
	t.Helper()
	return r.c.a.send(http.MethodDelete, "/v1/interests/"+target, "", nil).Code
}

func (r *testerFenceRig) record(t *testing.T, target string) ([]string, bool) {
	t.Helper()
	record, found, err := r.c.a.known.Read(testwait.Context(t), target)
	if err != nil {
		t.Fatalf("read the known-session record of %s: %v", target, err)
	}
	return record.Topics, found
}

func receiveHold(t *testing.T, what string, reached chan int32) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(20 * time.Second):
		t.Fatalf("setup: %s never reached its hold", what)
	}
}

// The reviewer's item (3) at #12513's e443618b: the fence's races. A session's first registration
// adds kept and T; its record write is held; the session's interests are deleted at one of three
// points: while the write is held (the PR's row), after the write lands and before the fence's
// leader read of the row, or after that read. The record must not hold T, and the registration
// answers 200 or 503. Witness: the fence's read fails, so the registration answers 503 with the
// fence's WARN, which shows the armed read is the fence's. Control: no delete, the record holds T.
func TestTesterAttackAnAdminDeleteAroundTheFencesReadLeavesNoDeletedTopic(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-fence-kept", "notifications.team.tester-fence-t"
	for _, tc := range []struct {
		name  string
		point string
	}{
		{"delete_during_the_hold", "hold"},
		{"delete_before_the_fences_read", "before"},
		{"delete_after_the_fences_read", "after"},
		{"witness_the_fences_read_fails", "fail"},
		{"control_no_delete", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "fence_"+tc.point)
			deleted := make(chan int, 1)
			del := func() { deleted <- r.adminDelete(t, s.id) }
			reached, release := r.holdWrites(t, s.id, 1, func() {
				switch tc.point {
				case "before":
					r.reads.arm(s.id, del, nil, nil)
				case "after":
					r.reads.arm(s.id, nil, del, nil)
				case "fail":
					r.reads.arm(s.id, nil, nil, errTesterFenceRead)
				default:
					r.reads.arm(s.id, nil, nil, nil)
				}
			})
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "the first registration's record write", reached)
			if tc.point == "hold" {
				del()
			}
			close(release)
			got := testwait.Receive(t, "the first registration's answer", answer)
			topics, found := r.record(t, s.id)
			code := -1
			select {
			case code = <-deleted:
			default:
			}
			t.Logf("OBSERVE %s: the registration answered %d %s; the delete answered %d; the armed read ran %d times; the record holds %v (found %t); the fence's WARN logged %d",
				tc.name, got.Code, strings.TrimSpace(got.Body.String()), code, r.reads.hits.Load(), topics, found, r.c.a.logCount(testerFenceWarn, s.id))
			switch tc.point {
			case "":
				if got.Code != http.StatusOK || !found || !slices.Contains(topics, topicT) {
					t.Errorf("control: with no delete the registration answered %d and the record holds %v (found %t); want 200 and %s", got.Code, topics, found, topicT)
				}
			case "fail":
				if r.reads.hits.Load() != 1 || got.Code != http.StatusServiceUnavailable || r.c.a.logCount(testerFenceWarn, s.id) == 0 {
					t.Errorf("witness: with the armed read failing the registration answered %d after %d armed reads, WARN logged %d; want the fence's read armed, 503 and the WARN", got.Code, r.reads.hits.Load(), r.c.a.logCount(testerFenceWarn, s.id))
				}
			default:
				if code >= http.StatusMultipleChoices || code == -1 {
					t.Fatalf("setup: the delete answered %d (armed reads %d)", code, r.reads.hits.Load())
				}
				if tc.point != "hold" && r.reads.hits.Load() != 1 {
					t.Fatalf("setup: the armed read ran %d times; the delete did not run around the fence's read", r.reads.hits.Load())
				}
				if got.Code != http.StatusServiceUnavailable && got.Code != http.StatusOK {
					t.Errorf("the registration answered %d %s; want 200 or 503", got.Code, got.Body.String())
				}
				if found && slices.Contains(topics, topicT) {
					t.Errorf("after the delete the record holds %v; want no %s, which the delete took off the row", topics, topicT)
				}
			}
		})
	}
}

// The reviewer's item (3): the row undecodable at the fence's read. The first registration adds kept
// and T; its write is held; the session's interests are deleted (the row loses T); then, before the
// fence's leader read, the row is replaced by a value this build cannot decode. Reported, not
// judged: the fence answers an undecodable row as nothing to take off, so the record may hold T.
// Control: the same with the row left decodable, where the fence takes T off.
func TestTesterObserveARowUndecodableAtTheFencesRead(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-fence-u-kept", "notifications.team.tester-fence-u-t"
	for _, undecodable := range []bool{true, false} {
		name := "undecodable_at_the_fences_read"
		if !undecodable {
			name = "control_decodable"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "fence_undecodable")
			interests := openInterestBucket(t, r.c.url)
			var putErr error
			reached, release := r.holdWrites(t, s.id, 1, func() {
				var before func()
				if undecodable {
					before = func() { _, putErr = interests.Put(s.id, []byte("not a json interest record")) }
				}
				r.reads.arm(s.id, before, nil, nil)
			})
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "the first registration's record write", reached)
			if code := r.adminDelete(t, s.id); code >= http.StatusMultipleChoices {
				t.Fatalf("setup: the delete answered %d", code)
			}
			close(release)
			got := testwait.Receive(t, "the first registration's answer", answer)
			if putErr != nil {
				t.Fatalf("setup: store the undecodable row: %v", putErr)
			}
			topics, found := r.record(t, s.id)
			stored, err := interests.Get(s.id)
			var row string
			if err == nil {
				row = string(stored.Value())
			}
			t.Logf("OBSERVE %s: the registration answered %d %s; the armed read ran %d times; the record holds %v (found %t); the row reads %q (%v)",
				name, got.Code, strings.TrimSpace(got.Body.String()), r.reads.hits.Load(), topics, found, row, err)
			if r.reads.hits.Load() != 1 {
				t.Fatalf("setup: the armed read ran %d times", r.reads.hits.Load())
			}
			if !undecodable && found && slices.Contains(topics, topicT) {
				t.Errorf("control: with the row decodable the record holds %v; want no %s", topics, topicT)
			}
		})
	}
}

// The reviewer's item (3): a second first registration racing. Registration A adds kept and T and
// its record write is held; registration B of the same session adds kept and U; then the session's
// interests are deleted and both are let go, A first or B first. Whether B reaches its own hold
// before the delete is logged: where it does, the delete took U off the row as well. The record must
// not hold T, nor U where B was held before the delete. Control: no delete, the record holds T.
func TestTesterAttackASecondFirstRegistrationRacingTheFenceLeavesNoDeletedTopic(t *testing.T) {
	t.Parallel()
	const kept, topicT, topicU = "notifications.team.tester-fence2-kept", "notifications.team.tester-fence2-t", "notifications.team.tester-fence2-u"
	for _, tc := range []struct {
		name     string
		bFirst   bool
		noDelete bool
	}{
		{"a_released_first", false, false},
		{"b_released_first", true, false},
		{"control_no_delete", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "fence_second")
			reachedA, releaseAll := r.holdWrites(t, s.id, 2, nil)
			answerA := r.register(t, s, kept, topicT)
			receiveHold(t, "A's record write", reachedA)
			answerB := r.register(t, s, kept, topicU)
			bHeld := false
			select {
			case <-reachedA:
				bHeld = true
			case <-time.After(3 * time.Second):
			}
			if !tc.noDelete {
				if code := r.adminDelete(t, s.id); code >= http.StatusMultipleChoices {
					t.Fatalf("setup: the delete answered %d", code)
				}
			}
			close(releaseAll)
			gotA := testwait.Receive(t, "A's answer", answerA)
			gotB := testwait.Receive(t, "B's answer", answerB)
			topics, found := r.record(t, s.id)
			t.Logf("OBSERVE %s: B held before the delete %t; A answered %d %s; B answered %d %s; the record holds %v (found %t)",
				tc.name, bHeld, gotA.Code, strings.TrimSpace(gotA.Body.String()), gotB.Code, strings.TrimSpace(gotB.Body.String()), topics, found)
			if tc.noDelete {
				if !found || !slices.Contains(topics, topicT) {
					t.Errorf("control: with no delete the record holds %v (found %t); want %s", topics, found, topicT)
				}
				return
			}
			for _, got := range []*httptest.ResponseRecorder{gotA, gotB} {
				if got.Code != http.StatusOK && got.Code != http.StatusServiceUnavailable {
					t.Errorf("a registration answered %d %s; want 200 or 503", got.Code, got.Body.String())
				}
			}
			if found && slices.Contains(topics, topicT) {
				t.Errorf("after the delete the record holds %v; want no %s", topics, topicT)
			}
			if found && bHeld && slices.Contains(topics, topicU) {
				t.Errorf("after the delete, with B held before it, the record holds %v; want no %s", topics, topicU)
			}
		})
	}
}
