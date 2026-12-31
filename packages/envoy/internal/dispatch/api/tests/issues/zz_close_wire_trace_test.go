//go:build testhooks

package issues_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type closeWireRequestKey struct{}
type closeWireEventKey struct{}

type closeWireAccess struct {
	calls, dbMS, elapsedMS, status int64
	code                           string
	logged                         time.Duration
}

type closeWireRequest struct {
	row, operation, method, path string
	lines                        []closeWireAccess
	overlap                      atomic.Int64
}

type closeWireEvent struct {
	conn    string
	kind    string
	sqls    []string
	callers []bool
	request *closeWireRequest
	timed   bool
	started time.Duration
	ended   atomic.Int64
}

type closeWireTracer struct {
	mu     sync.Mutex
	events []*closeWireEvent
	names  sync.Map
	active atomic.Pointer[closeWireRequest]
	epoch  time.Time
}

func (c *closeWireTracer) start(ctx context.Context, conn *pgx.Conn, event *closeWireEvent) context.Context {
	name, found := c.names.Load(conn)
	if !found {
		name = conn.Config().RuntimeParams["application_name"]
		c.names.Store(conn, name)
	}
	event.conn = name.(string)
	event.request, _ = ctx.Value(closeWireRequestKey{}).(*closeWireRequest)
	if event.request != nil {
		event.started = time.Since(c.epoch)
		event.timed = accesslog.TimingOf(ctx) != nil
	} else if current := c.active.Load(); current != nil {
		current.overlap.Add(1)
	}
	c.mu.Lock()
	c.events = append(c.events, event)
	c.mu.Unlock()
	if event.request == nil {
		return ctx
	}
	return context.WithValue(ctx, closeWireEventKey{}, event)
}

func (c *closeWireTracer) end(ctx context.Context) {
	if event, _ := ctx.Value(closeWireEventKey{}).(*closeWireEvent); event != nil {
		event.ended.Store(int64(time.Since(c.epoch)))
	}
}

func (c *closeWireTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == store.ClearArguments {
		return context.WithValue(ctx, closeWireEventKey{}, (*closeWireEvent)(nil))
	}
	return c.start(ctx, conn, &closeWireEvent{kind: "query", sqls: []string{data.SQL}})
}

func (c *closeWireTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.end(ctx)
}

func (c *closeWireTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	event := &closeWireEvent{kind: "batch"}
	if data.Batch != nil {
		callers, _ := store.CallersStatements(data.Batch)
		for _, query := range data.Batch.QueuedQueries {
			event.sqls = append(event.sqls, query.SQL)
			event.callers = append(event.callers, slices.Contains(callers, query))
		}
	}
	return c.start(ctx, conn, event)
}

func (*closeWireTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *closeWireTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.end(ctx)
}

func (c *closeWireTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return c.start(ctx, conn, &closeWireEvent{kind: "copy", sqls: []string{"copy " + data.TableName.Sanitize()}})
}

func (c *closeWireTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	c.end(ctx)
}

type closeWireProfile struct {
	sent     storetest.SentStatements
	tracer   closeWireTracer
	row      string
	rows     []string
	uploads  int
	requests []*closeWireRequest
}

func (p *closeWireProfile) install(t *testing.T, options *testserver.TestServerOptions) {
	t.Helper()
	p.tracer.epoch = time.Now()
	p.sent.MeasureReplies = true
	var connections atomic.Int64
	options.Store = storetest.SentStore(t, storetest.Open(t), &p.sent, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, &p.tracer)
		before := config.BeforeConnect
		config.BeforeConnect = func(ctx context.Context, conn *pgx.ConnConfig) error {
			if before != nil {
				if err := before(ctx, conn); err != nil {
					return err
				}
			}
			conn.RuntimeParams["application_name"] += " #" + strconv.FormatInt(connections.Add(1), 10)
			return nil
		}
	})
	options.LeavesOwedSettlements = true
	options.Logger = slog.New(closeWireLog{Handler: apitest.TestServerLogger(t).Handler(), tracer: &p.tracer})
}

