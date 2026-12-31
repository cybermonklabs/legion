//go:build testhooks

package issues_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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

const createCostTrees = 8

type createCostStep struct {
	name, method string
	path         func(apitest.ManagedTree) string
}

func createCostIssues(apitest.ManagedTree) string { return "/api/v1/issues" }

var createCostTreeSteps = []createCostStep{
	{"root create", http.MethodPost, createCostIssues},
	{"root status PATCH", http.MethodPatch, func(tree apitest.ManagedTree) string { return "/api/v1/issues/" + tree.Root }},
	{"root role publish", http.MethodPut, func(tree apitest.ManagedTree) string { return "/api/v1/issues/" + tree.Root + "/role-holders" }},
	{"child create", http.MethodPost, createCostIssues},
	{"child status PATCH", http.MethodPatch, func(tree apitest.ManagedTree) string { return "/api/v1/issues/" + tree.Child }},
	{"child claim", http.MethodPut, func(tree apitest.ManagedTree) string {
		return "/api/v2/issues/" + tree.Child + "/role-holder-session-set"
	}},
	{"sibling create", http.MethodPost, createCostIssues},
	{"sibling status PATCH", http.MethodPatch, func(tree apitest.ManagedTree) string { return "/api/v1/issues/" + tree.Sibling }},
	{"other create", http.MethodPost, createCostIssues},
	{"other status PATCH", http.MethodPatch, func(tree apitest.ManagedTree) string { return "/api/v1/issues/" + tree.Other }},
	{"other role publish", http.MethodPut, func(tree apitest.ManagedTree) string { return "/api/v1/issues/" + tree.Other + "/role-holders" }},
}

type createCostArg struct {
	Type string `json:"type"`
	Len  int    `json:"len,omitempty"`
	Null bool   `json:"null,omitempty"`
}

type createCostEvent struct {
	seq     int64
	conn    string
	kind    string
	sqls    []string
	callers []bool
	args    [][]createCostArg
	timing  *accesslog.Timing
	current int64
}

type createCostSpan struct{}

type createCostTracer struct {
	mu       sync.Mutex
	events   []createCostEvent
	names    sync.Map
	pending  sync.Map
	seq      atomic.Int64
	current  atomic.Int64
	inFlight atomic.Int64
}

func (c *createCostTracer) connName(conn *pgx.Conn) string {
	if conn == nil {
		return ""
	}
	if name, ok := c.names.Load(conn); ok {
		return name.(string)
	}
	name := conn.Config().RuntimeParams["application_name"]
	c.names.Store(conn, name)
	return name
}

func (c *createCostTracer) start(ctx context.Context, conn *pgx.Conn, event createCostEvent) context.Context {
	event.conn, event.timing, event.current = c.connName(conn), accesslog.TimingOf(ctx), c.current.Load()
	c.mu.Lock()
	event.seq = c.seq.Add(1)
	c.events = append(c.events, event)
	c.mu.Unlock()
	c.inFlight.Add(1)
	c.pending.Store(event.seq, true)
	return context.WithValue(ctx, createCostSpan{}, event.seq)
}

func (c *createCostTracer) end(ctx context.Context) {
	if seq, ok := ctx.Value(createCostSpan{}).(int64); ok {
		if _, loaded := c.pending.LoadAndDelete(seq); loaded {
			c.inFlight.Add(-1)
		}
	}
}

func (c *createCostTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == store.ClearArguments {
		return ctx
	}
	return c.start(ctx, conn, createCostEvent{
		kind: "query", sqls: []string{data.SQL}, callers: []bool{true}, args: [][]createCostArg{createCostShapes(data.Args)},
	})
}

func (c *createCostTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.end(ctx)
}

func (c *createCostTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	event := createCostEvent{kind: "batch"}
	if data.Batch != nil {
		callers, _ := store.CallersStatements(data.Batch)
		for _, queued := range data.Batch.QueuedQueries {
			event.sqls = append(event.sqls, queued.SQL)
			event.callers = append(event.callers, slices.Contains(callers, queued))
			event.args = append(event.args, createCostShapes(queued.Arguments))
		}
	}
	return c.start(ctx, conn, event)
}

func (c *createCostTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *createCostTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.end(ctx)
}

