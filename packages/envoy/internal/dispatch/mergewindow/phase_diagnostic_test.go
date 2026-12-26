package mergewindow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type windowDiagnosticKey struct{}
type windowDiagnosticQueryKey struct{}
type windowDiagnosticBatchKey struct{}
type windowDiagnosticAcquireKey struct{}

type windowDiagnosticSpan struct {
	pass        uint64
	id          uint64
	phase       string
	started     time.Time
	fingerprint string
}

type windowDiagnosticEvent struct {
	Test              string            `json:"test"`
	Database          string            `json:"database"`
	Evaluator         string            `json:"evaluator"`
	Pass              uint64            `json:"pass"`
	Span              uint64            `json:"span"`
	Parent            uint64            `json:"parent,omitempty"`
	Phase             string            `json:"phase"`
	Kind              string            `json:"kind"`
	At                time.Time         `json:"at"`
	OffsetNS          int64             `json:"offset_ns"`
	DurationNS        *int64            `json:"duration_ns,omitempty"`
	Fingerprint       string            `json:"sql_fingerprint,omitempty"`
	BackendPID        uint32            `json:"backend_pid,omitempty"`
	Failed            bool              `json:"failed"`
	ErrorKind         string            `json:"error_kind,omitempty"`
	SQLState          string            `json:"sqlstate,omitempty"`
	ReadStartOffsetNS *int64            `json:"read_start_offset_ns,omitempty"`
	ReadDurationNS    *int64            `json:"read_duration_ns,omitempty"`
	AskBy             *time.Time        `json:"ask_by,omitempty"`
	Count             int               `json:"count,omitempty"`
	Counters          map[string]string `json:"counters,omitempty"`
	DecidedAt         *time.Time        `json:"decided_at,omitempty"`
}

type windowDiagnostic struct {
	mu           sync.Mutex
	test         string
	database     string
	evaluator    string
	origin       time.Time
	pass         uint64
	serial       uint64
	events       []windowDiagnosticEvent
	fingerprints map[string]string
	pids         map[uint32]bool
	retaining    bool
	pool         *store.Pool
}

func newWindowDiagnostic(t *testing.T) *windowDiagnostic {
	t.Helper()
	switch t.Name() {
	case "TestMergeWindowVerdictForEveryPullRequestDecidesWithin30Seconds", "TestTheWindowKeepsAdmittingWhileTheBaseMovesAndFetchesStall":
	default:
		t.Fatalf("merge-window diagnostic refused test %q", t.Name())
	}
	return &windowDiagnostic{test: t.Name(), origin: time.Now(), fingerprints: map[string]string{}, pids: map[uint32]bool{}}
}

func (d *windowDiagnostic) trace(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	d.database = database.Pool.Config().ConnConfig.Database
	original := database.Pool
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		if config.ConnConfig.Tracer == nil {
			config.ConnConfig.Tracer = d
		} else {
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, d)
		}
	})
	original.Close()
	d.pool = database.Pool
	t.Cleanup(func() { d.retain(t) })
	return database
}

func (d *windowDiagnostic) attach(t *testing.T, evaluator *mergewindow.Evaluator) {
	t.Helper()
	d.evaluator = fmt.Sprintf("%p", evaluator)
	mergewindow.SetPhaseDiagnosticForTest(t, evaluator, d.phase)
}

func (d *windowDiagnostic) phase(ctx context.Context, name string, askBy time.Time) (context.Context, func()) {
	started := time.Now()
	parent, _ := ctx.Value(windowDiagnosticKey{}).(windowDiagnosticSpan)
	d.mu.Lock()
	if name != "window_pass" && parent.id == 0 {
		parent.pass = d.pass
	}
	d.serial++
	if name == "window_pass" {
		d.pass++
		parent.pass = d.pass
	}
	span := windowDiagnosticSpan{pass: parent.pass, id: d.serial, phase: name, started: started}
	if name == "notification" {
		span.pass = d.pass
	}
	d.mu.Unlock()
	event := windowDiagnosticEvent{Pass: span.pass, Span: span.id, Parent: parent.id, Phase: name, Kind: "phase_start", At: started}
	if !askBy.IsZero() {
		if name == "decision_at" {
			event.DecidedAt = &askBy
		} else {
			event.AskBy = &askBy
		}
	}
	d.record(event, nil)
	coarse := name == "window_pass" || name == "corpus_setup" || name == "timed_events"
	if coarse {
		d.observe(span)
	}
	return context.WithValue(ctx, windowDiagnosticKey{}, span), func() {
		ended := time.Now()
		duration := ended.Sub(started).Nanoseconds()
		d.record(windowDiagnosticEvent{Pass: span.pass, Span: span.id, Parent: parent.id, Phase: name, Kind: "phase_end", At: ended, DurationNS: &duration}, nil)
		if coarse {
			d.observe(span)
		}
	}
}

