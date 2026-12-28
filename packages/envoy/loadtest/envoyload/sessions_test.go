package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// A simulated session on the listener driver answers each relay frame with the word its seeded
// policy draws: the words come in the order the run's seed gives that session, each near its share
// over 1,000 frames, and the reply each frame's reply subject got is the word its transcript names.
// The transcript holds each frame's reply subject and inbox, its stored sequence and its Envoy-*
// headers; a connection probe is answered done and is no frame; a silent session records its frame
// and answers nothing; and the next registration resumes from the last frame answered done.
func TestASimulatedSessionAnswersEachWordAtItsShare(t *testing.T) {
	t.Parallel()
	const (
		seed     = 7
		id       = "ses_shares"
		instance = "listener-a"
		subject  = "notifications.team.squad"
		frames   = 1000
	)
	srv := sessionsTestServer(t)
	var listenerMu sync.Mutex
	var registered []listenerwire.SubscribeRequest
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.SubscribeRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Delivery != nil {
			listenerMu.Lock()
			registered = append(registered, body)
			listenerMu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
			Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "stream-a", ConsumerStart: 1,
		}})
	}))
	t.Cleanup(listener.Close)

	policy := AnswerPolicy{ReceivedShare: 0.1, ProgressShare: 0.2, DoneShare: 0.6, NakShare: 0.1}
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
		Listeners: map[string]*listenerclient.Client{instance: {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      seed,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	ctx := testwait.Context(t)
	if err := driver.StartSession(ctx, SessionSpec{ID: id, Listener: instance, Topics: []string{subject}, Policy: policy, RegistrationInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}

	relay, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	var answersMu sync.Mutex
	answers := map[string]string{}
	if _, err := relay.Subscribe("inbox-a.relay.*", func(m *nats.Msg) {
		answersMu.Lock()
		answers[m.Subject] = string(m.Data)
		answersMu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if err := relay.Flush(); err != nil {
		t.Fatal(err)
	}
	probe := nats.NewMsg(bus.DeliverSubject(id))
	probe.Reply = "inbox-a.relay.probe"
	probe.Header.Set(bus.ConnectionProbeHeader, "1")
	if err := relay.PublishMsg(probe); err != nil {
		t.Fatal(err)
	}
	storedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	frame := func(i int, reply string) *nats.Msg {
		m := nats.NewMsg(bus.DeliverSubject(id))
		m.Reply = reply
		m.Data = []byte(`{}`)
		m.Header.Set(listenerclient.HeaderSubject, subject)
		m.Header.Set(listenerclient.HeaderStreamSeq, strconv.Itoa(i+1))
		m.Header.Set(listenerclient.HeaderStreamID, "stream-a")
		m.Header.Set(listenerclient.HeaderDelivered, strconv.Itoa(1+i%3))
		m.Header.Set(listenerclient.HeaderStoredAt, storedAt.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano))
		if i == 0 {
			m.Header.Set(listenerclient.HeaderGap, "true")
		}
		return m
	}
	for i := range frames {
		if err := relay.PublishMsg(frame(i, "inbox-a.relay."+strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Until(t, "every frame recorded and answered, and the probe answered", func() (int, bool) {
		answersMu.Lock()
		n := len(answers)
		answersMu.Unlock()
		return n, n == frames+1 && len(driver.Transcripts()) == frames
	})

	answersMu.Lock()
	if got := answers["inbox-a.relay.probe"]; got != bus.RelayReplyDone {
		t.Errorf("the connection probe was answered %q, want %q", got, bus.RelayReplyDone)
	}
	answersMu.Unlock()
	rng := profileRNG(seed, "answers/"+id)
	counts := map[string]int{}
	lastDone := uint64(0)
	for i, f := range driver.Transcripts() {
		want := policy.draw(rng)
		reply := "inbox-a.relay." + strconv.Itoa(i)
		answersMu.Lock()
		answered := answers[reply]
		answersMu.Unlock()
		if f.AnswerWord != want || answered != want || f.AnswerErr != "" || f.AnsweredAt.IsZero() {
			t.Fatalf("frame %d answered %q (reply subject got %q, error %q), want the seeded draw %q", i, f.AnswerWord, answered, f.AnswerErr, want)
		}
		counts[want]++
		if want == bus.RelayReplyDone {
			lastDone = uint64(i + 1)
		}
		wantFrame := FrameTranscript{
			SessionID:        id,
			ListenerInstance: instance,
			ReplyInbox:       "inbox-a.relay",
			ReplySubject:     reply,
			Subject:          subject,
			StreamSeq:        uint64(i + 1),
			StreamID:         "stream-a",
			Delivered:        1 + i%3,
			StoredAt:         storedAt.Add(time.Duration(i) * time.Millisecond),
			GapHeader:        i == 0,
		}
		got := f
		got.ReceivedAt, got.AnswerWord, got.AnsweredAt = time.Time{}, "", time.Time{}
		if !got.StoredAt.Equal(wantFrame.StoredAt) {
			t.Fatalf("frame %d stored at %v, want %v", i, got.StoredAt, wantFrame.StoredAt)
		}
		got.StoredAt = wantFrame.StoredAt
		if got != wantFrame || f.ReceivedAt.IsZero() {
			t.Fatalf("frame %d's transcript is %+v, want %+v with its time of receipt", i, f, wantFrame)
		}
	}
	for word, share := range map[string]float64{
		bus.RelayReplyReceived: policy.ReceivedShare,
		bus.RelayReplyProgress: policy.ProgressShare,
		bus.RelayReplyDone:     policy.DoneShare,
		bus.RelayReplyNak:      policy.NakShare,
	} {
		if got := float64(counts[word]) / frames; math.Abs(got-share) > 0.05 {
			t.Errorf("%s answered %d of %d frames (%.3f), want near its share %.2f", word, counts[word], frames, got, share)
		}
	}

	if err := driver.SetAnswerPolicy(id, AnswerPolicy{Silent: true}); err != nil {
		t.Fatal(err)
	}
	if err := relay.PublishMsg(frame(frames, "inbox-a.relay.silent")); err != nil {
		t.Fatal(err)
	}
	silent := testwait.Until(t, "the silent frame recorded", func() (FrameTranscript, bool) {
		all := driver.Transcripts()
		if len(all) <= frames {
			return FrameTranscript{}, false
		}
		return all[frames], true
	})
	if silent.ReplySubject != "inbox-a.relay.silent" || silent.AnswerWord != "" || !silent.AnsweredAt.IsZero() {
		t.Errorf("the silent session's frame is %+v, want it recorded with no answer", silent)
	}

	if err := driver.FollowTopics(ctx, id, []string{subject, "notifications.team.other"}); err != nil {
		t.Fatal(err)
	}
	registrations := driver.Registrations()
	if len(registrations) != 2 {
		t.Fatalf("the session sent %d registrations, want 2: %+v", len(registrations), registrations)
	}
	first, second := registrations[0], registrations[1]
	if !first.RequestRecorded || first.SentAt.IsZero() || first.At.Before(first.SentAt) || first.ResumePresent ||
		first.SessionID != id || first.ListenerInstance != instance || first.ListenerAddr != listener.URL || first.Status != http.StatusOK ||
		first.ConsumerStart != 1 || first.GapAnswer || first.ResumeSeq != 0 || !slices.Equal(first.Topics, []string{subject}) || first.Err != "" {
		t.Errorf("the first registration is %+v, want %s's at %s answered 200 with consumer start 1 and no resume point", first, id, instance)
	}
	if !second.RequestRecorded || !second.ResumePresent || second.ResumeStreamID != "stream-a" || second.ResumeSeq != lastDone ||
		second.ClientInstanceID == "" || second.ClientInstanceID != first.ClientInstanceID || !slices.Equal(second.Topics, []string{subject, "notifications.team.other"}) {
		t.Errorf("the second registration is %+v, want it to resume stream-a from %d, the last frame answered done", second, lastDone)
	}
	listenerMu.Lock()
	defer listenerMu.Unlock()
	if len(registered) != 2 || !registered[0].Delivery.Consumer || registered[0].Delivery.Epoch == "" || registered[0].SessionID != id {
		t.Errorf("the listener got registrations %+v, want two asking %s's consumer delivery with its epoch", registered, id)
	}
}

// A session that settles answers each frame received and then done, in that order, and its
// transcript's last answer is the done, with the time of the received beside it. Slow delays a
// frame's received, and its messages wait for their turn while a second frame of one that is
// answered takes none; silent and absent win over settling. The next registration resumes from the
// last frame whose done was sent: a frame neither word could be sent for names both in its error
// and moves no resume point. Each recorded time is a time of day alone, with no reading of the
// process's own clock, so a wait worked out from the record is the one that the driver saw.
func TestASettlingSessionAnswersReceivedThenDone(t *testing.T) {
	t.Parallel()
	const (
		id       = "ses_settles"
		instance = "listener-a"
		slow     = 200 * time.Millisecond
	)
	srv := sessionsTestServer(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.SubscribeRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
			Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "stream-a", ConsumerStart: 1,
		}})
	}))
	t.Cleanup(listener.Close)
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
		Listeners: map[string]*listenerclient.Client{instance: {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      7,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	ctx := testwait.Context(t)
	settles := AnswerPolicy{Settles: true}
	if err := driver.StartSession(ctx, SessionSpec{ID: id, Listener: instance, Policy: settles, RegistrationInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}

	relay, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	var answersMu sync.Mutex
	answers := map[string][]string{}
	if _, err := relay.Subscribe("inbox-a.relay.*", func(m *nats.Msg) {
		answersMu.Lock()
		answers[m.Subject] = append(answers[m.Subject], string(m.Data))
		answersMu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if err := relay.Flush(); err != nil {
		t.Fatal(err)
	}
	replySubject := func(seq int) string { return "inbox-a.relay." + strconv.Itoa(seq) }
	frame := func(seq int) *nats.Msg {
		m := nats.NewMsg(bus.DeliverSubject(id))
		m.Reply = replySubject(seq)
		m.Data = []byte(`{"event_id":"event-` + strconv.Itoa(seq) + `"}`)
		m.Header.Set(listenerclient.HeaderSubject, "notifications.agent."+id)
		m.Header.Set(listenerclient.HeaderStreamSeq, strconv.Itoa(seq))
		m.Header.Set(listenerclient.HeaderStreamID, "stream-a")
		m.Header.Set(listenerclient.HeaderDelivered, "1")
		return m
	}
	deliver := func(policy AnswerPolicy, seqs ...int) {
		t.Helper()
		if err := driver.SetAnswerPolicy(id, policy); err != nil {
			t.Fatal(err)
		}
		probe := nats.NewMsg(bus.DeliverSubject(id))
		probe.Reply = "inbox-a.relay.probe-" + strconv.Itoa(seqs[0])
		probe.Header.Set(bus.ConnectionProbeHeader, "1")
		for _, seq := range seqs {
			if err := relay.PublishMsg(frame(seq)); err != nil {
				t.Fatal(err)
			}
		}
		if err := relay.PublishMsg(probe); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the probe behind the frames answered", func() bool {
			answersMu.Lock()
			defer answersMu.Unlock()
			return len(answers[probe.Reply]) == 1
		})
	}
	deliver(settles, 1, 2)
	deliver(AnswerPolicy{Settles: true, SlowInterval: slow}, 3)
	testwait.Eventually(t, "the slow session's answer", func() bool { return len(driver.Transcripts()) == 3 })
	deliver(AnswerPolicy{Settles: true, Silent: true}, 4)
	deliver(AnswerPolicy{Settles: true, Absent: true}, 5)
	if err := driver.SetAnswerPolicy(id, settles); err != nil {
		t.Fatal(err)
	}
	sess, err := driver.running(id)
	if err != nil {
		t.Fatal(err)
	}
	driver.frameHandler(sess)(frame(6))

	both := []string{bus.RelayReplyReceived, bus.RelayReplyDone}
	answersMu.Lock()
	for seq, want := range map[int][]string{1: both, 2: both, 3: both, 4: nil, 5: nil, 6: nil} {
		if got := answers[replySubject(seq)]; !slices.Equal(got, want) {
			t.Errorf("frame %d's reply subject got %v, want %v", seq, got, want)
		}
	}
	answersMu.Unlock()
	frames := driver.Transcripts()
	seqs := make([]uint64, len(frames))
	for i, f := range frames {
		seqs[i] = f.StreamSeq
	}
	if !slices.Equal(seqs, []uint64{1, 2, 3, 4, 6}) {
		t.Fatalf("the transcript holds the frames %v, want each but the absent session's", seqs)
	}
	for _, f := range frames[:3] {
		if f.AnswerWord != bus.RelayReplyDone || f.AnswerErr != "" || f.ReceiptAt == nil || f.ReceiptAt.Before(f.ReceivedAt) || f.AnsweredAt.Before(*f.ReceiptAt) {
			t.Errorf("frame %d's transcript is %+v, want its last answer done, after its received", f.StreamSeq, f)
		}
	}
	if receipt := frames[2].ReceiptAt; receipt != nil && receipt.Sub(frames[1].AnsweredAt) < slow {
		t.Errorf("the slow session answered received %s after its last answer, want no sooner than %s", receipt.Sub(frames[1].AnsweredAt), slow)
	}
	if silent := frames[3]; silent.ReceiptAt != nil || silent.AnswerWord != "" || !silent.AnsweredAt.IsZero() {
		t.Errorf("the silent session's frame is %+v, want it recorded with no answer", silent)
	}
	if unsent := frames[4]; unsent.ReceiptAt != nil || unsent.AnswerWord != bus.RelayReplyDone || unsent.AnsweredAt.IsZero() ||
		!strings.Contains(unsent.AnswerErr, bus.RelayReplyReceived) || !strings.Contains(unsent.AnswerErr, bus.RelayReplyDone) {
		t.Errorf("the frame no answer could be sent for is %+v, want no receipt and both words named in its error", unsent)
	}

	if err := driver.FollowTopics(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if registrations := driver.Registrations(); len(registrations) != 2 || registrations[1].ResumeSeq != 3 {
		t.Errorf("the registrations are %+v, want the second to resume from 3, the last frame whose done was sent", registrations)
	}

	deliver(AnswerPolicy{Settles: true, SlowInterval: slow}, 11, 12, 12, 13)
	testwait.Eventually(t, "the slow session's four answers", func() bool { return len(driver.Transcripts()) == 9 })
	var last FrameTranscript
	for i, f := range driver.Transcripts()[5:] {
		want := []uint64{11, 12, 12, 13}[i]
		if f.StreamSeq != want || f.EventID != fmt.Sprintf("event-%d", want) || f.ReceiptAt == nil {
			t.Fatalf("the slow session's answer %d is %+v, want the frame of message %d, with the event it carried and a receipt", i, f, want)
		}
		if i > 0 && f.StreamSeq != last.StreamSeq && (f.ReceiptAt.Sub(last.AnsweredAt) < slow || !f.ReceivedAt.Before(*last.ReceiptAt)) {
			t.Errorf("message %d came at %v and was answered at %v, after an answer at %v; want it to wait for its turn, %s", want, f.ReceivedAt, f.ReceiptAt, last.AnsweredAt, slow)
		}
		if i == 0 || f.StreamSeq != last.StreamSeq {
			last = f
		}
	}

	recorded := []time.Time{(&EventContext{}).now()}
	for _, f := range driver.Transcripts() {
		recorded = append(recorded, f.ReceivedAt, f.AnsweredAt)
		if f.ReceiptAt != nil {
			recorded = append(recorded, *f.ReceiptAt)
		}
	}
	for _, r := range driver.Registrations() {
		recorded = append(recorded, r.SentAt, r.At)
	}
	for _, at := range recorded {
		if at != at.Round(0) {
			t.Fatalf("the recorded time %s holds a reading of the process's clock", at)
		}
	}
}

// A policy settles or has shares, never both, an absent or a silent one included.
func TestAnAnswerPolicyThatSettlesRefusesEachShare(t *testing.T) {
	t.Parallel()
	for _, policy := range []AnswerPolicy{
		{Settles: true}, {Settles: true, SlowInterval: time.Second}, {Settles: true, Silent: true}, {Settles: true, Absent: true},
	} {
		if err := policy.Validate(); err != nil {
			t.Errorf("%+v is refused: %v", policy, err)
		}
	}
	for word, policy := range map[string]AnswerPolicy{
		bus.RelayReplyReceived: {Settles: true, ReceivedShare: 1},
		bus.RelayReplyProgress: {Settles: true, ProgressShare: 0.5},
		bus.RelayReplyDone:     {Settles: true, DoneShare: 1, Silent: true},
		bus.RelayReplyNak:      {Settles: true, NakShare: 0.1, Absent: true},
	} {
		if err := policy.Validate(); err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("%+v answered %v, want it refused for its %s share", policy, err, word)
		}
	}
}

func TestTheDriverKeepsEachRelayFrameOnArrival(t *testing.T) {
	t.Parallel()
	srv := sessionsTestServer(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.SubscribeRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
			Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "stream-a", ConsumerStart: 1,
		}})
	}))
	t.Cleanup(listener.Close)
	relay, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	storedAt := time.Date(2026, 12, 12, 17, 0, 0, 123456789, time.UTC)
	for _, keep := range []bool{true, false} {
		t.Run(fmt.Sprintf("arrivals kept %v", keep), func(t *testing.T) {
			const subject = "notifications.team.squad"
			suffix := strconv.FormatBool(keep)
			answering, absent := "ses_answering_"+suffix, "ses_absent_"+suffix
			driver, err := NewListenerSessions(ListenerSessionsConfig{
				Connect:        func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
				Listeners:      map[string]*listenerclient.Client{"listener-a": {URL: listener.URL, HTTP: listener.Client()}},
				Seed:           3,
				RecordArrivals: keep,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = driver.Close() })
			ctx := testwait.Context(t)
			for _, spec := range []SessionSpec{
				{ID: answering, Listener: "listener-a", Topics: []string{subject}, Policy: AnswerPolicy{ReceivedShare: 1}, RegistrationInterval: time.Hour},
				{ID: absent, Listener: "listener-a", Topics: []string{subject}, Policy: AnswerPolicy{Absent: true}, RegistrationInterval: time.Hour},
			} {
				if err := driver.StartSession(ctx, spec); err != nil {
					t.Fatal(err)
				}
			}
			inbox := "inbox-" + suffix + ".relay"
			var answersMu sync.Mutex
			answers := map[string]string{}
			if _, err := relay.Subscribe(inbox+".*", func(m *nats.Msg) {
				answersMu.Lock()
				answers[m.Subject] = string(m.Data)
				answersMu.Unlock()
			}); err != nil {
				t.Fatal(err)
			}
			if err := relay.Flush(); err != nil {
				t.Fatal(err)
			}
			publish := func(session string, seq uint64, delivered int, gap bool) RelayFrameArrival {
				t.Helper()
				m := nats.NewMsg(bus.DeliverSubject(session))
				m.Reply = fmt.Sprintf("%s.%s-%d", inbox, session, seq)
				m.Data = []byte(`{}`)
				m.Header.Set(listenerclient.HeaderSubject, subject)
				m.Header.Set(listenerclient.HeaderStreamSeq, strconv.FormatUint(seq, 10))
				m.Header.Set(listenerclient.HeaderStreamID, "stream-a")
				m.Header.Set(listenerclient.HeaderDelivered, strconv.Itoa(delivered))
				m.Header.Set(listenerclient.HeaderStoredAt, storedAt.Add(time.Duration(seq)*time.Second).Format(time.RFC3339Nano))
				if gap {
					m.Header.Set(listenerclient.HeaderGap, "true")
				}
				if err := relay.PublishMsg(m); err != nil {
					t.Fatal(err)
				}
				return RelayFrameArrival{SessionID: session, Subject: subject, StreamID: "stream-a", StreamSeq: seq, Delivered: delivered,
					StoredAt: storedAt.Add(time.Duration(seq) * time.Second), Gap: gap}
			}
			probe := func(session string) string {
				t.Helper()
				m := nats.NewMsg(bus.DeliverSubject(session))
				m.Reply = inbox + ".probe-" + session
				m.Header.Set(bus.ConnectionProbeHeader, "1")
				if err := relay.PublishMsg(m); err != nil {
					t.Fatal(err)
				}
				return m.Reply
			}
			want := []RelayFrameArrival{
				publish(answering, 1, 1, true),
				publish(answering, 2, 1, false),
				publish(absent, 3, 2, false),
			}
			for _, reply := range []string{probe(answering), probe(absent)} {
				testwait.Until(t, "the probe "+reply+" answered", func() (string, bool) {
					answersMu.Lock()
					defer answersMu.Unlock()
					word, ok := answers[reply]
					return word, ok
				})
			}

			frames := driver.Transcripts()
			if len(frames) != 2 || frames[0].SessionID != answering || frames[0].StreamSeq != 1 || frames[0].AnswerWord != bus.RelayReplyReceived ||
				frames[1].SessionID != answering || frames[1].StreamSeq != 2 || frames[1].AnswerWord != bus.RelayReplyReceived {
				t.Errorf("the transcripts are %+v, want both answering frames answered received", frames)
			}
			got := driver.Arrivals()
			if !keep {
				if len(got) != 0 {
					t.Errorf("a driver that keeps no arrivals kept %+v", got)
				}
				return
			}
			slices.SortFunc(got, func(a, b RelayFrameArrival) int { return cmp.Compare(a.StreamSeq, b.StreamSeq) })
			if len(got) != len(want) {
				t.Fatalf("the arrivals are %+v, want the %d frames sent and no probe: %+v", got, len(want), want)
			}
			for i := range want {
				arrived := got[i]
				if arrived.ArrivedAt.IsZero() || !arrived.StoredAt.Equal(want[i].StoredAt) {
					t.Errorf("arrival %d is %+v, want its time of arrival and stored at %v", i, arrived, want[i].StoredAt)
				}
				arrived.ArrivedAt, arrived.StoredAt = time.Time{}, want[i].StoredAt
				if arrived != want[i] {
					t.Errorf("arrival %d is %+v, want %+v", i, arrived, want[i])
				}
			}
		})
	}
}

