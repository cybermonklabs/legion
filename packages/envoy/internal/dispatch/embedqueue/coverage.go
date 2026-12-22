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

// coverageStatementRows bounds how many rows one coverage statement changes. Each statement is
// its own short transaction, so a pass over a large database never holds locks a live write
// would wait behind for longer than one small statement takes.
const coverageStatementRows = 500

// identityRecheckInterval is how long, plus up to a tenth again, Run's coverage loop waits
// between runs of the identity steps and the record step (runCoverage, recheckCoverage), and
// after a failed run before it tries that run again. While a rolling deploy that changes the
// identity still has an old-configuration process embedding, that process commits vectors the
// new identity must drop; ten minutes was the whole pass's period before, and nothing faster is
// owed to a vector search already filters out by identity. The wait runs on the queue's clock
// (Deps.Clock), so a test that wants the recheck moves that clock there: this is the one interval
// the coverage loop runs under.
const identityRecheckInterval = 10 * time.Minute

// issueKind is the only indexed kind the coverage pass can build from its source.
// The block index owns window text.
const issueKind = "issue"

// issueText is an issue's text over issues i: the expression the issue's write-time triggers
// enqueue, byte for byte - 0073's on issues, as 0140 replaced it, and 0140's on a new version of
// an issue's primary document, which enqueue issue_embedding_text(new.title,
// issue_embedding_spec(new.key)).
const issueText = `issue_embedding_text(i.title, issue_embedding_spec(i.key))`

// contentHash renders embeddings_enqueue's own content_hash expression (0072, 0118) over the text
// expression expr, so a hash computed here equals the content_hash a trigger would store for that
// text.
func contentHash(expr string) string {
	return "encode(sha256(convert_to(" + expr + ", 'UTF8')), 'hex')"
}

// windowCoverageKinds is every kind whose rows the writers of windows own: one row per window
// of a document's, a comment's, a message's blocks or of an ask's parts (INFRA-370). Migration
// 20261102233626 and the three after it dropped the whole-text triggers these replace, so
// every such row is written by the block-index tick's window arm, which writes the windows of
// every comment, message, ask and document whose blocks a write recorded and whose windows it
// left to that tick (INFRA-988). No statement of this pass may invent one: the pass has no way
// to window an owner, and a row it inserted for a window that no longer exists would be
// embedded for ever at a text no reader can reach. The coverage pass settles windows
// and repairs their embedder identity, but only the block index builds them.
// The report counts them from their own rows (windowEmbedded, windowUnembedded).
var windowCoverageKinds = []string{"document_block", "comment_block", "message_block", "ask_part"}

// WindowCoverageKinds is the set of window kinds the coverage pass counts separately.
func WindowCoverageKinds() []string { return slices.Clone(windowCoverageKinds) }

// windowItems is the test a row of embeddings meets to be an item of a window kind the report
// counts: a row of a window kind (windowCoverageKinds), since a window exists only while the
// write that made it says so, whose text has something to embed (somethingToEmbed).
// windowEmbedded and windowUnembedded split those rows in two halves, each the other's negation
// over them (content_hash is NOT NULL): embedded at the row's current text, and not.
//
// The kind is tested by a regex that matches the window kinds alone, anchored at both ends, and
// not by kind in (...), so that the two window indexes are the only indexes of embeddings that
// can read a window row (planCoverage). The planner reads kind in (...) as kind = any(...), and
// since both halves begin with it, it takes it out of their OR as a condition of its own: one
// that a btree on kind reads (embeddings_pkey, embeddings_kind_project, embeddings_window_owner),
// and one that proves the predicate of each partial index on a list of kinds holding the window
// kinds (embeddings_kind_project's five, embeddings_window_owner's four). Each of those indexes
// was then a way to read the arm, with the blank test's regex as a filter over every window's
// text, and the planner chose among them by its estimates. A btree reads a regex only through
// the fixed prefix every match begins with, and these kinds share no first character, so the
// pattern has none; and the planner proves an index's predicate from a regex only where that
// predicate holds the same regex. A kind list whose kinds shared a prefix, or a single kind, could
// give a btree on kind a range to read again.
//
// Each half is, word for word, the predicate of the index that half is read through (migrations
// 20261124011835_embeddings_window_unembedded_since and
// 20261124011836_embeddings_window_embedded_since, which replaced the earlier two window indexes
// with the same predicates): the planner proves a predicate by comparing parsed expressions, so
// the kind's regex there is this one too. The recount's window statement (windowClasses) ORs the
// two as its WHERE, so the planner proves that the two indexes together hold every row it
// selects, reads it through a BitmapOr of both, and leaves those conditions to them: the bitmap
// heap scan over that BitmapOr visits each heap page holding window rows once and keeps the
// regexes to its recheck, which an exact bitmap never runs, so the statement tests no window's
// text (planCoverage says why that is the plan in every state of the table). The report's probes
// of the oldest lacking window (coverageRead) each name one half, so each reads the first entry of
// that half's index. The columns are named bare, as an index predicate names them. A change to the
// kinds, either regex or either half is a change to those indexes too, and owes a migration that
// builds them again with it; without one the answers stay right and both statements read
// embeddings by a scan that tests every window's text again, the one path to the window rows left.
var (
	windowItems      = "kind ~ '^(" + strings.Join(windowCoverageKinds, "|") + ")$' and " + somethingToEmbed("text_snapshot")
	windowEmbedded   = windowItems + " and embedding is not null and embedded_hash = content_hash"
	windowUnembedded = windowItems + " and (embedding is null or embedded_hash is distinct from content_hash)"
)

