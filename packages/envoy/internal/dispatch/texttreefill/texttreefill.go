package texttreefill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	fillLease  = "text-tree-fill"
	fillPeriod = time.Hour
)

// fillWorkers is how many of the batch's texts are read for display at once. A reading is the
// markdown parse this pass exists to spare a reader, and it is CPU the process owes its requests
// first: the pass takes a processor only where the process has one to spare, which is one worker
// on the pod the deployment's default gives it (appCpu "1", infra/gcp/dispatch.go, so
// GOMAXPROCS is 1), one on a two-core pod, and two on any pod with three cores or more - never
// more than two, which is also the number of connections its pool holds (PoolSize).
var fillWorkers = min(2, max(1, runtime.GOMAXPROCS(0)-1))

// PoolSize bounds the pool the background display tree fill reads and writes through
// (PoolPurpose). A pass reads its next batch of texts only once the batch before it has been
// stored, and stores a batch with at most two readings in flight (fillWorkers, which is fewer on a
// pod with fewer than three cores), so two connections are every connection it can use.
const PoolSize = 2

// PoolPurpose is where the background display tree fill takes its connections: the reads that take
// a batch's rows and texts by key, the count of the rows left that a pass makes as it begins, the
// inserts of the trees and the retention's detaches and drops of partitions. The fill is
// housekeeping that runs for hours - its first pass of a version ends only once every stored text
// has a tree - so on the shared pool it would hold a connection every request reads through for
// that whole time, and on the compaction pool (docs.CompactionPurpose) it would queue a document's
// fold behind a batch of markdown readings. Run opens it beside the shared pool and closes it when
// it returns. Unlike the rooms and compaction pools it is inside the nested-acquire guard, because
// the fill reaches it through a store.Pool and stores its trees through texttrees.Table, which
// takes one: the fill drains each batch's cursor before it stores anything, so it never asks for a
// second connection while it holds one. That store.Pool serves under the shared pool's decorators
// (store.WithSameDecorators). For the same reason a test process's connection budget keeps it at
// one connection at least (store.Purpose.MinSize). Its partitions are made and checked against the
// database's one set of the display-tree versions known to have a partition of text_trees, which
// Run is given (store.TextTreeVersions).
var PoolPurpose = store.Purpose{Name: "display tree fill", Size: PoolSize, MinSize: 1, Settings: map[string]string{
	"statement_timeout": strconv.FormatInt(store.StatementTimeout(StatementTimeout).Milliseconds(), 10),
}}

// StatementTimeout is the statement_timeout of every connection of the fill's pool (PoolPurpose),
// sent in each connection's startup message as a bare number of milliseconds, which Postgres holds
// each of the fill's statements to and ends with 57014 past it. The reads that take a batch's rows
// and texts by key and the inserts of the trees are each sized to take seconds (fillBatch and
// fillChunk), so one still running after a minute is one the database is too loaded to answer, and
// the pass that sent it is better ended - its next tick starts again at its cursor - than left
// holding a backend for as long as the load lasts. The count of the rows left that a pass makes as
// it begins grows with the tables instead (rowsLeft): one past the minute is logged as a warning
// and the pass goes on without it. The retention sets its own bounds: on a detach, 14 s on each
// lock wait and 55 s on the statement, set on its connection and reset to this one after it
// (store's withDetachTimeouts), and 10 min on a DROP, local to its transaction
// (store.DropTextTreePartitionsBelow). The requests' reads and stores of trees run on the shared
// pool, which this does not bound.
const StatementTimeout = time.Minute

const fillChunk = 50

var fillBatch = 1000

const progressEvery = 30 * time.Second

const (
	fillBeganMessage    = "dispatch: display tree fill began"
	fillProgressMessage = "dispatch: display tree fill progress"
)

type pacer struct {
	now    func() time.Time
	rest   func(ctx context.Context, d time.Duration) error
	logger *slog.Logger
}

