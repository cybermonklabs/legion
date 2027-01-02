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
)

// RequestStatements holds the statements that request pools sent as store.RequestRole: each text once, with the
// function that first sent it and the routes that sent it. A text first sent from a _test.go file or storetest stays
// marked as test-only until a production file sends it, when the production sender's text, place and arguments replace
// it. Texts that differ only in their cut count as one. It keeps the arguments of a statement only where the text names
// a function that runs as its owner. They stay in memory: no fault or log holds them, and a file only where
// TEST_INDEX_EVIDENCE_DIR asks for the check's evidence.
type RequestStatements struct {
	mu   sync.Mutex
	sent map[string]requestStatement
}

type requestStatement struct {
	sql, place string
	routes     []string
	args       []any
	kept       bool
	testOnly   bool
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
	observeStore(func(route string) { noteRoute(route, false) }, func(ctx context.Context, sql string, args []any) {
		if own, _ := ctx.Value(ownRequestStatementsKey{}).(*RequestStatements); own != nil {
			own.add(ctx, sql, args)
			return
		}
		if processStatements.add(ctx, sql, args) {
			if route := routeOf(ctx); route != "" {
				noteRoute(route, true)
			}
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

func (s *RequestStatements) add(ctx context.Context, sql string, args []any) bool {
	text := sql
	if cut, ok := asof.CutFrom(ctx); ok {
		text = strings.ReplaceAll(sql, cut.Literal(), "cut")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	statement, held := s.sent[text]
	changed := !held
	if !held {
		sender := sendingPlace()
		statement = requestStatement{sql: sql, place: sender.format(), testOnly: sender.testOnly}
		if mayCallOwnerRunFunction(sql) {
			statement.args, statement.kept = slices.Clone(args), true
		}
	} else if statement.testOnly {
		sender := sendingPlace()
		if !sender.testOnly {
			statement = requestStatement{sql: sql, place: sender.format()}
			if mayCallOwnerRunFunction(sql) {
				statement.args, statement.kept = slices.Clone(args), true
			}
			changed = true
		}
	}
	if route := routeOf(ctx); route != "" && !slices.Contains(statement.routes, route) {
		statement.routes = append(statement.routes, route)
		changed = true
	}
	if changed {
		if s.sent == nil {
			s.sent = map[string]requestStatement{}
		}
		s.sent[text] = statement
	}
	return !statement.testOnly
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

func (s *RequestStatements) serverStatements() (server []requestStatement, testsOnly int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, statement := range s.sent {
		if statement.testOnly {
			testsOnly++
			continue
		}
		server = append(server, statement)
	}
	slices.SortFunc(server, func(a, b requestStatement) int {
		return cmp.Or(cmp.Compare(a.place, b.place), cmp.Compare(a.sql, b.sql))
	})
	return server, testsOnly
}

const (
	modulePrefix       = "github.com/sjawhar/envoy/"
	storePackage       = modulePrefix + "internal/dispatch/store"
	storetestPackage   = storePackage + "/storetest"
	registryPackage    = storePackage + "/advisorystore"
	explaintestPackage = modulePrefix + "internal/explaintest"
	asofPackage        = modulePrefix + "internal/dispatch/asof"
)

var sendingFiles = []string{
	"batch.go", "decorator.go", "owner_rules.go", "pool.go", "pool_one_trip.go", "read_snapshot.go", "request_pool.go", "request_statements.go", "request_statements_testhooks.go",
	"take.go", "tx.go", "viewer.go", "writebatch.go",
}

var forwardingMethods = []string{"Exec", "Query", "QueryRow", "SendBatch"}

type senderPlace struct {
	function, file string
	line           int
	testOnly       bool
}

func (p senderPlace) format() string {
	if p.function == "" && p.file == "" {
		return "an unknown place"
	}
	return fmt.Sprintf("%s (%s:%d)", strings.TrimPrefix(p.function, modulePrefix), p.file, p.line)
}

func isTestSender(function, file string) bool {
	return strings.HasSuffix(file, "_test.go") ||
		strings.HasPrefix(function, storetestPackage+".") ||
		strings.HasPrefix(function, storetestPackage+"/") ||
		strings.HasPrefix(function, explaintestPackage+".")
}

func sendingPlace() senderPlace {
	var callers [64]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers[:])])
	for {
		frame, more := frames.Next()
		file := path.Base(frame.File)
		sends := strings.HasPrefix(frame.Function, storePackage+".") || strings.HasPrefix(frame.Function, storetestPackage+".") ||
			strings.HasPrefix(frame.Function, registryPackage+".") || strings.HasPrefix(frame.Function, asofPackage+".")
		if !strings.HasPrefix(frame.Function, "github.com/jackc/") && !(sends && slices.Contains(sendingFiles, file)) {
			testOnly := isTestSender(frame.Function, file)
			method := frame.Function[strings.LastIndexByte(frame.Function, '.')+1:]
			if !testOnly || !slices.Contains(forwardingMethods, method) {
				return senderPlace{function: frame.Function, file: file, line: frame.Line, testOnly: testOnly}
			}
		}
		if !more {
			return senderPlace{}
		}
	}
}
