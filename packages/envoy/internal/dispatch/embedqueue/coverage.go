package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/search"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const coverageStatementRows = 500

const identityRecheckInterval = 10 * time.Minute

const issueKind = "issue"

const issueText = `issue_embedding_text(i.title, issue_embedding_spec(i.key))`

func contentHash(expr string) string {
	return "encode(sha256(convert_to(" + expr + ", 'UTF8')), 'hex')"
}

var issueRows = `select s.id, s.text, ` + contentHash("s.text") + ` as hash, s.written_at
	from (select i.key as id, ` + issueText + ` as text, i.created_at as written_at from issues i) s`

var issueItems = issueRows + " where not " + nothingToEmbed("s.text")

var windowCoverageKinds = []string{"document_block", "comment_block", "message_block", "ask_part"}

// WindowCoverageKinds is the set of window kinds the coverage pass counts separately.
func WindowCoverageKinds() []string { return slices.Clone(windowCoverageKinds) }

var (
	windowItems      = "kind ~ '^(" + strings.Join(windowCoverageKinds, "|") + ")$' and " + somethingToEmbed("text_snapshot")
	windowEmbedded   = windowItems + " and embedding is not null and embedded_hash = content_hash"
	windowUnembedded = windowItems + " and (embedding is null or embedded_hash is distinct from content_hash)"
)

var windowKindArray = "'{" + strings.Join(windowCoverageKinds, ",") + "}'::text[]"

const issueSourceFrom = `issues i
	left join lateral (
		select v.id, v.xmin
		from artifact_versions v
		where v.artifact_id = (select a.id from artifacts a where a.issue_key = i.key and a.is_primary)
		order by v.number desc
		limit 1
	) spec on true
	left join embeddings e on e.kind = '` + issueKind + `' and e.id = i.key
	left join embedding_issue_sources r on r.key = i.key`

const issueSource = `coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':' || coalesce(e.content_hash, '-') || ':' || i.title`

var issueTextHash = contentHash(issueText)

var insertMissingIssues = `
	insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
	select $1::text, item.id, item.text, item.hash, embeddings_owner_project_key($1::text, item.id)
	from (` + issueItems + `) item
	where not exists (select 1 from embeddings e where e.kind = $1::text and e.id = item.id)
	limit $2
	on conflict (kind, id) do nothing`

var repairStaleIssues = `
	with stale as (
		select e.kind, e.id, e.content_hash as seen, item.text, item.hash
		from (` + issueRows + `) item
		join embeddings e on e.kind = $1::text and e.id = item.id
		where e.content_hash <> item.hash
		limit $2
	)
	update embeddings e
	set text_snapshot = stale.text, content_hash = stale.hash, attempt_count = 0,
	    confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now(),
	    pending_since = now()
	from stale
	where e.kind = stale.kind and e.id = stale.id and e.content_hash = stale.seen`

var recordIssueSources = `
	insert into embedding_issue_sources (key, source)
	select i.key, ` + issueSource + `
	from ` + issueSourceFrom + `
	where e.content_hash is not null
	  and case when r.source is distinct from (` + issueSource + `) then e.content_hash = ` + issueTextHash + ` else false end
	limit $1
	on conflict (key) do update set source = excluded.source
	where embedding_issue_sources.source is distinct from excluded.source`

const dropForeignVectors = `
	with picked as (
		select kind, id from embeddings
		where kind = $1 and embedding is not null and model is distinct from $2
		limit $3
		for update skip locked
	)
	update embeddings e
	set embedding = null, model = null, embedded_hash = null, embedded_at = null,
	    attempt_count = case when e.embedded_hash = e.content_hash then 0 else e.attempt_count end,
	    confirmed_failures = case when e.embedded_hash = e.content_hash then 0 else e.confirmed_failures end,
	    next_attempt_at = case when e.embedded_hash = e.content_hash then now() else e.next_attempt_at end,
	    pending_since = case when e.embedded_hash = e.content_hash then now() else e.pending_since end
	from picked
	where e.kind = picked.kind and e.id = picked.id`

const readmitForeignDead = `
	with picked as (
		select kind, id from embeddings
		where kind = $1 and dead and dead_model is distinct from $2
		limit $3
		for update skip locked
	)
	update embeddings e
	set dead = false, confirmed_failures = 0, attempt_count = 0, next_attempt_at = now(),
	    pending_since = now(), dead_model = null
	from picked
	where e.kind = picked.kind and e.id = picked.id`

