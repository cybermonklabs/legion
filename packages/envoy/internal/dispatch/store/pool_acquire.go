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

func recordStatement(ctx context.Context, conn *pgx.Conn, sql string, batch bool) {
	file := recorderFile()
	if file == nil {
		return
	}
	pool := "owner"
	if conn != nil {
		if role := conn.Config().RuntimeParams["role"]; role != "" {
			pool = "request:" + role
		}
	}
	route := ""
	if declared, _ := ctx.Value(ownerRulesKey{}).(*declaredRules); declared != nil {
		route = declared.route
	}
	place, origin := recorderPlaces()
	sum := sha1.Sum([]byte(pool + "\x00" + route + "\x00" + place + "\x00" + origin + "\x00" + sql))
	if _, held := recorded.seen.LoadOrStore(hex.EncodeToString(sum[:]), true); held {
		return
	}
	line, err := json.Marshal(map[string]any{"sql": sql, "pool": pool, "route": route, "place": place, "origin": origin, "batch": batch, "target": os.Getenv("TEST_TARGET")})
	if err != nil {
		return
	}
	recorded.mu.Lock()
	defer recorded.mu.Unlock()
	_, _ = file.Write(append(line, '\n'))
}

func (statementRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	recordStatement(ctx, conn, data.SQL, false)
	return ctx
}

func (statementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (statementRecorder) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, query := range data.Batch.QueuedQueries {
			recordStatement(ctx, conn, query.SQL, true)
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
