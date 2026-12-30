package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var meaningVectorKinds = []string{"ask_part", "comment_block", "document_block", "issue", "message_block"}

type meaningBound struct {
	Bound     int64  `json:"bound"`
	LargeWhen string `json:"large_when"`
}

type meaningGraphKindRecord struct {
	Key       string `json:"key"`
	Column    string `json:"column"`
	Predicate string `json:"predicate"`
	Bound     int64  `json:"bound"`
	LargeWhen string `json:"large_when"`
}

type meaningGraphKinds map[string]meaningGraphKindRecord

func (k meaningGraphKinds) bounds() map[string]meaningBound {
	b := make(map[string]meaningBound, len(k))
	for kind, r := range k {
		b[kind] = meaningBound{Bound: r.Bound, LargeWhen: r.LargeWhen}
	}
	return b
}

func readMeaningGraphKindsFile(path string, bounds meaningBoundsFlag) (meaningGraphKinds, error) {
	if path == "" {
		return nil, errors.New("-graph-kinds is required: loadgen meaning-bounds -out's record of each kind's key, column, predicate and bound, which matches each graph to its kind")
	}
	var r struct {
		Bounds meaningGraphKinds `json:"bounds"`
	}
	if err := readJSONFile(path, &r); err != nil {
		return nil, fmt.Errorf("-graph-kinds %s: %w", path, err)
	}
	for kind, k := range r.Bounds {
		b, ok := bounds[kind]
		switch {
		case k.Key == "" || k.Column == "":
			return nil, fmt.Errorf("-graph-kinds %s gives %s no key or no column, so no graph can be matched to it", path, kind)
		case !ok || b != (meaningBound{Bound: k.Bound, LargeWhen: k.LargeWhen}):
			return nil, fmt.Errorf("-graph-kinds %s bounds %s at %s%d, which no -bound gives", path, kind, k.LargeWhen, k.Bound)
		}
	}
	if len(r.Bounds) != len(bounds) {
		return nil, fmt.Errorf("-graph-kinds %s holds %d kinds and -bound %d", path, len(r.Bounds), len(bounds))
	}
	return r.Bounds, nil
}

var meaningPredicateKind = regexp.MustCompile(`^\(?\s*kind\s*=\s*'([a-z_]+)'(?:::text)?\s*\)?$`)

func (k meaningGraphKinds) match(column, predicate string, lone bool) (kind, why string) {
	if predicate != "" {
		if m := meaningPredicateKind.FindStringSubmatch(predicate); m != nil {
			if r, ok := k[m[1]]; ok && r.Column == column {
				return m[1], ""
			}
		}
		return meaningGraphKindUnknown, fmt.Sprintf("its predicate %s on %s matches no kind of -graph-kinds", predicate, column)
	}
	var found []string
	for kind, r := range k {
		if r.Predicate == "" && r.Column == column {
			found = append(found, kind)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], ""
	case lone:
		return meaningGraphKindAll, ""
	}
	return meaningGraphKindUnknown, fmt.Sprintf("it has no predicate, and its key %s matches %d unfiltered kinds of -graph-kinds beside other graphs of its partition", column, len(found))
}

const (
	meaningLargeAbove   = ">"
	meaningLargeAtLeast = ">="
)

func (b meaningBound) large(copies int64) bool {
	if b.LargeWhen == meaningLargeAtLeast {
		return copies >= b.Bound
	}
	return copies > b.Bound
}

type meaningBoundsFlag map[string]meaningBound

func (f meaningBoundsFlag) String() string {
	kinds := slices.Sorted(maps.Keys(f))
	items := make([]string, 0, len(kinds))
	for _, k := range kinds {
		items = append(items, k+f[k].LargeWhen+strconv.FormatInt(f[k].Bound, 10))
	}
	return strings.Join(items, ",")
}

// Set reads one -bound value. Its refusals name no part of the value, as every setter's
// (safeFlagDiagnostic).
func (f meaningBoundsFlag) Set(v string) error {
	for _, item := range strings.Split(v, ",") {
		kind, n, ok := strings.Cut(item, ">")
		if !ok || kind == "" {
			return errors.New("each bound is KIND>N or KIND>=N")
		}
		when := meaningLargeAbove
		if rest, atLeast := strings.CutPrefix(n, "="); atLeast {
			when, n = meaningLargeAtLeast, rest
		}
		bound, err := strconv.ParseInt(n, 10, 64)
		switch {
		case !slices.Contains(meaningVectorKinds, kind):
			return fmt.Errorf("a kind is not one that meaning_vectors holds (%s)", strings.Join(meaningVectorKinds, ", "))
		case err != nil || bound < 0:
			return errors.New("a bound is not a whole number of 0 or more")
		}
		if _, twice := f[kind]; twice {
			return errors.New("a kind is bound twice")
		}
		f[kind] = meaningBound{Bound: bound, LargeWhen: when}
	}
	return nil
}

var errMeaningKindUnbounded = errors.New("the catalog holds copies of a kind with no -bound")

var errMeaningGraphKindUnknown = errors.New("an HNSW graph of the catalog matches no kind of -graph-kinds")