func newPacer(c clock.Clock, logger *slog.Logger) pacer {
	return pacer{now: c.Now, rest: c.Sleep, logger: logger}
}

const (
	kindComment     = "comment"
	kindMessage     = "message"
	kindBroadcast   = "broadcast"
	kindAsk         = "ask"
	kindVersion     = "version"
	kindReview      = "review"
	kindResult      = "result"
	kindComponent   = "component"
	kindRisk        = graphstore.KindRisk
	kindConstraint  = graphstore.KindConstraint
	kindLens        = graphstore.KindLens
	kindInteraction = graphstore.KindInteraction
	kindLensKind    = graphstore.KindLensKind
	kindFinding     = graphstore.KindLensBlock
)

type treeSource struct {
	kind                                                     string
	columns, from, filter                                    string
	key, after                                               string
	pair                                                     bool
	scan                                                     func(rows pgx.Rows) (owner, id string, texts []string, err error)
	firstQuery, afterQuery, countFirstQuery, countAfterQuery string
}

var nodeTextAttributes = map[string][]string{
	kindRisk:        {graphstore.AttributeHeading, graphstore.AttributeEarlyWarning, graphstore.AttributePrevention},
	kindConstraint:  {graphstore.AttributeStandard, graphstore.AttributeReference, graphstore.AttributeMeasurement, graphstore.AttributeValue, graphstore.AttributeTakenWhere},
	kindLens:        {graphstore.AttributeVerdict},
	kindInteraction: {graphstore.AttributeWords},
	kindLensKind:    {graphstore.AttributeWords},
}

func nodeSource(kind string) treeSource {
	attributes := nodeTextAttributes[kind]
	quoted := make([]string, 0, len(attributes))
	for _, attribute := range attributes {
		quoted = append(quoted, "'"+attribute+"'")
	}
	keys := `array[` + strings.Join(quoted, ",") + `]::text[]`
	texts := `array(select held.value from jsonb_each_text(stored.attributes) held where held.key = any(` + keys + `) and held.value <> '')`
	return treeSource{kind: kind, columns: `'', stored.id, ` + texts, from: `graph_nodes stored`,
		filter: `stored.kind = '` + kind + `' and stored.made_at < $1 and cardinality(` + texts + `) > 0`,
		key:    `stored.id`, after: `stored.id > $2::text`, scan: scanNodeTexts}
}

func findingSource() treeSource {
	text := refs.FindingTextSQL("stored")
	filter := `stored.kind = '` + refs.BlockNodeKind + `' and stored.id in (
		select placed.from_id from graph_nodes lens
		join graph_tuples placed on placed.to_kind = '` + graphstore.KindLens + `' and placed.to_id = lens.id
		 and placed.kind = '` + graphstore.TuplePartOf + `' and placed.from_kind = '` + refs.BlockNodeKind + `'
		 and placed.to_kind <> '` + graphstore.KindValue + `'
		where lens.kind = '` + graphstore.KindLens + `'
	) and ` + graphstore.FindingIDSQL("stored.id") + ` and ` + text + ` <> '' and stored.made_at < $1`
	return treeSource{kind: kindFinding, columns: `'', stored.id, ` + text, from: `graph_nodes stored`,
		filter: filter, key: `stored.id`, after: `stored.id > $2::text`, scan: scanText}
}

func scanNodeTexts(rows pgx.Rows) (owner, id string, texts []string, err error) {
	err = rows.Scan(&owner, &id, &texts)
	return
}

