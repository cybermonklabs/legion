package outbox

// Scratch test for dispatch://INFRA-9487 Task G, row 4 of the G1 runs. Not for merge.
//
// The delivery half of row 4: the relay of this release (the worker's outbox, through the API's
// RelayIntent and this release's Envoy client) meets Task A's listener (legion 14ae1f75), which
// answers a Dispatch send and a Dispatch role publish that carry no controller_delivery class
// with status 503, Retry-After: 1, Content-Type: application/json and the JSON body
// refuseClasslessDispatch (cmd/listener/api.go:571-579) writes through requestRecord.refuse
// (request_record.go:199-202). The bodies below were captured from a run of Task A's own listener
// test at 14ae1f75 (requireDispatchClassRetry, with one capture line added for that run). A
// replaying server answers the route under test with those bytes and hands every other request to
// the package's stand-in listener. The intent must stay pending with its error and a next attempt,
// and be tried again once due.
//
// The test flag -taskg.replay_status replaces the status, and nothing else, for the control run: a 400 with the
// same headers and body must fail this test.

import (
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const (
	taskGSendRefusal    = "{\"code\":\"controller_delivery_class_required\",\"error\":\"controller delivery classification \\\"\\\" refused from source \\\"dispatch\\\" session \\\"\\\" event \\\"5b1bcf7d3ef8980be8cb01bfeeb9bfc4\\\" to \\\"notifications.agent.ses_dispatch_compatibility\\\"\",\"expected\":[\"controller_delivery\"]}\n"
	taskGPublishRefusal = "{\"code\":\"controller_delivery_class_required\",\"error\":\"controller delivery classification \\\"\\\" refused from source \\\"dispatch\\\" session \\\"\\\" event \\\"fbf32a7a1a246bb03d8fca4d56d41a71\\\" to \\\"notifications.role.current-writer-no-class\\\"\",\"expected\":[\"controller_delivery\"]}\n"
)

var taskGReplayStatusFlag = flag.Int("taskg.replay_status", http.StatusServiceUnavailable, "the status the replay answers with; the control run gives 400")

func taskGReplayStatus(t *testing.T) int {
	t.Helper()
	status := *taskGReplayStatusFlag
	t.Logf("TASKG replay status %d", status)
	return status
}

func TestTaskGTheRelayKeepsAnIntentTaskAsListenerRefusedClasslessPending(t *testing.T) {
	t.Parallel()
	status := taskGReplayStatus(t)
	const session = "s-classless"
	role := legionclaim.RoleToken("t", relayIssue, "reviewer")
	for _, row := range []struct {
		name, route, body, target string
		answers                   map[string]string
	}{
		{name: "a mention of a session, POST /v1/messages/send", route: "/v1/messages/send", body: taskGSendRefusal,
			target: "session:" + session, answers: map[string]string{session: answersStored}},
		{name: "a mention of a role no session holds, POST /v1/messages/publish", route: "/v1/messages/publish", body: taskGPublishRefusal,
			target: "role:" + role},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			standIn := newStandInListener(t, row.answers, nil)
			behind, err := url.Parse(standIn.url)
			if err != nil {
				t.Fatalf("parse the stand-in's URL %q: %v", standIn.url, err)
			}
			proxy := httputil.NewSingleHostReverseProxy(behind)
			var replays atomic.Int32
			replay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == row.route {
					replays.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, row.body)
					return
				}
				proxy.ServeHTTP(w, r)
			}))
			t.Cleanup(replay.Close)
			standIn.url = replay.URL
			rig := newRelayRig(t, standIn)
			timers := clocktest.New(time.Time{})
			_, atRest := rig.runRelay(t, timers)

			comment := rig.mention(t, "A word while Task A's listener refuses classless copies.", nil, row.target)
			intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
			first := awaitFailedTry(t, rig.database, intent.ID, 1)
			t.Logf("TASKG %s after try 1: state %s, attempts %d, next attempt %v, last error %q; replays %d",
				row.target, first.State, first.AttemptCount, first.NextAttemptAt, taskGText(first.LastError), replays.Load())
			requireTaskGRetryable(t, first, 1)

			dueIntent(t, rig.database, intent.ID)
			awaitFiring(t, timers, "the intent's second try", func() bool {
				return intentByID(t, rig.database, intent.ID).AttemptCount >= 2
			})
			atRest("the outbox resting after the intent's second try")
			second := intentByID(t, rig.database, intent.ID)
			t.Logf("TASKG %s after try 2: state %s, attempts %d, next attempt %v, last error %q; replays %d",
				row.target, second.State, second.AttemptCount, second.NextAttemptAt, taskGText(second.LastError), replays.Load())
			requireTaskGRetryable(t, second, 2)
			if got := replays.Load(); got < 2 {
				t.Fatalf("the replay answered %d posts on %s, want one for each try", got, row.route)
			}
		})
	}
}

func requireTaskGRetryable(t *testing.T, intent model.DeliveryIntent, tries int) {
	t.Helper()
	if intent.State != model.IntentPending || intent.AttemptCount < tries || intent.NextAttemptAt == nil || intent.LastError == nil {
		t.Fatalf("after try %d the intent reads %+v, want it pending with its error and a next attempt", tries, intent)
	}
	for _, want := range []string{"listener returned 503", "controller delivery classification"} {
		if !strings.Contains(*intent.LastError, want) {
			t.Fatalf("after try %d the intent's last error is %q, want it to hold %q", tries, *intent.LastError, want)
		}
	}
}

func taskGText(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
