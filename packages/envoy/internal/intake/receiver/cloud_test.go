package receiver_test

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type cloudFixture struct {
	name, write string
	limit       int
	open        func(testing.TB, queuetest.Hook) *queuetest.Fixture
}

var receiverClouds = []cloudFixture{
	{"PubSub", "Publish", 9_500_000, queuetest.NewPubSub},
	{"SQS", "SendMessage", 750_000, func(t testing.TB, hook queuetest.Hook) *queuetest.Fixture {
		return queuetest.NewSQS(t, time.Now, hook)
	}},
}

func (cloud cloudFixture) refusal(message string) error {
	if cloud.name == "SQS" {
		return queuetest.ErrSQSSendAccessDenied
	}
	return errors.New(message)
}

func cloudReceiver(t *testing.T, cloud cloudFixture, put func(context.Context, string) error, bound time.Duration) (*routeRig, queue.Queue, queue.Queue) {
	t.Helper()
	fixture := cloud.open(t, func(ctx context.Context, operation, resource string) error {
		if put != nil && operation == cloud.write {
			return put(ctx, resource)
		}
		return nil
	})
	ci, readCI := fixture.Queue(t, "ci")
	other, readOther := fixture.Queue(t, "other")
	rig := newRouteRig(t, func(config *receiver.Config) {
		config.CI, config.Other = ci, other
		config.GitHubBound, config.SlackBound = bound, bound
	})
	return rig, readCI, readOther
}

func takeStored(t *testing.T, q queue.Queue) delivery.Stored {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 3*time.Second)
	defer cancel()
	messages, err := q.Take(ctx, 1)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	stored, err := delivery.Read(messages[0].Message())
	require.NoError(t, err)
	require.NoError(t, messages[0].Confirm(ctx))
	return stored
}

type advanceOnSleep struct{ *clocktest.Fake }

func (c advanceOnSleep) Sleep(ctx context.Context, delay time.Duration) error {
	if ctx.Err() == nil {
		c.Advance(delay)
	}
	return ctx.Err()
}

func TestFastDefinitePubSubRefusalsStopAfterEighteenAttempts(t *testing.T) {
	t.Parallel()
	const budget = 12 * time.Second
	start := time.Now()
	c := advanceOnSleep{clocktest.New(start)}
	var publishes atomic.Int32
	fixture := queuetest.NewPubSub(t, func(_ context.Context, operation, _ string) error {
		if operation == "Publish" {
			publishes.Add(1)
			c.Advance(500 * time.Microsecond)
			return status.Error(codes.PermissionDenied, "work queue denies every publish")
		}
		return nil
	})
	ci, _ := fixture.Queue(t, "ci")
	rig := newRouteRig(t, func(config *receiver.Config) {
		config.CI, config.Clock, config.GitHubBound = ci, c, budget
	})
	ctx, cancel := context.WithDeadline(t.Context(), start.Add(budget))
	defer cancel()
	request := intaketest.GitHubRequest(t, "/webhook/github", "status", "fast-definite-denial", []byte(`{}`), nil)
	answer := rig.serve(request.WithContext(ctx))
	require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	require.EqualValues(t, 18, publishes.Load(), "the receiver must stop retrying definite refusals at the attempt limit")
}

func TestAnUnconfirmedPubSubAttemptKeepsRetryingAfterALateDenial(t *testing.T) {
	t.Parallel()
	const budget = 6500 * time.Millisecond
	start := time.Now()
	c := advanceOnSleep{clocktest.New(start)}
	var publishes atomic.Int32
	fixture := queuetest.NewPubSub(t, func(_ context.Context, operation, _ string) error {
		if operation != "Publish" {
			return nil
		}
		switch publishes.Add(1) {
		case 1:
			return status.Error(codes.Unavailable, "outcome unknown")
		case 2:
			c.Advance(start.Add(budget - 150*time.Millisecond).Sub(c.Now()))
			return status.Error(codes.PermissionDenied, "the second attempt stored nothing")
		default:
			return nil
		}
	})
	ci, work := fixture.Queue(t, "ci")
	rig := newRouteRig(t, func(config *receiver.Config) {
		config.CI, config.Clock, config.GitHubBound = ci, c, budget
	})
	ctx, cancel := context.WithDeadline(t.Context(), start.Add(budget))
	defer cancel()
	request := intaketest.GitHubRequest(t, "/webhook/github", "status", "uncertain-then-denied", []byte(`{}`), nil)
	answer := rig.serve(request.WithContext(ctx))
	require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
	require.EqualValues(t, 3, publishes.Load())
	require.Less(t, c.Now().Sub(start), budget)
	require.Equal(t, "uncertain-then-denied", takeStored(t, work).ID())
}