var treeSources = withTreeStatements([]treeSource{
	textSource(kindComment, "comments", "body"),
	textSource(kindMessage, "messages", "body"),
	textSource(kindBroadcast, "broadcasts", "body"),
	{kind: kindAsk, columns: `'', stored.id::text, stored.question, stored.options, stored.answer, stored.resolution`,
		from: `asks stored`, filter: `stored.created_at < $1`,
		key: `stored.id`, after: `stored.id > $2::uuid`, scan: scanAsk},
	versionSource(),
	textSource(kindReview, "artifact_reviews", "reason"),
	textSource(kindResult, "check_results", "observed"),
	{kind: kindComponent, columns: `stored.project_key, stored.id, stored.prose`,
		from:   `components stored join architecture_snapshots snapshot on snapshot.id = stored.snapshot_id`,
		filter: `stored.prose <> '' and snapshot.imported_at < $1`,
		key:    `stored.project_key, stored.id`, after: `(stored.project_key, stored.id) > ($2, $3)`,
		pair: true, scan: scanText},
	nodeSource(kindRisk),
	nodeSource(kindConstraint),
	nodeSource(kindLens),
	nodeSource(kindInteraction),
	nodeSource(kindLensKind),
	findingSource(),
})

func textSource(kind, table, column string) treeSource {
	return treeSource{kind: kind, columns: `'', stored.id::text, stored.` + column, from: table + ` stored`,
		filter: `stored.` + column + ` <> '' and stored.created_at < $1`,
		key:    `stored.id`, after: `stored.id > $2::uuid`, scan: scanText}
}

func versionSource() treeSource {
	return treeSource{kind: kindVersion, columns: `'', stored.id::text, ` + versions.TextOf("stored"), from: `artifact_versions stored`,
		filter: versions.IsDocument("stored") + ` and ` + versions.DocumentSizeOf("stored") + ` > 0 and stored.created_at < $1`,
		key:    `stored.id`, after: `stored.id > $2::uuid`, scan: scanText}
}

func withTreeStatements(sources []treeSource) []treeSource {
	for at := range sources {
		source := &sources[at]
		limit := "$3"
		if source.pair {
			limit = "$4"
		}
		read := `select ` + source.columns + ` from ` + source.from + ` where ` + source.filter
		source.firstQuery = read + ` order by ` + source.key + ` limit $2`
		source.afterQuery = read + ` and ` + source.after + ` order by ` + source.key + ` limit ` + limit
		count := `select count(*) from ` + source.from + ` where ` + source.filter
		source.countFirstQuery = count
		source.countAfterQuery = count + ` and ` + source.after
	}
	return sources
}

func treeSourceAt(kind string) (int, error) {
	if kind == "" {
		return 0, nil
	}
	at := slices.IndexFunc(treeSources, func(source treeSource) bool { return source.kind == kind })
	if at < 0 {
		return 0, fmt.Errorf("the display tree fill's cursor names %q, no kind of row this build reads", kind)
	}
	return at, nil
}

func RecordBuild(ctx context.Context, pool *store.Pool, commit string) error {
	if _, err := pool.Exec(ctx, `insert into text_tree_builds (build_commit, version) values ($1, $2)
		on conflict (build_commit) do update set version = excluded.version, last_started = now()`, commit, pmdoc.DisplayTreeVersionNow()); err != nil {
		return err
	}
	return recordUnknownBuilds(ctx, pool)
}

const recordUnknownBuildsQuery = `
	insert into text_tree_builds (build_commit, version, last_started)
	select served.commit, null, max(served.started)
	  from (
	    select a.commit, a.announced_at as started from server_build_announcements a
	    union all
	    select p.commit, p.started_at from server_processes p
	     where p.heartbeat_at > now() - make_interval(secs => $1)
	  ) served
	 where not exists (select from text_tree_builds b where b.build_commit = served.commit and b.version is not null)
	 group by served.commit
	on conflict (build_commit) do update set last_started = excluded.last_started
	 where text_tree_builds.version is null and excluded.last_started > text_tree_builds.last_started`

func recordUnknownBuilds(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, recordUnknownBuildsQuery, store.OwnerLockLegacyWindow.Seconds()); err != nil {
		return fmt.Errorf("record the builds of unknown display tree version that served: %w", err)
	}
	return nil
}

