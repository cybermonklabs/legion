package main

// loadgen graph-walkable: whether each meaning graph a search walks is one it may walk now. Past a
// kind's bound of copies, Dispatch's search walks a project's partition of meaning_vectors only
// through the partition's graph, and only where a prewarm pass recorded that graph as read into
// shared buffers in the server's current start; otherwise it skips the project. A run's warm-up
// starts once every such graph is walkable, and its measured window is read at both edges
// (pg-statements -meaning-graphs). This package cannot link Dispatch's store, so the SQL below
// holds the store's definitions, each named where it is copied.

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// meaningVectorKinds are the kinds meaning_vectors holds copies of: the five
// public.meaning_vectors_sync copies (Dispatch's migration 20261212052520_meaning_vectors), of which
// the search's meaning arms ask for some.
var meaningVectorKinds = []string{"ask_part", "comment_block", "document_block", "issue", "message_block"}

// meaningBound is one kind's exact-read bound in a Dispatch build: a partition is large, and a
// search walks its graph rather than reading the kind exactly, where it holds more copies of the
// kind than Bound (LargeWhen ">") or at least Bound (">="). loadgen meaning-bounds reads each kind's
// from the build's source.
type meaningBound struct {
	Bound     int64  `json:"bound"`
	LargeWhen string `json:"large_when"`
}

// The comparisons of meaningBound.LargeWhen.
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

// meaningBoundsFlag is -bound: each kind's bound as KIND>N or KIND>=N, repeated or comma-separated,
// as loadgen meaning-bounds prints them. A kind is named once.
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

// errMeaningKindUnbounded refuses a reading of a catalog that holds copies of a kind it was given
// no bound for: such a partition could be judged neither large nor not.
var errMeaningKindUnbounded = errors.New("the catalog holds copies of a kind with no -bound")

