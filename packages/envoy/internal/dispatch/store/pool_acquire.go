package store

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/metrics"
)

// PoolAcquireMetric is the histogram of every wait for a connection of a Dispatch pool, by the name
// the pool's connection gauges carry (Pool.Stats, and registry for the process registry's pool).
const PoolAcquireMetric = "envoy_dispatch_db_pool_acquire_seconds"

// WithAcquireWaits registers PoolAcquireMetric in registry and observes in it each acquire from the
// store's pools, those opened later and one opened from Pool.ConfigNamed included.
func WithAcquireWaits(registry *metrics.Registry) OpenOption {
	waits := registry.NewHistogram(PoolAcquireMetric,
		"Time a caller waited for a connection of each Postgres pool, from the start of its acquire to the connection or the error, by pool. A new connection's dial counts.",
		metrics.LimitBuckets)
	return func(options *openOptions) { options.acquireWaits = waits }
}

var poolLabels = map[string]string{
	requestPoolName:                           "request-role",
	poolTable[sharedPool].Name:                "requests",
	poolTable[documentChecksPool].Name:        "document-checks",
	poolTable[roomAppendsPool].Name:           "room-appends",
	listenerPoolName:                          "listen",
	poolTable[leasesPool].Name:                "leases",
	poolTable[horizonPool].Name:               "horizon",
	poolTable[eventWakesPool].Name:            "event-wakes",
	poolTable[relayPool].Name:                 "relay",
	poolTable[textTreesPool].Name:             "text-trees",
	poolTable[indexBuildsPool].Name:           "index-builds",
	poolTable[githubGraphQLBulkPool].Name:     "github-graphql-bulk",
	poolTable[githubGraphQLTargetedPool].Name: "github-graphql-targeted",
}

type poolTracing struct {
	base  pgx.QueryTracer
	waits *metrics.Histogram
}

func (t poolTracing) named(pool string) pgx.QueryTracer {
	timer := requestTimer{}
	if t.waits != nil {
		label, renamed := poolLabels[pool]
		if !renamed {
			label = pool
		}
		timer.waits = t.waits.Series([2]string{"pool", label})
		t.waits.Declare([2]string{"pool", label})
	}
	return RecordingTracer(multitracer.New(withFailedPreparationCleanup(withArgumentRelease(withRequestTime(t.base, timer))), searchWriteStamps{}))
}

type statementRecorder struct{}

var recorded struct {
	once sync.Once
	mu   sync.Mutex
	file *os.File
	seen sync.Map
}

// recordedSettings holds, for each connection, the set lines it sent: those of its open transaction (set local,
// set_config) and those of its session (set without local), so that each statement is written with the settings it ran under.
var recordedSettings struct {
	mu          sync.Mutex
	transaction map[*pgx.Conn][]string
	session     map[*pgx.Conn][]string
}

func recorderArgs(args []any) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		var text string
		if v := reflect.ValueOf(arg); arg == nil || (v.Kind() == reflect.Pointer && v.IsNil()) {
			out = append(out, "NULL")
			continue
		}
		switch value := arg.(type) {
		case json.RawMessage:
			text = string(value)
		case []byte:
			text = string(value)
		case fmt.Stringer:
			text = value.String()
		default:
			text = fmt.Sprintf("%v", value)
		}
		if len(text) > 20000 {
			text = text[:20000] + "..."
		}
		out = append(out, text)
	}
	return out
}

// recorderSettings notes a set line or the end of a transaction, and returns the settings in force before this statement.
func recorderSettings(conn *pgx.Conn, sql string, args []any) (transaction, session []string) {
	if conn == nil {
		return nil, nil
	}
	word := strings.ToLower(strings.TrimSpace(sql))
	recordedSettings.mu.Lock()
	defer recordedSettings.mu.Unlock()
	if recordedSettings.transaction == nil {
		recordedSettings.transaction = map[*pgx.Conn][]string{}
		recordedSettings.session = map[*pgx.Conn][]string{}
	}
	transaction = slices.Clone(recordedSettings.transaction[conn])
	session = slices.Clone(recordedSettings.session[conn])
	line := strings.TrimSpace(sql)
	if len(args) > 0 {
		line += " -- args: " + strings.Join(recorderArgs(args), " | ")
	}
	switch {
	case strings.HasPrefix(word, "begin"), strings.HasPrefix(word, "start transaction"), strings.HasPrefix(word, "commit"),
		strings.HasPrefix(word, "rollback"), strings.HasPrefix(word, "end"):
		delete(recordedSettings.transaction, conn)
	case strings.HasPrefix(word, "discard all"), strings.HasPrefix(word, "reset all"):
		delete(recordedSettings.transaction, conn)
		delete(recordedSettings.session, conn)
	case strings.HasPrefix(word, "set local "), strings.Contains(word, "set_config("):
		recordedSettings.transaction[conn] = append(slices.Clone(transaction), line)
	case strings.HasPrefix(word, "set "):
		recordedSettings.session[conn] = append(slices.Clone(session), line)
	}
	return transaction, session
}

