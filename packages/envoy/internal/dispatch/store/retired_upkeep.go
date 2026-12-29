package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const (
	retiredUpkeepIndex    = "index"
	retiredUpkeepTrigger  = "trigger"
	retiredUpkeepColumn   = "column"
	retiredUpkeepTable    = "table"
	retiredUpkeepFunction = "function"
)

type retiredUpkeepObject struct{ kind, relation, name string }

func (o retiredUpkeepObject) qualified() string {
	if o.relation != "" {
		return "public." + o.relation + "." + o.name
	}
	return "public." + o.name
}

func (o retiredUpkeepObject) drop() string {
	switch o.kind {
	case retiredUpkeepTrigger:
		return "drop trigger " + o.name + " on public." + o.relation
	case retiredUpkeepColumn:
		return "alter table public." + o.relation + " drop column " + o.name
	default:
		return "drop " + o.kind + " public." + o.name
	}
}

func retiredUpkeepObjects(kind, relation string, names ...string) []retiredUpkeepObject {
	objects := make([]retiredUpkeepObject, len(names))
	for i, name := range names {
		objects[i] = retiredUpkeepObject{kind, relation, name}
	}
	return objects
}

// retiredUpkeepIndexes stay out of retiredIndexes, which RetireIndexes drops on databases that have not
// switched: test templates, and the databases dispatch-seed fills.
var retiredUpkeepIndexes = []retiredIndex{{
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_pending",
	definition: "CREATE INDEX %I ON public.embeddings USING btree (next_attempt_at, kind, id) WHERE ((embedded_hash IS DISTINCT FROM content_hash) AND (NOT dead))",
}, {
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_window_unembedded_since",
	definition: "CREATE INDEX %I ON public.embeddings USING btree (kind, dead, pending_since) WHERE ((kind ~ '^(document_block|comment_block|message_block|ask_part)$'::text) AND (text_snapshot ~ '[^[:space:]]'::text) AND ((embedding IS NULL) OR (embedded_hash IS DISTINCT FROM content_hash)))",
}, {
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_window_embedded_since",
	definition: "CREATE INDEX %I ON public.embeddings USING btree (kind, dead, model, pending_since) WHERE ((kind ~ '^(document_block|comment_block|message_block|ask_part)$'::text) AND (text_snapshot ~ '[^[:space:]]'::text) AND (embedding IS NOT NULL) AND (embedded_hash = content_hash))",
}, {
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_dead_model",
	definition: "CREATE INDEX %I ON public.embeddings USING btree (dead_model) WHERE ((kind = ANY (ARRAY['issue'::text, 'document_block'::text, 'comment_block'::text, 'message_block'::text, 'ask_part'::text])) AND dead)",
}}

