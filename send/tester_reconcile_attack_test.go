package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testerStaleRowReads answers a direct get (Get) of one session's interest row with a stored older
// entry once armed, as a replica one write behind the stream's leader can; leader reads pass through.
type testerStaleRowReads struct {
	natsgo.KeyValue
	mu    sync.Mutex
	key   string
	older natsgo.KeyValueEntry
	hits  int
}

func (r *testerStaleRowReads) wrap(kv bus.KeyValue) bus.KeyValue {
	r.KeyValue = kv.Legacy()
	return bus.NewKeyValue(r, kv.WatchHandle(), kv.Streams())
}

func (r *testerStaleRowReads) arm(key string, older natsgo.KeyValueEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.key, r.older = key, older
}

func (r *testerStaleRowReads) Get(key string) (natsgo.KeyValueEntry, error) {
	r.mu.Lock()
	older := r.older
	stale := older != nil && key == r.key
	if stale {
		r.hits++
	}
	r.mu.Unlock()
	if stale {
		return older, nil
	}
	return r.KeyValue.Get(key)
}

func (r *testerStaleRowReads) staleAnswers() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hits
}

// testerKnownLeaderHold holds the next leader read of one session's known-session record, once
// armed, until release is closed, and reports on reached that it is held.
type testerKnownLeaderHold struct {
	natsgo.KeyValue
	inner   bus.KeyValue
	mu      sync.Mutex
	key     string
	reached chan struct{}
	release chan struct{}
}

func (h *testerKnownLeaderHold) wrap(kv bus.KeyValue) bus.KeyValue {
	h.KeyValue = kv.Legacy()
	h.inner = kv
	return bus.NewKeyValue(h, kv.WatchHandle(), kv.Streams())
}

func (h *testerKnownLeaderHold) arm(key string) (reached, release chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.key, h.reached, h.release = key, make(chan struct{}), make(chan struct{})
	return h.reached, h.release
}

func (h *testerKnownLeaderHold) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	h.mu.Lock()
	held := h.key != "" && key == h.key
	reached, release := h.reached, h.release
	if held {
		h.key = ""
	}
	h.mu.Unlock()
	if held {
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return h.inner.NewestFromLeader(ctx, key)
}

func testerUnsubscribe(r *causeRig, sessionID, topic string) int {
	return r.send(http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, sessionID, topic), nil).Code
}

func testerRegisterOn(t *testing.T, r *causeRig, s *causeSession, topics ...string) chan *httptest.ResponseRecorder {
	t.Helper()
	body := maps.Clone(s.body)
	body["topics"] = slices.Clone(topics)
	encoded := s.encoded(t, body)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- r.send(http.MethodPost, "/v1/interests/subscribe", encoded, nil) }()
	return answer
}

func testerRecordTopics(t *testing.T, known *session.KnownSessions, sessionID string) ([]string, bool) {
	t.Helper()
	record, found, err := known.Read(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the known-session record of %s: %v", sessionID, err)
	}
	return record.Topics, found
}

