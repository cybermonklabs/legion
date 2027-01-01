package searchkit

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// MeaningPrewarmScope is what the prewarm reads into shared buffers for each graph before it
// records the graph warm (DISPATCH_MEANING_PREWARM_SCOPE).
type MeaningPrewarmScope int

const (
	// MeaningPrewarmGraphs reads the graphs, each partition's heap and btrees, its primary key
	// among them, and the owner tables' keys a walk probes (store.ReadMeaningVectorPrewarmSet).
	// The owner rows those probes reach and the vectors' TOAST are read on demand.
	MeaningPrewarmGraphs MeaningPrewarmScope = iota
	// MeaningPrewarmRerank reads everything a search reads: also each partition's TOAST relation
	// and its index, which the rerank and the exact reads detoast, and the owner rows a walk probes
	// (meaningVectorRowsSQL). It serves a database whose cache holds them all.
	MeaningPrewarmRerank
)

// String is the scope as DISPATCH_MEANING_PREWARM_SCOPE names it and the pass line writes it.
func (s MeaningPrewarmScope) String() string {
	if s == MeaningPrewarmRerank {
		return "rerank"
	}
	return "graphs"
}

// MeaningVectorPrewarm is what the prewarm reads (Scope) and how many sessions of each worker
// process read it at once, each on a connection of its own (DISPATCH_MEANING_PREWARM_SESSIONS).
type MeaningVectorPrewarm struct {
	Scope    MeaningPrewarmScope
	Sessions int
}

// DefaultMeaningVectorPrewarm is the prewarm of a deployment that sets neither setting: one session
// in each worker process. The sessions of all worker processes together should read within a
// quarter of the disk's read IOPS and a quarter of its read throughput. On an 864 GB PD-SSD a
// session reads about 92 MB/s and a quarter of the throughput is about 172 MB/s, so one worker
// process stays within it and two do not.
var DefaultMeaningVectorPrewarm = MeaningVectorPrewarm{Scope: MeaningPrewarmGraphs, Sessions: 1}

// MeaningVectorResidency prewarms the graphs of meaning_vectors' partitions into the database's
// shared buffers, with what a walk of each reads beside it, and records each graph warm in
// meaning_vectors_residency once it has read all of it (store.RecordMeaningVectorResidency). A
// search reads that record in its own transaction (store.ReadMeaningReach): a graph built and not
// recorded is cold. Crash recovery truncates the unlogged record as it empties shared buffers, and
// a clean restart leaves an epoch of another start, so after either every graph is cold until a
// pass reads it again. Make one with NewMeaningVectorResidency.
type MeaningVectorResidency struct {
	misses             atomic.Pointer[[]metrics.GaugeSample]
	prewarmBytes       *metrics.Counter
	prewarmReadSeconds *metrics.Counter
	prewarmPasses      *metrics.Counter
	prewarm            MeaningVectorPrewarm
	clock              clock.Clock
	place              meaningPrewarmPlace
	passes             int
	passBudget         int64
	statio             map[uint32]store.MeaningGraphStatio
	unavailable        bool
}

// NewMeaningVectorResidency is a residency that has read nothing, whose passes read
// DefaultMeaningVectorPrewarm until RunMeaningVectorPrewarm gives them the deployment's.
func NewMeaningVectorResidency() *MeaningVectorResidency {
	return &MeaningVectorResidency{prewarm: DefaultMeaningVectorPrewarm, clock: clock.Real()}
}

const (
	meaningVectorPrewarmEvery = time.Minute
	meaningVectorPrewarmBound = 10 * time.Minute
	meaningVectorPrewarmRange = 2048
	meaningVectorRowsBatch    = 2000
)

const (
	meaningVectorPrewarmPassLine        = "dispatch: meaning vector prewarm session read"
	meaningVectorPrewarmFailedLine      = "dispatch: prewarming a meaning vector graph failed; its slices stay cold until a later pass reads it"
	meaningVectorPrewarmUnavailableLine = "dispatch: meaning vector graphs cannot be prewarmed: pg_prewarm is not installed and this login may not create it; every graph above its kind's exact-read bound stays cold"
	meaningVectorPrewarmReadFailedLine  = "dispatch: reading the meaning vector graphs to prewarm failed"
	meaningVectorPrewarmStaleLine       = "dispatch: a prewarmed meaning vector graph changed or the server restarted while it was read; a later pass reads it again"
	meaningVectorPrewarmFillFailedLine  = "dispatch: reading whether the meaning vector fill is done failed; the prewarm reads it again in a minute"
	meaningVectorGraphMissesLine        = "dispatch: recorded meaning vector graphs missed shared buffers since the last reading"
)