// Run fills the display trees of the stored texts that have none at this build's display parser
// version, and then retains the versions retainBoundQuery keeps, once an aligned hour across every
// process that serves the database and across restarts (duty.Exclusive, fillLease), at the pace
// newPacer gives it on the wall clock, logging to the default logger. It runs until ctx ends, on a
// pool of its own beside pool (PoolPurpose) at the size budget gives it, which it closes as it
// returns, making and checking partitions against versions, the database's set of ensured versions.
//
// Its ticks are duty.RunLeased's, a ticker's of fillPeriod, the first at the moment it starts: a
// deploy that ships a parser change begins storing the new version's trees as soon as a process
// of it boots, because the pass keys on pmdoc.DisplayTreeVersionNow and finds no finished row for
// it. A pass that runs longer than the period - the first one over a filled database does, since
// it ends only when every text is stored - holds the lease for its whole length, and the ticks it
// overran are dropped. leases is required, as it is of every leased loop.
//
// A process that must not fill - DISPATCH_TEXT_TREE_FILL=off, which cmd/dispatch reads at boot -
// does not call Run. A pass it would have run is left where its cursor stands, and the next
// process that runs Run takes the batch past that cursor.
func Run(ctx context.Context, pool *store.Pool, versions *store.TextTreeVersions, budget store.Budget, leases duty.Leases, commit string) {
	ctx = poolguard.WithTransactionTracking(ctx)
	purpose := store.NewPurposePool(pool, budget.Of(PoolPurpose))
	defer purpose.Close()
	pace := newPacer(clock.Real(), slog.Default())
	duty.RunLeased(ctx, leases, fillLease, fillPeriod, duty.TickAtStart, func(ctx context.Context) {
		pass(ctx, pool, versions, purpose, pace, commit)
	})
}

// pass is one tick: the fill, and then, once the fill of this build's version has finished, the
// retention. A pass whose fill is unfinished - stopped, failed, or cut short by ctx - leaves every
// version where it is, and a version is dropped only once the version this build reads has a tree
// of every stored text. Every tick after the fill has finished runs the retention, because it is a
// deploy of another build and not this pass's own work that leaves a version behind. It works
// through purpose, under shared's decorators, and with versions, the database's set of ensured
// display-tree versions.
func pass(ctx context.Context, shared *store.Pool, versions *store.TextTreeVersions, purpose *store.PurposePool, pace pacer, commit string) {
	opened, err := purpose.Open()
	if err != nil {
		pace.logger.Error("dispatch: display tree fill could not open its pool", "error", err)
		return
	}
	fill := store.NewPool(opened, store.WithSameDecorators(shared))
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, fill, versions, version); err != nil {
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, store.ErrTextTreePartitionRepairBusy):
			pace.logger.Info("dispatch: display tree fill skipped its pass: another process holds the display tree partition key, repairing the partition of its version", "error", err, "version", version)
		default:
			pace.logger.Error("dispatch: display tree fill could not make the partition of its version", "error", err, "version", version)
		}
		return
	}
	started := pace.now()
	done, err := fillVersion(ctx, fill, versions, version, pace)
	if err != nil {
		if ctx.Err() == nil {
			pace.logger.Error("dispatch: display tree fill", "error", err, "version", version,
				"rows", done.rows, "texts", done.texts, "batches", done.batches)
		}
		return
	}
	if done.batches > 0 {
		pace.logger.Info("dispatch: display tree fill", "version", version, "rows", done.rows, "texts", done.texts,
			"batches", done.batches, "finished", done.finished, "seconds", pace.now().Sub(started).Seconds(),
			"rested_seconds", done.rested.Seconds())
	}
	if !done.finished {
		return
	}
	retained, err := retain(ctx, fill, version, commit)
	switch {
	case err != nil && ctx.Err() == nil:
		pace.logger.Error("dispatch: display tree retention", "error", err, "version", version,
			"kept_from", retained.keptFrom, "partitions", retained.dropped, "skipped", retained.skipped)
	case len(retained.dropped) > 0 || len(retained.skipped) > 0 || retained.cursors > 0:
		pace.logger.Info("dispatch: display tree retention dropped older versions",
			"version", version, "kept_from", retained.keptFrom, "partitions", retained.dropped,
			"skipped", retained.skipped, "cursors", retained.cursors)
	}
}

