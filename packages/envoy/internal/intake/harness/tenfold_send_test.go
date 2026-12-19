//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/envoyload"
)

// The check's offered load: GitHub deliveries at the mix each second, the one minute of phase 1
// at the higher rate, and the stage's own Slack event each second.
const (
	tenfoldRate        = 306
	tenfoldBurstRate   = 577
	tenfoldPhase1      = 15 * time.Minute
	tenfoldBurstMinute = 7
	tenfoldStopped     = time.Hour
	tenfoldDrainBound  = 2 * time.Hour
	// tenfoldSendTimeout bounds one request: a 25 MiB body stored with three copies included.
	tenfoldSendTimeout = 2 * time.Minute
)

// The kinds of send the stage records.
const (
	tenfoldReplay   = "replay"
	tenfoldPair     = "pair"
	tenfoldVolume   = "volume"
	tenfoldSlackKey = "slack-feed"
)

// tenfoldSend is the answer to one request the stage made.
type tenfoldSend struct {
	Kind      string    `json:"kind"`
	Route     string    `json:"route"`
	Event     string    `json:"event"`
	SenderID  string    `json:"sender_id"`
	Body      string    `json:"body,omitempty"`
	Bytes     int       `json:"bytes,omitempty"`
	SentAt    time.Time `json:"sent_at"`
	LatencyMs float64   `json:"latency_ms"`
	Status    int       `json:"status"`
	Err       string    `json:"err,omitempty"`
}

func (s tenfoldSend) accepted() bool { return s.Status >= 200 && s.Status < 300 }

// tenfoldWindowSend is one 2xx send whose sender id the failing-lane phase reconciles.
type tenfoldWindowSend struct {
	SenderID string
	SentAt   time.Time
}

// tenfoldTraffic drives the offered load from T0 on and keeps the account of every answer: the
// counts the comparison with the processor reads, each answer that was not 2xx, and, from the
// failing lane's start on, each accepted check_run and Slack send by its sender id.
type tenfoldTraffic struct {
	baseURL      string
	githubSecret string
	slackSecret  string
	corpus       *tenfoldCorpus
	client       *http.Client
	run          string

	sends   *tenfoldLog
	minutes *tenfoldLog
	window  *tenfoldLog

	mu          sync.Mutex
	t0          time.Time
	rate        func(minute int) float64
	windowStart time.Time
	windowEnd   time.Time
	accepted    map[string]int64
	refused     map[string]int64
	sent        map[string]int64
	checkRuns   []tenfoldWindowSend
	slackIDs    []tenfoldWindowSend
	segments    []map[string]any
	slackNext   int64
	verifyLead  time.Duration
	stopping    bool
	senders     sync.WaitGroup
	volumeDone  chan struct{}
	volumeSends []tenfoldSend
	pairSends   []tenfoldSend
	// pairsHeldFrom, while set, holds each pair whose time falls at or after it: the failing
	// lane's 61 pairs are the phase's, and no pair is sent from the window's end until the lane
	// answers again. pairsHeld counts each held template send.
	pairsHeldFrom time.Time
	pairsHeld     int
	// answers counts each answer by the second its send was sent in, then by kind and route, so
	// the offered load of any window of whole seconds can be judged (Offered).
	answers map[int64]map[string]tenfoldTally
	// inFlight holds when each send or replay segment not yet accounted began, by its number.
	inFlight map[uint64]time.Time
	begun    uint64
}

