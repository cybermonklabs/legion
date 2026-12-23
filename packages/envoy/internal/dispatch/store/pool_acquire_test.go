package store

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// poolSeries is what PoolAcquireMetric holds for one pool.
type poolSeries struct {
	count int64
	sum   float64
}

// poolSeriesOf reads PoolAcquireMetric's series by pool name off registry's exposition text.
func poolSeriesOf(t *testing.T, registry *metrics.Registry) map[string]poolSeries {
	t.Helper()
	read := map[string]poolSeries{}
	for line := range strings.SplitSeq(string(registry.Text(PoolAcquireMetric)), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 || strings.HasPrefix(line, "#") {
			continue
		}
		name, value := line[:cut], line[cut+1:]
		for _, suffix := range []string{"_count", "_sum"} {
			prefix := PoolAcquireMetric + suffix + `{pool="`
			pool, found := strings.CutPrefix(name, prefix)
			if !found {
				continue
			}
			pool = strings.TrimSuffix(pool, `"}`)
			series := read[pool]
			if suffix == "_count" {
				count, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("the count line %q: %v", line, err)
				}
				series.count = count
			} else {
				sum, err := strconv.ParseFloat(value, 64)
				if err != nil {
					t.Fatalf("the sum line %q: %v", line, err)
				}
				series.sum = sum
			}
			read[pool] = series
		}
	}
	return read
}

// poolConstructorNames is every pool name pool.go and store.go open a pool under: SharedPoolName
// for Open's, and the name each call of separate, openSeparateLocked and openPoolLocked passes. A
// pgxpool opened anywhere else in the two files fails t, naming where: it would be a pool with no
// name of its own in the series.
func poolConstructorNames(t *testing.T) []string {
	t.Helper()
	files := token.NewFileSet()
	names := []string{}
	for _, file := range []string{"pool.go", "store.go"} {
		parsed, err := parser.ParseFile(files, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch selector.Sel.Name {
				case "separate", "openSeparateLocked", "openPoolLocked":
					if function.Name.Name == "separate" || function.Name.Name == "openSeparateLocked" {
						return true // each passes its own name on
					}
					literal, ok := call.Args[2].(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						t.Errorf("%s: a pool opened under a name that is no literal", files.Position(call.Pos()))
						return true
					}
					name, _ := strconv.Unquote(literal.Value)
					names = append(names, name)
				case "NewWithConfig", "New", "NewPool":
					if ident, ok := selector.X.(*ast.Ident); !ok || ident.Name != "pgxpool" {
						return true
					}
					switch function.Name.Name {
					case "open":
						names = append(names, SharedPoolName)
					case "openPoolLocked":
					default:
						t.Errorf("%s: %s opens a pgxpool of its own, which carries no pool name", files.Position(call.Pos()), function.Name.Name)
					}
				}
				return true
			})
		}
	}
	slices.Sort(names)
	return names
}

