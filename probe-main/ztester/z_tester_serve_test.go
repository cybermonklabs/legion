//go:build testhooks

package ztester_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var zMeaningScan, zKeywordScan = core.ZTesterScans()

type zSeen struct {
	mu      sync.Mutex
	count   int
	long    int
	elapsed int64
}

// Write reads the request lines that the server writes: one JSON object, or key=value, on each line.
func (z *zSeen) Write(lines []byte) (int, error) {
	for line := range strings.Lines(string(lines)) {
		if strings.Contains(line, `"level":"ERROR"`) {
			fmt.Print("SERVER " + line)
		}
		var request struct {
			Elapsed *int64 `json:"elapsed_ms"`
			Status  *int   `json:"status"`
		}
		if json.Unmarshal([]byte(line), &request) != nil || request.Elapsed == nil || request.Status == nil {
			continue
		}
		z.mu.Lock()
		z.count, z.elapsed = z.count+1, *request.Elapsed
		if *request.Elapsed >= 9_900 {
			z.long++
		}
		z.mu.Unlock()
	}
	return len(lines), nil
}

type zSent struct {
	PID uint32  `json:"pid"`
	MS  float64 `json:"ms"`
	SQL string  `json:"sql"`
	at  time.Time
}

// zKept is a statement of the server, and what its connection was told of its viewer and its role before it.
type zKept struct {
	sql    string
	args   []any
	before []zKept
}

// zPlanner is a statement by which the server sets, or puts back, what the planner of its transaction does.
// It is kept in its order with the viewer and the role, so that a statement run again has the same settings.
var zPlanner = regexp.MustCompile(`^(set local |select set_config\(')(enable_|work_mem|hash_mem|max_parallel|parallel_|min_parallel|plan_cache_mode|jit|random_page_cost|join_collapse|from_collapse|hnsw)`)

// zSnapshot is how a second connection of a search takes the snapshot of the first, which is gone when a statement runs again.
var zSnapshot = regexp.MustCompile(`(?i)\s*set transaction snapshot '[^']*'\s*;?`)

// keepRanked keeps the last ranking by words of each kind, with the viewer, the role and the settings that it runs under.
func (z *zTrace) keepRanked(conn *pgx.Conn, kind string, settings []string, one *pgx.QueuedQuery) {
	z.mu.Lock()
	defer z.mu.Unlock()
	before := slices.Clone(z.viewers[conn.PgConn().PID()])
	for _, setting := range settings {
		before = append(before, zKept{sql: setting})
	}
	if z.ranked == nil {
		z.ranked, z.named = map[string]zKept{}, map[string]zKept{}
	}
	z.ranked[kind] = zKept{one.SQL, one.Arguments, before}
}

// keepAs holds the last ranking of a kind under a name of its own, and says how many settings it runs under.
func (z *zTrace) keepAs(kind, name string) (int, bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	kept, ok := z.ranked[kind]
	delete(z.ranked, kind)
	if ok {
		z.named[name] = kept
	}
	return len(kept.before), ok
}

// explainNamed explains a held ranking once, on a connection that ends after it, so that its counts of blocks are told.
func (z *zTrace) explainNamed(ctx context.Context, database *store.Store, name string) (json.RawMessage, error) {
	z.mu.Lock()
	kept, ok := z.named[name]
	z.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("no ranking is held as %q", name)
	}
	return z.explained(ctx, database, kept, "explain (analyze, buffers, settings, timing off, format json) ")
}

// explained runs a held statement once under EXPLAIN, on a connection that ends after it.
func (z *zTrace) explained(ctx context.Context, database *store.Store, kept zKept, explain string) (json.RawMessage, error) {
	plans, err := z.explainedTimes(ctx, database, kept, explain, 1)
	if err != nil {
		return nil, err
	}
	return plans[0], nil
}

