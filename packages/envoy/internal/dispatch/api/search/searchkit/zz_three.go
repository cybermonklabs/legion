//go:build testhooks

package searchkit

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type threeEvent struct {
	Name       string
	PID        uint32
	Start, End time.Duration
}

type threeTracer struct {
	mu     sync.Mutex
	from   time.Time
	events []threeEvent
}

type threeKey struct{}

var threeMarker = regexp.MustCompile(`^/\* meaning ([a-z ]+) ([a-z]+) \*/`)

func (t *threeTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, threeKey{}, &struct {
		at  time.Time
		sql string
	}{time.Now(), data.SQL})
}

func (t *threeTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	begun := ctx.Value(threeKey{}).(*struct {
		at  time.Time
		sql string
	})
	now := time.Now()
	if now.Sub(begun.at) < 3*time.Millisecond {
		return
	}
	t.mu.Lock()
	t.events = append(t.events, threeEvent{"query " + strings.Join(strings.Fields(begun.sql[:min(len(begun.sql), 60)]), " "), conn.PgConn().PID(), begun.at.Sub(t.from), now.Sub(t.from)})
	t.mu.Unlock()
}

func (t *threeTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	last := time.Now()
	return context.WithValue(ctx, copyBatchKey{}, &last)
}

func (t *threeTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	last := ctx.Value(copyBatchKey{}).(*time.Time)
	now := time.Now()
	started := *last
	*last = now
	if found := threeMarker.FindStringSubmatch(data.SQL); found != nil {
		t.mu.Lock()
		t.events = append(t.events, threeEvent{found[1] + " " + found[2], conn.PgConn().PID(), started.Sub(t.from), now.Sub(t.from)})
		t.mu.Unlock()
	}
}

func (t *threeTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

var threeForms = []struct {
	name       string
	testsFirst bool
	rewrite    func(string) string
}{
	{"main", true, func(sql string) string {
		sql = strings.ReplaceAll(sql, ", coalesce(v.item_vector, v.embedding) <=> $9::vector::halfvec(1536) as meaning_exact", "")
		return threeEmbedding(sql)
	}},
	{"cut", false, threeEmbedding},
	{"built", false, nil},
}

func threeEmbedding(sql string) string {
	return strings.NewReplacer("coalesce(v.item_vector, v.embedding)", "v.embedding", "coalesce(m.item_vector, m.embedding)", "m.embedding").Replace(sql)
}

func threeArms() []*meaningVectorArmKind {
	return slices.DeleteFunc(slices.Clone(meaningVectorArmKinds), func(arm *meaningVectorArmKind) bool {
		return arm.graph.Key == "document" || arm.graph.Key == "comment"
	})
}

func (c *CopyReader) threeServer(form, connections int) *Server {
	s := c.server(connections)
	s.Hooks.MeaningTestsFirst, s.Hooks.MeaningItemRewrite = threeForms[form].testsFirst, threeForms[form].rewrite
	return s
}

// ThreeKinds runs the searches over the issue, ask and message arms in each form, with five connections
// for the elapsed time and with one for the work and the pages.
func ThreeKinds(ctx context.Context, dsn string, vectors [][]float32, say func(string, ...any)) error {
	c, err := OpenCopyReader(ctx, dsn, NewCopyOutput("", io.Discard))
	if err != nil && !strings.Contains(err.Error(), "word") {
		return err
	}
	c.raw.Close()
	config := c.raw.Config()
	tracer := &threeTracer{}
	config.ConnConfig.Tracer = tracer
	if c.raw, err = pgxpool.NewWithConfig(ctx, config); err != nil {
		return err
	}
	defer c.raw.Close()
	type sums struct{ all, round1, round2, work, pages []float64 }
	kinds := map[string]map[string][]float64{}
	totals := map[string]*sums{}
	parts := map[string]map[string][]float64{}
	differ := 0
	for n, vector := range vectors {
		var first []string
		for form, one := range threeForms {
			for _, connections := range []int{5, 1} {
				name := fmt.Sprintf("%s with %d", one.name, connections)
				before, err := c.pages(ctx)
				if err != nil {
					return err
				}
				s, parameters := c.threeServer(form, connections), c.parameters("")
				tracer.mu.Lock()
				tracer.events, tracer.from = nil, time.Now()
				tracer.mu.Unlock()
				started := time.Now()
				deadline := started.Add(time.Minute)
				tx, snapshot, err := s.beginMeaningSearch(ctx, parameters, func() time.Duration { return time.Until(deadline) }, true)
				if err != nil {
					return err
				}
				q := s.newMeaningQueue(parameters, threeArms(), meaningVectorReadProjects(parameters), deadline, c.identity)
				q.startHelpers(s.meaningHelperMarks(ctx, parameters), snapshot, &QueryEmbedding{vector: vector})
				err = q.join(ctx, tx, vector)
				took, merged := time.Since(started), q.mergedAt.Sub(started)
				q.stop()
				_ = tx.Rollback(ctx)
				if err != nil {
					return err
				}
				tracer.mu.Lock()
				events := slices.Clone(tracer.events)
				tracer.mu.Unlock()
				after, err := c.pages(ctx)
				if err != nil {
					return err
				}
				windows := copyWindows(q.answers(threeArms()))
				slices.Sort(windows)
				if first == nil {
					first = windows
				} else if !slices.Equal(windows, first) {
					differ++
					say("DIFFER search %d %s: %d and %d windows", n, name, len(first), len(windows))
				}
				if n < 6 {
					continue
				}
				if totals[name] == nil {
					totals[name], kinds[name], parts[name] = &sums{}, map[string][]float64{}, map[string][]float64{}
				}
				of, work, pages := totals[name], 0.0, 0.0
				slices.SortFunc(events, func(a, b threeEvent) int { return int(a.Start - b.Start) })
				for _, event := range events {
					work += copyMS(event.End - event.Start)
					kinds[name][event.Name] = append(kinds[name][event.Name], copyMS(event.End-event.Start))
					if n < 9 && connections == 5 {
						say("TIMELINE search %d %s conn %d %6.1f..%6.1f %s", n, name, event.PID%1000, copyMS(event.Start), copyMS(event.End), event.Name)
					}
				}
				for part, count := range after {
					pages += float64(count - before[part])
					parts[name][part] = append(parts[name][part], float64(count-before[part]))
				}
				of.all, of.round1, of.round2 = append(of.all, copyMS(took)), append(of.round1, copyMS(merged)), append(of.round2, copyMS(took-merged))
				of.work, of.pages = append(of.work, work), append(of.pages, pages)
			}
		}
	}
	say("MEDIAN searches that differ from main's form: %d", differ)
	for name, of := range totals {
		say("MEDIAN %s: all %.1f, round 1 %.1f, round 2 %.1f, work %.1f, pages %.0f; p95 all %.1f, work %.1f", name, middle(of.all, 50), middle(of.round1, 50), middle(of.round2, 50), middle(of.work, 50), middle(of.pages, 50), middle(of.all, 95), middle(of.work, 95))
		for event, took := range kinds[name] {
			say("MEDIAN %s: %-60s %5.1f ms, p95 %5.1f, %.2f a search", name, event, middle(took, 50), middle(took, 95), float64(len(took))/float64(len(of.all)))
		}
		for part, count := range parts[name] {
			if middle(count, 50) > 0 && strings.HasSuffix(name, "1") {
				say("MEDIAN %s: pages %s %.0f", name, part, middle(count, 50))
			}
		}
	}
	return c.threeReads(ctx, vectors[0], say)
}

func middle(values []float64, percent int) float64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[min(len(sorted)-1, len(sorted)*percent/100)]
}

