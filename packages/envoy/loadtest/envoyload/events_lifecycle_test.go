package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// lifecycleWorld is makerWorld with what the lifecycle makers act through besides
// (LifecycleSessions): each listener's routes a maker calls, the registry's read of a session's
// state, the send, the role publish that keeps a copy and the role claim whose walk ends each kept
// copy, on the bubble's clock, with the listener's own count of each event beside them. A session
// reads unresponsive from liveWindow after its last registration and is reaped at goneHorizon;
// the fan-out skips each follower of a stored topic message that reads unresponsive; a nak earns a
// copy of its message 1 s later. Its knobs make the faults the rows need.
type lifecycleWorld struct {
	*makerWorld
	liveWindow, goneHorizon, keepWindow time.Duration

	run      map[string]bool
	reapedAt map[string]time.Time
	keys     map[string]bool
	copies   map[string][]*lifecycleCopy
	holders  map[string]string

	// The listener's counts: sends stored for an unresponsive recipient, fan-out skips, reaps,
	// naks, expiries and dead letters.
	sendsCounted, skips, reaps, naks, expired, deadLetters int

	duplicateStored  bool
	noReaper         bool
	noCopyAfterNak   bool
	noDeadLetter     bool
	claimantTakesBtw bool
}

// lifecycleCopy is a copy the world's listener kept for a role: its sender, the delivery mode its
// payload asks for, the end of its window, and whether a walk ended it.
type lifecycleCopy struct {
	sender, mode string
	until        time.Time
	ended        bool
}

func newLifecycleWorld() *lifecycleWorld {
	w := &lifecycleWorld{makerWorld: newMakerWorld(), liveWindow: 5 * time.Minute, goneHorizon: 14 * time.Minute, keepWindow: 30 * time.Second,
		run: map[string]bool{}, reapedAt: map[string]time.Time{}, keys: map[string]bool{}, copies: map[string][]*lifecycleCopy{}, holders: map[string]string{}}
	w.keepAlive = 90 * time.Second
	return w
}

// context is the world's event context, whose session driver is the world itself.
func (w *lifecycleWorld) context() *EventContext {
	e := w.makerWorld.context()
	e.Sessions, e.StoreMessages = w, w.storeMessages
	return e
}

// state is session id's state as the world's registry reads it, which reaps a session past its gone
// horizon, deleting its consumer. Under mu.
func (w *lifecycleWorld) state(id string) string {
	if _, reaped := w.reapedAt[id]; reaped {
		return registryGone
	}
	age := time.Since(w.lastRegistered[id])
	switch {
	case age >= w.goneHorizon && !w.noReaper:
		at := w.lastRegistered[id].Add(w.goneHorizon)
		w.reapedAt[id] = at
		w.reaps++
		w.consumers[id] = false
		w.advisories = append(w.advisories, AdvisoryObservation{Event: AdvisoryDeleted, ConsumerAdvisory: ConsumerAdvisory{Stream: bus.Stream, Consumer: "s-" + id, Action: "delete", Timestamp: at}})
		return registryGone
	case age >= w.liveWindow:
		return registryUnresponsive
	}
	return "live"
}

// storeMessages is the event context's StoreMessages: makerWorld's, and each frame its session
// answered nak earns a copy of its message 1 s later, unless noCopyAfterNak is set.
func (w *lifecycleWorld) storeMessages(ctx context.Context, ids []string, count int) ([]MovedMessage, error) {
	stored, err := w.makerWorld.storeMessages(ctx, ids, count)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range stored {
		for _, f := range w.frames {
			if f.SessionID == m.SessionID && f.StreamSeq == m.Stored.StreamSeq && f.AnswerWord == bus.RelayReplyNak {
				w.nakked(m.SessionID, m.Stored.StreamSeq)
			}
		}
	}
	return stored, err
}