// explainedTimes runs it several times, one after another on one connection: what a new connection has to read of the
// catalog first is then in the first plan alone.
func (z *zTrace) explainedTimes(ctx context.Context, database *store.Store, kept zKept, explain string, times int) ([]json.RawMessage, error) {
	config := database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := kept.zAs(ctx, tx); err != nil {
		return nil, err
	}
	text, args, plans := kept.sql, kept.args, []json.RawMessage{}
	for range times {
		var plan []byte
		err = pgx.BeginFunc(ctx, tx, func(own pgx.Tx) error {
			return own.QueryRow(ctx, explain+text, args...).Scan(&plan)
		})
		var refused *pgconn.PgError
		if errors.As(err, &refused) && refused.Code == "42P18" && args != nil {
			if text, err = zInText(kept.sql, kept.args); err != nil {
				return nil, err
			}
			args = nil
			err = tx.QueryRow(ctx, explain+text).Scan(&plan)
		}
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

// keepPage keeps a statement of a search by meaning. A search sends one for the texts that its first connection ranks,
// and one for those of its second. The caller holds the lock.
func (z *zTrace) keepPage(kept zKept) {
	z.page = kept
	if strings.HasPrefix(kept.sql, "/* planned before its last arguments are known */") {
		return
	}
	for at, one := range z.halves {
		if one.sql == kept.sql {
			z.halves[at] = kept
			return
		}
	}
	if z.halves = append(z.halves, kept); len(z.halves) > 8 {
		z.halves = z.halves[1:]
	}
}

// holdPage keeps the statements by meaning since the last call under a name of their own, and says how many they are.
func (z *zTrace) holdPage(name string) int {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.pages == nil {
		z.pages = map[string][]zKept{}
	}
	z.pages[name] = z.halves
	z.page, z.halves = zKept{}, nil
	return len(z.pages[name])
}

// explainPage explains each statement of a held search by meaning two times on one connection, each step timed by itself.
func (z *zTrace) explainPage(ctx context.Context, database *store.Store, name string, once bool) ([][]json.RawMessage, error) {
	z.mu.Lock()
	halves := z.pages[name]
	z.mu.Unlock()
	if len(halves) == 0 {
		return nil, fmt.Errorf("no search by meaning is held as %q", name)
	}
	const explain = "explain (analyze, buffers, verbose, format json) "
	found, failed := make([][]json.RawMessage, len(halves)), make([]error, len(halves))
	if !once {
		for at, kept := range halves {
			if found[at], failed[at] = z.explainedTimes(ctx, database, kept, explain, 2); failed[at] != nil {
				return nil, failed[at]
			}
		}
		return found, nil
	}
	// Once, and the statements at the same time, as the search itself sends them.
	var both sync.WaitGroup
	for at, kept := range halves {
		both.Add(1)
		go func() {
			defer both.Done()
			found[at], failed[at] = z.explainedTimes(ctx, database, kept, explain, 1)
		}()
	}
	both.Wait()
	return found, errors.Join(failed...)
}

var zNumber = regexp.MustCompile(`\$[0-9]+`)

// zInText puts each argument into the text as a constant. So the server plans a statement before its last arguments
// are known, and then an argument can stand where PostgreSQL cannot tell its type.
func zInText(sql string, args []any) (string, error) {
	constants := make([]string, len(args))
	for at, arg := range args {
		switch value := arg.(type) {
		case nil:
			constants[at] = "null"
		case string:
			constants[at] = store.QuoteLiteral(value)
		case []byte:
			constants[at] = store.QuoteLiteral(string(value))
		case json.RawMessage:
			constants[at] = store.QuoteLiteral(string(value))
		case bool:
			constants[at] = strconv.FormatBool(value)
		case int:
			constants[at] = "(" + strconv.Itoa(value) + ")"
		case float64:
			constants[at] = "(" + strconv.FormatFloat(value, 'g', -1, 64) + ")"
		case *time.Time:
			constants[at] = "null"
			if value != nil {
				constants[at] = store.QuoteLiteral(value.UTC().Format(time.RFC3339Nano))
			}
		case []string:
			constants[at] = "array[" + store.QuoteLiterals(value) + "]::text[]"
		default:
			return "", fmt.Errorf("argument %d, a %T, has no constant", at+1, arg)
		}
	}
	return zNumber.ReplaceAllStringFunc(sql, func(number string) string {
		at, _ := strconv.Atoi(number[1:])
		if at < 1 || at > len(constants) {
			return number
		}
		return constants[at-1]
	}), nil
}

var (
	zReach  = regexp.MustCompile(`f\.place = (\S+)::bigint \* 5 / 4 \+ 100`)
	zBeyond = "where (select reach.half < 'infinity' from reach)"
)

// explainNearest explains the last search by meaning two times: as it is, and with the exact comparison of all the
// nearest copies, 6,000 texts or 1,500 issues, and no read of every full vector after them.
func (z *zTrace) explainNearest(ctx context.Context, database *store.Store) (map[string][]json.RawMessage, error) {
	z.mu.Lock()
	halves := z.halves
	z.page, z.halves = zKept{}, nil
	z.mu.Unlock()
	if len(halves) == 0 {
		return nil, fmt.Errorf("no search by meaning is held")
	}
	found := map[string][]json.RawMessage{}
	for _, kept := range halves {
		kinds := strings.Count(kept.sql, zBeyond)
		if kinds == 0 || len(zReach.FindAllString(kept.sql, -1)) != kinds {
			return nil, fmt.Errorf("the statement has %d reads of every vector and %d reaches", kinds, len(zReach.FindAllString(kept.sql, -1)))
		}
		whole := strings.ReplaceAll(zReach.ReplaceAllString(kept.sql, "f.place = ${1}::bigint * 5 / 4 + 1000000000"), zBeyond, "where false and (select reach.half < 'infinity' from reach)")
		for name, sql := range map[string]string{"as it is": kept.sql, "all the copies": whole} {
			plan, err := z.explained(ctx, database, zKept{sql, kept.args, kept.before}, "explain (analyze, buffers, verbose, format json) ")
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			found[name] = append(found[name], plan)
		}
	}
	return found, nil
}

// zViewed says whether a statement tells the connection its viewer, its role, or both.
func zViewed(sql string) (viewer, role bool) {
	return strings.Contains(sql, "set_config('dispatch.viewer_sees'"), strings.Contains(sql, "set_config('role'")
}

// told keeps what a connection was told of its viewer and role in the transaction that runs on it.
func (z *zTrace) told(conn *pgx.Conn, sql string, args []any) {
	pid, begins := conn.PgConn().PID(), strings.HasPrefix(sql, "begin")
	viewer, role := zViewed(sql)
	planner := !begins && zPlanner.MatchString(sql)
	if !begins && !viewer && !role && !planner {
		return
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.viewers == nil {
		z.viewers = map[uint32][]zKept{}
	}
	if begins || viewer {
		delete(z.viewers, pid)
	}
	if begins {
		_, sql, _ = strings.Cut(sql, ";")
		sql = zSnapshot.ReplaceAllString(sql, "")
	}
	if viewer || role || planner {
		z.viewers[pid] = append(slices.Clone(z.viewers[pid]), zKept{sql: sql, args: args})
	}
}

// zAs gives the transaction the viewer and the role that the server gave the statement's own.
func (k zKept) zAs(ctx context.Context, tx pgx.Tx) error {
	for _, one := range k.before {
		if _, err := tx.Exec(ctx, one.sql, one.args...); err != nil {
			return fmt.Errorf("take the viewer, the role and the settings of the search: %w", err)
		}
	}
	return nil
}

type zBatched struct {
	sql   string
	ended bool
	kind  string
	at    time.Time
}

type zBatchedKey struct{}

// TraceBatchStart reads the batches in which a request pool sends a statement behind the settings of its viewer,
// and traces the statement as a single one. A batch without such settings is left out, as before there was that pool.
func (z *zTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return ctx
	}
	var own []*pgx.QueuedQuery
	viewed := false
	for _, one := range data.Batch.QueuedQueries {
		viewer, role := zViewed(one.SQL)
		if viewer || role {
			viewed = true
			z.told(conn, one.SQL, one.Arguments)
		} else if !strings.Contains(one.SQL, "set_config('statement_timeout'") {
			own = append(own, one)
		}
	}
	if len(own) > 1 && ctx.Value(zSpentKey{}) != nil {
		var settings []string
		for _, one := range own {
			if strings.HasPrefix(one.SQL, "set local ") {
				settings = append(settings, one.SQL)
			}
			if kind := zRankedKind(one.SQL); kind != "" {
				z.keepRanked(conn, kind, settings, one)
				return context.WithValue(ctx, zBatchedKey{}, &zBatched{sql: one.SQL, kind: kind, at: time.Now()})
			}
		}
	}
	if !viewed {
		return z.startedUnnamed(ctx, conn, own)
	}
	if len(own) != 1 {
		return ctx
	}
	ctx = z.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: own[0].SQL, Args: own[0].Arguments})
	return context.WithValue(ctx, zBatchedKey{}, &zBatched{sql: own[0].SQL})
}