const (
	meaningVectorResidentSQL = `exists (select from public.meaning_vectors_residency r
         join public.meaning_vectors_residency_epochs e on e.epoch = r.epoch and e.server_started = pg_postmaster_start_time()
        where r.partition_oid = c.oid and r.partition_filenode = pg_relation_filenode(c.oid)
          and r.graph_oid = x.oid and r.graph_filenode = pg_relation_filenode(x.oid))`
	meaningVectorStatsCopiesSQL = `(select least(round(c.reltuples * f.frequency), k.cap)::bigint
            from pg_stats s
            cross join lateral (select coalesce((select m.frequency
                                                   from unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(value, frequency)
                                                  where m.value = k.kind), 0) as frequency) f
           where c.oid is not null and c.reltuples >= 0
             and s.schemaname = 'public' and s.tablename = c.relname and s.attname = 'kind')`
)

const meaningGraphsSQL = `with parts as materialized (
  select c.oid, c.relname, c.reltuples, format('%I.%I', n.nspname, c.relname) as name, c.oid = pt.partdefid as is_default,
         (select p.key from public.projects p
           where n.nspname = 'public' and c.relname = public.meaning_vectors_partition_name(p.key)
           order by p.key limit 1) as project
    from pg_inherits h
    join pg_class c on c.oid = h.inhrelid
    join pg_namespace n on n.oid = c.relnamespace
    join pg_partitioned_table pt on pt.partrelid = h.inhparent
   where h.inhparent = 'public.meaning_vectors'::regclass)
select c.name, c.is_default, c.project,
       array(select ` + meaningVectorStatsCopiesSQL + `
               from unnest($1::text[], $2::bigint[]) with ordinality as k(kind, cap, o) order by k.o),
       pg_relation_filenode(c.oid),
       x.name, pg_relation_filenode(x.oid), pg_relation_size(x.oid), x.key_column, x.predicate,
       ` + meaningVectorResidentSQL + `,
       rr.read_at, rr.partition_filenode, rr.graph_filenode, rr.epoch::text,
       ee.epoch::text, ee.server_started, ee.server_started = pg_postmaster_start_time()
  from parts c
  left join lateral (select x.oid, format('%I.%I', xn.nspname, x.relname) as name,
                            pg_get_indexdef(x.oid, 1, true) as key_column,
                            coalesce(pg_get_expr(i.indpred, i.indrelid), '') as predicate
                       from pg_index i
                       join pg_class x on x.oid = i.indexrelid
                       join pg_namespace xn on xn.oid = x.relnamespace
                       join pg_am am on am.oid = x.relam
                     where i.indrelid = c.oid and am.amname = 'hnsw'
                       and i.indisvalid and i.indisready and i.indislive) x on true
  left join public.meaning_vectors_residency rr on rr.graph_oid = x.oid
  left join public.meaning_vectors_residency_epochs ee on true
 order by 1, 6`

const meaningVectorUnpartitionedSQL = `select p.key from public.projects p
 where not ` + store.HiddenProjectSQL + `
   and not exists (select from pg_inherits h
                     join pg_class c on c.oid = h.inhrelid
                     join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
                    where h.inhparent = 'public.meaning_vectors'::regclass
                      and c.relname = public.meaning_vectors_partition_name(p.key))
 order by 1`

func meaningVectorCountSQL(partition string) string {
	return `select k.kind, max((select count(*) from (select from only ` + partition + ` v
                                   where v.project_key = p.key and v.kind = k.kind limit k.cap) n))
  from unnest($1::text[]) as p(key) cross join unnest($2::text[], $3::bigint[]) as k(kind, cap)
 group by k.kind`
}

type meaningGraphsReading struct {
	ReadAt           time.Time               `json:"read_at"`
	ServerStarted    *time.Time              `json:"server_started"`
	Bounds           map[string]meaningBound `json:"bounds"`
	Graphs           []meaningGraph          `json:"graphs"`
	AllLargeWalkable bool                    `json:"all_large_walkable"`
	AllValidResident bool                    `json:"all_valid_resident"`
	Unmeasured       string                  `json:"unmeasured,omitempty"`
}

type meaningGraph struct {
	Partition  string           `json:"partition"`
	Graph      string           `json:"graph"`
	Kind       string           `json:"kind"`
	KindKey    string           `json:"kind_key,omitempty"`
	Bound      *meaningBound    `json:"bound"`
	Column     string           `json:"column"`
	Predicate  string           `json:"predicate"`
	CopiesFrom string           `json:"copies_from"`
	Copies     map[string]int64 `json:"copies"`
	Large      bool             `json:"large"`
	Bytes      *int64           `json:"bytes"`
	Present    bool             `json:"present"`
	Valid      bool             `json:"valid"`
	Ready      bool             `json:"ready"`
	Live       bool             `json:"live"`
	Resident   bool             `json:"resident"`
	ReadAt     *time.Time       `json:"read_at"`
	Walkable   bool             `json:"walkable"`
	Why        string           `json:"why,omitempty"`
	Unmeasured string           `json:"unmeasured,omitempty"`
}

type meaningGraphRow struct {
	partition                      string
	isDefault                      bool
	project                        *string
	stats                          []*int64
	partitionFile                  *uint32
	graph, column, predicate       *string
	graphFile                      *uint32
	bytes                          *int64
	resident                       bool
	readAt                         *time.Time
	rowPartitionFile, rowGraphFile *uint32
	rowEpoch, epoch                *string
	epochStarted                   *time.Time
	epochOfThisStart               *bool
}

