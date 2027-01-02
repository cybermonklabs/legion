package receiver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

type putQueue struct {
	queue.Queue
	put func(context.Context, delivery.Message) error
}

func (q putQueue) Put(ctx context.Context, msg delivery.Message) error {
	return q.put(ctx, msg)
}

func paddedBody(size int) []byte {
	const prefix = `{"padding":"`
	return []byte(prefix + strings.Repeat("x", size-len(prefix)-2) + `"}`)
}

//nolint:paralleltest // each row reads back a 25 MiB body beside its buffered request.
func TestA2MiBAndA25MiBBodyReadBackWholeBeforeThe2xx(t *testing.T) {
	for _, size := range []int{2 << 20, 25 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			body := paddedBody(size)
			var readBack atomic.Bool
			served := newRouteRig(t, func(c *receiver.Config) {
				out := c.Other
				c.Other = putQueue{Queue: out, put: func(ctx context.Context, msg delivery.Message) error {
					stored, err := delivery.Read(msg)
					if err != nil {
						return err
					}
					if !bytes.Equal(body, stored.Body) {
						return errors.New("body read back incomplete")
					}
					err = out.Put(ctx, msg)
					readBack.Store(err == nil)
					return err
				}}
			})
			answer, readBackFirst := served.serveAfter(intaketest.GitHubRequest(t, "/webhook/github", "push", fmt.Sprint(size), body, nil), &readBack)
			require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
			require.True(t, readBackFirst, "2xx before the entire acknowledged body read back")
			require.Len(t, served.store.Calls(), 1)
		})
	}
}

func testIngressDelay(route delivery.Route) time.Duration {
	if route == delivery.Slack {
		return 900 * time.Millisecond
	}
	return 1400 * time.Millisecond
}

func TestADeliveryNotStoredWithinTheBoundGets503EvenWithTransportDelay(t *testing.T) {
	t.Parallel()
	for _, route := range receiver.Routes() {
		t.Run(string(route.Route), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var confirmed atomic.Bool
				served := newRouteRig(t, func(c *receiver.Config) {
					c.Other = &recordingQueue{put: func(context.Context, delivery.Message) error {
						time.Sleep(9 * time.Second)
						confirmed.Store(true)
						return nil
					}}
				})
				before := time.Now()
				ingressDelay := testIngressDelay(route.Route)
				time.Sleep(ingressDelay / 2)
				answer := served.serve(signedRequest(t, route.Route, route.Path, eventBody(t, route.Route)))
				status := answer.Code
				time.Sleep(ingressDelay / 2)
				elapsed := time.Since(before)
				wireLimit, workBudget := 8*time.Second, 6500*time.Millisecond
				if route.Route == delivery.Slack {
					wireLimit, workBudget = 2500*time.Millisecond, time.Second
				}
				time.Sleep(9 * time.Second)
				synctest.Wait()
				require.True(t, confirmed.Load(), "the delayed publish must confirm after the reply")
				require.Equal(t, http.StatusServiceUnavailable, status)
				require.Less(t, elapsed, wireLimit)
				require.Equal(t, ingressDelay+workBudget, elapsed)
				require.Equal(t, http.StatusServiceUnavailable, answer.Code, "a late acknowledgement changed the answer")
				require.Empty(t, intaketest.LinesOf(t, served.logs, "intake stored"), "a late acknowledgement produced a stored observation")
			})
		})
	}
}

func TestAQueueRefusalIsRetriedBeforeAnswering(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		rig := newRouteRig(t, func(c *receiver.Config) {
			c.Other = &recordingQueue{put: func(context.Context, delivery.Message) error {
				if attempts.Add(1) == 1 {
					return errors.New("write refused")
				}
				return nil
			}}
		})
		request := intaketest.GitHubRequest(t, "/webhook/github", "push", "retry", []byte(`{}`), nil)
		answer := rig.serve(request)
		require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
		require.EqualValues(t, 2, attempts.Load())
	})
}