// windowKindArray is windowCoverageKinds as a text[] literal, for the recount's window statement
// (windowClasses), which groups its rows by a kind's position in it and names each kind from its
// position.
var windowKindArray = "'{" + strings.Join(windowCoverageKinds, ",") + "}'::text[]"

// issueSourceFrom is every issue (issues i) beside what its source (issueSource) is computed from
// and compared with, for the step that records sources (recordIssueSources) and for the recount's
// find of the issues whose state rows are stale (staleIssueKeys):
//
//   - spec: the id and the row version (xmin) of the latest version of the issue's primary
//     document, the version whose markdown issue_embedding_spec (0140) returns. That function
//     joins artifacts to artifact_versions; this reads the primary document's id first, so the
//     version is the first row of a backward scan of artifact_versions_artifact_id_number_key and
//     no other version of the document is read or sorted. Both name the same version:
//     artifacts_one_primary, unique on (issue_key) where is_primary, makes the subquery one id or
//     none (none gives no row, as the join gives none), and unique (artifact_id, number) makes the
//     highest number one version. It reads no markdown: reading every issue's spec on every call
//     is the cost the source exists to save.
//   - e: the issue's embeddings row, when it has one.
//   - r: the issue's recorded source (embedding_issue_sources), when it has one.
//
// Migration 20261124011834_search_coverage_counts's search_coverage_issue_refresh renders the two
// again, word for word, and TestTheRefreshAndTheRecountRenderAnIssuesInputsAlike holds the two
// renderings equal. Were they to differ no count would be wrong, but every refresh would build and
// hash its issue's text and every recount would find every issue stale.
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

// issueSource is an issue's source over issueSourceFrom: the inputs its text is built from as
// they stand - the latest primary version's id and xmin ('-' for each when there is none), its
// row's content_hash ('-' with no row) and its title, never null - joined by ':'.
// recordIssueSources records it where the row's content_hash is the hash of the issue's current
// text. Where the recorded source still equals it, the title, the latest primary version (by id
// and row version) and content_hash are all the ones that step checked, so the issue's text is
// the one whose hash is content_hash, and search_coverage_issue_refresh reads the hash from there.
//
// Every change of an input changes it: a title edit, with or without the trigger; a new spec
// version; a version's markdown changed in place, with or without triggers, which gives the row a
// new xmin; and a trigger's write of a new text, which changes content_hash. A restore gives every
// row a new xmin, so every issue falls back to building and hashing its text until the next run
// of recordIssueSources. Its one false match is theoretical: a version changed in place whose new
// xmin repeats the recorded one after 2^32 transactions, with content_hash and title unchanged.
const issueSource = `coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':' || coalesce(e.content_hash, '-') || ':' || i.title`

// issueTextHash is the hash of an issue's current text (issueText) over issues i, as its trigger
// would store it (contentHash): what the record step checks a row's content_hash against.
var issueTextHash = contentHash(issueText)

