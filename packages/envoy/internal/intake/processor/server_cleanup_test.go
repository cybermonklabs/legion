//go:build unix

package processor

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// cleanupHeldRead holds an actual admin request active so Shutdown must wait for it.
// The other admin operations remain the processor's own methods.
type cleanupHeldRead struct {
	*Processor
	entered chan struct{}
	release chan struct{}
}

func (p *cleanupHeldRead) VisitHeldRecords(context.Context, func(held.Record) error) error {
	close(p.entered)
	<-p.release
	return nil
}

// holdCleanupRequest leaves one HTTP request active until cleanup releases it. No sleep
// or shutdown timeout decides when the request has reached its serving handler.
func holdCleanupRequest(t *testing.T, client *http.Client, url string, entered, release chan struct{}) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url, nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		response, err := client.Do(request)
		if response != nil {
			_ = response.Body.Close()
		}
		done <- err
	}()
	t.Cleanup(func() {
		close(release)
		require.NoError(t, testwait.Receive(t, "the released cleanup request", done))
	})
	testwait.Receive(t, "the cleanup request active in its HTTP handler", entered)
}

// Each failure is from a real resource: an active HTTP request with a canceled
// shutdown context, or draining a closed NATS connection. Later cleanup must still
// close its listener, and an admin failure must still drain a live NATS connection.
func TestTheProcessorStopFinishesCleanupAfterErrors(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		admin, drain, metrics bool
	}{
		{name: "admin shutdown fails", admin: true},
		{name: "processor drain fails", drain: true},
		{name: "all three stages fail", admin: true, drain: true, metrics: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName(t.Name()))
			require.NoError(t, err)
			t.Cleanup(client.Close)
			connection := client.Connection()
			p := &Processor{config: Config{Bus: client}, draining: make(chan struct{})}
			logs := &logtest.Buffer{}
			s := NewServer("127.0.0.1:0", metrics.New(), slog.New(slog.NewJSONHandler(logs, nil)))
			s.Ready(connection.IsConnected, nil, p.Drain)
			listener, err := testport.ListenLoopback()
			require.NoError(t, err)
			t.Cleanup(func() { _ = s.http.Close() })
			metricsEntered, metricsRelease := make(chan struct{}), make(chan struct{})
			health := s.http.Handler
			s.http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/hold" {
					close(metricsEntered)
					<-metricsRelease
					w.WriteHeader(http.StatusNoContent)
					return
				}
				health.ServeHTTP(w, r)
			})
			served := make(chan error, 1)
			go func() { served <- s.http.Serve(listener) }()
			transport := &http.Transport{}
			t.Cleanup(transport.CloseIdleConnections)
			httpClient := &http.Client{Transport: transport}
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+listener.Addr().String()+"/readyz", nil)
			require.NoError(t, err)
			response, err := httpClient.Do(request)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, response.StatusCode)
			require.NoError(t, response.Body.Close())

			read := &cleanupHeldRead{Processor: p, entered: make(chan struct{}), release: make(chan struct{})}
			s.admin = admin.NewServer("127.0.0.1:0", read)
			require.NoError(t, s.admin.Open())
			t.Cleanup(func() { require.NoError(t, s.admin.Stop(testwait.Context(t))) })
			if row.admin {
				holdCleanupRequest(t, httpClient, "http://"+s.admin.Addr().String()+"/admin/held", read.entered, read.release)
			}
			if row.metrics {
				holdCleanupRequest(t, httpClient, "http://"+listener.Addr().String()+"/hold", metricsEntered, metricsRelease)
			}
			if row.drain {
				client.Close()
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			if row.admin || row.metrics {
				cancel()
			}
			stopped := make(chan error, 1)
			go func() { stopped <- s.Stop(ctx) }()
			err = testwait.Receive(t, "all processor shutdown stages attempted", stopped)
			require.Error(t, err)
			if row.admin {
				require.ErrorIs(t, err, context.Canceled)
				require.Contains(t, err.Error(), "stop intake admin HTTP")
			}
			if row.drain {
				require.ErrorIs(t, err, nats.ErrConnectionClosed)
				require.Contains(t, err.Error(), "drain intake processor")
			}
			if row.metrics {
				require.ErrorIs(t, err, context.Canceled)
				require.Contains(t, err.Error(), "stop intake metrics HTTP")
			}
			testwait.Receive(t, "the actual processor drain to stop pulling", p.draining)
			require.True(t, connection.IsClosed(), "the admin error left the processor's NATS connection open")
			require.ErrorIs(t, testwait.Receive(t, "the metrics HTTP listener to close", served), http.ErrServerClosed)
			for _, address := range []string{s.admin.Addr().String(), listener.Addr().String()} {
				conn, dialErr := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", address)
				if conn != nil {
					_ = conn.Close()
				}
				require.Error(t, dialErr, "a serving listener stayed open after cleanup failed: %s", address)
			}
			answer := httptest.NewRecorder()
			s.HealthHandler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			require.Equal(t, http.StatusServiceUnavailable, answer.Code)
			var healthBody listenerwire.Health
			require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &healthBody))
			require.Equal(t, listenerwire.HealthDegraded, healthBody.Status)
			require.Contains(t, healthBody.Error, "required gate accepting failing")
			require.NotContains(t, logs.String(), StoppedLine, "failed cleanup logged a successful stop")
		})
	}
}