// nakked counts session id's nak of seq, as its consumer's -NAK, and sends it a copy of the message
// 1 s later, which it answers by its policy then. Under mu.
func (w *lifecycleWorld) nakked(id string, seq uint64) {
	w.naks++
	w.acks = append(w.acks, AckObservation{Kind: AckNegative, AckSubject: AckSubject{Stream: bus.Stream, Consumer: "s-" + id, StreamSeq: seq, Delivered: 1, ConsumerSeq: seq}})
	if w.noCopyAfterNak {
		return
	}
	w.pending = append(w.pending, makerWorldAction{at: time.Now().Add(time.Second), do: func() {
		word := w.word(w.specs[id].Policy)
		w.frame(id, seq, word)
		if word == bus.RelayReplyNak {
			w.nakked(id, seq)
		}
	}})
}

// Publish is makerWorld's, and the fan-out of each message skips each follower of its subject the
// registry reads unresponsive.
func (w *lifecycleWorld) Publish(ctx context.Context, subject string, count int) ([]StoredMessage, error) {
	stored, err := w.makerWorld.Publish(ctx, subject, count)
	w.mu.Lock()
	defer w.mu.Unlock()
	for range stored {
		for id, spec := range w.specs {
			if slices.Contains(spec.Topics, subject) && w.state(id) == registryUnresponsive {
				w.skips++
			}
		}
	}
	return stored, err
}

func (w *lifecycleWorld) StartKept(ctx context.Context, spec SessionSpec) error {
	if err := w.StartSession(ctx, spec); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.run[spec.ID] = true
	return nil
}

// ClaimRole gives role to id, whose walk ends each copy kept for it: one past its window with an
// expiry and a dead letter, one whose mode the claimant does not take with a dead letter, and
// forwards any other to the claimant. noDeadLetter stores no dead letter.
func (w *lifecycleWorld) ClaimRole(_ context.Context, id, role string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	if _, ok := w.specs[id]; !ok {
		return errors.New("unknown session")
	}
	w.holders[role] = id
	w.act("claim %s %s", id, role)
	for _, c := range w.copies[role] {
		if c.ended {
			continue
		}
		c.ended = true
		switch {
		case !time.Now().Before(c.until):
			w.expired++
		case c.mode != "" && !(c.mode == deadLetterMode && w.claimantTakesBtw):
		default:
			w.frame(id, w.store("notifications.agent."+id).StreamSeq, w.word(w.specs[id].Policy))
			continue
		}
		if w.noDeadLetter {
			continue
		}
		w.deadLetters++
		letter := w.store("notifications.agent." + c.sender)
		if spec, ok := w.specs[c.sender]; ok {
			w.frame(c.sender, letter.StreamSeq, w.word(spec.Policy))
		}
	}
	return nil
}

