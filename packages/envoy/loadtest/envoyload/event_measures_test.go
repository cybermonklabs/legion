package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type movingLeader struct {
	eventTestNATS
	now     func() time.Time
	keeps   time.Duration
	movedAt time.Time
	killed  []string
}

func (n *movingLeader) MoveStreamLeader(ctx context.Context, server string) (string, error) {
	n.movedAt = n.now()
	return n.eventTestNATS.MoveStreamLeader(ctx, server)
}

func (n *movingLeader) StreamLeadership(ctx context.Context) (StreamLeadership, error) {
	leads, err := n.eventTestNATS.StreamLeadership(ctx)
	if n.keeps > 0 && n.now().Sub(n.movedAt) >= n.keeps {
		leads.Stream = "nats-1"
	}
	return leads, err
}

func (n *movingLeader) KillServer(ctx context.Context, server string) error {
	leads, _ := n.StreamLeadership(ctx)
	n.killed = append(n.killed, fmt.Sprintf("%s after %s, led by %s", server, n.now().Sub(n.movedAt), leads.Stream))
	return n.eventTestNATS.KillServer(ctx, server)
}

func TestAServerIsKilledOnlyWhileItLeadsTheStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		keeps time.Duration
		want  []string
	}{
		{"it keeps the leadership", 0, []string{"nats-0 after 10s, led by nats-0"}},
		{"it loses the leadership before the kill", 9 * time.Second, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, 1)
			nodes := &movingLeader{eventTestNATS: eventTestNATS{s}, now: e.now, keeps: row.keeps}
			e.NATSController = nodes
			record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "kill_nats_server", Params: map[string]any{"server": "nats-0", "down_for": "1s"}})
			if !slices.Equal(nodes.killed, row.want) || (err == nil) != (row.want != nil) {
				t.Fatalf("the kills are %q (%v), want %q", nodes.killed, err, row.want)
			}
			led := map[string]any{"stream_leader_before": "nats-1", "stream_leader_at_kill": "nats-0", "stream_leader_after": "nats-1", "led_meta_group": false}
			if row.want == nil {
				led["stream_leader_at_kill"], led["stream_leader_after"] = "nats-1", nil
			}
			for field, want := range led {
				if got := record.Fields[field]; got != want {
					t.Errorf("%s is %v, want %v", field, got, want)
				}
			}
		})
	}
}

func TestAReconnectIsTimedToTheMessageStoredWhileEverySessionWasClosed(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{0, 300 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newEventTestContext(t, 3)
				e.Now, e.Sleep, s.now, e.SettleBound = nil, nil, time.Now, time.Second
				s.deliversAfter = delay
				store := e.StoreForEach
				e.StoreForEach = func(ctx context.Context, via, ids []string, then func(context.Context, int) error) ([]MovedMessage, error) {
					if len(s.closed) != 3 || len(ids) != 3 || then != nil {
						t.Errorf("messages for %v are stored while %v are closed, want one for each of 3 closed sessions", ids, s.closed)
					}
					return store(ctx, via, ids, then)
				}
				record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "reconnect_all"})
				if err != nil {
					t.Fatal(err)
				}
				if record.Fields["messages_waiting"] != 3 || len(record.Observations) != 3 {
					t.Fatalf("the record is %+v with %d observations, want 3 sessions that a message waited for", record.Fields, len(record.Observations))
				}
				for _, observation := range record.Observations {
					if observation.StreamSeq == nil || observation.MS == nil || *observation.MS != float64(delay/time.Millisecond) {
						t.Errorf("%s: %s, want its waiting message after %s", observation.SessionID, workloadRaw(observation), delay)
					}
				}
			})
		})
	}
}

func TestAReplicaKillIsTimedToTheMessageStoredAfterIt(t *testing.T) {
	t.Parallel()
	e, _, _ := newEventTestContext(t, 0)
	killed := e.now()
	at := func(ms int) time.Time { return killed.Add(time.Duration(ms) * time.Millisecond) }
	record := EventRecord{Name: "kill_delivering_replica", Fields: map[string]any{},
		Observations: []SessionTiming{{SessionID: "s0", ListenerInstance: "r1", OriginAt: &killed, StreamSeq: new(uint64(7)), StoredAt: new(at(1))}}}
	completeKillTimings(&record, []FrameTranscript{
		{SessionID: "s0", ListenerInstance: "r0", StreamSeq: 3, StoredAt: at(-1000), ReceivedAt: at(1)},
		{SessionID: "s0", ListenerInstance: "r1", StreamSeq: 4, StoredAt: at(-900), ReceivedAt: at(100)},
		{SessionID: "s0", ListenerInstance: "r1", StreamSeq: 7, StoredAt: at(1), ReceivedAt: at(300)},
	}, at(1000))
	if observation := record.Observations[0]; observation.MS == nil || *observation.MS != 300 {
		t.Fatalf("the next delivery is %s, want the receipt of the message stored after the kill, 300 ms after it", workloadRaw(observation))
	}
}

