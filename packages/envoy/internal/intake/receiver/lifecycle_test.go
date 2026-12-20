package receiver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

func healthAnswer(t *testing.T, s *receiver.Server, path string) (int, listenerwire.Health) {
	t.Helper()
	answer := httptest.NewRecorder()
	s.HealthHandler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, path, nil))
	var health listenerwire.Health
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &health))
	return answer.Code, health
}

func TestTheReceiverAnswersHealthByItsState(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := receiver.NewServer("127.0.0.1:0", "127.0.0.1:0", metrics.New(), logger(&logtest.Buffer{}), clock.Real())
		for _, path := range []string{"/healthz", "/readyz"} {
			code, body := healthAnswer(t, s, path)
			want := 200
			if path == "/readyz" {
				want = 503
			}
			require.Equal(t, want, code)
			require.Equal(t, listenerwire.HealthStarting, body.Status)
			require.Contains(t, body.Error, "NATS")
		}
		s.Ready(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }), nil, func() bool { return true }, nil)
		for _, path := range []string{"/healthz", "/readyz"} {
			code, body := healthAnswer(t, s, path)
			require.Equal(t, 200, code)
			require.Equal(t, listenerwire.HealthHealthy, body.Status)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan error, 1)
		go func() { done <- serviceboot.Run(ctx, receiver.DrainLimit, s.Stop) }()
		synctest.Wait()
		code, body := healthAnswer(t, s, "/readyz")
		require.Equal(t, 503, code)
		require.Equal(t, listenerwire.HealthDegraded, body.Status)
		require.Contains(t, body.Error, "accepting")
		code, _ = healthAnswer(t, s, "/healthz")
		require.Equal(t, 200, code)
		require.NoError(t, <-done)
	})
}

func TestAReceiverWritesStartStopAndAHeartbeatEvery5Seconds(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	logs := &logtest.Buffer{}
	s := receiver.NewServer("127.0.0.1:0", "127.0.0.1:0", metrics.New(), logger(logs), fake)
	require.NoError(t, s.Open())
	fake.AwaitArmedAt(t, "first heartbeat", fake.Now().Add(5*time.Second))
	require.Len(t, intaketest.LinesOf(t, logs, receiver.StartedLine), 1)
	for range 3 {
		next := fake.Now().Add(5 * time.Second)
		fake.Set(next)
		fake.AwaitArmedAt(t, "next heartbeat", next.Add(5*time.Second))
	}
	require.Len(t, intaketest.LinesOf(t, logs, receiver.HeartbeatLine), 3)
	done := make(chan error, 1)
	go func() { done <- s.Stop(testwait.Context(t)) }()
	fake.AwaitArmedCountAt(t, "pre-stop and heartbeat waits", fake.Now().Add(5*time.Second), 2)
	fake.Advance(5 * time.Second)
	require.NoError(t, <-done)
	require.Len(t, intaketest.LinesOf(t, logs, receiver.StoppedLine), 1)
}

func TestTheReceiverStopStateTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		ready, stuck bool
	}{
		{name: "starting"}, {name: "ready", ready: true}, {name: "drain held past its limit", ready: true, stuck: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := receiver.NewServer("127.0.0.1:0", "127.0.0.1:0", metrics.New(), logger(&logtest.Buffer{}), clock.Real())
				release := make(chan struct{})
				defer close(release)
				if row.ready {
					s.Ready(http.NotFoundHandler(), nil, func() bool { return true }, func() error {
						if row.stuck {
							<-release
						}
						return nil
					})
				}
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				before := time.Now()
				done := make(chan error, 1)
				go func() { done <- serviceboot.Run(ctx, receiver.DrainLimit, s.Stop) }()
				synctest.Wait()
				code, body := healthAnswer(t, s, "/readyz")
				require.Equal(t, 503, code)
				require.Equal(t, listenerwire.HealthDegraded, body.Status)
				err := <-done
				if row.stuck {
					require.ErrorIs(t, err, context.DeadlineExceeded)
					require.Equal(t, 13*time.Second, time.Since(before))
				} else {
					require.NoError(t, err)
					require.Equal(t, 5*time.Second, time.Since(before))
				}
			})
		})
	}
	require.Equal(t, 13*time.Second, receiver.DrainLimit)
}