func (p *closeWireProfile) beginRow(name string) func() {
	_, row, _ := strings.Cut(name, "/")
	p.rows = append(p.rows, row)
	p.row, p.uploads = row, 0
	return func() { p.row = "" }
}

func (p *closeWireProfile) operation(r *http.Request) string {
	if p.row == "" {
		return ""
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/api/v1/issues":
		return "create"
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/issues/") && strings.HasSuffix(path, "/artifacts"):
		p.uploads++
		if p.uploads == 1 {
			return "initial upload"
		}
		return "replacement upload"
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/issues/") && strings.HasSuffix(path, "/results"):
		return "result"
	case r.Method == http.MethodPut && strings.HasPrefix(path, "/api/v2/issues/") && strings.HasSuffix(path, "/state"),
		r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v2/issues/") && strings.HasSuffix(path, "/close"),
		r.Method == http.MethodPatch && strings.HasPrefix(path, "/api/v1/issues/") && strings.Count(path, "/") == 4:
		return "close"
	default:
		return "other"
	}
}

func (p *closeWireProfile) wrap(t *testing.T, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operation := p.operation(r)
		if operation == "" {
			handler.ServeHTTP(w, r)
			return
		}
		request := &closeWireRequest{row: p.row, operation: operation, method: r.Method, path: r.URL.EscapedPath()}
		if !p.tracer.active.CompareAndSwap(nil, request) {
			t.Error("close wire request overlapped another leaf request")
			handler.ServeHTTP(w, r)
			return
		}
		defer p.tracer.active.Store(nil)
		p.requests = append(p.requests, request)
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), closeWireRequestKey{}, request)))
	})
}

type closeWireLog struct {
	slog.Handler
	tracer *closeWireTracer
}

func (h closeWireLog) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || h.Handler.Enabled(ctx, level)
}

func (h closeWireLog) Handle(ctx context.Context, record slog.Record) error {
	if request := h.tracer.active.Load(); request != nil && record.Message == accesslog.Message {
		line := closeWireAccess{calls: -1, logged: time.Since(h.tracer.epoch)}
		var method, path string
		record.Attrs(func(attr slog.Attr) bool {
			value := attr.Value.Resolve()
			switch attr.Key {
			case "method":
				method = value.String()
			case "path":
				path = value.String()
			case "code":
				line.code = value.String()
			case "status":
				line.status = value.Int64()
			case "db_calls":
				line.calls = value.Int64()
			case "db_ms":
				line.dbMS = value.Int64()
			case "elapsed_ms":
				line.elapsedMS = value.Int64()
			}
			return true
		})
		if request.method == method && request.path == path {
			request.lines = append(request.lines, line)
		}
	}
	if !h.Handler.Enabled(ctx, record.Level) {
		return nil
	}
	return h.Handler.Handle(ctx, record)
}

func (h closeWireLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return closeWireLog{Handler: h.Handler.WithAttrs(attrs), tracer: h.tracer}
}

func (h closeWireLog) WithGroup(name string) slog.Handler {
	return closeWireLog{Handler: h.Handler.WithGroup(name), tracer: h.tracer}
}

type closeWireStatement struct {
	SQL     string `json:"sql"`
	InputID string `json:"input_id"`
	ReplyID string `json:"reply_id"`
	Rows    int    `json:"rows"`
	Failed  bool   `json:"failed"`
	ReadNS  int64  `json:"read_ns"`
	Counted bool   `json:"counted"`
}

type closeWireTrip struct {
	Connection     string               `json:"connection"`
	Kind           string               `json:"kind"`
	DriverMS       float64              `json:"driver_ms"`
	DriverStartNS  int64                `json:"driver_start_ns"`
	WireKind       string               `json:"wire_kind"`
	BeforeLog      bool                 `json:"before_log"`
	UntracedBefore int                  `json:"untraced_before"`
	Statements     []closeWireStatement `json:"statements"`
}