// recordIssueSources records the source (issueSource) of up to $1 issues whose current source is
// not the one recorded, or that have none recorded, and whose embeddings row holds the issue's
// current text (its content_hash is issueTextHash), into embedding_issue_sources, so the refresh of
// an issue's state row (search_coverage_issue_refresh) reads those issues' hashes from their rows.
// An issue with no row, or whose row's text is stale, is not recorded, and the refresh builds and
// hashes its text. Once coverIssues repairs the queue and the vector store writes the current
// hash, the next run records it. The source and hash expressions match the refresh's.
//
// The hash is compared inside a CASE that asks first whether the recorded source differs, so the
// text of an issue whose source is already recorded is neither built nor hashed. Written as a
// plain conjunct, the comparison of content_hash with the hash names i and e alone, and Postgres
// evaluates it where it joins issues to embeddings (as that join's Hash Cond or Join Filter),
// below the join with r the source test needs: a run that recorded nothing still built and hashed
// every issue's text, and each statement of the boot run hashed again every issue the statements
// before it had recorded, so the boot run grew with the square of the issues (19.0 s to record
// 11,151 issues, 59.3 s for 22,302). The CASE names r, so it is evaluated above that join, and
// Postgres runs a CASE's branch only where it is chosen. content_hash IS NOT NULL stands beside
// it because a CASE is not strict: that term is what still lets Postgres join embeddings as an
// inner join, as the strict comparison let it before.
//
// It is idempotent and safe beside a live write and beside another process's run. It writes
// embedding_issue_sources alone, never embeddings, so it changes nothing the triggers wrote. A
// source names every input of the text it was checked against, so a write that commits after
// this statement's snapshot leaves a source that no longer matches the inputs the refresh reads,
// and the refresh falls back to the hash: a recorded source is never trusted beyond the inputs it
// names. Two runs recording one issue at once write the same source, and the DO UPDATE's WHERE
// makes the second write nothing, so a run that finds only what another run recorded changes
// nothing and ends (recordSources).
var recordIssueSources = `
	insert into embedding_issue_sources (key, source)
	select i.key, ` + issueSource + `
	from ` + issueSourceFrom + `
	where e.content_hash is not null
	  and case when r.source is distinct from (` + issueSource + `) then e.content_hash = ` + issueTextHash + ` else false end
	limit $1
	on conflict (key) do update set source = excluded.source
	where embedding_issue_sources.source is distinct from excluded.source`

// foreignRows tells whether any row of the covered kinds (coverageKinds) holds what
// coverForeignVectors or coverForeignDead would change for the configured identity ($1): a vector
// another identity made (`embedding is not null and model is distinct from $1`, a row of
// embeddings), or an item dead under another identity (`dead and dead_model is distinct from $1`,
// a row of embedding_queue). It reads a few blocks of two indexes to answer it, however many rows
// the covered kinds hold.
//
// No index reads `is distinct from`, so a statement that tests it reads every row of the covered
// kinds when no row of another identity exists, which is what the pass finds on every run but those
// after an embedder change. The identity is never null, being a Go string, and for text under a
// deterministic collation, as the database's default is, a <> b holds exactly where a < b or a >
// b does. So a column is distinct from the identity exactly where it sorts below it, sorts above
// it or is null, and each arm asks those three: the first entry below the identity, the first
// above it and the first null, of migration 20261204071104_embeddings_vector_model's index (model,
// over the covered kinds' rows of embeddings with a vector) for the vector arm and of
// embedding_queue_dead_model (dead_model, over the covered kinds' dead rows of embedding_queue)
// for the dead arm. coalesce answers its first argument that is not null and evaluates none after
// it, so the statement stops at the first probe that finds a row.
//
// Each probe orders by its index's key and stops at its first row, and is a scalar subquery.
// Postgres prices an exists, and an unordered limit 1, for the first row it expects to meet, and
// under the generic plan it takes `model < $1` to keep a third of the rows, so a sequential scan
// looks as cheap as the index: written as the three tests in exists arms, the statement still read
// embeddings by a Seq Scan there (66,630 blocks). A sequential scan must read and sort every
// matching row to answer an ordered probe, so the ordered read of the index is the plan whatever
// the statistics say, and each probe reads one descent of its index. An exists would not keep the
// order: simplify_EXISTS_query strips the order by and the limit inside one.
//
// The kinds are literals (coverageKindsIn), not a parameter: the planner reads a partial index only
// where it proves the index's predicate from the statement's conditions, and under the generic plan
// `kind = any($1)` has no value to prove one from. The list is the two indexes' kind test word for
// word, so a change to coverageKinds is a change to both indexes too, and owes a migration that
// builds them again with it; without one the answer stays right and each probe reads its table by a
// scan again.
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

// foreignRowsLeft counts the rows foreignRows looks for, the vectors and the dead rows apart, for
// the warning Cover logs when it leaves them in place.
const foreignRowsLeft = `
	select (select count(*) from embeddings where kind = any($1) and embedding is not null and model is distinct from $2),
	       (select count(*) from embedding_queue where kind = any($1) and dead and dead_model is distinct from $2)`

// coverageKinds is every kind meaning search covers, the one this pass builds (issueKind)
// and the window kinds the indexers own (windowCoverageKinds), and the argument foreignRowsLeft
// takes. foreignRows names them as literals instead (coverageKindsIn).
var coverageKinds = append([]string{issueKind}, windowCoverageKinds...)

