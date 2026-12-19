//go:build unix

package sweep_test

//ci:reads packages/envoy/internal/intake/github/testdata/ratelimit-* TestASweepWaitsForRetryAfter captured reads the captured rate-limit answers
//ci:reads packages/envoy/internal/intake/github/testdata/ratelimit-* TestASweepWaitsForTheRateLimitReset captured reads the captured rate-limit answers

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
)

// appBackoffOf is the moment backoff.app of envoy_intake_state holds every call of the App's token
// until.
func (r *sweepRig) appBackoffOf(t *testing.T) time.Time {
	t.Helper()
	entry, err := r.state.Get(sweep.AppBackoffKey)
	require.NoError(t, err, "read %s", sweep.AppBackoffKey)
	var held struct {
		Until time.Time `json:"until"`
	}
	require.NoError(t, json.Unmarshal(entry.Value(), &held), "decode %s: %s", sweep.AppBackoffKey, entry.Value())
	return held.Until
}

// answerOnce has log answer the first request of method in GitHub's place with answer, and serve
// every other request itself.
func answerOnce(log *hookLog, method string, answer func(w http.ResponseWriter)) {
	var once sync.Once
	log.answer = func(w http.ResponseWriter, r *http.Request) bool {
		answered := false
		if r.Method == method {
			once.Do(func() { answer(w); answered = true })
		}
		return answered
	}
}

// captured writes the captured HTTP answer of internal/intake/github/testdata at file, its headers
// changed by change.
func captured(t *testing.T, w http.ResponseWriter, file string, change func(http.Header)) {
	raw, err := os.ReadFile(filepath.Join("..", "github", "testdata", file))
	if err != nil {
		t.Errorf("read %s: %v", file, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	answer, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil {
		t.Errorf("read the captured answer %s: %v", file, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer answer.Body.Close()
	change(answer.Header)
	for name, values := range answer.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.StatusCode)
	_, _ = io.Copy(w, answer.Body)
}

// A sweep waits out Retry-After (R10, R12): GitHub answers a call 429 with a Retry-After of 300
// seconds (the captured secondary limit, its Retry-After changed from 60), once a listing and once
// a redelivery request. The pass ends, holding backoff.app of envoy_intake_state until 300 seconds
// on, and the delivery's record is as it was. A pass of another process once the first's lease has
// ended, and one a second before the wait ends, call GitHub not at all; the pass at its end
// sweeps, and the redelivery is asked then. A sweep that waits less than Retry-After fails.
func TestASweepWaitsForRetryAfter(t *testing.T) {
	t.Parallel()
	const retryAfter = 300 * time.Second
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run("a "+method+" answered 429", func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, proctest.SecondApp.Hook, withinTheKeep)
			log := newHookLog(t, rig.clock, unreachable)
			const guid = "b1d2c3e4-0000-4000-8000-000000000801"
			failed := log.send(guid, sentEvent, false)
			rig.clock.Advance(time.Minute)
			answerOnce(log, method, func(w http.ResponseWriter) {
				captured(t, w, "ratelimit-429.txt", func(header http.Header) { header.Set("Retry-After", strconv.Itoa(int(retryAfter/time.Second))) })
			})
			proxy := rig.serve(log)
			limited := rig.clock.Now()
			report := pass(t, rig.sweeper(t, "processor-a"))
			require.True(t, limited.Add(retryAfter).Equal(report.WaitUntil), "the pass waits until %s, not until Retry-After ends", report.WaitUntil)
			require.True(t, limited.Add(retryAfter).Equal(rig.appBackoffOf(t)), "%s does not hold the App's calls until Retry-After ends", sweep.AppBackoffKey)
			calls := len(proxy.Calls())
			_, err := rig.records.Get("guid." + guid)
			require.Error(t, err, "a call GitHub refused for a rate limit left a record")

			other := rig.sweeper(t, "processor-b")
			for _, at := range []time.Time{limited.Add(sweep.LeaseTerm + time.Second), limited.Add(retryAfter - time.Second)} {
				rig.clock.Set(at)
				report := pass(t, other)
				require.True(t, report.Leased)
				require.True(t, limited.Add(retryAfter).Equal(report.WaitUntil), "the pass waits until %s", report.WaitUntil)
				require.Len(t, proxy.Calls(), calls, "a pass %s after the limit, within Retry-After, called GitHub", at.Sub(limited))
			}
			rig.clock.Set(limited.Add(retryAfter))
			pass(t, other)
			require.Equal(t, []string{attemptsPath(failed.ID)}, callsOf(proxy.Redeliveries()[len(proxy.Redeliveries())-1:]), "the pass at Retry-After's end did not ask for the delivery")
			require.Equal(t, 1, rig.recordOf(t, guid).Attempts)
		})
	}
}

