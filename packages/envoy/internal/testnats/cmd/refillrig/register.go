package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// The listener refuses a registration with a 503 it means as "ask again" when it could not do it
// within the registration's 3.5 s budget (subscribeHandler, sendRequestBudget): a 503 with
// Retry-After: 1 when its store work did not answer (writeStoreError, and the principal's
// admission), and 503 consumer_error when the session's consumer call ran out of that budget. A
// plugin registers again after such an answer: its call sends the registration a second time, and
// its heartbeat registers again 20 to 40 s after a call that failed (packages/envoy-client). The
// rig sends such a registration again too, after the answer's Retry-After (registerRetryWait where
// it names none), for registerRetryWindow from its first refusal. Its other 503s, no_grant and
// consumer_limit, say the same at every send, and like every other answer but 200 they fail the
// run at once.
//
// A CI leg whose machine stalls for a few seconds under the load of the tests beside this one gets
// those answers: on one arm64 leg the listener answered 3 registrations in 4.6 s and refused the 5
// sent into that stall, the first the 5,651st of 6,000, while the leg's machine began to swap
// (INFRA-6469). One stall catches only the registrations in flight, so a run may send again at most
// as many registrations as it keeps in flight (-concurrency); more fails it, since refusals spread
// through a run are the listener's doing and no stall's.
const (
	// registerRetryWindow is how long after its first refusal the rig still sends a registration
	// again: twice the stall the CI leg showed.
	registerRetryWindow = 10 * time.Second
	// registerRetryWait is the wait before the next send after a refusal that names no
	// Retry-After, the listener's own Retry-After for a bus that did not answer.
	registerRetryWait = time.Second
)

// runRegister registers every session of the sets through the listener's own route, as an agent's
// plugin does: one POST /v1/interests/subscribe each, which writes the interest and, for a
// self-subscribed session, the session record, sent again after a refusal that says to ask again
// (registerRetryWindow). Each asks for the session's own consumer, as a plugin does, since the
// listener refuses a registration that asks for none (409 not_requested) unless it comes from
// @sjawhar/pi-envoy 14.1.0 or later, which the rig does not name, and writes nothing for it. The
// epoch is the string a plugin mints for one NATS connection, and one run of this command is one
// such connection, so every registration of it sends the same one. The body is the listener's own
// type (listenerwire.SubscribeRequest). Once a registration fails, the run begins no other: the
// registrations already sent finish, each within its retry window, and the run fails with the first
// failure. A run that sent any registration again says how many, and quotes the first refusal.
func runRegister(args []string) error {
	flags := flag.NewFlagSet("register", flag.ContinueOnError)
	url := flags.String("url", "", "listener URL")
	spec := flags.String("sets", "", "record sets, name=count[:variant],...")
	role := flags.String("role", "", "role the first session of each set holds")
	workers := flags.Int("concurrency", 8, "requests in flight")
	if err := flags.Parse(args); err != nil {
		return err
	}
	sets, err := parseSets(*spec)
	if err != nil {
		return err
	}
	jobs := make(chan registerJob)
	client := &http.Client{Timeout: 30 * time.Second}
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: fmt.Sprintf("refillrig-%d", os.Getpid())}
	var (
		mu        sync.Mutex
		failure   error
		refused   int
		firstSeen string
	)
	stop := make(chan struct{})
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if failure == nil {
			failure = err
			close(stop)
		}
	}
	onRefused := func(answer string) {
		mu.Lock()
		refused++
		if firstSeen == "" {
			firstSeen = answer
		}
		var over error
		if refused > *workers {
			over = fmt.Errorf("the listener refused %d registrations with an answer that says to ask again, more than the %d in flight one stall can catch; the first: %s", refused, *workers, firstSeen)
		}
		mu.Unlock()
		if over != nil {
			fail(over)
		}
	}
	var wg sync.WaitGroup
	for range *workers {
		wg.Go(func() {
			registerJobs(jobs, stop, func(j registerJob) {
				body, _ := json.Marshal(listenerwire.SubscribeRequest{
					SessionID:      sessionID(j.set.name, j.index),
					Dir:            sessionDir(j.set.name, j.set.variant),
					Title:          sessionTitle(j.set.name, j.index, j.set.variant),
					Topics:         topics(j.index, *role),
					SelfSubscribed: true,
					Delivery:       delivery,
				})
				if err := registerOne(client, *url, sessionID(j.set.name, j.index), body, time.Now, time.Sleep, onRefused); err != nil {
					fail(err)
				}
			})
		})
	}
	started := time.Now()
	n := 0