func TestAReplicasKillIsTheStartOfItsSessionsNextDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, s, r := newRunningTestContext(t, 6)
		r.samplesFor, s.deliversAfter, e.SettleBound = 300*time.Millisecond, 200*time.Millisecond, 10*time.Second
		began := time.Now()
		record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "kill_delivering_replica", Params: map[string]any{"machine_id": "m0"}})
		if err != nil {
			t.Fatal(err)
		}
		if killed, _ := record.Fields["killed_at"].(time.Time); !killed.Equal(began.Add(300*time.Millisecond)) || len(record.Observations) != 2 {
			t.Fatalf("the replica of %d sessions was killed at %v, want 2 sessions and 300 ms after the event's start at %v", len(record.Observations), killed, began)
		}
		for _, observation := range record.Observations {
			if observation.MS == nil || *observation.MS != 200 {
				t.Errorf("the next delivery is %s, want one 200 ms after the kill", workloadRaw(observation))
			}
		}
	})
}

func TestAMovedSessionsNextDeliveryRunsFromItsOwnMessageToItsNewListener(t *testing.T) {
	t.Parallel()
	e, s, _ := newEventTestContext(t, 0)
	start := e.now()
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	e.SettleBound = 10 * time.Second
	s.frames = []FrameTranscript{
		{SessionID: "s0", ListenerInstance: "old", StreamSeq: 1, ReceivedAt: at(50)},
		{SessionID: "s0", ListenerInstance: "new", StreamSeq: 1, ReceivedAt: at(200)},
		{SessionID: "s1", ListenerInstance: "new", StreamSeq: 2, ReceivedAt: at(1300)},
	}
	missing, ms, err := e.waitMovedFrames(t.Context(), []SessionSpec{{ID: "s0", Listener: "new"}, {ID: "s1", Listener: "new"}}, []MovedMessage{
		{SessionID: "s0", Stored: StoredMessage{StreamSeq: 1, StoredAt: start}},
		{SessionID: "s1", Stored: StoredMessage{StreamSeq: 2, StoredAt: at(1000)}},
	})
	if err != nil || missing != 0 || !slices.Equal(ms, []float64{200, 300}) {
		t.Fatalf("the next deliveries took %v ms with %d missing (%v), want 200 and 300", ms, missing, err)
	}
}

func TestAnAnswerIsTimedFromItsSendWhereItWasDueEarlier(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, _ := timingTestWorkload(t)
		due := time.Now()
		time.Sleep(2 * time.Second)
		sent := time.Now()
		ctx := context.WithValue(context.WithValue(t.Context(), answerScopeKey{}, answerScope{"late", 0}), scheduledAtKey{}, due)
		if err := timingTestRequest(t, w, timingTestTransport{sleep: time.Sleep}, ctx, "/v1/messages/send?delay=40ms", `{"target_session":"late"}`); err != nil {
			t.Fatal(err)
		}
		if answer := w.answers[0]; len(w.answers) != 1 || answer.MS != 40 || !answer.StartedAt.Equal(sent) || answer.ScheduledAt == nil || !answer.ScheduledAt.Equal(due) {
			t.Fatalf("the answers are %s, want one that took 40 ms from its send at %v and was due at %v", workloadRaw(w.answers), sent, due)
		}
	})
}