// coverageKindsIn is the test a row meets to be of a covered kind (coverageKinds), each kind a
// literal, as foreignRows' probes name it: `kind in ('issue', 'document_block', …)`, in
// coverageKinds' order. It is, word for word, the kind test of the predicates of the indexes those
// probes read (migrations 20261204071104_embeddings_vector_model on embeddings, and
// embedding_queue_dead_model on embedding_queue), so the planner proves each index's predicate
// from it under any plan; foreignRows says why the kinds are no parameter there.
var coverageKindsIn = "kind in ('" + strings.Join(coverageKinds, "', '") + "')"

// foreignRowsExist reports whether any row of the covered kinds (coverageKinds) carries an
// identity other than identity: a vector another model or place made, or a row dead under one.
func foreignRowsExist(ctx context.Context, deps Deps, identity string) (bool, error) {
	var foreign bool
	if err := deps.Store.Pool.QueryRow(ctx, foreignRows, identity).Scan(&foreign); err != nil {
		return false, fmt.Errorf("coverage pass: find other identities' rows: %w", err)
	}
	return foreign, nil
}

// decideIdentitySteps decides whether this pass runs coverForeignVectors and coverForeignDead:
// only once the configured embedder has answered, since a misconfigured one
// (a misnamed Azure deployment answers 404 DeploymentNotFound) would otherwise drop, at its first
// pass, every vector the identity before it made, with nothing able to embed those items again.
// With no row those steps would change (foreignRows) it runs neither and calls the embedder zero
// times; skipped is false, as there is nothing to skip. With such rows it runs them, with no call,
// when an Embed this process's queue made has already succeeded (Deps.proven), and otherwise
// embeds embedCanary (proveEmbedder): a success is proof; a failure, a throttle included, skips
// them until a later run (runCoverage), logged once at WARN with the identity, the canary's
// error, and how many vectors and dead rows stay in place.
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

// identityRun is what one run of the identity steps (runIdentitySteps) found and did.
type identityRun struct {
	// skipped is whether the run left rows of another identity in place: because this process's
	// embedder does not hold the active identity, or because that embedder has not answered yet.
	skipped bool
	// active is the embedder identity every process's queue works for (activeIdentity), and mine
	// whether it is this process's own.
	active              string
	mine                bool
	dropped, readmitted int64
}

// runIdentitySteps decides whether to run the identity steps and runs them over every covered
// kind when it does - the same kinds decideIdentitySteps looked for rows of another identity in
// (coverageKinds), the windows the indexers own among them, since an old-configuration process
// commits those vectors too. Only the process whose embedder holds the active identity
// (embedderActive) drops or re-admits anything, over any kind, and only once that embedder has
// answered (decideIdentitySteps). A process whose identity is not active sends no canary and
// changes nothing, but still reads whether rows of another identity exist, so its pass says
// whether it left any in place and its loop keeps looking (runCoverage): the identity it is
// configured with becomes the active one once no live process carries the one before it, and
// from then on its runs do the dropping.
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

// Cover repairs issues missed by enqueueing, settles blank texts and retires foreign vectors.
// Only the caller holding the queue may change it.
func Cover(ctx context.Context, deps Deps) error {
	_, err := coverPass(ctx, deps)
	return err
}

// coverPass is Cover, returning what its identity steps found for runCoverage.
func coverPass(ctx context.Context, deps Deps) (identityRun, error) {
	ready, err := deps.batchReady(ctx)
	if err != nil || !ready {
		return identityRun{}, err
	}
	identity := deps.Embedder.Identity()
	settled, err := coverDeadBlank(ctx, deps)
	if err != nil {
		return identityRun{}, err
	}
	repaired, err := coverIssues(ctx, deps)
	if err != nil {
		return identityRun{}, err
	}
	recorded, err := recordKeptSources(ctx, deps)
	if err != nil {
		return identityRun{}, err
	}
	// Settling runs first, so a dead row with nothing to embed is never what makes the pass
	// send a canary.
	steps, err := runIdentitySteps(ctx, deps, identity)
	if err != nil {
		return identityRun{}, err
	}
	changed := []any{
		"identity", identity, "activeIdentity", steps.active, "repaired", repaired,
		"issueSourcesRecorded", recorded, "foreignVectorsDropped", steps.dropped, "deadNothingToEmbedSettled", settled,
		"foreignDeadReadmitted", steps.readmitted, "identityStepsSkipped", steps.skipped,
	}
	report, err := Coverage(ctx, deps.Store, identity)
	if err != nil {
		if ctx.Err() != nil {
			return identityRun{}, fmt.Errorf("coverage pass: %w", err)
		}
		// The counts the fleet gate selects can be unavailable when this pass reports: not yet
		// filled, or not yet activated. The pass has done its repair by then, so it logs the
		// report's failure and returns rather than repeating the repair for the report.
		if errors.Is(err, ErrCoverageNotFilled) {
			slog.Info("dispatch embedqueue: coverage pass; the search coverage counts are not filled yet, so it reports no coverage", changed...)
			return steps, nil
		}
		slog.Warn("dispatch embedqueue: coverage pass report failed", append([]any{"error", err}, changed...)...)
		return steps, nil
	}
	var oldest any // null in the log when nothing lacks, as in the report
	if report.Total.OldestLackingSeconds != nil {
		oldest = *report.Total.OldestLackingSeconds
	}
	slog.Info("dispatch embedqueue: coverage pass", append(changed,
		"items", report.Total.Items, "current", report.Total.Current, "lacking", report.Total.Lacking,
		"failed", report.Total.Failed, "oldestLackingSeconds", oldest)...)
	return steps, nil
}