// startedUnnamed traces the search by meaning, or by words, that a read at a past time sends in a batch behind its
// own settings alone. The batch's other settings stand in their order, before the statement or after it.
func (z *zTrace) startedUnnamed(ctx context.Context, conn *pgx.Conn, own []*pgx.QueuedQuery) context.Context {
	if ctx.Value(zSpentKey{}) == nil {
		return ctx
	}
	at := slices.IndexFunc(own, func(one *pgx.QueuedQuery) bool { return zKindOf(one.SQL) != "other" })
	for i, one := range own {
		if i == at {
			ctx = z.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: one.SQL, Args: one.Arguments})
			ctx = context.WithValue(ctx, zBatchedKey{}, &zBatched{sql: one.SQL})
		} else if strings.HasPrefix(one.SQL, "set local ") {
			z.told(conn, one.SQL, one.Arguments)
		}
	}
	return ctx
}

// argued gives a held statement its arguments, which a batch of an unnamed read tells only with its result.
func (z *zTrace) argued(sql string, args []any) {
	if len(args) == 0 {
		return
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	for _, kept := range []*zKept{&z.page, &z.words, &z.alone} {
		if kept.sql == sql && len(kept.args) == 0 {
			kept.args = args
		}
	}
	for at, kept := range z.halves {
		if kept.sql == sql && len(kept.args) == 0 {
			z.halves[at].args = args
		}
	}
	for kind, kept := range z.ranked {
		if kept.sql == sql && len(kept.args) == 0 {
			kept.args = args
			z.ranked[kind] = kept
		}
	}
	if z.sql == sql && len(z.args) == 0 {
		z.args = args
	}
}

// heldBefore says under how many arguments each held statement runs, and what its connection was told before it.
func (z *zTrace) heldBefore() map[string][]string {
	z.mu.Lock()
	defer z.mu.Unlock()
	found := map[string][]string{}
	all := map[string]zKept{"page": z.page, "words": z.words, "alone": z.alone}
	for kind, kept := range z.ranked {
		all[kind] = kept
	}
	for name, kept := range all {
		if kept.sql == "" {
			continue
		}
		found[name] = []string{fmt.Sprintf("the statement with %d arguments", len(kept.args))}
		for _, one := range kept.before {
			found[name] = append(found[name], fmt.Sprintf("%s (%d arguments)", one.sql[:min(len(one.sql), 120)], len(one.args)))
		}
	}
	return found
}

func (z *zTrace) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if one, _ := ctx.Value(zBatchedKey{}).(*zBatched); one != nil && !one.ended && data.SQL == one.sql {
		one.ended = true
		z.argued(one.sql, data.Args)
		if one.kind != "" {
			if spent, ok := ctx.Value(zSpentKey{}).(*zSpent); ok {
				spent.add(one.kind, conn.PgConn().PID(), one.at)
			}
			return
		}
		z.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: data.CommandTag, Err: data.Err})
	}
}

func (z *zTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if one, _ := ctx.Value(zBatchedKey{}).(*zBatched); one != nil && !one.ended {
		one.ended = true
		if one.kind != "" {
			if spent, ok := ctx.Value(zSpentKey{}).(*zSpent); ok {
				spent.add(one.kind, conn.PgConn().PID(), one.at)
			}
			return
		}
		z.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: data.Err})
	}
}

// zRoles says as whom the statements held last run again, and whether row security holds that role on issues.
func (z *zTrace) zRoles(ctx context.Context, database *store.Store) (map[string]map[string]any, error) {
	z.mu.Lock()
	held := maps.Clone(z.held)
	z.mu.Unlock()
	found := map[string]map[string]any{}
	for name, kept := range held {
		if err := func() error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := kept.zAs(ctx, tx); err != nil {
				return err
			}
			var role string
			var active bool
			var open, sees *string
			if err := tx.QueryRow(ctx, `select current_user::text, row_security_active('public.issues'), current_setting('dispatch.viewer_open', true), current_setting('dispatch.viewer_sees', true)`).Scan(&role, &active, &open, &sees); err != nil {
				return err
			}
			found[name] = map[string]any{"role": role, "row_security": active, "open": open, "sees": sees}
			return nil
		}(); err != nil {
			return nil, err
		}
	}
	return found, nil
}

type zTrace struct {
	mu   sync.Mutex
	sent []zSent
	kept map[string]zKept
	sql  string
	args []any

	words, page, alone zKept
	ranked             map[string]zKept
	pages              map[string][]zKept
	halves             []zKept
	named              map[string]zKept
	held               map[string]zKept
	scan               []string
	viewers            map[uint32][]zKept
}

// zMeaningStatement is the statement of a search by meaning, whatever kinds it reads.
var zMeaningStatement = regexp.MustCompile(`meaning_[a-z]+_candidates as`)

// zWordsStatement is the statement of a search at a past time by words alone.
var zWordsStatement = regexp.MustCompile(`text_(posts|matched) as materialized \(`)

