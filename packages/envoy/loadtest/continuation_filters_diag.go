package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// filterCPU is the container's CPU counters from its cgroup (cpu.stat): the CPU time it used, the
// enforcement periods, and how many of them throttled it and for how long. A cgroup v1 file gives
// throttled_time in ns and no usage, which cpuacct.usage gives.
type filterCPU struct {
	UsageUsec     int64 `json:"usage_usec"`
	NrPeriods     int64 `json:"nr_periods"`
	NrThrottled   int64 `json:"nr_throttled"`
	ThrottledUsec int64 `json:"throttled_usec"`
}

func readFilterCPU() (filterCPU, error) {
	var c filterCPU
	parse := func(path string) (map[string]int64, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		out := map[string]int64{}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) == 2 {
				if v, err := strconv.ParseInt(f[1], 10, 64); err == nil {
					out[f[0]] = v
				}
			}
		}
		return out, nil
	}
	if v, err := parse("/sys/fs/cgroup/cpu.stat"); err == nil {
		c.UsageUsec, c.NrPeriods, c.NrThrottled, c.ThrottledUsec = v["usage_usec"], v["nr_periods"], v["nr_throttled"], v["throttled_usec"]
		return c, nil
	}
	v, err := parse("/sys/fs/cgroup/cpu,cpuacct/cpu.stat")
	if err != nil {
		return c, fmt.Errorf("read the cgroup's cpu.stat: %w", err)
	}
	c.NrPeriods, c.NrThrottled, c.ThrottledUsec = v["nr_periods"], v["nr_throttled"], v["throttled_time"]/1000
	if b, err := os.ReadFile("/sys/fs/cgroup/cpu,cpuacct/cpuacct.usage"); err == nil {
		if ns, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
			c.UsageUsec = ns / 1000
		}
	}
	return c, nil
}

func (c filterCPU) minus(o filterCPU) filterCPU {
	return filterCPU{c.UsageUsec - o.UsageUsec, c.NrPeriods - o.NrPeriods, c.NrThrottled - o.NrThrottled, c.ThrottledUsec - o.ThrottledUsec}
}

// filterCPULimit is the container's CPU quota and period (cpu.max, or cfs_quota_us and
// cfs_period_us under cgroup v1), as the note names them.
func filterCPULimit() string {
	if b, err := os.ReadFile("/sys/fs/cgroup/cpu.max"); err == nil {
		return "cpu.max " + strings.TrimSpace(string(b))
	}
	quota, _ := os.ReadFile("/sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us")
	period, _ := os.ReadFile("/sys/fs/cgroup/cpu,cpuacct/cpu.cfs_period_us")
	return "cfs_quota_us " + strings.TrimSpace(string(quota)) + " cfs_period_us " + strings.TrimSpace(string(period))
}

// filterWaits counts the samples of pg_stat_activity taken while one first page ran: for the
// backend that ran the page's key statement, the wait it was in ("CPU" where none), and for every
// other backend that was active or is a server process, its kind and wait.
type filterWaits struct {
	Samples int            `json:"samples"`
	Key     map[string]int `json:"key"`
	Others  map[string]int `json:"others"`
}

const filterWaitsStatement = `select backend_type, coalesce(wait_event_type, ''), coalesce(wait_event, ''),
	coalesce(state = 'active' and query like '%issue_continuation_keys%' and query like '%listed as materialized%', false)
	from pg_stat_activity
	where pid <> pg_backend_pid() and (state = 'active' or backend_type <> 'client backend')`

// sampleWaits reads pg_stat_activity on conn every 10 ms until stop is closed, then answers the
// counts on done.
func sampleWaits(ctx context.Context, conn *pgx.Conn, stop <-chan struct{}, done chan<- filterWaits) {
	w := filterWaits{Key: map[string]int{}, Others: map[string]int{}}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		rows, err := conn.Query(ctx, filterWaitsStatement)
		if err == nil {
			w.Samples++
			for rows.Next() {
				var kind, waitType, wait string
				var key bool
				if rows.Scan(&kind, &waitType, &wait, &key) != nil {
					continue
				}
				event := "CPU"
				if waitType != "" {
					event = waitType + ":" + wait
				}
				if key {
					w.Key[event]++
				} else {
					w.Others[kind+" "+event]++
				}
			}
			rows.Close()
		}
		select {
		case <-stop:
			done <- w
			return
		case <-ticker.C:
		}
	}
}

// filterAutoExplainOn makes every statement's plan log with its run and buffers
// (auto_explain, which the stack preloads), and filterAutoExplainOff puts the settings back.
var (
	filterAutoExplainOn = []string{
		`alter system set auto_explain.log_min_duration = '0'`, `alter system set auto_explain.log_analyze = on`,
		`alter system set auto_explain.log_buffers = on`, `alter system set auto_explain.log_timing = on`,
		`alter system set auto_explain.log_nested_statements = off`, `select pg_reload_conf()`,
	}
	filterAutoExplainOff = []string{
		`alter system reset auto_explain.log_min_duration`, `alter system reset auto_explain.log_analyze`,
		`alter system reset auto_explain.log_buffers`, `alter system reset auto_explain.log_timing`,
		`alter system reset auto_explain.log_nested_statements`, `select pg_reload_conf()`,
	}
)