const (
	meaningPrewarmBytesMetric       = "envoy_dispatch_meaning_prewarm_bytes_total"
	meaningPrewarmReadSecondsMetric = "envoy_dispatch_meaning_prewarm_read_seconds_total"
	meaningPrewarmPassesMetric      = "envoy_dispatch_meaning_prewarm_passes_total"
)

// RunMeaningVectorPrewarm reads, every meaningVectorPrewarmEvery, whether the meaning_vectors fill
// is done, and once it is, runs a pass of residency under meaningVectorPrewarmBound, with prewarm's
// scope and sessions, and another every meaningVectorPrewarmEvery after it, until ctx ends. It runs
// whatever DISPATCH_MEANING_VECTOR_ARMS says, so a deployment's graphs are recorded warm before it
// turns the arms on.
func RunMeaningVectorPrewarm(ctx context.Context, database *store.Store, residency *MeaningVectorResidency, prewarm MeaningVectorPrewarm) {
	residency.prewarm = prewarm
	c := residency.clock
	for {
		done, err := store.ReadMeaningVectorsFillDone(ctx, database.Pool)
		if err != nil && ctx.Err() == nil {
			slog.Warn(meaningVectorPrewarmFillFailedLine, "error", err)
		}
		if done {
			break
		}
		if c.Sleep(ctx, meaningVectorPrewarmEvery) != nil {
			return
		}
	}
	for ctx.Err() == nil {
		residency.Prewarm(ctx, database, meaningVectorPrewarmBound)
		if c.Sleep(ctx, meaningVectorPrewarmEvery) != nil {
			return
		}
	}
}

// Prewarm is one pass of RunMeaningVectorPrewarm, bounded by bound. Only one goroutine calls it at
// a time.
//
// A pass reads the graphs the catalog names valid, ready and live (store.ReadMeaningVectorIndexes)
// that the database does not record warm, and for each one the set its scope names: every
// non-graph relation and the rows first, for every partition of such a graph, and then the graphs
// themselves, smallest first, so the graphs are the last pages read and stay in shared buffers
// wherever the set fits. Its sessions take block ranges of the relations and batches of the rows
// from one queue. It keeps its place in each relation and in each partition's rows across passes,
// under the epoch of the server's current start, so a set larger than one pass is read over several
// rather than started over. It records a graph as soon as its whole set has been read in this epoch,
// and reads a recorded graph again only once its file changes, as after a rebuild. Each session
// logs one line at the end of the pass, also where it read nothing.
func (r *MeaningVectorResidency) Prewarm(ctx context.Context, database *store.Store, bound time.Duration) {
	r.pass(ctx, database, bound)
}

type meaningSessionRead struct {
	session          int
	blocks           int64
	sequential       time.Duration
	probeBytes       int64
	probe            time.Duration
	windows          int64
	readBytes        int64
	readTime         time.Duration
	recorded         int
	readsUnavailable error
}

