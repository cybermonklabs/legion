package telemetrytest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

func restartCheckpoint(t testing.TB, endpoint string) {
	t.Helper()
	u, err := url.Parse(endpoint)
	root := os.Getenv("TEST_TMPDIR")
	controller := os.Getenv("SVCCTL_PORT")
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || root == "" || controller == "" {
		t.Fatalf("checkpoint lease needs the managed ClickHouse endpoint and controller, got %q: %v", endpoint, err)
	}
	generationPath := filepath.Join(root, "clickhouse-"+u.Port(), ".lease-generation")
	readGeneration := func() int {
		t.Helper()
		data, err := os.ReadFile(generationPath)
		if err != nil {
			t.Fatalf("read the prepared lease generation: %v", err)
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || n < 0 {
			t.Fatalf("invalid prepared lease generation %q: %v", data, err)
		}
		return n
	}
	generation := readGeneration()
	ctx := testwait.Context(t)
	request := func(action, signal string) ([]byte, error) {
		params := url.Values{"service": {"@@//bazel/clickhouse:server_migrated_checkpoint"}}
		if signal != "" {
			params.Set("signal", signal)
		}
		address := url.URL{Scheme: "http", Host: "127.0.0.1:" + controller, Path: "/v0/" + action, RawQuery: params.Encode()}
		return serviceResponse(ctx, address.String())
	}
	began := time.Now()
	http.DefaultClient.CloseIdleConnections()
	if _, err := request("kill", "SIGTERM"); err != nil {
		t.Fatalf("stop the prepared store: %v", err)
	}
	status, err := request("wait", "")
	if err != nil || string(status) != "0" {
		t.Fatalf("the prepared store did not stop cleanly: status %q, %v", status, err)
	}
	stopped := time.Now()
	if _, err := request("start", ""); err != nil {
		t.Fatalf("restart the prepared store: %v", err)
	}
	testwait.Until(t, "the restored ClickHouse service to answer after restart", func() (error, bool) {
		_, err := request("healthcheck", "")
		return err, err == nil
	})
	if got := readGeneration(); got != generation+1 {
		t.Fatalf("the restored ClickHouse generation is %d, want %d", got, generation+1)
	}
	if os.Getenv("TASK42_PHASES") == "1" {
		fmt.Fprintf(os.Stderr, "TASK42_LEASE case=%s stop=%s restore_and_start=%s\n", t.Name(), stopped.Sub(began), time.Since(stopped))
	}
}

func serviceRequest(ctx context.Context, endpoint string) error {
	_, err := serviceResponse(ctx, endpoint)
	return err
}

func serviceResponse(ctx context.Context, endpoint string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", resp.Status, body)
	}
	return body, nil
}