func (c *createCostTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return c.start(ctx, conn, createCostEvent{
		kind: "copy", sqls: []string{"copy " + data.TableName.Sanitize()}, callers: []bool{true}, args: [][]createCostArg{nil},
	})
}

func (c *createCostTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	c.end(ctx)
}

func (c *createCostTracer) recorded() []createCostEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func createCostShapes(args []any) []createCostArg {
	shapes := make([]createCostArg, 0, len(args))
	for _, arg := range args {
		shapes = append(shapes, createCostShape(arg))
	}
	return shapes
}

func createCostShape(arg any) createCostArg {
	if arg == nil {
		return createCostArg{Type: "nil", Null: true}
	}
	shape := createCostArg{Type: fmt.Sprintf("%T", arg)}
	value := reflect.ValueOf(arg)
	if value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			shape.Null = true
			return shape
		}
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.Slice, reflect.Map:
		shape.Null = value.IsNil()
		shape.Len = value.Len()
	case reflect.String, reflect.Array:
		shape.Len = value.Len()
	}
	return shape
}

type createCostRequest struct {
	id      int64
	method  string
	path    string
	status  int
	bytes   int
	elapsed time.Duration
	tree    int
	step    string
}

type createCostLine struct {
	request   int64
	dbCalls   int64
	dbMS      int64
	elapsedMS int64
	route     string
	seq       int64
}

type createCostRecorder struct {
	serve    http.Handler
	tracer   *createCostTracer
	ids      atomic.Int64
	mu       sync.Mutex
	requests []*createCostRequest
	lines    []createCostLine
}

func (c *createCostRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	request := &createCostRequest{id: c.ids.Add(1), method: r.Method, path: r.URL.Path}
	c.tracer.current.Store(request.id)
	started := time.Now()
	c.serve.ServeHTTP(w, r)
	request.elapsed = time.Since(started)
	c.tracer.current.Store(0)
	if recorded, ok := w.(*httptest.ResponseRecorder); ok {
		request.status, request.bytes = recorded.Code, recorded.Body.Len()
	}
	c.mu.Lock()
	c.requests = append(c.requests, request)
	c.mu.Unlock()
}

func (c *createCostRecorder) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

func (c *createCostRecorder) label(t *testing.T, from, tree int, made apitest.ManagedTree) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	got := c.requests[from:]
	if len(got) != len(createCostTreeSteps) {
		t.Fatalf("tree %d sent %d requests, want the %d of rig.ManagedTree(WholeTree)", tree, len(got), len(createCostTreeSteps))
	}
	for index, step := range createCostTreeSteps {
		request := got[index]
		if request.method != step.method || request.path != step.path(made) {
			t.Fatalf("tree %d request %d is %s %s, want %s %s (%s)", tree, index, request.method, request.path, step.method, step.path(made), step.name)
		}
		request.tree, request.step = tree, step.name
	}
}

type createCostLog struct {
	slog.Handler
	recorder *createCostRecorder
}

func (h createCostLog) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || h.Handler.Enabled(ctx, level)
}

func (h createCostLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == accesslog.Message {
		line := createCostLine{request: h.recorder.tracer.current.Load(), dbCalls: -1, seq: h.recorder.tracer.seq.Load()}
		record.Attrs(func(attr slog.Attr) bool {
			value := attr.Value.Resolve()
			switch {
			case attr.Key == "db_calls" && value.Kind() == slog.KindInt64:
				line.dbCalls = value.Int64()
			case attr.Key == "db_ms" && value.Kind() == slog.KindInt64:
				line.dbMS = value.Int64()
			case attr.Key == "elapsed_ms" && value.Kind() == slog.KindInt64:
				line.elapsedMS = value.Int64()
			case attr.Key == "route":
				line.route = value.String()
			}
			return true
		})
		h.recorder.mu.Lock()
		h.recorder.lines = append(h.recorder.lines, line)
		h.recorder.mu.Unlock()
	}
	if !h.Handler.Enabled(ctx, record.Level) {
		return nil
	}
	return h.Handler.Handle(ctx, record)
}

func (h createCostLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return createCostLog{Handler: h.Handler.WithAttrs(attrs), recorder: h.recorder}
}

func (h createCostLog) WithGroup(name string) slog.Handler {
	return createCostLog{Handler: h.Handler.WithGroup(name), recorder: h.recorder}
}