func TestARevocationIsSentToOnEachPathFromBeforeItUntilAfterIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, s, _ := newEventTestContext(t, 3)
		e.Now, e.Sleep, s.now = nil, nil, time.Now
		revokedAt := map[string]time.Time{}
		e.RevokeCredential = func(_ context.Context, id string) ([]EventEvidence, error) {
			time.Sleep(700 * time.Millisecond)
			s.log("revoke " + id)
			revokedAt[id] = time.Now()
			return nil, nil
		}
		record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "revoke_credential", Params: map[string]any{"sessions": 2}})
		if err != nil {
			t.Fatal(err)
		}
		var sent []PathMessage
		if err := evidenceList(record.Evidence).read("sent_on_paths", &sent); err != nil {
			t.Fatal(err)
		}
		sessions := record.Fields["sessions"].([]R3RevokedSession)
		if len(sessions) != 2 {
			t.Fatalf("the event revoked %d sessions, want 2", len(sessions))
		}
		for _, session := range sessions {
			if !session.RevokedAt.Equal(revokedAt[session.SessionID]) {
				t.Errorf("%s is recorded as revoked at %v, want %v, when the revocation had been made", session.SessionID, session.RevokedAt, revokedAt[session.SessionID])
			}
			for _, path := range sessionPathNames {
				var times []time.Time
				for _, message := range sent {
					if message.SessionID == session.SessionID && message.Path == path {
						times = append(times, message.Stored.StoredAt)
					}
				}
				if len(times) < 60 || times[0].After(session.RevokedAt.Add(-time.Second)) || times[len(times)-1].Before(session.RevokedAt.Add(5*time.Second-pathInterval)) {
					t.Fatalf("%s has %d messages on its %s path around its revocation at %s: %v", session.SessionID, len(times), path, session.RevokedAt, times)
				}
				for i := 1; i < len(times); i++ {
					if gap := times[i].Sub(times[i-1]); gap != pathInterval {
						t.Fatalf("%s has a gap of %s on its %s path, want %s", session.SessionID, gap, path, pathInterval)
					}
				}
				last, missed := *session.LastMessageByPath.on(path), *session.FirstMissedByPath.on(path)
				if last == nil || missed == nil || missed.Sub(*last) != pathInterval {
					t.Errorf("%s was cut off its %s path between %v and %v, want one interval of %s", session.SessionID, path, last, missed, pathInterval)
				}
			}
		}
	})
}

func TestEachPathOfARevokedSessionHasItsOwnLastMessageAndFirstMissedOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, s, _ := newEventTestContext(t, 3)
		e.Now, e.Sleep, s.now = nil, nil, time.Now
		ends := map[string]time.Duration{pathDirect: 1250 * time.Millisecond, pathRole: 250 * time.Millisecond, pathTopic: 2250 * time.Millisecond}
		e.RevokeCredential = func(_ context.Context, id string) ([]EventEvidence, error) {
			s.mu.Lock()
			s.pathEnds = map[string]time.Time{}
			for path, after := range ends {
				s.pathEnds[path] = time.Now().Add(after)
			}
			s.mu.Unlock()
			s.log("revoke " + id)
			return nil, nil
		}
		record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "revoke_credential", Params: map[string]any{"sessions": 1}})
		if err != nil {
			t.Fatal(err)
		}
		var sent []PathMessage
		if err := evidenceList(record.Evidence).read("sent_on_paths", &sent); err != nil {
			t.Fatal(err)
		}
		stream := &OfferedTracker{}
		for _, message := range sent {
			stream.stored = append(stream.stored, message.Stored)
		}
		check := func(when string) {
			session := record.Fields["sessions"].([]R3RevokedSession)[0]
			for _, path := range sessionPathNames {
				end := session.RevokedAt.Add(ends[path])
				last, missed := *session.LastMessageByPath.on(path), *session.FirstMissedByPath.on(path)
				if last == nil || missed == nil || !last.Before(end) || missed.Before(end) || missed.Sub(*last) != pathInterval {
					t.Errorf("%s, the %s path ends between %v and %v, want the last message before %v and the first missed one after it", when, path, last, missed, end)
				}
			}
		}
		check("at the event's end")
		completeRevocations(&record, s.Transcripts(), stream.path)
		check("at the step's end")
	})
}

type lostAcknowledgement struct {
	jetstream.JetStream
	mu     sync.Mutex
	calls  int
	active int
}

func (s *lostAcknowledgement) Publish(ctx context.Context, _ string, _ []byte, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.active++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()
	if call == 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &jetstream.PubAck{Sequence: uint64(call)}, nil
}

func TestTheFirstAcceptedProbeEndsTheOnesWithoutAnAcknowledgement(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, _ := timingTestWorkload(t)
		stream := &lostAcknowledgement{}
		w.js = stream
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		accepted, err := (workloadNodes{w}).WaitStreamAccepts(ctx)
		if err != nil || time.Since(start) != streamProbeInterval || accepted.AcceptedAt.Sub(start) != streamProbeInterval || stream.active != 0 {
			t.Fatalf("the wait took %s, with %d probes open and %+v accepted (%v); want the second probe's answer at %s", time.Since(start), stream.active, accepted, err, streamProbeInterval)
		}
	})
}

