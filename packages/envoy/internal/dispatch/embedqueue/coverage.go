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

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const coverageStatementRows = 500

const identityRecheckInterval = 10 * time.Minute

const issueKind = "issue"

const issueText = `issue_embedding_text(i.title, issue_embedding_spec(i.key))`

func contentHash(expr string) string {
	return "encode(sha256(convert_to(" + expr + ", 'UTF8')), 'hex')"
}

var windowCoverageKinds = []string{"document_block", "comment_block", "message_block", "ask_part"}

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

var recordIssueSources = `
	insert into embedding_issue_sources (key, source)
	select i.key, ` + issueSource + `
	from ` + issueSourceFrom + `
	where e.content_hash is not null
	  and case when r.source is distinct from (` + issueSource + `) then e.content_hash = ` + issueTextHash + ` else false end
	limit $1
	on conflict (key) do update set source = excluded.source
	where embedding_issue_sources.source is distinct from excluded.source`

var foreignRows = func() string {
	probe := func(table, rows, test, order string) string {
		return `(select true from ` + table + ` where ` + coverageKindsIn + ` and ` + rows + ` and ` + test + ` order by ` + order + ` limit 1)`
	}
	return `
	select coalesce(
	       ` + probe("embeddings", "embedding is not null", "model < $1", "model") + `,
	       ` + probe("embeddings", "embedding is not null", "model > $1", "model desc") + `,
	       ` + probe("embeddings", "embedding is not null", "model is null", "model") + `,
	       ` + probe("embedding_queue", "dead", "dead_model < $1", "dead_model") + `,
	       ` + probe("embedding_queue", "dead", "dead_model > $1", "dead_model desc") + `,
	       ` + probe("embedding_queue", "dead", "dead_model is null", "dead_model") + `,
	       false)`
}()

const foreignRowsLeft = `
	select (select count(*) from embeddings where kind = any($1) and embedding is not null and model is distinct from $2),
	       (select count(*) from embedding_queue where kind = any($1) and dead and dead_model is distinct from $2)`

var coverageKinds = append([]string{issueKind}, windowCoverageKinds...)

func countsByKind(kinds *model.SearchCoverageKinds) map[string]*model.SearchCoverageCounts {
	return map[string]*model.SearchCoverageCounts{
		issueKind:        &kinds.Issue,
		"document_block": &kinds.DocumentBlock,
		"comment_block":  &kinds.CommentBlock,
		"message_block":  &kinds.MessageBlock,
		"ask_part":       &kinds.AskPart,
	}
}

var coverageKindsIn = "kind in ('" + strings.Join(coverageKinds, "', '") + "')"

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
	held                bool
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
	if result.dropped, err = coverForeignVectors(ctx, deps); err != nil {
		return identityRun{}, err
	}
	if result.readmitted, err = coverForeignDead(ctx, deps); err != nil {
		return identityRun{}, err
	}
	return result, nil
}

func Cover(ctx context.Context, deps Deps) error {
	_, err := coverPass(ctx, deps)
	return err
}