func (r *MeaningVectorResidency) pass(ctx context.Context, database *store.Store, bound time.Duration) []meaningSessionRead {
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	r.passes++
	scope := [2]string{"scope", r.prewarm.Scope.String()}
	sequential, probe := [2]string{"read", "sequential"}, [2]string{"read", "probe"}
	reads := make([]meaningSessionRead, r.prewarm.Sessions)
	for session := range reads {
		reads[session].session = session
		label := [2]string{"session", strconv.Itoa(session)}
		r.prewarmBytes.Declare(label, scope, sequential)
		r.prewarmBytes.Declare(label, scope, probe)
		r.prewarmReadSeconds.Declare(label, scope)
		r.prewarmPasses.Declare(label, scope)
	}
	left := -1
	defer func() {
		for _, read := range reads {
			session := [2]string{"session", strconv.Itoa(read.session)}
			r.prewarmBytes.Add(read.blocks*8192, session, scope, sequential)
			r.prewarmBytes.Add(read.probeBytes, session, scope, probe)
			if read.readsUnavailable == nil {
				r.prewarmReadSeconds.Add(int64(read.readTime), session, scope)
			}
			r.prewarmPasses.Inc(session, scope)
			attrs := []any{"pass", r.passes, "session", read.session, "scope", scope[1],
				"sequential_bytes", read.blocks * 8192, "sequential_seconds", read.sequential.Seconds(),
				"probe_bytes", read.probeBytes, "probe_seconds", read.probe.Seconds(),
				"graphs_recorded", read.recorded, "graphs_left", left}
			if read.readsUnavailable != nil {
				attrs = append(attrs, "read_error", read.readsUnavailable.Error())
			} else {
				attrs = append(attrs, "read_bytes", read.readBytes, "read_ms", read.readTime.Milliseconds())
			}
			slog.Info(meaningVectorPrewarmPassLine, attrs...)
		}
	}()
	epoch, err := database.MeaningVectorResidencyEpoch(bounded)
	if err != nil {
		if bounded.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return reads
	}
	if epoch != r.place.epoch {
		r.place = meaningPrewarmPlace{epoch: epoch, relations: map[uint32]meaningRelationPlace{}, rows: map[meaningRowsKey]meaningRowsPlace{}}
	}
	indexes, err := store.ReadMeaningVectorIndexes(bounded, database.Pool, nil)
	if err != nil {
		if bounded.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return reads
	}
	pass, err := r.plan(bounded, database, indexes, epoch)
	if err != nil {
		if bounded.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return reads
	}
	if len(pass.queue) > 0 {
		if err := database.EnsureMeaningVectorPrewarm(bounded); err != nil {
			if errors.Is(err, store.ErrMeaningVectorPrewarmUnavailable) {
				if !r.unavailable {
					slog.Warn(meaningVectorPrewarmUnavailableLine, "error", err)
					r.unavailable = true
				}
			} else if bounded.Err() == nil {
				slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
			}
			return reads
		}
	}
	var sessions duty.Work
	for i := range reads {
		sessions.Go(func() { reads[i] = pass.session(bounded, database, i) })
	}
	sessions.Wait()
	for _, graph := range pass.ready() {
		if pass.record(bounded, database.Pool, graph) && len(reads) > 0 {
			reads[0].recorded++
		}
	}
	r.keep(pass)
	if reach, err := store.ReadMeaningReach(ctx, database.Pool, nil, store.MeaningGraphKinds); err == nil {
		left = 0
		for _, byProject := range reach {
			for _, slice := range byProject {
				if slice.State == store.MeaningReachCold {
					left++
				}
			}
		}
	} else if ctx.Err() == nil {
		slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
	}
	r.checkMisses(ctx, database, indexes, pass)
	return reads
}

type meaningPrewarmPlace struct {
	epoch     string
	relations map[uint32]meaningRelationPlace
	rows      map[meaningRowsKey]meaningRowsPlace
}

type meaningRelationPlace struct {
	filenode uint32
	next     int64
	done     bool
}

type meaningRowsKey struct{ project, kind string }

type meaningRowsPlace struct {
	last string
	done bool
}

type meaningPrewarmPass struct {
	mu     sync.Mutex
	scope  MeaningPrewarmScope
	epoch  string
	budget int64
	queue  []meaningPrewarmWork
	at     int
	graphs []*meaningGraphWork
}

type meaningPrewarmWork struct {
	relation *meaningRelationWork
	rows     *meaningRowsWork
}

type meaningRelationWork struct {
	store.MeaningPrewarmRelation
	handed int64
	open   map[int64]bool
}

func (w *meaningRelationWork) done() bool { return w.handed >= w.Blocks && len(w.open) == 0 }

func (w *meaningRelationWork) next() int64 {
	next := w.handed
	for start := range w.open {
		next = min(next, start)
	}
	return next
}

type meaningRowsWork struct {
	key  meaningRowsKey
	arm  *meaningVectorArmKind
	last string
	busy bool
	done bool
}

type meaningGraphWork struct {
	index             store.MeaningVectorIndex
	relations         []*meaningRelationWork
	rows              *meaningRowsWork
	claimed, recorded bool
}