func tenfoldNewTraffic(stack *Stack, corpus *tenfoldCorpus, sends, minutes, window *tenfoldLog, run string) *tenfoldTraffic {
	return &tenfoldTraffic{
		baseURL:      "http://" + stack.Receiver().Address,
		githubSecret: stack.Receiver().Env["ENVOY_GITHUB_WEBHOOK_SECRET"],
		slackSecret:  stack.Receiver().Env["ENVOY_SLACK_SIGNING_SECRET"],
		corpus:       corpus,
		client: &http.Client{
			Transport: &http.Transport{Proxy: nil, MaxIdleConns: 1024, MaxIdleConnsPerHost: 1024, IdleConnTimeout: 90 * time.Second},
			Timeout:   tenfoldSendTimeout,
			// A webhook redirect must not carry a signature to another address.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		run:      run,
		sends:    sends,
		minutes:  minutes,
		window:   window,
		accepted: map[string]int64{},
		refused:  map[string]int64{},
		sent:     map[string]int64{},
		answers:  map[int64]map[string]tenfoldTally{},
		inFlight: map[uint64]time.Time{},
	}
}

// measureVerify times one complete verification of the GitHub view, as each replay segment makes
// before its first send, so each segment starts that much before its minute.
func (tr *tenfoldTraffic) measureVerify(t testing.TB) time.Duration {
	t.Helper()
	start := time.Now()
	if _, _, err := envoyload.LoadAndVerifyCorpus(tr.corpus.ViewDir); err != nil {
		t.Fatalf("verify the GitHub-only view: %v", err)
	}
	tr.verifyLead = time.Since(start)
	return tr.verifyLead
}

// Start begins the load at t0: one replay segment each minute through envoyload.ReplayCorpus at
// the rate rate gives the minute, the two minute templates each minute, and one Slack event each
// second, until Stop.
func (tr *tenfoldTraffic) Start(t0 time.Time, rate func(minute int) float64) {
	tr.mu.Lock()
	tr.t0, tr.rate = t0, rate
	tr.mu.Unlock()
	tr.senders.Add(3)
	go tr.replayLoop()
	go tr.pairLoop()
	go tr.slackLoop()
}

// minuteStart is the start of minute m of the load.
func (tr *tenfoldTraffic) minuteStart(m int) time.Time {
	return tr.t0.Add(time.Duration(m) * time.Minute)
}

func (tr *tenfoldTraffic) stopped() bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.stopping
}

// sleepUntil waits until at, or answers false once Stop was called.
func (tr *tenfoldTraffic) sleepUntil(at time.Time) bool {
	for {
		if tr.stopped() {
			return false
		}
		wait := time.Until(at)
		if wait <= 0 {
			return true
		}
		time.Sleep(min(wait, 200*time.Millisecond))
	}
}

// replayLoop starts minute m's segment the measured verification time before the minute, so its
// first send falls at the minute's start, and starts the next without waiting for the answers of
// the last.
func (tr *tenfoldTraffic) replayLoop() {
	defer tr.senders.Done()
	var segments sync.WaitGroup
	defer segments.Wait()
	for m := 0; ; m++ {
		if !tr.sleepUntil(tr.minuteStart(m).Add(-tr.verifyLead)) {
			return
		}
		rate := tr.rate(m)
		id := tr.begin()
		segments.Add(1)
		go func(m int) {
			defer segments.Done()
			defer tr.done(id)
			tr.replaySegment(m, rate)
		}(m)
	}
}