// ListenerRequest answers the routes the lifecycle makers call at instance: the registry's read of
// a session, a send and a role publish.
func (w *lifecycleWorld) ListenerRequest(_ context.Context, instance string, build func(listenerURL, bearer string) (*http.Request, error)) (RefusalAnswer, error) {
	r, err := build("http://"+instance, "bearer")
	if err != nil {
		return RefusalAnswer{}, err
	}
	var body []byte
	if r.Body != nil {
		if body, err = io.ReadAll(r.Body); err != nil {
			return RefusalAnswer{}, err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	answer := func(status int, v any) (RefusalAnswer, error) {
		data, err := json.Marshal(v)
		return RefusalAnswer{At: time.Now(), Status: status, Body: string(data)}, err
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		state := w.state(id)
		w.act("registry %s %s", id, state)
		if state == registryGone {
			return answer(http.StatusNotFound, map[string]string{"error": "no live session " + id, "state": state})
		}
		return answer(http.StatusOK, map[string]string{"session_id": id, "state": state})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send listenerwire.SendRequest
		if err := json.Unmarshal(body, &send); err != nil {
			return answer(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		state := w.state(send.TargetSession)
		duplicate := send.IdempotencyKey != "" && w.keys[send.IdempotencyKey]
		w.keys[send.IdempotencyKey] = send.IdempotencyKey != ""
		if w.duplicateStored {
			duplicate = false
		}
		if !duplicate {
			seq := w.store("notifications.agent." + send.TargetSession).StreamSeq
			if spec, ok := w.specs[send.TargetSession]; ok && w.consumers[send.TargetSession] && !spec.Policy.Absent {
				w.frame(send.TargetSession, seq, w.word(spec.Policy))
			}
			if state == registryUnresponsive {
				w.sendsCounted++
			}
		}
		w.act("send %s duplicate=%t", send.TargetSession, duplicate)
		return answer(http.StatusOK, listenerwire.SendResponse{Recipient: send.TargetSession, RecipientState: listenerwire.SessionState(state), State: "connected", Duplicate: duplicate})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var publish listenerwire.PublishRequest
		if err := json.Unmarshal(body, &publish); err != nil {
			return answer(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		role, ok := strings.CutPrefix(publish.Topic, contracts.RoleTopicPrefix)
		if !ok || w.holders[role] != "" {
			return answer(http.StatusOK, listenerwire.PublishResponse{})
		}
		c := &lifecycleCopy{sender: publish.SourceSession, until: time.Now().Add(w.keepWindow)}
		if publish.Payload != nil {
			var payload struct {
				Delivery struct {
					Mode string `json:"mode"`
				} `json:"delivery"`
			}
			_ = json.Unmarshal([]byte(*publish.Payload), &payload)
			c.mode = payload.Delivery.Mode
		}
		w.copies[role] = append(w.copies[role], c)
		w.act("keep %s %s", role, c.mode)
		return answer(http.StatusAccepted, listenerwire.PublishResponse{Kept: true, KeptReason: "unclaimed", KeptUntil: c.until.UnixMilli()})
	}
	return answer(http.StatusNotFound, map[string]string{"error": "no route " + r.Method + " " + r.URL.Path})
}

// lifecycleFeedValue is the value record's feeds give series with labels, failing the test where
// they give none.
func lifecycleFeedValue(t *testing.T, record EventRecord, series string, labels ...string) float64 {
	t.Helper()
	want := countFeed(series, 0, labels...)
	for _, f := range makerField[[]LifecycleFeed](t, record, "feeds") {
		if f.Series == series && fmt.Sprint(f.Labels) == fmt.Sprint(want.Labels) && f.Value != nil {
			return *f.Value
		}
	}
	t.Fatalf("%s feeds no value of %s%v: %+v", record.Name, series, want.Labels, record.Fields["feeds"])
	return 0
}

// keepUnresponsive runs keep_owed_recipient with state unresponsive on e, and answers its session.
func keepUnresponsive(t *testing.T, e *EventContext) string {
	t.Helper()
	record, err := runMakerEvent(e, "keep_owed_recipient", map[string]any{"state": "unresponsive", "messages": 2})
	if err != nil {
		t.Fatal(err)
	}
	return makerField[string](t, record, "session_id")
}

// registrationsOf is how many registrations of session id the world's listeners answered.
func (w *lifecycleWorld) registrationsOf(id string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	n := 0
	for _, r := range w.registrations {
		if r.SessionID == id {
			n++
		}
	}
	return n
}

func TestKeepOwedRecipientOwesItsMessagesInItsState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		state         string
		messages      int
		held          bool
		registrations func(int) bool
	}{
		{"unresponsive", 2, true, func(n int) bool { return n == 1 }},
		{"live", 3, false, func(n int) bool { return n >= 4 }},
	} {
		t.Run(row.state, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerDoneOnly)
				record, err := runMakerEvent(e, "keep_owed_recipient", map[string]any{"state": row.state, "messages": row.messages})
				requireFaultRecordSchema(t, "keep_owed_recipient_event", record)
				if err != nil {
					t.Fatal(err)
				}
				id, topic := makerField[string](t, record, "session_id"), makerField[string](t, record, "topic")
				spec := w.specs[id]
				if !w.run[id] || w.held[id] != row.held || !spec.Policy.Silent || !slices.Equal(spec.Topics, []string{topic}) || spec.Listener != "r0" {
					t.Fatalf("the recipient %s: of the run %t, held %t, spec %+v, want a silent session of the run at r0 following %s alone, held %t", id, w.run[id], w.held[id], spec, topic, row.held)
				}
				owed := makerField[[]owedMessage](t, record, "owed")
				for _, m := range owed {
					if m.Subject != "notifications.agent."+id || m.FramedAt == nil || slices.ContainsFunc(w.frames, func(f FrameTranscript) bool { return f.SessionID == id && f.AnswerWord != "" }) {
						t.Fatalf("owed %+v: want each on %s's own subject, framed and answered with nothing", m, id)
					}
				}
				feeds := makerField[[]LifecycleFeed](t, record, "feeds")
				if len(owed) != row.messages || len(feeds) != 1 || feeds[0].Series != owedOldestSeries || feeds[0].Labels["recipient_state"] != row.state || feeds[0].Value != nil {
					t.Fatalf("owed %d, feeds %+v: want %d owed and the %s owed age, read from the recipient's transcripts", len(owed), feeds, row.messages, row.state)
				}
				// Six minutes, read each minute as a run's scrapes read: a live recipient's
				// heartbeats keep it live, and a held one goes unresponsive at its live window.
				for range 6 {
					time.Sleep(time.Minute)
					w.registrationsOf(id)
				}
				n := w.registrationsOf(id)
				w.mu.Lock()
				state := w.state(id)
				w.mu.Unlock()
				if state != row.state || !row.registrations(n) {
					t.Fatalf("6 minutes on the recipient reads %s after %d registrations, want %s", state, n, row.state)
				}
				_, err = unresponsiveRecipients(w.context(), "a later step's event")
				if (err == nil) != row.held {
					t.Fatalf("a later step's event context finds the run's unresponsive recipients: %v; want them where the recipient is held (%t)", err, row.held)
				}
			})
		})
	}
	for _, row := range []struct {
		name   string
		params map[string]any
		wants  string
	}{
		{"a state of neither kind is refused", map[string]any{"messages": 2}, "state"},
		{"a live recipient owing nothing is refused", map[string]any{"state": "live", "messages": 0}, "messages is 0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				record, err := runMakerEvent(w.context(), "keep_owed_recipient", row.params)
				makerFailed(t, record, err, row.wants)
			})
		})
	}
	t.Run("a driver without the lifecycle extension is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			record, err := runMakerEvent(w.context(), "keep_owed_recipient", map[string]any{"state": "unresponsive"})
			makerFailed(t, record, err, "LifecycleSessions")
		})
	})
}

