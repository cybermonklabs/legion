package store

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type profTracer struct {
	mu sync.Mutex
	n  map[string]int
	d  map[string]time.Duration
	at map[int]time.Time
}
type profKey struct{}
type profStart struct {
	sql string
	at  time.Time
}

var profSpace = regexp.MustCompile(`\s+`)

func (p *profTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, `insert into "schema_migrations"`) {
		for _, a := range d.Args {
			if v, ok := a.(int); ok {
				p.mu.Lock()
				p.at[v] = time.Now()
				p.mu.Unlock()
				break
			}
		}
	}
	return context.WithValue(ctx, profKey{}, profStart{d.SQL, time.Now()})
}

func (p *profTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	s, ok := ctx.Value(profKey{}).(profStart)
	if !ok {
		return
	}
	k := strings.TrimSpace(profSpace.ReplaceAllString(s.sql, " "))
	if len(k) > 70 {
		k = k[:70]
	}
	p.mu.Lock()
	p.n[k]++
	p.d[k] += time.Since(s.at)
	p.mu.Unlock()
}

func TestZZProfile(t *testing.T) {
	tr := &profTracer{n: map[string]int{}, d: map[string]time.Duration{}, at: map[int]time.Time{}}
	opened := time.Now()
	st := openIsolatedStoreWithPool(t, func(c *pgxpool.Config) { c.ConnConfig.Tracer = tr })
	t.Logf("PROF open empty %v", time.Since(opened))
	began := time.Now()
	if err := st.migrate(context.Background(), pgmigrate.WithoutBaselines(migrationFiles, "migrations")); err != nil {
		t.Fatal(err)
	}
	wall := time.Since(began)
	versions := []int{}
	for v := range tr.at {
		versions = append(versions, v)
	}
	sort.Ints(versions)
	for _, limit := range []int{20261220000107, 20261222175100, 20261223055711, 20261229092756} {
		var last time.Time
		n := 0
		for _, v := range versions {
			if v < limit {
				last = tr.at[v]
				n++
			}
		}
		if n > 0 {
			t.Logf("PROF files below %d: %d, done after %v", limit, n, last.Sub(began))
		}
	}
	if len(versions) > 0 {
		t.Logf("PROF first file recorded after %v of %d recorded", tr.at[versions[0]].Sub(began), len(versions))
	}
	var keys []string
	var sum time.Duration
	for k, d := range tr.d {
		keys = append(keys, k)
		sum += d
	}
	sort.Slice(keys, func(i, j int) bool { return tr.d[keys[i]] > tr.d[keys[j]] })
	var many time.Duration
	manyN := 0
	for _, k := range keys {
		if tr.n[k] >= 100 {
			many += tr.d[k]
			manyN += tr.n[k]
		}
	}
	t.Logf("PROF wall %v in-query %v; repeated statements %d take %v; the files' own %v", wall, sum, manyN, many, sum-many)
	for _, k := range keys[:14] {
		t.Logf("PROF top %5d %10v  %s", tr.n[k], tr.d[k].Round(time.Millisecond), k)
	}
	head := time.Now()
	fresh := openEmptyTestStore(t)
	if err := fresh.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Logf("PROF through the baseline %v", time.Since(head))
	head = time.Now()
	if _, err := fresh.BuildSearchIndexes(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Logf("PROF search indexes %v", time.Since(head))
}
