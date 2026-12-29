package telemetrytest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testwait"
)

func serviceReplicas(t testing.TB, options Options) []Server {
	t.Helper()
	if options.NATSURL == "" || options.ReaderBinary == "" || os.Getenv("SVCCTL_PORT") == "" {
		t.Fatal("two ClickHouse replicas need a JetStream service, a reader binary and the service controller")
	}
	http1, http2 := os.Getenv("TELEMETRY_REPLICA_HTTP_1"), os.Getenv("TELEMETRY_REPLICA_HTTP_2")
	if http1 == "" || http2 == "" || options.replicaNative[0] == "" || options.replicaNative[1] == "" {
		t.Fatal("both managed ClickHouse replicas need HTTP and native addresses")
	}
	return []Server{
		{Name: "clickhouse-1", URL: http1, Native: options.replicaNative[0]},
		{Name: "clickhouse-2", URL: http2, Native: options.replicaNative[1]},
	}
}

var onCluster = regexp.MustCompile(`(?i)\bON\s+CLUSTER\b`)

func (s *Store) replicatedDDL(t testing.TB) *telemetry.Client {
	t.Helper()
	var initiator Server
	var others []Server
	for _, server := range s.servers {
		if initiator.Name == "" && !s.down[server.Name] {
			initiator = server
			continue
		}
		others = append(others, server)
	}
	if initiator.Name == "" || len(others) == 0 {
		t.Fatalf("apply the migrations on the store's replicas %v: no running server to send them to, or no other replica to wait for", s.Servers())
	}
	target, err := url.Parse(initiator.URL)
	if err != nil {
		t.Fatalf("apply the migrations on %s: its URL %s: %v", initiator.Name, initiator.URL, err)
	}
	setting, err := telemetry.NewClient(initiator.URL, Schema).Query(t.Context(), "SELECT getSetting('distributed_ddl_task_timeout') FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("read the schema login's distributed_ddl_task_timeout: %v", err)
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(setting))
	if err != nil || seconds <= 0 {
		t.Fatalf("the schema login's distributed_ddl_task_timeout is %q, and a two-replica store waits for the other replica only for a positive number of seconds (%v)", setting, err)
	}
	wait := time.Duration(seconds) * time.Second
	forward := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statement, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(statement)), int64(len(statement))
		if onCluster.Match(statement) {
			forward.ServeHTTP(w, r)
			return
		}
		query := r.URL.Query()
		query.Set("distributed_ddl_task_timeout", "0")
		r.URL.RawQuery = query.Encode()
		answer := httptest.NewRecorder()
		forward.ServeHTTP(answer, r)
		if answer.Code == http.StatusOK {
			for _, other := range others {
				synced, cancel := context.WithTimeout(r.Context(), wait)
				err := telemetry.NewClient(other.URL, Admin).Exec(synced, "SYSTEM SYNC DATABASE REPLICA events")
				cancel()
				if err != nil {
					var refused *telemetry.Error
					if errors.As(err, &refused) {
						w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(refused.Code))
					}
					http.Error(w, fmt.Sprintf("%s applied the statement, and %s did not apply it within %s, the schema login's distributed_ddl_task_timeout: %v", initiator.Name, other.Name, wait, err), http.StatusInternalServerError)
					return
				}
			}
		}
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(front.Close)
	return telemetry.NewClient(front.URL, Schema)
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

func awaitServiceReplica(t testing.TB, server Server) {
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
