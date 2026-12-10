package envoyload

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
	if first.SessionID != id || first.ListenerInstance != instance || first.ListenerAddr != listener.URL || first.Status != http.StatusOK ||
		first.ConsumerStart != 1 || first.GapAnswer || first.ResumeSeq != 0 || !slices.Equal(first.Topics, []string{subject}) || first.Err != "" {
		t.Errorf("the first registration is %+v, want %s's at %s answered 200 with consumer start 1 and no resume point", first, id, instance)
	}
	if second.ResumeStreamID != "stream-a" || second.ResumeSeq != lastDone || !slices.Equal(second.Topics, []string{subject, "notifications.team.other"}) {
		t.Errorf("the second registration is %+v, want it to resume stream-a from %d, the last frame answered done", second, lastDone)
	}
	listenerMu.Lock()
	defer listenerMu.Unlock()
	if len(registered) != 2 || !registered[0].Delivery.Consumer || registered[0].Delivery.Epoch == "" || registered[0].SessionID != id {
		t.Errorf("the listener got registrations %+v, want two asking %s's consumer delivery with its epoch", registered, id)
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
			summary := DeliveryAccounting{Registrations: registrations}.CountStorageToReceipt(nil, NewRecipientLedger(), frames, nil)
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
// times from storage to each first receipt give p50, p99 and max by nearest rank.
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
		// Stored, and in no transcript.
		{StreamSeq: 3, Subject: squad, StoredAt: at(2 * time.Second)},
		{StreamSeq: 4, Subject: contracts.LegacyAgentSubject("ses_holder"), StoredAt: at(3 * time.Second), RecipientKind: RecipientRole},
		{StreamSeq: 5, Subject: bus.KeptRoleSubject("planner"), StoredAt: at(4 * time.Second), RecipientKind: RecipientRole},
		{StreamSeq: 6, Subject: "notifications.team.nobody", StoredAt: at(5 * time.Second)},
	}
	frames := []FrameTranscript{
		{SessionID: "ses_a", StreamSeq: 1, ReceivedAt: at(10 * time.Millisecond), GapHeader: true},
		{SessionID: "ses_b", StreamSeq: 1, ReceivedAt: at(20 * time.Millisecond), GapHeader: true},
		{SessionID: "ses_absent", StreamSeq: 1, ReceivedAt: at(30 * time.Millisecond)},
		// The same message to the same recipient again: delivered twice, no second delivery.
		{SessionID: "ses_a", StreamSeq: 1, Delivered: 2, ReceivedAt: at(500 * time.Millisecond)},
		{SessionID: "ses_a", StreamSeq: 2, ReceivedAt: at(time.Second + 40*time.Millisecond)},
		{SessionID: "ses_b", StreamSeq: 2, ReceivedAt: at(time.Second + 50*time.Millisecond)},
		{SessionID: "ses_holder", StreamSeq: 4, ReceivedAt: at(3*time.Second + 5*time.Millisecond)},
	}
	// ses_a's registration told the gap its first frame's Envoy-Gap repeats: one notice; ses_b's
	// Envoy-Gap came with no answer before it: a notice of its own.
	accounting := DeliveryAccounting{Registrations: []RegistrationTranscript{
		{SessionID: "ses_a", At: at(-time.Second), GapAnswer: true, Status: http.StatusOK},
		{SessionID: "ses_b", At: at(-time.Second), Status: http.StatusOK},
	}}
	got := accounting.CountStorageToReceipt(stored, ledger, frames, map[string]bool{"ses_absent": true})

	want := StorageToReceiptSummary{Stored: 6, Eligible: 10, Delivered: 5, DeliveredTwice: 1, Lost: 2, Absent: 3, Gaps: 2}
	latency := got.StorageToReceipt
	got.StorageToReceipt = LatencySummary{}
	if got != want {
		t.Errorf("the counts are %+v, want %+v", got, want)
	}
	if got.Delivered+got.Lost+got.Absent != got.Eligible {
		t.Errorf("delivered %d + lost %d + absent %d is not the %d deliveries: a delivery was left out", got.Delivered, got.Lost, got.Absent, got.Eligible)
	}
	// The first receipts: 10 and 20 ms for 1, 40 and 50 ms for 2, 5 ms for 4.
	if latency.Count != 5 || latency.P50MS == nil || *latency.P50MS != 20 || latency.P99MS == nil || *latency.P99MS != 50 || latency.MaxMS == nil || *latency.MaxMS != 50 {
		t.Errorf("storage to receipt is %s, want 5 samples with p50 20, p99 50 and max 50", latencyText(latency))
	}

	empty := DeliveryAccounting{}.CountStorageToReceipt(nil, NewRecipientLedger(), nil, nil).StorageToReceipt
	if empty.Count != 0 || empty.P50MS != nil || empty.P99MS != nil || empty.MaxMS != nil {
		t.Errorf("with no receipt storage to receipt is %s, want 0 samples and no statistic", latencyText(empty))
	}
}

// latencyText is s with its statistics written out, nil as none.
func latencyText(s LatencySummary) string {
	text := func(v *float64) string {
		if v == nil {
			return "none"
		}
		return strconv.FormatFloat(*v, 'g', -1, 64)
	}
	return "count " + strconv.Itoa(s.Count) + ", p50 " + text(s.P50MS) + ", p99 " + text(s.P99MS) + ", max " + text(s.MaxMS)
}

// sessionsTestServer is a NATS server in this process on a free loopback port, shut down when the
// test ends.
func sessionsTestServer(t *testing.T) *natsserver.Server {
	t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true})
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
