package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const windowAnswerWait = 10 * time.Second

func windowSender(copies int, inflight int64, rt apiTestTransport) webhookRun {
	replicas := make([][]prHead, copies)
	for k := range replicas {
		replicas[k] = []prHead{testHead("acme/widgets", k+1)}
	}
	return webhookRun{plan: webhookPlan{sent: []webhookPlanned{{"check_run", "completed", 1}}, total: 1}, replicas: replicas, copies: copies,
		run: 1_700_000_000, seed: 7, inflight: inflight, sleep: sleepUntil,
		poster: webhookPoster{client: &http.Client{Transport: rt}, listener: "http://listener.example/webhook/github", secret: "s"}}
}

func answerLate(r *http.Request, status int) (*http.Response, error) {
	if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
		tr.WroteRequest(httptrace.WroteRequestInfo{})
	}
	answer := time.NewTimer(windowAnswerWait)
	defer answer.Stop()
	select {
	case <-answer.C:
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

func sumOfMinutes(minutes []webhooksMinute) webhooksMinute {
	var sum webhooksMinute
	for _, m := range minutes {
		sum.Planned += m.Planned
		sum.Sent += m.Sent
		sum.Acked += m.Acked
		sum.Dropped += m.Dropped
	}
	return sum
}

type heldWebhooks struct {
	url     string
	arrived chan struct{}
	release func()
}

func holdFirstWebhook(t *testing.T) heldWebhooks {
	t.Helper()
	arrived, held := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	var released sync.Once
	release := func() { released.Do(func() { close(held) }) }
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if first.CompareAndSwap(false, true) {
			close(arrived)
			<-held
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	return heldWebhooks{url: server.URL, arrived: arrived, release: release}
}

func (h heldWebhooks) awaitFirst(t *testing.T, ended <-chan error) {
	t.Helper()
	select {
	case <-h.arrived:
	case err := <-ended:
		t.Fatalf("the sender ended before its first delivery: %v", err)
	}
}

func webhookCommandArgs(t *testing.T, listener string, more ...string) (args []string, out string) {
	t.Helper()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	rates := webhookRates{From: doc.Source.From, To: doc.Source.To, Source: "fixture",
		Deliveries: []webhookRate{{Event: "check_run", Action: "completed", Count: 8_640_000}}}
	heads := seededHeads{Multiple: 2, Written: 2, Heads: []prHead{
		{Repo: "acme/widgets", Number: 1, SHA: strings.Repeat("a", 40), State: "open", IssueKey: "FIXT-1"},
		{Repo: "acme/widgets", Number: 2, SHA: strings.Repeat("b", 40), State: "open", IssueKey: "FIXT-401"}}}
	out = filepath.Join(t.TempDir(), webhooksFile)
	args = []string{"-listener", listener, "-secret-file", writeTestJSON(t, "secret", "s"), "-rates", writeTestJSON(t, "rates.json", rates),
		"-heads", writeTestJSON(t, "heads.json", heads), "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-hour", "day", "-out", out}
	return append(args, more...), out
}

func TestAStoppedSenderPlansNoMoreAndKeepsEachAnswerInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const stopAfter = 90 * time.Second
		from := time.Now()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var mu sync.Mutex
		var inFlight int
		var last time.Duration
		run := windowSender(1, webhookMaxInFlight, func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			last = max(last, time.Since(from))
			if time.Since(from) > stopAfter-windowAnswerWait {
				inFlight++
			}
			mu.Unlock()
			return answerLate(r, http.StatusOK)
		})
		rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
		time.AfterFunc(stopAfter, stop)
		run.send(ctx, from, from.Add(time.Hour), rec)

		if inFlight == 0 {
			t.Fatal("no request was in flight at the stop, so the case shows nothing")
		}
		if last > stopAfter {
			t.Errorf("the sender sent a delivery %s after its start, and was stopped after %s", last, stopAfter)
		}
		if rec.Attempts == 0 || rec.Answered["200"] != rec.Attempts || rec.Acked != rec.Attempts {
			t.Errorf("of %d attempts, %d of them in flight at the stop, the record holds the answers %v; want each answered 200", rec.Attempts, inFlight, rec.Answered)
		}
		if want := from.Add(stopAfter); !rec.PlannedUntil.Equal(want) {
			t.Errorf("the record says deliveries were planned until %s, want the stop at %s", rec.PlannedUntil, want)
		}
		if sum := sumOfMinutes(rec.Minutes); len(rec.Minutes) != 2 || sum.Planned != rec.Attempts {
			t.Errorf("the record holds the minutes %+v for %d attempts in 90 seconds, want two that plan them all", rec.Minutes, rec.Attempts)
		}
	})
}