type createCostStatement struct {
	Event        int64           `json:"event"`
	Trip         int             `json:"trip"`
	Conn         string          `json:"conn"`
	Kind         string          `json:"kind"`
	SQL          string          `json:"sql"`
	RawBytes     int             `json:"raw_bytes"`
	Counted      bool            `json:"counted"`
	StoreAdded   bool            `json:"store_added,omitempty"`
	SameQuery    bool            `json:"same_simple_query,omitempty"`
	Untraced     bool            `json:"untraced,omitempty"`
	OutsideLine  bool            `json:"outside_line,omitempty"`
	AfterLine    bool            `json:"after_line,omitempty"`
	Params       int             `json:"params,omitempty"`
	ArgsDigest   string          `json:"args_digest,omitempty"`
	Args         []createCostArg `json:"args,omitempty"`
	WireArgBytes int             `json:"wire_arg_bytes"`
	Rows         int             `json:"rows"`
	ResultBytes  int             `json:"result_bytes"`
	Failed       bool            `json:"failed,omitempty"`
	Code         string          `json:"code,omitempty"`
}

type createCostOutput struct {
	Profile    string                `json:"profile"`
	Project    string                `json:"project"`
	Tree       int                   `json:"tree"`
	Step       string                `json:"step"`
	Request    int64                 `json:"request"`
	Method     string                `json:"method"`
	Path       string                `json:"path"`
	Route      string                `json:"route"`
	Status     int                   `json:"status"`
	Bytes      int                   `json:"bytes"`
	ElapsedMS  float64               `json:"elapsed_ms"`
	LineDBMS   int64                 `json:"line_db_ms"`
	DBCalls    int64                 `json:"db_calls"`
	Recorded   int                   `json:"recorded"`
	Wire       int                   `json:"wire_statements"`
	Trips      int                   `json:"round_trips"`
	Statements []createCostStatement `json:"statements"`
	Problems   []string              `json:"problems,omitempty"`
}

type createCostSummary struct {
	Profile           string   `json:"profile"`
	Project           string   `json:"project"`
	Requests          int      `json:"requests"`
	Quiet             bool     `json:"quiet"`
	Events            int      `json:"events"`
	BackgroundEvents  int      `json:"background_events"`
	UnmatchedEvents   int      `json:"unmatched_events"`
	TrailingUntraced  int      `json:"trailing_untraced_trips"`
	Connections       int      `json:"connections"`
	SharedNames       []string `json:"shared_connection_names,omitempty"`
	Blind             []string `json:"blind,omitempty"`
	WireStatements    int      `json:"wire_statements"`
	WireRoundTrips    int      `json:"wire_round_trips"`
	UnlabeledRequests int      `json:"unlabeled_requests"`
}

var (
	createCostBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	createCostLineComment  = regexp.MustCompile(`--[^\n]*`)
	createCostLiteral      = regexp.MustCompile(`(?:\b[eE])?'(?:[^']|'')*'`)
	createCostParam        = regexp.MustCompile(`\$[0-9]+`)
	createCostNumber       = regexp.MustCompile(`\b[0-9]+(?:\.[0-9]+)?\b`)
	createCostSpace        = regexp.MustCompile(`\s+`)
	createCostPlaceholder  = regexp.MustCompile(`\$([0-9]+)`)
	createCostFile         sync.Mutex
)

func createCostNormalized(sql string) string {
	sql = createCostBlockComment.ReplaceAllString(sql, " ")
	sql = createCostLineComment.ReplaceAllString(sql, " ")
	sql = createCostLiteral.ReplaceAllString(sql, "?")
	sql = createCostParam.ReplaceAllString(sql, "$?")
	sql = createCostNumber.ReplaceAllString(sql, "?")
	return strings.TrimSpace(createCostSpace.ReplaceAllString(sql, " "))
}

func createCostDigest(statement storetest.SentStatement) (string, int) {
	params := 0
	for _, match := range createCostPlaceholder.FindAllStringSubmatch(statement.SQL, -1) {
		if number, err := strconv.Atoi(match[1]); err == nil {
			params = max(params, number)
		}
	}
	if params == 0 {
		return "", 0
	}
	hash := sha256.New()
	for index := range params {
		value, ok := statement.Text(index)
		if !ok {
			_, _ = hash.Write([]byte("\x00null\x00"))
			continue
		}
		_, _ = fmt.Fprintf(hash, "%d:%s", len(value), value)
	}
	return hex.EncodeToString(hash.Sum(nil))[:12], params
}