// A driver that keeps the observers' records keeps each gap of its sessions' own connections as
// each connection's nats.go handlers report it, and each handler the connect set still runs: a
// relay subscription past its pending limit, whose slow session reads no more frames, is a slow
// consumer, with its session, subject and time, whose dropped messages the record counts; and the
// server's restart is a disconnect, with its error, and then a reconnect, each with its time.
func TestTheDriverKeepsEachGapOfItsSessionsConnections(t *testing.T) {
	t.Parallel()
	srv := sessionsTestServer(t)
	addr := srv.Addr().(*net.TCPAddr)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.SubscribeRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
			Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "stream-a", ConsumerStart: 1,
		}})
	}))
	t.Cleanup(listener.Close)
	var own struct{ errors, disconnects, reconnects atomic.Int64 }
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect: func(string) (*nats.Conn, error) {
			return nats.Connect(srv.ClientURL(), nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond),
				nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) { own.errors.Add(1) }),
				nats.DisconnectErrHandler(func(*nats.Conn, error) { own.disconnects.Add(1) }),
				nats.ReconnectHandler(func(*nats.Conn) { own.reconnects.Add(1) }))
		},
		Listeners: map[string]*listenerclient.Client{"listener-a": {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      3,
		observed:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	ctx := testwait.Context(t)
	const id = "ses_gaps"
	subject := bus.DeliverSubject(id)
	if err := driver.StartSession(ctx, SessionSpec{ID: id, Listener: "listener-a", Policy: AnswerPolicy{DoneShare: 1, SlowInterval: time.Hour}, RegistrationInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if gaps, drops := driver.connectionGapRecords(); gaps == nil || len(gaps) != 0 || len(drops) != 1 || drops[0] != (SubscriptionDrop{SessionID: id, Subject: subject}) {
		t.Fatalf("before any gap the driver keeps the gaps %+v and drops %+v, want an empty list and the session's subscription with none dropped", gaps, drops)
	}
	driver.mu.Lock()
	relay := driver.relays[0].sub
	driver.mu.Unlock()
	if err := relay.SetPendingLimits(1, -1); err != nil {
		t.Fatal(err)
	}
	publisher, err := nats.Connect(srv.ClientURL(), nats.Name(t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	before := time.Now()
	for seq := range 20 {
		m := nats.NewMsg(subject)
		m.Reply = fmt.Sprintf("inbox-gaps.relay.%d", seq)
		m.Data = []byte(`{}`)
		m.Header.Set(listenerclient.HeaderSubject, "notifications.team.squad")
		m.Header.Set(listenerclient.HeaderStreamSeq, strconv.Itoa(seq+1))
		m.Header.Set(listenerclient.HeaderStreamID, "stream-a")
		m.Header.Set(listenerclient.HeaderDelivered, "1")
		if err := publisher.PublishMsg(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := publisher.Flush(); err != nil {
		t.Fatal(err)
	}
	gapOf := func(kind string) (ConnectionGap, bool) {
		gaps, _ := driver.connectionGapRecords()
		i := slices.IndexFunc(gaps, func(g ConnectionGap) bool { return g.SessionID == id && g.Kind == kind })
		if i < 0 {
			return ConnectionGap{}, false
		}
		return gaps[i], true
	}
	slow := testwait.Until(t, "a slow consumer of "+id, func() (ConnectionGap, bool) { return gapOf(GapSlowConsumer) })
	if slow.Subject != subject || slow.At.Before(before) || slow.At.After(time.Now()) {
		t.Errorf("the slow consumer is %+v, want %s's subscription on %s, after %v", slow, id, subject, before)
	}
	if _, drops := driver.connectionGapRecords(); len(drops) != 1 || drops[0].SessionID != id || drops[0].Subject != subject || drops[0].Dropped <= 0 {
		t.Errorf("the driver's drops are %+v, want %s's subscription on %s with the messages it dropped", drops, id, subject)
	}

	srv.Shutdown()
	srv.WaitForShutdown()
	// A program that another test starts holds a copy of the first server's socket until it runs its
	// own code, and the address is taken for so long.
	testwait.Eventually(t, "the NATS server to listen on its address again", func() bool {
		restarted, err := natsserver.NewServer(&natsserver.Options{Host: addr.IP.String(), Port: addr.Port, NoSigs: true, NoLog: true})
		if err != nil {
			t.Fatal(err)
		}
		go restarted.Start()
		t.Cleanup(restarted.Shutdown)
		if restarted.ReadyForConnections(2 * time.Second) {
			return true
		}
		restarted.Shutdown()
		return false
	})
	reconnect := testwait.Until(t, "a reconnect of "+id, func() (ConnectionGap, bool) { return gapOf(GapReconnect) })
	disconnect, ok := gapOf(GapDisconnect)
	if !ok || disconnect.Error == "" || disconnect.At.Before(slow.At) || reconnect.At.Before(disconnect.At) {
		t.Errorf("the restart's gaps are the disconnect %+v (kept %t) and the reconnect %+v, want a disconnect with its error and then a reconnect", disconnect, ok, reconnect)
	}
	testwait.Until(t, "each handler the connect set ran: its error, disconnect and reconnect handlers' calls", func() ([3]int64, bool) {
		calls := [3]int64{own.errors.Load(), own.disconnects.Load(), own.reconnects.Load()}
		return calls, calls[0] > 0 && calls[1] > 0 && calls[2] > 0
	})
}

type stopTestCall struct {
	route, session, named, instance string
}

// A session stops as a client's stop does: it hands back each role it holds, an unsubscribe of
// that role's one topic naming its client instance, in the order it claimed them, and then deletes
// its session (DELETE /v1/sessions/<id>?client_instance_id=<instance>), every call naming the
// instance its registration and its role claims named, the epoch minted at its start. Its stop
// transcript holds each answer with its status and time, and the outcome the delete's answer
// names: removed, kept, or unknown for a 200 that names none and for a refusal. Only a removal
// ends the session's span in the whole-run ledger, which a new record period keeps. A refused
// hand-back stays in the transcript and is no error, since the shipped client logs one and goes on
// to its delete. A refused delete is the stop's error and stays in the transcript, and the
// session's connection still closes.
func TestAStopHandsBackItsRolesThenDeletesTheSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		handBackStatus int
		deleteStatus   int
		body           string
		deleted        *bool
	}{
		{name: "the listener deletes the session", handBackStatus: http.StatusOK, deleteStatus: http.StatusOK, body: `{"deleted":true}`, deleted: new(true)},
		{name: "the listener keeps the session", handBackStatus: http.StatusOK, deleteStatus: http.StatusOK, body: `{"deleted":false,"reason":"the registration belongs to another client instance"}`, deleted: new(false)},
		{name: "the listener names no outcome", handBackStatus: http.StatusOK, deleteStatus: http.StatusOK, body: `{}`},
		{name: "the listener gives no body", handBackStatus: http.StatusOK, deleteStatus: http.StatusOK},
		{name: "the listener refuses the delete", handBackStatus: http.StatusOK, deleteStatus: http.StatusServiceUnavailable, body: `{"error":"stub answer"}`},
		{name: "the listener refuses the hand-backs", handBackStatus: http.StatusServiceUnavailable, deleteStatus: http.StatusOK, body: `{"deleted":true}`, deleted: new(true)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const (
				id       = "ses_stops"
				instance = "listener-a"
				subject  = "notifications.team.squad"
			)
			srv := sessionsTestServer(t)
			var mu sync.Mutex
			var calls []stopTestCall
			epochs := map[string]bool{}
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				route := r.Method + " " + r.URL.Path
				switch {
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
					calls = append(calls, stopTestCall{route: route, session: strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), instance: r.URL.Query().Get("client_instance_id")})
					w.WriteHeader(row.deleteStatus)
					_, _ = w.Write([]byte(row.body))
				case r.URL.Path == "/v1/interests/subscribe":
					var body listenerwire.SubscribeRequest
					_ = json.NewDecoder(r.Body).Decode(&body)
					calls = append(calls, stopTestCall{route: route, session: body.SessionID, named: strings.Join(body.Topics, ","), instance: body.ClientInstanceID})
					if body.Delivery != nil {
						epochs[body.Delivery.Epoch] = true
					}
					_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
						Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "stream-a", ConsumerStart: 1,
					}})
				case r.URL.Path == "/v1/roles/set":
					var body listenerwire.RoleSetRequest
					_ = json.NewDecoder(r.Body).Decode(&body)
					calls = append(calls, stopTestCall{route: route, session: body.SessionID, named: body.Role, instance: body.ClientInstanceID})
					_, _ = w.Write([]byte(`{}`))
				case r.URL.Path == "/v1/interests/unsubscribe":
					var body listenerwire.UnsubscribeRequest
					_ = json.NewDecoder(r.Body).Decode(&body)
					calls = append(calls, stopTestCall{route: route, session: body.SessionID, named: strings.Join(body.Topics, ","), instance: body.ClientInstanceID})
					if row.handBackStatus != http.StatusOK {
						w.WriteHeader(row.handBackStatus)
						return
					}
					_ = json.NewEncoder(w).Encode(listenerwire.UnsubscribeResponse{Removed: append([]string{}, body.Topics...)})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(listener.Close)
			driver, err := NewListenerSessions(ListenerSessionsConfig{
				Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
				Listeners: map[string]*listenerclient.Client{instance: {URL: listener.URL, HTTP: listener.Client()}},
				Seed:      11,
				observed:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = driver.Close() })
			ctx := testwait.Context(t)
			if err := driver.StartSession(ctx, SessionSpec{ID: id, Listener: instance, Topics: []string{subject}, Policy: AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour}); err != nil {
				t.Fatal(err)
			}
			for _, role := range []string{"load-role-0", "load-role-1"} {
				if err := driver.BindRole(ctx, id, role); err != nil {
					t.Fatal(err)
				}
			}
			stopErr := driver.StopSession(ctx, id)

			mu.Lock()
			got := slices.Clone(calls)
			minted := slices.Collect(maps.Keys(epochs))
			mu.Unlock()
			if len(got) == 0 || got[0].instance == "" || len(minted) != 1 || got[0].instance != minted[0] {
				t.Fatalf("the listener took calls %+v with epochs %v, want a registration naming the epoch minted at the start as its client instance", got, minted)
			}
			client := got[0].instance
			want := []stopTestCall{
				{route: "POST /v1/interests/subscribe", session: id, named: subject, instance: client},
				{route: "POST /v1/roles/set", session: id, named: "load-role-0", instance: client},
				{route: "POST /v1/roles/set", session: id, named: "load-role-1", instance: client},
				{route: "POST /v1/interests/unsubscribe", session: id, named: contracts.RoleTopicPrefix + "load-role-0", instance: client},
				{route: "POST /v1/interests/unsubscribe", session: id, named: contracts.RoleTopicPrefix + "load-role-1", instance: client},
				{route: "DELETE /v1/sessions/" + id, session: id, instance: client},
			}
			if !slices.Equal(got, want) {
				t.Errorf("the listener took calls\n%+v\nwant\n%+v", got, want)
			}

			var refusal *listenerclient.Refusal
			switch {
			case row.deleteStatus == http.StatusOK && stopErr != nil:
				t.Errorf("the stop failed: %v", stopErr)
			case row.deleteStatus != http.StatusOK && (!errors.As(stopErr, &refusal) || refusal.Status != row.deleteStatus):
				t.Errorf("the stop answered %v, want the delete's refusal %d", stopErr, row.deleteStatus)
			}
			stops := driver.Stops()
			if len(stops) != 1 {
				t.Fatalf("the driver recorded stops %+v, want one", stops)
			}
			stop := stops[0]
			if stop.SessionID != id || stop.ListenerInstance != instance || stop.ClientInstanceID != client || stop.StartedAt.IsZero() || len(stop.RoleHandBacks) != 2 {
				t.Fatalf("the stop transcript is %+v, want %s's at %s naming %s with two role hand-backs", stop, id, instance, client)
			}
			for i, role := range []string{"load-role-0", "load-role-1"} {
				back := stop.RoleHandBacks[i]
				if back.Role != role || back.Status != row.handBackStatus || (back.Err == "") != (row.handBackStatus == http.StatusOK) || back.AnsweredAt.Before(stop.StartedAt) || back.TookMS < 0 {
					t.Errorf("hand-back %d is %+v, want %s answered %d with its time, and an error only for a refusal", i, back, role, row.handBackStatus)
				}
			}
			deleted := stop.Delete
			if deleted.Status != row.deleteStatus || deleted.AnsweredAt.Before(stop.RoleHandBacks[1].AnsweredAt) || deleted.TookMS < 0 ||
				(deleted.Err == "") != (row.deleteStatus == http.StatusOK) {
				t.Errorf("the delete's answer is %+v, want status %d after the hand-backs, with an error only for a refusal", deleted, row.deleteStatus)
			}
			if (stop.Deleted == nil) != (row.deleted == nil) || stop.Deleted != nil && *stop.Deleted != *row.deleted {
				t.Errorf("the stop's delete outcome is %v, want %v", stop.Deleted, row.deleted)
			}
			ledger := driver.driverLedger()
			if len(ledger.Sessions) != 1 || len(ledger.Sessions[0].Listeners) != 1 || len(ledger.Stops) != 1 {
				t.Fatalf("the whole-run ledger is %+v, want one session span and one stop", ledger)
			}
			span := ledger.Sessions[0].Listeners[0]
			if wantClosed := row.deleted != nil && *row.deleted; (span.To != nil) != wantClosed || span.To != nil && !span.To.Equal(deleted.AnsweredAt) {
				t.Errorf("the session span is %+v after outcome %v, want it closed only at a confirmed delete", span, row.deleted)
			}
			testwait.Until(t, "the stopped session's connection closed", func() (int, bool) {
				n := srv.NumClients()
				return n, n == 0
			})
			driver.ResetRecords()
			if left := driver.Stops(); len(left) != 0 {
				t.Errorf("a new record period still holds stops %+v", left)
			}
			if ledger := driver.driverLedger(); len(ledger.Registrations) != 1 || len(ledger.Stops) != 1 || !reflect.DeepEqual(ledger.Stops, stops) {
				t.Errorf("a new record period lost the whole-run request evidence: %+v", ledger)
			}
		})
	}
}

// A gap notice counts as the client reads it: an answer's gap and the very next frame's Envoy-Gap
// are one notice; a frame between them with no gap makes the later Envoy-Gap a second notice; and a
// frame's Envoy-Gap alone is one. The tracker counts each row so, and so does the accounting's
// replay of the same registrations and frames from their transcripts.
func TestTheHarnessCountsAnAnswerGapAndTheNextFrameGapAsOneNotice(t *testing.T) {
	t.Parallel()
	type read struct{ registration, gap bool }
	for _, row := range []struct {
		name  string
		reads []read
		want  int
	}{
		{"an answer's gap and the very next frame's gap are one notice", []read{{true, true}, {false, true}}, 1},
		{"an answer's gap, a frame with none, then a frame's gap are two notices", []read{{true, true}, {false, false}, {false, true}}, 2},
		{"a frame's gap alone is one notice", []read{{false, true}}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			var g GapTracker
			var registrations []RegistrationTranscript
			var frames []FrameTranscript
			for i, r := range row.reads {
				at := start.Add(time.Duration(i) * time.Second)
				if r.registration {
					g.RecordRegistrationGap(r.gap)
					registrations = append(registrations, RegistrationTranscript{SessionID: "ses_gap", At: at, GapAnswer: r.gap, Status: http.StatusOK})
				} else {
					g.RecordFrameGap(r.gap)
					frames = append(frames, FrameTranscript{SessionID: "ses_gap", StreamSeq: uint64(i + 1), ReceivedAt: at, GapHeader: r.gap})
				}
			}
			if got := g.Notices(); got != row.want {
				t.Errorf("the tracker counted %d notices, want %d", got, row.want)
			}
			summary := DeliveryAccounting{Registrations: registrations}.CountStorageToReceipt(nil, NewRecipientLedger(), frames)
			if summary.Gaps != row.want {
				t.Errorf("the accounting counted %d notices from the transcripts, want %d", summary.Gaps, row.want)
			}
		})
	}
}