// retiredUpkeepSteps are dropped after the indexes, in this order, one transaction each, and no
// transaction locks two tables that a request writes. The functions follow the last trigger that calls
// them. embedding_issue_sources goes last because the nightly export takes a copy without it only where
// the columns of embeddings are gone too.
var retiredUpkeepSteps = [][]retiredUpkeepObject{
	retiredUpkeepObjects(retiredUpkeepTrigger, "issues",
		"issues_embeddings_enqueue", "search_coverage_issues_rows", "search_coverage_issues_truncate"),
	retiredUpkeepObjects(retiredUpkeepTrigger, "artifacts",
		"search_coverage_artifacts_rows", "search_coverage_artifacts_truncate"),
	retiredUpkeepObjects(retiredUpkeepTrigger, "artifact_versions",
		"artifact_versions_issue_embeddings_enqueue", "search_coverage_artifact_versions_rows",
		"search_coverage_artifact_versions_insert", "search_coverage_artifact_versions_delete",
		"search_coverage_artifact_versions_truncate"),
	slices.Concat(
		retiredUpkeepObjects(retiredUpkeepTrigger, "embeddings",
			"search_coverage_embeddings_insert", "search_coverage_embeddings_update",
			"search_coverage_embeddings_delete", "search_coverage_embeddings_truncate"),
		retiredUpkeepObjects(retiredUpkeepColumn, "embeddings",
			"next_attempt_at", "attempt_count", "confirmed_failures", "dead", "dead_model")),
	retiredUpkeepObjects(retiredUpkeepTrigger, "components",
		"search_coverage_components_insert", "search_coverage_components_delete", "search_coverage_components_truncate"),
	retiredUpkeepObjects(retiredUpkeepTrigger, "check_results",
		"search_coverage_check_results_insert", "search_coverage_check_results_delete", "search_coverage_check_results_truncate"),
	retiredUpkeepObjects(retiredUpkeepTrigger, "handoffs",
		"search_coverage_handoffs_insert", "search_coverage_handoffs_delete", "search_coverage_handoffs_truncate"),
	retiredUpkeepObjects(retiredUpkeepTrigger, "server_processes", "server_processes_search_upkeep_off"),
	retiredUpkeepObjects(retiredUpkeepTable, "", "search_coverage_counts"),
	retiredUpkeepObjects(retiredUpkeepTable, "", "search_coverage_deltas"),
	slices.Concat(
		retiredUpkeepObjects(retiredUpkeepTrigger, "search_coverage_issues", "search_coverage_issue_classes"),
		retiredUpkeepObjects(retiredUpkeepTable, "", "search_coverage_issues")),
	retiredUpkeepObjects(retiredUpkeepFunction, "",
		"embeddings_enqueue_issue()", "embeddings_enqueue_issue_spec()", "embeddings_enqueue(text, text, text)",
		"embeddings_enqueue_window(text, text, text, text[])", "search_coverage_issues_refresh()",
		"search_coverage_artifacts_refresh()", "search_coverage_artifact_versions_refresh()",
		"search_coverage_count_rows()", "search_coverage_count_embeddings()", "search_coverage_truncated()",
		"search_coverage_issue_classes()", "search_coverage_issue_refresh(text)",
		"search_coverage_issue_inputs(text, timestamp with time zone, text, xid)", "search_upkeep_off()"),
	retiredUpkeepObjects(retiredUpkeepTable, "", "embedding_issue_sources"),
}

const (
	upkeepRetirementLockTimeout = time.Second
	upkeepRetirementDeadline    = 5 * time.Second
)

const olderUpkeepRelease = "the Dispatch release whose newest search upkeep migration is 20261229181518_search_upkeep_switch_functions"

var (
	ErrUpkeepRetirementDeferred = errors.New("the removal of the older search upkeep is deferred to a later try")

	ErrSearchUpkeepNotActivated = errors.New("search upkeep is not activated on this database, so nothing of the older search upkeep is removed")

	ErrOlderUpkeepOwed = errors.New("the older search upkeep holds work that no other table records, so this release neither activates search upkeep nor removes anything of the older one: run " +
		olderUpkeepRelease + " until it sets search_upkeep_state.activated_at, then start this release again")
)

// RetiredUpkeepStanding returns the qualified names of what RetireSearchUpkeep drops that still stands,
// in the order it drops them.
func RetiredUpkeepStanding(ctx context.Context, q Queryer) ([]string, error) {
	var objects []retiredUpkeepObject
	for _, index := range retiredUpkeepIndexes {
		objects = append(objects, retiredUpkeepObject{kind: retiredUpkeepIndex, name: index.name})
	}
	standing, err := standingUpkeep(ctx, q, slices.Concat(append([][]retiredUpkeepObject{objects}, retiredUpkeepSteps...)...))
	if err != nil {
		return nil, err
	}
	return qualifiedUpkeep(standing), nil
}

func qualifiedUpkeep(objects []retiredUpkeepObject) []string {
	names := make([]string, len(objects))
	for i, object := range objects {
		names[i] = object.qualified()
	}
	return names
}

const standingUpkeepSQL = `select o.kind, o.relation, o.name
	from unnest($1::text[], $2::text[], $3::text[]) with ordinality o(kind, relation, name, position)
	where case o.kind
		when 'trigger' then exists (select from pg_catalog.pg_trigger
			where tgrelid = to_regclass('public.' || o.relation) and tgname = o.name)
		when 'column' then exists (select from pg_catalog.pg_attribute
			where attrelid = to_regclass('public.' || o.relation) and attname = o.name and not attisdropped)
		when 'function' then to_regprocedure('public.' || o.name) is not null
		else to_regclass('public.' || o.name) is not null end
	order by o.position`