func TestABodyNotReadWithin7SecondsGets503(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newRouteRig(t, func(c *receiver.Config) { c.GitHubBound = 7 * time.Second })
		reader, writer := io.Pipe()
		defer writer.Close()
		request := intaketest.GitHubRequest(t, "/webhook/github", "push", "slow-body", []byte(`{}`), nil)
		request.Body = reader
		request.ContentLength = 2
		go func() { _, _ = writer.Write([]byte("{")) }()
		before := time.Now()
		answer := rig.serve(request)
		require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
		require.Equal(t, 7*time.Second, time.Since(before))
		require.Empty(t, rig.store.Calls())
	})
}

func TestASlackEventIsAnsweredWhileGitHubHoldsTheBodyBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}, 8), make(chan struct{})
		rig := newRouteRig(t, func(c *receiver.Config) {
			c.BodyBudget, c.RoomWait = 4<<20, 10*time.Millisecond
			c.Other = &recordingQueue{put: func(_ context.Context, msg delivery.Message) error {
				if msg.Attributes[delivery.AttrRoute] == string(delivery.GitHub) {
					entered <- struct{}{}
					<-release
				}
				return nil
			}}
		})
		answered := make(chan int, 8)
		accepted := 0
		defer func() {
			close(release)
			for range accepted {
				<-answered
			}
		}()
		body := paddedBody(1 << 20)
		for range 8 {
			request := signedRequest(t, delivery.GitHub, "/webhook/github", body)
			go func() { answered <- rig.serve(request).Code }()
			select {
			case <-entered:
				accepted++
			case code := <-answered:
				require.Equal(t, http.StatusServiceUnavailable, code)
			}
		}
		require.Positive(t, accepted, "GitHub must hold body memory")
		require.Positive(t, intaketest.Count(rig.registry, receiver.RefusalsMetric, map[string]string{"route": "github", "reason": "no_room"}))
		before := time.Now()
		answer := rig.serve(signedRequest(t, delivery.Slack, "/webhook/slack", []byte(slackEvent)))
		require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
		require.Equal(t, before, time.Now(), "Slack waited while GitHub held its body budget")
	})
}

func holdSlackBodyMemory(t *testing.T, roomWait time.Duration) (*routeRig, *recordingQueue, func()) {
	t.Helper()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	held := &recordingQueue{put: func(context.Context, delivery.Message) error {
		entered <- struct{}{}
		<-release
		return nil
	}}
	rig := newRouteRig(t, func(c *receiver.Config) {
		c.BodyBudget, c.RoomWait, c.Other = 4096, roomWait, held
	})
	first := signedRequest(t, delivery.Slack, "/webhook/slack", paddedBody(512))
	go rig.serve(first)
	<-entered
	return rig, held, sync.OnceFunc(func() { close(release) })
}

func TestSlackBodyAdmissionRefusalCarriesRetryAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		roomWait   time.Duration
		canceled   bool
		wantReason string
		wantTime   time.Duration
	}{
		{"receiver deadline", 2 * time.Second, false, "no_room", time.Second},
		{"room waiter expires", 25 * time.Millisecond, false, "no_room", 25 * time.Millisecond},
		{"upstream cancellation", 2 * time.Second, true, "store_timeout", 25 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig, held, release := holdSlackBodyMemory(t, row.roomWait)
				defer release()

				request := signedRequest(t, delivery.Slack, "/webhook/slack", []byte(slackEvent))
				if row.canceled {
					ctx, cancel := context.WithCancel(request.Context())
					defer cancel()
					timer := time.AfterFunc(25*time.Millisecond, cancel)
					defer timer.Stop()
					request = request.WithContext(ctx)
				}
				before := time.Now()
				answer := rig.serve(request)
				require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
				require.Equal(t, "1", answer.Header().Get("Retry-After"), answer.Body.String())
				require.Equal(t, "intake refused: "+row.wantReason+"\n", answer.Body.String())
				require.Equal(t, row.wantTime, time.Since(before))
				require.Len(t, held.Calls(), 1, "the held Slack request was the only publish")
			})
		})
	}
}