func readMeaningGraphs(ctx context.Context, conn *pgx.Conn, kinds meaningGraphKinds) (meaningGraphsReading, error) {
	bounds := kinds.bounds()
	r := meaningGraphsReading{Bounds: bounds, Graphs: []meaningGraph{}}
	caps := make([]int64, len(meaningVectorKinds))
	for i, kind := range meaningVectorKinds {
		caps[i] = 1
		if b, ok := bounds[kind]; ok {
			caps[i] = b.Bound + 1
		}
	}
	var started time.Time
	var vectors, residency bool
	if err := conn.QueryRow(ctx, `select clock_timestamp(), pg_postmaster_start_time(),
  to_regclass('public.meaning_vectors') is not null,
  to_regclass('public.meaning_vectors_residency') is not null and to_regclass('public.meaning_vectors_residency_epochs') is not null`).
		Scan(&r.ReadAt, &started, &vectors, &residency); err != nil {
		return r, err
	}
	r.ReadAt, started = r.ReadAt.UTC(), started.UTC()
	r.ServerStarted = &started
	switch {
	case !vectors:
		r.Unmeasured = "the database holds no public.meaning_vectors, so it has no meaning graph"
		return r, nil
	case !residency:
		r.Unmeasured = "the database holds no public.meaning_vectors_residency and public.meaning_vectors_residency_epochs (Dispatch's migration 20261221080933_meaning_vectors_residency), so no graph is recorded as read into shared buffers"
		return r, nil
	}

	rows, err := conn.Query(ctx, meaningGraphsSQL, meaningVectorKinds, caps)
	if err != nil {
		return r, err
	}
	var facts []meaningGraphRow
	for rows.Next() {
		var f meaningGraphRow
		if err := rows.Scan(&f.partition, &f.isDefault, &f.project, &f.stats, &f.partitionFile,
			&f.graph, &f.graphFile, &f.bytes, &f.column, &f.predicate, &f.resident,
			&f.readAt, &f.rowPartitionFile, &f.rowGraphFile, &f.rowEpoch,
			&f.epoch, &f.epochStarted, &f.epochOfThisStart); err != nil {
			rows.Close()
			return r, err
		}
		facts = append(facts, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, err
	}

	var unpartitioned []string
	unbounded := map[string][]string{}
	r.AllLargeWalkable, r.AllValidResident = true, true
	for start := 0; start < len(facts); {
		end := start + 1
		for end < len(facts) && facts[end].partition == facts[start].partition {
			end++
		}
		f := facts[start]
		var copies map[string]int64
		copiesFrom := "count"
		switch {
		case f.project != nil && f.stats[0] != nil:
			copiesFrom, copies = "statistics", map[string]int64{}
			for k, kind := range meaningVectorKinds {
				copies[kind] = *f.stats[k]
			}
		case f.project != nil:
			if copies, err = countMeaningVectors(ctx, conn, f.partition, []string{*f.project}, caps); err != nil {
				return r, err
			}
		case f.isDefault:
			if unpartitioned == nil {
				if unpartitioned, err = unpartitionedProjects(ctx, conn); err != nil {
					return r, err
				}
			}
			if copies, err = countMeaningVectors(ctx, conn, f.partition, unpartitioned, caps); err != nil {
				return r, err
			}
		default:
			copiesFrom, copies = "none", map[string]int64{}
		}
		for _, kind := range slices.Sorted(maps.Keys(copies)) {
			if _, ok := bounds[kind]; !ok && copies[kind] > 0 {
				unbounded[kind] = append(unbounded[kind], f.partition)
			}
		}
		r.Graphs = append(r.Graphs, partitionMeaningGraphs(facts[start:end], kinds, copiesFrom, copies, started)...)
		start = end
	}
	for _, g := range r.Graphs {
		if g.Kind == meaningGraphKindUnknown || g.Large && !g.Walkable {
			r.AllLargeWalkable = false
		}
		if g.Present && !g.Resident {
			r.AllValidResident = false
		}
	}
	if len(unbounded) > 0 {
		var named []string
		for _, kind := range slices.Sorted(maps.Keys(unbounded)) {
			named = append(named, fmt.Sprintf("%s (in %s)", kind, strings.Join(unbounded[kind], ", ")))
		}
		return r, fmt.Errorf("%w: %s", errMeaningKindUnbounded, strings.Join(named, "; "))
	}
	return r, nil
}

func partitionMeaningGraphs(rows []meaningGraphRow, kinds meaningGraphKinds, copiesFrom string, copies map[string]int64, started time.Time) []meaningGraph {
	bounds := kinds.bounds()
	var present []meaningGraphRow
	for _, f := range rows {
		if f.graph != nil {
			present = append(present, f)
		}
	}
	of := func(kind string) (*meaningBound, string, map[string]int64, bool) {
		switch kind {
		case meaningGraphKindAll:
			large := false
			for k, n := range copies {
				if b, ok := bounds[k]; ok && b.large(n) {
					large = true
				}
			}
			return nil, "", copies, large
		case meaningGraphKindUnknown:
			return nil, "", copies, false
		}
		b := bounds[kind]
		return &b, kinds[kind].Key, map[string]int64{kind: copies[kind]}, b.large(copies[kind])
	}
	partition := rows[0].partition
	if len(present) == 0 {
		_, _, c, large := of(meaningGraphKindAll)
		return []meaningGraph{{Partition: partition, Kind: meaningGraphKindAll, CopiesFrom: copiesFrom, Copies: c, Large: large,
			Why: "no valid, ready and live HNSW index on the partition"}}
	}
	var out []meaningGraph
	covered := map[string]bool{}
	for _, f := range present {
		kind, unknown := kinds.match(*f.column, *f.predicate, len(present) == 1)
		b, key, c, large := of(kind)
		g := meaningGraph{Partition: partition, Graph: *f.graph, Kind: kind, KindKey: key, Bound: b, Column: *f.column, Predicate: *f.predicate,
			CopiesFrom: copiesFrom, Copies: c, Large: large, Bytes: f.bytes, Present: true, Valid: true, Ready: true, Live: true,
			Resident: f.resident, Walkable: f.resident, Unmeasured: unknown}
		if f.resident && f.readAt != nil {
			g.ReadAt = new(f.readAt.UTC())
		} else {
			g.Why = meaningGraphWhy(f, started)
		}
		covered[kind] = true
		out = append(out, g)
	}
	if covered[meaningGraphKindAll] {
		return out
	}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		if covered[kind] || copies[kind] == 0 {
			continue
		}
		b, key, c, large := of(kind)
		out = append(out, meaningGraph{Partition: partition, Kind: kind, KindKey: key, Bound: b, CopiesFrom: copiesFrom, Copies: c, Large: large,
			Why: "no valid, ready and live HNSW index of kind " + kind + " on the partition"})
	}
	return out
}

