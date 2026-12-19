package receiver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// recordingStore is a receiver's store that keeps what it is asked to store and answers each
// publish with publish's answer, or as a stream that stored it where publish is nil.
type recordingStore struct {
	mu      sync.Mutex
	calls   []string
	publish func(ctx context.Context, msg *nats.Msg) (bool, error)
}

func (s *recordingStore) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

func (s *recordingStore) PutBody(_ context.Context, name string, _ []byte) error {
	s.record("put " + name)
	return nil
}

func (s *recordingStore) DeleteBody(_ context.Context, name string) error {
	s.record("delete " + name)
	return nil
}

func (s *recordingStore) Publish(ctx context.Context, msg *nats.Msg) (bool, error) {
	s.record("publish " + msg.Subject)
	if s.publish != nil {
		return s.publish(ctx, msg)
	}
	return false, nil
}

func (s *recordingStore) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// routeRig is a receiver over a recordingStore of its own, its lines in logs and its metrics in
// registry, served in-process.
type routeRig struct {
	store    *recordingStore
	logs     *logtest.Buffer
	registry *metrics.Registry
	receiver *receiver.Receiver
	handler  http.Handler
}

// newRouteRig starts a receiver over a recordingStore of the rig's own, with change applied to its
// configuration.
func newRouteRig(t *testing.T, change func(*receiver.Config)) *routeRig {
	t.Helper()
	rig := &routeRig{store: &recordingStore{}, logs: &logtest.Buffer{}, registry: metrics.New()}
	config := receiver.Config{
		GitHubSecret: intaketest.GitHubSecret,
		SlackSecret:  intaketest.SlackSecret,
		Store:        rig.store,
		Clock:        clock.Real(),
		Logger:       logger(rig.logs),
		Metrics:      rig.registry,
	}
	if change != nil {
		change(&config)
	}
	served, err := receiver.New(config)
	require.NoError(t, err, "start the receiver")
	rig.receiver, rig.handler = served, served.Handler()
	return rig
}

// serve answers request in-process.
func (r *routeRig) serve(request *http.Request) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	r.handler.ServeHTTP(answer, request)
	return answer
}

// answerWatch is a recorder that calls began once, at the handler's first status, byte or flush:
// the moment a real server can start sending the answer.
type answerWatch struct {
	*httptest.ResponseRecorder
	began func()
	once  sync.Once
}

func (w *answerWatch) WriteHeader(code int) {
	w.once.Do(w.began)
	w.ResponseRecorder.WriteHeader(code)
}

func (w *answerWatch) Write(b []byte) (int, error) {
	w.once.Do(w.began)
	return w.ResponseRecorder.Write(b)
}

func (w *answerWatch) WriteString(s string) (int, error) {
	w.once.Do(w.began)
	return w.ResponseRecorder.WriteString(s)
}

func (w *answerWatch) Flush() {
	w.once.Do(w.began)
	w.ResponseRecorder.Flush()
}

// serveAfter answers request in-process and reports whether done held when the answer began. A
// handler that starts its answer early and finishes the work before it returns reports false.
func (r *routeRig) serveAfter(request *http.Request, done *atomic.Bool) (answer *httptest.ResponseRecorder, doneFirst bool) {
	watch := &answerWatch{ResponseRecorder: httptest.NewRecorder()}
	watch.began = func() { doneFirst = done.Load() }
	r.handler.ServeHTTP(watch, request)
	return watch.ResponseRecorder, doneFirst
}