var settleDeadNothingToEmbed = `
	with picked as (
		select kind, id from embeddings
		where kind = $1 and dead and ` + nothingToEmbed("text_snapshot") + `
		limit $3
		for update skip locked
	)
	update embeddings e
	set ` + settledNothingToEmbed("$2") + `
	from picked
	where e.kind = picked.kind and e.id = picked.id`

var foreignRows = func() string {
	probe := func(rows, test, order string) string {
		return `(select true from embeddings where ` + coverageKindsIn + ` and ` + rows + ` and ` + test + ` order by ` + order + ` limit 1)`
	}
	return `
	select coalesce(
	       ` + probe("embedding is not null", "model < $1", "model") + `,
	       ` + probe("embedding is not null", "model > $1", "model desc") + `,
	       ` + probe("embedding is not null", "model is null", "model") + `,
	       ` + probe("dead", "dead_model < $1", "dead_model") + `,
	       ` + probe("dead", "dead_model > $1", "dead_model desc") + `,
	       ` + probe("dead", "dead_model is null", "dead_model") + `,
	       false)`
}()

const foreignRowsLeft = `
	select count(*) filter (where embedding is not null and model is distinct from $2),
	       count(*) filter (where dead and dead_model is distinct from $2)
	from embeddings where kind = any($1)`

var coverageKinds = append([]string{issueKind}, windowCoverageKinds...)

var coverageKindsIn = "kind in ('" + strings.Join(coverageKinds, "', '") + "')"

type coverStep struct {
	changed *int64
	sql     string
	args    []any
}

