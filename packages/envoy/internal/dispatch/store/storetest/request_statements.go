package storetest

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequestStatements holds the statements that request pools sent as store.RequestRole: each text once, with the
// function that first sent it and the routes that sent it. Texts that differ only in their cut count as one. It keeps
// the arguments of a statement only where the text names a function that runs as its owner. They stay in memory: no
// fault or log holds them, and a file only where TEST_INDEX_EVIDENCE_DIR asks for the check's evidence.
type RequestStatements struct {
	mu   sync.Mutex
	sent map[string]requestStatement
}

type requestStatement struct {
	sql, place string
	routes     []string
	args       []any
	kept       bool
}

type ownRequestStatementsKey struct{}

// WithOwnRequestStatements returns ctx under which the statements that request pools send go to the RequestStatements
// it answers and not to the process's. So a test judges its own statements (RequestStatements.LostIndexes), and the
// check at the end of the process does not judge them.
func WithOwnRequestStatements(ctx context.Context) (context.Context, *RequestStatements) {
	own := &RequestStatements{}
	return context.WithValue(ctx, ownRequestStatementsKey{}, own), own
}

var processStatements RequestStatements

var mountedRoutes = struct {
	sync.Mutex
	sent map[string]bool
}{sent: map[string]bool{}}

func observeRequests() {
	store.ObserveMountedRoutesForTest(func(route string) { noteRoute(route, false) })
	store.ObserveRequestStatementsForTest(func(ctx context.Context, sql string, args []any) {
		if own, _ := ctx.Value(ownRequestStatementsKey{}).(*RequestStatements); own != nil {
			own.add(ctx, sql, args)
			return
		}
		processStatements.add(ctx, sql, args)
		if route := store.RouteOf(ctx); route != "" {
			noteRoute(route, true)
		}
	})
}

func noteRoute(route string, sent bool) {
	mountedRoutes.Lock()
	defer mountedRoutes.Unlock()
	mountedRoutes.sent[route] = mountedRoutes.sent[route] || sent
}

func silentRoutes() []string {
	mountedRoutes.Lock()
	defer mountedRoutes.Unlock()
	var silent []string
	for route, sent := range mountedRoutes.sent {
		if !sent {
			silent = append(silent, route)
		}
	}
	slices.Sort(silent)
	return silent
}

func (s *RequestStatements) add(ctx context.Context, sql string, args []any) {
	text := sql
	if cut, ok := asof.CutFrom(ctx); ok {
		text = strings.ReplaceAll(sql, cut.Literal(), "cut")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	statement, held := s.sent[text]
	if !held {
		statement = requestStatement{sql: sql, place: sendingPlace()}
		if mayCallOwnerRunFunction(sql) {
			statement.args, statement.kept = slices.Clone(args), true
		}
	}
	if route := store.RouteOf(ctx); route != "" && !slices.Contains(statement.routes, route) {
		statement.routes = append(statement.routes, route)
	}
	if s.sent == nil {
		s.sent = map[string]requestStatement{}
	}
	s.sent[text] = statement
}

// Texts answers the text of each statement that s holds, sorted, as a request pool handed it to the driver. A pool notes
// a text just before it sends it, so a text here says that a request came to send it, and not that Postgres took it.
func (s *RequestStatements) Texts() []string {
	var texts []string
	for _, statement := range s.all() {
		texts = append(texts, statement.sql)
	}
	slices.Sort(texts)
	return texts
}

func (s *RequestStatements) all() []requestStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.SortedFunc(maps.Values(s.sent), func(a, b requestStatement) int {
		return cmp.Or(cmp.Compare(a.place, b.place), cmp.Compare(a.sql, b.sql))
	})
}

const (
	modulePrefix = "github.com/sjawhar/envoy/"
	storePackage = modulePrefix + "internal/dispatch/store"
)

var sendingFiles = []string{
	"owner_rules.go", "pool.go", "pool_cut.go", "request_pool.go", "request_statements.go", "viewer.go", "writebatch.go",
}

func sendingPlace() string {
	var callers [64]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers[:])])
	for {
		frame, more := frames.Next()
		file := path.Base(frame.File)
		inStore := strings.HasPrefix(frame.Function, storePackage+".") || strings.HasPrefix(frame.Function, storePackage+"/storetest.")
		if !strings.HasPrefix(frame.Function, "github.com/jackc/") && !(inStore && slices.Contains(sendingFiles, file)) {
			return fmt.Sprintf("%s (%s:%d)", strings.TrimPrefix(frame.Function, modulePrefix), file, frame.Line)
		}
		if !more {
			return "an unknown place"
		}
	}
}
