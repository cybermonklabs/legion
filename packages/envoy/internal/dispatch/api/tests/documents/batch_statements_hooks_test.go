//go:build !race && testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type statementKey struct{}

type statementRun struct{}

type loggedStatement struct {
	trip        int
	kind        string
	own         bool
	at          time.Duration
	took        time.Duration
	rows        int64
	sql, frames string
}

type runningStatement struct {
	loggedStatement
	began time.Time
	last  *time.Time
}

// statementLog writes down each statement of the request that carries statementRun, with the product's functions that sent it.
type statementLog struct {
	mu    sync.Mutex
	on    bool
	start time.Time
	trips int
	list  []loggedStatement
}

func senders() string {
	var counters [96]uintptr
	frames := runtime.CallersFrames(counters[:runtime.Callers(3, counters[:])])
	var names []string
	for {
		frame, more := frames.Next()
		_, file, product := strings.Cut(frame.File, "/internal/dispatch/")
		if product && !strings.HasSuffix(file, "_test.go") && !strings.Contains(file, "apitest/") && !strings.Contains(file, "storetest/") {
			name := frame.Function[strings.LastIndex(frame.Function, "/")+1:]
			names = append(names, fmt.Sprintf("%s:%d %s", file, frame.Line, name))
		}
		if !more || len(names) == 7 {
			return strings.Join(names, " < ")
		}
	}
}

func (l *statementLog) starts(ctx context.Context, kind, sql string) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.on {
		return ctx
	}
	l.trips++
	now := time.Now()
	return context.WithValue(ctx, statementKey{}, runningStatement{began: now, last: &now, loggedStatement: loggedStatement{
		trip: l.trips, kind: kind, own: ctx.Value(statementRun{}) != nil, at: now.Sub(l.start), sql: sql, frames: senders(),
	}})
}

func (l *statementLog) ends(ctx context.Context, sql string, rows int64) {
	running, ok := ctx.Value(statementKey{}).(runningStatement)
	if !ok {
		return
	}
	now := time.Now()
	ended := running.loggedStatement
	ended.took, ended.rows = now.Sub(*running.last), rows
	if sql != "" {
		ended.sql = sql
	}
	*running.last = now
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, ended)
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return l.starts(ctx, "query", data.SQL)
}

func (l *statementLog) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	l.ends(ctx, "", data.CommandTag.RowsAffected())
}

func (l *statementLog) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return l.starts(ctx, "batch", "")
}

func (l *statementLog) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	l.ends(ctx, data.SQL, data.CommandTag.RowsAffected())
}

func (l *statementLog) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	l.ends(ctx, "(end of the batch)", 0)
}

func (l *statementLog) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return l.starts(ctx, "prepare", data.SQL)
}

func (l *statementLog) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	if !data.AlreadyPrepared {
		l.ends(ctx, "", 0)
	}
}

//nolint:paralleltest // it logs the statements of the whole process.
func TestTheStatementsOfOneReplacement(t *testing.T) {
	path := os.Getenv("REPLAY_INPUT")
	if path == "" || os.Getenv("REPLAY_STATEMENTS") == "" {
		t.Skip("REPLAY_STATEMENTS asks for no list")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var input replayInput
	if err := json.Unmarshal(encoded, &input); err != nil {
		t.Fatal(err)
	}
	database := storetest.OpenFilled(t, replayShape(t, input, false))
	logged := &apitest.LogBuffer{}
	defer accesslog.SetOutput(logged)()
	log := &statementLog{}
	server := newReplayServer(t, database, log, logged)
	document := server.replayed(t, input)
	ops := server.replayOps(t, input, document, replayCase{replaces: -1})
	written := 0
	for _, op := range ops[len(ops)/2:] {
		if written == 4 {
			break
		}
		if err := server.documents.Evict(context.Background(), document.id); err != nil {
			t.Fatal(err)
		}
		token := apitest.UploadBase(t, server.handler, document.id)["document"]
		if err := server.documents.Evict(context.Background(), document.id); err != nil {
			t.Fatal(err)
		}
		request := replayRequest(t, context.WithValue(context.Background(), statementRun{}, true), document, map[string]any{
			"actor": apitest.SessionActor(), "ops": []map[string]any{op}, "precondition": map[string]any{"document": token}, "summary": "One change in one version",
		}, uuid.NewString())
		log.mu.Lock()
		log.on, log.start, log.trips, log.list = true, time.Now(), 0, nil
		log.mu.Unlock()
		start, response := time.Now(), httptest.NewRecorder()
		server.handler.ServeHTTP(response, request)
		took := time.Since(start)
		log.mu.Lock()
		log.on = false
		list := slices.Clone(log.list)
		log.mu.Unlock()
		if response.Code != http.StatusOK {
			fmt.Printf("NOT WRITTEN commit=%s status=%d\n", os.Getenv("REPLAY_COMMIT"), response.Code)
			continue
		}
		written++
		slices.SortStableFunc(list, func(a, b loggedStatement) int { return a.trip - b.trip })
		fmt.Printf("ONE commit=%s edit=%d request=%.3f statements=%d lock=%q\n", os.Getenv("REPLAY_COMMIT"), written, took.Seconds(), len(list), store.IssueOwner(document.issue).LockKey())
		for _, statement := range list {
			encoded, err := json.Marshal(map[string]any{
				"commit": os.Getenv("REPLAY_COMMIT"), "edit": written, "trip": statement.trip, "kind": statement.kind, "own": statement.own,
				"at": statement.at.Seconds() * 1000, "took": statement.took.Seconds() * 1000, "rows": statement.rows,
				"sql": strings.Join(strings.Fields(statement.sql), " "), "frames": statement.frames,
			})
			if err != nil {
				t.Fatal(err)
			}
			fmt.Printf("STATEMENT %s\n", encoded)
		}
	}
	if written < 2 {
		t.Fatalf("%d edits were written, want 2 at least", written)
	}
}