// replaySegment is one minute of the GitHub-only view at rate, through envoyload.ReplayCorpus,
// which verifies the whole view before its first send and signs each delivery with a new id.
func (tr *tenfoldTraffic) replaySegment(m int, rate float64) {
	result, err := envoyload.ReplayCorpus(context.Background(), tr.corpus.ViewDir, envoyload.ReplayConfig{
		BaseURL: tr.baseURL, GitHubSecret: tr.githubSecret, RatePerSec: rate, Duration: time.Minute,
		Seed: int64(m) + 1, Client: tr.client,
	})
	summary := map[string]any{"minute": m, "rate_per_s": rate, "seed": int64(m) + 1, "sent": result.Sent, "by_status": result.ByStatus,
		"achieved_rate_per_s": result.AchievedRatePerSec, "latency": result.LatencySummary, "corpus": result.CorpusName}
	if err != nil {
		summary["error"] = err.Error()
	}
	if len(result.Deliveries) > 0 {
		summary["first_sent_at"], summary["last_sent_at"] = result.Deliveries[0].SentAt, result.Deliveries[len(result.Deliveries)-1].SentAt
	}
	tr.minutes.Write(summary)
	tr.mu.Lock()
	tr.segments = append(tr.segments, summary)
	if want := int64(rate * 60); err != nil || int64(result.Sent) != want {
		// A segment that did not send its whole minute is a refused part of the offered load.
		tr.refused["replay-segment-short"] += want - int64(result.Sent)
	}
	tr.mu.Unlock()
	for _, d := range result.Deliveries {
		tr.account(tenfoldSend{Kind: tenfoldReplay, Route: d.Route, Event: d.Event, SenderID: d.DeliveryID, SentAt: d.SentAt, LatencyMs: d.LatencyMs, Status: d.Status, Err: d.Err}, false)
	}
}

// pairLoop sends the 2 MiB template at 15 seconds and the 25 MiB template at 45 seconds past each
// minute of the load, but for a time HoldPairs holds.
func (tr *tenfoldTraffic) pairLoop() {
	defer tr.senders.Done()
	for m := 0; ; m++ {
		for i, offset := range []time.Duration{15 * time.Second, 45 * time.Second} {
			at := tr.minuteStart(m).Add(offset)
			if !tr.sleepUntil(at) {
				return
			}
			tr.mu.Lock()
			held := !tr.pairsHeldFrom.IsZero() && !at.Before(tr.pairsHeldFrom)
			if held {
				tr.pairsHeld++
			}
			tr.mu.Unlock()
			if held {
				continue
			}
			body := tr.corpus.Templates[i]
			id := tr.begin()
			tr.senders.Add(1)
			go func() {
				defer tr.senders.Done()
				defer tr.done(id)
				tr.account(tr.sendGitHub(tenfoldPair, body), true)
			}()
		}
	}
}

// HoldPairs holds every pair due at or after from until ReleasePairs, and answers nothing.
func (tr *tenfoldTraffic) HoldPairs(from time.Time) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.pairsHeldFrom = from
}

// ReleasePairs sends pairs again from their next minute on, and answers the template sends held.
func (tr *tenfoldTraffic) ReleasePairs() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.pairsHeldFrom = time.Time{}
	return tr.pairsHeld
}

// slackLoop sends one Slack event at the half second of each second of the load: a verified Slack
// body of the mix in turn, its event_id's bytes replaced by an id of the stage's own.
func (tr *tenfoldTraffic) slackLoop() {
	defer tr.senders.Done()
	for s := 0; ; s++ {
		if !tr.sleepUntil(tr.t0.Add(time.Duration(s)*time.Second + 500*time.Millisecond)) {
			return
		}
		tr.mu.Lock()
		n := tr.slackNext
		tr.slackNext++
		tr.mu.Unlock()
		body := tr.corpus.Slack[n%int64(len(tr.corpus.Slack))]
		id := fmt.Sprintf("tenfold-%s-%d", tr.run, n)
		begun := tr.begin()
		tr.senders.Add(1)
		go func() {
			defer tr.senders.Done()
			defer tr.done(begun)
			payload := tenfoldSlackSend(body, id)
			at := time.Now()
			stamp, signature := envoyload.SignSlackDelivery(tr.slackSecret, at, payload)
			send := tr.post("/webhook/slack", payload, map[string]string{"Content-Type": "application/json", "X-Slack-Request-Timestamp": stamp, "X-Slack-Signature": signature})
			send.Kind, send.Route, send.Event, send.SenderID, send.Body, send.Bytes, send.SentAt = tenfoldSlackKey, "/webhook/slack", "event_callback", id, body.File, len(payload), at
			tr.account(send, true)
		}()
	}
}

