package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
)

// consumerState is what one CONSUMER.INFO of dispatch-ci reads.
type consumerState struct {
	NumPending         uint64 `json:"num_pending"`
	NumAckPending      int    `json:"num_ack_pending"`
	NumRedelivered     int    `json:"num_redelivered"`
	NumWaiting         int    `json:"num_waiting"`
	DeliveredStreamSeq uint64 `json:"delivered_stream_seq"`
	AckFloorStreamSeq  uint64 `json:"ack_floor_stream_seq"`
}

// laneState is what one STREAM.INFO of the CI stream reads.
type laneState struct {
	FirstSeq uint64 `json:"first_seq"`
	LastSeq  uint64 `json:"last_seq"`
	Msgs     uint64 `json:"msgs"`
	Bytes    uint64 `json:"bytes"`
}

// dbState is the database's own counters (pg_stat_database) and its active backends by wait.
type dbState struct {
	XactCommit   int64          `json:"xact_commit"`
	XactRollback int64          `json:"xact_rollback"`
	TupInserted  int64          `json:"tup_inserted"`
	TupUpdated   int64          `json:"tup_updated"`
	TupDeleted   int64          `json:"tup_deleted"`
	BlksRead     int64          `json:"blks_read"`
	BlksHit      int64          `json:"blks_hit"`
	Deadlocks    int64          `json:"deadlocks"`
	Bytes        int64          `json:"bytes"`
	Active       map[string]int `json:"active,omitempty"`
}

// sampleLine is one line of sample's -out. T is the sample's time in Unix milliseconds;
// OldestUnackedMS the publish time of the message just above dispatch-ci's acknowledgement floor (0
// when every message is acknowledged), and OldestLiveUnackedMS the same for the first message at or
// above -live-from-seq. ProcCPU and ProcRSS are -pid's CPU seconds and resident bytes, from /proc.
// Each read that failed leaves its part out and says why.
type sampleLine struct {
	T                   int64              `json:"t"`
	Metrics             map[string]float64 `json:"metrics,omitempty"`
	MetricsErr          string             `json:"metrics_err,omitempty"`
	Consumer            *consumerState     `json:"consumer,omitempty"`
	ConsumerErr         string             `json:"consumer_err,omitempty"`
	Stream              *laneState         `json:"stream,omitempty"`
	StreamErr           string             `json:"stream_err,omitempty"`
	OldestUnackedMS     int64              `json:"oldest_unacked_ms,omitempty"`
	OldestLiveUnackedMS int64              `json:"oldest_live_unacked_ms,omitempty"`
	DB                  *dbState           `json:"db,omitempty"`
	DBErr               string             `json:"db_err,omitempty"`
	ProcCPU             float64            `json:"proc_cpu_s,omitempty"`
	ProcRSS             int64              `json:"proc_rss_bytes,omitempty"`
}

// procStat is pid's user and system CPU seconds (/proc/<pid>/stat, at the kernel's 100 ticks a
// second) and resident bytes (/proc/<pid>/status VmRSS); ok is false once the process is gone.
func procStat(pid int) (cpu float64, rss int64, ok bool) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	// The fields after the command's closing parenthesis: state is the first, utime the 12th.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 13 {
		return 0, 0, false
	}
	utime, _ := strconv.ParseFloat(fields[11], 64)
	stime, _ := strconv.ParseFloat(fields[12], 64)
	if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		for _, line := range strings.Split(string(status), "\n") {
			if v, found := strings.CutPrefix(line, "VmRSS:"); found {
				kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
				rss = kb * 1024
			}
		}
	}
	return (utime + stime) / 100, rss, true
}

// keptSeries reports whether sample keeps a series of Dispatch's /metrics: the CI intake's and
// the process's CPU, memory and goroutines.
func keptSeries(name string) bool {
	return strings.HasPrefix(name, "envoy_dispatch_ci_") || name == "process_cpu_seconds_total" ||
		name == "process_resident_memory_bytes" || name == "go_goroutines" || name == "go_memstats_heap_inuse_bytes"
}

// parseMetrics reads Prometheus text exposition, keeping each series keptSeries names under its
// whole text before the value (name{labels}).
func parseMetrics(r io.Reader, keep func(string) bool) (map[string]float64, error) {
	out := map[string]float64{}
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		var series, rest string
		if i := strings.LastIndexByte(line, '}'); i >= 0 {
			series, rest = line[:i+1], line[i+1:]
		} else if j := strings.IndexByte(line, ' '); j >= 0 {
			series, rest = line[:j], line[j:]
		} else {
			continue
		}
		name := series
		if k := strings.IndexByte(series, '{'); k >= 0 {
			name = series[:k]
		}
		if !keep(name) {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			return nil, fmt.Errorf("series %s: %w", series, err)
		}
		// JSON holds no NaN or infinity, and no sum or rate reads one.
		if math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		out[series] = value
	}
	return out, lines.Err()
}