type zSpentKey struct{}

type zKindKey struct{}

// zSpent is the time of the statements of one request: the ranking by words, the page, and every other one.
type zSpent struct {
	mu    sync.Mutex
	began time.Time
	spans []string
	ms    map[string]float64
	count map[string]int
}

func (z *zSpent) add(kind string, pid uint32, from time.Time) {
	now := time.Now()
	z.mu.Lock()
	z.ms[kind], z.count[kind] = z.ms[kind]+float64(now.Sub(from).Microseconds())/1000, z.count[kind]+1
	z.spans = append(z.spans, fmt.Sprintf("%s:%d:%d:%d", kind, pid, from.Sub(z.began).Microseconds(), now.Sub(z.began).Microseconds()))
	z.mu.Unlock()
}

// told is each statement's kind, its connection, and its begin and end in microseconds after the request's.
func (z *zSpent) told() string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return strings.Join(z.spans, " ")
}

func (z *zSpent) String() string {
	z.mu.Lock()
	defer z.mu.Unlock()
	var said []string
	for _, kind := range []string{"docwords", "restwords", "words", "page", "alone", "other"} {
		if z.count[kind] > 0 {
			said = append(said, fmt.Sprintf("%s=%.1f/%d", kind, z.ms[kind], z.count[kind]))
		}
	}
	return strings.Join(said, " ")
}

var zSpansFile sync.Mutex

// zKeepSpans adds one line for a request to the file Z_SPANS: also for one whose client has gone, which gets no answer.
func zKeepSpans(row string, code int, began time.Time, spent *zSpent, owed *zOwed) {
	path := os.Getenv("Z_SPANS")
	if path == "" || row == "" {
		return
	}
	embedder := "embed=none"
	if owed != nil && owed.asked.Load() {
		embedder = fmt.Sprintf("embed=%d:%d", owed.began.Sub(spent.began).Microseconds(), owed.taken().Microseconds())
	}
	zSpansFile.Lock()
	defer zSpansFile.Unlock()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(file, "%s\t%d\t%d\t%s\t%s\n", row, code, time.Since(began).Microseconds(), embedder, spent.told())
	_ = file.Close()
}

// zRankedKind names the ranking by words that a search sends in a batch behind its memory setting: of the
// documents, or of the other kinds.
func zRankedKind(sql string) string {
	switch {
	case !strings.Contains(sql, "from text_kept w),"):
		return ""
	case strings.Contains(sql, "from document_matched d where"):
		return "docwords"
	}
	return "restwords"
}

func zKindOf(sql string) string {
	switch {
	case strings.Contains(sql, "'standing', (select"):
		return "words"
	case zMeaningStatement.MatchString(sql):
		return "page"
	case zWordsStatement.MatchString(sql):
		return "alone"
	}
	return "other"
}

func (z *zTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	z.told(conn, data.SQL, data.Args)
	z.mu.Lock()
	before := z.viewers[conn.PgConn().PID()]
	z.mu.Unlock()
	if strings.HasPrefix(data.SQL, "explain") {
	} else if strings.Contains(data.SQL, "'standing', (select") {
		z.mu.Lock()
		z.words = zKept{data.SQL, data.Args, before}
		z.mu.Unlock()
	} else if zMeaningStatement.MatchString(data.SQL) {
		z.mu.Lock()
		z.sql, z.args = data.SQL, data.Args
		z.keepPage(zKept{data.SQL, data.Args, before})
		z.mu.Unlock()
		if wait, _ := strconv.Atoi(os.Getenv("Z_SLOW_MEANING")); wait > 0 {
			time.Sleep(time.Duration(wait) * time.Millisecond)
		}
	} else if zWordsStatement.MatchString(data.SQL) {
		z.mu.Lock()
		z.alone = zKept{data.SQL, data.Args, before}
		z.mu.Unlock()
	}
	name := data.SQL
	if strings.Contains(name, "_candidates as") {
		name = "the search"
	}
	if ctx.Value(zSpentKey{}) != nil {
		ctx = context.WithValue(ctx, zKindKey{}, zKindOf(data.SQL))
	}
	return context.WithValue(ctx, zSent{}, zSent{PID: conn.PgConn().PID(), SQL: name[:min(len(name), 900)], at: time.Now()})
}

func (z *zTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sent, ok := ctx.Value(zSent{}).(zSent); ok {
		sent.MS = float64(time.Since(sent.at).Microseconds()) / 1000
		z.mu.Lock()
		z.sent = append(z.sent, sent)
		z.mu.Unlock()
		if spent, ok := ctx.Value(zSpentKey{}).(*zSpent); ok {
			spent.add(ctx.Value(zKindKey{}).(string), sent.PID, sent.at)
		}
	}
}

type zWay struct {
	way   string
	whole float64
}

// zPlans says how the last search by meaning reads the nearest texts of each kind: through the
// vector index, or by a sort of every text it keeps. The estimate is of the whole arm, its tests
// included, which is what the planner compares. Where it sorts, the estimate of the walk stands
// beside it, from a second plan with sorts off.
func (z *zTrace) zPlans(ctx context.Context, database *store.Store, name string) (map[string]string, error) {
	z.mu.Lock()
	if z.kept == nil {
		z.kept = map[string]zKept{}
	}
	if z.sql != "" {
		z.kept[name], z.sql = zKept{sql: z.sql, args: z.args}, ""
	}
	sql, args := z.kept[name].sql, z.kept[name].args
	z.mu.Unlock()
	if sql == "" {
		return nil, fmt.Errorf("no search is kept as %q", name)
	}
	taken, err := zWays(ctx, database, sql, args)
	if err != nil {
		return nil, err
	}
	walked, err := zWays(ctx, database, sql, args, "set local enable_sort = off", "set local enable_incremental_sort = off")
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	for kind, one := range taken {
		found[kind] = fmt.Sprintf("%s, estimate %.0f, the other way %s %.0f", one.way, one.whole, walked[kind].way, walked[kind].whole)
	}
	return found, nil
}

