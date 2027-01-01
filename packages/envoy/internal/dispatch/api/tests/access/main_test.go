//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		defer stopAccessGateWaitProbe()
		return testserver.RunTests(m)
	}))
}

var accessGateWaitProbe struct {
	cancel context.CancelFunc
	done   chan struct{}
	cpu    *os.File
}

func startAccessGateWaitProbe(config *pgx.ConnConfig) {
	output := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if output == "" {
		fmt.Fprintln(os.Stderr, "access wait probe: missing undeclared outputs directory")
		return
	}
	file, err := os.Create(filepath.Join(output, "access-gate-waits.jsonl"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "access wait probe: could not open samples output")
		return
	}
	if cpu, err := os.Create(filepath.Join(output, "access-gate-cpu.pprof")); err == nil {
		if err = pprof.StartCPUProfile(cpu); err == nil {
			accessGateWaitProbe.cpu = cpu
		} else {
			cpu.Close()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	accessGateWaitProbe.cancel = cancel
	accessGateWaitProbe.done = make(chan struct{})
	config = config.Copy()
	config.Database = "postgres"
	config.ConnectTimeout = time.Second
	go func() {
		defer close(accessGateWaitProbe.done)
		defer file.Close()
		sampleAccessGateWaits(ctx, config, json.NewEncoder(file))
	}()
}

func stopAccessGateWaitProbe() {
	if accessGateWaitProbe.cancel != nil {
		accessGateWaitProbe.cancel()
		<-accessGateWaitProbe.done
	}
	if accessGateWaitProbe.cpu != nil {
		pprof.StopCPUProfile()
		accessGateWaitProbe.cpu.Close()
	}
}

func sampleAccessGateWaits(ctx context.Context, config *pgx.ConnConfig, output *json.Encoder) {
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		output.Encode(map[string]string{"error": "connect to observer database"})
		return
	}
	defer closeAccessGateObserver(conn)

	// Prove this observer sees another backend's wait on the same server.
	controlConfig := config.Copy()
	if controlConfig.RuntimeParams == nil {
		controlConfig.RuntimeParams = make(map[string]string)
	}
	controlConfig.RuntimeParams["application_name"] = "access_gate_wait_control"
	controlDone := make(chan struct{})
	go func() {
		defer close(controlDone)
		control, err := pgx.ConnectConfig(ctx, controlConfig)
		if err == nil {
			defer closeAccessGateObserver(control)
			_, _ = control.Exec(ctx, "select pg_sleep(0.65)")
		}
	}()
	defer func() { <-controlDone }()

	type backend struct {
		PID       int32  `json:"pid"`
		Database  string `json:"database"`
		Wait      string `json:"wait"`
		AgeMicros int64  `json:"age_us"`
		Schedstat string `json:"schedstat"`
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	cgroup := accessProbeRead("/proc/self/cgroup")
	for {
		at := time.Now().UTC()
		query, cancel := context.WithTimeout(ctx, time.Second)
		rows, err := conn.Query(query, `
			select pid, case when application_name = 'access_gate_wait_control' then 'control' else datname end,
			       coalesce(wait_event_type || ':' || wait_event, 'no-reported-wait'),
			       greatest(0, extract(epoch from (clock_timestamp() - query_start)) * 1000000)::bigint
			from pg_stat_activity
			where pid <> pg_backend_pid() and state = 'active'
			  and (left(datname, 9) = 'dispatch_' or application_name = 'access_gate_wait_control')
			order by pid
		`)
		var backends []backend
		if err == nil {
			backends, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (backend, error) {
				var item backend
				err := row.Scan(&item.PID, &item.Database, &item.Wait, &item.AgeMicros)
				return item, err
			})
		}
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				output.Encode(map[string]string{"error": "read active backend wait states", "time": at.Format(time.RFC3339Nano)})
			}
		} else {
			for i := range backends {
				backends[i].Schedstat = accessProbeRead(fmt.Sprintf("/proc/%d/schedstat", backends[i].PID))
			}
			if err := output.Encode(map[string]any{
				"time": at, "backends": backends, "cgroup": cgroup,
				"cpu_stat":     accessProbeRead("/sys/fs/cgroup/cpu.stat"),
				"cpu_pressure": accessProbeRead("/sys/fs/cgroup/cpu.pressure"),
				"io_pressure":  accessProbeRead("/sys/fs/cgroup/io.pressure"),
			}); err != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func closeAccessGateObserver(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = conn.Close(ctx)
}

func accessProbeRead(path string) string {
	body, _ := os.ReadFile(path)
	return strings.TrimSpace(string(body))
}