// recheckCoverage is the coverage loop's later run: the identity steps, then the step that
// records issue sources (recordIssueSources), logged when either changed anything. A failure of
// either is the run's failure, which runCoverage tries again after identityRecheckInterval.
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

// Recheck foreign vectors and dead rows periodically and immediately after the model first
// answers if the boot pass could not prove it. On the expand schema, refresh the old issue
// sources too. Retry an unsuccessful boot pass in full.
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

// reportParked tells a test of this package (Deps.coverageParked) that the coverage loop has
// settled into its wait after a pass that succeeded, which is what a test waits for to know the
// pass is done, since the loop returns only when the process stops. awaitingAnswer is false for
// the wait that owes nothing until the interval is out, when the loop reads nothing, writes
// nothing and wakes nobody; and true for the wait on the embedder's first answer after a run that
// skipped the identity steps for want of one, made only while that answer has not come, so a test
// that takes it knows the run proved nothing and left the rows it skipped alone. The wait after a
// failed pass is not reported.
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

// notIndexedKinds is every kind of node meaning search and keyword search hold no row of at
// all, in the order the report lists them, each with the expression that counts how many of it
// the database holds, read from the table that holds that kind: components from components,
// sessions from the listener's stored session list (route_roster, Dispatch's one record of
// which sessions exist, '[]' when the listener has not answered and no row at all before the
// first answer, so a deployment that resolves none counts 0), a document version from
// artifact_versions (only a document's latest text is indexed, and then as windows of its
// blocks, so no version row is an item of any covered kind), a result from check_results and a
// handoff from handoffs.
//
// Naming them is the point: with the report carrying the covered kinds alone, a reader could
// not tell a kind that is covered with nothing left to embed from one nothing indexes.
//
// kept says whether the coverage counts keep the kind's count. Each kind's is kept but the
// session's: the recount counts a kept kind from its table (items) into its one class
// (countsGroups) and the report reads that class, while route_roster holds one row whatever the
// sessions it lists, so the report reads the session count (items) from that row itself
// (coverageReadStatement).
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

// notIndexedPositions is each notIndexedKinds kind's place in the report's list, so the rows of
// one statement, whose order no union all promises, land in the order declared above.
var notIndexedPositions = func() map[string]int {
	positions := make(map[string]int, len(notIndexedKinds))
	for position, kind := range notIndexedKinds {
		positions[kind.kind] = position
	}
	return positions
}()

// coverageDeltaBound is how many delta rows (search_coverage_deltas) the report reads at most
// before it refuses with ErrCoverageFoldBehind, and the number the route's message names
// (100,000). Delta rows build up only while no fold runs - during
// a recount, which holds the counts lock for at most its statement bound (coverageRecountTimeout),
// or while the fold fails - so the bound must be at least four times twice the most rows
// production's counted tables changed in any span of one recount bound and one fold period, read
// from pg_stat_user_tables over a weekday hour of the agents' peak load.
const coverageDeltaBound = 100000

// CoverageDeltaBound returns the most unapplied marks or unfolded delta rows the search coverage
// report reads.
func CoverageDeltaBound() int { return coverageDeltaBound }

// ErrCoverageNotFilled is what Coverage answers before the first fill of the counts it reads
// has committed. The route answers it 503 SEARCH_COVERAGE_NOT_FILLED.
var ErrCoverageNotFilled = errors.New("the search coverage counts are not filled yet")