func zWays(ctx context.Context, database *store.Store, sql string, args []any, also ...string) (map[string]zWay, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(append([]string{}, zMeaningScan...), also...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	var text []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+sql, args...).Scan(&text); err != nil {
		return nil, err
	}
	var plans []struct{ Plan map[string]any }
	if err := json.Unmarshal(text, &plans); err != nil {
		return nil, err
	}
	found := map[string]zWay{}
	var walk func(node map[string]any, sorted bool, whole float64)
	walk = func(node map[string]any, sorted bool, whole float64) {
		if node["Node Type"] == "Sort" || node["Node Type"] == "Incremental Sort" {
			sorted = sorted || strings.Contains(fmt.Sprint(node["Sort Key"]), "<=>")
		}
		if node["Relation Name"] == "embeddings" {
			index, condition := fmt.Sprint(node["Index Name"]), fmt.Sprint(node["Index Cond"], node["Filter"], node["Recheck Cond"], node["Order By"])
			for _, kind := range []string{"ask_part", "message_block", "issue"} {
				if strings.Contains(index, "cosine_"+kind) {
					found[kind] = zWay{"vector index", whole}
				} else if sorted && strings.Contains(condition, "'"+kind+"'") {
					found[kind] = zWay{"exact sort", whole}
				}
			}
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			next := child.(map[string]any)
			if node["Node Type"] == "Limit" {
				whole, _ = next["Total Cost"].(float64)
			}
			walk(next, sorted, whole)
		}
	}
	walk(plans[0].Plan, false, 0)
	return found, nil
}

// zExplains runs the statements of the last search again and gives the plan of each with its times and
// blocks: of a search by meaning the page, and the one that ranks by words where the build has it, and
// of a search by words alone its one statement, under the settings that the server gives each.
func (z *zTrace) zExplains(ctx context.Context, database *store.Store) (map[string]json.RawMessage, error) {
	statements, settings := z.take()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	found := map[string]json.RawMessage{}
	for _, name := range []string{"words", "page", "alone"} {
		kept := statements[name]
		if kept.sql == "" {
			continue
		}
		var text []byte
		if err := func() error {
			own, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = own.Rollback(ctx) }()
			if err := kept.zAs(ctx, own); err != nil {
				return err
			}
			return own.QueryRow(ctx, "explain (analyze, buffers, settings, format json) "+kept.sql, kept.args...).Scan(&text)
		}(); err != nil {
			return nil, fmt.Errorf("explain the %s: %w", name, err)
		}
		found[name] = text
	}
	return found, nil
}

// take gives the statements of the last search and the settings that the server gives each, and forgets
// them; what it gave last stays in held for the trials.
func (z *zTrace) take() (map[string]zKept, []string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	statements, settings := map[string]zKept{"words": z.words, "page": z.page}, zMeaningScan
	if z.page.sql == "" {
		statements, settings = map[string]zKept{"alone": z.alone}, zKeywordScan
	}
	z.words, z.page, z.alone, z.halves = zKept{}, zKept{}, zKept{}, nil
	for name, kept := range statements {
		if kept.sql == "" {
			delete(statements, name)
		}
	}
	if len(statements) > 0 {
		z.held, z.scan = statements, settings
	}
	return statements, settings
}

// zNested runs a held statement on a connection of its own and gives the plan of every statement in it, those
// inside its functions too, as auto_explain sends them.
func (z *zTrace) zNested(ctx context.Context, database *store.Store, name string) ([]string, error) {
	z.mu.Lock()
	kept, settings := z.held[name], append([]string{}, z.scan...)
	z.mu.Unlock()
	if kept.sql == "" {
		return nil, fmt.Errorf("no statement is held as %q", name)
	}
	var said []string
	config := database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { said = append(said, notice.Message) }
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(settings, "load 'auto_explain'", "set local auto_explain.log_analyze = on", "set local auto_explain.log_buffers = on", "set local auto_explain.log_nested_statements = on",
		"set local auto_explain.log_format = 'json'", "set local auto_explain.log_level = 'notice'", "set local client_min_messages = 'notice'", "set local auto_explain.log_min_duration = 0") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("%s: %w", setting, err)
		}
	}
	if err := kept.zAs(ctx, tx); err != nil {
		return nil, err
	}
	said = nil
	rows, err := tx.Query(ctx, kept.sql, kept.args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
	}
	return said, rows.Err()
}

type zTried struct {
	MS   []float64       `json:"ms"`
	Rows int             `json:"rows"`
	SHA  string          `json:"sha"`
	Set  string          `json:"set"`
	Same bool            `json:"same"`
	Plan json.RawMessage `json:"plan,omitempty"`
}

// zAsSets writes a JSON object with each of its lists in one order, so that two objects that hold the same
// members in another order are one text. A list inside a member keeps its order, a repeated member stays
// repeated, and any other value is given back as it came.
func zAsSets(value []byte) []byte {
	text := bytes.TrimPrefix(value, []byte{1})
	var object map[string]json.RawMessage
	if json.Unmarshal(text, &object) != nil || object == nil {
		return value
	}
	for key, held := range object {
		var members []json.RawMessage
		if json.Unmarshal(held, &members) != nil || members == nil {
			continue
		}
		packed := make([]string, len(members))
		for index, member := range members {
			var one bytes.Buffer
			if json.Compact(&one, member) != nil {
				return value
			}
			packed[index] = one.String()
		}
		slices.Sort(packed)
		object[key] = json.RawMessage("[" + strings.Join(packed, ",") + "]")
	}
	sorted, err := json.Marshal(object)
	if err != nil {
		return value
	}
	return sorted
}