func (step coverStep) run(ctx context.Context, deps Deps, kind string) error {
	for {
		tag, err := deps.Store.Pool.Exec(ctx, step.sql, step.args...)
		if err != nil {
			return fmt.Errorf("coverage pass: %s: %w", kind, err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		*step.changed += tag.RowsAffected()
		deps.signalEnqueued()
	}
}

func recordSources(ctx context.Context, database *store.Store, recorded *int64) error {
	return coverStep{recorded, recordIssueSources, []any{coverageStatementRows}}.run(ctx, Deps{Store: database}, issueKind)
}

func foreignRowsExist(ctx context.Context, deps Deps, identity string) (bool, error) {
	var foreign bool
	if err := deps.Store.Pool.QueryRow(ctx, foreignRows, identity).Scan(&foreign); err != nil {
		return false, fmt.Errorf("coverage pass: find other identities' rows: %w", err)
	}
	return foreign, nil
}

func decideIdentitySteps(ctx context.Context, deps Deps, identity string) (run, skipped bool, err error) {
	foreign, err := foreignRowsExist(ctx, deps, identity)
	if err != nil {
		return false, false, err
	}
	if !foreign {
		return false, false, nil
	}
	if deps.embedderProven() {
		return true, false, nil
	}
	canaryErr := proveEmbedder(ctx, deps)
	if canaryErr == nil {
		return true, false, nil
	}
	if ctx.Err() != nil {
		return false, true, fmt.Errorf("coverage pass: %w", ctx.Err())
	}
	var vectors, dead int64
	if err := deps.Store.Pool.QueryRow(ctx, foreignRowsLeft, coverageKinds, identity).Scan(&vectors, &dead); err != nil {
		return false, true, fmt.Errorf("coverage pass: count other identities' rows: %w", err)
	}
	slog.Warn("dispatch embedqueue: coverage pass left other identities' vectors and dead rows in place: the configured embedder has not embedded anything yet and a canary failed; they are handled once it answers",
		"identity", identity, "canaryError", canaryErr, "foreignVectorsLeft", vectors, "foreignDeadLeft", dead)
	return false, true, nil
}

type identityRun struct {
	skipped             bool
	active              string
	mine                bool
	dropped, readmitted int64
}

func runIdentitySteps(ctx context.Context, deps Deps, identity string) (identityRun, error) {
	mine, active, err := deps.embedderActive(ctx)
	if err != nil {
		return identityRun{}, fmt.Errorf("coverage pass: %w", err)
	}
	result := identityRun{active: active, mine: mine}
	if !mine {
		foreign, err := foreignRowsExist(ctx, deps, identity)
		if err != nil {
			return identityRun{}, err
		}
		result.skipped = foreign
		return result, nil
	}
	run, skipped, err := decideIdentitySteps(ctx, deps, identity)
	if err != nil {
		return identityRun{}, err
	}
	result.skipped = skipped
	if !run {
		return result, nil
	}
	for _, kind := range coverageKinds {
		for _, step := range []coverStep{
			{&result.dropped, dropForeignVectors, []any{kind, identity, coverageStatementRows}},
			{&result.readmitted, readmitForeignDead, []any{kind, identity, coverageStatementRows}},
		} {
			if err := step.run(ctx, deps, kind); err != nil {
				return identityRun{}, err
			}
		}
	}
	return result, nil
}

// Cover is the coverage pass: for every covered kind (coverageKinds) it settles each dead row
// whose text has nothing to embed and, for the kind it builds (issueKind), adds a row for
// each item that has none, repairs each row whose text is stale and records, for each issue whose
// row holds its current text, the inputs that text was built from (recordIssueSources), so the
// refresh of the issue's state row (search_coverage_issue_refresh) need not build that text again;
// then, when the configured embedder's identity is the active one (embedderActive) and that
// embedder has answered (decideIdentitySteps), it drops each vector another identity made and
// re-admits each other row dead under another identity; and it logs one line with what it
// changed, whether it skipped those two steps, which identity is active, and the coverage that
// leaves (Coverage). A report that fails while ctx is live is logged with what the pass changed,
// at INFO when the counts are not filled yet (ErrCoverageNotFilled) and otherwise at WARN, and
// fails nothing: the steps before it are done, and a pass that failed on its report alone would
// be run again whole every identityRecheckInterval for as long as the report failed
// (runCoverage).
// Every step is a statement of at most coverageStatementRows rows in its own short transaction,
// repeated until one changes nothing, and each is idempotent and safe beside a live write and
// beside another process's pass, so it takes no lease: every envoy-dispatch process runs it, as
// both do at boot during a rolling deploy, and a lease would let an old-configuration process's
// pass stand in for the new one's. Two processes configured with different embedders, as during
// a release that changes the embedder, do not drop each other's vectors in turn: only the process
// whose identity is active runs the two identity steps, over any kind, and the other sends no
// canary and drops nothing (activeIdentity says which identity is active, and when that changes).
//
// A kind the indexers own (windowCoverageKinds) takes the settling and the identity steps
// alone. The pass has no way to window an owner, so a row it added would name a window nothing
// wrote, and every whole-text row the block-index tick retires would come back at the next
// boot, be embedded again, and be retired again, for ever.
func Cover(ctx context.Context, deps Deps) error {
	_, err := coverPass(ctx, deps)
	return err
}

func coverPass(ctx context.Context, deps Deps) (identityRun, error) {
	identity := deps.Embedder.Identity()
	var added, repaired, recorded, settled int64
	for _, kind := range coverageKinds {
		step := coverStep{&settled, settleDeadNothingToEmbed, []any{kind, identity, coverageStatementRows}}
		if err := step.run(ctx, deps, kind); err != nil {
			return identityRun{}, err
		}
	}
	for _, step := range []coverStep{
		{&added, insertMissingIssues, []any{issueKind, coverageStatementRows}},
		{&repaired, repairStaleIssues, []any{issueKind, coverageStatementRows}},
	} {
		if err := step.run(ctx, deps, issueKind); err != nil {
			return identityRun{}, err
		}
	}
	if err := recordSources(ctx, deps.Store, &recorded); err != nil {
		return identityRun{}, err
	}
	steps, err := runIdentitySteps(ctx, deps, identity)
	if err != nil {
		return identityRun{}, err
	}
	changed := []any{
		"identity", identity, "activeIdentity", steps.active, "added", added, "repaired", repaired,
		"issueSourcesRecorded", recorded, "foreignVectorsDropped", steps.dropped, "deadNothingToEmbedSettled", settled,
		"foreignDeadReadmitted", steps.readmitted, "identityStepsSkipped", steps.skipped,
	}
	report, err := Coverage(ctx, deps.Store, identity)
	if err != nil {
		if ctx.Err() != nil {
			return identityRun{}, fmt.Errorf("coverage pass: %w", err)
		}
		if errors.Is(err, ErrCoverageNotFilled) {
			slog.Info("dispatch embedqueue: coverage pass; the search coverage counts are not filled yet, so it reports no coverage", changed...)
			return steps, nil
		}
		slog.Warn("dispatch embedqueue: coverage pass report failed", append([]any{"error", err}, changed...)...)
		return steps, nil
	}
	var oldest any
	if report.Total.OldestLackingSeconds != nil {
		oldest = *report.Total.OldestLackingSeconds
	}
	slog.Info("dispatch embedqueue: coverage pass", append(changed,
		"items", report.Total.Items, "current", report.Total.Current, "lacking", report.Total.Lacking,
		"failed", report.Total.Failed, "oldestLackingSeconds", oldest)...)
	return steps, nil
}

func recheckCoverage(ctx context.Context, deps Deps) (identityRun, error) {
	identity := deps.Embedder.Identity()
	steps, err := runIdentitySteps(ctx, deps, identity)
	if err != nil {
		return steps, err
	}
	var recorded int64
	if err := recordSources(ctx, deps.Store, &recorded); err != nil {
		return steps, err
	}
	if steps.dropped > 0 || steps.readmitted > 0 || recorded > 0 {
		slog.Info("dispatch embedqueue: coverage identity recheck",
			"identity", identity, "foreignVectorsDropped", steps.dropped, "foreignDeadReadmitted", steps.readmitted,
			"issueSourcesRecorded", recorded)
	}
	return steps, nil
}

func runCoverage(ctx context.Context, deps Deps) {
	c := deps.clock()
	pass := coverPass
	for {
		steps, err := pass(ctx, deps)
		var answered <-chan struct{}
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error("dispatch embedqueue: coverage pass failed; it runs again later", "error", err, "retryIn", identityRecheckInterval)
		default:
			pass = recheckCoverage
			if steps.skipped && steps.mine {
				answered = deps.proven.answered()
			}
		}
		timer := c.NewTimer(duty.Jittered(identityRecheckInterval))
		deps.reportParked(err, answered)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		case <-answered:
			timer.Stop()
		}
	}
}

