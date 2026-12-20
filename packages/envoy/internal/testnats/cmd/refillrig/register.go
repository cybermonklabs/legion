package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// runRegister registers every session of the sets through the listener's own route, as an agent's
// plugin does: one POST /v1/interests/subscribe each, which writes the interest and, for a
// self-subscribed session, the session record. Each asks for the session's own consumer, as a
// plugin does, since the listener refuses a registration that asks for none (409 not_requested)
// unless it comes from @sjawhar/pi-envoy 14.1.0 or later, which the rig does not name, and writes
// nothing for it. The epoch is the string a plugin mints for one NATS connection, and one run of
// this command is one such connection, so every registration of it sends the same one. The body is
// the listener's own type (listenerwire.SubscribeRequest).
//
// A registration the listener answers with a 5xx is sent again, as a plugin's client sends it
// (registrar.register): the listener answers a registration whose store work its bus did not
// answer in time with a 503, and the doc of answerRegistration (cmd/listener/api.go) names the
// client's next registration as that refusal's remedy. A session the listener still refuses once
// contracts.SessionLiveWindow has passed since its first send is given up: past that window, a
// session whose registrations all fail reads as no longer live. That, any other status, and a
// registration the listener did not answer end the run at once, and no session is handed out
// after it. Its callers expect every registration taken: e2e-refill.sh's reread and refuse
// scenarios, and the setup of check-session-consumer-list.sh (run_setup), which no CI target runs.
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
	r := registrar{client: &http.Client{Timeout: 30 * time.Second}, clock: clock.Real(), url: *url, log: os.Stderr}
	started := r.clock.Now()
	taken, resent, err := registerSets(context.Background(), r, sets, *role, *workers)
	if err != nil {
		return err
	}
	fmt.Printf("registered %d sessions through %s/v1/interests/subscribe in %s; %s\n", taken, *url, r.clock.Now().Sub(started).Round(time.Millisecond), resentSummary(resent))
	return nil
}

// registerSets registers every session of the sets through r, workers at a time, and returns how
// many the listener took and the status of each answer sent again, counted by status. The first
// registration that fails cancels the rest: no session is handed out after it, every send and wait
// in flight ends, and it is the error returned.
func registerSets(ctx context.Context, r registrar, sets []recordSet, role string, workers int) (int, map[int]int, error) {
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: fmt.Sprintf("refillrig-%d", os.Getpid())}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(workers)
	var mu sync.Mutex
	taken, resent := 0, map[int]int{}
sessions:
	for _, set := range sets {
		for index := range set.count {
			if ctx.Err() != nil {
				break sessions
			}
			group.Go(func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				id := sessionID(set.name, index)
				body, err := json.Marshal(listenerwire.SubscribeRequest{
					SessionID:      id,
					Dir:            sessionDir(set.name, set.variant),
					Title:          sessionTitle(set.name, index, set.variant),
					Topics:         topics(index, role),
					SelfSubscribed: true,
					Delivery:       delivery,
				})
				if err != nil {
					return err
				}
				statuses, err := r.register(ctx, id, body)
				mu.Lock()
				defer mu.Unlock()
				for _, status := range statuses {
					resent[status]++
				}
				if err == nil {
					taken++
				}
				return err
			})
		}
	}
	err := group.Wait()
	return taken, resent, err
}

// resentSummary is what the registered line says of the registrations sent again: how many, and
// how many of each status, the statuses ascending.
func resentSummary(resent map[int]int) string {
	statuses, total := slices.Sorted(maps.Keys(resent)), 0
	counts := make([]string, 0, len(statuses))
	for _, status := range statuses {
		total += resent[status]
		counts = append(counts, fmt.Sprintf("%d×%d", status, resent[status]))
	}
	if total == 0 {
		return "0 sent again after a 5xx"
	}
	return fmt.Sprintf("%d sent again after a 5xx (%s)", total, strings.Join(counts, ", "))
}

// registerClock is the part of clock.Clock that register reads.
type registerClock interface {
	Now() time.Time
	NewTimerAt(at time.Time) clock.Timer
}

// registrar sends registrations to the listener at url, a URL with no route, on client and clock,
// and logs each one it sends again to log, which the workers of one run share.
type registrar struct {
	client *http.Client
	clock  registerClock
	url    string
	log    io.Writer
}