func TestSendsToAnUnresponsiveRecipientCountOnlyThoseStoredForIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *lifecycleWorld)
		wait  time.Duration
		wants string
	}{
		{"five sends with two duplicates count three", nil, 6 * time.Minute, ""},
		{"a recipient still live is refused", nil, time.Minute, "unresponsive"},
		{"a duplicate the listener stores again fails", func(w *lifecycleWorld) { w.duplicateStored = true }, 6 * time.Minute, "duplicate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerDoneOnly)
				id := keepUnresponsive(t, e)
				if row.knob != nil {
					row.knob(w)
				}
				time.Sleep(row.wait)
				record, err := runMakerEvent(e, "sends_unresponsive", map[string]any{"sends": 5, "duplicates": 2})
				requireFaultRecordSchema(t, "sends_unresponsive_event", record)
				if got := lifecycleFeedValue(t, record, sendsUnresponsiveSeries); got != float64(w.sendsCounted) {
					t.Fatalf("the record counts %g sends stored for an unresponsive recipient, the listener %d", got, w.sendsCounted)
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				answers := makerField[[]unresponsiveSend](t, record, "answers")
				repeats := 0
				for _, a := range answers {
					if a.Target != id || a.Answer.Status != http.StatusOK || a.Duplicate != a.Repeat {
						t.Fatalf("send %+v, want a 200 to %s, a duplicate exactly where it repeats a key", a, id)
					}
					if a.Repeat {
						repeats++
						if !slices.ContainsFunc(answers, func(o unresponsiveSend) bool { return !o.Repeat && o.IdempotencyKey == a.IdempotencyKey }) {
							t.Fatalf("the repeat %s names no earlier send's key", a.IdempotencyKey)
						}
					}
				}
				if len(answers) != 5 || repeats != 2 || makerField[int](t, record, "counted") != 3 || w.sendsCounted != 3 {
					t.Fatalf("%d sends, %d repeats, %d counted (the listener %d), want 5, 2 and 3", len(answers), repeats, record.Fields["counted"], w.sendsCounted)
				}
				if stored := makerField[[]lifecycleStored](t, record, "stored"); len(stored) != 3 || stored[0].Subject != "notifications.agent."+id {
					t.Fatalf("stored %+v, want 3 messages on %s's own subject", stored, id)
				}
			})
		})
	}
	t.Run("with no unresponsive recipient of keep_owed_recipient it is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newLifecycleWorld()
			e := w.context()
			if _, err := runMakerEvent(e, "keep_owed_recipient", map[string]any{"state": "live"}); err != nil {
				t.Fatal(err)
			}
			record, err := runMakerEvent(e, "sends_unresponsive", map[string]any{"sends": 2, "duplicates": 1})
			makerFailed(t, record, err, "keep_owed_recipient")
		})
	})
	t.Run("as many duplicates as sends are refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newLifecycleWorld()
			e := w.context()
			record, err := runMakerEvent(e, "sends_unresponsive", map[string]any{"sends": 2, "duplicates": 2})
			makerFailed(t, record, err, "duplicates")
		})
	})
}

