// Package texttreefill is the background pass that gives every stored text written before its
// display tree was stored one, and the retention that keeps the versions read by this build and
// the build that served before it, and the two newest table versions as well while the build
// before it is not known (retainBoundQuery).
//
// Every path of the server that stores a text but a document version stores that text's display
// tree beside it (api/text_trees.go, architecture/importer.go), so a read of it copies the stored
// bytes instead of reading the markdown again. Four sets of texts have no row even so: the ones
// written before their path stored trees; the lens catalogue's, which its migrations and
// `envoy-dispatch lens-kind-add` write with no tree; a document's versions, whose write stores no
// tree (docs/ledger.go); and, after a parser change raises pmdoc.DisplayTreeVersion, every text
// there is, since a stored tree is served only at the version that stored it. A read of one of
// those still reads the markdown and stores what it read, which is the fallback this pass does not
// touch; what the pass adds is that no reader has to be the first to open a text written before
// the pass's time bound for its tree to exist. A version written after that bound gets its tree
// from its first display read, or from the pass after the next raise.
//
// Each text is stored in the display mode its reader is shown it in (texttrees.ModeOfKind): a
// comment's, a message's and a broadcast's body in pmdoc.DisplayBody, which drops the HTML
// comments a document keeps, and every other kind in pmdoc.DisplayLatest. Only a version's first
// pass reads every stored text, so a new display mode raises pmdoc.DisplayTreeVersion: that raise
// is what gives the texts stored before the mode existed their trees in it.
//
// A version's pass runs once (fillVersion returns at once for a version openCursor reads as done),
// so a stored text that holds no tree at a version whose pass has run gets one from this pass only
// at the next raise of pmdoc.DisplayTreeVersion. Until then a read that answers the whole text
// stores its tree, the fallback above: the results read of an issue does so for a result's
// observed text (api/results.go), and the lens read, the constraint list and the block schema
// read, with `Dispatch-Trees: 1`, for the node model's texts in graph_nodes. No read answers a
// run's words whole, so those wait for that raise.
//
// It is a package of its own for the reason texttrees is: the texts it reads back belong to api
// (comments, messages, broadcasts, asks, reviews, results and node-model texts), to docs (document
// versions) and to architecture (component prose), and no one of those three can import the
// other two. It reads the rows directly, which also reaches texts no API list answers.
package texttreefill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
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

var fillWorkers = min(2, max(1, runtime.GOMAXPROCS(0)-1))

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

// RecordBuild records this build before it serves or runs a retention pass. Every start refreshes
// its version and start time, so a rollback is the newest build when the next deploy begins. It
// then records each build of unknown version that served (recordUnknownBuilds), so a release that
// does not record itself is known as the build before this one even when none of its processes
// runs beside this one.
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
// newPacer gives it on the wall clock, logging to the default logger. It runs until ctx ends.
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
func Run(ctx context.Context, pool *store.Pool, leases duty.Leases, commit string) {
	ctx = poolguard.WithTransactionTracking(ctx)
	pace := newPacer(clock.Real(), slog.Default())
	duty.RunLeased(ctx, leases, fillLease, fillPeriod, duty.TickAtStart, func(ctx context.Context) {
		pass(ctx, pool, pace, commit)
	})
}

func pass(ctx context.Context, pool *store.Pool, pace pacer, commit string) {
	fill, err := pool.TextTrees()
	if err != nil {
		pace.logger.Error("dispatch: display tree fill could not open its pool", "error", err)
		return
	}
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, fill, version); err != nil {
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
	done, err := fillVersion(ctx, fill, version, pace)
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

func fillVersion(ctx context.Context, fill *store.Pool, version int, pace pacer) (filled, error) {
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
	table := texttrees.New(fill)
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