type filled struct {
	rows     int
	texts    int
	batches  int
	rested   time.Duration
	finished bool
}

func fillVersion(ctx context.Context, fill *store.Pool, versions *store.TextTreeVersions, version int, pace pacer) (filled, error) {
	began := pace.now()
	at, err := openCursor(ctx, fill, version)
	if err != nil {
		return filled{}, err
	}
	if at.done {
		return filled{finished: true}, nil
	}
	progress := fillProgress{pace: pace, version: version, began: began, logged: began, left: -1}
	if progress.left, err = rowsLeft(ctx, fill, at); err != nil {
		if ctx.Err() != nil {
			return filled{}, nil
		}
		pace.logger.Warn("dispatch: display tree fill could not count the rows left", "version", version, "error", err)
		progress.left = -1
	}
	pace.logger.Info(fillBeganMessage, append([]any{"version", version, "through", at.through, "kind", at.kind},
		progress.leftAttrs(0, 0)...)...)
	table := texttrees.New(fill, versions)
	var done filled
	started := began
	for {
		if ctx.Err() != nil {
			return done, nil
		}
		batch, err := fillOneBatch(ctx, fill, table, version, at)
		done.texts += batch.texts
		if err != nil {
			return done, err
		}
		done.rows += batch.rows
		done.batches++
		done.finished = batch.next.done
		ended := pace.now()
		progress.log(ended, done)
		took := ended.Sub(started)
		if err := pace.rest(ctx, took); err != nil {
			return done, nil
		}
		done.rested += took
		if done.finished {
			return done, nil
		}
		at = batch.next
		started = pace.now()
	}
}

type fillProgress struct {
	pace          pacer
	version       int
	began, logged time.Time
	left          int64
}

func (p *fillProgress) log(now time.Time, done filled) {
	if now.Sub(p.logged) < progressEvery {
		return
	}
	p.logged = now
	seconds := now.Sub(p.began).Seconds()
	rate := float64(done.rows) / seconds
	p.pace.logger.Info(fillProgressMessage, append([]any{"version", p.version, "rows", done.rows, "texts", done.texts,
		"batches", done.batches, "seconds", seconds, "rows_per_second", rate, "rested_seconds", done.rested.Seconds()},
		p.leftAttrs(done.rows, rate)...)...)
}

func (p *fillProgress) leftAttrs(rows int, rate float64) []any {
	if p.left < 0 {
		return nil
	}
	left := max(p.left-int64(rows), 0)
	if rate <= 0 {
		return []any{"rows_left", left}
	}
	return []any{"rows_left", left, "left_seconds", float64(left) / rate}
}

type cursor struct {
	through   time.Time
	kind      string
	owner, id string
	done      bool
}

type batched struct {
	rows  int
	texts int
	next  cursor
}

func fillOneBatch(ctx context.Context, fill *store.Pool, table texttrees.Table, version int, at cursor) (batched, error) {
	texts, rows, next, err := nextBatch(ctx, fill, at)
	if err != nil {
		return batched{next: at}, err
	}
	if err := storeTexts(ctx, table, texts); err != nil {
		return batched{next: at}, err
	}
	done := batched{rows: rows, texts: len(texts), next: next}
	if _, err := fill.Exec(ctx, `
		update text_tree_rebuild set kind = $2, after_owner = $3, after_id = $4, done = $5 where version = $1
	`, version, next.kind, next.owner, next.id, next.done); err != nil {
		return done, fmt.Errorf("move the display tree fill's cursor to %s %q: %w", next.kind, next.id, err)
	}
	return done, nil
}