func TestGitHubBodyAdmissionDeadlineKeepsItsRefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}, 1), make(chan struct{})
		defer close(release)
		rig := newRouteRig(t, func(c *receiver.Config) {
			c.BodyBudget, c.RoomWait = 4096, 10*time.Second
		})
		rig.store.put = func(context.Context, delivery.Message) error {
			entered <- struct{}{}
			<-release
			return nil
		}
		first := signedRequest(t, delivery.GitHub, "/webhook/github", paddedBody(512))
		go rig.serve(first)
		<-entered
		before := time.Now()
		answer := rig.serve(signedRequest(t, delivery.GitHub, "/webhook/github", paddedBody(6000)))
		require.Equal(t, 6500*time.Millisecond, time.Since(before))
		require.Equal(t, http.StatusServiceUnavailable, answer.Code)
		require.Equal(t, "intake refused: store_timeout\n", answer.Body.String())
		require.Empty(t, answer.Header().Get("Retry-After"))
		require.Len(t, rig.store.Calls(), 1)
	})
}

func TestReceiverDoesNotStartAPublishAfterClosingTheDiagnosticDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newRouteRig(t, nil)
		rig.receiver.WaitForPublishDiagnostics(t.Context())
		request := signedRequest(t, delivery.GitHub, "/webhook/github", []byte(`{"action":"opened"}`))
		answer := rig.serve(request)
		require.Equal(t, http.StatusServiceUnavailable, answer.Code)
		require.Equal(t, "intake refused: store_timeout\n", answer.Body.String())
		require.Empty(t, rig.store.Calls())
	})
}

func TestSlackBodyReadFailureAfterAdmissionCarriesRetryAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		err        error
		wantReason string
	}{
		{"read timeout", context.DeadlineExceeded, "store_timeout"},
		{"unrelated read failure", io.ErrUnexpectedEOF, "store_error"},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig, held, release := holdSlackBodyMemory(t, 2*time.Second)
				defer release()
				timer := time.AfterFunc(25*time.Millisecond, release)
				defer timer.Stop()
				request := signedRequest(t, delivery.Slack, "/webhook/slack", []byte(slackEvent))
				request.Body = io.NopCloser(iotest.ErrReader(row.err))
				before := time.Now()
				answer := rig.serve(request)
				require.Equal(t, http.StatusServiceUnavailable, answer.Code)
				require.Equal(t, "1", answer.Header().Get("Retry-After"))
				require.Equal(t, "intake refused: "+row.wantReason+"\n", answer.Body.String())
				require.Equal(t, 25*time.Millisecond, time.Since(before), "the read ran after memory became available")
				require.Len(t, held.Calls(), 1)
			})
		})
	}
}

func TestReceiverJoinsPublishDiagnosticsAfterAnHTTPDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		release := sync.OnceFunc(func() { close(unblock) })
		defer release()
		publishLogs := &logtest.Buffer{}
		rig := newRouteRig(t, func(c *receiver.Config) {
			c.PublishLogger = logger(publishLogs)
			c.Other = &recordingQueue{put: func(context.Context, delivery.Message) error {
				<-unblock
				return &queue.UnconfirmedPubSubPublish{GRPCStatus: "Unavailable"}
			}}
		})
		request := signedRequest(t, delivery.Slack, "/webhook/slack", []byte(slackEvent))
		require.Equal(t, http.StatusServiceUnavailable, rig.serve(request).Code)

		joined := make(chan struct{})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		go func() {
			rig.receiver.WaitForPublishDiagnostics(ctx)
			close(joined)
		}()
		synctest.Wait()
		select {
		case <-joined:
			t.Fatal("receiver finished joining diagnostics before the publish returned")
		default:
		}
		release()
		<-joined
		lines := intaketest.LinesOf(t, publishLogs, "intake Pub/Sub publish unconfirmed")
		require.Len(t, lines, 1)
		require.Equal(t, "Unavailable", lines[0]["grpc_status"])
	})
}