type closeWireOutput struct {
	epoch          time.Time
	Row            string          `json:"row"`
	Operation      string          `json:"operation"`
	Method         string          `json:"method"`
	Path           string          `json:"path"`
	Status         int64           `json:"status"`
	Code           string          `json:"code,omitempty"`
	ElapsedMS      int64           `json:"elapsed_ms"`
	DBMS           int64           `json:"db_ms"`
	DBCalls        int64           `json:"db_calls"`
	Recorded       int             `json:"recorded"`
	UnscopedEvents int64           `json:"unscoped_events"`
	Trips          []closeWireTrip `json:"trips"`
	Problems       []string        `json:"problems,omitempty"`
}

var (
	closeWireBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	closeWireLineComment  = regexp.MustCompile(`--[^\n]*`)
	closeWireLiteral      = regexp.MustCompile(`(?:\b[eE])?'(?:[^']|'')*'`)
	closeWireParam        = regexp.MustCompile(`\$([0-9]+)`)
	closeWireNumber       = regexp.MustCompile(`\b[0-9]+(?:\.[0-9]+)?\b`)
)

func closeWireNormalized(sql string) string {
	sql = closeWireBlockComment.ReplaceAllString(sql, " ")
	sql = closeWireLineComment.ReplaceAllString(sql, " ")
	sql = closeWireLiteral.ReplaceAllString(sql, "?")
	sql = closeWireParam.ReplaceAllString(sql, "$$?")
	sql = closeWireNumber.ReplaceAllString(sql, "?")
	return strings.Join(strings.Fields(sql), " ")
}

func (e *closeWireEvent) matches(trip storetest.RoundTrip) bool {
	switch e.kind {
	case "query":
		for _, statement := range trip.Statements {
			if statement.SQL != e.sqls[0] {
				return false
			}
		}
		return true
	case "batch":
		if len(trip.Statements) > len(e.sqls) {
			return false
		}
		for index, statement := range trip.Statements {
			if statement.SQL != e.sqls[index] {
				return false
			}
		}
		return true
	default:
		return trip.Kind == storetest.RoundTripSimple && len(trip.Statements) == 1 &&
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(trip.Statements[0].SQL)), "copy")
	}
}

func (p *closeWireProfile) report(t *testing.T) {
	trips := make(map[string][]storetest.RoundTrip)
	starts := make(map[string]int)
	for _, trip := range p.sent.RoundTrips() {
		if trip.Kind == storetest.RoundTripStartup {
			starts[trip.ApplicationName]++
		}
		if len(trip.Statements) != 0 {
			trips[trip.ApplicationName] = append(trips[trip.ApplicationName], trip)
		}
	}
	result := struct {
		Rows     []string           `json:"rows"`
		Requests []*closeWireOutput `json:"requests"`
		Blind    []string           `json:"blind"`
	}{Rows: p.rows, Blind: p.sent.Blind()}
	outputs := make(map[*closeWireRequest]*closeWireOutput)
	for _, request := range p.requests {
		output := &closeWireOutput{Row: request.row, Operation: request.operation, Method: request.method, Path: request.path,
			DBCalls: -1, UnscopedEvents: request.overlap.Load(), epoch: p.tracer.epoch}
		if len(request.lines) == 1 {
			line := request.lines[0]
			output.Status, output.Code, output.ElapsedMS, output.DBMS, output.DBCalls = line.status, line.code, line.elapsedMS, line.dbMS, line.calls
			if output.Operation == "close" {
				output.Operation = "final close"
				if line.code == "CLOSE_REVISION_STALE" {
					output.Operation = "stale close"
				}
			}
		} else {
			output.Problems = append(output.Problems, fmt.Sprintf("matched %d access lines, want one", len(request.lines)))
		}
		result.Requests = append(result.Requests, output)
		outputs[request] = output
	}
	p.tracer.mu.Lock()
	events := slices.Clone(p.tracer.events)
	p.tracer.mu.Unlock()
	for _, event := range events {
		if len(event.sqls) == 0 {
			continue
		}
		remaining := trips[event.conn]
		matched := false
		for index, trip := range remaining {
			if event.matches(trip) {
				trips[event.conn] = remaining[index+1:]
				if output := outputs[event.request]; output != nil {
					if starts[event.conn] != 1 {
						output.Problems = append(output.Problems, fmt.Sprintf("connection %q has %d startup exchanges", event.conn, starts[event.conn]))
					} else {
						output.record(event, trip, index)
					}
				}
				matched = true
				break
			}
			if trip.Kind != storetest.RoundTripSimple {
				break
			}
		}
		if output := outputs[event.request]; output != nil && !matched {
			output.Problems = append(output.Problems, fmt.Sprintf("no wire exchange for %s on %q: %s", event.kind, event.conn, closeWireNormalized(event.sqls[0])))
		}
	}
	p.writeResult(t, result.Rows, result.Requests, result.Blind)
}