// badlySigned is, for each route, a request of body to path whose signature is not the one the
// route's secret gives, or absent where absent: GitHub's X-Hub-Signature-256 and Slack's v0
// signature over its timestamp. A route added to the table later fails the walks below until it
// has an entry here.
var badlySigned = map[delivery.Route]func(t *testing.T, path string, body []byte, absent bool) *http.Request{
	delivery.GitHub: func(t *testing.T, path string, body []byte, absent bool) *http.Request {
		request := intaketest.GitHubRequest(t, path, "issue_comment", "72d3162e-cc78-11e3-81ab-4c9367dc0958", body, nil)
		request.Header.Set("X-Hub-Signature-256", intaketest.GitHubSignature("another secret", body))
		if absent {
			request.Header.Del("X-Hub-Signature-256")
		}
		return request
	},
	delivery.Slack: func(t *testing.T, path string, body []byte, absent bool) *http.Request {
		request := intaketest.SlackRequest(t, path, body, time.Now())
		request.Header.Set("X-Slack-Signature", intaketest.SlackSignature("another secret", request.Header.Get("X-Slack-Request-Timestamp"), body))
		if absent {
			request.Header.Del("X-Slack-Signature")
		}
		return request
	},
}

// Every route of the receiver's table answers 405 with Allow: POST to each method but POST, and
// stores nothing for it (R4). The walk reads receiver.Routes, so a route added later is covered
// with no edit here.
func TestEveryIntakeRouteAnswers405ToAMethodOtherThanPost(t *testing.T) {
	t.Parallel()
	routes := receiver.Routes()
	require.NotEmpty(t, routes, "the receiver's route table is empty, so the walk held nothing")
	for _, route := range routes {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
			t.Run(route.Path+" "+method, func(t *testing.T) {
				t.Parallel()
				rig := newRouteRig(t, nil)
				answer := rig.serve(httptest.NewRequest(method, route.Path, strings.NewReader(`{"action":"opened"}`)))
				require.Equal(t, http.StatusMethodNotAllowed, answer.Code, "%s %s answered %d %s", method, route.Path, answer.Code, answer.Body.String())
				require.Equal(t, http.MethodPost, answer.Header().Get("Allow"), "%s %s answered with Allow %q", method, route.Path, answer.Header().Get("Allow"))
				require.Empty(t, rig.store.Calls(), "%s %s reached the store", method, route.Path)
			})
		}
	}
}

// Every route of the receiver's table checks its signature on the raw bytes before it parses
// anything (R4): a body that is not JSON, with a bad signature or none, is answered 401, as it
// would be had the body parsed, and reaches no store. A receiver that parsed first would answer
// such a body 400. The walk reads receiver.Routes, so a route added later is covered, and fails
// until badlySigned can sign for it.
func TestEveryIntakeRouteChecksItsSignatureBeforeItParses(t *testing.T) {
	t.Parallel()
	routes := receiver.Routes()
	require.NotEmpty(t, routes, "the receiver's route table is empty, so the walk held nothing")
	for _, route := range routes {
		for _, absent := range []bool{false, true} {
			name := route.Path + ", a bad signature"
			if absent {
				name = route.Path + ", no signature"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				sign, ok := badlySigned[route.Route]
				require.True(t, ok, "the test cannot sign a request of the route %s (%s): add it to badlySigned", route.Route, route.Path)
				rig := newRouteRig(t, nil)
				body := []byte("this body is not JSON {")
				answer := rig.serve(sign(t, route.Path, body, absent))
				require.Equal(t, http.StatusUnauthorized, answer.Code, "%s answered %d %s", name, answer.Code, answer.Body.String())
				require.Empty(t, rig.store.Calls(), "%s reached the store", name)
			})
		}
	}
}

// provocation makes one refusal of reason on route: the receiver's configuration it needs, and
// the request. A signed request carries intaketest's App hook, so its refusal is counted under
// that hook; one refused before its signature is checked is counted under receiver.UnverifiedHook.
type provocation struct {
	status int
	signed bool
	// server sends the request to a receiver.Server over the network, where net/http itself
	// answers before any handler runs.
	server    bool
	configure func(*testing.T, *receiver.Config, *recordingStore)
	request   func(t *testing.T, route delivery.Route, path string) *http.Request
}