type muteStream struct {
	jetstream.JetStream
	mu         sync.Mutex
	open, most int
}

func (s *muteStream) Publish(ctx context.Context, _ string, _ []byte, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	s.mu.Lock()
	s.open++
	s.most = max(s.most, s.open)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.open--
		s.mu.Unlock()
	}()
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAStreamThatNeverAcceptsAgainEndsTheWaitForItAndTheProbes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, _ := timingTestWorkload(t)
		stream := &muteStream{}
		w.js = stream
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		start := time.Now()
		_, err := (workloadNodes{w}).WaitStreamAccepts(workContext{ctx})
		if took := time.Since(start); err == nil || took != leaderMoveBound || !strings.Contains(err.Error(), "stream "+bus.Stream+" accepted no recovery probe") {
			t.Errorf("the wait ended after %s with %v, want an error that says the stream accepted nothing within %s", took, err, leaderMoveBound)
		}
		if most := int(natsRequestLimit/streamProbeInterval) + 1; stream.open != 0 || stream.most > most {
			t.Errorf("%d probes were open at once and %d at the end, want at most %d, those of one request's %s, and none", stream.most, stream.open, most, natsRequestLimit)
		}
	})
}

type muteNATS struct {
	outageTestNATS
	nodes workloadNodes
}

func (n muteNATS) WaitStreamAccepts(ctx context.Context) (StreamAcceptance, error) {
	return n.nodes.WaitStreamAccepts(ctx)
}

func TestAServerKillEndsWithinItsDeclaredWaitsWhenTheStreamNeverAccepts(t *testing.T) {
	t.Parallel()
	for _, down := range []time.Duration{0, time.Minute, 10 * time.Minute} {
		t.Run(down.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, _ := timingTestWorkload(t)
				w.js = &muteStream{}
				e, s, _ := newLaneTestContext(t)
				e.NATSController = muteNATS{outageTestNATS{eventTestNATS{s}, 0, time.Second}, workloadNodes{w}}
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				record, err := RunEvent(workContext{ctx}, e, ScheduledEvent{Name: "kill_nats_server", Params: map[string]any{"server": "nats-0", "down_for": down.String()}})
				if err == nil || !strings.Contains(err.Error(), "stream "+bus.Stream+" accepted no recovery probe") {
					t.Errorf("the event ended with %v, want an error that says the stream accepted nothing", err)
				}
				killed, _ := record.Fields["killed_at"].(time.Time)
				if took := record.EndedAt.Sub(killed); took < down+leaderMoveBound || took > down+defaultNodeLostAfter+defaultReadyTimeout {
					t.Errorf("the event ended %s after the kill, want %s after the server's return at %s at the earliest, within the waits it declares after the kill", took, leaderMoveBound, down)
				}
			})
		})
	}
}

type fixedAnswer string

func (body fixedAnswer) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), Header: http.Header{}}, nil
}

func TestARegistrationWhoseAnswerDoesNotReadIsNotAccepted(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", "not json", `{"delivery":`} {
		client := &listenerclient.Client{URL: "http://listener.example", HTTP: &http.Client{Transport: fixedAnswer(body)}}
		if answer, err := client.Subscribe(t.Context(), listenerwire.SubscribeRequest{}); err == nil || answer != nil {
			t.Errorf("a 200 that holds %q is the registration %+v (%v)", body, answer, err)
		}
	}
}

