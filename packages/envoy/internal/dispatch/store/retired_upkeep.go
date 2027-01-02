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
		retiredUpkeepObjects(retiredUpkeepTable, "", "search_coverage_issues"),
		retiredUpkeepObjects(retiredUpkeepFunction, "", "search_coverage_issues_row_security_stamp()")),
	retiredUpkeepObjects(retiredUpkeepFunction, "",
		"embeddings_enqueue_issue()", "embeddings_enqueue_issue_spec()", "embeddings_enqueue(text, text, text)",
		"embeddings_enqueue_window(text, text, text, text[])", "search_coverage_issues_refresh()",
		"search_coverage_artifacts_refresh()", "search_coverage_artifact_versions_refresh()",
		"search_coverage_count_rows()", "search_coverage_count_embeddings()", "search_coverage_truncated()",
		"search_coverage_issue_classes()", "search_coverage_issue_refresh(text)",
		"search_coverage_issue_inputs(text, timestamp with time zone, text, xid)", "search_upkeep_off()"),
	slices.Concat(
		retiredUpkeepObjects(retiredUpkeepTable, "", "embedding_issue_sources"),
		retiredUpkeepObjects(retiredUpkeepFunction, "", "embedding_issue_sources_row_security_stamp()")),
}

func retiredUpkeepTables(objects []retiredUpkeepObject) []string {
	var tables []string
	for _, object := range objects {
		if object.kind == retiredUpkeepTable {
			tables = append(tables, object.name)
		}
	}
	return tables
}

// retiredUpkeepTablesGone returns the tables that RetireSearchUpkeep drops and that stand no more.
func retiredUpkeepTablesGone(ctx context.Context, q Queryer) ([]string, error) {
	tables := retiredUpkeepObjects(retiredUpkeepTable, "", retiredUpkeepTables(slices.Concat(retiredUpkeepSteps...))...)
	standing, err := standingUpkeep(ctx, q, tables)
	if err != nil {
		return nil, err
	}
	return retiredUpkeepTables(slices.DeleteFunc(tables, func(table retiredUpkeepObject) bool { return slices.Contains(standing, table) })), nil
}

const (
	upkeepRetirementLockTimeout = time.Second
	upkeepRetirementDeadline    = 5 * time.Second
)

const olderUpkeepRelease = "legion-envoy-v91.0.0, a Dispatch release whose newest search upkeep migration is 20261230232000_search_upkeep_switch_functions,"

var (
	// ErrUpkeepRetirementDeferred is a step of RetireSearchUpkeep that met a held lock, its deadline
	// or an index that reads a column it drops. A later try goes on from that step.
	ErrUpkeepRetirementDeferred = errors.New("the removal of the older search upkeep is deferred to a later try")

	// ErrUpkeepColumnIndexed is a deferred step whose columns are read by an index that the retirement
	// does not drop. PostgreSQL would drop that index with the column, so the step waits until someone
	// else drops it. The error names the index.
	ErrUpkeepColumnIndexed = errors.New("an index that the retirement does not drop reads a column that goes")

	// ErrSearchUpkeepNotActivated is a removal asked of a database on which the older search upkeep
	// may still be read, so the caller asks again later.
	ErrSearchUpkeepNotActivated = errors.New("search upkeep is not activated on this database, so nothing of the older search upkeep is removed")

	// ErrOlderUpkeepOwed is a database whose only record of some text or failure is the older search
	// upkeep's, which this release neither moves nor drops, since dropping it would lose that work.
	// Migration 20270101230811 refuses such a database, so the work came into it later.
	ErrOlderUpkeepOwed = errors.New("the older search upkeep holds work that no other table records, so this release neither activates search upkeep nor removes anything of the older one: the rows came in after this release migrated the database, as a restore of single tables brings them; on the database they came from, run " +
		olderUpkeepRelease + " until it sets search_upkeep_state.activated_at, then restore from that database again")
)