// StartVolume sends each volume body of the phase once over minutes of the failing lane, body j
// at start + j*span/len, beside the minute templates.
func (tr *tenfoldTraffic) StartVolume(start time.Time) {
	tr.mu.Lock()
	tr.volumeDone = make(chan struct{})
	done := tr.volumeDone
	tr.mu.Unlock()
	span := time.Duration(tr.corpus.Minutes) * time.Minute
	tr.senders.Add(1)
	go func() {
		defer tr.senders.Done()
		defer close(done)
		var inFlight sync.WaitGroup
		defer inFlight.Wait()
		for j, body := range tr.corpus.Volume {
			if !tr.sleepUntil(start.Add(time.Duration(j) * span / time.Duration(len(tr.corpus.Volume)))) {
				return
			}
			id := tr.begin()
			inFlight.Add(1)
			go func() {
				defer inFlight.Done()
				defer tr.done(id)
				tr.account(tr.sendGitHub(tenfoldVolume, body), true)
			}()
		}
	}()
}

// VolumeDone is closed once every volume body was sent and answered.
func (tr *tenfoldTraffic) VolumeDone() <-chan struct{} {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.volumeDone
}

// sendGitHub sends one supplemental body as its generator line's check_run delivery, with a new
// delivery id and the signature of its exact bytes.
func (tr *tenfoldTraffic) sendGitHub(kind string, body tenfoldBody) tenfoldSend {
	id := rand.Text()
	headers := tenfoldGitHubHeaders(body.Line)
	headers["X-GitHub-Delivery"] = id
	headers["X-Hub-Signature-256"] = envoyload.SignGitHubDelivery(tr.githubSecret, body.Bytes)
	at := time.Now()
	send := tr.post("/webhook/github", body.Bytes, headers)
	send.Kind, send.Route, send.Event, send.SenderID, send.Body, send.Bytes, send.SentAt = kind, "/webhook/github", body.Line.Event, id, tenfoldBodyName(body), len(body.Bytes), at
	return send
}

func (tr *tenfoldTraffic) post(route string, body []byte, headers map[string]string) tenfoldSend {
	var send tenfoldSend
	start := time.Now()
	request, err := http.NewRequest(http.MethodPost, tr.baseURL+route, bytes.NewReader(body))
	if err == nil {
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		var response *http.Response
		response, err = tr.client.Do(request)
		if err == nil {
			send.Status = response.StatusCode
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}
	send.LatencyMs = float64(time.Since(start)) / float64(time.Millisecond)
	if err != nil {
		send.Err = err.Error()
	}
	return send
}

// account counts one answer, writes every answer that was not 2xx and every send of the stage's
// own, and keeps each accepted check_run and Slack send from the failing lane's start on.
func (tr *tenfoldTraffic) account(send tenfoldSend, own bool) {
	key := send.Kind + " " + send.Route
	tr.mu.Lock()
	tr.sent[key]++
	second := tr.answers[send.SentAt.Unix()]
	if second == nil {
		second = map[string]tenfoldTally{}
		tr.answers[send.SentAt.Unix()] = second
	}
	tally := second[key]
	if send.accepted() {
		tr.accepted[key]++
		tally.Accepted++
	} else {
		tr.refused[key]++
		tally.Refused++
	}
	second[key] = tally
	inWindow := !tr.windowStart.IsZero() && !send.SentAt.Before(tr.windowStart) && (tr.windowEnd.IsZero() || send.SentAt.Before(tr.windowEnd))
	if inWindow && send.accepted() {
		switch {
		case send.Event == tenfoldPhaseEvent:
			tr.checkRuns = append(tr.checkRuns, tenfoldWindowSend{SenderID: send.SenderID, SentAt: send.SentAt})
		case send.Kind == tenfoldSlackKey:
			tr.slackIDs = append(tr.slackIDs, tenfoldWindowSend{SenderID: send.SenderID, SentAt: send.SentAt})
		}
	}
	switch send.Kind {
	case tenfoldVolume:
		tr.volumeSends = append(tr.volumeSends, send)
	case tenfoldPair:
		if inWindow {
			tr.pairSends = append(tr.pairSends, send)
		}
	}
	tr.mu.Unlock()
	if own || !send.accepted() {
		tr.sends.Write(send)
	}
	if inWindow && send.accepted() && send.Event == tenfoldPhaseEvent {
		tr.window.Write(send)
	}
}

// OpenWindow marks the failing lane's start: from it on each accepted check_run and Slack send is
// kept by its sender id.
func (tr *tenfoldTraffic) OpenWindow(at time.Time) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.windowStart = at
}