func createCostMatches(event createCostEvent, trip storetest.RoundTrip) bool {
	switch event.kind {
	case "query":
		for _, statement := range trip.Statements {
			if statement.SQL != event.sqls[0] {
				return false
			}
		}
		return true
	case "batch":
		if len(trip.Statements) > len(event.sqls) {
			return false
		}
		for index, statement := range trip.Statements {
			if statement.SQL != event.sqls[index] {
				return false
			}
		}
		return true
	default:
		return trip.Kind == storetest.RoundTripSimple && len(trip.Statements) == 1 &&
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(trip.Statements[0].SQL)), "copy")
	}
}

type createCostPair struct {
	event    createCostEvent
	trip     *storetest.RoundTrip
	untraced []storetest.RoundTrip
}

func createCostAlign(trips []storetest.RoundTrip, events []createCostEvent) (pairs []createCostPair, unmatched []createCostEvent, trailing int, shared []string) {
	byConn := map[string][]storetest.RoundTrip{}
	for _, trip := range trips {
		if len(trip.Statements) == 0 || slices.ContainsFunc(trip.Statements, func(s storetest.SentStatement) bool { return strings.Contains(s.SQL, "insert into issues (") }) {
			continue
		}
		byConn[trip.ApplicationName] = append(byConn[trip.ApplicationName], trip)
	}
	eventsByConn := map[string][]createCostEvent{}
	for _, event := range events {
		eventsByConn[event.conn] = append(eventsByConn[event.conn], event)
	}
	starts := map[string]int{}
	for _, trip := range trips {
		if trip.Kind == storetest.RoundTripStartup {
			starts[trip.ApplicationName]++
		}
	}
	for name, count := range starts {
		if count > 1 {
			shared = append(shared, name)
		}
	}
	slices.Sort(shared)
	for name, connEvents := range eventsByConn {
		connTrips := byConn[name]
		next := 0
		for _, event := range connEvents {
			if event.kind == "batch" && len(event.sqls) == 0 {
				pairs = append(pairs, createCostPair{event: event})
				continue
			}
			scan := next
			var skipped []storetest.RoundTrip
			matched := -1
			for scan < len(connTrips) {
				if createCostMatches(event, connTrips[scan]) {
					matched = scan
					break
				}
				if connTrips[scan].Kind != storetest.RoundTripSimple {
					break
				}
				skipped = append(skipped, connTrips[scan])
				scan++
			}
			if matched < 0 {
				unmatched = append(unmatched, event)
				continue
			}
			pairs = append(pairs, createCostPair{event: event, trip: &connTrips[matched], untraced: skipped})
			next = matched + 1
		}
		trailing += len(connTrips) - next
	}
	for name, connTrips := range byConn {
		if _, traced := eventsByConn[name]; !traced {
			trailing += len(connTrips)
		}
	}
	slices.SortFunc(pairs, func(a, b createCostPair) int { return int(a.event.seq - b.event.seq) })
	return pairs, unmatched, trailing, shared
}

func createCostWire(statement storetest.SentStatement) createCostStatement {
	digest, params := createCostDigest(statement)
	return createCostStatement{
		SQL: createCostNormalized(statement.SQL), RawBytes: len(statement.SQL), Params: params, ArgsDigest: digest,
		WireArgBytes: statement.ArgumentBytes(), Rows: statement.Rows, ResultBytes: statement.ResultBytes,
		Failed: statement.Failed, Code: statement.Code,
	}
}

type createCostProject struct {
	name     string
	sent     *storetest.SentStatements
	tracer   *createCostTracer
	recorder *createCostRecorder
}