func (r *MeaningVectorResidency) plan(ctx context.Context, database *store.Store, indexes []store.MeaningVectorIndex, epoch string) (*meaningPrewarmPass, error) {
	pass := &meaningPrewarmPass{scope: r.prewarm.Scope, epoch: epoch, budget: math.MaxInt64}
	if r.passBudget > 0 {
		pass.budget = r.passBudget
	}
	var cold []store.MeaningVectorIndex
	partitions := map[uint32]bool{}
	for _, index := range indexes {
		if !index.Resident {
			cold = append(cold, index)
			partitions[index.Graph.PartitionOID] = true
		}
	}
	if len(cold) == 0 {
		return pass, nil
	}
	set, err := store.ReadMeaningVectorPrewarmSet(ctx, database.Pool, slices.Collect(maps.Keys(partitions)), r.prewarm.Scope == MeaningPrewarmRerank)
	if err != nil {
		return nil, err
	}
	relations := map[uint32]*meaningRelationWork{}
	relation := func(of store.MeaningPrewarmRelation) *meaningRelationWork {
		if work, ok := relations[of.OID]; ok {
			return work
		}
		work := &meaningRelationWork{MeaningPrewarmRelation: of, open: map[int64]bool{}}
		if place, ok := r.place.relations[of.OID]; ok && place.filenode == of.Filenode {
			work.handed = place.next
			if place.done {
				work.handed = work.Blocks
			}
		}
		relations[of.OID] = work
		if work.handed < work.Blocks {
			pass.queue = append(pass.queue, meaningPrewarmWork{relation: work})
		}
		return work
	}
	owners := make([]*meaningRelationWork, 0, len(set.OwnerKeys))
	for _, key := range set.OwnerKeys {
		owners = append(owners, relation(key))
	}
	byPartition := map[uint32][]*meaningRelationWork{}
	for _, partition := range set.Partitions {
		for _, of := range partition.Relations {
			byPartition[partition.OID] = append(byPartition[partition.OID], relation(of))
		}
	}
	rows := map[meaningRowsKey]*meaningRowsWork{}
	if r.prewarm.Scope == MeaningPrewarmRerank {
		for _, index := range cold {
			arm := meaningVectorFormArmOf(index.Kind)
			if arm == nil {
				continue
			}
			key := meaningRowsKey{project: index.Project, kind: arm.kind}
			if _, ok := rows[key]; ok {
				continue
			}
			place := r.place.rows[key]
			work := &meaningRowsWork{key: key, arm: arm, last: place.last, done: place.done}
			rows[key] = work
			if !work.done {
				pass.queue = append(pass.queue, meaningPrewarmWork{rows: work})
			}
		}
	}
	for _, index := range cold {
		graph := &meaningGraphWork{index: index, relations: slices.Concat(owners, byPartition[index.Graph.PartitionOID])}
		graph.relations = append(graph.relations, relation(store.MeaningPrewarmRelation{
			OID: index.Graph.OID, Filenode: index.Graph.Filenode, Blocks: index.Blocks, Name: index.Index}))
		if arm := meaningVectorFormArmOf(index.Kind); arm != nil {
			graph.rows = rows[meaningRowsKey{project: index.Project, kind: arm.kind}]
		}
		pass.graphs = append(pass.graphs, graph)
	}
	return pass, nil
}

func meaningVectorFormArmOf(key string) *meaningVectorArmKind {
	kind, ok := store.MeaningGraphKindOf(key)
	if !ok {
		return nil
	}
	for _, arm := range meaningVectorFormArms {
		if arm.kind == kind.VectorKind {
			return arm
		}
	}
	return nil
}

func (r *MeaningVectorResidency) keep(pass *meaningPrewarmPass) {
	pass.mu.Lock()
	defer pass.mu.Unlock()
	for _, item := range pass.queue {
		switch {
		case item.relation != nil:
			work := item.relation
			r.place.relations[work.OID] = meaningRelationPlace{filenode: work.Filenode, next: work.next(), done: work.done()}
		case item.rows != nil:
			r.place.rows[item.rows.key] = meaningRowsPlace{last: item.rows.last, done: item.rows.done}
		}
	}
}

func (p *meaningPrewarmPass) take() (work meaningPrewarmWork, first, last int64, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := p.at; i < len(p.queue) && p.budget > 0; i++ {
		item := p.queue[i]
		switch {
		case item.relation != nil:
			relation := item.relation
			if relation.handed >= relation.Blocks {
				if i == p.at {
					p.at++
				}
				continue
			}
			n := min(int64(meaningVectorPrewarmRange), relation.Blocks-relation.handed, p.budget)
			first = relation.handed
			relation.open[first] = true
			relation.handed += n
			p.budget -= n
			return item, first, first + n - 1, true
		case item.rows.done:
			if i == p.at {
				p.at++
			}
		case !item.rows.busy:
			item.rows.busy = true
			n := min(int64(meaningVectorRowsBatch), p.budget)
			p.budget -= n
			return item, 0, n, true
		}
	}
	return meaningPrewarmWork{}, 0, 0, false
}