func TestAnEventsMessagesCountAsLostAndAreNoOfferedLoad(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	message := func(seq uint64, control bool) StoredMessage {
		return StoredMessage{StreamSeq: seq, Subject: "notifications.agent.s0", Family: "agent", StoredAt: at, Control: control}
	}
	stored := []StoredMessage{message(1, false), message(2, true), message(3, true)}
	frames := []FrameTranscript{
		{SessionID: "s0", StreamSeq: 1, StoredAt: at, ReceivedAt: at.Add(time.Millisecond)},
		{SessionID: "s0", StreamSeq: 2, StoredAt: at, ReceivedAt: at.Add(time.Second)},
	}
	ledger := NewRecipientLedger()
	ledger.PutSession(SessionRecord{SessionID: "s0", State: SessionLive, ValidRow: true})
	count := DeliveryAccounting{}.CountStorageToReceipt(stored, ledger, frames)
	if count.Delivered != 2 || count.Lost != 1 {
		t.Errorf("the count is %+v, want the events' messages in it: 2 delivered and 1 lost", count)
	}
	if took := count.StorageToReceipt; took.Count != 1 || took.MaxMS == nil || *took.MaxMS != 1 {
		t.Errorf("the profile's storage-to-receipt times are %s, want its own message's 1 ms alone", workloadRaw(took))
	}
	tracker := NewOfferedTracker()
	tracker.stored = stored
	if offered := tracker.MeasureSteadyWindow(at, at.Add(time.Second)); offered.StoredPerSByFamily["agent"] != 1 {
		t.Errorf("the offered stores are %v, want the profile's one a second", offered.StoredPerSByFamily)
	}
}

type randomAnswer struct {
	err  error
	says string
}

func randomAnswers() []randomAnswer {
	refusal := func(status int, body string) error {
		return &listenerclient.Refusal{URL: "http://listener.example/v1", Status: status, Body: []byte(body)}
	}
	return []randomAnswer{
		{refusal(503, "service unavailable\n"), "webhook without its bus"},
		{refusal(503, "webhook body budget full\n"), "webhook over its own limit"},
		{refusal(503, `{"error":"the session consumer could not be read","reason":"consumer_error"}`), "registration without its bus"},
		{refusal(503, `{"error":"the list is being read again"}`), "unavailable"},
		{refusal(504, "gateway timeout"), "unavailable"},
		{refusal(500, "internal error"), "broken"},
		{refusal(400, "bad request"), "refused"},
		{refusal(401, "unknown credential"), "refused"},
		{refusal(403, "forbidden"), "refused"},
		{refusal(404, `{"error":"no live session"}`), "refused"},
		{fmt.Errorf("dial: %w", syscall.ECONNREFUSED), "gone"},
		{fmt.Errorf("read: %w", io.ErrUnexpectedEOF), "gone"},
		{fmt.Errorf("answer: %w", context.DeadlineExceeded), "gone"},
		{nats.ErrConsumerLeadershipChanged, "gone"},
		{nats.ErrNoResponders, "no bus"},
	}
}

func couldCause(event string, gone string, next []string, sessions []string, failed LoadError, says string) (caused, handOver bool) {
	httpStatus := !slices.Contains([]string{"gone", "no bus"}, says)
	noService := !slices.Contains([]string{"broken", "refused"}, says)
	registers := failed.Action == actionRegistration || failed.Action == actionKeepAlive
	chosen := failed.SessionID != nil && slices.Contains(sessions, *failed.SessionID)
	switch event {
	case "a NATS server":
		return noService, false
	case "a listener":
		if failed.Listener == nil || !noService {
			return false, false
		}
		return *failed.Listener == gone || slices.Contains(next, *failed.Listener), *failed.Listener != gone
	case "every connection":
		return noService && chosen && failed.Action == actionRegistration, false
	case "a credential":
		return httpStatus && chosen && (registers || failed.Action == actionChurn), false
	case "the authorization":
		return says == "no bus" || says == "registration without its bus" && registers || says == "webhook without its bus" && failed.Action == actionWebhook, false
	}
	return false, false
}