// signedRequest is a signed request of body on route.
func signedRequest(t *testing.T, route delivery.Route, path string, body []byte) *http.Request {
	t.Helper()
	if route == delivery.Slack {
		return intaketest.SlackRequest(t, path, body, time.Now())
	}
	return intaketest.GitHubRequest(t, path, "issue_comment", senderID(route), body, nil)
}

// senderID is the sender's id the rows' requests carry on route: GitHub's X-GitHub-Delivery, or
// the event_id of slackEvent.
func senderID(route delivery.Route) string {
	if route == delivery.Slack {
		return "Ev0PV52K21"
	}
	return "72d3162e-cc78-11e3-81ab-4c9367dc0958"
}

// slackEvent is an event_callback whose event_id is senderID(delivery.Slack).
const slackEvent = `{"token":"z26uFbvR1xHJEdHE1OQiO6t8","team_id":"T061EG9RZ","api_app_id":"A0FFV41KK","event":{"type":"app_mention","user":"U061F7AUR","text":"<@U0LAN0Z89> is it everything a river should be?","ts":"1515449522.000016","channel":"C123ABC456","event_ts":"1515449522000016"},"type":"event_callback","event_id":"Ev0PV52K21","event_time":1515449522000016,"authed_users":["U0LAN0Z89"]}`

// eventBody is a valid body of route.
func eventBody(t *testing.T, route delivery.Route) []byte {
	t.Helper()
	if route == delivery.Slack {
		return []byte(slackEvent)
	}
	return intaketest.GitHubFixture(t, "recorded/issue_comment-created.json")
}

// publishing is a configuration whose store answers each publish with err.
func publishing(err error) func(*testing.T, *receiver.Config, *recordingStore) {
	return func(_ *testing.T, _ *receiver.Config, store *recordingStore) {
		store.publish = func(context.Context, *nats.Msg) (bool, error) { return false, err }
	}
}

// refusingStream is a configuration whose store is the real one of a rig whose delivery stream
// nats-server refuses each delivery to (refuseEveryDelivery).
func refusingStream(t *testing.T, config *receiver.Config, _ *recordingStore) {
	rig := intaketest.NewRig(t)
	refuseEveryDelivery(t, rig)
	store, err := receiver.NATSStore(rig.JS)
	require.NoError(t, err)
	config.Store = store
}

// provocations makes each reason of receiver.Reasons once on a route. A reason added to the list
// later fails the walk until it has an entry here.
var provocations = map[receiver.Reason]provocation{
	receiver.FullStore:    {status: http.StatusServiceUnavailable, signed: true, configure: publishing(receiver.ErrStoreFull)},
	receiver.StoreTimeout: {status: http.StatusServiceUnavailable, signed: true, configure: publishing(context.DeadlineExceeded)},
	receiver.StoreError:   {status: http.StatusServiceUnavailable, signed: true, configure: refusingStream},
	receiver.NoRoom: {
		status: http.StatusServiceUnavailable,
		configure: func(_ *testing.T, config *receiver.Config, _ *recordingStore) {
			config.BodyBudget, config.RoomWait = 64<<10, time.Millisecond
		},
		request: func(t *testing.T, route delivery.Route, path string) *http.Request {
			// Above the whole budget and below each route's own bound, so only the budget's
			// room refuses it.
			return signedRequest(t, route, path, bytes.Repeat([]byte(" "), 128<<10))
		},
	},
	receiver.BadSignature: {
		status: http.StatusUnauthorized,
		request: func(t *testing.T, route delivery.Route, path string) *http.Request {
			return badlySigned[route](t, path, eventBody(t, route), false)
		},
	},
	receiver.BadRequest: {
		status: http.StatusBadRequest, signed: true,
		request: func(t *testing.T, route delivery.Route, path string) *http.Request {
			return signedRequest(t, route, path, []byte("null"))
		},
	},
	receiver.Malformed: {
		status: http.StatusExpectationFailed, server: true,
		request: func(t *testing.T, route delivery.Route, path string) *http.Request {
			// net/http answers an Expect other than 100-continue 417 before any handler runs.
			request := signedRequest(t, route, path, eventBody(t, route))
			request.Header.Set("Expect", "x-intake-test")
			return request
		},
	},
	receiver.TooLarge: {
		status: http.StatusRequestEntityTooLarge,
		request: func(t *testing.T, route delivery.Route, path string) *http.Request {
			limit := 25 << 20
			if route == delivery.Slack {
				limit = 1 << 20
			}
			return signedRequest(t, route, path, bytes.Repeat([]byte(" "), limit+1))
		},
	},
	receiver.Method: {
		status: http.StatusMethodNotAllowed,
		request: func(t *testing.T, route delivery.Route, path string) *http.Request {
			request := signedRequest(t, route, path, eventBody(t, route))
			request.Method = http.MethodGet
			return request
		},
	},
	receiver.HeadersTooLarge: {
		status: http.StatusRequestHeaderFieldsTooLarge, server: true,
		request: func(t *testing.T, route delivery.Route, path string) *http.Request {
			// Twice the receiver's bound and its net/http read slop, so only the bound refuses it.
			request := signedRequest(t, route, path, eventBody(t, route))
			request.Header.Set("X-Padding", strings.Repeat("p", 128<<10))
			return request
		},
	},
}