// ErrCoverageFoldBehind is what Coverage answers when more than coverageDeltaBound marks (or
// kept deltas) have not been applied to the base. The route answers 503 SEARCH_COVERAGE_FOLD_BEHIND.
// Its text writes the bound with thousands separators ("100,000").
var ErrCoverageFoldBehind = fmt.Errorf(
	"more than %s rows of writes are not folded into the search coverage counts yet", pgmigrate.Thousands(coverageDeltaBound))

// Both statements return the mark/delta count, the fill flag and the six columns of the report,
// at one snapshot and one now(). Each age probe takes the earliest entry of one partial index.
var coverageReadStatement = makeCoverageRead(false)
var upkeepCoverageReadStatement = makeCoverageRead(true)

func makeCoverageRead(useUpkeep bool) string {
	const current = "matched and $1::text <> '' and model = $1::text"
	// Probe every other model with a live matched class. With no identity, probe all of them.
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
	status := `(select count(*) from deltas), exists (select 1 from search_coverage_filled where id)`
	if useUpkeep {
		queries = upkeepBoundedMarks + `,
		` + markedIssues + `,
		` + currentMarkedIssues + `,
		` + markClasses + `,
		base_and_deltas as (
			select kind, model, matched, dead, items from search_upkeep_counts
			union all select kind, model, matched, dead, items from mark_classes
		)`
		status = `(select n from mark_count), true`
	}
	return `with ` + queries + `,
		classes as materialized (
			select kind, model, matched, dead, sum(items)::bigint as items
			from base_and_deltas group by kind, model, matched, dead
		)
		select ` + status + `, counted.*
		from (` + strings.Join(arms, "\n\t\tunion all ") + `) counted`
}

// The extra mark distinguishes exactly at the bound from above it. Do not open the issue
// rows or decode any numeric mark on a snapshot that will be refused.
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

// Match the worker's text replay for waiting age. A new version with the same text does not
// restart the wait. Use preserved markdown when an outstanding mark's version has changed.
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

// coverageStatementTimeout is the statement_timeout Coverage holds its statement to: Postgres ends
// a statement that runs past it, and Coverage answers that as ErrCoverageTimedOut, which the
// route answers 503 SEARCH_COVERAGE_TIMEOUT. 10 s, because it is a third of the 30 s socket
// timeout of the search coverage probe (dispatch://INFRA-1482), so the route answers the probe
// well before the probe gives up; it is below the 15 s the route's slowest answer of a day is
// held to; and the statement it bounds reads a number of rows that does
// not grow with the corpus (coverageRead), so it is reached only by a database that does not
// answer, which is what the 503 is for. A var, not a const, so another package's test can shorten
// it (ShortenCoverageBoundForTest) rather than wait ten seconds out, as endSearchStatementsAt
// shortens search's bound.
var coverageStatementTimeout = 10 * time.Second

// coverageRollbackTimeout bounds Coverage's rollback, which runs after the statement whatever
// happened to it. It is not the statement's bound: it ends a rollback the database will not
// take, so no caller is held by one.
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

// coverageFailed wraps err, an error of the coverage statement or of the settings planCoverage
// runs under its bound, as Coverage answers it: as ErrCoverageTimedOut as well when Postgres
// ended the statement itself (SQLSTATE 57014, query_canceled) while ctx is still live -
// coverageStatementTimeout's doing, or an operator's pg_cancel_backend, which counted nothing
// either. A caller whose own context ended gets the error of that, not a timeout of the server's.
func coverageFailed(ctx context.Context, err error) error {
	if store.ReadCancellation(ctx, err) == store.TimedOut {
		return fmt.Errorf("search coverage: %w: %w", ErrCoverageTimedOut, err)
	}
	return fmt.Errorf("search coverage: %w", err)
}

// coverageSettings are the settings planCoverage runs before the report's statement (coverageRead)
// and before the recount's window statement (windowClasses): sequential scans, sorts, parallel
// workers and JIT off, and work_mem raised so that the bitmap stays exact (planCoverage says why).
// They are set local, in one Exec: they carry no argument, so pgx sends them over the simple
// protocol, which takes a statement list, as beginMeaningScan's settings go (api/search.go).
const coverageSettings = `set local enable_seqscan = off; set local enable_sort = off; set local max_parallel_workers_per_gather = 0; set local jit = off; set local work_mem = '128MB'`