func (d Deps) reportParked(err error, answered <-chan struct{}) {
	if d.coverageParked == nil || err != nil {
		return
	}
	select {
	case <-answered:
	default:
		d.coverageParked(answered != nil)
	}
}

var notIndexedKinds = []struct {
	kind, items string
	kept        bool
}{
	{"component", "(select count(*) from components)", true},
	{"session", "coalesce((select jsonb_array_length(sessions) from route_roster), 0)", false},
	{"document_version", "(select count(*) from artifact_versions)", true},
	{"result", "(select count(*) from check_results)", true},
	{"handoff", "(select count(*) from handoffs)", true},
}

var notIndexedPositions = func() map[string]int {
	positions := make(map[string]int, len(notIndexedKinds))
	for position, kind := range notIndexedKinds {
		positions[kind.kind] = position
	}
	return positions
}()

const coverageDeltaBound = 100000

// CoverageDeltaBound returns the most unfolded delta rows the search coverage report reads.
func CoverageDeltaBound() int { return coverageDeltaBound }

// ErrCoverageNotFilled is what Coverage answers while no fill of the coverage counts has ended
// since the migration that made them (search_coverage_filled holds no row): the counts loop fills
// them in the background after the server listens (RunCounts), and until a fill ends the counts
// hold nothing to answer. The route answers it 503 SEARCH_COVERAGE_NOT_FILLED.
var ErrCoverageNotFilled = errors.New("the search coverage counts are not filled yet")

// ErrCoverageFoldBehind is what Coverage answers when it read more than coverageDeltaBound delta
// rows: the counts are the base rows plus every delta row not yet folded into them, and the report
// refuses rather than read more. The route answers it 503 SEARCH_COVERAGE_FOLD_BEHIND with its
// text, which writes the bound with thousands separators ("100,000").
var ErrCoverageFoldBehind = fmt.Errorf(
	"more than %s rows of writes are not folded into the search coverage counts yet", pgmigrate.Thousands(coverageDeltaBound))