// sample writes one sampleLine every -every until it is stopped.
func sample(args []string) error {
	fs := flag.NewFlagSet("sample", flag.ExitOnError)
	dir := fs.String("dir", "", "cilanehub setup's directory")
	metricsURL := fs.String("metrics", "", "Dispatch's /metrics")
	database := fs.String("database", "", "Dispatch's database")
	outPath := fs.String("out", "", "the samples file")
	every := fs.Duration("every", 5*time.Second, "how often")
	liveFrom := fs.Uint64("live-from-seq", 0, "the first sequence of the live messages (0: none apart)")
	pid := fs.Int("pid", 0, "Dispatch's process, whose CPU and memory each sample reads")
	_ = fs.Parse(args)
	if *metricsURL == "" || *outPath == "" {
		return errors.New("-metrics and -out are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out, err := os.OpenFile(*outPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	conn, err := adminConn(*dir, "cilane-intake-sample")
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	var db *pgx.Conn
	client := &http.Client{Timeout: *every - 500*time.Millisecond}
	encoder := json.NewEncoder(out)
	tick := time.NewTicker(*every)
	defer tick.Stop()
	for {
		line := sampleLine{T: time.Now().UnixMilli()}
		if *pid > 0 {
			if cpu, rss, ok := procStat(*pid); ok {
				line.ProcCPU, line.ProcRSS = cpu, rss
			}
		}
		read, cancel := context.WithTimeout(ctx, *every-500*time.Millisecond)
		if resp, err := client.Get(*metricsURL); err != nil {
			line.MetricsErr = err.Error()
		} else {
			line.Metrics, err = parseMetrics(resp.Body, keptSeries)
			_ = resp.Body.Close()
			if err != nil {
				line.MetricsErr = err.Error()
			}
		}
		if stream, err := js.Stream(read, ciStream); err != nil {
			line.StreamErr = err.Error()
		} else {
			if info, err := stream.Info(read); err != nil {
				line.StreamErr = err.Error()
			} else {
				line.Stream = &laneState{FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, Msgs: info.State.Msgs, Bytes: info.State.Bytes}
			}
			if consumer, err := stream.Consumer(read, dispatchCI); err != nil {
				line.ConsumerErr = err.Error()
			} else if info, err := consumer.Info(read); err != nil {
				line.ConsumerErr = err.Error()
			} else {
				line.Consumer = &consumerState{NumPending: info.NumPending, NumAckPending: info.NumAckPending, NumRedelivered: info.NumRedelivered,
					NumWaiting: info.NumWaiting, DeliveredStreamSeq: info.Delivered.Stream, AckFloorStreamSeq: info.AckFloor.Stream}
			}
			if line.Consumer != nil && line.Stream != nil {
				if seq := line.Consumer.AckFloorStreamSeq + 1; seq <= line.Stream.LastSeq {
					if msg, err := stream.GetMsg(read, seq); err == nil {
						line.OldestUnackedMS = msg.Time.UnixMilli()
					}
				}
				if seq := max(line.Consumer.AckFloorStreamSeq+1, *liveFrom); *liveFrom > 0 && seq <= line.Stream.LastSeq {
					if msg, err := stream.GetMsg(read, seq); err == nil {
						line.OldestLiveUnackedMS = msg.Time.UnixMilli()
					}
				}
			}
		}
		if *database != "" {
			if db == nil || db.IsClosed() {
				db, err = pgx.Connect(read, *database)
				if err != nil {
					db = nil
					line.DBErr = err.Error()
				}
			}
			if db != nil {
				state, err := readDB(read, db)
				if err != nil {
					line.DBErr = err.Error()
					_ = db.Close(context.Background())
					db = nil
				} else {
					line.DB = &state
				}
			}
		}
		cancel()
		if err := encoder.Encode(line); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			if db != nil {
				_ = db.Close(context.Background())
			}
			return nil
		case <-tick.C:
		}
	}
}

func readDB(ctx context.Context, db *pgx.Conn) (dbState, error) {
	var s dbState
	if err := db.QueryRow(ctx, `select xact_commit, xact_rollback, tup_inserted, tup_updated, tup_deleted, blks_read, blks_hit,
			deadlocks, pg_database_size(current_database())
		from pg_stat_database where datname = current_database()`).Scan(&s.XactCommit, &s.XactRollback, &s.TupInserted,
		&s.TupUpdated, &s.TupDeleted, &s.BlksRead, &s.BlksHit, &s.Deadlocks, &s.Bytes); err != nil {
		return s, err
	}
	rows, err := db.Query(ctx, `select coalesce(wait_event_type, 'CPU') || ':' || coalesce(wait_event, '-'), count(*)
		from pg_stat_activity where state = 'active' and pid <> pg_backend_pid() and datname = current_database() group by 1`)
	if err != nil {
		return s, err
	}
	s.Active = map[string]int{}
	for rows.Next() {
		var wait string
		var n int
		if err := rows.Scan(&wait, &n); err != nil {
			rows.Close()
			return s, err
		}
		s.Active[wait] = n
	}
	return s, rows.Err()
}

// metricValue is the sum of series of family whose labels hold every pair of labels (`k="v"`), so
// a family with labels the caller does not name sums over them; ok says one series matched.
func metricValue(metrics map[string]float64, family string, labels ...string) (float64, bool) {
	total, ok := 0.0, false
	for series, v := range metrics {
		name, rest, _ := strings.Cut(series, "{")
		if name == family && hasLabels(rest, labels) {
			total += v
			ok = true
		}
	}
	return total, ok
}