func (d *windowDiagnostic) record(event windowDiagnosticEvent, err error) {
	if event.At.IsZero() {
		event.At = time.Now()
	}
	event.OffsetNS = event.At.Sub(d.origin).Nanoseconds()
	event.Failed = err != nil
	if err != nil {
		event.ErrorKind = fmt.Sprintf("%T", err)
		var state interface{ SQLState() string }
		if errors.As(err, &state) {
			event.SQLState = state.SQLState()
		}
	}
	d.mu.Lock()
	if event.BackendPID != 0 {
		d.pids[event.BackendPID] = true
	}
	d.events = append(d.events, event)
	d.mu.Unlock()
}

func (d *windowDiagnostic) observe(span windowDiagnosticSpan) {
	counters := map[string]string{}
	for _, path := range []string{"/proc/self/schedstat", "/proc/pressure/cpu", "/proc/pressure/io", "/proc/pressure/memory", "/sys/fs/cgroup/cpu.stat", "/sys/fs/cgroup/cpu/cpu.stat", "/sys/fs/cgroup/cpuacct/cpuacct.usage"} {
		data, err := os.ReadFile(path)
		counters[path] = "unknown"
		if err == nil {
			counters[path] = strings.TrimSpace(string(data))
		}
	}
	d.mu.Lock()
	pids := make([]uint32, 0, len(d.pids))
	for pid := range d.pids {
		pids = append(pids, pid)
	}
	d.mu.Unlock()
	for _, pid := range pids {
		for _, name := range []string{"schedstat", "io"} {
			path := "/proc/" + strconv.FormatUint(uint64(pid), 10) + "/" + name
			data, err := os.ReadFile(path)
			counters[path] = "unknown"
			if err == nil {
				counters[path] = strings.TrimSpace(string(data))
			}
		}
	}
	if d.pool != nil {
		stat := d.pool.Stat()
		counters["pool"] = fmt.Sprintf("total=%d acquired=%d idle=%d acquires=%d acquire_ns=%d empty_acquires=%d canceled_acquires=%d", stat.TotalConns(), stat.AcquiredConns(), stat.IdleConns(), stat.AcquireCount(), stat.AcquireDuration().Nanoseconds(), stat.EmptyAcquireCount(), stat.CanceledAcquireCount())
	}
	d.record(windowDiagnosticEvent{Pass: span.pass, Span: span.id, Phase: span.phase, Kind: "counters", Counters: counters}, nil)
}

func (d *windowDiagnostic) fingerprint(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	fingerprint := hex.EncodeToString(sum[:])
	d.mu.Lock()
	if _, ok := d.fingerprints[fingerprint]; !ok {
		category := "other"
		switch {
		case strings.Contains(sql, "merge_bot_claimed_heads") && strings.Contains(sql, "design_gate_changes"):
			category = "bot_issue_revisions"
		case strings.Contains(sql, "merge_window_journal_claimed_dispatch_changes"):
			category = "dispatch_change_journal"
		case strings.Contains(sql, "merge_window_passes"):
			category = "pass_state"
		case strings.Contains(sql, "merge_window_decisions") || strings.Contains(sql, "merge_window_decision_inputs"):
			category = "decision_recording"
		case strings.Contains(sql, "merge_window_events"):
			category = "event_journal"
		case strings.Contains(sql, "pull_request_heads"):
			category = "open_heads_snapshot"
		case strings.Contains(sql, "merge_window_verdicts"):
			category = "published_heads"
		}
		d.fingerprints[fingerprint] = category
	}
	d.mu.Unlock()
	return fingerprint
}

func (d *windowDiagnostic) sqlStart(ctx context.Context, conn *pgx.Conn, phase, fingerprint string, count int) windowDiagnosticSpan {
	parent, _ := ctx.Value(windowDiagnosticKey{}).(windowDiagnosticSpan)
	d.mu.Lock()
	if d.retaining {
		parent.phase = "evidence_retention"
	}
	d.serial++
	span := windowDiagnosticSpan{pass: parent.pass, id: d.serial, phase: parent.phase, started: time.Now(), fingerprint: fingerprint}
	if parent.id == 0 {
		span.pass = d.pass
	}
	if span.phase == "" {
		span.phase = "test_or_lease_context"
	}
	d.mu.Unlock()
	d.record(windowDiagnosticEvent{Pass: span.pass, Span: span.id, Parent: parent.id, Phase: span.phase, Kind: phase + "_start", At: span.started, Fingerprint: fingerprint, BackendPID: conn.PgConn().PID(), Count: count}, nil)
	return span
}

func (d *windowDiagnostic) sqlEnd(conn *pgx.Conn, span windowDiagnosticSpan, kind string, err error) {
	ended := time.Now()
	duration := ended.Sub(span.started).Nanoseconds()
	d.record(windowDiagnosticEvent{Pass: span.pass, Span: span.id, Phase: span.phase, Kind: kind, At: ended, DurationNS: &duration, Fingerprint: span.fingerprint, BackendPID: conn.PgConn().PID()}, err)
}