// planCoverage runs coverageSettings in tx, Coverage's transaction or the recount's window group's,
// which then runs its statement. Every setting is set local, so none outlives tx and the connection
// goes back to the pool with none of them. Coverage calls it once it has bounded the statement,
// so the settings run under coverageStatementTimeout too. It is a function of its own so that a
// test or a measurement of a statement sets tx as Coverage does. It reads nothing first: no
// estimate of the planner's decides how the rows are read, so there is no statistic to read, and
// the coverage read must hold its bound whatever the statistics read and whatever share of the
// windows is embedded.
//
// Under these settings each probe of the report (coverageRead) has one path that is not off: it
// orders by the key after the equality keys of the one index whose predicate its WHERE holds word
// for word, so that index hands its entries over in that order and the first answers. Every other
// path sorts, or scans the table, and both are off.
//
// Under these settings the recount's window statement (windowClasses), which reads the window rows
// as the window arm of main's coverage statement read them, has exactly one access path. The
// planner reads a table's rows by a sequential scan, or through an index that reads one of the
// statement's conditions, whose predicate those conditions prove, whose order the statement can
// use, or that holds every column the statement reads (an index-only scan). The kind test is a
// regex that no btree reads and that proves no other index's predicate (windowItems), as its
// blank test is; it groups by the kind's position, an expression no index is ordered by
// (windowClasses); it reads columns no index holds; the HNSW index embeddings_cosine, on
// embedding, answers an order by distance alone and has no bitmap scan; and it selects embedded
// rows and dead ones, so its conditions do not prove embeddings_pending's predicate
// (embedded_hash is distinct from content_hash and not dead). That leaves a sequential scan, which
// would run the blank test over every window's text and which enable_seqscan = off disables, and
// one bitmap heap scan over a BitmapOr of the two window indexes, each of whose predicates one side
// of its OR proves (the BitmapOr reads embeddings_window_unembedded_since twice, once for each test
// of that half's own OR). With both window indexes dropped, the window rows are read by the
// disabled sequential scan and by nothing else (TestNoOtherIndexCanReadTheWindowKinds); with them,
// the bitmap is the plan on a table of a few dozen rows and under costs pushed to extremes
// (TestCoverageReadsTheWindowKindsThroughABitmapOfBothIndexes).
//
// So the window statement's cost is the data's: every entry of both window indexes, and each heap
// page holding window rows once, in the table's order, with the regexes left to the recheck, which
// an exact bitmap never runs. That holds whatever the visibility map holds, since the scan reads the rows'
// columns from each such page whether it is all-visible or not; whatever the statistics read,
// since no estimate chooses the path; and whatever share of the windows is embedded, since the one
// bitmap holds both halves. work_mem is raised to 128MB so that the bitmap stays exact: an exact
// bitmap takes about 64 to 96 bytes a heap page, so 128MB holds about eight times production's
// 171,000 pages of embeddings, and a page a bitmap held only lossily would be rechecked against
// the indexes' predicates, the regex over its windows' text among them. A bitmap takes only what
// its pages need, so the setting is a ceiling, not an allocation.
//
// The planner's other choices by estimate are off too. enable_sort = off leaves the window
// statement's grouping, and the report's, to a HashAggregate, where the planner would otherwise
// weigh a Sort and a GroupAggregate against it by its estimate of the rows.
// max_parallel_workers_per_gather = 0, since the planner chooses a parallel plan by its estimated
// cost, and the parallel bitmap plan was the slower on a pod's test Postgres. jit = off, since
// Postgres compiles a statement whose estimated cost passes a threshold, and every measurement of
// the window statement ran with JIT off (a pod's test server and the builds Job), as production's
// database runs without JIT (testdb.WithoutJIT says why). Index and index-only scans stay on: they
// are the report's probes.
//
// Each version of main's coverage statement before the window statement left the planner a
// choice of paths, and scale testing found each choice wrong in a state a production table
// spends time in. The planner cannot
// estimate either half of the window rows: both predicates compare embedded_hash with
// content_hash, two columns of one row, which it prices at its default equality selectivity, half
// a percent (at production's size, 4,868 rows estimated against 974,072 read for the embedded
// half, and 977,422 against 9,840 for the other). A version that left the planner free read the
// windows, with a third or more of embeddings' pages not all-visible after an ANALYZE, by a
// sequential scan that ran the blank test over every window's text, reaching 10 s at 3.2 times
// production's size (dispatch://INFRA-4241/artifact/tester-scale-job-b3756b91-log); and the
// version after it, left free, read the windows that way even freshly vacuumed (4.0 to 5.9 s at
// 0.3 x production's size on a pod's test Postgres, against 1.6 to 2.1 s by the bitmap). A later
// version read each half by an index-only scan of its own index while the statistics recorded at
// least 0.3 of embeddings' pages all-visible (pg_class.relallvisible over relpages); but only a
// VACUUM or an ANALYZE changes that record, and autoanalyze waits for a tenth of the rows to
// change, so the statistics can record 0.453 of the pages all-visible while none is, and that plan
// then fetched every window row from the heap one at a time: 3,536 ms at production's size and
// 7,668 ms at twice it, 10 s at 2.54 times
// (dispatch://INFRA-4241/artifact/tester-r2-job-2f9a6fc1-log). A version after that had the
// bitmap from the planner's underestimate of the embedded half; after an embedder change drops
// every window's vector (coverForeignVectors) that half is empty, and the planner read the arm
// through embeddings_kind_project by kind, with the regex as the heap scan's filter over every
// window's text: 4,590 ms at production's size and 8,455 ms at twice it, 10 s at 2.33 times
// production's size. The coverage read must hold its bound up to at least 4 times production's
// size. The times at production's size and twice it come from scale runs in a builds Job
// (8 CPUs, 16 GiB).
func planCoverage(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, coverageSettings); err != nil {
		return coverageFailed(ctx, fmt.Errorf("plan the statement: %w", err))
	}
	return nil
}