var threeBuffers = regexp.MustCompile(`shared hit=(\d+)(?: read=(\d+))?`)

// threeReads explains one exact read and one walk of each kind alone in the forms of the change, in one
// session.
func (c *CopyReader) threeReads(ctx context.Context, vector []float32, say func(string, ...any)) error {
	for _, arm := range threeArms() {
		s, parameters := c.server(1), c.parameters("")
		q := s.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, nil, time.Now().Add(10*time.Minute), c.identity)
		q.setVector(ctx, vector)
		tx, err := s.BeginMeaningRead(ctx, parameters, 10*time.Minute)
		if err != nil {
			return err
		}
		reach, err := store.ReadMeaningReach(ctx, tx, nil, []store.MeaningGraphKind{arm.graph})
		if err != nil {
			return err
		}
		var exact []meaningSlice
		var items []*meaningItem
		for project, one := range reach[arm.graph.Key] {
			switch slice := (meaningSlice{arm: arm, project: project, reach: one}); one.State {
			case store.MeaningReachExact:
				exact = append(exact, slice)
			case store.MeaningReachWalked:
				items = append(items, &meaningItem{kind: meaningWalkItem, arm: arm, project: project, copies: one.Copies})
			}
		}
		items = append(items, meaningExactItems(exact, int64(Of(q.s).meaningGraphKindOf(arm).ExactBound))...)
		if _, err := tx.Exec(ctx, "set local hnsw.ef_search = "+q.walkSearch(arm)); err != nil {
			return err
		}
		for at, item := range items {
			for _, read := range []struct {
				name     string
				untested bool
				form     int
			}{{"tested, embedding", false, 0}, {"tested, item_vector", false, 2}, {"untested, embedding", true, 1}, {"untested, item_vector", true, 2}} {
				sort := "on"
				if item.kind == meaningWalkItem {
					sort = "off"
				}
				if _, err := tx.Exec(ctx, "set local enable_sort = "+sort); err != nil {
					return err
				}
				item.untested = read.untested
				statement := q.statement(item)
				sql, arguments := statement.sql, q.itemArguments(statement, item)
				if rewrite := threeForms[read.form].rewrite; rewrite != nil {
					sql = rewrite(sql)
				}
				var took []float64
				var pages, workers string
				for turn := range 7 {
					plan, err := tx.Query(ctx, "explain (analyze, buffers, timing off) "+sql, arguments...)
					if err != nil {
						return fmt.Errorf("%s: %w", read.name, err)
					}
					lines, err := pgx.CollectRows(plan, pgx.RowTo[string])
					if err != nil {
						return fmt.Errorf("%s: %w", read.name, err)
					}
					for _, line := range lines {
						if found := threeBuffers.FindString(line); found != "" && turn == 6 && pages == "" {
							pages = found
						}
						if strings.Contains(line, "Workers Launched") {
							workers = strings.TrimSpace(line)
						}
						if rest, ok := strings.CutPrefix(line, "Execution Time: "); ok {
							var ms float64
							fmt.Sscanf(rest, "%f ms", &ms)
							took = append(took, ms)
						}
						if at == 0 && turn == 6 {
							say("PLAN %s %s %s | %s", arm.graph.Key, meaningItemMarker[item.kind], read.name, line[:min(len(line), 200)])
						}
					}
				}
				say("READ %s %s of %d copies, %d projects, %s: %.1f ms, %s %s", arm.graph.Key, meaningItemMarker[item.kind], item.copies, len(item.reads()), read.name, middle(took, 50), pages, workers)
			}
		}
		_ = tx.Rollback(ctx)
	}
	return nil
}