// A sweep waits for the rate-limit reset (R10, R12): an answer that leaves no request
// (X-RateLimit-Remaining 0) holds every call of the App's token until X-RateLimit-Reset, whether
// GitHub refused the call for it, a 403 naming the rate limit, or answered it, a page of the
// listing whose next page the pass then leaves. A pass of another process within the reset calls
// GitHub not at all, and the pass at the reset sweeps. A sweep that ignores the reset fails.
func TestASweepWaitsForTheRateLimitReset(t *testing.T) {
	t.Parallel()
	const untilReset = 10 * time.Minute
	for name, answer := range map[string]func(w http.ResponseWriter, reset time.Time){
		"a 403 that names the rate limit": func(w http.ResponseWriter, reset time.Time) {
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for app ID 900000002.","documentation_url":"https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api","status":"403"}`)
		},
		"a page that leaves no request": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
			log := newHookLog(t, rig.clock, unreachable)
			log.pageSize = 1
			for i := range 2 {
				log.send(fmt.Sprintf("b1d2c3e4-0000-4000-8000-00000000090%d", i), sentEvent, false)
			}
			rig.clock.Advance(time.Minute)
			limited := rig.clock.Now()
			reset := limited.Add(untilReset)
			if answer != nil {
				answerOnce(log, http.MethodGet, func(w http.ResponseWriter) { answer(w, reset) })
			} else {
				var once sync.Once
				log.answer = func(w http.ResponseWriter, r *http.Request) bool {
					once.Do(func() {
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
					})
					return false
				}
			}
			proxy := rig.serve(log)
			report := rig.passAtPace(t, rig.sweeper(t, "processor-a"))
			require.True(t, reset.Equal(report.WaitUntil), "the pass waits until %s, not for the reset", report.WaitUntil)
			require.True(t, reset.Equal(rig.appBackoffOf(t)), "%s does not hold the App's calls until the reset", sweep.AppBackoffKey)
			require.Equal(t, []string{"GET /app/hook/deliveries"}, callsOf(proxy.Calls()), "the pass called GitHub after an answer that left no request")

			other := rig.sweeper(t, "processor-b")
			rig.clock.Set(reset.Add(-time.Second))
			require.True(t, pass(t, other).Leased)
			require.Len(t, proxy.Calls(), 1, "a pass before the reset called GitHub")
			rig.clock.Set(reset)
			rig.passAtPace(t, other)
			require.Len(t, proxy.Redeliveries(), 2, "the pass at the reset did not sweep")
		})
	}
}

// The sweep sends at most one redelivery request a second (R10's 1 of 13): the delivery log holds
// 20 failed deliveries owed a redelivery, and the pass, on a fake clock that moves only while the
// sweep waits, asks for each; no second of the clock holds more than one
// POST /app/hook/deliveries/<id>/attempts, and every delivery is asked for.
func TestTheSweepRedeliversAtMostOneDeliveryASecond(t *testing.T) {
	t.Parallel()
	const owed = 20
	rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
	log := newHookLog(t, rig.clock, unreachable)
	log.pageSize = 100
	for i := range owed {
		log.send(fmt.Sprintf("b1d2c3e4-0000-4000-8000-0000000010%02d", i), sentEvent, false)
		rig.clock.Advance(time.Minute)
	}
	proxy := rig.serve(log)
	report := rig.passAtPace(t, rig.sweeper(t, "processor-a"))
	require.Equal(t, owed, report.Asked)
	posts := proxy.Redeliveries()
	require.Len(t, posts, owed, "the pass did not ask for each owed delivery")
	perSecond := map[int64]int{}
	for _, post := range posts {
		perSecond[post.At.Unix()]++
	}
	for second, n := range perSecond {
		require.LessOrEqual(t, n, 1, "the second %s holds %d redelivery requests", time.Unix(second, 0).UTC(), n)
	}
}
