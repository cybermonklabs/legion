package telemetrytest

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReplicaWaitRejectsAnAppliedStatusReadAfterItsDeadline(t *testing.T) {
	const wait = time.Second
	const path = "/test/events"
	for _, delay := range []time.Duration{0, wait} {
		t.Run(delay.String(), func(t *testing.T) {
			asked := make(chan struct{}, 1)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				switch statement := string(body); {
				case statement == "SYSTEM SYNC DATABASE REPLICA events":
					w.WriteHeader(http.StatusOK)
				case strings.Contains(statement, "FROM system.database_replicas"):
					fmt.Fprintln(w, path+"\tshard|replica\t1\t1\t0\t1")
				case strings.Contains(statement, "FROM system.zookeeper"):
					asked <- struct{}{}
					select {
					case <-time.After(delay):
						fmt.Fprintln(w, "1\t0\tapplied")
					case <-r.Context().Done():
					}
				default:
					http.Error(w, "unexpected statement: "+statement, http.StatusBadRequest)
				}
			}))
			t.Cleanup(endpoint.Close)

			err := awaitEntry(t.Context(), Server{URL: endpoint.URL}, path, wait)
			select {
			case <-asked:
			default:
				t.Fatalf("the replica was never asked for its applied status: %v", err)
			}
			if delay == 0 && err != nil {
				t.Fatalf("a timely applied status failed: %v", err)
			}
			if delay != 0 && (err == nil || !strings.Contains(err.Error(), "distributed_ddl_task_timeout")) {
				t.Fatalf("a late applied status returned %v, want a distributed_ddl_task_timeout error", err)
			}
		})
	}
}