// zTry runs a statement with the arguments of the held one of that name, or the held one itself, under
// the server's settings and further ones: each run is timed to its last row, and all give one hash.
func (z *zTrace) zTry(ctx context.Context, database *store.Store, name, sql string, also []string, times int, plan bool) (zTried, error) {
	z.mu.Lock()
	kept, settings := z.held[name], append(append([]string{}, z.scan...), also...)
	z.mu.Unlock()
	tried := zTried{Same: true}
	if kept.sql == "" {
		return tried, fmt.Errorf("no statement is held as %q", name)
	}
	sql = cmp.Or(sql, kept.sql)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return tried, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return tried, fmt.Errorf("%s: %w", setting, err)
		}
	}
	if err := kept.zAs(ctx, tx); err != nil {
		return tried, err
	}
	for range times {
		began, sum, count, sets := time.Now(), sha256.New(), 0, [][]byte(nil)
		rows, err := tx.Query(ctx, sql, kept.args...)
		if err != nil {
			return tried, err
		}
		for rows.Next() {
			count++
			for _, value := range rows.RawValues() {
				_, _ = fmt.Fprintf(sum, "%d:%t:", len(value), value == nil)
				_, _ = sum.Write(value)
				if len(rows.RawValues()) == 1 {
					sets = append(sets, bytes.Clone(value))
				}
			}
		}
		if err := rows.Err(); err != nil {
			return tried, err
		}
		tried.MS = append(tried.MS, float64(time.Since(began).Microseconds())/1000)
		text := hex.EncodeToString(sum.Sum(nil))[:16]
		tried.Same = tried.Same && (tried.SHA == "" || tried.SHA == text)
		tried.SHA, tried.Rows = text, count
		set := sha256.New()
		for _, value := range sets {
			held := zAsSets(value)
			_, _ = fmt.Fprintf(set, "%d:", len(held))
			_, _ = set.Write(held)
		}
		tried.Set = hex.EncodeToString(set.Sum(nil))[:16]
	}
	if plan {
		var text []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, settings, format json) "+sql, kept.args...).Scan(&text); err != nil {
			return tried, err
		}
		tried.Plan = text
	}
	return tried, nil
}

// zEmptyCaches takes the database out of PostgreSQL's buffers and out of the page cache of its machine.
func zEmptyCaches(ctx context.Context, database *store.Store) error {
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	for _, statement := range []string{"create extension if not exists pg_buffercache", "checkpoint", "select pg_buffercache_evict_all()"} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	var data string
	if err := conn.QueryRow(ctx, "select current_setting('data_directory')").Scan(&data); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, `copy (select 1) to program 'cat > /dev/null; sync; find `+data+`/base `+data+`/global -type f -exec dd if={} of=/dev/null iflag=nocache count=0 status=none \;'`)
	return err
}