send:
	for _, set := range sets {
		for index := range set.count {
			select {
			case jobs <- registerJob{set, index}:
				n++
			case <-stop:
				break send
			}
		}
	}
	close(jobs)
	wg.Wait()
	if failure != nil {
		return failure
	}
	fmt.Printf("registered %d sessions through %s/v1/interests/subscribe in %s\n", n, *url, time.Since(started).Round(time.Millisecond))
	if refused > 0 {
		fmt.Printf("%d of them were refused with an answer that says to ask again and registered on a later send; the first such answer: %s\n", refused, firstSeen)
	}
	return nil
}

// registerJob is one registration of runRegister: the session at index in set.
type registerJob struct {
	set   recordSet
	index int
}

// registerJobs registers each job it receives until stop closes, and drops each it receives after
// that. The sender's select can hand an idle worker a job after stop closed, since it picks at random
// among its ready cases, so a closed stop is read before each job is begun.
func registerJobs(jobs <-chan registerJob, stop <-chan struct{}, register func(registerJob)) {
	for j := range jobs {
		select {
		case <-stop:
			continue
		default:
		}
		register(j)
	}
}

// registerOne sends one registration until the listener answers it 200. After a refusal that says
// to ask again (askAgain) it pauses for the answer's Retry-After and sends it again, for as long as
// that send starts within registerRetryWindow of the first refusal, which it reports to onRefused
// as it comes. Any other answer, a transport failure and a refusal past the window end it with
// that error.
func registerOne(client *http.Client, url, id string, body []byte, now func() time.Time, pause func(time.Duration), onRefused func(string)) error {
	var first time.Time
	for {
		resp, err := client.Post(url+"/v1/interests/subscribe", "application/json", bytes.NewReader(body))
		if err != nil {
			return err
		}
		answer, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		err = fmt.Errorf("subscribe %s: %d %s", id, resp.StatusCode, bytes.TrimSpace(answer))
		if !askAgain(resp, answer) {
			return err
		}
		if first.IsZero() {
			first = now()
			onRefused(err.Error())
		}
		wait := retryAfter(resp.Header.Get("Retry-After"))
		if now().Add(wait).Sub(first) > registerRetryWindow {
			return fmt.Errorf("%w (refused since %s, past the %s the rig sends a registration again for)", err, now().Sub(first).Round(time.Millisecond), registerRetryWindow)
		}
		pause(wait)
	}
}

// askAgain reports whether a refusal is one the listener means as "ask again": a 503 with a
// Retry-After, or a 503 consumer_error, whose consumer call ran out of the registration's budget.
func askAgain(resp *http.Response, answer []byte) bool {
	if resp.StatusCode != http.StatusServiceUnavailable {
		return false
	}
	if resp.Header.Get("Retry-After") != "" {
		return true
	}
	var refusal struct {
		Reason string `json:"reason"`
	}
	return json.Unmarshal(answer, &refusal) == nil && refusal.Reason == "consumer_error"
}

// retryAfter is the wait a Retry-After of whole seconds names, and registerRetryWait for one that is
// missing, unreadable or names no wait.
func retryAfter(header string) time.Duration {
	if seconds, err := strconv.Atoi(header); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return registerRetryWait
}