func unpartitionedProjects(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, meaningVectorUnpartitionedSQL)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if keys == nil {
		keys = []string{}
	}
	return keys, err
}

func countMeaningVectors(ctx context.Context, conn *pgx.Conn, partition string, projects []string, caps []int64) (map[string]int64, error) {
	copies := make(map[string]int64, len(meaningVectorKinds))
	for _, kind := range meaningVectorKinds {
		copies[kind] = 0
	}
	rows, err := conn.Query(ctx, meaningVectorCountSQL(partition), projects, meaningVectorKinds, caps)
	if err != nil {
		return nil, fmt.Errorf("counting the copies of %s: %w", partition, err)
	}
	var kind string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &n}, func() error {
		copies[kind] = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("counting the copies of %s: %w", partition, err)
	}
	return copies, nil
}

func meaningGraphWhy(f meaningGraphRow, started time.Time) string {
	files := func(n *uint32) string {
		if n == nil {
			return "none"
		}
		return fmt.Sprint(*n)
	}
	switch {
	case f.rowEpoch == nil:
		return "no residency row names the graph: no prewarm pass has recorded it"
	case f.epoch == nil:
		return "its residency row is of epoch " + *f.rowEpoch + ", and meaning_vectors_residency_epochs holds no epoch"
	case *f.rowEpoch != *f.epoch:
		return "its residency row is of epoch " + *f.rowEpoch + ", not the current epoch " + *f.epoch
	case f.epochOfThisStart == nil || !*f.epochOfThisStart:
		return fmt.Sprintf("its residency row's epoch %s is of the server's start at %s, not of its current start at %s",
			*f.epoch, f.epochStarted.UTC().Format(time.RFC3339Nano), started.Format(time.RFC3339Nano))
	case files(f.rowPartitionFile) != files(f.partitionFile):
		return fmt.Sprintf("its residency row names the partition's file %s, and its file is now %s", files(f.rowPartitionFile), files(f.partitionFile))
	case files(f.rowGraphFile) != files(f.graphFile):
		return fmt.Sprintf("its residency row names the graph's file %s, and its file is now %s", files(f.rowGraphFile), files(f.graphFile))
	}
	return "no residency row names the partition's and the graph's current files in the server's current start"
}

func unknownMeaningGraphs(r meaningGraphsReading) error {
	var named []string
	for _, g := range r.Graphs {
		if g.Kind == meaningGraphKindUnknown {
			named = append(named, g.Graph+": "+g.Unmeasured)
		}
	}
	if len(named) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", errMeaningGraphKindUnknown, strings.Join(named, "; "))
}

func unmeasuredMeaningGraphs(bounds map[string]meaningBound, err error) meaningGraphsReading {
	return meaningGraphsReading{ReadAt: time.Now().UTC(), Bounds: bounds, Graphs: []meaningGraph{}, Unmeasured: err.Error()}
}

func meaningGraphsAt(ctx context.Context, db pgStatsDB, kinds meaningGraphKinds) meaningGraphsReading {
	r, err := db.meaningGraphs(ctx, kinds)
	if err != nil {
		return unmeasuredMeaningGraphs(kinds.bounds(), err)
	}
	return r
}

type graphWalkableOut struct {
	meaningGraphsReading
	NoLargeGraph      bool                `json:"no_large_graph"`
	WalkableAt        *time.Time          `json:"walkable_at"`
	SecondsFromStart  *float64            `json:"seconds_from_start"`
	LargeGraphBytes   *int64              `json:"large_graph_bytes"`
	ColdReadBytesPerS *float64            `json:"cold_read_bytes_per_s"`
	LastProgressAt    *time.Time          `json:"last_progress_at"`
	StallAfter        *string             `json:"stall_after"`
	Readings          int                 `json:"readings"`
	Series            []graphWalkableStep `json:"series"`
	GaveUp            string              `json:"gave_up,omitempty"`
	StallLogError     string              `json:"stall_log_error,omitempty"`
	refusal           error
}