// The reconcile's row read against a replica one write behind (c4b6c982, (1a)): listener a
// unsubscribes X, and its write to the known-session record is held at its first leader read of the
// record; registration B through listener b then adds U and lands its record; then a's row reads are
// answered with the row a's own unsubscribe wrote (the row before B's), and a's write is let go. The
// record must still hold U, which the row holds. Control: a's row reads answered current.
func TestTesterAttackAReconcileWhoseRowReadIsOneWriteBehindKeepsALandedTopic(t *testing.T) {
	t.Parallel()
	const kept, topicX, topicU = "notifications.team.tester-recon-kept", "notifications.team.tester-recon-x", "notifications.team.tester-recon-u"
	for _, stale := range []bool{true, false} {
		name := "a_row_read_one_write_behind"
		if !stale {
			name = "control_row_reads_current"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows, hold := &testerStaleRowReads{}, &testerKnownLeaderHold{}
			c := newCauseCase(t, causeRigConfig{
				storeOptions: []store.OpenOption{store.WithBucketWrap(rows.wrap)},
				knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(hold.wrap)},
			})
			b := c.second(t, causeRigConfig{})
			s := newCauseSession(t, "recon_drop")
			if got := testwait.Receive(t, "S's registration", testerRegisterOn(t, c.a, s, kept, topicX)); got.Code != http.StatusOK {
				t.Fatalf("setup: S's registration answered %d %s", got.Code, got.Body.String())
			}
			interests := openInterestBucket(t, c.url)
			reached, release := hold.arm(s.id)
			unsubscribed := make(chan int, 1)
			go func() { unsubscribed <- testerUnsubscribe(c.a, s.id, topicX) }()
			select {
			case <-reached:
			case code := <-unsubscribed:
				t.Fatalf("setup: a's unsubscribe answered %d without a leader read of the record", code)
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatalf("setup: a's unsubscribe never read the record from the leader")
			}
			older, err := interests.Get(s.id)
			if err != nil || slices.Contains(testerRowTopicsOf(older), topicX) {
				close(release)
				t.Fatalf("setup: the row after a's unsubscribe reads %v (%v); want it without %s", testerRowTopicsOf(older), err, topicX)
			}
			if got := testwait.Receive(t, "B's registration", testerRegisterOn(t, b, s, kept, topicU)); got.Code != http.StatusOK {
				close(release)
				t.Fatalf("setup: B's registration answered %d %s", got.Code, got.Body.String())
			}
			landed, _ := testerRecordTopics(t, c.a.known, s.id)
			if stale {
				rows.arm(s.id, older)
			}
			close(release)
			code := testwait.Receive(t, "a's unsubscribe", unsubscribed)
			rows.arm("", nil)
			topics, found := testerRecordTopics(t, c.a.known, s.id)
			row := testerRowTopics(t, c.url, s.id)
			t.Logf("OBSERVE %s: a's unsubscribe answered %d; B's record held %v before a's write went on; a's row reads answered stale %d times; the row holds %v; the record holds %v (found %t)",
				name, code, landed, rows.staleAnswers(), row, topics, found)
			if !slices.Contains(landed, topicU) {
				t.Fatalf("setup: B's landed record holds %v, want %s", landed, topicU)
			}
			if slices.Contains(row, topicU) && (!found || !slices.Contains(topics, topicU)) {
				t.Errorf("the row holds %v and the record %v (found %t): a's write dropped %s, which B landed after a's unsubscribe", row, topics, found, topicU)
			}
			if found && slices.Contains(topics, topicX) {
				t.Errorf("the record holds %v; want no %s, which a unsubscribed", topics, topicX)
			}
		})
	}
}

// The reconcile's row read against a replica one write behind, the other way (c4b6c982, (1b)): S
// follows kept; registration B through listener b adds T and is held at its record write; listener
// a unsubscribes T; B's row reads are answered with the row that still held T, and B is let go. The
// record must not hold T. Control: B's row reads answered current.
func TestTesterAttackAReconcileWhoseRowReadIsOneWriteBehindLandsNoRemovedTopic(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-recon2-kept", "notifications.team.tester-recon2-t"
	for _, stale := range []bool{true, false} {
		name := "a_row_read_one_write_behind"
		if !stale {
			name = "control_row_reads_current"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows := &testerStaleRowReads{}
			c := newCauseCase(t, causeRigConfig{})
			b := c.second(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(rows.wrap)}})
			s := newCauseSession(t, "recon_land")
			if got := testwait.Receive(t, "S's registration", testerRegisterOn(t, c.a, s, kept)); got.Code != http.StatusOK {
				t.Fatalf("setup: S's registration answered %d %s", got.Code, got.Body.String())
			}
			interests := openInterestBucket(t, c.url)
			reached, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			b.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
				if sessionID == s.id {
					once.Do(func() {
						close(reached)
						<-release
					})
				}
				return nil
			})
			t.Cleanup(func() { b.known.SetRegistrationWriteFault(nil) })
			answer := testerRegisterOn(t, b, s, kept, topicT)
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatalf("setup: B's record write never reached its hold")
			}
			older, err := interests.Get(s.id)
			if err != nil || !slices.Contains(testerRowTopicsOf(older), topicT) {
				close(release)
				t.Fatalf("setup: the row during B's hold reads %v (%v); want %s", testerRowTopicsOf(older), err, topicT)
			}
			unsubscribed := testerUnsubscribe(c.a, s.id, topicT)
			if stale {
				rows.arm(s.id, older)
			}
			close(release)
			got := testwait.Receive(t, "B's answer", answer)
			rows.arm("", nil)
			topics, found := testerRecordTopics(t, c.a.known, s.id)
			t.Logf("OBSERVE %s: a's unsubscribe answered %d; B answered %d %s; B's row reads answered stale %d times; the row holds %v; the record holds %v (found %t)",
				name, unsubscribed, got.Code, strings.TrimSpace(firstLine(got.Body.String())), rows.staleAnswers(), testerRowTopics(t, c.url, s.id), topics, found)
			if unsubscribed != http.StatusOK {
				t.Fatalf("setup: a's unsubscribe answered %d", unsubscribed)
			}
			if found && slices.Contains(topics, topicT) {
				t.Errorf("the record holds %v; want no %s, which a unsubscribed while B was held", topics, topicT)
			}
		})
	}
}