func openCursor(ctx context.Context, fill *store.Pool, version int) (cursor, error) {
	if _, err := fill.Exec(ctx, `
		insert into text_tree_rebuild (version, through) values ($1, now()) on conflict do nothing
	`, version); err != nil {
		return cursor{}, fmt.Errorf("open the display tree fill of version %d: %w", version, err)
	}
	var at cursor
	if err := fill.QueryRow(ctx, `
		select through, coalesce(kind, ''), coalesce(after_owner, ''), coalesce(after_id, ''), done
		  from text_tree_rebuild where version = $1
	`, version).Scan(&at.through, &at.kind, &at.owner, &at.id, &at.done); err != nil {
		return cursor{}, fmt.Errorf("read the display tree fill's cursor at version %d: %w", version, err)
	}
	return at, nil
}

func rowsLeft(ctx context.Context, fill *store.Pool, at cursor) (int64, error) {
	first, err := treeSourceAt(at.kind)
	if err != nil {
		return 0, err
	}
	var left int64
	for index := first; index < len(treeSources); index++ {
		source := treeSources[index]
		query, args := source.countFirstQuery, []any{at.through}
		if index == first && at.id != "" {
			query, args = source.countAfterQuery, source.afterArgs(at)
		}
		var count int64
		if err := fill.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			return 0, fmt.Errorf("count the rows left of %q: %w", source.kind, err)
		}
		left += count
	}
	return left, nil
}

func (source treeSource) afterArgs(at cursor) []any {
	if source.pair {
		return []any{at.through, at.owner, at.id}
	}
	return []any{at.through, at.id}
}

func nextBatch(ctx context.Context, fill *store.Pool, at cursor) (texts []texttrees.ModeText, rows int, next cursor, err error) {
	index, err := treeSourceAt(at.kind)
	if err != nil {
		return nil, 0, at, err
	}
	next = at
	next.kind = treeSources[index].kind
	for rows < fillBatch {
		source := treeSources[index]
		limit := fillBatch - rows
		var read int
		texts, read, next, err = readSource(ctx, fill, source, next, limit, texts)
		if err != nil {
			return nil, 0, at, err
		}
		rows += read
		if read == limit {
			break
		}
		if index++; index == len(treeSources) {
			next.done = true
			break
		}
		next.kind, next.owner, next.id = treeSources[index].kind, "", ""
	}
	return texts, rows, next, nil
}

func readSource(ctx context.Context, fill *store.Pool, source treeSource, at cursor, limit int, texts []texttrees.ModeText) ([]texttrees.ModeText, int, cursor, error) {
	query, args := source.firstQuery, []any{at.through, limit}
	if at.id != "" {
		query, args = source.afterQuery, append(source.afterArgs(at), limit)
	}
	rows, err := fill.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, at, fmt.Errorf("read the stored texts of %q: %w", source.kind, err)
	}
	defer rows.Close()
	mode := texttrees.ModeOfKind(source.kind)
	read := 0
	for rows.Next() {
		owner, id, held, err := source.scan(rows)
		if err != nil {
			return nil, 0, at, fmt.Errorf("read the stored texts of %q: %w", source.kind, err)
		}
		for _, text := range held {
			texts = append(texts, texttrees.ModeText{Mode: mode, Text: text})
		}
		at.owner, at.id = owner, id
		read++
	}
	if err := rows.Err(); err != nil {
		return nil, 0, at, fmt.Errorf("read the stored texts of %q: %w", source.kind, err)
	}
	return texts, read, at, nil
}

func scanText(rows pgx.Rows) (owner, id string, texts []string, err error) {
	var text string
	if err := rows.Scan(&owner, &id, &text); err != nil {
		return "", "", nil, err
	}
	return owner, id, []string{text}, nil
}