// Each stored message counts from its storage to its receipt by its eligible recipients: a message
// no transcript received is lost for each recipient, never left out; a second frame of a message to
// the same recipient makes it delivered twice and adds no delivery; the deliveries to an
// intentionally absent recipient count apart, its frames or not; a role-marked forward counts its
// holder's receipt; a kept copy and a message no one follows add stored and no delivery; and the
// times from storage to each first receipt give p50, p99 and max by nearest rank. Each takes every
// delivery with its outcome, and those it takes as lost are exactly the ones the count holds as
// lost, each with its stored message's sequence, subject and storage time.
func TestTheRunCountsEachMessageFromItsStorageToItsReceipt(t *testing.T) {
	t.Parallel()
	const squad = "notifications.team.squad"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) time.Time { return start.Add(offset) }
	ledger := NewRecipientLedger()
	for _, id := range []string{"ses_a", "ses_b", "ses_absent"} {
		ledger.PutSession(SessionRecord{SessionID: id, Topics: []string{squad}, State: SessionLive, ValidRow: true})
	}
	ledger.PutSession(SessionRecord{SessionID: "ses_holder", State: SessionLive, ValidRow: true})
	ledger.PutRole(RoleRecord{Role: "reviewer", HolderSessionID: "ses_holder"})
	ledger.PutRole(RoleRecord{Role: "planner", KeptCopy: true})
	stored := []StoredMessage{
		{StreamSeq: 1, Subject: squad, StoredAt: at(0)},
		{StreamSeq: 2, Subject: squad, StoredAt: at(time.Second)},
		{StreamSeq: 3, Subject: squad, StoredAt: at(2 * time.Second)},
		{StreamSeq: 4, Subject: contracts.LegacyAgentSubject("ses_holder"), StoredAt: at(3 * time.Second), RecipientKind: RecipientRole},
		{StreamSeq: 5, Subject: bus.KeptRoleSubject("planner"), StoredAt: at(4 * time.Second), RecipientKind: RecipientRole},
		{StreamSeq: 6, Subject: "notifications.team.nobody", StoredAt: at(5 * time.Second)},
	}
	frames := []FrameTranscript{
		{SessionID: "ses_a", StreamSeq: 1, ReceivedAt: at(10 * time.Millisecond), GapHeader: true},
		{SessionID: "ses_b", StreamSeq: 1, ReceivedAt: at(20 * time.Millisecond), GapHeader: true},
		{SessionID: "ses_absent", StreamSeq: 1, ReceivedAt: at(30 * time.Millisecond)},
		{SessionID: "ses_a", StreamSeq: 1, Delivered: 2, ReceivedAt: at(500 * time.Millisecond)},
		{SessionID: "ses_a", StreamSeq: 2, ReceivedAt: at(time.Second + 40*time.Millisecond)},
		{SessionID: "ses_b", StreamSeq: 2, ReceivedAt: at(time.Second + 50*time.Millisecond)},
		{SessionID: "ses_holder", StreamSeq: 4, ReceivedAt: at(3*time.Second + 5*time.Millisecond)},
	}
	accounting := DeliveryAccounting{Registrations: []RegistrationTranscript{
		{SessionID: "ses_a", At: at(-time.Second), GapAnswer: true, Status: http.StatusOK},
		{SessionID: "ses_b", At: at(-time.Second), Status: http.StatusOK},
	}}
	var lost []LostDelivery
	accounting.Each = func(outcome DeliveryOutcome, d LostDelivery) {
		if outcome == DeliveryLost {
			lost = append(lost, d)
		}
	}
	accounting.Away = sessionAbsences{"ses_absent": {{from: at(1500 * time.Millisecond)}}}
	accounting.OnTheWay = 200 * time.Millisecond
	got := accounting.CountStorageToReceipt(stored, ledger, frames)

	want := StorageToReceiptSummary{Stored: 6, Eligible: 10, Delivered: 6, DeliveredTwice: 1, Lost: 3, Absent: 1, Gaps: 2}
	latency := got.StorageToReceipt
	got.StorageToReceipt = LatencySummary{}
	if got != want {
		t.Errorf("the counts are %+v, want %+v", got, want)
	}
	if got.Delivered+got.Lost+got.Absent+got.Undecided != got.Eligible {
		t.Errorf("delivered %d + lost %d + absent %d + undecided %d is not the %d deliveries: a delivery was left out", got.Delivered, got.Lost, got.Absent, got.Undecided, got.Eligible)
	}
	if latency.Count != 6 || latency.P50MS == nil || *latency.P50MS != 20 || latency.P99MS == nil || *latency.P99MS != 50 || latency.MaxMS == nil || *latency.MaxMS != 50 {
		t.Errorf("storage to receipt is %s, want 6 samples with p50 20, p99 50 and max 50", latencyText(latency))
	}
	slices.SortFunc(lost, func(x, y LostDelivery) int { return strings.Compare(x.SessionID, y.SessionID) })
	wantLost := []LostDelivery{
		{SessionID: "ses_a", StreamSeq: 3, Subject: squad, StoredAt: at(2 * time.Second)},
		{SessionID: "ses_absent", StreamSeq: 2, Subject: squad, StoredAt: at(time.Second)},
		{SessionID: "ses_b", StreamSeq: 3, Subject: squad, StoredAt: at(2 * time.Second)},
	}
	if !slices.Equal(lost, wantLost) || len(lost) != got.Lost {
		t.Errorf("the count named the lost deliveries %+v, want its %d lost deliveries %+v", lost, got.Lost, wantLost)
	}

	empty := DeliveryAccounting{}.CountStorageToReceipt(nil, NewRecipientLedger(), nil).StorageToReceipt
	if empty.Count != 0 || empty.P50MS != nil || empty.P99MS != nil || empty.MaxMS != nil {
		t.Errorf("with no receipt storage to receipt is %s, want 0 samples and no statistic", latencyText(empty))
	}
}