type graphWalkableStep struct {
	ReadAt             time.Time `json:"read_at"`
	Large              int       `json:"large"`
	LargeResident      int       `json:"large_resident"`
	LargeResidentBytes int64     `json:"large_resident_bytes"`
	Unmeasured         string    `json:"unmeasured,omitempty"`
}

func graphWalkableStepOf(r meaningGraphsReading) graphWalkableStep {
	s := graphWalkableStep{ReadAt: r.ReadAt, Unmeasured: r.Unmeasured}
	for _, g := range r.Graphs {
		if !g.Large {
			continue
		}
		s.Large++
		if g.Resident {
			s.LargeResident++
			s.LargeResidentBytes += derefOr(g.Bytes)
		}
	}
	return s
}

const (
	graphWaitTimeout     = "timeout"
	graphWaitSignal      = "signal"
	graphWaitLate        = "late"
	graphWaitStalled     = "stalled"
	graphWaitStallLog    = "stall-log"
	graphWaitUnknownKind = "unknown-kind"
	graphWaitUnmeasured  = "unmeasured"
)

const (
	graphWaitLateStatus           = 3
	graphWalkableFaultStatus      = 4
	graphWalkableUnmeasuredStatus = 5
)

type graphWaitOptions struct {
	bounds        map[string]meaningBound
	interval      time.Duration
	timeout       time.Duration
	deadline      time.Time
	stallLog      string
	stallAfter    time.Duration
	imageMigrated bool
}

func waitForLargeGraphs(ctx context.Context, read func(context.Context) (meaningGraphsReading, error), opt graphWaitOptions, lg *log.Logger) graphWalkableOut {
	waitCtx, cancel := ctx, context.CancelFunc(func() {})
	if opt.timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, opt.timeout)
	}
	defer cancel()
	gaveUp := func() string {
		if ctx.Err() != nil {
			return graphWaitSignal
		}
		return graphWaitTimeout
	}
	out := graphWalkableOut{Series: []graphWalkableStep{}}
	if opt.stallLog != "" {
		out.LastProgressAt, out.StallAfter = new(time.Now().UTC()), new(opt.stallAfter.String())
	}
	for {
		r, err := read(waitCtx)
		if err != nil && waitCtx.Err() != nil && out.Readings > 0 {
			out.GaveUp = gaveUp()
			return out
		}
		out.Readings++
		if errors.Is(err, errMeaningKindUnbounded) {
			out.refusal = err
			return out
		}
		if err != nil {
			lg.Printf("reading %d failed: %v", out.Readings, err)
			r = unmeasuredMeaningGraphs(opt.bounds, err)
		}
		out.meaningGraphsReading = r
		out.Series = append(out.Series, graphWalkableStepOf(r))
		if opt.imageMigrated && r.Unmeasured == "not measured: this server keeps no such record" {
			out.GaveUp = graphWaitUnmeasured
			return out
		}
		if unknownErr := unknownMeaningGraphs(r); unknownErr != nil {
			out.GaveUp = graphWaitUnknownKind
			return out
		}
		if at, ok := largeGraphsWalkableAt(r); ok {
			seconds := at.Sub(*r.ServerStarted).Seconds()
			out.WalkableAt, out.SecondsFromStart = &at, &seconds
			out.LargeGraphBytes, out.ColdReadBytesPerS = coldReadRate(r.Graphs, seconds)
			out.NoLargeGraph = out.LargeGraphBytes == nil
			return out
		}
		if !opt.deadline.IsZero() && r.ReadAt.After(opt.deadline) {
			out.GaveUp = graphWaitLate
			return out
		}
		if opt.stallLog != "" {
			progress, err := prewarmLastProgress(opt.stallLog)
			if err != nil {
				out.GaveUp, out.StallLogError = graphWaitStallLog, err.Error()
				return out
			}
			if progress != nil && progress.After(*out.LastProgressAt) {
				out.LastProgressAt = progress
			}
			if r.ReadAt.After(out.LastProgressAt.Add(opt.stallAfter)) {
				out.GaveUp = graphWaitStalled
				return out
			}
		}
		timer := time.NewTimer(opt.interval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			out.GaveUp = gaveUp()
			return out
		case <-timer.C:
		}
	}
}

