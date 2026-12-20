package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// listenerAnswering is a stand-in listener whose registration route answers the i-th request with
// answers[i], and every request past them with the last.
func listenerAnswering(t *testing.T, answers ...func(http.ResponseWriter)) (string, *atomic.Int64) {
	t.Helper()
	var sent atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/interests/subscribe" {
			t.Errorf("the rig asked %s, want /v1/interests/subscribe", r.URL.Path)
		}
		i := min(int(sent.Add(1))-1, len(answers)-1)
		answers[i](w)
	}))
	t.Cleanup(server.Close)
	return server.URL, &sent
}

// busUnanswered is the listener's answer to a registration whose store work the bus did not answer
// within its budget (writeStoreError), with the Retry-After it names.
func busUnanswered(retryAfter string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"envoy: the message bus did not answer: context deadline exceeded"}`))
	}
}

func status(code int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}
}

// clock is a fake clock that each pause moves on, recording the pauses.
type clock struct {
	at     time.Time
	pauses []time.Duration
}

func (c *clock) now() time.Time { return c.at }

func (c *clock) pause(d time.Duration) {
	c.pauses = append(c.pauses, d)
	c.at = c.at.Add(d)
}

// register runs registerOne against url on a fresh fake clock, returning its error, the pauses it
// made and the refusals it reported.
func register(url, id string) ([]time.Duration, []string, error) {
	c := &clock{at: time.Unix(0, 0)}
	var reported []string
	err := registerOne(http.DefaultClient, url, id, []byte(`{}`), c.now, c.pause, func(answer string) { reported = append(reported, answer) })
	return c.pauses, reported, err
}

// A registration the listener refuses with an answer that says to ask again - a 503 with a
// Retry-After, or a 503 consumer_error - is sent again after the answer's Retry-After (a second
// where it names none) until it is answered 200, and its first refusal is reported once, as it
// comes. The control is a registration answered 200 at once: one send, no pause, nothing reported.
func TestRegisterOneSendsARefusedRegistrationAgainUntilItIsRegistered(t *testing.T) {
	url, sent := listenerAnswering(t,
		busUnanswered("1"),
		status(http.StatusServiceUnavailable, `{"error":"the session consumer of ses_a could not be read or created","reason":"consumer_error"}`),
		busUnanswered("3"),
		status(http.StatusOK, `{}`))
	pauses, reported, err := register(url, "ses_a")
	if err != nil {
		t.Fatalf("a registration refused three times and then answered 200 = %v, want registered", err)
	}
	if len(reported) != 1 || !strings.Contains(reported[0], "subscribe ses_a: 503") || !strings.Contains(reported[0], "the message bus did not answer") {
		t.Fatalf("reported refusals %q, want the first, the bus's, once", reported)
	}
	if got := sent.Load(); got != 4 {
		t.Fatalf("the rig sent the registration %d times, want 4", got)
	}
	if want := []time.Duration{time.Second, registerRetryWait, 3 * time.Second}; !slices.Equal(pauses, want) {
		t.Fatalf("the rig paused %v between sends, want %v", pauses, want)
	}

	url, sent = listenerAnswering(t, status(http.StatusOK, `{}`))
	pauses, reported, err = register(url, "ses_b")
	if err != nil || sent.Load() != 1 || len(pauses) != 0 || len(reported) != 0 {
		t.Fatalf("control: a registration answered 200 at once = %v, %d sends, pauses %v, reported %q; want registered at one send", err, sent.Load(), pauses, reported)
	}
}

// A listener that refuses a registration for longer than registerRetryWindow fails it with its last
// answer: the rig rides out a stall, never an outage. A 503 that does not say to ask again
// (no_grant, consumer_limit) and any other refusal fail it at once, since asking again gets the
// same answer.
func TestRegisterOneFailsARefusalPastTheWindowAndAnyOtherAtOnce(t *testing.T) {
	url, sent := listenerAnswering(t, busUnanswered("1"))
	pauses, _, err := register(url, "ses_a")
	if err == nil || !strings.Contains(err.Error(), "subscribe ses_a: 503") || !strings.Contains(err.Error(), "past the 10s") {
		t.Fatalf("a registration refused at every send = %v, want its last 503 past the window", err)
	}
	var waited time.Duration
	for _, p := range pauses {
		waited += p
	}
	if waited > registerRetryWindow || waited+time.Second <= registerRetryWindow || sent.Load() != int64(len(pauses))+1 {
		t.Fatalf("the rig waited %s over %d sends, want the last send within %s of the first refusal and the next past it", waited, sent.Load(), registerRetryWindow)
	}

	for _, refusal := range []func(http.ResponseWriter){
		status(http.StatusServiceUnavailable, `{"error":"this listener's NATS user may not manage session consumers","reason":"no_grant"}`),
		status(http.StatusServiceUnavailable, `{"error":"the stream holds as many consumers as it allows","reason":"consumer_limit"}`),
		status(http.StatusConflict, `{"error":"asked for no session consumer","reason":"not_requested"}`),
	} {
		url, sent = listenerAnswering(t, refusal)
		pauses, reported, err := register(url, "ses_b")
		if err == nil || sent.Load() != 1 || len(pauses) != 0 || len(reported) != 0 {
			t.Fatalf("a refusal that does not say to ask again = %v, %d sends, pauses %v, reported %q; want it failed at one send", err, sent.Load(), pauses, reported)
		}
	}
}

// One stall catches only the registrations in flight, so a run that had more refused than it keeps
// in flight fails, naming how many, though each was registered on a later send. The control is the
// same run with the registrations in flight at least as many as the refusals, which passes.
func TestRegisterFailsARunWithMoreRefusalsThanItKeepsInFlight(t *testing.T) {
	var refusedOnce sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SessionID string `json:"session_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, seen := refusedOnce.LoadOrStore(body.SessionID, true); !seen {
			busUnanswered("1")(w)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	if err := runRegister([]string{"-url", server.URL, "-sets", "a=3,b=3", "-concurrency", "8"}); err != nil {
		t.Fatalf("control: 6 registrations refused once each with 8 in flight = %v, want registered", err)
	}
	err := runRegister([]string{"-url", server.URL, "-sets", "c=3,d=3", "-concurrency", "2"})
	if err == nil || !strings.Contains(err.Error(), "more than the 2 in flight one stall can catch") {
		t.Fatalf("6 registrations refused once each with 2 in flight = %v, want the run failed naming the 2", err)
	}
	// The failure stops the run: a registration it had not sent when the third refusal came is never
	// sent.
	sent := 0
	refusedOnce.Range(func(id, _ any) bool {
		if strings.HasPrefix(id.(string), "ses_refill_c_") || strings.HasPrefix(id.(string), "ses_refill_d_") {
			sent++
		}
		return true
	})
	if sent >= 6 {
		t.Fatalf("the failed run sent all %d of its registrations, want it stopped at its failure", sent)
	}
}

// A worker begins no registration it receives once the run has failed (stop closed), though the
// sender's select can still hand it one, since that select picks at random among its ready cases.
// The control is the same jobs with stop open, which are all registered, in order.
func TestAWorkerBeginsNoRegistrationOnceTheRunHasFailed(t *testing.T) {
	jobsOf := func() chan registerJob {
		jobs := make(chan registerJob, 2)
		jobs <- registerJob{recordSet{name: "a"}, 0}
		jobs <- registerJob{recordSet{name: "a"}, 1}
		close(jobs)
		return jobs
	}
	var begun []int
	register := func(j registerJob) { begun = append(begun, j.index) }

	failed := make(chan struct{})
	close(failed)
	registerJobs(jobsOf(), failed, register)
	if len(begun) != 0 {
		t.Fatalf("a worker began registrations %v after the run failed, want none", begun)
	}

	registerJobs(jobsOf(), make(chan struct{}), register)
	if !slices.Equal(begun, []int{0, 1}) {
		t.Fatalf("control: a worker of a run that has not failed began %v, want [0 1]", begun)
	}
}