func TestEachTopicDeliveryToAnUnresponsiveFollowerIsCountedSkipped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		wait  time.Duration
		wants string
	}{
		{"four messages on the recipient's topic count four", 6 * time.Minute, ""},
		{"a follower still live is refused", time.Minute, "unresponsive"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerDoneOnly)
				id := keepUnresponsive(t, e)
				topic := w.specs[id].Topics[0]
				time.Sleep(row.wait)
				record, err := runMakerEvent(e, "fanout_unresponsive", map[string]any{"messages": 4})
				requireFaultRecordSchema(t, "fanout_unresponsive_event", record)
				if got := lifecycleFeedValue(t, record, fanoutUnresponsiveSeries); got != float64(w.skips) {
					t.Fatalf("the record counts %g skipped deliveries, the listener %d", got, w.skips)
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				published := makerField[[]lifecycleStored](t, record, "published")
				if len(published) != 4 || w.skips != 4 || slices.ContainsFunc(published, func(m lifecycleStored) bool { return m.Subject != topic }) {
					t.Fatalf("published %+v with %d skips, want 4 on %s, each skipped", published, w.skips, topic)
				}
				makerBefore(t, w.makerWorld, "registry "+id+" unresponsive", "publish "+topic)
			})
		})
	}
}

func TestReapSessionsWaitsForTheReaperAtTheGoneHorizon(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *lifecycleWorld)
		wait  time.Duration
		wants string
	}{
		{"two silenced sessions reaped at the horizon count two", nil, 15 * time.Minute, ""},
		{"an await before the horizon fails", nil, 6 * time.Minute, "gone"},
		{"a listener whose reaper deletes nothing fails", func(w *lifecycleWorld) { w.noReaper = true }, 15 * time.Minute, "gone"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerDoneOnly)
				if row.knob != nil {
					row.knob(w)
				}
				silenced, err := runMakerEvent(e, "reap_sessions", map[string]any{"sessions": 2})
				requireFaultRecordSchema(t, "reap_sessions_event", silenced)
				if err != nil {
					t.Fatal(err)
				}
				ids := []string{}
				for _, s := range makerField[[]reapedSession](t, silenced, "silenced") {
					ids = append(ids, s.SessionID)
					if !w.run[s.SessionID] || !w.held[s.SessionID] || len(w.specs[s.SessionID].Topics) != 0 {
						t.Fatalf("%s: of the run %t, held %t, topics %v, want a held direct-only session of the run", s.SessionID, w.run[s.SessionID], w.held[s.SessionID], w.specs[s.SessionID].Topics)
					}
				}
				if len(ids) != 2 || lifecycleFeedValue(t, silenced, sessionsReapedSeries) != 0 {
					t.Fatalf("silenced %v counting %v reaped, want 2 sessions and none reaped yet", ids, silenced.Fields["reaped"])
				}
				time.Sleep(row.wait)
				record, err := runMakerEvent(e, "reap_sessions", map[string]any{"await": true})
				requireFaultRecordSchema(t, "reap_sessions_event", record)
				if got := lifecycleFeedValue(t, record, sessionsReapedSeries); got != float64(w.reaps) || lifecycleFeedValue(t, record, sessionEndsSeries, "how", "reaped") != got {
					t.Fatalf("the record counts %g reaped, the listener %d", got, w.reaps)
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range makerField[[]reapedSession](t, record, "silenced") {
					if r.Gone == nil || r.Gone.State != registryGone || r.Gone.Answer.Status != http.StatusNotFound || r.ConsumerDeleted == nil || r.GoneAt == nil {
						t.Fatalf("%s: gone %+v, consumer deleted %+v, want the registry's 404 naming it gone and its consumer's DELETED advisory", r.SessionID, r.Gone, r.ConsumerDeleted)
					}
				}
				again, err := runMakerEvent(e, "reap_sessions", map[string]any{"await": true})
				makerFailed(t, again, err, "not reaped yet")
			})
		})
	}
	t.Run("an event that names both sessions and await is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newLifecycleWorld()
			e := w.context()
			record, err := runMakerEvent(e, "reap_sessions", map[string]any{"sessions": 1, "await": true})
			makerFailed(t, record, err, "await names no sessions")
		})
	})
}