// zRows runs a kept search and says how many texts each kind's walk keeps.
func (z *zTrace) zRows(ctx context.Context, database *store.Store, name string) (map[string]float64, error) {
	z.mu.Lock()
	kept, held := z.kept[name]
	z.mu.Unlock()
	if !held {
		return nil, fmt.Errorf("no search is kept as %q", name)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range zMeaningScan {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	var text []byte
	if err := tx.QueryRow(ctx, "explain (analyze, timing off, format json) "+kept.sql, kept.args...).Scan(&text); err != nil {
		return nil, err
	}
	var plans []struct{ Plan map[string]any }
	if err := json.Unmarshal(text, &plans); err != nil {
		return nil, err
	}
	found := map[string]float64{}
	var walk func(node map[string]any, rows float64)
	walk = func(node map[string]any, rows float64) {
		if node["Node Type"] == "Limit" {
			rows, _ = node["Actual Rows"].(float64)
		}
		if node["Relation Name"] == "embeddings" {
			said := fmt.Sprint(node["Index Name"], node["Index Cond"], node["Filter"], node["Recheck Cond"])
			for _, kind := range []string{"ask_part", "message_block", "issue"} {
				if strings.Contains(said, "cosine_"+kind) || strings.Contains(said, "'"+kind+"'") {
					found[kind] = rows
				}
			}
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			walk(child.(map[string]any), rows)
		}
	}
	walk(plans[0].Plan, 0)
	return found, nil
}

func zShapeQueries(t *testing.T, database *store.Store) ([]string, *apitest.FakeEmbedder) {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	var queries []string
	for index, words := range []int{2, 3, 5, 8, 2, 3, 5, 8} {
		var body, literal string
		if err := database.Pool.QueryRow(t.Context(), `select c.body from public.comments c where length(c.body) > 200 order by md5(c.id::text || $1) limit 1`, fmt.Sprint("tester ", index)).Scan(&body); err != nil {
			t.Fatal(err)
		}
		query := strings.Join(strings.Fields(body)[3:3+words], " ")
		if err := database.Pool.QueryRow(t.Context(), `select embedding::text from public.embeddings where kind = $1 and embedding is not null order by md5(id || 'tester') offset $2 limit 1`,
			[]string{"message_block", "ask_part", "issue"}[index%3], index).Scan(&literal); err != nil {
			t.Fatal(err)
		}
		var vector []float32
		if err := json.Unmarshal([]byte(literal), &vector); err != nil {
			t.Fatal(err)
		}
		queries, embedder.Vectors[query] = append(queries, query), vector
	}
	return queries, embedder
}

// TestTesterServe serves this build on a kept database until the file Z_STOP appears.
func TestTesterServe(t *testing.T) {
	database := zOpen(t)
	seen := &zSeen{}
	trace := &zTrace{}
	options := testserver.TestServerOptions{Store: database, Logger: slog.New(slog.NewJSONHandler(seen, nil)), Tracer: trace}
	if slots := os.Getenv("Z_SLOTS"); slots != "" {
		count, err := strconv.Atoi(slots)
		if err != nil || count < 2 {
			t.Fatalf("Z_SLOTS=%s is no number of meaning slots", slots)
		}
		field := reflect.ValueOf(&options).Elem().FieldByName("MeaningSlots")
		if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.Int {
			t.Fatal("this program has no number of meaning slots to set")
		}
		field.SetInt(int64(count))
	}
	options.CutStatementBound = apitest.PastTheRun
	if os.Getenv("Z_OWN_BOUND") != "" {
		options.CutStatementBound = 0
	}
	testcleanup.Add(t, accesslog.SetOutput(seen))
	var queries []string
	slow := &zSlowEmbedder{FakeEmbedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{}}}
	if replay := os.Getenv("Z_REPLAY"); replay != "" {
		text, err := os.ReadFile(replay)
		if err != nil {
			t.Fatal(err)
		}
		var rows []zReplayed
		if err := json.Unmarshal(text, &rows); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Vector != nil {
				slow.Vectors[row.Query] = row.Vector
			}
		}
		options.Embedder = slow
	} else if os.Getenv("Z_WORDS") == "" && os.Getenv("Z_NO_QUERIES") == "" {
		queries, options.Embedder = zShapeQueries(t, database)
	}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	if zOwnBeside != nil && os.Getenv("Z_ONE_CONNECTION") == "" {
		zOwnBeside(served)
	}
	if whole, _ := strconv.Atoi(os.Getenv("Z_WHOLE")); whole > 0 {
		if zSetWhole == nil {
			t.Fatal("this build has no limit to set")
		}
		zSetWhole(served, whole)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_empty", func(w http.ResponseWriter, r *http.Request) {
		if err := zEmptyCaches(r.Context(), database); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("GET /_explain", func(w http.ResponseWriter, r *http.Request) {
		plans, err := trace.zExplains(r.Context(), database)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(plans)
	})
	mux.HandleFunc("GET /_keep", func(w http.ResponseWriter, r *http.Request) {
		settings, ok := trace.keepAs(r.URL.Query().Get("kind"), r.URL.Query().Get("name"))
		if !ok {
			http.Error(w, "no such ranking ran", http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprint(w, settings)
	})
	mux.HandleFunc("GET /_before", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(trace.heldBefore())
	})
	mux.HandleFunc("GET /_database", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(database.Pool.Config().ConnConfig.Database)
	})
	mux.HandleFunc("GET /_planned", func(w http.ResponseWriter, r *http.Request) {
		plan, err := trace.explainNamed(r.Context(), database, r.URL.Query().Get("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(plan)
	})
	mux.HandleFunc("GET /_hold", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(trace.holdPage(r.URL.Query().Get("name")))
	})
	mux.HandleFunc("GET /_page", func(w http.ResponseWriter, r *http.Request) {
		plans, err := trace.explainPage(r.Context(), database, r.URL.Query().Get("name"), r.URL.Query().Get("once") == "1")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(plans)
	})
	mux.HandleFunc("GET /_nearest", func(w http.ResponseWriter, r *http.Request) {
		plans, err := trace.explainNearest(r.Context(), database)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(plans)
	})
	mux.HandleFunc("GET /_held", func(w http.ResponseWriter, _ *http.Request) {
		statements, settings := trace.take()
		found := map[string]string{}
		for name, kept := range statements {
			found[name] = kept.sql
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"statements": found, "settings": settings})
	})
	mux.HandleFunc("GET /_role", func(w http.ResponseWriter, r *http.Request) {
		roles, err := trace.zRoles(r.Context(), database)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		_ = json.NewEncoder(w).Encode(roles)
	})
	mux.HandleFunc("GET /_nested", func(w http.ResponseWriter, r *http.Request) {
		said, err := trace.zNested(r.Context(), database, r.URL.Query().Get("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		_ = json.NewEncoder(w).Encode(said)
	})
	mux.HandleFunc("POST /_try", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Name, SQL string
			Settings  []string
			Times     int
			Plan      bool
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		tried, err := trace.zTry(r.Context(), database, asked.Name, asked.SQL, asked.Settings, asked.Times, asked.Plan)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		_ = json.NewEncoder(w).Encode(tried)
	})
	mux.HandleFunc("GET /_embed", func(_ http.ResponseWriter, r *http.Request) {
		wait, _ := strconv.ParseInt(r.URL.Query().Get("ms"), 10, 64)
		slow.wait.Store(wait)
	})
	mux.HandleFunc("GET /_queries", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(queries) })
	mux.HandleFunc("GET /_plan", func(w http.ResponseWriter, r *http.Request) {
		plans, err := trace.zPlans(r.Context(), database, r.URL.Query().Get("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(plans)
	})
	mux.HandleFunc("GET /_rows", func(w http.ResponseWriter, r *http.Request) {
		rows, err := trace.zRows(r.Context(), database, r.URL.Query().Get("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(rows)
	})
	mux.HandleFunc("GET /_sent", func(w http.ResponseWriter, _ *http.Request) {
		trace.mu.Lock()
		sent := trace.sent
		trace.sent = nil
		trace.mu.Unlock()
		_ = json.NewEncoder(w).Encode(sent)
	})
	mux.HandleFunc("GET /_elapsed", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		for range 2000 {
			seen.mu.Lock()
			count, elapsed := seen.count, seen.elapsed
			seen.mu.Unlock()
			if count > after {
				fmt.Fprintf(w, `{"count":%d,"elapsed":%d}`, count, elapsed)
				return
			}
			time.Sleep(time.Millisecond)
		}
		http.Error(w, "no request line", http.StatusGatewayTimeout)
	})
	mux.HandleFunc("GET /_count", func(w http.ResponseWriter, _ *http.Request) {
		seen.mu.Lock()
		defer seen.mu.Unlock()
		fmt.Fprintf(w, `{"count":%d,"long":%d}`, seen.count, seen.long)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		target := *r.URL
		ctx, owed := r.Context(), (*zOwed)(nil)
		if wait, err := strconv.ParseInt(r.Header.Get("Z-Embed"), 10, 64); err == nil {
			ctx, owed = zOwing(ctx, time.Duration(wait)*time.Millisecond)
		}
		spent := &zSpent{began: time.Now(), ms: map[string]float64{}, count: map[string]int{}}
		ctx = context.WithValue(ctx, zSpentKey{}, spent)
		answer := httptest.NewRecorder()
		began := time.Now()
		request := apitest.NewDispatchRequest(t, r.Method, target.RequestURI(), nil, cmp.Or(r.Header.Get("Z-As"), "alice")).WithContext(ctx)
		if encoding := r.Header.Get("Z-Encoding"); encoding != "" {
			request.Header.Set("Accept-Encoding", encoding)
		}
		handler.ServeHTTP(answer, request)
		zKeepSpans(r.Header.Get("Z-Row"), answer.Code, began, spent, owed)
		w.Header().Set("Z-Elapsed", strconv.FormatFloat(float64(time.Since(began).Microseconds())/1000, 'f', 1, 64))
		w.Header().Set("Z-Statements", spent.String())
		w.Header().Set("Z-Spans", spent.told())
		if held := owed.taken(); held > 0 {
			w.Header().Set("Z-Embedded", strconv.FormatFloat(float64(held.Microseconds())/1000, 'f', 3, 64))
			from := owed.began.Sub(spent.began).Microseconds()
			w.Header().Set("Z-Spans", strings.TrimSpace(fmt.Sprintf("%s embed:0:%d:%d", spent.told(), from, from+held.Microseconds())))
		}
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	})
	listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("Z_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	for {
		if _, err := os.Stat(os.Getenv("Z_STOP")); err == nil {
			_ = server.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// zSlowEmbedder answers each query once the time that its request brought is over, or after wait.
type zSlowEmbedder struct {
	*apitest.FakeEmbedder
	wait atomic.Int64
}

type zOwedKey struct{}

// zOwed is the embedding time of one request. It begins with the request's first call and holds
// for each of its calls, since the server sends more than one and takes the first answer.
type zOwed struct {
	wait  time.Duration
	once  sync.Once
	began time.Time
	asked atomic.Bool
	held  atomic.Int64
}

func zOwing(ctx context.Context, wait time.Duration) (context.Context, *zOwed) {
	owed := &zOwed{wait: wait}
	return context.WithValue(ctx, zOwedKey{}, owed), owed
}

// taken is the time from the request's first call to its first answer, and 0 where no call was answered.
func (z *zOwed) taken() time.Duration {
	if z == nil {
		return 0
	}
	return time.Duration(z.held.Load())
}

func (z *zSlowEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	due := time.Now().Add(time.Duration(z.wait.Load()) * time.Millisecond)
	owed, owes := ctx.Value(zOwedKey{}).(*zOwed)
	if owes {
		owed.once.Do(func() { owed.began = time.Now(); owed.asked.Store(true) })
		due = owed.began.Add(owed.wait)
	}
	select {
	case <-time.After(time.Until(due)):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	vectors, err := z.FakeEmbedder.Embed(ctx, texts, inputType)
	if owes && err == nil {
		owed.held.CompareAndSwap(0, max(1, int64(time.Since(owed.began))))
	}
	return vectors, err
}

// TestTesterOwes asks for one text in five requests at once, each through two calls as the server
// sends them, and holds each request to its own embedding time.
func TestTesterOwes(t *testing.T) {
	slow := &zSlowEmbedder{FakeEmbedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{"one": {1}}}}
	var asked sync.WaitGroup
	for _, wait := range []time.Duration{0, 100, 400, 900, 2632} {
		asked.Go(func() {
			began := time.Now()
			ctx, owed := zOwing(t.Context(), wait*time.Millisecond)
			if owed.taken() != 0 {
				t.Errorf("a request that owes %d ms reports a hold before its first call", int64(wait))
			}
			_, err := embed.FirstOf(slow, slow).Embed(ctx, []string{"one"}, embed.InputQuery)
			took, held := time.Since(began), owed.taken()
			fmt.Printf("ZZOWES %d ms owed, %d ms taken, %.3f ms reported, error %v\n", int64(wait), took.Milliseconds(), float64(held.Microseconds())/1000, err)
			if err != nil || took < wait*time.Millisecond || took > (wait+90)*time.Millisecond || held <= 0 || held < wait*time.Millisecond || held > took {
				t.Errorf("a request that owes %d ms took %s and reports %s, error %v", int64(wait), took, held, err)
			}
		})
	}
	asked.Wait()
}

// zReplayed is one search of production's table and the search of database S that stands for it.
type zReplayed struct {
	N           string    `json:"n"`
	Mode        string    `json:"mode"`
	Project     string    `json:"project"`
	Kinds       string    `json:"kinds"`
	Words       int       `json:"words"`
	Matching    int       `json:"matching"`
	ByWords     int       `json:"by_words"`
	WordsKnown  bool      `json:"words_known"`
	FoundWords  int       `json:"found_by_words"`
	FoundNear   int       `json:"found_by_meaning"`
	NearKinds   string    `json:"found_by_meaning_kinds"`
	Distinct    int       `json:"distinct_words"`
	EmbeddingMS int64     `json:"embedding_ms"`
	Production  string    `json:"production_ms"`
	Age         float64   `json:"age_seconds"`
	AsOf        time.Time `json:"as_of"`
	Query       string    `json:"query"`
	Target      string    `json:"target"`
	Route       string    `json:"route"`
	Raise       float64   `json:"raise"`
	Joined      string    `json:"joined"`
	UnionKnown  bool      `json:"union_known"`
	Vector      []float32 `json:"vector,omitempty"`
}

func zOpen(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Database = os.Getenv("Z_DB")
		if size, _ := strconv.Atoi(os.Getenv("Z_POOL")); size > 0 {
			config.MaxConns = int32(size)
		}
	})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	return database
}

// TestTesterSearchRead sends every read of a kept history to this build at its past time, and writes
// each answer.
var zSetWhole func(*api.ServerForTest, int)

// zOwnBeside lets a search wait for its second connection as long as the program does. The test server takes none. It is nil in a build whose searches take no second connection.
var zOwnBeside func(*api.ServerForTest)