func coverPass(ctx context.Context, deps Deps) (identityRun, error) {
	ready, err := deps.batchReady(ctx)
	if err != nil || !ready {
		return identityRun{}, err
	}
	identity := deps.Embedder.Identity()
	settled, blankHeld, err := coverDeadBlank(ctx, deps)
	if err != nil {
		return identityRun{}, err
	}
	repaired, issuesHeld, err := coverIssues(ctx, deps)
	if err != nil {
		return identityRun{}, err
	}
	recorded, err := recordKeptSources(ctx, deps)
	if err != nil {
		return identityRun{}, err
	}
	steps, err := runIdentitySteps(ctx, deps, identity)
	if err != nil {
		return identityRun{}, err
	}
	steps.held = blankHeld || issuesHeld
	changed := []any{
		"identity", identity, "activeIdentity", steps.active, "repaired", repaired,
		"issueSourcesRecorded", recorded, "foreignVectorsDropped", steps.dropped, "deadNothingToEmbedSettled", settled,
		"foreignDeadReadmitted", steps.readmitted, "identityStepsSkipped", steps.skipped, "heldOwnersSkipped", steps.held,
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
	ready, err := deps.batchReady(ctx)
	if err != nil || !ready {
		return identityRun{}, err
	}
	identity := deps.Embedder.Identity()
	steps, err := runIdentitySteps(ctx, deps, identity)
	if err != nil {
		return steps, err
	}
	recorded, err := recordKeptSources(ctx, deps)
	if err != nil {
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
			if !steps.held {
				pass = recheckCoverage
			}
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

func CoverageDeltaBound() int { return coverageDeltaBound }

var ErrCoverageNotFilled = errors.New("the search coverage counts are not filled yet")

var ErrCoverageFoldBehind = fmt.Errorf(
	"more than %s rows of writes are not folded into the search coverage counts yet", pgmigrate.Thousands(coverageDeltaBound))

var coverageReadStatement = makeCoverageRead(false)
var upkeepCoverageReadStatement = makeCoverageRead(true)

func makeCoverageRead(useUpkeep bool) string {
	const current = "matched and $1::text <> '' and model = $1::text"
	otherModels := func(kind, probe string) string {
		return `(select min((` + probe + `)) from classes c
			where c.kind = '` + kind + `' and c.matched and not c.dead and c.items > 0 and ($1::text = '' or c.model <> $1::text))`
	}
	oldest := make(map[string]string, len(coverageKinds))
	if useUpkeep {
		const issueWait = `select waited_since from search_upkeep_issues
			where has_text and not dead and key not in (select key from marked_issues) and `
		oldest[issueKind] = `least(
			(` + issueWait + `not matched order by waited_since limit 1),
			` + otherModels(issueKind, issueWait+`matched and model = c.model order by waited_since limit 1`) + `,
			(select min(waited_since) from current_issues where has_text and not dead and not (` + current + `)))`
		for _, kind := range windowCoverageKinds {
			age := `select written_at from search_upkeep_window_ages where kind = '` + kind + `' and model `
			oldest[kind] = `least(
				(select pending_since from embedding_queue where kind = '` + kind + `' and not dead
				 and ` + somethingToEmbed("text_snapshot") + ` order by pending_since limit 1),
				(` + age + `is null order by written_at limit 1),
				` + otherModels(kind, age+`= c.model order by written_at limit 1`) + `)`
		}
	} else {
		oldest[issueKind] = `least(
			(select waited_since from search_coverage_issues where not dead and has_text and not matched order by waited_since limit 1),
			` + otherModels(issueKind, `select waited_since from search_coverage_issues where not dead and model = c.model and has_text and matched order by waited_since limit 1`) + `)`
		for _, kind := range windowCoverageKinds {
			window := "select pending_since from embeddings where kind = '" + kind + "' and not dead and "
			oldest[kind] = `least(
				(` + window + `(` + windowUnembedded + `) order by pending_since limit 1),
				(` + window + `model is null and (` + windowEmbedded + `) order by pending_since limit 1),
				` + otherModels(kind, window+`model = c.model and (`+windowEmbedded+`) order by pending_since limit 1`) + `)`
		}
	}
	arms := make([]string, 0, len(coverageKinds)+len(notIndexedKinds))
	for _, kind := range coverageKinds {
		waited := `floor(extract(epoch from now() - ` + oldest[kind] + `))::bigint`
		if useUpkeep {
			waited = `case when coalesce(sum(items) filter (where not dead and not (` + current + `)), 0) > 0 then ` + waited + ` end`
		}
		arms = append(arms, `select '`+kind+`'::text as kind, true as indexed, coalesce(sum(items), 0)::bigint as items,
			       coalesce(sum(items) filter (where `+current+`), 0)::bigint as current,
			       coalesce(sum(items) filter (where dead and not (`+current+`)), 0)::bigint as failed,
			       `+waited+` as oldest
			from classes where kind = '`+kind+`'`)
	}
	for _, kind := range notIndexedKinds {
		items, from := "coalesce(sum(items), 0)", " from classes where kind = '"+kind.kind+"'"
		if !kind.kept {
			items, from = kind.items, ""
		}
		arms = append(arms, "select '"+kind.kind+"'::text, false, ("+items+")::bigint, 0::bigint, 0::bigint, null::bigint"+from)
	}
	queries := `
		deltas as (
			select kind, model, matched, dead, items from search_coverage_deltas limit ` + strconv.Itoa(coverageDeltaBound+1) + `
		),
		base_and_deltas as (
			select kind, model, matched, dead, items from search_coverage_counts
			union all select kind, model, matched, dead, items from deltas
		)`
	status := `(select count(*) from deltas)`
	if useUpkeep {
		queries = upkeepBoundedMarks + `,
		` + markedIssues + `,
		` + currentMarkedIssues + `,
		` + markClasses + `,
		base_and_deltas as (
			select kind, model, matched, dead, items from search_upkeep_counts
			union all select kind, model, matched, dead, items from mark_classes
		)`
		status = `(select n from mark_count)`
	}
	return `with ` + queries + `,
		classes as materialized (
			select kind, model, matched, dead, sum(items)::bigint as items
			from base_and_deltas group by kind, model, matched, dead
		)
		select ` + status + `, counted.*
		from (` + strings.Join(arms, "\n\t\tunion all ") + `) counted`
}

var upkeepBoundedMarks = `
	mark_sample as materialized (
		select id, source, kind, key, items, title, version_id, written_at
		from search_upkeep_marks where source = any($2::text[])
		limit ` + strconv.Itoa(coverageDeltaBound+1) + `
	), mark_count as materialized (select count(*) as n from mark_sample),
	marks as materialized (
		select * from mark_sample where (select n from mark_count) <= ` + strconv.Itoa(coverageDeltaBound) + `
	)`

const markedIssues = `marked_issues as materialized (
	select distinct key from marks where source in ('issue_text', 'issue_item') and key is not null
)`

var currentMarkedIssues = `
	mark_texts as (
		select m.key, m.id, m.written_at,
			` + contentHash(`case when m.title is not null then issue_embedding_text(m.title,
				case when t.mark_id is not null then t.markdown else v.markdown_text end) end`) + ` as hash
		from marks m
		left join lateral (select ` + versions.TextOf("") + ` as markdown_text from artifact_versions where id = m.version_id offset 0) v on true
		left join lateral (select mark_id, markdown from search_upkeep_mark_texts where mark_id = m.id offset 0) t on true
		where m.source = 'issue_text'
	), text_changes as (
		select key, id, written_at, hash, lag(hash) over by_issue as previous,
			row_number() over by_issue = 1 as is_first
		from mark_texts window by_issue as (partition by key order by id)
	), newest_change as (
		select distinct on (key) key, written_at from text_changes m
		where hash is distinct from case when is_first then coalesce(
			(select content_hash from embedding_queue where kind = 'issue' and id = m.key),
			(select embedded_hash from embeddings where kind = 'issue' and id = m.key)
		) else previous end order by key, id desc
	), current_issues as materialized (
		select c.key, c.has_text, c.matched, c.model, c.dead,
			case when n.written_at is null then c.waited_since
				else greatest((select created_at from issues where key = c.key), n.written_at)
			end as waited_since
		from search_upkeep_issue_classes(array(select key from marked_issues)) c
		left join newest_change n using (key)
	)`

const numericMarkClasses = `
	select kind, '' as model, false as matched, false as dead, items
	from marks where source = 'count'
	union all
	select kind, key::jsonb->>0, (key::jsonb->>1)::boolean, (key::jsonb->>2)::boolean, items
	from marks where source = 'window'`

const markClasses = `mark_classes as (` + numericMarkClasses + `
	union all
	select 'issue', model, matched, dead, 1 from current_issues where has_text
	union all
	select 'issue', s.model, s.matched, s.dead, -1
	from marked_issues k cross join lateral (
		select model, matched, dead from search_upkeep_issues where key = k.key and has_text offset 0
	) s
)`

var coverageStatementTimeout = 10 * time.Second

const coverageRollbackTimeout = 2 * time.Second

var ErrCoverageTimedOut = errors.New("the coverage statement ran past its statement_timeout")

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

func planUpkeepCoverage(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `set local enable_bitmapscan = off`)
	return err
}

const OwnerReadsSearchCoverage store.OwnerRule = "read the search coverage counts that the server keeps over every project"

var ErrCoverageNotCountedForCaller = errors.New("the search coverage of the rows that this caller may read is counted from the kept rows of each item, and this database no longer keeps them")

var callerReadsEveryRow = `select coalesce(current_setting('dispatch.request_role', true), '') not in ('` + store.RequestRole + `', '` + store.OpenRole + `')
	or (public.dispatch_viewer_open() and public.dispatch_search_sees_every_project() and not public.dispatch_privacy_active())`

var filteredCoverageStatement = func() string {
	const current = "$1::text <> '' and model = $1::text"
	uncounted := make([]string, 0, len(notIndexedKinds))
	for _, kind := range notIndexedKinds {
		items := kind.items
		if !kind.kept {
			items = "facts.sessions"
		}
		uncounted = append(uncounted, "('"+kind.kind+"', "+items+")")
	}
	return `
		with facts as materialized (
			select sessions from public.dispatch_search_coverage_facts()
		),
		covered as (
			select (` + windowKindArray + `)[windows.position] as kind, count(*) as items, count(*) filter (where windows.current) as current,
			       count(*) filter (where windows.dead and not windows.current) as failed,
			       min(windows.pending_since) filter (where not windows.current and not windows.dead) as waited_since
			from (select array_position(` + windowKindArray + `, kind) as position, pending_since, dead,
			             coalesce(embedding is not null and embedded_hash = content_hash and ` + current + `, false) as current
			      from embeddings
			      where (` + windowEmbedded + `) or (` + windowUnembedded + `)) windows
			group by windows.position
			union all
			select '` + issueKind + `', count(*), count(*) filter (where issues.current), count(*) filter (where issues.dead and not issues.current),
			       min(issues.waited_since) filter (where not issues.current and not issues.dead)
			from (select dead, waited_since, matched and ` + current + ` as current from search_coverage_issues where has_text) issues
		)
		select 0::bigint, kind, true, items, current, failed,
		       floor(extract(epoch from now() - waited_since))::bigint
		from covered
		union all
		select 0::bigint, uncounted.kind, false, uncounted.items::bigint, 0::bigint, 0::bigint, null::bigint
		from facts cross join lateral (values ` + strings.Join(uncounted, ", ") + `) uncounted (kind, items)`
}()

func Coverage(ctx context.Context, database *store.Store, identity string) (model.SearchCoverage, error) {
	return readCoverage(ctx, database, identity, nil)
}

func readCoverage(ctx context.Context, database *store.Store, identity string, checkKept func(context.Context, pgx.Tx) error) (model.SearchCoverage, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return model.SearchCoverage{}, fmt.Errorf("search coverage: %w", err)
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(coverageStatementTimeout)); err != nil {
		return model.SearchCoverage{}, fmt.Errorf("search coverage: bound the statement: %w", err)
	}
	var report model.SearchCoverage
	var filtered bool
	if err := store.AsOwner(ctx, tx, OwnerReadsSearchCoverage, func(tx pgx.Tx) error {
		var err error
		report, filtered, err = readKeptCoverage(ctx, tx, identity, database.Pool.IsRequest(), checkKept)
		return err
	}); err != nil {
		return model.SearchCoverage{}, err
	}
	if !filtered {
		return report, nil
	}
	if err := planCoverage(ctx, tx); err != nil {
		return model.SearchCoverage{}, err
	}
	return queryCoverage(ctx, tx, filteredCoverageStatement, identity)
}

func readKeptCoverage(ctx context.Context, tx pgx.Tx, identity string, request bool, checkKept func(context.Context, pgx.Tx) error) (model.SearchCoverage, bool, error) {
	gate, err := upkeep.ReadGateInTx(ctx, tx)
	if err != nil {
		return model.SearchCoverage{}, false, coverageFailed(ctx, err)
	}
	if !gate.On && !gate.KeptTriggers {
		return model.SearchCoverage{}, false, ErrCoverageNotFilled
	}
	whole := !request
	if request {
		if err := tx.QueryRow(ctx, callerReadsEveryRow).Scan(&whole); err != nil {
			return model.SearchCoverage{}, false, coverageFailed(ctx, fmt.Errorf("ask whether the caller reads every row: %w", err))
		}
	}
	if !whole {
		if !gate.KeptTriggers {
			return model.SearchCoverage{}, false, ErrCoverageNotCountedForCaller
		}
		return model.SearchCoverage{}, true, nil
	}
	if err := planCoverage(ctx, tx); err != nil {
		return model.SearchCoverage{}, false, err
	}
	if gate.On {
		if err := planUpkeepCoverage(ctx, tx); err != nil {
			return model.SearchCoverage{}, false, coverageFailed(ctx, err)
		}
		report, err := queryCoverage(ctx, tx, upkeepCoverageReadStatement, identity, upkeep.OwnSources)
		return report, false, err
	}
	if checkKept != nil {
		if err := checkKept(ctx, tx); err != nil {
			return model.SearchCoverage{}, false, err
		}
	}
	report, err := coverageRead(ctx, tx, identity)
	return report, false, err
}

func coverageRead(ctx context.Context, tx pgx.Tx, identity string) (model.SearchCoverage, error) {
	return queryCoverage(ctx, tx, coverageReadStatement, identity)
}

func queryCoverage(ctx context.Context, tx pgx.Tx, statement, identity string, extra ...any) (model.SearchCoverage, error) {
	var report model.SearchCoverage
	if identity != "" {
		place, name := embed.IdentityPlace(identity)
		report.Identity, report.Place, report.Model = &identity, &place, &name
	}
	kinds := countsByKind(&report.Kinds)
	report.NotIndexed = make([]model.SearchCoverageNotIndexed, len(notIndexedKinds))
	for position, kind := range notIndexedKinds {
		report.NotIndexed[position].Kind = kind.kind
	}
	args := make([]any, 1+len(extra))
	args[0] = identity
	copy(args[1:], extra)
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return model.SearchCoverage{}, coverageFailed(ctx, err)
	}
	defer rows.Close()
	var deltaRows int64
	for rows.Next() {
		var kind string
		var indexed bool
		var counts model.SearchCoverageCounts
		if err := rows.Scan(&deltaRows, &kind, &indexed, &counts.Items, &counts.Current, &counts.Failed, &counts.OldestLackingSeconds); err != nil {
			return model.SearchCoverage{}, coverageFailed(ctx, err)
		}
		if !indexed {
			position, ok := notIndexedPositions[kind]
			if !ok {
				return model.SearchCoverage{}, fmt.Errorf("search coverage: unknown kind %q", kind)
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
			return model.SearchCoverage{}, fmt.Errorf("search coverage: unknown kind %q", kind)
		}
		*into = counts
	}
	if err := rows.Err(); err != nil {
		return model.SearchCoverage{}, coverageFailed(ctx, err)
	}
	if deltaRows > coverageDeltaBound {
		return model.SearchCoverage{}, ErrCoverageFoldBehind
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