func TestIntakeStoredOnBothCloudQueues(t *testing.T) {
	t.Parallel()
	for _, cloud := range receiverClouds {
		t.Run(cloud.name, func(t *testing.T) {
			t.Parallel()
			t.Run("acknowledgement", func(t *testing.T) {
				t.Parallel()
				entered, release := make(chan struct{}, 1), make(chan struct{})
				rig, _, other := cloudReceiver(t, cloud, func(ctx context.Context, _ string) error {
					entered <- struct{}{}
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}, 0)
				body := []byte(" {\n \"raw\": true }\n")
				request := intaketest.GitHubRequest(t, "/webhook/github", "push", "held", body, nil)
				answered := make(chan int, 1)
				go func() { answered <- rig.serve(request).Code }()
				testwait.Receive(t, "cloud to receive held write", entered)
				testwait.Quiet(t, "receiver answer", answered, 50*time.Millisecond, "queue has withheld confirmation")
				close(release)
				require.Equal(t, http.StatusOK, testwait.Receive(t, "confirmed answer", answered))
				stored := takeStored(t, other)
				require.Equal(t, body, stored.Body)
				require.Equal(t, "held", stored.ID())
			})
			t.Run("refused", func(t *testing.T) {
				t.Parallel()
				var writes atomic.Int32
				rig, _, _ := cloudReceiver(t, cloud, func(context.Context, string) error {
					writes.Add(1)
					return cloud.refusal("deliberate write refusal")
				}, 300*time.Millisecond)
				answer := rig.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", "refused", []byte(`{}`), nil))
				require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
				require.Positive(t, writes.Load(), "cloud did not exercise the refusal")
			})
			t.Run("retry", func(t *testing.T) {
				t.Parallel()
				var writes atomic.Int32
				rig, _, other := cloudReceiver(t, cloud, func(context.Context, string) error {
					if writes.Add(1) == 1 {
						return cloud.refusal("deliberate first write refusal")
					}
					return nil
				}, 0)
				answer := rig.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", "retried", []byte(`{}`), nil))
				require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
				require.EqualValues(t, 2, writes.Load())
				ctx, cancel := context.WithTimeout(testwait.Context(t), 3*time.Second)
				defer cancel()
				messages, err := other.Take(ctx, 2)
				require.NoError(t, err)
				require.Len(t, messages, 1)
				stored, err := delivery.Read(messages[0].Message())
				require.NoError(t, err)
				require.Equal(t, "retried", stored.ID())
				require.NoError(t, messages[0].Confirm(ctx))
			})
			for _, row := range []struct {
				route                 delivery.Route
				wireLimit, workBudget time.Duration
			}{
				{delivery.GitHub, 8 * time.Second, 6500 * time.Millisecond},
				{delivery.Slack, 2500 * time.Millisecond, time.Second},
			} {
				t.Run("silent/"+string(row.route), func(t *testing.T) {
					t.Parallel()
					var writes atomic.Int32
					rig, _, _ := cloudReceiver(t, cloud, func(ctx context.Context, _ string) error {
						writes.Add(1)
						<-ctx.Done()
						return ctx.Err()
					}, 0)
					address := "http://" + serveOnReceiverServer(t, rig, clock.Real())
					request := signedRequest(t, row.route, address+"/webhook/"+string(row.route), eventBody(t, row.route))
					before := time.Now()
					response, err := (&http.Client{Timeout: row.wireLimit + time.Second}).Do(request)
					require.NoError(t, err)
					defer response.Body.Close()
					_, err = io.Copy(io.Discard, response.Body)
					require.NoError(t, err)
					replyTime := time.Since(before)
					require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
					require.Positive(t, writes.Load(), "cloud did not exercise the silent write")
					require.GreaterOrEqual(t, replyTime, row.workBudget)
					require.Less(t, replyTime+testIngressDelay(row.route), row.wireLimit)
				})
			}
			t.Run("signature_and_lanes", func(t *testing.T) {
				t.Parallel()
				var writes atomic.Int32
				rig, ci, other := cloudReceiver(t, cloud, func(context.Context, string) error {
					writes.Add(1)
					return nil
				}, 0)
				for _, route := range receiver.Routes() {
					request := badlySigned[route.Route](t, route.Path, eventBody(t, route.Route), false)
					require.Equal(t, http.StatusUnauthorized, rig.serve(request).Code)
				}
				require.Zero(t, writes.Load(), "a bad signature reached the cloud")
				for _, event := range []string{"check_run", "check_suite", "status", "workflow_job", "workflow_run", "push", "pull_request_review_comment", "repository_ruleset"} {
					request := intaketest.GitHubRequest(t, "/webhook/github", event, event+"-id", []byte(`{}`), nil)
					require.Equal(t, http.StatusOK, rig.serve(request).Code)
				}
				require.Equal(t, http.StatusOK, rig.serve(signedRequest(t, delivery.Slack, "/webhook/slack", []byte(slackEvent))).Code)
				for _, lane := range []struct {
					queue queue.Queue
					want  []string
				}{
					{ci, []string{"check_run-id", "check_suite-id", "status-id", "workflow_job-id", "workflow_run-id"}},
					{other, []string{"push-id", "pull_request_review_comment-id", "repository_ruleset-id", "Ev0PV52K21"}},
				} {
					ids := make([]string, 0, len(lane.want))
					for range lane.want {
						ids = append(ids, takeStored(t, lane.queue).ID())
					}
					require.ElementsMatch(t, lane.want, ids)
				}
				require.EqualValues(t, 9, writes.Load())
			})
			t.Run("exact_compressed_limit", func(t *testing.T) {
				var writes atomic.Int32
				rig, _, other := cloudReceiver(t, cloud, func(context.Context, string) error {
					writes.Add(1)
					return nil
				}, 0)
				for _, size := range []int{cloud.limit - 1, cloud.limit} {
					body := bodyOfCompressedSize(t, size)
					fits := intaketest.GitHubRequest(t, "/webhook/github", "push", "fits", body, nil)
					answer := rig.serve(fits)
					require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
					require.Equal(t, body, takeStored(t, other).Body)
				}
				body := bodyOfCompressedSize(t, cloud.limit+1)
				oversize := intaketest.GitHubRequest(t, "/webhook/github", "push", "oversize", body, nil)
				answer := rig.serve(oversize)
				require.Equal(t, http.StatusRequestEntityTooLarge, answer.Code, answer.Body.String())
				require.EqualValues(t, 2, writes.Load(), "oversize reached the SDK backend")
				require.EqualValues(t, 1, intaketest.Count(rig.registry, receiver.RefusalsMetric, map[string]string{"route": "github", "reason": "too_large"}))
			})
		})
	}
}

func bodyOfCompressedSize(t *testing.T, target int) []byte {
	t.Helper()
	for seed := byte(0); seed < 4; seed++ {
		data := make([]byte, target+32)
		random := rand.NewChaCha8([32]byte{seed})
		_, err := random.Read(data)
		require.NoError(t, err)
		n := target
		for range 6 {
			message := (delivery.Stored{Route: delivery.GitHub, Body: data[:n]}).Message()
			if len(message.Data) == target {
				return data[:n]
			}
			n += target - len(message.Data)
		}
	}
	t.Fatalf("could not construct a body that compresses to exactly %d bytes", target)
	return nil
}