func TestADeliveryToASessionThatWentAwayIsCountedByItsReceiptAndItsStorage(t *testing.T) {
	t.Parallel()
	const id = "ses_away"
	subject := contracts.LegacyAgentSubject(id)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) time.Time { return start.Add(offset) }
	ledger := NewRecipientLedger()
	ledger.PutSession(SessionRecord{SessionID: id, State: SessionLive, ValidRow: true})
	const away, onTheWay = time.Hour, 2 * time.Minute
	for _, row := range []struct {
		name     string
		storedAt time.Duration
		received []uint64
		want     StorageToReceiptSummary
	}{
		{"received before it went away", away - time.Minute, []uint64{10}, StorageToReceiptSummary{Delivered: 1}},
		{"received after it went away", away + time.Second, []uint64{10}, StorageToReceiptSummary{Delivered: 1}},
		{"stored when it went away", away, nil, StorageToReceiptSummary{Absent: 1}},
		{"stored after it went away", away + time.Minute, nil, StorageToReceiptSummary{Absent: 1}},
		{"stored longer before than a delivery can take", away - onTheWay - time.Second, nil, StorageToReceiptSummary{Lost: 1}},
		{"stored just before, with a later message received", away - time.Second, []uint64{11}, StorageToReceiptSummary{Lost: 1}},
		{"stored just before, with only an earlier message received", away - time.Second, []uint64{9}, StorageToReceiptSummary{Undecided: 1}},
		{"stored just before, with nothing received", away - time.Second, nil, StorageToReceiptSummary{Undecided: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var frames []FrameTranscript
			for _, seq := range row.received {
				frames = append(frames, FrameTranscript{SessionID: id, StreamSeq: seq, ReceivedAt: at(row.storedAt)})
			}
			named := map[DeliveryOutcome]int{}
			got := DeliveryAccounting{Away: sessionAbsences{id: {{from: at(away)}}}, OnTheWay: onTheWay,
				Each: func(outcome DeliveryOutcome, _ LostDelivery) { named[outcome]++ },
			}.CountStorageToReceipt([]StoredMessage{{StreamSeq: 10, Subject: subject, StoredAt: at(row.storedAt)}}, ledger, frames)
			got.StorageToReceipt = LatencySummary{}
			row.want.Stored, row.want.Eligible = 1, 1
			if got != row.want {
				t.Errorf("the counts are %+v, want %+v", got, row.want)
			}
			if len(named) != 1 || named[DeliveryReceived] != got.Delivered || named[DeliveryLost] != got.Lost ||
				named[DeliveryAbsent] != got.Absent || named[DeliveryUndecided] != got.Undecided {
				t.Errorf("the count named %v, which is not what it counted: %+v", named, got)
			}
		})
	}
}