func TestSlacksURLVerificationIsAnsweredWithItsChallengeAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	answer := rig.serve(intaketest.SlackRequest(t, "/webhook/slack", []byte(`{"type":"url_verification","challenge":"the-challenge"}`), time.Now()))
	require.Equal(t, http.StatusOK, answer.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &body))
	require.Equal(t, "the-challenge", body["challenge"])
	require.Empty(t, rig.store.Calls())
	require.Zero(t, intaketest.Count(rig.registry, receiver.DeliveriesMetric, map[string]string{"outcome": "stored"}), "a challenge is not a stored delivery")
	require.Contains(t, string(rig.registry.Text(receiver.AnswerSecondsMetric)), `envoy_intake_answer_seconds_count{route="slack"} 1`)
	for _, age := range []time.Duration{-301 * time.Second, 301 * time.Second} {
		answer = rig.serve(intaketest.SlackRequest(t, "/webhook/slack", []byte(slackEvent), time.Now().Add(age)))
		require.Equal(t, http.StatusUnauthorized, answer.Code)
	}
}

//nolint:paralleltest // GitHub's row holds a 25 MiB body.
func TestABodyOfUnknownLengthPastItsRouteCapGets413(t *testing.T) {
	for _, route := range receiver.Routes() {
		t.Run(string(route.Route), func(t *testing.T) {
			served := newRouteRig(t, nil)
			limit := 25 << 20
			if route.Route == delivery.Slack {
				limit = 1 << 20
			}
			request := signedRequest(t, route.Route, route.Path, bytes.Repeat([]byte(" "), limit+1))
			request.ContentLength = -1
			answer := served.serve(request)
			require.Equal(t, http.StatusRequestEntityTooLarge, answer.Code, answer.Body.String())
			require.Empty(t, served.store.Calls())
		})
	}
}

type fixedClock struct {
	clock.Clock
	at time.Time
}

func (c fixedClock) Now() time.Time { return c.at }

func TestAnUnsignedRequestAddsNoHookLabel(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	request := badlySigned[delivery.GitHub](t, "/webhook/github", []byte(`{}`), false)
	request.Header.Set("X-GitHub-Hook-ID", "an-attacker-label")
	answer := rig.serve(request)
	require.Equal(t, http.StatusUnauthorized, answer.Code)
	require.NotContains(t, string(rig.registry.Text(receiver.DeliveriesMetric, receiver.RefusalsMetric)), "an-attacker-label")
	require.NotContains(t, rig.logs.String(), "an-attacker-label")
	signed := intaketest.GitHubRequest(t, "/webhook/github", "push", "signed-hook", []byte(`{}`), map[string]string{"X-GitHub-Hook-ID": "a-signed-hook", "X-GitHub-Hook-Installation-Target-Type": "organization"})
	require.Equal(t, http.StatusOK, rig.serve(signed).Code)
	require.Equal(t, int64(1), intaketest.Count(rig.registry, receiver.DeliveriesMetric, map[string]string{"route": "github", "hook": "a-signed-hook", "outcome": "stored"}),
		"a signed request is not counted under its bare X-GitHub-Hook-ID:\n%s", rig.registry.Text(receiver.DeliveriesMetric))
	require.NotContains(t, string(rig.registry.Text(receiver.DeliveriesMetric, receiver.RefusalsMetric)), "organization", "a hook label holds the request's target type")
}