func TestTheSendersMinutesSumToItsTotals(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		from := time.Now()
		run := windowSender(2, 8, func(r *http.Request) (*http.Response, error) {
			switch time.Since(from) / time.Minute {
			case 1:
				return answerLate(r, http.StatusServiceUnavailable)
			case 2:
				return nil, errors.New("connection refused")
			default:
				return answerLate(r, http.StatusOK)
			}
		})
		rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
		to := from.Add(3*time.Minute + 30*time.Second)
		run.send(t.Context(), from, to, rec)

		if !rec.PlannedUntil.Equal(to) || time.Now().Before(to) {
			t.Errorf("the sender ended at %s and says it planned until %s, want its whole time to %s", time.Now(), rec.PlannedUntil, to)
		}
		if len(rec.Minutes) != 4 {
			t.Fatalf("the record holds %d minutes of 3m30s, want 4: %+v", len(rec.Minutes), rec.Minutes)
		}
		sum := sumOfMinutes(rec.Minutes)
		if sum.Planned != rec.Attempts+rec.Dropped || sum.Sent != rec.Deliveries || sum.Acked != rec.Acked || sum.Dropped != rec.Dropped {
			t.Errorf("the minutes sum to %+v, and the record's totals are %d attempts, %d sent, %d acknowledged and %d dropped", sum, rec.Attempts, rec.Deliveries, rec.Acked, rec.Dropped)
		}
		for i, m := range rec.Minutes {
			if want := from.Add(time.Duration(i) * time.Minute); !m.Minute.Equal(want) {
				t.Errorf("minute %d starts at %s, want %s", i, m.Minute, want)
			}
			if m.Planned == 0 || m.Planned%2 != 0 {
				t.Errorf("minute %d planned %d deliveries, want both copies of each counted", i, m.Planned)
			}
		}
		for _, i := range []int{0, 1, 3} {
			if m := rec.Minutes[i]; m.Dropped == 0 || m.Sent != m.Planned-m.Dropped {
				t.Errorf("minute %d at the cap is %+v, want drops, each planned and not sent", i, m)
			}
		}
		if m := rec.Minutes[2]; m.Sent != 0 || m.Acked != 0 || m.Planned == m.Dropped {
			t.Errorf("the minute whose dials were refused is %+v, want attempts and none sent", m)
		}
		if first, second := rec.Minutes[0], rec.Minutes[1]; first.Acked != first.Sent || second.Acked != 0 {
			t.Errorf("the first minute is %+v and the second %+v; want each answer in the minute its delivery was planned for", first, second)
		}
	})
}