func latencyText(s LatencySummary) string {
	text := func(v *float64) string {
		if v == nil {
			return "none"
		}
		return strconv.FormatFloat(*v, 'g', -1, 64)
	}
	return "count " + strconv.Itoa(s.Count) + ", p50 " + text(s.P50MS) + ", p99 " + text(s.P99MS) + ", max " + text(s.MaxMS)
}

func sessionsTestServer(t *testing.T) *natsserver.Server {
	t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{Host: testport.LoopbackIP().String(), Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(srv.Shutdown)
	if !srv.ReadyForConnections(30 * time.Second) {
		t.Fatal("the NATS server did not start")
	}
	return srv
}

// Each registration sends its session's plugin and plugin version, as its spec gave them, on a
// start, a follow and a move alike, and its transcript keeps what the request named, untrimmed,
// with the client instance and whether a resume point went, and the times around the listener's
// receipt. The moves are to a replacement that joined under the address its run file gives, and one
// is of a session whose credential was revoked, which registers there with no connection. The
// whole-run ledger keeps every registration across record periods and each session's labels trimmed
// as the listener counts them.
func TestRegistrationsKeepEachSessionsPluginAndRequestTimes(t *testing.T) {
	t.Parallel()
	srv := sessionsTestServer(t)
	type received struct {
		request listenerwire.SubscribeRequest
		at      time.Time
	}
	var mu sync.Mutex
	var requests []received
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request listenerwire.SubscribeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("read registration: %v", err)
			http.Error(w, "unreadable", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, received{request: request, at: time.Now()})
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
			Mode: "consumer", StreamID: "stream-plugin", ConsumerStart: 8,
		}})
	}))
	t.Cleanup(listener.Close)
	var revoked atomic.Bool
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect: func(id string) (*nats.Conn, error) {
			if id == "ses_plugin_c" && revoked.Load() {
				return nil, errCredentialRevoked
			}
			return nats.Connect(srv.ClientURL())
		},
		Listeners: map[string]*listenerclient.Client{"a": {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      31, observed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.Abandon)
	if ledger := driver.driverLedger(); ledger.Registrations == nil || ledger.Stops == nil {
		t.Fatalf("the recorded empty ledger is %+v, want non-nil request lists", ledger)
	}
	ctx := testwait.Context(t)
	specs := []SessionSpec{
		{ID: "ses_plugin_a", Listener: "a", Plugin: " @sjawhar/pi-envoy ", PluginVersion: " 16.11.0 "},
		{ID: "ses_plugin_b", Listener: "a", Plugin: "@sjawhar/pi-envoy", PluginVersion: "16.12.1"},
		{ID: "ses_plugin_c", Listener: "a", Plugin: "@sjawhar/claude-envoy", PluginVersion: "1.0.0"},
	}
	for _, spec := range specs {
		spec.Policy, spec.RegistrationInterval = AnswerPolicy{DoneShare: 1}, time.Hour
		if err := driver.StartSession(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	firstSnapshot := driver.driverLedger()
	if err := driver.FollowTopics(ctx, specs[0].ID, []string{"notifications.team.plugin"}); err != nil {
		t.Fatal(err)
	}
	driver.ResetRecords()
	if got := driver.Registrations(); len(got) != 0 {
		t.Fatalf("the new record period kept %+v", got)
	}
	revoked.Store(true)
	if err := errors.Join(driver.RegisterListener("b", strings.TrimPrefix(listener.URL, "http://"), "a"),
		driver.MoveSession(ctx, specs[1].ID, "b"), driver.MoveSession(ctx, specs[2].ID, "b")); err != nil {
		t.Fatal(err)
	}
	ledger := driver.driverLedger()
	if len(firstSnapshot.Registrations) != 3 || len(ledger.Registrations) != 6 || len(driver.Registrations()) != 2 {
		t.Fatalf("registrations in first snapshot %d, whole run %d, current period %d; want 3, 6, 2", len(firstSnapshot.Registrations), len(ledger.Registrations), len(driver.Registrations()))
	}
	mu.Lock()
	taken := slices.Clone(requests)
	mu.Unlock()
	if len(taken) != 6 {
		t.Fatalf("the listener took %d requests, want 6", len(taken))
	}
	for i, specIndex := range []int{0, 1, 2, 0, 1, 2} {
		spec, rec, got := specs[specIndex], ledger.Registrations[i], taken[i]
		if got.request.Plugin != spec.Plugin || got.request.PluginVersion != spec.PluginVersion ||
			rec.Plugin != spec.Plugin || rec.PluginVersion != spec.PluginVersion || !rec.RequestRecorded ||
			rec.ClientInstanceID == "" || rec.ClientInstanceID != got.request.ClientInstanceID {
			t.Errorf("registration %d sent %+v and recorded %+v, want %s at %s with its client instance", i, got.request, rec, spec.Plugin, spec.PluginVersion)
		}
		if rec.SentAt.IsZero() || got.at.Before(rec.SentAt) || got.at.After(rec.At) {
			t.Errorf("registration %d reached the listener at %v outside [%v, %v]", i, got.at, rec.SentAt, rec.At)
		}
		wantResume := i >= 3
		if rec.ResumePresent != wantResume || (got.request.Delivery != nil && got.request.Delivery.Resume != nil) != wantResume ||
			wantResume && (rec.ResumeSeq != 7 || rec.ResumeStreamID != "stream-plugin") {
			t.Errorf("registration %d sent %+v and recorded %+v, want resume present %t", i, got.request.Delivery, rec, wantResume)
		}
		if i >= 3 && rec.ClientInstanceID != ledger.Registrations[specIndex].ClientInstanceID {
			t.Errorf("registration %d changed client instance from %s to %s", i, ledger.Registrations[specIndex].ClientInstanceID, rec.ClientInstanceID)
		}
	}
	if len(ledger.Sessions) != 3 {
		t.Fatalf("the ledger holds %+v, want all three sessions", ledger.Sessions)
	}
	for i, session := range ledger.Sessions {
		if session.Plugin != strings.TrimSpace(specs[i].Plugin) || session.PluginVersion != strings.TrimSpace(specs[i].PluginVersion) {
			t.Errorf("session %s's ledger labels are %q %q, want the trimmed request labels", session.SessionID, session.Plugin, session.PluginVersion)
		}
	}
}

// A registration that gets no answer, because its connection fails or its context ends while the
// listener holds it, is recorded with its request and the time it was sent, status 0, and no
// admitted session in the ledger: the listener may have counted it, so it is never dropped.
func TestUnansweredRegistrationsKeepTheRequestWithoutAdmission(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("context cancelled %t", cancelled), func(t *testing.T) {
			t.Parallel()
			srv := sessionsTestServer(t)
			received := make(chan time.Time, 1)
			release := make(chan struct{})
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received <- time.Now()
				if cancelled {
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Errorf("take listener connection: %v", err)
					return
				}
				_ = conn.Close()
			}))
			t.Cleanup(listener.Close)
			t.Cleanup(func() { close(release) })
			driver, err := NewListenerSessions(ListenerSessionsConfig{
				Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
				Listeners: map[string]*listenerclient.Client{"a": {URL: listener.URL, HTTP: listener.Client()}},
				Seed:      41, observed: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(driver.Abandon)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				ended <- driver.StartSession(ctx, SessionSpec{ID: "ses_unanswered", Listener: "a",
					Plugin: "@sjawhar/pi-envoy", PluginVersion: "16.12.1", Policy: AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour})
			}()
			var at time.Time
			select {
			case at = <-received:
			case <-ctx.Done():
				t.Fatal("the listener took no registration")
			}
			if cancelled {
				cancel()
			}
			select {
			case err := <-ended:
				if err == nil || cancelled && !errors.Is(err, context.Canceled) {
					t.Fatalf("the unanswered start returned %v, want the transport or context error", err)
				}
			case <-testwait.Context(t).Done():
				t.Fatal("the unanswered registration did not return")
			}
			registrations := driver.Registrations()
			if len(registrations) != 1 {
				t.Fatalf("the driver recorded %+v, want its one unanswered request", registrations)
			}
			rec := registrations[0]
			if !rec.RequestRecorded || rec.Status != 0 || rec.Err == "" || rec.ClientInstanceID == "" ||
				rec.Plugin != "@sjawhar/pi-envoy" || rec.PluginVersion != "16.12.1" ||
				rec.SentAt.IsZero() || at.Before(rec.SentAt) || rec.At.Before(at) {
				t.Errorf("the unanswered request reached the listener at %v and recorded %+v", at, rec)
			}
			ledger := driver.driverLedger()
			if len(ledger.Sessions) != 0 || !reflect.DeepEqual(ledger.Registrations, registrations) {
				t.Errorf("the unanswered request's ledger is %+v, want its request and no admitted session", ledger)
			}
			driver.ResetRecords()
			if ledger := driver.driverLedger(); len(driver.Registrations()) != 0 || !reflect.DeepEqual(ledger.Registrations, registrations) {
				t.Errorf("ResetRecords lost the whole-run unanswered attempt: %+v", ledger)
			}
		})
	}
}

