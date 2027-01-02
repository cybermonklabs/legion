//go:build testhooks

package searchkit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type CopySearch struct {
	ID      string
	Project string
	Vector  []float32
}

type copyItem struct {
	kind, arm string
	took      time.Duration
}

type copyBatchKey struct{}

type copyTracer struct {
	mu    sync.Mutex
	items []copyItem
}

var copyMarker = regexp.MustCompile(`^/\* meaning ([a-z ]+) ([a-z]+) \*/`)

func (t *copyTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (t *copyTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (t *copyTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	last := time.Now()
	return context.WithValue(ctx, copyBatchKey{}, &last)
}
func (t *copyTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	last := ctx.Value(copyBatchKey{}).(*time.Time)
	now := time.Now()
	took := now.Sub(*last)
	*last = now
	if found := copyMarker.FindStringSubmatch(data.SQL); found != nil {
		t.mu.Lock()
		t.items = append(t.items, copyItem{kind: strings.ReplaceAll(found[1], " ", "_"), arm: found[2], took: took})
		t.mu.Unlock()
	}
}
func (t *copyTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (t *copyTracer) take() []copyItem {
	t.mu.Lock()
	defer t.mu.Unlock()
	items := t.items
	t.items = nil
	return items
}

// CopyReader times the meaning queue of made searches on a database, in today's form and the new one.
type CopyReader struct {
	raw      *pgxpool.Pool
	watch    *pgx.Conn
	tracer   *copyTracer
	out      *CopyOutput
	identity string
	largest  string
	today    []*meaningVectorArmKind
}

// CopyOutput writes lines that hold numbers and the words of its list alone.
type CopyOutput struct {
	words map[string]bool
	to    io.Writer
}

var copyWord = regexp.MustCompile(`[A-Za-z_]+`)

func NewCopyOutput(words string, to io.Writer) *CopyOutput {
	out := &CopyOutput{words: map[string]bool{"true": true, "false": true, "null": true}, to: to}
	for _, word := range strings.Fields(words) {
		out.words[word] = true
	}
	return out
}

func (o *CopyOutput) Encode(line map[string]any) error {
	text, err := json.Marshal(line)
	if err != nil {
		return copyAt("encode", err)
	}
	for _, word := range copyWord.FindAllString(regexp.MustCompile(`[0-9]e[+-]?[0-9]`).ReplaceAllString(string(text), "0"), -1) {
		if !o.words[word] {
			return copyAt("word", errors.New("a word is not in the list"))
		}
	}
	_, err = o.to.Write(append(text, '\n'))
	return copyAt("write", err)
}

type copyFailure struct {
	stage string
	err   error
}

func (f *copyFailure) Error() string { return f.stage + ": " + f.err.Error() }
func (f *copyFailure) Unwrap() error { return f.err }

func copyAt(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &copyFailure{stage: stage, err: err}
}

// CopyFailureLine says where the program failed and PostgreSQL's code of it, without the error's text.
func CopyFailureLine(err error) map[string]any {
	line := map[string]any{"line": "failed", "stage": "other"}
	var at *copyFailure
	if errors.As(err, &at) {
		line["stage"] = at.stage
	}
	var refused *pgconn.PgError
	if errors.As(err, &refused) && regexp.MustCompile(`^[0-9P]{5}$`).MatchString(refused.Code) {
		line["sqlstate"] = refused.Code
	}
	line["late"] = errors.Is(err, context.DeadlineExceeded)
	return line
}

func OpenCopyReader(ctx context.Context, dsn string, out *CopyOutput) (*CopyReader, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, copyAt("address", err)
	}
	c := &CopyReader{tracer: &copyTracer{}, out: out}
	config.MaxConns = 8
	config.ConnConfig.Tracer = c.tracer
	config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	config.ConnConfig.RuntimeParams["statement_timeout"] = "60000"
	if c.raw, err = pgxpool.NewWithConfig(ctx, config); err != nil {
		return nil, copyAt("connect", err)
	}
	watch := config.ConnConfig.Copy()
	watch.Tracer = nil
	if c.watch, err = pgx.ConnectConfig(ctx, watch); err != nil {
		return nil, copyAt("connect", err)
	}
	if err := c.watch.QueryRow(ctx, `select model from public.meaning_vectors where kind = 'document_block' limit 1`).Scan(&c.identity); err != nil {
		return nil, copyAt("model", err)
	}
	for _, arm := range meaningVectorArmKinds {
		tested := *arm
		tested.testsDropMost = true
		c.today = append(c.today, &tested)
	}
	return c, c.check(ctx)
}

func (c *CopyReader) check(ctx context.Context) error {
	var projects, partitions, graphs, warm int
	var vectors float64
	if err := c.watch.QueryRow(ctx, `select (select count(*) from public.projects),
		(select count(*) from pg_inherits where inhparent = 'public.meaning_vectors'::regclass),
		(select coalesce(sum(greatest(c.reltuples, 0)), 0)::float8 from pg_inherits h join pg_class c on c.oid = h.inhrelid where h.inhparent = 'public.meaning_vectors'::regclass),
		(select count(*) from pg_class where relkind = 'i' and relname like '%\_hnsw'),
		(select count(*) from public.meaning_vectors_residency)`).Scan(&projects, &partitions, &vectors, &graphs, &warm); err != nil {
		return copyAt("check", err)
	}
	if err := c.watch.QueryRow(ctx, `select p.key from public.projects p join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(p.key)
		order by c.reltuples desc, p.key limit 1`).Scan(&c.largest); err != nil {
		return copyAt("largest", err)
	}
	q := c.server(1).newMeaningQueue(c.parameters(""), meaningVectorArmKinds, nil, time.Now().Add(time.Minute), c.identity)
	kinds := make([]store.MeaningGraphKind, len(q.arms))
	for index, arm := range q.arms {
		kinds[index] = Of(q.s).meaningGraphKindOf(arm)
	}
	reach, err := store.ReadMeaningReach(ctx, c.watch, nil, kinds)
	if err != nil {
		return copyAt("reach", err)
	}
	states := map[string]int{}
	for kind, projects := range reach {
		for _, one := range projects {
			name := [...]string{"exact", "missing", "moving", "walked", "cold"}[slices.Index([]store.MeaningReachState{store.MeaningReachExact, store.MeaningReachMissing, store.MeaningReachMoving, store.MeaningReachWalked, store.MeaningReachCold}, one.State)]
			states[name+"_"+kind]++
		}
	}
	return c.out.Encode(map[string]any{"line": "check", "projects": projects, "partitions": partitions, "vectors": int64(vectors), "graphs": graphs, "recorded": warm, "slices": states})
}

func (c *CopyReader) Close(ctx context.Context) {
	c.raw.Close()
	_ = c.watch.Close(ctx)
}

const copyPagesSQL = `
with classed as (
  select s.*, case when s.relid in (select h.inhrelid from pg_inherits h where h.inhparent = 'public.meaning_vectors'::regclass) then 'vector'
                   when s.relname = 'embeddings' then 'source' when s.relname = 'embedding_queue' then 'queue' else 'owner' end as class
    from pg_statio_all_tables s where s.schemaname = 'public'
), graphs as (
  select sum(x.idx_blks_hit) as hit, sum(x.idx_blks_read) as read from pg_statio_all_indexes x
   where x.schemaname = 'public' and x.indexrelname like '%\_hnsw'
)
select jsonb_object_agg(k, n)::text from (
  select class || '_' || part as k, sum(n)::bigint as n
    from classed cross join lateral (values
      ('row_hit', coalesce(heap_blks_hit, 0)), ('row_read', coalesce(heap_blks_read, 0)),
      ('index_hit', coalesce(idx_blks_hit, 0)), ('index_read', coalesce(idx_blks_read, 0)),
      ('long_hit', coalesce(toast_blks_hit, 0) + coalesce(tidx_blks_hit, 0)), ('long_read', coalesce(toast_blks_read, 0) + coalesce(tidx_blks_read, 0))) as p(part, n)
   group by class, part
  union all select 'graph_hit', coalesce(hit, 0)::bigint from graphs
  union all select 'graph_read', coalesce(read, 0)::bigint from graphs) k`

func (c *CopyReader) pages(ctx context.Context) (map[string]int64, error) {
	for _, conn := range c.raw.AcquireAllIdle(ctx) {
		_, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`)
		conn.Release()
		if err != nil {
			return nil, err
		}
	}
	var text string
	if err := c.watch.QueryRow(ctx, copyPagesSQL).Scan(&text); err != nil {
		return nil, err
	}
	pages := map[string]int64{}
	return pages, json.Unmarshal([]byte(text), &pages)
}

func (c *CopyReader) server(connections int) *Server {
	server := &core.Server{Deps: core.Deps{Store: &store.Store{Pool: store.NewPool(c.raw)}}}
	server.Hooks.MeaningQueueHelpers = connections - 1
	server.Hooks.MeaningColdUnderTimeLeft = true
	return Of(server)
}

func (c *CopyReader) parameters(project string) SearchParameters {
	return SearchParameters{Text: "copy", Project: project, Limit: SearchDefaultLimit, Viewer: *model.ServerViewer}
}

type copyRun struct {
	took     time.Duration
	answers  []any
	degraded int
	items    []copyItem
	pages    map[string]int64
}

func (c *CopyReader) run(ctx context.Context, search CopySearch, arms []*meaningVectorArmKind, connections int) (run copyRun, err error) {
	before, err := c.pages(ctx)
	if err != nil {
		return run, copyAt("pages", err)
	}
	c.tracer.take()
	s, parameters := c.server(connections), c.parameters(search.Project)
	started := time.Now()
	deadline := started.Add(time.Minute)
	tx, snapshot, err := s.beginMeaningSearch(ctx, parameters, func() time.Duration { return time.Until(deadline) }, true)
	if err != nil {
		return run, copyAt("begin", err)
	}
	q := s.newMeaningQueue(parameters, arms, meaningVectorReadProjects(parameters), deadline, c.identity)
	q.startHelpers(s.meaningHelperMarks(ctx), snapshot, &QueryEmbedding{vector: search.Vector})
	err = q.join(ctx, tx, search.Vector)
	run.took = time.Since(started)
	q.stop()
	_ = tx.Rollback(context.WithoutCancel(ctx))
	if err != nil {
		return run, copyAt("join", err)
	}
	run.answers, run.degraded, run.items = q.answers(arms), len(q.degraded()), c.tracer.take()
	after, err := c.pages(ctx)
	if err != nil {
		return run, copyAt("pages", err)
	}
	for name := range after {
		after[name] -= before[name]
	}
	run.pages = after
	return run, nil
}

func copyWindows(answers []any) (windows []string) {
	for arm, answer := range answers {
		var rows []struct {
			ID     string `json:"id"`
			Window string `json:"window_id"`
		}
		if err := json.Unmarshal([]byte(answer.(string)), &rows); err != nil {
			panic(err)
		}
		for _, row := range rows {
			windows = append(windows, fmt.Sprint(arm, " ", row.ID, " ", row.Window))
		}
	}
	return windows
}

func copyMS(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (c *CopyReader) report(n int, search CopySearch, form string, connections int, first bool, run copyRun, other []string) error {
	scope := "one"
	if search.Project == "" {
		scope = "all"
	}
	line := map[string]any{"line": "search", "n": n, "scope": scope, "form": form, "connections": connections, "first": first,
		"ms": copyMS(run.took), "degraded": run.degraded, "pages": run.pages}
	times, counts := map[string]float64{}, map[string]int{}
	for _, item := range run.items {
		times[item.kind+"_"+item.arm] += copyMS(item.took)
		counts[item.kind+"_"+item.arm]++
	}
	line["item_ms"], line["items"] = times, counts
	windows := copyWindows(run.answers)
	line["hits"] = len(windows)
	if other != nil {
		missing := 0
		for _, window := range other {
			if !slices.Contains(windows, window) {
				missing++
			}
		}
		line["equal"], line["missing"] = slices.Equal(windows, other), missing
	}
	return c.out.Encode(line)
}

// Read runs each search in both forms, first once with five connections in the form whose turn it is, and
// then in each form with two and with five connections.
func (c *CopyReader) Read(ctx context.Context, searches []CopySearch, until time.Time) error {
	for range 3 {
		for _, arms := range [][]*meaningVectorArmKind{c.today, meaningVectorArmKinds} {
			for _, search := range searches[:min(len(searches), 2)] {
				if _, err := c.run(ctx, search, arms, 5); err != nil {
					return err
				}
			}
		}
	}
	for n, search := range searches[min(len(searches), 2):] {
		if time.Now().After(until) {
			return c.out.Encode(map[string]any{"line": "stopped", "n": n})
		}
		forms := []struct {
			name string
			arms []*meaningVectorArmKind
		}{{"today", c.today}, {"new", meaningVectorArmKinds}}
		if n%2 == 1 {
			slices.Reverse(forms)
		}
		run, err := c.run(ctx, search, forms[0].arms, 5)
		if err != nil {
			return err
		}
		if err := c.report(n, search, forms[0].name, 5, true, run, nil); err != nil {
			return err
		}
		for _, connections := range []int{5, 2} {
			var other []string
			for _, form := range forms {
				if run, err = c.run(ctx, search, form.arms, connections); err != nil {
					return err
				}
				if err := c.report(n, search, form.name, connections, false, run, other); err != nil {
					return err
				}
				other = copyWindows(run.answers)
			}
		}
	}
	return nil
}

// Walks times one walk of the largest project's document and comment graphs at today's depth and at the deeper
// one, and with the bits of each row.
func (c *CopyReader) Walks(ctx context.Context, searches []CopySearch, until time.Time) error {
	project := c.largest
	for n, search := range searches {
		if time.Now().After(until) {
			return c.out.Encode(map[string]any{"line": "stopped", "n": n})
		}
		for _, arm := range meaningVectorFormArms {
			for _, one := range []bool{false, true} {
				s, parameters := c.server(1), c.parameters("")
				if one {
					parameters.Project = project
				}
				q := s.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, nil, time.Now().Add(time.Minute), c.identity)
				q.setVector(ctx, search.Vector)
				depth := q.walkDepth(arm)
				for _, walk := range []struct {
					name           string
					untested, bits bool
					rows           int
				}{{"today", false, false, depth}, {"bare", true, false, depth}, {"reserve", true, false, depth + depth/meaningUntestedReserve}, {"bits", true, true, depth + depth/meaningUntestedReserve}} {
					item := &meaningItem{kind: meaningWalkItem, arm: arm, project: project, untested: walk.untested}
					statement := q.statement(item)
					arguments, sql := q.itemArguments(statement, item), statement.sql
					arguments[statement.first+1] = walk.rows
					if walk.bits {
						sql = strings.Replace(sql, "v.owner_id as meaning_owner", "v.owner_id as meaning_owner, encode(bit_send(v."+arm.graph.Column+"), 'hex') as meaning_bits", 1)
					}
					best, size := time.Duration(0), 0
					for range 3 {
						tx, err := s.BeginMeaningRead(ctx, parameters, time.Minute)
						if err != nil {
							return copyAt("begin", err)
						}
						_, err = tx.Exec(ctx, "set local hnsw.ef_search = "+q.walkSearch(arm)+"; set local enable_sort = off")
						var flag bool
						var rows string
						started := time.Now()
						if err == nil {
							err = tx.QueryRow(ctx, sql, arguments...).Scan(&flag, &rows)
						}
						took := time.Since(started)
						_ = tx.Rollback(ctx)
						if err != nil {
							return copyAt("walk", err)
						}
						if best == 0 || took < best {
							best = took
						}
						size = len(rows)
					}
					if err := c.out.Encode(map[string]any{"line": "walk", "n": n, "arm": arm.graph.Key, "walk": walk.name, "rows": walk.rows, "ms": copyMS(best), "bytes": size}); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// ReadCopySearches reads at most count searches over all projects and count in one from the two files.
func ReadCopySearches(vectors, args string, count int) ([]CopySearch, error) {
	projects := map[string]string{}
	if err := copyLines(args, func(line []byte) error {
		var row struct {
			ID      string `json:"id"`
			Project string `json:"project"`
		}
		err := json.Unmarshal(line, &row)
		projects[row.ID] = row.Project
		return err
	}); err != nil {
		return nil, copyAt("arguments", err)
	}
	var all, one []CopySearch
	if err := copyLines(vectors, func(line []byte) error {
		var row struct {
			ID     string    `json:"id"`
			Vector []float32 `json:"vector"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		project, known := projects[row.ID]
		switch {
		case !known || len(row.Vector) != 1536:
		case project == "":
			all = append(all, CopySearch{ID: row.ID, Vector: row.Vector})
		default:
			one = append(one, CopySearch{ID: row.ID, Project: project, Vector: row.Vector})
		}
		return nil
	}); err != nil {
		return nil, copyAt("vectors", err)
	}
	var searches []CopySearch
	for index := range count {
		if index < len(all) {
			searches = append(searches, all[index])
		}
		if index < len(one) {
			searches = append(searches, one[index])
		}
	}
	return searches, nil
}

func copyLines(path string, read func([]byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 1<<20), 1<<24)
	for lines.Scan() {
		if err := read(lines.Bytes()); err != nil {
			return err
		}
	}
	return lines.Err()
}