func (p *meaningPrewarmPass) read(relation *meaningRelationWork, first, last, read int64, failed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if failed {
		return
	}
	delete(relation.open, first)
	if read < last-first+1 {
		relation.Blocks = min(relation.Blocks, first+read)
		relation.handed = min(relation.handed, relation.Blocks)
	}
}

func (p *meaningPrewarmPass) readRows(rows *meaningRowsWork, limit, read int64, next string, failed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rows.busy = false
	if failed {
		return
	}
	p.budget += limit - read
	if read < limit {
		rows.done = true
	}
	if read > 0 {
		rows.last = next
	}
}

func (p *meaningPrewarmPass) ready() []*meaningGraphWork {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ready []*meaningGraphWork
	for _, graph := range p.graphs {
		if graph.claimed || graph.rows != nil && !graph.rows.done {
			continue
		}
		if slices.ContainsFunc(graph.relations, func(relation *meaningRelationWork) bool { return !relation.done() }) {
			continue
		}
		graph.claimed = true
		ready = append(ready, graph)
	}
	return ready
}

func (p *meaningPrewarmPass) session(ctx context.Context, database *store.Store, number int) (read meaningSessionRead) {
	read.session = number
	var conn *pgxpool.Conn
	var startBytes int64
	var startTime time.Duration
	defer func() {
		if conn == nil {
			return
		}
		defer store.ReleaseAsNew(ctx, conn)
		if read.readsUnavailable != nil {
			return
		}
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		bytes, spent, err := store.ReadMeaningVectorPrewarmReads(closing, conn)
		if err != nil {
			read.readsUnavailable = err
			return
		}
		read.readBytes, read.readTime = bytes-startBytes, spent-startTime
	}()
	for ctx.Err() == nil {
		work, first, last, ok := p.take()
		if !ok {
			break
		}
		if conn == nil {
			acquired, err := database.Pool.Acquire(ctx)
			if err != nil {
				p.drop(work)
				if ctx.Err() == nil {
					slog.Warn(meaningVectorPrewarmFailedLine, "error", err)
				}
				break
			}
			conn = acquired
			if startBytes, startTime, err = store.ReadMeaningVectorPrewarmReads(ctx, conn); err != nil {
				read.readsUnavailable = err
			}
		}
		if work.relation != nil {
			began := time.Now()
			blocks, err := store.PrewarmMeaningVectorBlocks(ctx, conn, work.relation.OID, first, last)
			read.sequential += time.Since(began)
			read.blocks += blocks
			p.read(work.relation, first, last, blocks, err != nil)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn(meaningVectorPrewarmFailedLine, "relation", work.relation.Name, "error", err)
				}
				break
			}
		} else {
			rows, err := prewarmMeaningVectorRowsBatch(ctx, conn, work.rows.key.project, work.rows.arm, work.rows.last, last)
			read.windows += rows.windows
			read.probeBytes += rows.bytes
			read.probe += rows.took
			if rows.readsUnavailable != nil {
				read.readsUnavailable = rows.readsUnavailable
			}
			p.readRows(work.rows, last, rows.windows, rows.last, err != nil)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn(meaningVectorPrewarmFailedLine, "project", work.rows.key.project, "kind", work.rows.key.kind, "error", err)
				}
				break
			}
		}
		for _, graph := range p.ready() {
			if p.record(ctx, conn, graph) {
				read.recorded++
			}
		}
	}
	return read
}

func (p *meaningPrewarmPass) drop(work meaningPrewarmWork) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if work.rows != nil {
		work.rows.busy = false
	}
}

func (p *meaningPrewarmPass) record(ctx context.Context, q store.Queryer, graph *meaningGraphWork) bool {
	recorded, err := store.RecordMeaningVectorResidency(ctx, q, graph.index, p.epoch)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			slog.Warn(meaningVectorPrewarmFailedLine, "graph", graph.index.Index, "error", err)
		}
	case !recorded:
		slog.Warn(meaningVectorPrewarmStaleLine, "graph", graph.index.Index)
	}
	graph.recorded = recorded
	return recorded
}