var coverageReadStatement = func() string {
	const current = "matched and $1::text <> '' and model = $1::text"
	otherModels := func(kind, probe string) string {
		return `(select min((` + probe + `)) from classes c
			  where c.kind = '` + kind + `' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text))`
	}
	oldest := map[string]string{
		issueKind: `least(
			(select waited_since from search_coverage_issues where not dead and has_text and not matched order by waited_since limit 1),
			` + otherModels(issueKind, `select waited_since from search_coverage_issues where not dead and model = c.model and has_text and matched order by waited_since limit 1`) + `)`,
	}
	for _, kind := range windowCoverageKinds {
		window := "select pending_since from embeddings where kind = '" + kind + "' and not dead and "
		oldest[kind] = `least(
			(` + window + `(` + windowUnembedded + `) order by pending_since limit 1),
			(` + window + `model is null and (` + windowEmbedded + `) order by pending_since limit 1),
			` + otherModels(kind, window+`model = c.model and (`+windowEmbedded+`) order by pending_since limit 1`) + `)`
	}
	arms := make([]string, 0, len(coverageKinds)+len(notIndexedKinds))
	for _, kind := range coverageKinds {
		arms = append(arms, `select '`+kind+`'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where `+current+`), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (`+current+`)), 0)::bigint as failed,
			       floor(extract(epoch from now() - `+oldest[kind]+`))::bigint as oldest
			from classes where kind = '`+kind+`'`)
	}
	for _, kind := range notIndexedKinds {
		items, from := "coalesce(sum(items), 0)", " from classes where kind = '"+kind.kind+"'"
		if !kind.kept {
			items, from = kind.items, ""
		}
		arms = append(arms, "select '"+kind.kind+"'::text, false, ("+items+")::bigint, 0::bigint, 0::bigint, null::bigint"+from)
	}
	return `
		with deltas as (
			select kind, model, matched, dead, items from search_coverage_deltas limit ` + strconv.Itoa(coverageDeltaBound+1) + `
		),
		classes as (
			select kind, model, matched, dead, sum(items)::bigint as items
			from (select kind, model, matched, dead, items from search_coverage_counts
			      union all
			      select kind, model, matched, dead, items from deltas) kept
			group by kind, model, matched, dead
		)
		select (select count(*) from deltas), exists (select 1 from search_coverage_filled where id), counted.*
		from (` + strings.Join(arms, "\n\t\tunion all ") + `) counted`
}()

var coverageStatementTimeout = 10 * time.Second

const coverageRollbackTimeout = 2 * time.Second

// ErrCoverageTimedOut is what Coverage answers, wrapped around Postgres's own error, when Postgres
// ended the coverage statement at its bound (coverageStatementTimeout) while the caller still
// waited for it: the statement did not finish, so the counts are unknown, and a later call may
// answer.
var ErrCoverageTimedOut = errors.New("the coverage statement ran past its statement_timeout")

// CoverageStatementTimeout is the bound Coverage holds its statement to, as Go writes a duration
// ("10s"), for the message the route answers ErrCoverageTimedOut with.
func CoverageStatementTimeout() string {
	return coverageStatementTimeout.String()
}

func coverageFailed(ctx context.Context, err error) error {
	if store.ReadCancellation(ctx, err) == store.TimedOut {
		return fmt.Errorf("search coverage: %w: %w", ErrCoverageTimedOut, err)
	}
	return fmt.Errorf("search coverage: %w", err)
}

const coverageSettings = `set local enable_seqscan = off; set local enable_sort = off; set local max_parallel_workers_per_gather = 0; set local jit = off; set local work_mem = '128MB'`

func planCoverage(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, coverageSettings); err != nil {
		return coverageFailed(ctx, fmt.Errorf("plan the statement: %w", err))
	}
	return nil
}