// CloseWindow marks the lane's return: a send after it is no longer kept by its sender id.
func (tr *tenfoldTraffic) CloseWindow(at time.Time) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.windowEnd = at
}

// Stop starts no new send, and waits for every send started, the minute's replay segment's
// included, to be answered; a request already sent is never cancelled, so its answer is counted.
func (tr *tenfoldTraffic) Stop() {
	tr.mu.Lock()
	tr.stopping = true
	tr.mu.Unlock()
	tr.senders.Wait()
}

// tenfoldTotals is the traffic's account at one moment.
type tenfoldTotals struct {
	Sent     map[string]int64 `json:"sent"`
	Accepted map[string]int64 `json:"accepted"`
	Refused  map[string]int64 `json:"not_accepted"`
}

func (tr *tenfoldTraffic) Totals() tenfoldTotals {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	copyMap := func(in map[string]int64) map[string]int64 {
		out := make(map[string]int64, len(in))
		for k, v := range in {
			out[k] = v
		}
		return out
	}
	return tenfoldTotals{Sent: copyMap(tr.sent), Accepted: copyMap(tr.accepted), Refused: copyMap(tr.refused)}
}

// AcceptedTotal is every 2xx answer of the run.
func (t tenfoldTotals) AcceptedTotal() int64 {
	var total int64
	for _, n := range t.Accepted {
		total += n
	}
	return total
}

// RefusedTotal is every answer of the run that was not 2xx, a short replay segment included.
func (t tenfoldTotals) RefusedTotal() int64 {
	var total int64
	for _, n := range t.Refused {
		total += n
	}
	return total
}

// WindowSends answers the accepted check_run and Slack sends in [from, to).
func (tr *tenfoldTraffic) WindowSends(from, to time.Time) (checkRuns, slack []tenfoldWindowSend) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	in := func(list []tenfoldWindowSend) []tenfoldWindowSend {
		var out []tenfoldWindowSend
		for _, s := range list {
			if !s.SentAt.Before(from) && s.SentAt.Before(to) {
				out = append(out, s)
			}
		}
		return out
	}
	return in(tr.checkRuns), in(tr.slackIDs)
}

// Inventory answers the failing lane's supplemental sends: the pairs sent in the window and every
// volume body.
func (tr *tenfoldTraffic) Inventory(to time.Time) (pairs, volume []tenfoldSend) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, s := range tr.pairSends {
		if s.SentAt.Before(to) {
			pairs = append(pairs, s)
		}
	}
	return pairs, append([]tenfoldSend(nil), tr.volumeSends...)
}

// Segments answers each replay segment's summary.
func (tr *tenfoldTraffic) Segments() []map[string]any {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]map[string]any(nil), tr.segments...)
}

// begin records a send or a replay segment beginning now, until done records its answers
// accounted.
func (tr *tenfoldTraffic) begin() uint64 {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.begun++
	tr.inFlight[tr.begun] = time.Now()
	return tr.begun
}

func (tr *tenfoldTraffic) done(id uint64) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	delete(tr.inFlight, id)
}