func (d *windowDiagnostic) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	span := d.sqlStart(ctx, conn, "query", d.fingerprint(data.SQL), 1)
	return context.WithValue(ctx, windowDiagnosticQueryKey{}, span)
}

func (d *windowDiagnostic) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if span, ok := ctx.Value(windowDiagnosticQueryKey{}).(windowDiagnosticSpan); ok {
		d.sqlEnd(conn, span, "query_end", data.Err)
	}
}

func (d *windowDiagnostic) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return ctx
	}
	span := d.sqlStart(ctx, conn, "batch", "", data.Batch.Len())
	for _, query := range data.Batch.QueuedQueries {
		d.record(windowDiagnosticEvent{Pass: span.pass, Span: span.id, Phase: span.phase, Kind: "batch_queued", Fingerprint: d.fingerprint(query.SQL), BackendPID: conn.PgConn().PID()}, nil)
	}
	return context.WithValue(ctx, windowDiagnosticBatchKey{}, span)
}

func (d *windowDiagnostic) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if span, ok := ctx.Value(windowDiagnosticBatchKey{}).(windowDiagnosticSpan); ok {
		ended := time.Now()
		duration := ended.Sub(span.started).Nanoseconds()
		event := windowDiagnosticEvent{Pass: span.pass, Span: span.id, Phase: span.phase, Kind: "batch_query_completion", At: ended, DurationNS: &duration, Fingerprint: d.fingerprint(data.SQL), BackendPID: conn.PgConn().PID()}
		if !data.ReadStartTime.IsZero() {
			start, read := data.ReadStartTime.Sub(d.origin).Nanoseconds(), ended.Sub(data.ReadStartTime).Nanoseconds()
			event.ReadStartOffsetNS, event.ReadDurationNS = &start, &read
		}
		d.record(event, data.Err)
	}
}

func (d *windowDiagnostic) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if span, ok := ctx.Value(windowDiagnosticBatchKey{}).(windowDiagnosticSpan); ok {
		d.sqlEnd(conn, span, "batch_end", data.Err)
	}
}

func (d *windowDiagnostic) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	parent, _ := ctx.Value(windowDiagnosticKey{}).(windowDiagnosticSpan)
	d.mu.Lock()
	if parent.id == 0 {
		parent.pass = d.pass
	}
	d.mu.Unlock()
	parent.started = time.Now()
	return context.WithValue(ctx, windowDiagnosticAcquireKey{}, parent)
}

func (d *windowDiagnostic) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if span, ok := ctx.Value(windowDiagnosticAcquireKey{}).(windowDiagnosticSpan); ok {
		ended := time.Now()
		duration := ended.Sub(span.started).Nanoseconds()
		event := windowDiagnosticEvent{Pass: span.pass, Span: span.id, Phase: span.phase, Kind: "pool_acquire_end", At: ended, DurationNS: &duration}
		if data.Conn != nil {
			event.BackendPID = data.Conn.PgConn().PID()
		}
		d.record(event, data.Err)
	}
}

func (d *windowDiagnostic) retain(t *testing.T) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		t.Error("merge-window diagnostic requires TEST_UNDECLARED_OUTPUTS_DIR")
		return
	}
	prefix := filepath.Join(dir, "mergewindow-phase-"+d.test)
	write := func(suffix string, values any) {
		t.Helper()
		file, err := os.Create(prefix + suffix)
		if err != nil {
			t.Errorf("create merge-window diagnostic %s: %v", suffix, err)
			return
		}
		encodeErr := json.NewEncoder(file).Encode(values)
		closeErr := file.Close()
		if encodeErr != nil || closeErr != nil {
			t.Errorf("write merge-window diagnostic %s: %v", suffix, errors.Join(encodeErr, closeErr))
		}
	}
	d.mu.Lock()
	d.retaining = true
	d.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, table := range []string{"merge_window_events", "merge_window_decisions", "merge_window_decision_inputs", "merge_window_passes"} {
		rows, err := d.pool.Query(ctx, "select to_jsonb(x) - 'source_id' - 'input' - 'pending' - 'completed' from "+table+" x")
		if err != nil {
			t.Errorf("retain merge-window diagnostic table %s: %T", table, err)
			continue
		}
		var values []json.RawMessage
		for rows.Next() {
			var value json.RawMessage
			if err := rows.Scan(&value); err != nil {
				t.Errorf("read merge-window diagnostic table %s: %T", table, err)
				break
			}
			values = append(values, value)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Errorf("finish merge-window diagnostic table %s: %T", table, err)
		}
		write("-"+table+".json", values)
	}
	d.mu.Lock()
	for i := range d.events {
		d.events[i].Test, d.events[i].Database, d.events[i].Evaluator = d.test, d.database, d.evaluator
	}
	write("-ledger.json", d.events)
	write("-sql-fingerprints.json", d.fingerprints)
	d.mu.Unlock()
	t.Logf("merge-window diagnostic: %s-{ledger,sql-fingerprints,merge_window_events,merge_window_decisions,merge_window_decision_inputs,merge_window_passes}.json", prefix)
}