// Every reason the receiver refuses for (R6) is counted once in envoy_intake_refusals_total by its
// route, its hook and itself, and as one refused delivery in envoy_intake_deliveries_total, and
// writes one "intake refused" line with the sender's id, the route, the hook, the reason and the
// time. A request refused before its signature is checked is counted under the hook "unverified",
// so no unsigned request adds a label value. The walk reads receiver.Reasons on each route of
// receiver.Routes, so a reason or a route added later is covered, and fails until provocations can
// make it.
func TestEveryRefusalReasonIsCountedAndLogged(t *testing.T) {
	t.Parallel()
	reasons := receiver.Reasons()
	require.NotEmpty(t, reasons, "the receiver's reason list is empty, so the walk held nothing")
	for _, route := range receiver.Routes() {
		for _, reason := range reasons {
			// GitHub preserves raw signed bodies and has no JSON-object refusal.
			if reason == receiver.BadRequest && route.Route != delivery.Slack {
				continue
			}
			t.Run(string(route.Route)+" "+string(reason), func(t *testing.T) {
				t.Parallel()
				provoke, ok := provocations[reason]
				require.True(t, ok, "the test cannot make the refusal %s: add it to provocations", reason)
				var store *recordingStore
				rig := newRouteRig(t, func(config *receiver.Config) {
					store = config.Store.(*recordingStore)
					if provoke.configure != nil {
						provoke.configure(t, config, store)
					}
				})
				path := route.Path
				if provoke.server {
					address := serveOnReceiverServer(t, rig, clock.Real())
					path = "http://" + address + route.Path
				}
				request := signedRequest(t, route.Route, path, eventBody(t, route.Route))
				if provoke.request != nil {
					request = provoke.request(t, route.Route, path)
				}
				before := time.Now()
				if provoke.server {
					code := intaketest.Send(t, request)
					require.Equal(t, provoke.status, code, "the refusal %s answered %d", reason, code)
				} else {
					answer := rig.serve(request)
					require.Equal(t, provoke.status, answer.Code, "the refusal %s answered %d %s", reason, answer.Code, answer.Body.String())
					if reason == receiver.NoRoom {
						require.Equal(t, "1", answer.Header().Get("Retry-After"), "a refusal for want of room carries Retry-After: 1")
					}
				}

				hook := receiver.UnverifiedHook
				if provoke.signed && route.Route == delivery.GitHub {
					hook = delivery.HookLabel(request.Header.Get("X-GitHub-Hook-ID"))
				}
				refusal := map[string]string{"route": string(route.Route), "reason": string(reason)}
				if route.Route == delivery.GitHub || !provoke.signed {
					refusal["hook"] = hook
				}
				require.Equal(t, int64(1), intaketest.Count(rig.registry, receiver.RefusalsMetric, refusal),
					"%s counts the refusal %v once:\n%s", receiver.RefusalsMetric, refusal, rig.registry.Text(receiver.RefusalsMetric))
				require.Equal(t, int64(1), intaketest.Count(rig.registry, receiver.RefusalsMetric, nil),
					"%s counts one refusal in all:\n%s", receiver.RefusalsMetric, rig.registry.Text(receiver.RefusalsMetric))
				refused := map[string]string{"route": string(route.Route), "outcome": "refused"}
				require.Equal(t, int64(1), intaketest.Count(rig.registry, receiver.DeliveriesMetric, refused),
					"%s counts one refused delivery:\n%s", receiver.DeliveriesMetric, rig.registry.Text(receiver.DeliveriesMetric))

				lines := intaketest.LinesOf(t, rig.logs, receiver.RefusedLine)
				require.Len(t, lines, 1, "one %q line for the refusal %s:\n%s", receiver.RefusedLine, reason, rig.logs.String())
				line := lines[0]
				require.Equal(t, string(route.Route), line["route"], "the line's route: %v", line)
				require.Equal(t, string(reason), line["reason"], "the line's reason: %v", line)
				if route.Route == delivery.GitHub || !provoke.signed {
					require.Equal(t, hook, line["hook"], "the line's hook: %v", line)
				}
				switch {
				case provoke.server:
					require.Empty(t, line["sender_id"], "a request net/http refused before its handler has no sender's id read")
				case route.Route == delivery.GitHub:
					require.Equal(t, senderID(route.Route), line["sender_id"], "the line's sender id: %v", line)
				case reason == receiver.BadRequest:
					require.Equal(t, expectedBodyToken([]byte("null")), line["sender_id"])
				case provoke.signed:
					require.Equal(t, senderID(route.Route), line["sender_id"])
				default:
					require.Empty(t, line["sender_id"], "pre-body or unverified Slack requests have no receipt identity")
				}
				written, _ := line["time"].(string)
				at, err := time.Parse(time.RFC3339Nano, written)
				require.NoError(t, err, "the line's time: %v", line)
				require.False(t, at.Before(before.Add(-time.Second)), "the line's time %s is before the request", at)
			})
		}
	}
	for _, reason := range []receiver.Reason{receiver.FullStore, receiver.StoreTimeout, receiver.StoreError} {
		t.Run("missing-ID slack "+string(reason), func(t *testing.T) {
			body := []byte(`{"type":"app_rate_limited","team_id":"TTEST"}`)
			provoke := provocations[reason]
			rig := newRouteRig(t, func(config *receiver.Config) {
				provoke.configure(t, config, config.Store.(*recordingStore))
			})
			answer := rig.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now()))
			require.Equal(t, provoke.status, answer.Code)
			labels := map[string]string{"route": "slack", "hook": "", "reason": string(reason)}
			require.EqualValues(t, 1, intaketest.Count(rig.registry, receiver.RefusalsMetric, labels))
			lines := intaketest.LinesOf(t, rig.logs, receiver.RefusedLine)
			require.Len(t, lines, 1)
			require.Equal(t, expectedBodyToken(body), lines[0]["sender_id"])
			quotedBody, err := json.Marshal(string(body))
			require.NoError(t, err)
			require.NotContains(t, rig.logs.String(), string(quotedBody), "no attribute may contain the body string")
			require.NotContains(t, rig.logs.String(), "TTEST", "no attribute may contain the structured payload")
		})
	}
}

// logger is the receiver's JSON logger over logs.
func logger(logs *logtest.Buffer) *slog.Logger { return slog.New(slog.NewJSONHandler(logs, nil)) }