func scanAsk(rows pgx.Rows) (owner, id string, texts []string, err error) {
	var question string
	var options, answer, resolution []byte
	if err := rows.Scan(&owner, &id, &question, &options, &answer, &resolution); err != nil {
		return "", "", nil, err
	}
	var carried []model.AskOption
	if _, err := decodeAskPart(options, &carried); err != nil {
		slog.Warn("dispatch: display tree fill read an ask's options", "ask", id, "error", err)
		carried = nil
	}
	var given model.AskAnswer
	var carriedAnswer *model.AskAnswer
	if _, err := decodeAskPart(answer, &given); err != nil {
		slog.Warn("dispatch: display tree fill read an ask's answer", "ask", id, "error", err)
	} else {
		carriedAnswer = &given
	}
	var resolved model.AskResolution
	var carriedResolution *model.AskResolution
	if held, err := decodeAskPart(resolution, &resolved); err != nil {
		slog.Warn("dispatch: display tree fill read an ask's resolution", "ask", id, "error", err)
	} else if held {
		carriedResolution = &resolved
	}
	return owner, id, texttrees.AppendAskTexts(nil, texttrees.AskContent{
		Question:   question,
		Options:    carried,
		Answer:     carriedAnswer,
		Resolution: carriedResolution,
	}), nil
}

func decodeAskPart(encoded []byte, into any) (bool, error) {
	if len(encoded) == 0 || string(encoded) == "null" {
		return false, nil
	}
	return true, json.Unmarshal(encoded, into)
}

func storeTexts(ctx context.Context, table texttrees.Table, texts []texttrees.ModeText) error {
	if len(texts) == 0 {
		return nil
	}
	chunks := make(chan []texttrees.ModeText)
	group, groupCtx := errgroup.WithContext(ctx)
	for range fillWorkers {
		group.Go(func() error {
			for chunk := range chunks {
				if err := table.StoreModes(groupCtx, chunk); err != nil {
					return fmt.Errorf("store a batch of display trees: %w", err)
				}
			}
			return nil
		})
	}
	group.Go(func() error {
		defer close(chunks)
		for start := 0; start < len(texts); start += fillChunk {
			select {
			case chunks <- texts[start:min(start+fillChunk, len(texts))]:
			case <-groupCtx.Done():
				return nil
			}
		}
		return nil
	})
	return group.Wait()
}

const retainBoundQuery = `
	with fallback as (
	  select coalesce(
	    (select max(version) from text_trees where version < (select max(version) from text_trees)),
	    (select max(version) from text_trees),
	    $1::integer) as version)
	select least($1::integer,
	  coalesce(
	    (select version from text_tree_builds where build_commit <> $2 order by last_started desc, build_commit desc limit 1),
	    fallback.version),
	  case when exists (
	    select from server_processes p
	     where p.heartbeat_at > now() - make_interval(secs => $3)
	       and not exists (select from text_tree_builds b where b.build_commit = p.commit and b.version is not null))
	  then fallback.version end,
	  case when (
	    select b.version is null from server_build_announcements a
	    left join text_tree_builds b on b.build_commit = a.commit
	    where a.commit <> $2
	    order by a.seq desc limit 1)
	  then fallback.version end)
	  from fallback`

const retainCursorsQuery = `delete from text_tree_rebuild where version < $1`

type retained struct {
	keptFrom         int
	dropped, skipped []string
	cursors          int64
}

func retain(ctx context.Context, fill *store.Pool, version int, commit string) (retained, error) {
	var done retained
	if err := recordUnknownBuilds(ctx, fill); err != nil {
		return done, err
	}
	if err := fill.QueryRow(ctx, retainBoundQuery, version, commit, store.OwnerLockLegacyWindow.Seconds()).Scan(&done.keptFrom); err != nil {
		return done, fmt.Errorf("read the oldest display tree version to keep: %w", err)
	}
	var err error
	if done.dropped, done.skipped, err = store.DropTextTreePartitionsBelow(ctx, fill, done.keptFrom); err != nil {
		return done, fmt.Errorf("drop the display tree partitions below version %d: %w", done.keptFrom, err)
	}
	tag, err := fill.Exec(ctx, retainCursorsQuery, done.keptFrom)
	if err != nil {
		return done, fmt.Errorf("drop the cursors of the display tree versions before %d: %w", done.keptFrom, err)
	}
	done.cursors = tag.RowsAffected()
	return done, nil
}