// The knob session_plugins reads as its ordered pairs, and refuses an offer the listener would
// count as other values, or that names a pair twice.
func TestSessionPluginsRequireNamedDistinctPairs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		in   any
		want []sessionPlugin
		bad  bool
	}{
		{name: "absent"},
		{name: "three versions", in: []any{
			map[string]any{"plugin": "@sjawhar/pi-envoy", "plugin_version": "16.11.0"},
			map[string]any{"plugin": "@sjawhar/pi-envoy", "plugin_version": "16.12.1"},
			map[string]any{"plugin": "@sjawhar/claude-envoy", "plugin_version": "1.0.0"},
		}, want: []sessionPlugin{{Plugin: "@sjawhar/pi-envoy", PluginVersion: "16.11.0"},
			{Plugin: "@sjawhar/pi-envoy", PluginVersion: "16.12.1"}, {Plugin: "@sjawhar/claude-envoy", PluginVersion: "1.0.0"}}},
		{name: "not a list", in: "pi@1", bad: true},
		{name: "empty list", in: []any{}, bad: true},
		{name: "not a pair", in: []any{"pi@1"}, bad: true},
		{name: "no version", in: []any{map[string]any{"plugin": "pi"}}, bad: true},
		{name: "empty plugin", in: []any{map[string]any{"plugin": "", "plugin_version": "1"}}, bad: true},
		{name: "space in version", in: []any{map[string]any{"plugin": "pi", "plugin_version": " 1"}}, bad: true},
		{name: "non-string version", in: []any{map[string]any{"plugin": "pi", "plugin_version": 1}}, bad: true},
		{name: "repeated pair", in: []any{map[string]any{"plugin": "pi", "plugin_version": "1"}, map[string]any{"plugin": "pi", "plugin_version": "1"}}, bad: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := sessionPlugins(row.in)
			if (err != nil) != row.bad || !slices.Equal(got, row.want) {
				t.Errorf("session_plugins %v read %+v with error %v, want %+v (bad %t)", row.in, got, err, row.want, row.bad)
			}
		})
	}
}