// The store's SQL, as internal/dispatch/store holds it. meaningVectorGraphOf is
// store.MeaningVectorGraphOf("c", "x") with store.MeaningVectorGraphSuffix ("_hnsw",
// meaning_vectors_indexes.go): x is the graph of the partition c. meaningVectorGraphIndexSQL is
// store.meaningVectorGraphIndexSQL and meaningVectorReadableSQL store.searchIndexReadable
// (search_indexes.go). meaningVectorResidentSQL is store.meaningVectorResidentSQL
// (meaning_vectors_residency.go). meaningVectorStatsCopiesSQL is meaningVectorReachSQL's count of the
// kind k.kind from the partition c's statistics, capped at k.cap (one past the kind's bound) as the
// store caps it at one past its bound, null where c has none.
const (
	meaningVectorGraphOf       = `x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'`
	meaningVectorGraphIndexSQL = `join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid`
	meaningVectorReadableSQL   = `i.indisvalid and i.indisready and i.indislive`
	meaningVectorResidentSQL   = `exists (select from public.meaning_vectors_residency r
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

// meaningGraphsSQL reads each partition of public.meaning_vectors: its name and its graph's, whether
// it is the default partition, the project it is named for as meaningVectorReachSQL finds a
// project's partition (in public, named public.meaning_vectors_partition_name of its key), its
// graph's catalogue state and residency, the residency row of the partition whatever it names, the
// epochs table's row, both relations' current files, the graph's size, and the statistics count of
// each kind at $1, capped at its cap at $2. It locks no partition: it reads the catalogue and the
// residency tables, and pg_relation_size holds the graph's AccessShareLock only while it reads the
// graph's size.
const meaningGraphsSQL = `select format('%I.%I', n.nspname, c.relname), format('%I.%I', n.nspname, c.relname || '_hnsw'),
       c.oid = pt.partdefid,
       (select p.key from public.projects p
         where n.nspname = 'public' and c.relname = public.meaning_vectors_partition_name(p.key)
         order by p.key limit 1),
       x.oid is not null, coalesce(x.indisvalid, false), coalesce(x.indisready, false), coalesce(x.indislive, false),
       coalesce(x.readable, false), ` + meaningVectorResidentSQL + `,
       rr.read_at, rr.partition_filenode, rr.graph_oid, rr.graph_filenode, rr.epoch::text,
       ee.epoch::text, ee.server_started, ee.server_started = pg_postmaster_start_time(),
       pg_relation_filenode(c.oid), x.oid, pg_relation_filenode(x.oid), pg_relation_size(x.oid),
       array(select ` + meaningVectorStatsCopiesSQL + `
               from unnest($1::text[], $2::bigint[]) with ordinality as k(kind, cap, o) order by k.o)
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace
  join pg_partitioned_table pt on pt.partrelid = h.inhparent
  left join lateral (select x.oid, i.indisvalid, i.indisready, i.indislive, ` + meaningVectorReadableSQL + ` as readable
                       from pg_class x ` + meaningVectorGraphIndexSQL + `
                      where ` + meaningVectorGraphOf + `) x on true
  left join public.meaning_vectors_residency rr on rr.partition_oid = c.oid
  left join public.meaning_vectors_residency_epochs ee on true
 where h.inhparent = 'public.meaning_vectors'::regclass
 order by 1`

// meaningVectorUnpartitionedSQL is each project with no partition of its own, whose copies the
// default partition holds: meaningVectorReachSQL finds no partition for it and counts its copies.
const meaningVectorUnpartitionedSQL = `select p.key from public.projects p
 where not exists (select from pg_inherits h
                     join pg_class c on c.oid = h.inhrelid
                     join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
                    where h.inhparent = 'public.meaning_vectors'::regclass
                      and c.relname = public.meaning_vectors_partition_name(p.key))
 order by 1`

// meaningVectorCountSQL is meaningVectorReachSQL's count where it reads no statistics: each
// project's copies at $1 of each kind at $2, capped at its cap at $3 (one past its bound), of which
// it answers the most for each kind. It reads the one partition it names, so it locks no other.
func meaningVectorCountSQL(partition string) string {
	return `select k.kind, max((select count(*) from (select from only ` + partition + ` v
                                   where v.project_key = p.key and v.kind = k.kind limit k.cap) n))
  from unnest($1::text[]) as p(key) cross join unnest($2::text[], $3::bigint[]) as k(kind, cap)
 group by k.kind`
}

// meaningGraphsReading is one reading of every meaning graph at Bounds, each kind's. ReadAt and
// ServerStarted are the database's clock and pg_postmaster_start_time(); a reading that failed holds
// the harness's clock and no ServerStarted. Unmeasured says why a reading holds no graph, and such a
// reading holds nothing walkable.
type meaningGraphsReading struct {
	ReadAt        time.Time               `json:"read_at"`
	ServerStarted *time.Time              `json:"server_started"`
	Bounds        map[string]meaningBound `json:"bounds"`
	Graphs        []meaningGraph          `json:"graphs"`
	// AllLargeWalkable: every graph whose partition is large is walkable.
	AllLargeWalkable bool `json:"all_large_walkable"`
	// AllValidResident: every graph that is valid, ready and live is resident, whatever its size.
	AllValidResident bool   `json:"all_valid_resident"`
	Unmeasured       string `json:"unmeasured,omitempty"`
}

// meaningGraph is one partition of meaning_vectors and its graph. Copies holds each kind's copies,
// capped at one past the kind's bound, from CopiesFrom: "statistics", "count", or "none" for a partition no
// project's search reads. Bytes is the graph's pg_relation_size, nil where it has none. ReadAt is
// the residency row's where the graph is resident; Why says why it is not walkable.
type meaningGraph struct {
	Partition  string           `json:"partition"`
	Graph      string           `json:"graph"`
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
}

// meaningGraphRow is one row of meaningGraphsSQL beyond what the reading keeps: the facts its
// copies and its Why are judged from.
type meaningGraphRow struct {
	isDefault, readable bool
	project             *string
	stats               []*int64
	// The partition's residency row, nil where it has none, and the epochs table's row.
	rowPartitionFile, rowGraphOID, rowGraphFile *uint32
	rowEpoch, epoch                             *string
	epochStarted                                *time.Time
	epochOfThisStart                            *bool
	// The partition's and the graph's current files.
	partitionFile, graphOID, graphFile *uint32
}

// readMeaningGraphs reads every partition of public.meaning_vectors and its graph on conn, the
// copies of each kind judged by that kind's bound in bounds. A kind bounds names no bound for is
// counted only far enough to tell whether a partition holds it, and a catalog that holds it is
// refused (errMeaningKindUnbounded), naming the kind and the partitions.
func readMeaningGraphs(ctx context.Context, conn *pgx.Conn, bounds map[string]meaningBound) (meaningGraphsReading, error) {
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
		var g meaningGraph
		var f meaningGraphRow
		if err := rows.Scan(&g.Partition, &g.Graph, &f.isDefault, &f.project,
			&g.Present, &g.Valid, &g.Ready, &g.Live, &f.readable, &g.Resident,
			&g.ReadAt, &f.rowPartitionFile, &f.rowGraphOID, &f.rowGraphFile, &f.rowEpoch,
			&f.epoch, &f.epochStarted, &f.epochOfThisStart,
			&f.partitionFile, &f.graphOID, &f.graphFile, &g.Bytes, &f.stats); err != nil {
			rows.Close()
			return r, err
		}
		if !g.Resident {
			g.ReadAt = nil
		} else {
			g.ReadAt = new(g.ReadAt.UTC())
		}
		r.Graphs = append(r.Graphs, g)
		facts = append(facts, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, err
	}

	var unpartitioned []string
	unbounded := map[string][]string{}
	r.AllLargeWalkable, r.AllValidResident = true, true
	for i := range r.Graphs {
		g, f := &r.Graphs[i], facts[i]
		switch {
		case f.project != nil && f.stats[0] != nil:
			g.CopiesFrom, g.Copies = "statistics", map[string]int64{}
			for k, kind := range meaningVectorKinds {
				g.Copies[kind] = *f.stats[k]
			}
		case f.project != nil:
			g.CopiesFrom = "count"
			if g.Copies, err = countMeaningVectors(ctx, conn, g.Partition, []string{*f.project}, caps); err != nil {
				return r, err
			}
		case f.isDefault:
			if unpartitioned == nil {
				if unpartitioned, err = unpartitionedProjects(ctx, conn); err != nil {
					return r, err
				}
			}
			g.CopiesFrom = "count"
			if g.Copies, err = countMeaningVectors(ctx, conn, g.Partition, unpartitioned, caps); err != nil {
				return r, err
			}
		default:
			g.CopiesFrom, g.Copies = "none", map[string]int64{}
		}
		for kind, n := range g.Copies {
			b, ok := bounds[kind]
			switch {
			case !ok && n > 0:
				unbounded[kind] = append(unbounded[kind], g.Partition)
			case ok:
				g.Large = g.Large || b.large(n)
			}
		}
		g.Walkable = f.readable && g.Resident
		if !g.Walkable {
			g.Why = meaningGraphWhy(*g, f, started)
		}
		if g.Large && !g.Walkable {
			r.AllLargeWalkable = false
		}
		if f.readable && !g.Resident {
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

// unpartitionedProjects is the key of each project whose copies the default partition holds,
// never nil.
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

// countMeaningVectors is each kind's copies in partition, the most of any of projects', each capped
// at its cap in caps, aligned with meaningVectorKinds (meaningVectorCountSQL); a kind no project
// holds counts 0.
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

// meaningGraphWhy says why g, which is not walkable, is not: the first of the graph's absence, its
// catalogue state, and what its partition's residency row names against the current files and the
// server's start.
func meaningGraphWhy(g meaningGraph, f meaningGraphRow, started time.Time) string {
	files := func(n *uint32) string {
		if n == nil {
			return "none"
		}
		return fmt.Sprint(*n)
	}
	switch {
	case !g.Present:
		return "no index " + g.Graph + " on the partition"
	case !g.Valid:
		return "its graph is not valid (pg_index.indisvalid): a concurrent build has not finished, or a drop has begun"
	case !g.Ready:
		return "its graph is not ready (pg_index.indisready)"
	case !g.Live:
		return "its graph is not live (pg_index.indislive): a drop has begun"
	case f.rowEpoch == nil:
		return "no residency row names the partition: no prewarm pass has recorded it"
	case f.epoch == nil:
		return "its residency row is of epoch " + *f.rowEpoch + ", and meaning_vectors_residency_epochs holds no epoch"
	case *f.rowEpoch != *f.epoch:
		return "its residency row is of epoch " + *f.rowEpoch + ", not the current epoch " + *f.epoch
	case f.epochOfThisStart == nil || !*f.epochOfThisStart:
		return fmt.Sprintf("its residency row's epoch %s is of the server's start at %s, not of its current start at %s",
			*f.epoch, f.epochStarted.UTC().Format(time.RFC3339Nano), started.Format(time.RFC3339Nano))
	case files(f.rowPartitionFile) != files(f.partitionFile):
		return fmt.Sprintf("its residency row names the partition's file %s, and its file is now %s", files(f.rowPartitionFile), files(f.partitionFile))
	case files(f.rowGraphOID) != files(f.graphOID):
		return fmt.Sprintf("its residency row names graph %s, and the graph is now %s", files(f.rowGraphOID), files(f.graphOID))
	case files(f.rowGraphFile) != files(f.graphFile):
		return fmt.Sprintf("its residency row names the graph's file %s, and its file is now %s", files(f.rowGraphFile), files(f.graphFile))
	}
	return "no residency row names the partition's and the graph's current files in the server's current start"
}

// unmeasuredMeaningGraphs is a reading at bounds that failed with err, at the harness's clock.
func unmeasuredMeaningGraphs(bounds map[string]meaningBound, err error) meaningGraphsReading {
	return meaningGraphsReading{ReadAt: time.Now().UTC(), Bounds: bounds, Graphs: []meaningGraph{}, Unmeasured: err.Error()}
}

// meaningGraphsAt is db's reading at bounds, or a reading unmeasured with its error, so a reading
// that failed never stops the watcher that takes it.
func meaningGraphsAt(ctx context.Context, db pgStatsDB, bounds map[string]meaningBound) meaningGraphsReading {
	r, err := db.meaningGraphs(ctx, bounds)
	if err != nil {
		return unmeasuredMeaningGraphs(bounds, err)
	}
	return r
}

// graphWalkableOut is -wait's file: its last reading, when the large graphs were walkable, and
// Series, each reading's step towards it. GaveUp names what ended a wait that did not see them
// walkable (graphWaitTimeout and the others). LargeGraphBytes and ColdReadBytesPerS are set where
// the wait ended walkable with a large graph (coldReadRate). LastProgressAt and StallAfter are set
// where -stall-log bounds the wait (prewarmLastProgress). refusal ends a wait that may not go on, a
// catalog holding a kind with no bound, and the command then writes no file.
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

// graphWalkableStep is one reading of a wait: how many graphs were large, how many of those were
// resident in the server's current start, and those resident graphs' bytes summed. Unmeasured is
// the reading's, where it holds no graph.
type graphWalkableStep struct {
	ReadAt             time.Time `json:"read_at"`
	Large              int       `json:"large"`
	LargeResident      int       `json:"large_resident"`
	LargeResidentBytes int64     `json:"large_resident_bytes"`
	Unmeasured         string    `json:"unmeasured,omitempty"`
}

// graphWalkableStepOf is r's step: its large graphs, and those of them resident.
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

// What ended a wait that gave up: -timeout, a signal, -deadline, -stall-after with no progress in
// -stall-log, or a -stall-log it cannot read.
const (
	graphWaitTimeout  = "timeout"
	graphWaitSignal   = "signal"
	graphWaitLate     = "late"
	graphWaitStalled  = "stalled"
	graphWaitStallLog = "stall-log"
)

// The exit statuses of a command that gives up or refuses other than 1, the status of a void: a
// late wait, which a replay starting then would end too late for, and a fault of the run, which is
// no reading of the graphs: a stall log it cannot read, or a catalog holding a kind with no bound.
const (
	graphWaitLateStatus      = 3
	graphWalkableFaultStatus = 4
)

// graphWaitOptions are -wait's settings: each kind's bound, the time between two readings, and the
// bounds it gives up at, each unset where zero.
type graphWaitOptions struct {
	bounds     map[string]meaningBound
	interval   time.Duration
	timeout    time.Duration
	deadline   time.Time
	stallLog   string
	stallAfter time.Duration
}

// waitForLargeGraphs reads every interval until each large graph is walkable. A reading of no large
// graph ends the wait at once: each partition is then read exactly. The wait gives up after
// opt.timeout, at a reading past opt.deadline, at a reading opt.stallAfter past the prewarm's last
// progress in opt.stallLog (the later of the wait's start and prewarmLastProgress), at once where
// opt.stallLog cannot be read, or when ctx ends, and stops at once, with refusal, at a reading of a
// kind with no bound. walkable_at is the newest residency row's read_at among the large graphs, or,
// where none is, the reading's read_at.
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

// prewarmLastProgress is the time, as the line gives it, of the newest line of the prewarm log at
// path that read (readPrewarmLog): a pass-end line that read blocks, or a session line that read
// sequential or probe bytes; nil where it holds none or does not exist yet. A last line with no
// newline, which cluster.sh may still be writing, is not read.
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

// largeGraphsWalkableAt answers when r's large graphs were walkable, and whether they are: the
// newest of their residency rows' read_at, or r's read_at where no graph is large. An
// unmeasured reading is never walkable.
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

// coldReadRate is the bytes of graphs' large graphs summed, and those bytes over seconds, the
// seconds from the server's start to their newest residency row: the rate at which a cold start
// read them. Both are nil where no graph is large, and the rate where seconds is not above 0.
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

// graphWaitRefusal names what held a wait that gave up: each large graph that is not walkable, the
// kinds that make it large and why it is not walkable, or why the last reading is unmeasured, under
// the bound that ended it, whose exit status it carries where it is not 1.
func graphWaitRefusal(out graphWalkableOut, opt graphWaitOptions) error {
	if out.GaveUp == graphWaitStallLog {
		return exitStatusError{graphWalkableFaultStatus, fmt.Errorf("-stall-log %s cannot be read, so the wait cannot tell a prewarm that stalled, at reading %d: %s", opt.stallLog, out.Readings, out.StallLogError)}
	}
	var cold []string
	if out.Unmeasured != "" {
		cold = append(cold, "the last reading is unmeasured: "+out.Unmeasured)
	}
	for _, g := range out.Graphs {
		if g.Large && !g.Walkable {
			cold = append(cold, fmt.Sprintf("%s (%s, large by %s): %s", g.Graph, g.Partition, largeKinds(g, out.Bounds), g.Why))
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

// largeKinds names each kind that makes g large: its copies, its comparison and its bound.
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
	wait := fs.Bool("wait", false, "read every -interval until each large graph is walkable, then write the last reading with no_large_graph, walkable_at, seconds_from_start and readings; give up at the first of -timeout, -deadline and -stall-after, at least one of which it needs")
	timeout := fs.Duration("timeout", 0, "with -wait, how long to read before giving up, gave_up timeout and exit 1; 0 sets no such bound")
	interval := fs.Duration("interval", 5*time.Second, "with -wait, how long between two readings")
	deadline := fs.String("deadline", "", "with -wait, an RFC 3339 time: a reading past it, with a large graph not walkable, gives up late, exit 3 (default: none)")
	stallLog := fs.String("stall-log", "", "with -wait, the file of the Dispatch pods' prewarm lines that goes on growing during the wait, in the form loadgen prewarm-rate reads: a reading -stall-after past the prewarm's last progress gives up stalled, exit 1 (default: none)")
	stallAfter := fs.Duration("stall-after", 30*time.Minute, "with -stall-log, how long the prewarm may go without a pass that read blocks")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen graph-walkable -pg-file <path> -out <file> -bound <KIND>N|KIND>=N>... [-wait [-timeout <duration>] [-deadline <RFC 3339 time>] [-stall-log <file> [-stall-after <duration>]] [-interval <duration>]]")
		_, _ = fmt.Fprintln(fs.Output(), `Reads whether a Dispatch search may walk each partition's meaning graph now, as Dispatch's store
judges it (internal/dispatch/store/meaning_vectors_residency.go, whose SQL this command copies):
  - each partition of public.meaning_vectors (pg_inherits) and its graph, the index on it in its
    namespace named after it with _hnsw (store.MeaningVectorGraphOf);
  - each kind's copies as meaningVectorReachSQL counts them, capped at its -bound and one more:
    a project's own partition (in public, named public.meaning_vectors_partition_name of its
    key) from its statistics (pg_class.reltuples times the kind's share in pg_stats) where it
    has them, otherwise counted; the default partition counted for each project with no
    partition of its own, the most of any one project; any other partition, which no project's
    search reads, counts nothing. A partition is large where some kind's copies are above its
    -bound (KIND>N) or at least it (KIND>=N): short of it a search reads the kind exactly. Each
    kind's bound and comparison are the server build's, which loadgen meaning-bounds reads from
    its source; the command holds none of its own. A catalog holding copies of a kind -bound
    names no bound for is refused, naming the kind and its partitions, with exit 4 and no file;
  - the graph's pg_index valid, ready and live (store.searchIndexReadable);
  - resident: a row of public.meaning_vectors_residency names the partition's and the graph's
    current files (pg_relation_filenode) under the epoch of public.meaning_vectors_residency_epochs
    whose server_started is pg_postmaster_start_time() (store.meaningVectorResidentSQL);
  - walkable: present, valid, ready, live and resident. A large partition whose graph is not
    walkable makes a search skip its project.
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
A signal ends the wait with gave_up "signal", exit 1.

The file's fields:
  read_at (the database's clock), server_started (pg_postmaster_start_time()), bounds (each
  kind's bound and large_when, ">" or ">="), graphs,
  all_large_walkable (every large graph walkable; true where none is large),
  all_valid_resident (every valid, ready and live graph resident, large or not) and, where the
  reading holds no graph, unmeasured (why: no meaning_vectors, no residency tables, or the
  reading's error); an unmeasured reading holds nothing walkable.
  Each graphs entry has partition and graph (schema-qualified), copies_from ("statistics",
  "count" or "none"), copies (by kind), large, bytes (the graph's pg_relation_size, null
  where it has none), present, valid, ready, live, resident, read_at (its residency row's,
  null where not resident), walkable and, where not walkable, why.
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
  ("timeout", "late", "stalled", "stall-log" or "signal") and, for "stall-log",
  stall_log_error. The large graphs still cold are the last reading's graphs entries that are
  large and not walkable.`)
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

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Each reading opens a connection of its own, so a wait reads on across a restart of the server.
	read := func(ctx context.Context) (meaningGraphsReading, error) {
		ctx, cancel := context.WithTimeout(ctx, pgReadTimeout)
		defer cancel()
		db, err := openPGStats(ctx, pg)
		if err != nil {
			return meaningGraphsReading{}, err
		}
		defer db.close()
		return db.meaningGraphs(ctx, bounds)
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
	opt := graphWaitOptions{bounds: bounds, interval: *interval, timeout: *timeout, deadline: deadlineAt, stallLog: *stallLog, stallAfter: *stallAfter}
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

// logMeaningGraphs writes one line for each graph of r and why r is unmeasured.
func logMeaningGraphs(lg *log.Logger, r meaningGraphsReading) {
	if r.Unmeasured != "" {
		lg.Printf("unmeasured: %s", r.Unmeasured)
	}
	for _, g := range r.Graphs {
		line := fmt.Sprintf("%s: copies %v (%s), large %t, walkable %t", g.Partition, g.Copies, g.CopiesFrom, g.Large, g.Walkable)
		if g.Why != "" {
			line += ": " + g.Why
		}
		lg.Print(line)
	}
}