func recorderFile() *os.File {
	recorded.once.Do(func() {
		dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if dir == "" {
			return
		}
		file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("statements-%d.jsonl", os.Getpid())), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err == nil {
			recorded.file = file
		}
	})
	return recorded.file
}

const recorderModule = "github.com/sjawhar/envoy/"

var recorderSendingFiles = []string{
	"decorator.go", "owner_rules.go", "pool.go", "pool_one_trip.go", "read_snapshot.go", "request_pool.go", "request_statements.go", "request_statements_testhooks.go", "tx.go", "viewer.go",
	"writebatch.go",
}

func recorderPlaces() (place, origin string) {
	var callers [96]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers[:])])
	for {
		frame, more := frames.Next()
		file := path.Base(frame.File)
		function := frame.Function
		mine := strings.HasPrefix(function, recorderModule+"internal/dispatch/store.") && file == "pool_acquire.go"
		library := strings.HasPrefix(function, "github.com/jackc/")
		inStore := strings.HasPrefix(function, recorderModule+"internal/dispatch/store.") || strings.HasPrefix(function, recorderModule+"internal/dispatch/store/storetest.") ||
			strings.HasPrefix(function, recorderModule+"internal/dispatch/asof.")
		if !mine && !library {
			formatted := fmt.Sprintf("%s (%s:%d)", strings.TrimPrefix(function, recorderModule), file, frame.Line)
			testOnly := strings.HasSuffix(file, "_test.go") || strings.HasPrefix(function, recorderModule+"internal/dispatch/store/storetest")
			method := function[strings.LastIndexByte(function, '.')+1:]
			if place == "" && !(inStore && slices.Contains(recorderSendingFiles, file)) && (!testOnly || !slices.Contains([]string{"Exec", "Query", "QueryRow", "SendBatch"}, method)) {
				place = formatted
			}
			helper := inStore || strings.HasPrefix(function, recorderModule+"internal/dispatch/api/apitest")
			if origin == "" && !helper {
				origin = formatted
			}
		}
		if (place != "" && origin != "") || !more {
			return place, origin
		}
	}
}

func recordStatement(ctx context.Context, conn *pgx.Conn, sql string, args []any, batch bool) {
	transaction, session := recorderSettings(conn, sql, args)
	file := recorderFile()
	if file == nil {
		return
	}
	pool := "owner"
	startup := map[string]string{}
	searchPath := ""
	if conn != nil {
		if role := conn.Config().RuntimeParams["role"]; role != "" {
			pool = "request:" + role
		}
		for name, value := range conn.Config().RuntimeParams {
			startup[name] = value
		}
		searchPath = conn.PgConn().ParameterStatus("search_path")
	}
	route := ""
	if declared, _ := ctx.Value(ownerRulesKey{}).(*declaredRules); declared != nil {
		route = declared.route
	}
	place, origin := recorderPlaces()
	settings := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}
		return r
	}, strings.Join(transaction, "\n")+"\x00"+strings.Join(session, "\n"))
	sum := sha1.Sum([]byte(pool + "\x00" + route + "\x00" + place + "\x00" + origin + "\x00" + sql + "\x00" + settings))
	if _, held := recorded.seen.LoadOrStore(hex.EncodeToString(sum[:]), true); held {
		return
	}
	line, err := json.Marshal(map[string]any{
		"sql": sql, "pool": pool, "route": route, "place": place, "origin": origin, "batch": batch, "target": os.Getenv("TEST_TARGET"),
		"args": recorderArgs(args), "set_local": transaction, "set_session": session, "runtime": startup, "search_path": searchPath,
	})
	if err != nil {
		return
	}
	recorded.mu.Lock()
	defer recorded.mu.Unlock()
	_, _ = file.Write(append(line, '\n'))
}

func (statementRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	recordStatement(ctx, conn, data.SQL, data.Args, false)
	return ctx
}

func (statementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (statementRecorder) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, query := range data.Batch.QueuedQueries {
			recordStatement(ctx, conn, query.SQL, query.Arguments, true)
		}
	}
	return ctx
}

func (statementRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (statementRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func holdsRecorder(tracer pgx.QueryTracer) bool {
	switch t := tracer.(type) {
	case statementRecorder:
		return true
	case *multitracer.Tracer:
		return slices.ContainsFunc(t.QueryTracers, holdsRecorder)
	}
	return false
}

// RecordingTracer is tracer with the scratch statement recorder beside it, where a test process has an outputs directory.
func RecordingTracer(tracer pgx.QueryTracer) pgx.QueryTracer {
	if os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR") == "" || holdsRecorder(tracer) {
		return tracer
	}
	if tracer == nil {
		return statementRecorder{}
	}
	return multitracer.New(tracer, statementRecorder{})
}