func TestANakRecipientAnswersEachMessageNakOnceAndThenDone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *lifecycleWorld)
		wants string
	}{
		{"four messages answered nak once each, then done", nil, ""},
		{"a relay that sends no copy after a nak fails", func(w *lifecycleWorld) { w.noCopyAfterNak = true }, "done"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerDoneOnly)
				if row.knob != nil {
					row.knob(w)
				}
				record, err := runMakerEvent(e, "nak_recipient", map[string]any{"messages": 4})
				requireFaultRecordSchema(t, "nak_recipient_event", record)
				if got := lifecycleFeedValue(t, record, deliveryOutcomesSeries, "outcome", "nak"); got != float64(w.naks) || lifecycleFeedValue(t, record, relayRepliesSeries, "word", "nak") != got {
					t.Fatalf("the record counts %g naks, the listener %d", got, w.naks)
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				seqs := makerField[[]uint64](t, record, "stream_seqs")
				var nakked []uint64
				for _, f := range makerField[[]nakFrame](t, record, "nak_frames") {
					nakked = append(nakked, f.StreamSeq)
				}
				if len(seqs) != 4 || !slices.Equal(nakked, seqs) || w.naks != 4 || makerField[int](t, record, "done") != 4 || makerField[int](t, record, "tap_naks") != 4 {
					t.Fatalf("naks of %v for %v, %d done, the tap's %v, the listener's %d: want each of 4 nakked once and then done", nakked, seqs, record.Fields["done"], record.Fields["tap_naks"], w.naks)
				}
			})
		})
	}
}