type meaningRowsRead struct {
	windows          int64
	last             string
	bytes            int64
	took             time.Duration
	readsUnavailable error
}

func prewarmMeaningVectorRowsBatch(ctx context.Context, conn *pgxpool.Conn, project string, arm *meaningVectorArmKind, last string, limit int64) (meaningRowsRead, error) {
	read := meaningRowsRead{last: last}
	var before int64
	before, _, read.readsUnavailable = store.ReadMeaningVectorPrewarmReads(ctx, conn)
	began := time.Now()
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := store.SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
			return err
		}
		for _, setting := range []string{"set local enable_hashjoin = off", "set local enable_mergejoin = off", "set local statement_timeout = '60s'"} {
			if _, err := tx.Exec(ctx, setting); err != nil {
				return err
			}
		}
		var joined int64
		var next *string
		if err := tx.QueryRow(ctx, meaningVectorRowsSQL(arm), project, refs.VisibilityArg(model.Actor{}), last, limit).Scan(&read.windows, &next, &joined); err != nil {
			return err
		}
		if next != nil {
			read.last = *next
		}
		return nil
	})
	read.took = time.Since(began)
	if err != nil {
		return read, err
	}
	after, _, err := store.ReadMeaningVectorPrewarmReads(ctx, conn)
	if err != nil {
		read.readsUnavailable = err
	}
	if read.readsUnavailable == nil {
		read.bytes = after - before
	}
	return read, nil
}

func (r *MeaningVectorResidency) checkMisses(ctx context.Context, database *store.Store, indexes []store.MeaningVectorIndex, pass *meaningPrewarmPass) {
	recorded := map[uint32]store.MeaningVectorIndex{}
	for _, index := range indexes {
		if index.Resident {
			recorded[index.Graph.OID] = index
		}
	}
	for _, graph := range pass.graphs {
		if graph.recorded {
			recorded[graph.index.Graph.OID] = graph.index
		}
	}
	readings, err := store.ReadMeaningGraphStatio(ctx, database.Pool, slices.Collect(maps.Keys(recorded)))
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return
	}
	kinds := map[string]int64{}
	statio := make(map[uint32]store.MeaningGraphStatio, len(readings))
	var missed []string
	var misses, partitionMisses []int64
	for _, reading := range readings {
		statio[reading.Graph] = reading
		var since int64
		if last, ok := r.statio[reading.Graph]; ok {
			since = max(reading.IndexRead-last.IndexRead, 0)
			if partition := max(reading.HeapRead-last.HeapRead, 0); since > 0 || partition > 0 {
				missed = append(missed, recorded[reading.Graph].Index)
				misses, partitionMisses = append(misses, since), append(partitionMisses, partition)
			}
		}
		kinds[recorded[reading.Graph].Kind] += since
	}
	r.statio = statio
	samples := make([]metrics.GaugeSample, 0, len(kinds))
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"kind", kind}}, Value: kinds[kind]})
	}
	r.misses.Store(&samples)
	if len(missed) > 0 {
		slog.Info(meaningVectorGraphMissesLine, "graphs", missed, "misses", misses, "partition_misses", partitionMisses)
	}
}

// RegisterMeaningGraphMisses registers the graph-miss gauge and the prewarm's per-session counters.
func RegisterMeaningGraphMisses(registry *metrics.Registry, residency *MeaningVectorResidency) {
	residency.prewarmBytes = registry.NewCounter(meaningPrewarmBytesMetric,
		"Bytes read by meaning prewarm sessions, by session ordinal, scope and sequential or probe read")
	residency.prewarmReadSeconds = registry.NewDurationCounter(meaningPrewarmReadSecondsMetric,
		"Backend I/O read seconds of meaning prewarm sessions, by session ordinal and scope")
	residency.prewarmPasses = registry.NewCounter(meaningPrewarmPassesMetric,
		"Meaning prewarm passes, including passes that read nothing, by session ordinal and scope")
	registry.NewGaugeSetFunc("envoy_dispatch_meaning_graph_misses",
		"Blocks of the recorded meaning vector graphs read from outside shared buffers between the prewarm's last two readings, by graph kind",
		func() []metrics.GaugeSample {
			if samples := residency.misses.Load(); samples != nil {
				return *samples
			}
			return nil
		})
}