func (p *createCostProject) quiet() bool {
	deadline := time.Now().Add(5 * time.Second)
	last, since := -1, time.Now()
	for time.Now().Before(deadline) {
		seen := p.sent.StatementCount() + p.sent.RoundTripCount() + int(p.tracer.seq.Load())
		if seen != last || p.tracer.inFlight.Load() != 0 {
			last, since = seen, time.Now()
		} else if time.Since(since) >= 100*time.Millisecond {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func (p *createCostProject) report(t *testing.T) {
	t.Helper()
	quiet := p.quiet()
	trips, events := p.sent.RoundTrips(), p.tracer.recorded()
	pairs, unmatched, trailing, shared := createCostAlign(trips, events)
	p.recorder.mu.Lock()
	requests, lines := slices.Clone(p.recorder.requests), slices.Clone(p.recorder.lines)
	p.recorder.mu.Unlock()
	owners := map[*accesslog.Timing]int64{}
	for _, event := range events {
		if event.timing != nil && event.current != 0 {
			if _, known := owners[event.timing]; !known {
				owners[event.timing] = event.current
			}
		}
	}
	lineOf := map[int64][]createCostLine{}
	for _, line := range lines {
		lineOf[line.request] = append(lineOf[line.request], line)
	}
	outputs := map[int64]*createCostOutput{}
	unlabeled := 0
	for _, request := range requests {
		if request.step == "" {
			unlabeled++
			continue
		}
		output := &createCostOutput{
			Profile: "create-cost", Project: p.name, Tree: request.tree, Step: request.step, Request: request.id,
			Method: request.method, Path: request.path, Status: request.status, Bytes: request.bytes,
			ElapsedMS: float64(request.elapsed.Microseconds()) / 1000, DBCalls: -1, Statements: []createCostStatement{},
		}
		if got := lineOf[request.id]; len(got) == 1 {
			output.DBCalls, output.Route, output.LineDBMS = got[0].dbCalls, got[0].route, got[0].dbMS
		} else {
			output.Problems = append(output.Problems, fmt.Sprintf("the request wrote %d access-log lines, want 1", len(got)))
		}
		outputs[request.id] = output
	}
	background := 0
	tripIndex := map[int64]int{}
	for _, pair := range pairs {
		event := pair.event
		owner, timed := int64(0), false
		switch {
		case event.timing != nil:
			owner, timed = owners[event.timing], true
		case event.current != 0:
			owner = event.current
		}
		output := outputs[owner]
		if output == nil {
			background++
			continue
		}
		afterLine := false
		if got := lineOf[owner]; timed && len(got) == 1 && event.seq > got[0].seq {
			afterLine = true
		}
		for _, trip := range pair.untraced {
			for _, statement := range trip.Statements {
				wire := createCostWire(statement)
				wire.Event, wire.Trip, wire.Conn, wire.Kind, wire.Untraced = event.seq, tripIndex[owner], trip.ApplicationName, "untraced", true
				output.Statements = append(output.Statements, wire)
				output.Wire++
			}
			tripIndex[owner]++
			output.Trips++
		}
		if pair.trip == nil {
			continue
		}
		for index, statement := range pair.trip.Statements {
			wire := createCostWire(statement)
			wire.Event, wire.Trip, wire.Conn, wire.Kind = event.seq, tripIndex[owner], pair.trip.ApplicationName, event.kind
			wire.OutsideLine, wire.AfterLine = !timed, afterLine
			if index < len(event.args) {
				wire.Args = event.args[index]
			}
			switch event.kind {
			case "batch":
				wire.StoreAdded = index < len(event.callers) && !event.callers[index]
				wire.Counted = timed && !afterLine && !wire.StoreAdded
			default:
				wire.SameQuery = index > 0
				wire.Counted = timed && !afterLine && index == 0
				if index > 0 {
					wire.Args = nil
				}
			}
			if wire.Counted {
				output.Recorded++
			}
			output.Statements = append(output.Statements, wire)
			output.Wire++
		}
		tripIndex[owner]++
		output.Trips++
	}
	for _, event := range unmatched {
		owner := event.current
		if event.timing != nil {
			owner = owners[event.timing]
		}
		if output := outputs[owner]; output != nil {
			output.Problems = append(output.Problems, fmt.Sprintf("event %d (%s on %q, %s) has no round trip on the wire", event.seq, event.kind, event.conn, createCostNormalized(strings.Join(event.sqls, "; "))))
		}
	}
	blind := p.sent.Blind()
	summary := createCostSummary{
		Profile: "create-cost-summary", Project: p.name, Requests: len(outputs), Quiet: quiet, Events: len(events),
		BackgroundEvents: background, UnmatchedEvents: len(unmatched), TrailingUntraced: trailing, Connections: len(p.tracer.connNames()),
		SharedNames: shared, Blind: blind, WireStatements: p.sent.StatementCount(), WireRoundTrips: len(trips), UnlabeledRequests: unlabeled,
	}
	var written []string
	for _, request := range requests {
		output := outputs[request.id]
		if output == nil {
			continue
		}
		if output.DBCalls >= 0 && int64(output.Recorded) != output.DBCalls {
			output.Problems = append(output.Problems, fmt.Sprintf("recorded %d statements, db_calls %d", output.Recorded, output.DBCalls))
		}
		encoded, err := json.Marshal(output)
		if err != nil {
			t.Fatalf("encode the profile of request %d: %v", request.id, err)
		}
		t.Logf("create-cost %s", encoded)
		written = append(written, string(encoded))
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("encode the profile's summary: %v", err)
	}
	t.Logf("create-cost %s", encoded)
	written = append(written, string(encoded))
	createCostWrite(t, written)
	for _, request := range requests {
		if output := outputs[request.id]; output != nil && len(output.Problems) > 0 {
			t.Errorf("tree %d %s (request %d): %s", output.Tree, output.Step, output.Request, strings.Join(output.Problems, "; "))
		}
	}
	if len(blind) > 0 {
		t.Errorf("the wire recorder missed data: %v", blind)
	}
	if len(outputs) != createCostTrees*len(createCostTreeSteps) {
		t.Errorf("profiled %d requests, want %d", len(outputs), createCostTrees*len(createCostTreeSteps))
	}
}

func (c *createCostTracer) connNames() []string {
	var names []string
	c.names.Range(func(_, name any) bool {
		names = append(names, name.(string))
		return true
	})
	return names
}

func createCostWrite(t *testing.T, lines []string) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return
	}
	createCostFile.Lock()
	defer createCostFile.Unlock()
	file, err := os.OpenFile(filepath.Join(dir, "create-cost.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open create-cost.jsonl: %v", err)
	}
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		_ = file.Close()
		t.Fatalf("write create-cost.jsonl: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close create-cost.jsonl: %v", err)
	}
}