//nolint:paralleltest // it calls Signal(syscall.SIGTERM) on its own process.
func TestTheWebhookCommandWritesItsRecordOnSIGTERM(t *testing.T) {
	listener := holdFirstWebhook(t)
	accepted := filepath.Join(t.TempDir(), "accepted.jsonl")
	args, out := webhookCommandArgs(t, listener.url, "-duration", "1h", "-accepted", accepted, "-twice-share", "0.5")
	done := make(chan error, 1)
	go func() { done <- runWebhooks(args) }()
	listener.awaitFirst(t, done)
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := self.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	testwait.Quiet(t, "the sender to end while a request waited for its answer", done, 200*time.Millisecond, "the command shows no sign from outside that it took the signal and waits")
	released := time.Now()
	listener.release()
	if err := testwait.Receive(t, "the sender to end after its last answer", done); err != nil {
		t.Fatalf("the sender ended with %v after SIGTERM, want its record and no error", err)
	}
	rec := readTestJSON[webhooksRecord](t, out)
	if rec.Bodies == nil || rec.Bodies.MeanBytes < 1000 || rec.Bodies.ProductionMeanBytes != webhookProductionMeanBytes {
		t.Errorf("the record says %+v of the bodies, want their mean beside production's", rec.Bodies)
	}
	if !rec.PlannedUntil.Before(released) || rec.Ended.Before(released) {
		t.Errorf("the record plans until %s and ends at %s, want the planning ended before the answer at %s and the sender after it", rec.PlannedUntil, rec.Ended, released)
	}
	if sum := sumOfMinutes(rec.Minutes); rec.Attempts == 0 || rec.Answered["200"] != rec.Attempts || sum.Planned != rec.Attempts+rec.Dropped {
		t.Errorf("the record holds %d attempts answered %v and plans %d, want the held request's answer among them", rec.Attempts, rec.Answered, sum.Planned)
	}
	posts := map[int]int{}
	for _, line := range readAccepted(t, accepted) {
		posts[line.Attempt]++
	}
	if posts[1] != rec.Acked || posts[2] != rec.Twice.Answers["200"] || len(posts) > 2 {
		t.Errorf("-accepted holds %v lines by attempt, and the record %d first and %v second answers; want a line for each, the held request's among them", posts, rec.Acked, rec.Twice.Answers)
	}
	if rec.MaxInFlight != 4096 {
		t.Errorf("without -max-in-flight the record's cap is %d, want 4096", rec.MaxInFlight)
	}
}

func TestTheSenderDropsAboveTheCapItIsGiven(t *testing.T) {
	t.Parallel()
	listener := holdFirstWebhook(t)
	args, out := webhookCommandArgs(t, listener.url, "-duration", "200ms", "-max-in-flight", "1")
	for want, more := range map[string][]string{
		"-max-in-flight must be at least 1": {"-max-in-flight", "0"},
		"-max-in-flight must be at least 2": {"-phase-copies", "2"},
	} {
		if err := sendWebhooks(t.Context(), append(args[:len(args):len(args)], more...)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("with %v the sender returned %v, want an error holding %q", more, err, want)
		}
	}

	done := make(chan error, 1)
	go func() { done <- sendWebhooks(context.Background(), args) }()
	listener.awaitFirst(t, done)
	testwait.Span(t, 200*time.Millisecond, "the sender shows no sign from outside of a delivery that it drops")
	listener.release()
	if err := testwait.Receive(t, "the sender to end", done); err != nil {
		t.Fatal(err)
	}
	rec := readTestJSON[webhooksRecord](t, out)
	if sum := sumOfMinutes(rec.Minutes); rec.MaxInFlight != 1 || rec.Dropped == 0 || rec.Deliveries == 0 || sum.Planned != rec.Deliveries+rec.Dropped {
		t.Errorf("with one request held the record holds the cap %d, %d sent and %d dropped of %d planned; want the cap 1 and drops, each planned and not sent",
			rec.MaxInFlight, rec.Deliveries, rec.Dropped, sum.Planned)
	}
	if rec.Waiting == nil || rec.Waiting.NotRead != webhooksNoNATS || len(rec.Waiting.Readings) != 0 {
		t.Errorf("without -nats the record says %+v of what waits, want that nothing was read", rec.Waiting)
	}
}

func TestTheSenderKeepsAConnectionForEachRequestInFlight(t *testing.T) {
	t.Parallel()
	const inFlight = 300
	var opened atomic.Int64
	var arrived sync.WaitGroup
	release := map[string]chan struct{}{"/first": make(chan struct{}), "/second": make(chan struct{})}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		arrived.Done()
		<-release[r.URL.Path]
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	client := newWebhookClient(inFlight)
	defer client.CloseIdleConnections()
	for _, round := range []string{"/first", "/second"} {
		arrived.Add(inFlight)
		var sent sync.WaitGroup
		for range inFlight {
			sent.Go(func() {
				resp, err := client.Get(server.URL + round)
				if err != nil {
					t.Errorf("a request in flight: %v", err)
					return
				}
				_ = resp.Body.Close()
			})
		}
		arrived.Wait()
		close(release[round])
		sent.Wait()
	}
	if n := opened.Load(); n != inFlight {
		t.Errorf("two rounds of %d requests in flight opened %d connections, want %d", inFlight, n, inFlight)
	}
}