// A registration pause waits for the registration in flight until the listener answered it and
// the driver recorded it in its transcripts and whole-run ledger, cancelling none. While paused,
// a keep-alive that comes due builds and sends nothing; once resumed it registers, and a second
// resume does nothing. The test resumes before it stops the session and before the driver's
// Abandon, as the pause's contract asks.
func TestPauseRegistrationsWaitsForRecordingAndResumesDueKeepalives(t *testing.T) {
	t.Parallel()
	srv := sessionsTestServer(t)
	requests := make(chan time.Time, 8)
	releaseSecond := make(chan struct{})
	releaseThird := make(chan struct{})
	freeSecond := sync.OnceFunc(func() { close(releaseSecond) })
	freeThird := sync.OnceFunc(func() { close(releaseThird) })
	var calls, clockCalls atomic.Int64
	var recording atomic.Bool
	reachedRecording := make(chan struct{})
	markRecording := sync.OnceFunc(func() { close(reachedRecording) })
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			_, _ = w.Write([]byte(`{"deleted":true}`))
			return
		}
		n := calls.Add(1)
		requests <- time.Now()
		switch n {
		case 2:
			select {
			case <-releaseSecond:
				recording.Store(true)
			case <-r.Context().Done():
				t.Error("the pause cancelled the in-flight registration")
				return
			}
		case 3:
			select {
			case <-releaseThird:
			case <-r.Context().Done():
				t.Error("the pause cancelled the due keepalive")
				return
			}
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(listener.Close)
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
		Listeners: map[string]*listenerclient.Client{"a": {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      51, observed: true,
		Now: func() time.Time {
			clockCalls.Add(1)
			if recording.Load() {
				markRecording()
			}
			return time.Now()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.Abandon)
	ctx := testwait.Context(t)
	const id = "ses_pause"
	if err := driver.StartSession(ctx, SessionSpec{ID: id, Listener: "a", Policy: AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the first registration", requests)
	followed := make(chan error, 1)
	go func() { followed <- driver.FollowTopics(ctx, id, []string{"notifications.team.pause"}) }()
	testwait.Receive(t, "the in-flight registration", requests)
	paused := make(chan struct{})
	var resume func()
	go func() {
		resume = driver.PauseRegistrations()
		close(paused)
	}()
	unlockRecord := func() {}
	defer func() {
		freeSecond()
		freeThird()
		unlockRecord()
		testwait.Receive(t, "the registration pause before shutdown", paused)
		resume()
	}()
	testwait.Quiet(t, "a pause before the in-flight answer", paused, 30*time.Millisecond,
		"the held HTTP request has no answer yet; the pause must still wait for that request")
	driver.mu.Lock()
	unlockRecord = sync.OnceFunc(driver.mu.Unlock)
	freeSecond()
	testwait.Receive(t, "the answer reaching registration recording", reachedRecording)
	testwait.Quiet(t, "a pause before the ledger append", paused, 30*time.Millisecond,
		"the driver mutex blocks the transcript and ledger append after the HTTP answer; the gate must cover that append")
	unlockRecord()
	testwait.Receive(t, "the pause after the ledger append", paused)
	if err := testwait.Receive(t, "the in-flight registration returning", followed); err != nil {
		t.Fatal(err)
	}
	if len(driver.Registrations()) != 2 || len(driver.driverLedger().Registrations) != 2 {
		t.Fatal("the pause returned before the in-flight registration reached both records")
	}
	before := clockCalls.Load()
	if err := driver.SetRegistrationInterval(id, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	testwait.Quiet(t, "a due keepalive while paused", requests, 50*time.Millisecond,
		"the nanosecond keepalive is due during the pause; it must wait rather than send")
	if clockCalls.Load() != before {
		t.Fatal("a registration stamped its request while paused")
	}
	resume()
	resume()
	testwait.Receive(t, "the due keepalive after resume", requests)
	if err := driver.SetRegistrationInterval(id, time.Hour); err != nil {
		t.Fatal(err)
	}
	freeThird()
	testwait.Until(t, "the due keepalive recorded after resume", func() (int, bool) {
		n := len(driver.Registrations())
		return n, n == 3 && len(driver.driverLedger().Registrations) == 3
	})
	if err := driver.StopSession(ctx, id); err != nil {
		t.Fatalf("stop after resume: %v", err)
	}
}

// A session whose registration the listener did not accept registers again after the plugin's retry
// pause, with the topics it follows then, until one is accepted. From then on its interval paces it
// again: an hour, so no other registration comes. A 404 for the session is the system's only for a
// call that overlaps the time it had no accepted registration.
func TestARefusedRegistrationIsTriedAgainUntilOneIsAccepted(t *testing.T) {
	t.Parallel()
	srv := sessionsTestServer(t)
	arrived := make(chan []string, 64)
	var calls atomic.Int64
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/interests/subscribe" {
			_, _ = w.Write([]byte(`{"deleted":true}`))
			return
		}
		var body listenerwire.SubscribeRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("a registration does not read: %v", err)
			return
		}
		if n := calls.Add(1); n == 2 || n == 3 {
			http.Error(w, "refused", http.StatusServiceUnavailable)
		} else {
			_, _ = w.Write([]byte(`{}`))
		}
		arrived <- body.Topics
	}))
	t.Cleanup(listener.Close)
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
		Listeners: map[string]*listenerclient.Client{"a": {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      59, observed: true, registrationRetry: func() time.Duration { return 50 * time.Millisecond },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.Abandon)
	ctx := testwait.Context(t)
	const id = "ses_retry"
	if err := driver.StartSession(ctx, SessionSpec{ID: id, Listener: "a", Policy: AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the start's registration", arrived)
	before := time.Now()
	followed := []string{"notifications.team.a"}
	if err := driver.FollowTopics(ctx, id, followed); err == nil {
		t.Fatal("the refused topic change returned no error")
	}
	testwait.Receive(t, "the refused topic change", arrived)
	if now := time.Now(); !driver.unregistered(id, now, now) || driver.unregistered(id, before.Add(-time.Second), before.Add(-time.Millisecond)) {
		t.Error("the session counts as registered after the refusal, or as unregistered before it")
	}
	for _, what := range []string{"the first retry", "the second retry"} {
		if got := testwait.Receive(t, what, arrived); !slices.Equal(got, followed) {
			t.Errorf("%s names %v, want the followed %v", what, got, followed)
		}
	}
	registrations := testwait.Until(t, "the accepted retry recorded", func() ([]RegistrationTranscript, bool) {
		all := driver.Registrations()
		return all, len(all) == 4
	})
	for i, want := range []struct {
		status    int
		keepAlive bool
	}{{200, false}, {503, false}, {503, true}, {200, true}} {
		if got := registrations[i]; got.Status != want.status || got.KeepAlive != want.keepAlive {
			t.Errorf("registration %d has status %d and keep-alive %t, want %+v", i, got.Status, got.KeepAlive, want)
		}
	}
	var refusal *listenerclient.Refusal
	if refused := driver.takeRefusedKeepAlives(); len(refused) != 1 || refused[0].SessionID != id || refused[0].ListenerInstance != "a" ||
		!errors.As(refused[0].err, &refusal) || refusal.Status != http.StatusServiceUnavailable || refused[0].due.IsZero() || refused[0].due.After(refused[0].SentAt) {
		t.Errorf("the driver keeps the refused keep-alives %+v, want the first retry alone, due before it was sent", refused)
	}
	if again := driver.takeRefusedKeepAlives(); len(again) != 0 {
		t.Errorf("the refused keep-alives are given twice: %+v", again)
	}
	if accepted := registrations[3].At; driver.unregistered(id, accepted.Add(time.Millisecond), accepted.Add(time.Second)) || !driver.unregistered(id, before, accepted.Add(time.Second)) {
		t.Error("the session counts as unregistered after the accepted retry, or a call that began before it does not overlap")
	}
	testwait.Quiet(t, "a registration after the accepted one", arrived, 200*time.Millisecond, "the session's interval is an hour")
}

func TestARefusedTopicRemovalKeepsThePreviousFollows(t *testing.T) {
	t.Parallel()
	srv := sessionsTestServer(t)
	registrations := make(chan listenerwire.SubscribeRequest, 64)
	removals := make(chan listenerwire.UnsubscribeRequest, 1)
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/interests/subscribe":
			var body listenerwire.SubscribeRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("read registration: %v", err)
				return
			}
			_, _ = w.Write([]byte(`{}`))
			registrations <- body
		case "/v1/interests/unsubscribe":
			var body listenerwire.UnsubscribeRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("read topic removal: %v", err)
				return
			}
			removals <- body
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			http.Error(w, "refused", http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(listener.Close)
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
		Listeners: map[string]*listenerclient.Client{"a": {URL: listener.URL, HTTP: listener.Client()}},
		Seed:      61, observed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.Abandon)
	t.Cleanup(free)
	ctx := testwait.Context(t)
	const id = "ses_remove_refused"
	const old = "notifications.team.old"
	initialTopics := []string{old, contracts.LegacyAgentSubject(id), contracts.RoleTopicPrefix + "team.lead"}
	if err := driver.StartSession(ctx, SessionSpec{
		ID: id, Listener: "a", Topics: initialTopics, Policy: AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	initial := testwait.Receive(t, "the initial registration", registrations)
	followErr := make(chan error, 1)
	go func() {
		followErr <- driver.FollowTopics(ctx, id, []string{"notifications.team.new"})
	}()
	removal := testwait.Receive(t, "the held topic removal", removals)
	if removal.SessionID != id || removal.ClientInstanceID == "" || removal.ClientInstanceID != initial.ClientInstanceID || !slices.Equal(removal.Topics, []string{old}) {
		t.Errorf("topic removal = %+v, want only %s from %s's existing client instance", removal, old, id)
	}
	if err := driver.SetRegistrationInterval(id, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	testwait.Quiet(t, "a registration while topic removal has no answer", registrations, 100*time.Millisecond,
		"topic removal and the session's keep-alive share one registration turn")
	free()
	var refusal *listenerclient.Refusal
	if err := testwait.Receive(t, "the refused topic change's return", followErr); !errors.As(err, &refusal) || refusal.Status != http.StatusServiceUnavailable {
		t.Fatalf("topic change returned %v, want the removal's 503 refusal", err)
	}
	keepAlive := testwait.Receive(t, "the keep-alive after the refused removal", registrations)
	if err := driver.SetRegistrationInterval(id, time.Hour); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keepAlive.Topics, initialTopics) || keepAlive.ClientInstanceID != initial.ClientInstanceID || keepAlive.Delivery == nil || initial.Delivery == nil || keepAlive.Delivery.Epoch != initial.Delivery.Epoch {
		t.Errorf("keep-alive after refused removal = %+v, want the previous follows and client identity %+v", keepAlive, initial)
	}
	recorded := testwait.Until(t, "the keep-alive recorded after refused removal", func() ([]RegistrationTranscript, bool) {
		all := driver.Registrations()
		return all, len(all) >= 2
	})
	for _, registration := range recorded {
		if !slices.Equal(registration.Topics, initialTopics) {
			t.Errorf("registration after refused removal claims %v, want unchanged %v", registration.Topics, initialTopics)
		}
	}
	for _, registration := range driver.driverLedger().Registrations {
		if !slices.Equal(registration.Topics, initialTopics) {
			t.Errorf("ledger claims replaced follows %v after refused removal, want %v", registration.Topics, initialTopics)
		}
	}
}

// The pause before a retry is the plugin's: 20 to 40 seconds.
func TestARegistrationRetryWaitsAsThePluginDoes(t *testing.T) {
	t.Parallel()
	drawn := map[time.Duration]bool{}
	for range 50 {
		pause := registrationRetry()
		if pause < 20*time.Second || pause > 40*time.Second {
			t.Fatalf("a retry waits %s, want 20 to 40 s", pause)
		}
		drawn[pause] = true
	}
	if len(drawn) == 1 {
		t.Error("every retry waits the same time, so refused sessions would register together again")
	}
}

// A session's keep-alive and its topic change never reach the listener at once: each waits for
// the other's answer, as the plugin makes its registrations one at a time. So the listener takes
// them in the order the session made them, and a keep-alive names the topics of the session's last
// registration before it: never a set the listener has not taken yet, and never one a topic change
// has replaced. The listener holds the first of the two until the test frees it.
func TestASessionsKeepAliveAndTopicChangeNeverOverlap(t *testing.T) {
	t.Parallel()
	followed := []string{"notifications.team.a", "notifications.team.b"}
	for _, tc := range []struct {
		name           string
		keepAliveFirst bool
	}{
		{"a topic change while a keep-alive is in flight", true},
		{"a keep-alive due while a topic change is in flight", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := sessionsTestServer(t)
			arrived := make(chan []string, 64)
			release := make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			var calls atomic.Int64
			var mu sync.Mutex
			var taken []string
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/interests/subscribe" {
					_, _ = w.Write([]byte(`{"deleted":true}`))
					return
				}
				var body listenerwire.SubscribeRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("a registration does not read: %v", err)
					return
				}
				// The test reads the first three, and the keep-alives of 1 ns bring any number more.
				select {
				case arrived <- body.Topics:
				default:
				}
				if calls.Add(1) == 2 {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				mu.Lock()
				taken = body.Topics
				mu.Unlock()
				_, _ = w.Write([]byte(`{}`))
			}))
			t.Cleanup(listener.Close)
			driver, err := NewListenerSessions(ListenerSessionsConfig{
				Connect:   func(string) (*nats.Conn, error) { return nats.Connect(srv.ClientURL()) },
				Listeners: map[string]*listenerclient.Client{"a": {URL: listener.URL, HTTP: listener.Client()}},
				Seed:      53, observed: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(driver.Abandon)
			t.Cleanup(free)
			ctx := testwait.Context(t)
			const id = "ses_overlap"
			if err := driver.StartSession(ctx, SessionSpec{ID: id, Listener: "a", Policy: AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour}); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the start's registration", arrived)
			interval := func(d time.Duration) {
				if err := driver.SetRegistrationInterval(id, d); err != nil {
					t.Fatal(err)
				}
			}
			followErr := make(chan error, 1)
			follow := func() { go func() { followErr <- driver.FollowTopics(ctx, id, followed) }() }
			if tc.keepAliveFirst {
				interval(time.Nanosecond)
				testwait.Receive(t, "the held keep-alive", arrived)
				interval(time.Hour)
				follow()
			} else {
				follow()
				testwait.Receive(t, "the held topic change", arrived)
				interval(time.Nanosecond)
			}
			testwait.Quiet(t, "a second registration while the first has no answer", arrived, 100*time.Millisecond,
				"the listener holds the session's first registration unanswered; its other registration must wait for that answer")
			free()
			if got := testwait.Receive(t, "the registration that waited", arrived); !slices.Equal(got, followed) {
				t.Errorf("the registration after the held one names %v, want the followed %v", got, followed)
			}
			if err := testwait.Receive(t, "the topic change's return", followErr); err != nil {
				t.Fatal(err)
			}
			interval(time.Hour)
			registrations := testwait.Until(t, "the keep-alive and the topic change recorded", func() ([]RegistrationTranscript, bool) {
				all := driver.Registrations()
				keepAlives := 0
				for _, r := range all {
					if r.KeepAlive {
						keepAlives++
					}
				}
				return all, len(all) >= 3 && keepAlives >= 1
			})
			var current []string
			for _, r := range registrations {
				if !r.KeepAlive {
					current = r.Topics
					continue
				}
				if !slices.Equal(r.Topics, current) {
					t.Errorf("a keep-alive sent at %s names %v, want the topics of the session's last registration before it, %v", r.SentAt, r.Topics, current)
				}
			}
			if err := driver.StopSession(ctx, id); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(taken, followed) {
				t.Errorf("the listener's last registration of the session names %v, want the followed %v", taken, followed)
			}
		})
	}
}