func TestAnEventExcusesExactlyTheRefusalsItCouldCause(t *testing.T) {
	t.Parallel()
	for _, seed := range []uint64{92858500, rand.Uint64()} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 0))
			pick := func(from ...string) string { return from[random.IntN(len(from))] }
			e, _, _ := newEventTestContext(t, 0)
			clock := &eventTestClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			e.Now, e.SettleBound = clock.Now, time.Minute
			start := clock.Now()
			pass := func(most int) { _ = clock.Sleep(t.Context(), time.Duration(1+random.IntN(most))*time.Millisecond) }

			type window struct {
				name, takes, gone string
				next, sessions    []string
				from, until       time.Time
			}
			var windows []window
			kinds, listeners := slices.Repeat([]string{"a NATS server", "a listener", "every connection", "a credential", "the authorization"}, 8), 0
			random.Shuffle(len(kinds), func(i, j int) { kinds[i], kinds[j] = kinds[j], kinds[i] })
			for i, takes := range kinds {
				pass(300)
				w := window{takes: takes, gone: pick("r0", "r1", "r2"), sessions: []string{pick("s0", "s1", "s2", "s3"), pick("s0", "s1", "s2", "s3")}}
				for _, replica := range e.Replicas {
					if replica.InstanceID != w.gone && random.IntN(2) == 0 {
						w.next = append(w.next, replica.InstanceID)
					}
				}
				w.name = map[string]string{"a NATS server": "kill_nats_server", "a listener": []string{"kill_delivering_replica", "rolling_restart"}[listeners%2],
					"every connection": "reconnect_all", "a credential": "revoke_credential", "the authorization": "revoke_credential"}[w.takes]
				e.load.event, e.load.record, w.from = ScheduledEvent{Name: w.name, Params: map[string]any{"down_for": "1m", "sessions": 1}}, i, clock.Now()
				var back func()
				switch w.takes {
				case "a NATS server":
					back = e.away(serviceAway)
				case "a listener":
					listeners++
					var next []ReplicaProcess
					for _, id := range w.next {
						next = append(next, ReplicaProcess{InstanceID: id})
					}
					back = e.listenerAway(ReplicaProcess{InstanceID: w.gone}, next)
				case "every connection":
					back = e.away(registeringAgain([]SessionSpec{{ID: w.sessions[0]}, {ID: w.sessions[1]}}))
				case "a credential":
					back = e.away(credentialRevoked(map[string]bool{w.sessions[0]: true, w.sessions[1]: true}))
				case "the authorization":
					back = e.reloading()
				}
				pass(300)
				back()
				w.until = clock.Now()
				windows = append(windows, w)
			}

			answers, length := randomAnswers(), int(clock.Now().Sub(start)/time.Millisecond)
			excused := map[string]int{}
			for range 20_000 {
				answer := answers[random.IntN(len(answers))]
				failed := LoadError{Program: pick(programListener, programListener, programDispatch, programNATS), StartedAt: start.Add(time.Duration(random.IntN(length)) * time.Millisecond),
					Action: pick(actionRegistration, actionKeepAlive, actionChurn, actionKeepClaim, actionMessage, actionRoleSend, actionWebhook, actionQuestionMap, actionRowRead)}
				failed.EndedAt = failed.StartedAt.Add(time.Duration(random.IntN(60)) * time.Millisecond)
				if failed.Program == programListener {
					failed.Listener = new(pick("r0", "r1", "r2"))
				}
				if !slices.Contains([]string{actionWebhook, actionQuestionMap, actionRowRead}, failed.Action) {
					failed.SessionID = new(pick("s0", "s1", "s2", "s3"))
				}
				want, handOver := "no event", false
				for _, w := range windows {
					if failed.StartedAt.After(w.until) || failed.EndedAt.Before(w.from) {
						continue
					}
					if caused, over := couldCause(w.takes, w.gone, w.next, w.sessions, failed, answer.says); caused {
						want, handOver = w.name, over
						break
					}
				}
				kept, _ := e.load.outages.keep(failed, answer.err, true)
				got := "no event"
				if kept.Event != nil {
					got = *kept.Event
				}
				if got != want || kept.HandOver != handOver {
					t.Fatalf("seed %d: %s excuses %s (hand-over %t), and %s could have caused it (hand-over %t)", seed, got, workloadRaw(kept), kept.HandOver, want, handOver)
				}
				excused[got]++
			}
			if len(excused) != 6 {
				t.Errorf("seed %d: the refusals fall to %v, want some for each of the 5 events and some for none", seed, excused)
			}
		})
	}
}