// TestCreateCostProfile records, through the real server and a wire recorder on its store
// (storetest.SentStore), every statement that each request of rig.ManagedTree(WholeTree) sends,
// for createCostTrees trees in each project of the takes-work case: each issue create, status
// PATCH, role publish and claim. It writes one JSON line per request ("create-cost {...}") with
// each statement's normalized text, argument shapes and arguments digest, and the request's db_calls
// from its access-log line, and fails a request whose counted statements differ from that db_calls.
func TestCreateCostProfile(t *testing.T) {
	t.Parallel()
	projects := append(slices.Clone(testserver.ManagementProjects), testserver.ManagementProject{
		Name: "a project the parent-status rule does not list, with issue-create enforcement on", Serving: testserver.TestServerOptions{IssueCreateScope: true},
	})
	for _, project := range projects {
		t.Run(project.Name, func(t *testing.T) {
			t.Parallel()
			profileCreateCost(t, project)
		})
	}
}

func profileCreateCost(t *testing.T, project testserver.ManagementProject) {
	t.Helper()
	sent, tracer := &storetest.SentStatements{}, &createCostTracer{}
	var connections atomic.Int64
	recorded := storetest.SentStore(t, storetest.Open(t), sent, func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, tracer)
		before := config.BeforeConnect
		config.BeforeConnect = func(ctx context.Context, connConfig *pgx.ConnConfig) error {
			if before != nil {
				if err := before(ctx, connConfig); err != nil {
					return err
				}
			}
			connConfig.RuntimeParams["application_name"] += " #" + strconv.FormatInt(connections.Add(1), 10)
			return nil
		}
	})
	recorder := &createCostRecorder{tracer: tracer}
	serving := project.Serving
	serving.Store = recorded
	serving.LeavesOwedSettlements = true
	serving.Logger = slog.New(createCostLog{Handler: apitest.TestServerLogger(t).Handler(), recorder: recorder})
	rig := testserver.ProvenSessionsRigOn(t, serving)
	recorder.serve = rig.Handler
	rig.Handler = recorder
	for tree := 1; tree <= createCostTrees; tree++ {
		from := recorder.count()
		made := rig.ManagedTree(t, apitest.WholeTree)
		recorder.label(t, from, tree, made)
	}
	(&createCostProject{name: project.Name, sent: sent, tracer: tracer, recorder: recorder}).report(t)
}