// register posts body to the listener's registration route until the listener answers it 200,
// and returns the status of each answer it sent again, in order. A 5xx is sent again after its
// Retry-After when that is a whole number of seconds above 0, else after
// contracts.ListenerCallRetryDelay, the longest wait envoy-client draws, never later than
// contracts.SessionLiveWindow past the first send. Once an answer comes that late, the session is
// given up. Any other status, a send the listener did not answer and an answer whose body did not
// read whole end it at once. The error is a *registrationFailure.
func (r registrar) register(ctx context.Context, sessionID string, body []byte) ([]int, error) {
	var resent []int
	giveUp := r.clock.Now().Add(contracts.SessionLiveWindow)
	for sends := 1; ; sends++ {
		status, retryAfter, answer, err := r.post(ctx, body)
		if err != nil {
			return resent, &registrationFailure{SessionID: sessionID, Sends: sends, Err: err}
		}
		if status == http.StatusOK {
			return resent, nil
		}
		failure := &registrationFailure{SessionID: sessionID, Sends: sends, Status: status, Answer: answer}
		if status < http.StatusInternalServerError || status > 599 {
			return resent, failure
		}
		now := r.clock.Now()
		if !now.Before(giveUp) {
			failure.GaveUp = true
			return resent, failure
		}
		next := now.Add(resendPause(retryAfter))
		if next.After(giveUp) {
			next = giveUp
		}
		fmt.Fprintf(r.log, "refillrig register: sending %s again in %s: send %d was answered %d\n", sessionID, next.Sub(now), sends, status)
		timer := r.clock.NewTimerAt(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			return resent, &registrationFailure{SessionID: sessionID, Sends: sends, Err: context.Cause(ctx)}
		case <-timer.C():
		}
		resent = append(resent, status)
	}
}

// post sends one registration and reads its answer whole: its status, its Retry-After and its
// body, trimmed.
func (r registrar) post(ctx context.Context, body []byte) (int, string, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url+"/v1/interests/subscribe", bytes.NewReader(body))
	if err != nil {
		return 0, "", "", err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := r.client.Do(request)
	if err != nil {
		return 0, "", "", err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, "", "", fmt.Errorf("read the body of its %d answer: %w", response.StatusCode, err)
	}
	return response.StatusCode, response.Header.Get("Retry-After"), string(bytes.TrimSpace(answer)), nil
}

// resendPause is how long after a 5xx answered with retryAfter its registration is sent again.
// The seconds are held to the live window before they become a time.Duration, whose range a
// larger number (about 9.2e9 s and up) wraps past, often to a pause below zero.
func resendPause(retryAfter string) time.Duration {
	seconds, err := strconv.Atoi(retryAfter)
	if err != nil || seconds <= 0 {
		return contracts.ListenerCallRetryDelay
	}
	return time.Duration(min(seconds, int(contracts.SessionLiveWindow/time.Second))) * time.Second
}

// registrationFailure is a registration that ended a run. Sends counts the session's sends, the
// last included. A send the listener did not answer, an answer whose body did not read whole, and
// a wait for the next send that the run's end cut set Err and leave Status 0 and Answer empty; an
// answer sets Status and Answer, its body trimmed. GaveUp is whether the live window had passed
// since the session's first send.
type registrationFailure struct {
	SessionID string
	Sends     int
	Status    int
	Answer    string
	Err       error
	GaveUp    bool
}

func (f *registrationFailure) Error() string {
	text := fmt.Sprintf("subscribe %s: %d %s", f.SessionID, f.Status, f.Answer)
	if f.Status == 0 {
		text = fmt.Sprintf("subscribe %s: %v", f.SessionID, f.Err)
	}
	sends := "1 send"
	if f.Sends != 1 {
		sends = fmt.Sprintf("%d sends", f.Sends)
	}
	if f.GaveUp {
		return fmt.Sprintf("%s (%s; still refused once %s had passed since its first send)", text, sends, contracts.SessionLiveWindow)
	}
	return fmt.Sprintf("%s (%s)", text, sends)
}

func (f *registrationFailure) Unwrap() error { return f.Err }