// Coverage reports how much of what meaning search covers (coverageKinds) has a current vector
// from identity, the configured embedder's (empty when none is configured), and how many items
// each kind it covers nothing of (notIndexedKinds) holds. Its definitions are
// search.SearchCoverageCounts'; Total sums the covered kinds, and its oldest lacking age is
// theirs. An uncovered kind is in no total: it has no vector to be behind on.
//
// It reads the counts the writes keep (coverageRead), in one statement, and never counts an item's
// rows: it answers ErrCoverageNotFilled while no fill has ended, ErrCoverageFoldBehind when more
// than coverageDeltaBound delta rows wait for the fold, and otherwise the counts.
//
// It reads in a read-only transaction whose statement runs under coverageStatementTimeout, and a
// statement Postgres ends at that bound while ctx is live answers ErrCoverageTimedOut
// (coverageFailed). The bound is the server's own so that it ends the statement while its caller
// still waits: the search coverage probe waits 30 s, and a statement ended at 10 s answers it 503
// SEARCH_COVERAGE_TIMEOUT, which says why, where a statement still running when the probe gave up
// would leave it a cut connection and the route a 500. It also holds where the caller's own
// cancel cannot arrive: pgx v5.13 answers a context that ends mid-statement by sending Postgres a
// CancelRequest before it closes the connection (pgconn's asyncClose), but a CancelRequest needs
// a connection of its own, which a saturated server may refuse (the reason api/search.go's
// searchStatementBound bounds search's statements, as searchMeaningScan's comment tells). The
// boot pass reads the report through here too (coverPass), so it is bounded the same way.
// planCoverage then sets, under the bound, the settings the statement runs under, and the
// statement runs. The rollback runs on a context the caller's cancellation does not end, so a
// caller that leaves once the rows are read still hands its connection back to the pool rather
// than pgx destroying it over a rollback it refused to send.
func Coverage(ctx context.Context, database *store.Store, identity string) (search.SearchCoverage, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return search.SearchCoverage{}, fmt.Errorf("search coverage: %w", err)
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(coverageStatementTimeout)); err != nil {
		return search.SearchCoverage{}, fmt.Errorf("search coverage: bound the statement: %w", err)
	}
	if err := planCoverage(ctx, tx); err != nil {
		return search.SearchCoverage{}, err
	}
	return coverageRead(ctx, tx, identity)
}

func coverageRead(ctx context.Context, tx pgx.Tx, identity string) (search.SearchCoverage, error) {
	var report search.SearchCoverage
	if identity != "" {
		place, name := embed.IdentityPlace(identity)
		report.Identity, report.Place, report.Model = &identity, &place, &name
	}
	kinds := map[string]*search.SearchCoverageCounts{
		"issue":          &report.Kinds.Issue,
		"document_block": &report.Kinds.DocumentBlock,
		"comment_block":  &report.Kinds.CommentBlock,
		"message_block":  &report.Kinds.MessageBlock,
		"ask_part":       &report.Kinds.AskPart,
	}
	report.NotIndexed = make([]search.SearchCoverageNotIndexed, len(notIndexedKinds))
	for position, kind := range notIndexedKinds {
		report.NotIndexed[position].Kind = kind.kind
	}
	rows, err := tx.Query(ctx, coverageReadStatement, identity)
	if err != nil {
		return search.SearchCoverage{}, coverageFailed(ctx, err)
	}
	defer rows.Close()
	var deltaRows int64
	var filled bool
	for rows.Next() {
		var kind string
		var indexed bool
		var counts search.SearchCoverageCounts
		if err := rows.Scan(&deltaRows, &filled, &kind, &indexed, &counts.Items, &counts.Current, &counts.Failed, &counts.OldestLackingSeconds); err != nil {
			return search.SearchCoverage{}, coverageFailed(ctx, err)
		}
		if !indexed {
			position, ok := notIndexedPositions[kind]
			if !ok {
				return search.SearchCoverage{}, fmt.Errorf("search coverage: unknown kind %q", kind)
			}
			report.NotIndexed[position].Items = counts.Items
			continue
		}
		counts.Lacking = counts.Items - counts.Current - counts.Failed
		if counts.OldestLackingSeconds != nil && *counts.OldestLackingSeconds < 0 {
			*counts.OldestLackingSeconds = 0
		}
		into, ok := kinds[kind]
		if !ok {
			return search.SearchCoverage{}, fmt.Errorf("search coverage: unknown kind %q", kind)
		}
		*into = counts
	}
	if err := rows.Err(); err != nil {
		return search.SearchCoverage{}, coverageFailed(ctx, err)
	}
	switch {
	case !filled:
		return search.SearchCoverage{}, ErrCoverageNotFilled
	case deltaRows > coverageDeltaBound:
		return search.SearchCoverage{}, ErrCoverageFoldBehind
	}
	for _, counts := range kinds {
		report.Total.Items += counts.Items
		report.Total.Current += counts.Current
		report.Total.Lacking += counts.Lacking
		report.Total.Failed += counts.Failed
		if counts.OldestLackingSeconds != nil && (report.Total.OldestLackingSeconds == nil || *counts.OldestLackingSeconds > *report.Total.OldestLackingSeconds) {
			report.Total.OldestLackingSeconds = counts.OldestLackingSeconds
		}
	}
	return report, nil
}