// planUpkeepCoverage keeps the bounded mark read on the source index.
func planUpkeepCoverage(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `set local enable_bitmapscan = off`)
	return err
}

// Coverage reports how much of what meaning search covers (coverageKinds) has a current vector
// from identity, the configured embedder's (empty when none is configured), and how many items
// each kind it covers nothing of (notIndexedKinds) holds. Its definitions are
// model.SearchCoverageCounts'; Total sums the covered kinds, and its oldest lacking age is
// theirs. An uncovered kind is in no total: it has no vector to be behind on.
//
// The fleet gate chooses the counts at the same snapshot as the report. When upkeep is
// active, the read uses its base and unapplied marks; during a roll it uses the kept counts and deltas.
// Both refuse a backlog over coverageDeltaBound.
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
func Coverage(ctx context.Context, database *store.Store, identity string) (model.SearchCoverage, error) {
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
	gate, err := upkeep.ReadGateInTx(ctx, tx)
	if err != nil {
		return model.SearchCoverage{}, coverageFailed(ctx, err)
	}
	if !gate.On && !gate.KeptTriggers {
		return model.SearchCoverage{}, ErrCoverageNotFilled
	}
	if err := planCoverage(ctx, tx); err != nil {
		return model.SearchCoverage{}, err
	}
	if gate.On {
		if err := planUpkeepCoverage(ctx, tx); err != nil {
			return model.SearchCoverage{}, coverageFailed(ctx, err)
		}
		return queryCoverage(ctx, tx, upkeepCoverageReadStatement, identity, upkeep.OwnSources)
	}
	return coverageRead(ctx, tx, identity)
}

// coverageRead runs the report's one statement (coverageReadStatement) for identity in tx, a
// transaction its caller holds and has set as the statement runs under: Coverage's read-only
// transaction, once it has bounded the statement and planCoverage has set its settings, and the
// repeatable-read transaction of a test that compares the answer with main's coverage statements
// at one snapshot. It answers ErrCoverageNotFilled while no fill has ended, ErrCoverageFoldBehind
// when the statement read more than coverageDeltaBound delta rows, and otherwise the report: each
// covered kind's counts with lacking computed here, an oldest lacking age past the statement's
// now() read as 0, each not-indexed kind's items, and the totals.
func coverageRead(ctx context.Context, tx pgx.Tx, identity string) (model.SearchCoverage, error) {
	return queryCoverage(ctx, tx, coverageReadStatement, identity)
}

func queryCoverage(ctx context.Context, tx pgx.Tx, statement, identity string, extra ...any) (model.SearchCoverage, error) {
	var report model.SearchCoverage
	if identity != "" {
		place, name := embed.IdentityPlace(identity)
		report.Identity, report.Place, report.Model = &identity, &place, &name
	}
	kinds := map[string]*model.SearchCoverageCounts{
		"issue":          &report.Kinds.Issue,
		"document_block": &report.Kinds.DocumentBlock,
		"comment_block":  &report.Kinds.CommentBlock,
		"message_block":  &report.Kinds.MessageBlock,
		"ask_part":       &report.Kinds.AskPart,
	}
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
	var filled bool
	for rows.Next() {
		var kind string
		var indexed bool
		var counts model.SearchCoverageCounts
		if err := rows.Scan(&deltaRows, &filled, &kind, &indexed, &counts.Items, &counts.Current, &counts.Failed, &counts.OldestLackingSeconds); err != nil {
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
		// A row that became pending in a transaction that began after this statement's own
		// carries a pending_since a moment past this statement's now(): it has waited nothing yet.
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
	switch {
	case !filled:
		return model.SearchCoverage{}, ErrCoverageNotFilled
	case deltaRows > coverageDeltaBound:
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
