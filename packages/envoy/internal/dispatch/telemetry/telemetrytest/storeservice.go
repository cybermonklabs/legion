package telemetrytest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testwait"
)

func serviceReplicas(t testing.TB, options Options) []helper.Server {
	t.Helper()
	if options.NATSURL == "" || options.ReaderBinary == "" || os.Getenv("SVCCTL_PORT") == "" {
		t.Fatal("two ClickHouse replicas need a JetStream service, a reader binary and the service controller")
	}
	http1, http2 := os.Getenv("TELEMETRY_REPLICA_HTTP_1"), os.Getenv("TELEMETRY_REPLICA_HTTP_2")
	if http1 == "" || http2 == "" || options.replicaNative[0] == "" || options.replicaNative[1] == "" {
		t.Fatal("both managed ClickHouse replicas need HTTP and native addresses")
	}
	return []helper.Server{
		{Name: "clickhouse-1", URL: http1, Native: options.replicaNative[0]},
		{Name: "clickhouse-2", URL: http2, Native: options.replicaNative[1]},
	}
}

func serviceReplicaRequest(t testing.TB, name, action, signal string) {
	t.Helper()
	var service string
	switch name {
	case "clickhouse-1":
		service = "@@//bazel/clickhouse:replica_1"
	case "clickhouse-2":
		service = "@@//bazel/clickhouse:replica_2"
	default:
		t.Fatalf("no managed ClickHouse replica named %q", name)
	}
	serviceControllerRequest(t, service, action, signal)
}

func restartPrebuiltStore(t testing.TB, service string, server helper.Server) {
	t.Helper()
	serviceControllerRequest(t, service, "kill", "SIGTERM")
	serviceControllerRequest(t, service, "start", "")
	params := url.Values{"service": {service}}
	endpoint := "http://127.0.0.1:" + os.Getenv("SVCCTL_PORT") + "/v0/healthcheck?" + params.Encode()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	err := testwait.Until(t, service+" to pass its health check after restart", func() (error, bool) {
		probe, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		err := serviceRequest(probe, endpoint)
		return err, err == nil || ctx.Err() != nil
	})
	if err != nil {
		t.Fatalf("restart %s: %v", server.Name, err)
	}
}

func serviceControllerRequest(t testing.TB, service, action, signal string) {
	t.Helper()
	params := url.Values{"service": {service}}
	if signal != "" {
		params.Set("signal", signal)
	}
	endpoint := "http://127.0.0.1:" + os.Getenv("SVCCTL_PORT") + "/v0/" + action + "?" + params.Encode()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := serviceRequest(ctx, endpoint); err != nil {
		t.Fatalf("service controller %s %s: %v", action, service, err)
	}
}

func awaitServiceReplica(t testing.TB, server helper.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	err := testwait.Until(t, server.Name+" to answer /ping after restart", func() (error, bool) {
		probe, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		err := serviceRequest(probe, server.URL+"/ping")
		return err, err == nil || ctx.Err() != nil
	})
	if err != nil {
		t.Fatalf("restart %s: %v", server.Name, err)
	}
}

func serviceRequest(ctx context.Context, endpoint string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, body)
	}
	return nil
}