func (output *closeWireOutput) record(event *closeWireEvent, trip storetest.RoundTrip, untraced int) {
	ended := time.Duration(event.ended.Load())
	if ended <= event.started {
		output.Problems = append(output.Problems, fmt.Sprintf("incomplete %s on %q: %s", event.kind, event.conn, closeWireNormalized(event.sqls[0])))
		return
	}
	beforeLog := len(event.request.lines) == 1 && ended <= event.request.lines[0].logged
	entry := closeWireTrip{Connection: event.conn, Kind: event.kind, DriverMS: float64(ended-event.started) / float64(time.Millisecond),
		BeforeLog: beforeLog, UntracedBefore: untraced, DriverStartNS: int64(event.started), WireKind: string(trip.Kind)}
	for i, statement := range trip.Statements {
		counted := i == 0
		if event.kind == "batch" {
			counted = event.callers[i]
		}
		counted = counted && event.timed && beforeLog
		sql := closeWireNormalized(statement.SQL)
		if output.Row == "another_spelling,_no_edit/PUT_state" && output.Operation == "create" && counted && strings.HasPrefix(sql, "insert into issues (") {
			continue
		}
		input := statement.WireInput()
		entry.Statements = append(entry.Statements, closeWireStatement{
			SQL: sql, InputID: hex.EncodeToString(input[:]), ReplyID: hex.EncodeToString(statement.ReplySHA256[:]),
			Rows: statement.Rows, Failed: statement.Failed, ReadNS: int64(statement.ReadAt.Sub(output.epoch)), Counted: counted,
		})
		if counted {
			output.Recorded++
		}
	}
	output.Trips = append(output.Trips, entry)
}

func (p *closeWireProfile) writeResult(t *testing.T, rows []string, outputs []*closeWireOutput, blind []string) {
	byRow := make(map[string][]*closeWireOutput)
	for _, output := range outputs {
		if output.DBCalls < 0 || int64(output.Recorded) != output.DBCalls {
			output.Problems = append(output.Problems, fmt.Sprintf("recorded %d statements, db_calls %d", output.Recorded, output.DBCalls))
		}
		byRow[output.Row] = append(byRow[output.Row], output)
	}
	if len(rows) != 80 || len(byRow) != len(rows) {
		t.Errorf("close wire coverage: %d named leaves, %d traced leaves", len(rows), len(byRow))
	}
	for _, row := range rows {
		counts := map[string]int{}
		for _, output := range byRow[row] {
			counts[output.Operation]++
		}
		if counts["create"] != 1 || counts["initial upload"] != 1 || counts["result"] != 2 || counts["final close"] != 1 {
			t.Errorf("close wire coverage for %s: %v", row, counts)
		}
	}
	if len(blind) != 0 {
		t.Errorf("close wire observer missed data: %v", blind)
	}
	encoded, err := json.Marshal(struct {
		Rows     []string           `json:"rows"`
		Requests []*closeWireOutput `json:"requests"`
		Blind    []string           `json:"blind"`
	}{Rows: rows, Requests: outputs, Blind: blind})
	if err != nil {
		t.Fatalf("encode close wire trace: %v", err)
	}
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "close-wire.json"), encoded, 0o644); err != nil {
			t.Fatalf("write close wire trace: %v", err)
		}
	} else {
		t.Logf("close-wire %s", encoded)
	}
	for _, output := range outputs {
		if len(output.Problems) != 0 {
			t.Errorf("close wire %s %s: %s", output.Row, output.Operation, strings.Join(output.Problems, "; "))
		}
	}
}