func TestAPhaseCountsWhatItsRecipientsHadByTheSettle(t *testing.T) {
	t.Parallel()
	const squad, left = "notifications.team.squad", "notifications.team.left"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	ledger := NewRecipientLedger()
	followed(ledger, "ses_a", at(0), squad, left)
	followed(ledger, "ses_a", at(3000), squad)
	followed(ledger, "ses_b", at(0))
	stored := []StoredMessage{
		{StreamSeq: 1, Subject: squad, StoredAt: at(999)}, {StreamSeq: 2, Subject: left, StoredAt: at(1000)}, {StreamSeq: 3, Subject: left, StoredAt: at(2000)},
		{StreamSeq: 4, Subject: squad, StoredAt: at(4000)}, {StreamSeq: 5, Subject: squad, StoredAt: at(4500)}, {StreamSeq: 6, Subject: squad, StoredAt: at(5000)},
	}
	frames := []FrameTranscript{
		{SessionID: "ses_a", StreamSeq: 1, ReceivedAt: at(1001)}, {SessionID: "ses_a", StreamSeq: 2, ReceivedAt: at(1010)},
		{SessionID: "ses_a", StreamSeq: 4, ReceivedAt: at(4010)}, {SessionID: "ses_b", StreamSeq: 4, ReceivedAt: at(4011)}, {SessionID: "ses_b", StreamSeq: 4, ReceivedAt: at(4012)},
		{SessionID: "ses_a", StreamSeq: 5, ReceivedAt: at(9001)}, {SessionID: "ses_a", StreamSeq: 6, ReceivedAt: at(5001)},
	}
	delivery := func(session string, m StoredMessage) LostDelivery {
		return LostDelivery{SessionID: session, StreamSeq: m.StreamSeq, Subject: m.Subject, StoredAt: m.StoredAt}
	}
	for _, row := range []struct {
		name    string
		settled time.Time
		lost    []LostDelivery
	}{
		{"a receipt after the settle came too late", at(9000), []LostDelivery{delivery("ses_a", stored[2]), delivery("ses_a", stored[4])}},
		{"with no settle the receipts count until the transcripts were read", time.Time{}, []LostDelivery{delivery("ses_a", stored[2])}},
	} {
		got := countPhase(phaseWindow{rampEnd: at(1000), ended: at(5000), settled: row.settled, cut: at(9500)}, stored, frames, nil, ledger.changes())
		if !slices.Equal(got.lost, row.lost) || got.summary.Lost != len(row.lost) || got.summary.Eligible != 4 || got.summary.Delivered != 4-len(row.lost) || got.summary.Stored != 4 {
			t.Errorf("%s: counted %+v with lost %+v, want 4 owed and lost %+v", row.name, got.summary, got.lost, row.lost)
		}
		if want := []LostDelivery{delivery("ses_b", stored[3])}; !slices.Equal(got.unowed, want) {
			t.Errorf("%s: the receipts nobody was owed are %+v, want %+v once", row.name, got.unowed, want)
		}
	}
}

func TestAPhasesRecordShowsItsCountsAgain(t *testing.T) {
	t.Parallel()
	const squad = "notifications.team.squad"
	at := func(ms int) time.Time {
		return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(ms) * time.Millisecond)
	}
	ledger := NewRecipientLedger()
	for _, id := range []string{"ses_a", "ses_b", "ses_c", "ses_d"} {
		followed(ledger, id, at(0), map[string][]string{"ses_c": {squad}}[id]...)
	}
	ledger.reads("ses_d", false, at(3050))
	ledger.PutRole(RoleRecord{Role: "reviewer", HolderSessionID: "ses_a", KeptCopy: true})
	ledger.PutRole(RoleRecord{Role: "reviewer", HolderSessionID: "ses_b", AskedAt: at(2400), Since: at(2410), KeptCopy: true})
	ledger.PutRole(RoleRecord{Role: "planner", HolderSessionID: "ses_b", KeptCopy: true})
	ledger.PutRole(RoleRecord{Role: "planner", HolderSessionID: "ses_d", AskedAt: at(3150), Since: at(3160), KeptCopy: true})
	role := func(seq uint64, ms int, name, holder, sender string, forwards ...*RoleFrameForward) StoredMessage {
		m := StoredMessage{StreamSeq: seq, Subject: contracts.LegacyAgentSubject(holder), StoredAt: at(ms), RecipientKind: RecipientRole, Role: name, SenderSession: sender}
		for _, forward := range forwards {
			forward.StoredAt, forward.Previous, m.RoleForwards = at(ms+500), m.RoleForwards, forward
		}
		return m
	}
	stored := []StoredMessage{
		{StreamSeq: 10, Subject: squad, StoredAt: at(1100)},
		role(11, 2000, "reviewer", "ses_a", "ses_c", &RoleFrameForward{SessionID: "ses_b", StreamSeq: 13}),
		role(13, 2500, "reviewer", "ses_b", "ses_c"),
		role(14, 2100, "reviewer", "ses_a", "ses_b", &RoleFrameForward{SessionID: "ses_b", StreamSeq: 16}),
		role(16, 2600, "reviewer", "ses_b", "ses_b"),
		role(18, 2200, "reviewer", "ses_a", "ses_c", &RoleFrameForward{SessionID: "ses_b", StreamSeq: 19}),
		role(19, 2700, "reviewer", "ses_b", "ses_c"),
		{StreamSeq: 20, Subject: squad, StoredAt: at(3000)},
		role(21, 3100, "planner", "ses_b", "ses_c", &RoleFrameForward{SessionID: "ses_d", StreamSeq: 22}),
		role(22, 3200, "planner", "ses_d", "ses_c"),
	}
	received := func(session string, seq uint64, storedAt, receivedAt int) FrameTranscript {
		i := slices.IndexFunc(stored, func(m StoredMessage) bool { return m.StreamSeq == seq })
		return FrameTranscript{SessionID: session, StreamSeq: seq, Subject: stored[i].Subject, StoredAt: at(storedAt), ReceivedAt: at(receivedAt), GapHeader: seq == 13}
	}
	frames := []FrameTranscript{received("ses_c", 10, 1100, 1105), received("ses_c", 10, 1100, 1110), received("ses_b", 13, 2500, 2520), received("ses_b", 16, 2600, 2640)}
	window := phaseWindow{rampEnd: at(1000), ended: at(5000), settled: at(6000), cut: at(6100), onTheWay: time.Second}
	counted := countPhase(window, stored, frames, []RegistrationTranscript{}, ledger.changes())
	if c := counted.summary; c.Eligible != 9 || c.Delivered != 4 || c.DeliveredTwice != 1 || c.Lost != 3 || c.Absent != 2 || c.Gaps != 1 || len(counted.unowed) != 0 {
		t.Fatalf("the phase counts %+v with the unowed receipts %v, want 9 owed: 4 delivered, 1 twice, 3 lost and 2 absent, with 1 gap", c, counted.unowed)
	}
	if want := latencySummary([]float64{5, 520, 20, 540}); !sameLatency(counted.summary.StorageToReceipt, want) {
		t.Fatalf("the phase's storage-to-receipt times are %+v, want %+v", counted.summary.StorageToReceipt, want)
	}
	record := func() (PhaseRecord, RecipientChanges) {
		return PhaseRecord{PhaseMeasures: PhaseMeasures{Name: "one-times", RampEndAt: window.rampEnd, EndedAt: window.ended, SettledAt: &window.settled, ComparisonCutAt: window.cut,
			Counts: new(counted.summary), LostDeliveries: slices.Clone(counted.lost), UndecidedDeliveries: counted.undecided, UnowedReceipts: counted.unowed, RoleForwards: slices.Clone(counted.forwarded)},
			Registrations: []RegistrationTranscript{}, Frames: slices.Clone(frames), StoredMessages: slices.Clone(counted.followed), UnfollowedStored: maps.Clone(counted.others)}, ledger.changes()
	}
	if p, changes := record(); len(p.StoredMessages) != len(stored) || len(recordIssues(t, window.onTheWay, p, changes)) > 0 {
		t.Errorf("the phase's stored record shows other counts than its own: %v", recordIssues(t, window.onTheWay, p, changes))
	}
	for _, row := range []struct {
		name   string
		change func(*PhaseRecord, *RecipientChanges)
	}{
		{"a stored message left out", func(p *PhaseRecord, _ *RecipientChanges) { p.StoredMessages = p.StoredMessages[1:] }},
		{"one more message that nobody follows", func(p *PhaseRecord, _ *RecipientChanges) { p.UnfollowedStored["notifications.team.other"]++ }},
		{"no stored messages", func(p *PhaseRecord, _ *RecipientChanges) { p.StoredMessages = nil }},
		{"a receipt left out", func(p *PhaseRecord, _ *RecipientChanges) { p.Frames = p.Frames[:3] }},
		{"a forward left out", func(p *PhaseRecord, _ *RecipientChanges) { p.RoleForwards = p.RoleForwards[1:] }},
		{"a loss under another session", func(p *PhaseRecord, _ *RecipientChanges) { p.LostDeliveries[0].SessionID = "ses_b" }},
		{"a claim left out", func(_ *PhaseRecord, c *RecipientChanges) { c.Claims = c.Claims[1:] }},
		{"a claim after the message", func(_ *PhaseRecord, c *RecipientChanges) {
			c.Claims[1].AskedAt, c.Claims[1].AnsweredAt = at(2650), new(at(2660))
		}},
		{"a follow left out", func(_ *PhaseRecord, c *RecipientChanges) {
			c.Follows = slices.DeleteFunc(c.Follows, func(f FollowChange) bool { return len(f.Topics) > 0 })
		}},
		{"an absence left out", func(_ *PhaseRecord, c *RecipientChanges) { c.Absences = []SessionAbsence{} }},
	} {
		p, changes := record()
		row.change(&p, &changes)
		if len(recordIssues(t, window.onTheWay, p, changes)) == 0 {
			t.Errorf("%s: the judge finds the phase's counts in the changed record", row.name)
		}
	}
}

func followed(ledger *RecipientLedger, id string, at time.Time, topics ...string) {
	ledger.askFollow(id, topics, at)
	ledger.follow(id, topics, at.Add(time.Millisecond))
}