// An unrelated reconcile against a held registration (c4b6c982, (2)): S follows kept and X; B through
// listener b adds U and is held at its record write; listener a unsubscribes X, whose write moves the
// record; B is let go. The record must hold U, which the row holds. Control: no unsubscribe.
func TestTesterAttackAnUnrelatedRemovalDoesNotCostAHeldRegistrationItsTopic(t *testing.T) {
	t.Parallel()
	const kept, topicX, topicU = "notifications.team.tester-recon3-kept", "notifications.team.tester-recon3-x", "notifications.team.tester-recon3-u"
	for _, removal := range []bool{true, false} {
		name := "unsubscribe_x_while_b_is_held"
		if !removal {
			name = "control_no_unsubscribe"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCauseCase(t, causeRigConfig{})
			b := c.second(t, causeRigConfig{})
			s := newCauseSession(t, "recon_unrelated")
			if got := testwait.Receive(t, "S's registration", testerRegisterOn(t, c.a, s, kept, topicX)); got.Code != http.StatusOK {
				t.Fatalf("setup: S's registration answered %d %s", got.Code, got.Body.String())
			}
			reached, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			b.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
				if sessionID == s.id {
					once.Do(func() {
						close(reached)
						<-release
					})
				}
				return nil
			})
			t.Cleanup(func() { b.known.SetRegistrationWriteFault(nil) })
			answer := testerRegisterOn(t, b, s, kept, topicX, topicU)
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatalf("setup: B's record write never reached its hold")
			}
			unsubscribed := 0
			if removal {
				unsubscribed = testerUnsubscribe(c.a, s.id, topicX)
			}
			close(release)
			got := testwait.Receive(t, "B's answer", answer)
			topics, found := testerRecordTopics(t, c.a.known, s.id)
			row := testerRowTopics(t, c.url, s.id)
			t.Logf("OBSERVE %s: a's unsubscribe answered %d; B answered %d %s; the row holds %v; the record holds %v (found %t); b logged the record-stands WARN %d",
				name, unsubscribed, got.Code, strings.TrimSpace(firstLine(got.Body.String())), row, topics, found, b.logCount("the record that stands names this registration's principal", s.id))
			if removal && unsubscribed != http.StatusOK {
				t.Fatalf("setup: a's unsubscribe answered %d", unsubscribed)
			}
			if got.Code == http.StatusOK && slices.Contains(row, topicU) && (!found || !slices.Contains(topics, topicU)) {
				t.Errorf("B answered 200 and the row holds %v, but the record holds %v (found %t); want %s", row, topics, found, topicU)
			}
			if found && removal && slices.Contains(topics, topicX) {
				t.Errorf("the record holds %v; want no %s, which a unsubscribed", topics, topicX)
			}
		})
	}
}

func testerRowTopicsOf(entry natsgo.KeyValueEntry) []string {
	if entry == nil {
		return nil
	}
	var row struct {
		Topics []string `json:"topics"`
	}
	_ = json.Unmarshal(entry.Value(), &row)
	return row.Topics
}