func TestEachStoredGitHubDeliveryIsLoggedWithItsHook(t *testing.T) {
	t.Parallel()
	served := newRouteRig(t, nil)
	for _, kind := range []string{"repository", "organization", "integration"} {
		for range 2 {
			request := intaketest.GitHubRequest(t, "/webhook/github", "push", kind, []byte(`{}`), map[string]string{"X-GitHub-Hook-ID": "hook-" + kind, "X-GitHub-Hook-Installation-Target-Type": kind, "X-GitHub-Hook-Installation-Target-ID": "314159"})
			require.Equal(t, http.StatusOK, served.serve(request).Code)
		}
	}
	lines := intaketest.LinesOf(t, served.logs, "intake stored")
	require.Len(t, lines, 6)
	for i, line := range lines {
		kind := []string{"repository", "organization", "integration"}[i/2]
		require.Equal(t, kind, line["sender_id"])
		require.Equal(t, "hook-"+kind, line["X-GitHub-Hook-ID"])
		require.Equal(t, kind, line["X-GitHub-Hook-Installation-Target-Type"])
		require.Equal(t, "314159", line["X-GitHub-Hook-Installation-Target-ID"])
		require.NotEmpty(t, line["time"])
		require.Equal(t, "stored", line["outcome"])
	}
	require.Len(t, served.store.Calls(), 6)
}

func TestEachStoredSlackDeliveryIsLoggedWithItsID(t *testing.T) {
	t.Parallel()
	served := newRouteRig(t, nil)
	const bodyWithID = `{"type":"event_callback","event_id":"EvStoredSlack","event":{"type":"app_mention","text":"private-slack-event-text"}}`
	const bodyWithoutID = `{"type":"app_rate_limited","team_id":"private-slack-team-id"}`
	for _, body := range []string{bodyWithID, bodyWithoutID} {
		request := intaketest.SlackRequest(t, "/webhook/slack", []byte(body), time.Now())
		require.Equal(t, http.StatusOK, served.serve(request).Code)
	}

	wantIDs := []string{"EvStoredSlack", expectedBodyToken([]byte(bodyWithoutID))}
	messages := served.store.Calls()
	require.Len(t, messages, len(wantIDs))
	lines := intaketest.LinesOf(t, served.logs, "intake stored")
	require.Len(t, lines, len(wantIDs))
	for i, id := range wantIDs {
		require.Equal(t, id, messages[i].Attributes[delivery.AttrID])
		require.Equal(t, id, lines[i]["sender_id"])
		require.Equal(t, "stored", lines[i]["outcome"])
		require.NotContains(t, lines[i], "body")
		require.NotContains(t, lines[i], "payload")
	}
	require.NotContains(t, served.logs.String(), "private-slack-event-text")
	require.NotContains(t, served.logs.String(), "private-slack-team-id")
}

func TestEveryIntakeMetricHasTheNameAndLabelsTheSpecGives(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	rig.serve(signedRequest(t, delivery.GitHub, "/webhook/github", []byte(`{}`)))
	rig.serve(badlySigned[delivery.Slack](t, "/webhook/slack", []byte(slackEvent), true))
	text := string(rig.registry.Text(receiver.DeliveriesMetric, receiver.RefusalsMetric, receiver.AnswerSecondsMetric))
	require.Contains(t, text, `envoy_intake_deliveries_total{route="github",hook="`+intaketest.FirstAppHookID+`",outcome="stored"} 1`)
	require.Contains(t, text, `envoy_intake_refusals_total{route="slack",hook="unverified",reason="bad_signature"} 1`)
	require.Contains(t, text, `envoy_intake_answer_seconds_count{route="github"} 1`)
	require.Contains(t, text, `envoy_intake_answer_seconds_count{route="slack"} 1`)
}

func TestAnUnverifiedDeliveryIDIsCutTo128BytesInItsRefusalLine(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	id := strings.Repeat("0123456789", 20)
	request := intaketest.GitHubRequest(t, "/webhook/github", "push", id, []byte(`{}`), nil)
	request.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("0", 64))
	answer := rig.serve(request)
	require.Equal(t, http.StatusUnauthorized, answer.Code, answer.Body.String())
	lines := intaketest.LinesOf(t, rig.logs, receiver.RefusedLine)
	require.Len(t, lines, 1, "one %q line for the 401:\n%s", receiver.RefusedLine, rig.logs.String())
	require.Equal(t, id[:128], lines[0]["sender_id"])
}