func standingUpkeep(ctx context.Context, q Queryer, objects []retiredUpkeepObject) ([]retiredUpkeepObject, error) {
	kinds, relations, names := make([]string, len(objects)), make([]string, len(objects)), make([]string, len(objects))
	for i, object := range objects {
		kinds[i], relations[i], names[i] = object.kind, object.relation, object.name
	}
	rows, err := q.Query(ctx, standingUpkeepSQL, kinds, relations, names)
	if err != nil {
		return nil, fmt.Errorf("read what stands of the older search upkeep: %w", err)
	}
	standing, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (retiredUpkeepObject, error) {
		var object retiredUpkeepObject
		err := row.Scan(&object.kind, &object.relation, &object.name)
		return object, err
	})
	if err != nil {
		return nil, fmt.Errorf("read what stands of the older search upkeep: %w", err)
	}
	return standing, nil
}

// A waiting issue is not owed: its text is its title and its spec, from which the embedding queue's
// coverage pass queues it again. A window's text, a failure, and a new text that a release without
// embedding_queue gave a queued window stand in embeddings alone.
const olderUpkeepOwedSQL = `select owed.kind, owed.id from (
	(select e.kind, e.id from public.embeddings e
		where e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
		  and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)
		  and not exists (select from public.embedding_queue q where q.kind = e.kind and q.id = e.id
			and q.content_hash = e.content_hash and (q.dead or not e.dead)) limit 1)
	union all
	(select e.kind, e.id from public.embeddings e
		where e.kind = 'issue' and e.dead and e.text_snapshot ~ '[^[:space:]]'
		  and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)
		  and not exists (select from public.embedding_queue q where q.kind = e.kind and q.id = e.id
			and q.content_hash = e.content_hash and q.dead) limit 1)
	union all
	(select q.kind, q.id from public.embedding_queue q join public.embeddings e using (kind, id)
		where q.kind ~ '^(document_block|comment_block|message_block|ask_part)$'
		  and e.content_hash is distinct from q.content_hash limit 1)
) owed limit 1`

// RequireOlderUpkeepSettled returns ErrOlderUpkeepOwed while the older upkeep holds work that only
// embeddings records. A database that has switched, or that holds nothing of the older upkeep, owes none.
func RequireOlderUpkeepSettled(ctx context.Context, q Queryer) error {
	var stands bool
	if err := q.QueryRow(ctx, `select public.search_upkeep_kept_triggers_stand()`).Scan(&stands); err != nil {
		return fmt.Errorf("read whether the older search upkeep works: %w", err)
	}
	if !stands {
		return nil
	}
	var kind, id string
	switch err := q.QueryRow(ctx, olderUpkeepOwedSQL).Scan(&kind, &id); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the work only the older search upkeep records: %w", err)
	}
	return fmt.Errorf("%w (%s %s among it)", ErrOlderUpkeepOwed, kind, id)
}

const upkeepActivatedSQL = `select public.search_upkeep_has_switched()
	and coalesce((select activated_at is not null from public.search_upkeep_state where id), false)`

func requireUpkeepActivated(ctx context.Context, q Queryer) error {
	var activated bool
	if err := q.QueryRow(ctx, upkeepActivatedSQL).Scan(&activated); err != nil {
		return fmt.Errorf("read whether search upkeep is activated: %w", err)
	}
	if !activated {
		return ErrSearchUpkeepNotActivated
	}
	return nil
}