func prewarmLastProgress(path string) (*time.Time, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l, err := readPrewarmLog(bytes.NewReader(data[:bytes.LastIndexByte(data, '\n')+1]), prewarmBlockBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var newest *time.Time
	progress := func(read bool, at time.Time) {
		if read && (newest == nil || at.After(*newest)) {
			newest = new(at.UTC())
		}
	}
	for _, p := range l.passes {
		progress(p.Blocks > 0, p.Time)
	}
	for _, s := range l.sessions {
		progress(s.SequentialBytes+s.ProbeBytes > 0, s.Time)
	}
	return newest, nil
}

func largeGraphsWalkableAt(r meaningGraphsReading) (time.Time, bool) {
	if r.Unmeasured != "" || !r.AllLargeWalkable {
		return time.Time{}, false
	}
	var newest time.Time
	for _, g := range r.Graphs {
		if g.Large && g.ReadAt.After(newest) {
			newest = *g.ReadAt
		}
	}
	if newest.IsZero() {
		return r.ReadAt, true
	}
	return newest, true
}

func coldReadRate(graphs []meaningGraph, seconds float64) (*int64, *float64) {
	var total *int64
	for _, g := range graphs {
		if g.Large {
			total = new(derefOr(total) + derefOr(g.Bytes))
		}
	}
	if total == nil || seconds <= 0 {
		return total, nil
	}
	return total, new(float64(*total) / seconds)
}

func graphWaitRefusal(out graphWalkableOut, opt graphWaitOptions) error {
	if out.GaveUp == graphWaitUnmeasured {
		return exitStatusError{graphWalkableUnmeasuredStatus, errors.New(out.Unmeasured)}
	}
	if out.GaveUp == graphWaitStallLog {
		return exitStatusError{graphWalkableFaultStatus, fmt.Errorf("-stall-log %s cannot be read, so the wait cannot tell a prewarm that stalled, at reading %d: %s", opt.stallLog, out.Readings, out.StallLogError)}
	}
	if out.GaveUp == graphWaitUnknownKind {
		return exitStatusError{graphWalkableFaultStatus, unknownMeaningGraphs(out.meaningGraphsReading)}
	}
	var cold []string
	if out.Unmeasured != "" {
		cold = append(cold, "the last reading is unmeasured: "+out.Unmeasured)
	}
	for _, g := range out.Graphs {
		if g.Large && !g.Walkable {
			cold = append(cold, fmt.Sprintf("%s (%s, large by %s): %s", shapeColdGraphLabel(g.Partition, g.Graph, g.Kind), g.Partition, largeKinds(g, out.Bounds), g.Why))
		}
	}
	var until string
	switch out.GaveUp {
	case graphWaitTimeout:
		until = "within -timeout " + opt.timeout.String()
	case graphWaitLate:
		until = "by -deadline " + opt.deadline.Format(time.RFC3339)
	case graphWaitStalled:
		until = fmt.Sprintf("before the prewarm stalled: its last progress (%s) was at %s, more than -stall-after %s before the reading at %s",
			opt.stallLog, out.LastProgressAt.Format(time.RFC3339Nano), opt.stallAfter, out.ReadAt.Format(time.RFC3339Nano))
	default:
		until = "before a signal stopped the wait"
	}
	err := fmt.Errorf("the large meaning graphs were not all walkable %s, after %d readings: %s", until, out.Readings, strings.Join(cold, "; "))
	if out.GaveUp == graphWaitLate {
		return exitStatusError{graphWaitLateStatus, err}
	}
	return err
}

func largeKinds(g meaningGraph, bounds map[string]meaningBound) string {
	var kinds []string
	for _, kind := range meaningVectorKinds {
		if b, ok := bounds[kind]; ok && b.large(g.Copies[kind]) {
			kinds = append(kinds, fmt.Sprintf("%s %d %s %d", kind, g.Copies[kind], b.LargeWhen, b.Bound))
		}
	}
	return strings.Join(kinds, ", ")
}

func runGraphWalkable(args []string) error {
	fs := newCommandFlagSet("graph-walkable", "", "")
	pgFile := fs.String("pg-file", "", "file holding the database's Postgres URL, so no password reaches the command line (required)")
	out := fs.String("out", "", "where the JSON is written (required)")
	bounds := meaningBoundsFlag{}
	fs.Var(bounds, "bound", "a kind's exact-read bound, KIND>N (large above N copies) or KIND>=N (large at N or more), repeated or comma-separated, one for each kind the catalog holds, as loadgen meaning-bounds prints them from the server's build (no default)")
	graphKindsFile := fs.String("graph-kinds", "", "loadgen meaning-bounds -out's JSON record of each kind's key, column, predicate and bound, used to match catalog HNSW indexes to kinds (required)")
	copyMeta := fs.String("copy-meta", "", "the reused copy.json; its image_migrated record selects live-schema compatibility, without a version flag")
	wait := fs.Bool("wait", false, "read every -interval until each large graph is walkable, then write the last reading with no_large_graph, walkable_at, seconds_from_start and readings; give up at the first of -timeout, -deadline and -stall-after, at least one of which it needs")
	timeout := fs.Duration("timeout", 0, "with -wait, how long to read before giving up, gave_up timeout and exit 1; 0 sets no such bound")
	interval := fs.Duration("interval", 5*time.Second, "with -wait, how long between two readings")
	deadline := fs.String("deadline", "", "with -wait, an RFC 3339 time: a reading past it, with a large graph not walkable, gives up late, exit 3 (default: none)")
	stallLog := fs.String("stall-log", "", "with -wait, the file of the Dispatch pods' prewarm lines that goes on growing during the wait, in the form loadgen prewarm-rate reads: a reading -stall-after past the prewarm's last progress gives up stalled, exit 1 (default: none)")
	stallAfter := fs.Duration("stall-after", 30*time.Minute, "with -stall-log, how long the prewarm may go without a pass that read blocks")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen graph-walkable -pg-file <path> -out <file> -bound <KIND>N|KIND>=N>... -graph-kinds <file> [-wait [-timeout <duration>] [-deadline <RFC 3339 time>] [-stall-log <file> [-stall-after <duration>]] [-interval <duration>]]")
		_, _ = fmt.Fprintln(fs.Output(), `Reads whether a Dispatch search may walk each partition's meaning graphs now, as Dispatch's store
judges it (internal/dispatch/store/meaning_vectors_residency.go):
  - each partition of public.meaning_vectors (pg_inherits) and every usable (indisvalid,
    indisready, indislive) HNSW index on it (by access method amname = 'hnsw'), matched to a kind
    of -graph-kinds by its predicate and key column (unknown when unmatched; a partition's lone
    unfiltered index that matches no unfiltered kind stays "all");
  - each kind's copies as meaningVectorReachSQL counts them, capped at its -bound and one more:
    a project's own partition (in public, named public.meaning_vectors_partition_name of its
    key) from its statistics (pg_class.reltuples times the kind's share in pg_stats) where it
    has them, otherwise counted; the default partition counted for each project with no
    partition of its own, the most of any one project, but for no project that the server hides
    (store.HiddenProjectSQL), which gets no partition, so that a wait for its graph would never
    end; any other partition, which no project's search reads, counts nothing. A graph is large where its kind's copies (or some kind's copies
    for an "all" graph) are above its -bound (KIND>N) or at least it (KIND>=N): short of it a
    search reads the kind exactly. Each kind's bound and comparison are the server build's, which
    loadgen meaning-bounds reads from its source; the command holds none of its own. A catalog
    holding copies of a kind -bound
    names no bound for is refused, naming the kind and its partitions, with exit 4 and no file;
  - the graph's pg_index valid, ready and live (store.searchIndexReadable);
  - resident: a row of public.meaning_vectors_residency names the partition's and the graph's
    current files (pg_relation_filenode) under the epoch of public.meaning_vectors_residency_epochs
    whose server_started is pg_postmaster_start_time() (store.meaningVectorResidentSQL);
  - walkable: present, valid, ready, live and resident. A large graph that is not walkable makes a
    search skip its slice.
Without -wait it takes one reading, writes it and exits 0. With -wait it reads every -interval
until each large graph is walkable, writes the last reading with walkable_at, the newest read_at
of the large graphs' residency rows, and exits 0. Where no graph is large, the first reading ends
the wait with no_large_graph true and walkable_at that reading's read_at. A reading that fails is
unmeasured with its error, and the wait reads again. The wait gives up at the first of its bounds,
of which it needs at least one, writing the last reading with walkable_at null and gave_up, and
naming each large graph that is not walkable and why:
  - -timeout: once it has read that long; gave_up "timeout", exit 1.
  - -deadline: at a reading whose read_at is past that time; gave_up "late", exit 3, so a
    caller tells a replay that would start too late from a void. cluster.sh sets it, for the
    measured replay's wait alone, to the dump's snapshot plus 24 hours, after which that replay
    may not start.
  - -stall-log: at a reading whose read_at is more than -stall-after past the prewarm's last
    progress, the later of the wait's start and the time of the newest line of the file that
    ends a pass and read blocks above 0 (a pass-end line as loadgen prewarm-rate reads it, by the
    line's own time); gave_up "stalled", exit 1, naming that last progress too. The file is read
    again at each reading: a file that does not exist yet holds no line, and a last line with no
    newline yet is not read. A file that cannot be read, or a pass-end line that prewarm-rate's
    reader refuses, ends the wait at once with gave_up "stall-log" and stall_log_error, exit 4.
An HNSW graph matching no kind of -graph-kinds ends the wait at once with gave_up "unknown-kind",
exit 4. A signal ends the wait with gave_up "signal", exit 1.

The file's fields:
  read_at (the database's clock), server_started (pg_postmaster_start_time()), bounds (each
  kind's bound and large_when, ">" or ">="), graphs,
  all_large_walkable (every large graph walkable; true where none is large),
  all_valid_resident (every valid, ready and live graph resident, large or not) and, where the
  reading holds no graph, unmeasured (why: no meaning_vectors, no residency tables, or the
  reading's error); an unmeasured reading holds nothing walkable.
  Each graphs entry has partition, graph (schema-qualified, "" when missing), kind (vector kind,
  "all" or "unknown"), kind_key (when matched to one kind), bound (that kind's bound, null for
  "all" or "unknown"), column, predicate, copies_from ("statistics", "count" or "none"), copies
  (by kind), large, bytes (the graph's pg_relation_size, null where it has none), present, valid,
  ready, live, resident, read_at (its residency row's, null where not resident), walkable,
  where not walkable why, and where kind is "unknown" unmeasured.
  With -wait it also has no_large_graph, walkable_at and seconds_from_start (walkable_at less
  server_started; both null where the wait gave up), large_graph_bytes (the large graphs'
  bytes summed at the last reading) and cold_read_bytes_per_s (large_graph_bytes over
  seconds_from_start: the cold read rate from the server's start to the newest record; both
  null where no graph is large or the wait gave up, and the rate where seconds_from_start is
  not above 0), readings (how many it took), series (one entry per reading: read_at, large
  (large graphs), large_resident (those of them resident in the server's current
  start), large_resident_bytes (their bytes summed) and, for a reading that holds no graph,
  unmeasured), last_progress_at and stall_after (the prewarm's last progress at the last
  reading, and -stall-after; both null without -stall-log) and, where it gave up, gave_up
  ("timeout", "late", "stalled", "stall-log", "unknown-kind" or "signal") and, for "stall-log",
  stall_log_error. The large graphs still cold are the last reading's graphs entries that are
  large and not walkable.`)
		_, _ = fmt.Fprintln(fs.Output(), "With -copy-meta naming an image-migrated copy, absent residency ends the wait at its first reading with gave_up unmeasured and exit 5: not measured: this server keeps no such record. It never records such a graph warm.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	var waitOnly string
	stallAfterGiven := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "timeout", "interval", "deadline", "stall-log", "stall-after":
			waitOnly = f.Name
		}
		stallAfterGiven = stallAfterGiven || f.Name == "stall-after"
	})
	var deadlineAt time.Time
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case pg == "":
		return errors.New("-pg-file is required: the file holding the database's Postgres URL")
	case *out == "":
		return errors.New("-out is required: where the reading is written")
	case len(bounds) == 0:
		return errors.New("-bound is required: each kind's exact-read bound, as loadgen meaning-bounds prints them from the server's build")
	case !*wait && waitOnly != "":
		return fmt.Errorf("-%s is a bound of -wait, which is not given", waitOnly)
	case *wait && *timeout <= 0 && *deadline == "" && *stallLog == "":
		return errors.New("-wait needs at least one of -timeout, -deadline or -stall-log, the bounds it gives up at")
	case *timeout < 0:
		return fmt.Errorf("-timeout must not be below 0, not %s", *timeout)
	case *interval <= 0:
		return fmt.Errorf("-interval must be above 0, not %s", *interval)
	case stallAfterGiven && *stallLog == "":
		return errors.New("-stall-after bounds the progress in -stall-log, which is not given")
	case *stallAfter <= 0:
		return fmt.Errorf("-stall-after must be above 0, not %s", *stallAfter)
	}
	if *deadline != "" {
		var err error
		if deadlineAt, err = time.Parse(time.RFC3339, *deadline); err != nil {
			return fmt.Errorf("-deadline %q is not an RFC 3339 time", *deadline)
		}
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg-file's %s is not a Postgres URL", redactPG(pg))
	}
	kinds, err := readMeaningGraphKindsFile(*graphKindsFile, bounds)
	if err != nil {
		return err
	}
	imageMigrated := false
	if *copyMeta != "" {
		raw, err := readCopyMeta(*copyMeta)
		if err != nil {
			return err
		}
		var copy struct {
			ImageMigrated bool `json:"image_migrated"`
		}
		if err := json.Unmarshal(raw, &copy); err != nil {
			return fmt.Errorf("-copy-meta: %w", err)
		}
		imageMigrated = copy.ImageMigrated
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	read := func(ctx context.Context) (meaningGraphsReading, error) {
		ctx, cancel := context.WithTimeout(ctx, pgReadTimeout)
		defer cancel()
		db, err := openPGStats(ctx, pg)
		if err != nil {
			return meaningGraphsReading{}, err
		}
		defer db.close()
		r, err := db.meaningGraphs(ctx, kinds)
		if imageMigrated && strings.HasPrefix(r.Unmeasured, "the database holds no public.meaning_vectors_residency and public.meaning_vectors_residency_epochs") {
			r.Unmeasured = "not measured: this server keeps no such record"
		}
		return r, err
	}
	lg := newLogger("graph-walkable")
	if !*wait {
		r, err := read(ctx)
		if errors.Is(err, errMeaningKindUnbounded) {
			return exitStatusError{graphWalkableFaultStatus, err}
		}
		if err != nil {
			return err
		}
		if err := writeIndentedJSON(*out, r); err != nil {
			return err
		}
		logMeaningGraphs(lg, r)
		lg.Printf("wrote %s: all_large_walkable %t, all_valid_resident %t", *out, r.AllLargeWalkable, r.AllValidResident)
		return nil
	}
	opt := graphWaitOptions{bounds: bounds, interval: *interval, timeout: *timeout, deadline: deadlineAt, stallLog: *stallLog, stallAfter: *stallAfter, imageMigrated: imageMigrated}
	f := waitForLargeGraphs(ctx, read, opt, lg)
	if f.refusal != nil {
		return exitStatusError{graphWalkableFaultStatus, f.refusal}
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	logMeaningGraphs(lg, f.meaningGraphsReading)
	if f.WalkableAt == nil {
		return graphWaitRefusal(f, opt)
	}
	lg.Printf("wrote %s: walkable at %s, %.1f s after the server's start, after %d readings (no large graph: %t)",
		*out, f.WalkableAt.Format(time.RFC3339Nano), *f.SecondsFromStart, f.Readings, f.NoLargeGraph)
	return nil
}

func logMeaningGraphs(lg *log.Logger, r meaningGraphsReading) {
	if r.Unmeasured != "" {
		lg.Printf("unmeasured: %s", r.Unmeasured)
	}
	for _, g := range r.Graphs {
		line := fmt.Sprintf("%s (%s): copies %v (%s), large %t, walkable %t", shapeColdGraphLabel(g.Partition, g.Graph, g.Kind), g.Kind, g.Copies, g.CopiesFrom, g.Large, g.Walkable)
		if g.Why != "" {
			line += ": " + g.Why
		}
		lg.Print(line)
	}
}