// Every pool this package opens observes its waits under a name of its own, once each, whatever
// context it is asked on: the shared pool's under SharedPoolName, a request's acquire as a
// background worker's, and each separate pool's under the name it is opened with, which its copy
// of the shared pool's configuration does not add to the shared pool's series. A wait that ends
// in a failed acquire is observed too, and so is the wait behind a held connection. A pool another
// package opens from Pool.Config (the server process registry's) observes nothing. The list of
// pools is read from pool.go and store.go themselves, so a pool added there without a row here
// fails by name. The store is a database of its own opened through Open, which storetest.Open's
// clone is opened through too: storetest imports this package, so its tests cannot use it.
//
//nolint:paralleltest // the acquire that waits behind its 200 ms hold of the health pool's connection must begin in the hold's first 100 ms, time the load of tests running beside it could use up.
func TestEveryPoolHasItsOwnPoolLabel(t *testing.T) {
	ctx := context.Background()
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveAcquires(registry)
	held := func(t *testing.T, pool *pgxpool.Pool, err error) func() {
		t.Helper()
		if err != nil {
			t.Fatalf("open the pool: %v", err)
		}
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		return conn.Release
	}
	pools := map[string]func(t *testing.T, p *Pool) (release func()){
		SharedPoolName: func(t *testing.T, p *Pool) func() {
			conn, err := p.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			return conn.Release
		},
		"document rooms":        func(t *testing.T, p *Pool) func() { pool, err := p.Rooms(); return held(t, pool, err) },
		"document room appends": func(t *testing.T, p *Pool) func() { pool, err := p.RoomAppends(); return held(t, pool, err) },
		"health probe":          func(t *testing.T, p *Pool) func() { pool, err := p.healthPool(); return held(t, pool, err) },
		"document compaction":   func(t *testing.T, p *Pool) func() { pool, err := p.Compaction(); return held(t, pool, err) },
		"event horizon":         func(t *testing.T, p *Pool) func() { pool, err := p.Horizon(); return held(t, pool, err) },
		"listener": func(t *testing.T, p *Pool) func() {
			conn, err := p.Listener(ctx)
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			return func() { _ = conn.Close(ctx) }
		},
		"loop leases": func(t *testing.T, p *Pool) func() {
			callers, err := p.Leases()
			if err != nil {
				t.Fatalf("open the lease pool: %v", err)
			}
			leases, err := callers.For("the pool label test")
			if err != nil {
				t.Fatalf("reserve the lease pool: %v", err)
			}
			conn, err := leases.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			return conn.Release
		},
		"events outbox": func(t *testing.T, p *Pool) func() {
			outbox, err := p.Outbox()
			if err != nil {
				t.Fatalf("open the outbox pool: %v", err)
			}
			conn, err := outbox.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			return conn.Release
		},
		"display tree fill": func(t *testing.T, p *Pool) func() {
			fill, err := p.TextTrees()
			if err != nil {
				t.Fatalf("open the display tree fill's pool: %v", err)
			}
			conn, err := fill.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			return conn.Release
		},
		"delivery relay": func(t *testing.T, p *Pool) func() {
			if err := p.OpenRelay(); err != nil {
				t.Fatalf("open the delivery relay's pool: %v", err)
			}
			conn, err := p.Acquire(OnRelayPool(ctx))
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			return conn.Release
		},
		"GitHub bulk GraphQL":     func(t *testing.T, p *Pool) func() { pool, err := p.githubGraphQLPool(true); return held(t, pool, err) },
		"GitHub targeted GraphQL": func(t *testing.T, p *Pool) func() { pool, err := p.githubGraphQLPool(false); return held(t, pool, err) },
	}
	if constructed, listed := poolConstructorNames(t), slices.Sorted(maps.Keys(pools)); !slices.Equal(constructed, listed) {
		t.Fatalf("pool.go and store.go open pools %q, and this test acquires on %q: each pool needs its row here", constructed, listed)
	}

	for _, name := range slices.Sorted(maps.Keys(pools)) {
		before := poolSeriesOf(t, registry)
		pools[name](t, database.Pool)()
		after := poolSeriesOf(t, registry)
		for pool := range pools {
			want := int64(0)
			if pool == name {
				want = 1
			}
			if got := after[pool].count - before[pool].count; got != want {
				t.Errorf("one acquire on the %s pool added %d observations under %q, want %d", name, got, pool, want)
			}
		}
	}

	t.Run("a request's acquire is observed once, as a background acquire is", func(t *testing.T) {
		before := poolSeriesOf(t, registry)[SharedPoolName].count
		serveLogged(func(_ http.ResponseWriter, r *http.Request) {
			conn, err := database.Pool.Acquire(r.Context())
			if err != nil {
				t.Errorf("acquire on the request's context: %v", err)
				return
			}
			conn.Release()
		})
		if got := poolSeriesOf(t, registry)[SharedPoolName].count - before; got != 1 {
			t.Fatalf("a request's one acquire added %d observations, want 1", got)
		}
	})

	t.Run("a wait behind a held connection is observed at its length, and a failed one too", func(t *testing.T) {
		health, err := database.Pool.healthPool()
		if err != nil {
			t.Fatalf("open the health pool: %v", err)
		}
		holder, err := health.Acquire(ctx)
		if err != nil {
			t.Fatalf("hold the health pool's one connection: %v", err)
		}
		before := poolSeriesOf(t, registry)["health probe"]
		bounded, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		_, err = health.Acquire(bounded)
		cancel()
		if err == nil {
			t.Fatal("an acquire behind the held connection, bounded at 50 ms, succeeded")
		}
		failed := poolSeriesOf(t, registry)["health probe"]
		if failed.count-before.count != 1 || failed.sum-before.sum < 0.05 {
			t.Fatalf("the failed acquire added %d observations of %g s, want one of at least its 50 ms bound", failed.count-before.count, failed.sum-before.sum)
		}
		waited := make(chan error, 1)
		go func() {
			conn, err := health.Acquire(ctx)
			if err == nil {
				conn.Release()
			}
			waited <- err
		}()
		const hold = 200 * time.Millisecond
		testwait.Span(t, hold, "nothing reports that an acquire has begun to wait inside the pool: the connection is held for a span the waiting acquire's observation must cover")
		holder.Release()
		if err := testwait.Receive(t, "the waiting acquire to take the released connection", waited); err != nil {
			t.Fatalf("the waiting acquire: %v", err)
		}
		contended := poolSeriesOf(t, registry)["health probe"]
		if got, took := contended.count-failed.count, contended.sum-failed.sum; got != 1 || took < (hold/2).Seconds() {
			t.Fatalf("the contended acquire added %d observations of %g s, want one of at least %s", got, took, hold/2)
		}
	})

	t.Run("a pool opened from Config observes nothing", func(t *testing.T) {
		copied, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
		if err != nil {
			t.Fatalf("open a pool from Config: %v", err)
		}
		defer copied.Close()
		before := poolSeriesOf(t, registry)
		conn, err := copied.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		conn.Release()
		if after := poolSeriesOf(t, registry); !maps.Equal(before, after) {
			t.Fatalf("an acquire on a pool opened from Config moved the series from %v to %v", before, after)
		}
	})
}