func TestKeptCopiesPastTheirWindowEachExpireWithADeadLetter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *lifecycleWorld)
		wants string
	}{
		{"three copies past a short window each expire with a dead letter", nil, ""},
		{"a listener that keeps a copy for its hour is refused", func(w *lifecycleWorld) { w.keepWindow = time.Hour }, "roleKeepWindowBuild"},
		{"a walk that stores no dead letter fails", func(w *lifecycleWorld) { w.noDeadLetter = true }, "dead letters"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerDoneOnly)
				if row.knob != nil {
					row.knob(w)
				}
				record, err := runMakerEvent(e, "expire_kept_copies", map[string]any{"copies": 3})
				requireFaultRecordSchema(t, "expire_kept_copies_event", record)
				if got := lifecycleFeedValue(t, record, deliveryOutcomesSeries, "outcome", "expired"); got != float64(w.expired) || lifecycleFeedValue(t, record, deliveryExpiriesSeries, "reason", "kept_hour") != got {
					t.Fatalf("the record counts %g expiries, the listener %d", got, w.expired)
				}
				if got := lifecycleFeedValue(t, record, deliveryOutcomesSeries, "outcome", "dead_letter"); got != float64(w.deadLetters) {
					t.Fatalf("the record counts %g dead letters, the listener %d", got, w.deadLetters)
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					if row.wants == "roleKeepWindowBuild" && slices.ContainsFunc(w.acted(), func(a string) bool { return strings.HasPrefix(a, "claim ") }) {
						t.Fatal("the maker claimed the role though its copies outlast the settle bound")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				claimed := makerField[time.Time](t, record, "claimed_at")
				for _, p := range makerField[[]keptCopyPublish](t, record, "publishes") {
					if p.Answer.Status != http.StatusAccepted || !p.Kept || p.KeptUntil == nil || claimed.Before(*p.KeptUntil) {
						t.Fatalf("publish %+v, claimed at %s: want each copy kept and the claim past its window", p, claimed)
					}
				}
				sender := makerField[string](t, record, "sender")
				letters := makerField[[]lifecycleStored](t, record, "dead_letter_messages")
				if makerField[int](t, record, "expired") != 3 || w.expired != 3 || len(letters) != 3 || letters[0].Subject != "notifications.agent."+sender {
					t.Fatalf("expired %v (the listener %d), dead letters %+v, want 3 each on %s's own subject", record.Fields["expired"], w.expired, letters, sender)
				}
			})
		})
	}
}

func TestKeptCopiesTheClaimantsModeRefusesEachEndWithADeadLetter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *lifecycleWorld)
		wants string
	}{
		{"three copies asking for a mode the claimant lacks each end with a dead letter", nil, ""},
		{"a claimant that takes the mode is handed the copies and fails", func(w *lifecycleWorld) { w.claimantTakesBtw = true }, "dead letters"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerDoneOnly)
				if row.knob != nil {
					row.knob(w)
				}
				record, err := runMakerEvent(e, "dead_letters", map[string]any{"letters": 3})
				requireFaultRecordSchema(t, "dead_letters_event", record)
				if got := lifecycleFeedValue(t, record, deliveryOutcomesSeries, "outcome", "dead_letter"); got != float64(w.deadLetters) || lifecycleFeedValue(t, record, roleDeadLettersSeries, "result", "stored") != got {
					t.Fatalf("the record counts %g dead letters, the listener %d", got, w.deadLetters)
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				role := makerField[string](t, record, "role")
				if w.expired != 0 || w.deadLetters != 3 || makerField[int](t, record, "dead_letters") != 3 || len(w.copies[role]) != 3 {
					t.Fatalf("%d expired and %d dead letters of %d copies, want none expired and 3 dead letters", w.expired, w.deadLetters, len(w.copies[role]))
				}
				for _, c := range w.copies[role] {
					if c.mode != deadLetterMode {
						t.Fatalf("a copy asks for mode %q, want %s", c.mode, deadLetterMode)
					}
				}
				makerBefore(t, w.makerWorld, "keep "+role, "claim ")
			})
		})
	}
}