// RetireSearchUpkeep drops what the older search upkeep left and returns the names it dropped. It drops
// nothing until search upkeep is activated. A step that meets a held lock or its deadline leaves its
// objects standing for a later try, and every state between two steps serves this release and the one
// before it.
func (s *Store) RetireSearchUpkeep(ctx context.Context) (dropped []string, err error) {
	standing, err := RetiredUpkeepStanding(ctx, s.Pool)
	if err != nil || len(standing) == 0 {
		return nil, err
	}
	if err := requireUpkeepActivated(ctx, s.Pool); err != nil {
		if errors.Is(err, ErrSearchUpkeepNotActivated) {
			err = cmp.Or(RequireOlderUpkeepSettled(ctx, s.Pool), err)
		}
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, IndexRetirementLockKey, ErrIndexRetirementHeld)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = s.finishIndexBuildSession(ctx, pooled, IndexRetirementLockKey, indexRetirementKeyName, err)
	}()
	conn := pooled.Conn()
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	for _, index := range retiredUpkeepIndexes {
		gone, err := retireIndex(ctx, conn, locking, index, s.retirementHooks)
		dropped = append(dropped, gone...)
		if err != nil {
			return dropped, err
		}
	}
	for _, step := range retiredUpkeepSteps {
		gone, err := s.retireUpkeepStep(ctx, conn, step)
		dropped = append(dropped, gone...)
		if err != nil {
			return dropped, err
		}
	}
	return dropped, nil
}

func (s *Store) retireUpkeepStep(ctx context.Context, conn *pgx.Conn, step []retiredUpkeepObject) ([]string, error) {
	owed, err := standingUpkeep(ctx, conn, step)
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	names := qualifiedUpkeep(owed)
	started := s.clk().Now()
	if err := s.dropUpkeep(ctx, conn, owed, started.Add(upkeepRetirementDeadline)); err != nil {
		if ctx.Err() == nil && upkeepRetirementCut(err) {
			return nil, fmt.Errorf("%w: %s: %w", ErrUpkeepRetirementDeferred, strings.Join(names, ", "), err)
		}
		return nil, fmt.Errorf("drop %s: %w", strings.Join(names, ", "), err)
	}
	slog.Info(upkeepRetiredLine, "dropped", names, "took", s.clk().Now().Sub(started).String())
	if s.retirementHooks.afterDrop != nil {
		s.retirementHooks.afterDrop(ctx, names[len(names)-1])
	}
	return names, nil
}

// transactionTimeout is the SQLSTATE of a session that PostgreSQL ended at its transaction_timeout.
const transactionTimeout = "25P04"

func upkeepRetirementCut(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.QueryCanceled, pgerrcode.DeadlockDetected, transactionTimeout) ||
		errors.Is(err, context.DeadlineExceeded)
}

// upkeepRetirementBegin has PostgreSQL end the session at the deadline, so that a stalled client cannot
// keep a table that requests write locked. transaction_timeout is set to 0 first because PostgreSQL
// arms its timer only from 0, and leaves one that a session default armed running.
var upkeepRetirementBegin = fmt.Sprintf("begin isolation level read committed; set local transaction_timeout = 0; set local transaction_timeout = %d; set local lock_timeout = %d",
	upkeepRetirementDeadline.Milliseconds(), upkeepRetirementLockTimeout.Milliseconds())

func (s *Store) dropUpkeep(ctx context.Context, conn *pgx.Conn, owed []retiredUpkeepObject, deadline time.Time) error {
	bounded, cancel := s.clk().WithDeadline(ctx, deadline)
	defer cancel()
	tx, err := conn.BeginTx(bounded, pgx.TxOptions{BeginQuery: upkeepRetirementBegin})
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.lockTimeout())
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	exec := func(sql string) error {
		_, err := tx.Exec(bounded, StatementTimeoutSetting(deadline.Sub(s.clk().Now()))+"; "+sql)
		return err
	}
	// The release before holds this table in row share mode through each transaction that uses what is
	// dropped here, and takes that lock before it locks any table a step drops from. Taking it first
	// here too keeps the two from a deadlock.
	if err := exec(`lock table public.search_upkeep_switched in exclusive mode`); err != nil {
		return err
	}
	if err := requireUpkeepActivated(bounded, tx); err != nil {
		return err
	}
	for _, object := range owed {
		if err := exec(object.drop()); err != nil {
			return err
		}
	}
	if s.retirementHooks.beforeCommit != nil {
		s.retirementHooks.beforeCommit(bounded, owed[len(owed)-1].qualified())
	}
	return tx.Commit(bounded)
}

const upkeepRetiredLine = "dispatch: dropped a part of the older search upkeep"