func TestAReplicasEndExcusesNothingFromBeforeItsSignal(t *testing.T) {
	t.Parallel()
	const sampling = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, []ScheduledEvent{
		{Name: "rolling_restart", Phase: "steady", At: 200 * time.Millisecond, Params: map[string]any{"machine_id": "machine-0", "new_instance_id": "listener-0-b"}},
		{Name: "kill_delivering_replica", Phase: "steady", At: 210 * time.Millisecond, Params: map[string]any{"machine_id": "machine-1"}},
	})
	addSuccessor(t, run)
	run.rig.relay = func(host, recipient, text string, publish func()) {
		if !movesSessions(text) {
			publish()
			return
		}
		go func() {
			if run.rig.awaitRegistered(ctx, recipient, host) {
				publish()
			}
		}()
	}
	early := map[string]time.Duration{}
	run.options.EventBracketHooks = append(run.options.EventBracketHooks, func(ctx context.Context, e *EventContext, event ScheduledEvent, make func(context.Context) (EventRecord, error)) (EventRecord, error) {
		busy := func(context.Context, *EventContext, ReplicaProcess) error {
			run.work.sampleMu.Lock()
			time.AfterFunc(sampling, run.work.sampleMu.Unlock)
			return nil
		}
		e.PreKillHooks, e.PreSIGTERMHooks = []PreKillHook{busy}, []PreSIGTERMHook{busy}
		record, err := make(ctx)
		e.PreKillHooks, e.PreSIGTERMHooks = nil, nil
		signalled := map[string]string{"rolling_restart": "sigterm_at", "kill_delivering_replica": "killed_at"}[event.Name]
		e.load.outages.mu.Lock()
		defer e.load.outages.mu.Unlock()
		for _, window := range e.load.outages.windows {
			if at, ok := record.Fields[signalled].(time.Time); ok && window.event == event.Name {
				early[event.Name] = at.Sub(window.opened)
			}
		}
		return record, err
	})
	if end := run.run(ctx, t, "load-signal-window"); end.Status != StatusComplete {
		t.Fatalf("the run is %s: %s", end.Status, workloadRaw(end.Failures))
	}
	if len(early) != 2 {
		t.Fatalf("the events' windows are %v, want one for each", early)
	}
	for name, before := range early {
		if before >= sampling/2 {
			t.Errorf("%s excuses refusals from %s before its signal, while the run still samples the process", name, before)
		}
	}
}

func addSuccessor(t *testing.T, run *workloadTestRun) {
	t.Helper()
	listener := &run.effective.Run.Programs[0]
	listener.Generations = append(listener.Generations, RunGeneration{InstanceID: "listener-0-b", Address: strings.TrimPrefix(run.rig.listener(t).URL, "http://"),
		InboxPrefix: "_INBOX.listener-0-b", NATSUser: "listener-listener-0-b"})
}

func TestAStepFollowsARevocation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, []ScheduledEvent{{Name: "revoke_credential", Phase: "steady", At: 100 * time.Millisecond, Params: map[string]any{"sessions": 1}}})
	phase := &run.effective.Phases[0]
	phase.Profiles, phase.StepDuration = []ResolvedProfile{phase.Profiles[0], phase.Profiles[0]}, time.Second
	end := run.run(ctx, t, "load-step-after-revocation")
	if end.Status != StatusComplete {
		t.Fatalf("the run is %s: %s", end.Status, workloadRaw(end.Failures))
	}
	var phases []PhaseMeasures
	if err := json.Unmarshal(end.Phases, &phases); err != nil || len(phases) != 2 {
		t.Fatalf("the run recorded %d steps (%v), want 2", len(phases), err)
	}
}

func TestARunFileHasNoEventWhileTheExpiryFaultHoldsItsSession(t *testing.T) {
	t.Parallel()
	committed := made(resolveBuildCommits(made(committedRunFiles.ReadFile("runs/h-v-events-faults.yaml")), testHarnessCommit,
		func(string) (string, error) { return strings.Repeat("b", 40), nil }, nil))
	for _, fault := range []string{"lost_publish_answer", "paused_former_holder", "role_transfer_unread_mail", "expired_or_restored_stream"} {
		for _, after := range []time.Duration{-time.Second, 0, time.Millisecond, faultExpiryWait / 2, faultExpiryWait, faultExpiryWait + time.Millisecond} {
			t.Run(fmt.Sprintf("%s %s", fault, after), func(t *testing.T) {
				t.Parallel()
				rf := runTestFile(t, string(committed))
				i := slices.IndexFunc(rf.Phases, func(p RunPhase) bool { return p.Fault != nil && p.Fault.Fault == fault })
				rf.Phases[i].Events = []PhaseEvent{{Event: "reconnect_all", At: (time.Minute + after).String()}}
				_, err := ValidateRunFile(rf, nil)
				refused := err != nil && strings.Contains(err.Error(), "reconnect_all") && strings.Contains(err.Error(), "expired_or_restored_stream holds its session")
				if want := fault == "expired_or_restored_stream" && after > 0 && after <= faultExpiryWait; refused != want || !want && err != nil {
					t.Errorf("a reconnect_all %s after the ramp of %s reads (%v), want it refused: %t", after, fault, err, want)
				}
			})
		}
	}
}