// RetiredUpkeepStanding returns the qualified names of what RetireSearchUpkeep drops that still stands,
// in the order it drops them.
func RetiredUpkeepStanding(ctx context.Context, q Queryer) ([]string, error) {
	var objects []retiredUpkeepObject
	for _, index := range retiredUpkeepIndexes() {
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
// embeddings records. A waiting issue is not owed: its text is its title and its spec, from which the
// coverage pass queues it again. A database that has switched, or that holds nothing of the older
// upkeep, owes none.
func RequireOlderUpkeepSettled(ctx context.Context, db txBeginner) error {
	q, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer q.Rollback(ctx)
	if _, err := q.Exec(ctx, PlanByKey); err != nil {
		return err
	}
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

// RetireSearchUpkeep drops what the older search upkeep left and returns the names it dropped
// (store/README.md, "Removing the older search upkeep"). It drops nothing until search upkeep is
// activated. A step that is deferred leaves its objects standing for a later try, and every state
// between two steps serves this release and the one before it.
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
	pooled, err := s.acquireIndexBuildSession(ctx, s.Pool, IndexRetirementLockKey, ErrIndexRetirementHeld)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = s.finishIndexBuildSession(ctx, pooled, IndexRetirementLockKey, indexRetirementKeyName, err)
	}()
	conn := pooled.Conn()
	dropped, err = s.retireIndexesOn(ctx, conn, retiredUpkeepIndexes())
	if err != nil {
		return dropped, err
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
	s.afterRetirementDrop(ctx, names[len(names)-1])
	return names, nil
}

const transactionTimeout = "25P04"

func upkeepRetirementCut(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.QueryCanceled, pgerrcode.DeadlockDetected, transactionTimeout) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUpkeepColumnIndexed) || errors.Is(err, errUpkeepIndexRebuilt)
}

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
	if err := exec(`lock table public.search_upkeep_switched in exclusive mode`); err != nil {
		return err
	}
	if err := requireUpkeepActivated(bounded, tx); err != nil {
		return err
	}
	if columns := slices.DeleteFunc(slices.Clone(owed), func(o retiredUpkeepObject) bool { return o.kind != retiredUpkeepColumn }); len(columns) != 0 {
		if err := exec("lock table public." + columns[0].relation + " in access exclusive mode"); err != nil {
			return err
		}
		if err := requireColumnsUnindexed(bounded, tx, columns); err != nil {
			return err
		}
	}
	for _, object := range owed {
		if err := exec(object.drop()); err != nil {
			return err
		}
	}
	for _, step := range keyFillStepsOver(retiredUpkeepTables(owed)) {
		if err := exec(endKeyFillStep(step)); err != nil {
			return fmt.Errorf("end the key fill of %s: %w", step, err)
		}
	}
	s.beforeRetirementCommit(bounded, owed[len(owed)-1].qualified())
	return tx.Commit(bounded)
}

var errUpkeepIndexRebuilt = errors.New("an index of the older search upkeep was built again, which the next try drops")

const columnIndexesSQL = `select coalesce(array_agg(distinct 'public.' || i.relname), '{}')
	from pg_catalog.pg_depend d
	join pg_catalog.pg_class i on i.oid = d.objid and i.relkind = 'i'
	join pg_catalog.pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
	where d.classid = 'pg_catalog.pg_class'::regclass and d.refclassid = 'pg_catalog.pg_class'::regclass
	  and d.refobjid = to_regclass('public.' || $1::text) and a.attname = any($2::text[])`

func requireColumnsUnindexed(ctx context.Context, tx pgx.Tx, columns []retiredUpkeepObject) error {
	names := make([]string, len(columns))
	for i, column := range columns {
		names[i] = column.name
	}
	var indexes []string
	if err := tx.QueryRow(ctx, columnIndexesSQL, columns[0].relation, names).Scan(&indexes); err != nil {
		return fmt.Errorf("read the indexes of the columns that go: %w", err)
	}
	if len(indexes) == 0 {
		return nil
	}
	own := retiredUpkeepIndexes()
	others := slices.DeleteFunc(slices.Clone(indexes), func(name string) bool {
		return slices.ContainsFunc(own, func(index retiredIndex) bool { return index.qualified(index.name) == name })
	})
	if len(others) != 0 {
		return fmt.Errorf("%w: %s", ErrUpkeepColumnIndexed, strings.Join(others, ", "))
	}
	return fmt.Errorf("%w: %s", errUpkeepIndexRebuilt, strings.Join(indexes, ", "))
}

const upkeepRetiredLine = "dispatch: dropped a part of the older search upkeep"