// unansweredBefore counts the sends and replay segments begun in a second before to's whose
// answers are not yet accounted: each may still answer for a send of a window that ends at to.
// Under mu.
func (tr *tenfoldTraffic) unansweredBefore(to time.Time) int {
	n := 0
	for _, began := range tr.inFlight {
		if began.Unix() < to.Unix() {
			n++
		}
	}
	return n
}

// AwaitAnswered waits until every send and replay segment begun before at has its answers
// accounted, for at most the longest one can take from at: a replay segment's verification, its
// minute of sends and its last send's timeout, with half a minute to spare. It answers whether
// each did; Offered counts any that did not as unanswered.
func (tr *tenfoldTraffic) AwaitAnswered(at time.Time) bool {
	return tenfoldAwait(time.Now().Add(tr.verifyLead+time.Minute+tenfoldSendTimeout+30*time.Second), func() bool {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		return tr.unansweredBefore(at) == 0
	})
}

// tenfoldTally counts the answers of one kind of send: those 2xx, and every other answer or none.
type tenfoldTally struct {
	Accepted int64 `json:"accepted"`
	Refused  int64 `json:"not_accepted"`
}

// tenfoldOffered is the offered load of one window of whole seconds: the answers of the sends
// sent in it by kind and route, each replay segment whose minute starts in it that did not send
// its whole minute with every answer 2xx, and the sends and segments begun in any second before
// its end, in it or in an earlier window, not yet answered (unansweredBefore): any of them may
// still answer for a send of this window.
type tenfoldOffered struct {
	From          time.Time               `json:"from"`
	To            time.Time               `json:"to"`
	Sends         map[string]tenfoldTally `json:"sends"`
	ShortSegments []map[string]any        `json:"short_segments,omitempty"`
	Unanswered    int                     `json:"unanswered"`
}

// Accepted answers whether the receiver took the window's whole offered load: at least one answer,
// every answer 2xx, every replay segment whole and nothing unanswered. A window whose load was
// refused, with a 503 of a stream that takes nothing among others, is not accepted.
func (o tenfoldOffered) Accepted() bool {
	var accepted int64
	for _, tally := range o.Sends {
		if tally.Refused > 0 {
			return false
		}
		accepted += tally.Accepted
	}
	return accepted > 0 && len(o.ShortSegments) == 0 && o.Unanswered == 0
}

// Offered answers the offered load of [from, to), each bound taken to its whole second: an answer
// counts in the window that holds the second its send was sent in, so windows that meet share no
// answer, while a send or replay segment not yet answered counts in each window that ends after
// the second it began in.
func (tr *tenfoldTraffic) Offered(from, to time.Time) tenfoldOffered {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	o := tenfoldOffered{From: from, To: to, Sends: map[string]tenfoldTally{}, Unanswered: tr.unansweredBefore(to)}
	for second := from.Unix(); second < to.Unix(); second++ {
		for key, tally := range tr.answers[second] {
			sum := o.Sends[key]
			sum.Accepted += tally.Accepted
			sum.Refused += tally.Refused
			o.Sends[key] = sum
		}
	}
	for _, segment := range tr.segments {
		minute, _ := segment["minute"].(int)
		start := tr.minuteStart(minute).Unix()
		if start >= from.Unix() && start < to.Unix() && !tenfoldSegmentWhole(segment) {
			o.ShortSegments = append(o.ShortSegments, segment)
		}
	}
	return o
}

// tenfoldSegmentWhole answers whether a replay segment sent its whole minute at its rate, ended
// with no error, and had every answer 2xx.
func tenfoldSegmentWhole(segment map[string]any) bool {
	sent, _ := segment["sent"].(int)
	rate, _ := segment["rate_per_s"].(float64)
	if float64(sent) != rate*60 || segment["error"] != nil {
		return false
	}
	statuses, _ := segment["by_status"].(map[int]int)
	for status := range statuses {
		if status < 200 || status >= 300 {
			return false
		}
	}
	return true
}
