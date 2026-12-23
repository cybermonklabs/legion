package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/poolguard"
)

// keyFill is one table's key fill: the pass that keys the rows stored before the table's key
// migration (`*_rls_key_<table>.up.sql`), whose trigger keys every row written after it.
//
// Fill is one statement that keys the next batch past the cursor from the same parent read the
// table's key trigger makes. It takes $1, the cursor as a JSON array of the keyset's columns (SQL
// null before the first batch), and $2, the batch size; walks the next $2 rows past the cursor by
// the table's primary key, never by offset; updates only stored keys that need filling or repair;
// and answers one row: how many rows it keyed, the last row it took as the next cursor (null where
// it took none, which is the fill done), and notes, each a row it took and could not key.
//
// Census is one statement that counts the rows the census reports for the table (KeyCensus): those
// whose key and owner are both null, or whose key is not its parent's where the table names one
// parent. It is empty for a table whose rows may rightly hold no key, which the census reads for
// its fill's done_at alone.
type keyFill struct {
	Table  string
	Batch  int
	Fill   string
	Census string
	// Lock, if set, takes the child-table lock before the parent-read snapshot of Fill.
	Lock string
}

// keyFillBatch is the batch every fill of slice 2k's tables starts at: its tables are narrow, and
// each row of a batch is keyed from its parent's primary key.
const keyFillBatch = 2000

// keyFillFloor is the smallest batch a fill halves to after a batch that ran out of time.
const keyFillFloor = 100

// keyFillPause is how long a fill waits before it tries a batch that ran out of time again.
const keyFillPause = time.Second

// keyFillProgressEvery is how often a running fill logs where it has got to.
const keyFillProgressEvery = time.Minute

// keyFillSettings are each batch's own. A writer of a row the batch holds waits at most one batch;
// a batch that waits past lock_timeout for a lock or runs past statement_timeout is tried again at
// half its size; and each fill statement is planned for the values it is given, so the first
// batch's null cursor folds away and a later batch reads the primary key's index from its cursor
// on, which a generic plan could not do for both.
const keyFillSettings = `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_custom_plan`

// ErrKeyFillsGone is key_fills not being there to read. A database without it is one somebody
// repaired by hand or restored from a dump taken before 20261217062940, which waiting does not
// mend, so the loop that runs FillKeys (api.RunKeyFill) stops on it.
var ErrKeyFillsGone = errors.New("the key fills have no key_fills table to record their places in")

// keyFills is every table a key fill keys, in the order FillKeys fills them. A later key slice
// registers each of its tables here, and the tests over keyFills (TestTheKeyFillFillsEveryStoredRow,
// TestAnUnfilledRowTakesTheOldWritersUpdates, TestTheKeyFillChangesNothingElse) take it in with
// them. A keyset column whose type is not text is written `name::type`, the type its cursor's text
// is read back as.
var keyFills = []keyFill{
	keyedFromIssue("check_results", []string{"id::uuid"}, "issue_key", "check_issue_key"),
	{
		Table: "check_result_retractions",
		Batch: keyFillBatch,
		Fill: keysetFill("check_result_retractions", []string{"result_id::uuid"}, nil,
			`project_key = i.project_key, target_project_key = j.project_key`,
			`join public.check_results r on r.id = b.result_id
			join public.issues i on i.key = r.issue_key
			join public.issues j on j.key = r.check_issue_key`,
			`t.project_key is null and t.target_project_key is null`),
		Census: `select count(*) from public.check_result_retractions t
			left join public.check_results r on r.id = t.result_id
			left join public.issues i on i.key = r.issue_key
			left join public.issues j on j.key = r.check_issue_key
			where t.project_key is null or t.target_project_key is null
				or t.project_key is distinct from i.project_key or t.target_project_key is distinct from j.project_key`,
	},
	keyedFromIssue("check_state_serials", []string{"issue_key"}, "issue_key", ""),
	keyedFromIssue("check_state_sets", []string{"issue_key", "repo", "head_sha"}, "issue_key", ""),
	keyedFromIssue("check_states", []string{"issue_key", "repo", "head_sha", "check_block_id"}, "issue_key", ""),
	keyedFromIssue("design_gate_changes", []string{"id::bigint"}, "issue", ""),
	keyedFromIssue("design_gate_publications", []string{"issue"}, "issue", ""),
	keyedFromIssue("design_gates", []string{"issue", "step"}, "issue", ""),
	keyedFromIssue("embedding_issue_sources", []string{"key"}, "key", ""),
	keyedFromIssue("handoffs", []string{"id::uuid"}, "issue_key", ""),
	keyedFromIssue("issue_components", []string{"issue_key"}, "issue_key", ""),
	keyedFromIssue("issue_external_links", []string{"issue_key", "url"}, "issue_key", ""),
	keyedFromIssue("issue_links", []string{"issue_key", "kind", "target_key"}, "issue_key", "target_key"),
	keyedFromIssue("issue_resolved", []string{"issue_key"}, "issue_key", ""),
	keyedFromIssue("issue_role_holders", []string{"issue_key", "role"}, "issue_key", ""),
	keyedFromIssue("issue_role_session_holders", []string{"issue_key", "session"}, "issue_key", ""),
	keyedFromIssue("issue_sessions", []string{"issue_key", "session_id"}, "issue_key", ""),
	keyedFromIssue("issue_task_progress_rules", []string{"issue_key"}, "issue_key", ""),
	stackLendingKeyFill(),
	keyedFromIssue("search_coverage_issues", []string{"key"}, "key", ""),
	keyedFromIssue("search_text_versions_spec", []string{"id", "event_seq::integer"}, "id", ""),
	keyedFromIssue("user_issue_state", []string{"login", "issue_key"}, "issue_key", ""),
	{
		Table: "write_suggestions",
		Batch: keyFillBatch,
		Fill: keysetFill("write_suggestions", []string{"id::uuid"},
			[]string{"source_issue_key", "source_artifact_id", "source_ask_id", "suggested_kind", "suggested_id"},
			`project_key = keys.project_key, target_project_key = keys.target_project_key`,
			`cross join lateral (select public.dispatch_project_of_suggestion_source(
					b.source_issue_key, b.source_artifact_id, b.source_ask_id) as project_key,
				public.dispatch_project_of_item(b.suggested_kind, b.suggested_id) as target_project_key) keys`,
			`t.project_key is null and t.target_project_key is null
				and (keys.project_key is not null or keys.target_project_key is not null)`),
		Census: `select count(*) from public.write_suggestions t
			where t.project_key is null
				or t.project_key is distinct from public.dispatch_project_of_suggestion_source(
					t.source_issue_key, t.source_artifact_id, t.source_ask_id)
				or t.target_project_key is distinct from public.dispatch_project_of_item(t.suggested_kind, t.suggested_id)`,
	},
	{
		Table: "word_questions",
		Batch: keyFillBatch,
		Fill: keysetFill("word_questions", []string{"id::bigint"}, []string{"person"},
			`owner = case when b.person is null then 'deployment' else 'person:' || b.person end,
			parties = case when b.person is null then '{}'::text[] else array['person:' || b.person] end`,
			``,
			`t.project is null and t.owner is null`),
		Census: `select count(*) from public.word_questions t
			where t.project is null
				and t.owner is distinct from case when t.person is null then 'deployment' else 'person:' || t.person end`,
	},
	{
		Table: "agent_sessions",
		Batch: keyFillBatch,
		Fill:  agentSessionsFill,
	},
}

// agentSessionsFill places each session the proven project records place in exactly one
// project: a project daemon's published sessions (project_controllers.session and
// published_session, which only the daemon's own proven token writes) and the role holders its
// proven token recorded (issue_role_holders with daemon_proven), through their issue's project. Its
// keyset is the session id over those records, not over agent_sessions, whose row a session's
// first proven request writes. A session they place in exactly one project takes it where its row
// holds no project yet, as recordSessionProject sets one once; a session they place in two or more
// keeps none and is named in the batch's notes. Census is empty for this table: a session of no
// project has a row with a null project_key, or none.
const agentSessionsFill = `
	with placed as (
		select c.session as session_id, c.project_key from public.project_controllers c where c.session is not null
		union all
		select c.published_session, c.project_key from public.project_controllers c where c.published_session is not null
		union all
		select h.session, i.project_key from public.issue_role_holders h join public.issues i on i.key = h.issue_key
		where h.daemon_proven
	), batch as materialized (
		select p.session_id as id, array_agg(distinct p.project_key order by p.project_key) as projects
		from placed p
		where $1::jsonb is null or p.session_id > $1::jsonb ->> 0
		group by p.session_id
		order by p.session_id
		limit $2
	), placed_rows as (
		insert into public.agent_sessions as a (id, project_key)
		select b.id, b.projects[1] from batch b where cardinality(b.projects) = 1
		on conflict (id) do update set project_key = excluded.project_key where a.project_key is null
		returning 1
	)
	select (select count(*) from placed_rows),
		(select jsonb_build_array(b.id)::text from batch b order by b.id desc limit 1),
		coalesce((select array_agg('session ' || b.id || ' is placed in ' || array_to_string(b.projects, ', ') order by b.id)
			from batch b where cardinality(b.projects) > 1), '{}'::text[])`

// keyedFromIssue is the fill and the census of a table whose project_key is the project of the
// issue its issueColumn names, and, where targetColumn is not empty, whose target_project_key is
// that of the issue targetColumn names: the parent read dispatch_keys_from_issue makes. keyset is
// the table's primary key as keyFills writes it.
//
// This census counts a missing issue as a fault even when its stored project key is null.
// It is for tables whose cutover expects a live issue. The stack-lending fill below has a
// different contract: the old pass may legitimately leave a row naming a missing issue.
func keyedFromIssue(table string, keyset []string, issueColumn, targetColumn string) keyFill {
	set := `project_key = i.project_key`
	join := `join public.issues i on i.key = b.` + issueColumn
	unfilled := `t.project_key is null`
	census := `select count(*) from public.` + table + ` t
			left join public.issues i on i.key = t.` + issueColumn + `
			where i.key is null or t.project_key is distinct from i.project_key`
	carried := []string{issueColumn}
	if targetColumn != "" {
		set += `, target_project_key = j.project_key`
		join += ` join public.issues j on j.key = b.` + targetColumn
		unfilled += ` and t.target_project_key is null`
		census = `select count(*) from public.` + table + ` t
			left join public.issues i on i.key = t.` + issueColumn + `
			left join public.issues j on j.key = t.` + targetColumn + `
			where i.key is null or j.key is null
				or t.project_key is distinct from i.project_key or t.target_project_key is distinct from j.project_key`
		carried = append(carried, targetColumn)
	}
	return keyFill{
		Table:  table,
		Batch:  keyFillBatch,
		Fill:   keysetFill(table, keyset, carried, set, join, unfilled),
		Census: census,
	}
}

func stackLendingKeyFill() keyFill {
	// Each side is independent. A missing issue's expected key is null; a live issue's
	// expected key is not. Both the repair and census compare those expected values.
	const wrong = `(t.project_key is distinct from i.project_key
		or t.target_project_key is distinct from j.project_key)`
	return keyFill{
		Table: "merge_window_stack_lending",
		Batch: keyFillBatch,
		Fill: keysetFill("merge_window_stack_lending", []string{"repo", "lower_pr::integer", "lender_pr::integer"},
			[]string{"lower_issue", "lender_issue"},
			`project_key = i.project_key, target_project_key = j.project_key`,
			`left join public.issues i on i.key = b.lower_issue
			left join public.issues j on j.key = b.lender_issue`,
			// The pass may replace a row at the same primary key with different issues.
			`t.lower_issue = b.lower_issue and t.lender_issue = b.lender_issue and `+wrong),
		Census: `select count(*) from public.merge_window_stack_lending t
			left join public.issues i on i.key = t.lower_issue
			left join public.issues j on j.key = t.lender_issue
			where ` + wrong,
		// The issue lifecycle trigger takes a conflicting lock before modifying any issue
		// row. Take ours in a separate statement so a wait cannot leave Fill's snapshot old.
		Lock: `lock table public.merge_window_stack_lending in row exclusive mode`,
	}
}

// keysetFill is a Fill over table. Its batch is the next $2 rows past the cursor $1 by keyset,
// carrying the keyset's columns and those of carried (each once) as b.<column>; join reads the
// parent from them; and set keys each row of the batch that unfilled holds, naming the table's row
// as t. It answers no notes.
func keysetFill(table string, keyset, carried []string, set, join, unfilled string) string {
	columns := keysetColumns(keyset)
	keyList := make([]string, len(columns))
	bounds := make([]string, len(columns))
	matches := make([]string, len(columns))
	last := make([]string, len(columns))
	descending := make([]string, len(columns))
	for index, column := range columns {
		bound := fmt.Sprintf(`$1::jsonb ->> %d`, index)
		if _, kind, typed := strings.Cut(keyset[index], "::"); typed {
			bound = fmt.Sprintf(`(%s)::%s`, bound, kind)
		}
		keyList[index] = `t.` + column
		bounds[index] = bound
		matches[index] = `t.` + column + ` = b.` + column
		last[index] = `b.` + column
		descending[index] = `b.` + column + ` desc`
	}
	selected := slices.Clone(keyList)
	for _, column := range carried {
		if !slices.Contains(columns, column) && !slices.Contains(selected, `t.`+column) {
			selected = append(selected, `t.`+column)
		}
	}
	return `
	with batch as materialized (
		select ` + strings.Join(selected, ", ") + `
		from public.` + table + ` t
		where $1::jsonb is null or (` + strings.Join(keyList, ", ") + `) > (` + strings.Join(bounds, ", ") + `)
		order by ` + strings.Join(keyList, ", ") + `
		limit $2
	), keyed as (
		update public.` + table + ` t set ` + set + `
		from batch b ` + join + `
		where ` + strings.Join(matches, " and ") + ` and ` + unfilled + `
		returning 1
	)
	select (select count(*) from keyed),
		(select jsonb_build_array(` + strings.Join(last, ", ") + `)::text from batch b order by ` + strings.Join(descending, ", ") + ` limit 1),
		'{}'::text[]`
}

// keysetColumns is keyset's column names, each without its `::type`.
func keysetColumns(keyset []string) []string {
	columns := make([]string, len(keyset))
	for index, column := range keyset {
		columns[index], _, _ = strings.Cut(column, "::")
	}
	return columns
}

// KeyFillTables is every table a key fill keys, in the order FillKeys fills them.
func KeyFillTables() []string {
	tables := make([]string, len(keyFills))
	for index, fill := range keyFills {
		tables[index] = fill.Table
	}
	return tables
}

// FillKeys keys the rows each registered table stored before its key migration, table by table in
// the order of keyFills, and returns once every fill reads done in key_fills, or with the first
// error. The boot runs it in the background under the lease key-fill (api.RunKeyFill), which tries
// again every five minutes until KeyFillsDone; a fill already done costs one read of its row and
// logs nothing.
//
// It first records a row in key_fills for each registered table that has none, so a table a later
// release registers starts from the beginning. Each batch is its own transaction (keyFill.batch); a
// batch that runs out of time is tried again at half its size after keyFillPause, down to
// keyFillFloor rows, and one that runs out of time at that size ends the pass with its error. Each
// fill this pass runs logs `dispatch: key fill <table>: <rows> rows, cursor <cursor>` every
// keyFillProgressEvery and `dispatch: key fill <table> done: <rows> rows in <duration>` when it
// finishes, the rows being what every process's batches keyed.
func FillKeys(ctx context.Context, db *Store, log *slog.Logger) error {
	if _, err := db.Pool.Exec(ctx, `insert into key_fills (table_name) select unnest($1::text[]) on conflict (table_name) do nothing`,
		KeyFillTables()); err != nil {
		return fmt.Errorf("record the key fills: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	for _, fill := range keyFills {
		if err := fill.run(ctx, db, log); err != nil {
			return err
		}
	}
	return nil
}

// keyFillBatchState is what one batch found: more rows past its cursor, the end of the table, or
// a fill another batch had already finished.
type keyFillBatchState int

const (
	keyFillMore keyFillBatchState = iota
	keyFillFinished
	keyFillAlreadyDone
)

// run makes one table's fill, from the cursor key_fills holds to the end of the table.
func (f keyFill) run(ctx context.Context, db *Store, log *slog.Logger) error {
	started := time.Now()
	said := started
	size := f.Batch
	for {
		filled, cursor, state, err := f.batch(ctx, db, size, log)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !keyFillTimedOut(err) || size <= keyFillFloor {
				return err
			}
			size = max(size/2, keyFillFloor)
			log.Warn(fmt.Sprintf("dispatch: key fill %s: a batch ran out of time; trying again at %d rows", f.Table, size),
				"table", f.Table, "batch", size, "error", err)
			if err := clock.Real().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
			continue
		}
		switch state {
		case keyFillAlreadyDone:
			return nil
		case keyFillFinished:
			took := time.Since(started)
			log.Info(fmt.Sprintf("dispatch: key fill %s done: %d rows in %s", f.Table, filled, took.Round(time.Millisecond)),
				"table", f.Table, "rows", filled, "duration", took)
			return nil
		}
		if now := time.Now(); now.Sub(said) >= keyFillProgressEvery {
			said = now
			log.Info(fmt.Sprintf("dispatch: key fill %s: %d rows, cursor %s", f.Table, filled, cursor),
				"table", f.Table, "rows", filled, "cursor", cursor)
		}
	}
}

// batch runs one batch of size rows in a transaction of its own and commits it, answering the rows
// the table's fill has keyed so far, the cursor it moved to, and what it found. It reads the
// table's key_fills row for update, so a second process's batch waits for this one's commit and
// then starts from the cursor it moved.
func (f keyFill) batch(ctx context.Context, db *Store, size int, log *slog.Logger) (int64, string, keyFillBatchState, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, "", keyFillMore, fmt.Errorf("begin a key fill batch of %s: %w", f.Table, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, keyFillSettings); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("set a key fill batch of %s: %w", f.Table, err)
	}
	var cursor string
	var filled int64
	var doneAt *time.Time
	if err := tx.QueryRow(ctx, `select cursor, filled, done_at from key_fills where table_name = $1 for update`, f.Table).
		Scan(&cursor, &filled, &doneAt); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("take the key fill cursor of %s: %w", f.Table, progressRowGone(ErrKeyFillsGone, err))
	}
	if doneAt != nil {
		if err := tx.Commit(ctx); err != nil {
			return 0, "", keyFillMore, fmt.Errorf("commit a finished key fill of %s: %w", f.Table, err)
		}
		return filled, cursor, keyFillAlreadyDone, nil
	}
	if f.Lock != "" {
		if _, err := tx.Exec(ctx, f.Lock); err != nil {
			return 0, "", keyFillMore, fmt.Errorf("lock the table for a key fill batch of %s: %w", f.Table, err)
		}
	}
	var from any
	if cursor != "" {
		from = cursor
	}
	var keyed int64
	var next *string
	var notes []string
	if err := tx.QueryRow(ctx, f.Fill, from, size).Scan(&keyed, &next, &notes); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("key a batch of %s: %w", f.Table, err)
	}
	if err := tx.QueryRow(ctx, `
		update key_fills set cursor = coalesce($2, cursor), filled = filled + $3,
			done_at = case when $2::text is null then now() end
		where table_name = $1
		returning cursor, filled`, f.Table, next, keyed).Scan(&cursor, &filled); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("move the key fill cursor of %s: %w", f.Table, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("commit a key fill batch of %s: %w", f.Table, err)
	}
	for _, note := range notes {
		log.Warn(fmt.Sprintf("dispatch: key fill %s: %s, so the fill keys it to none", f.Table, note), "table", f.Table)
	}
	if next == nil {
		return filled, cursor, keyFillFinished, nil
	}
	return filled, cursor, keyFillMore, nil
}

// keyFillTimedOut says whether err is a batch that ran out of time: a statement past its
// statement_timeout (57014) or a lock wait past its lock_timeout (55P03).
func keyFillTimedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "55P03")
}

// KeyFillsDone answers whether every registered fill reads done in key_fills. It reads the rows of
// the registered tables and takes no lock.
func (s *Store) KeyFillsDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, `select count(*) = cardinality($1::text[]) from key_fills where table_name = any($1) and done_at is not null`,
		KeyFillTables()).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the key fills are done: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	return done, nil
}

// KeyCensusRow is one registered table as KeyCensus reads it: Rows, the rows whose key and owner
// are both null or whose key is not its parent's, where Checked says the table has such a check;
// and DoneAt, when its fill finished, nil while it has not.
type KeyCensusRow struct {
	Table   string
	Checked bool
	Rows    int64
	DoneAt  *time.Time
}

// KeyCensus reads, for each table of keyFills, the rows its census counts and its fill's done_at.
// It reads as whichever role q's connection signs in as; `envoy-dispatch key-census` runs it as the
// server's login, which owns every table, so no policy filters what it counts.
func KeyCensus(ctx context.Context, q Queryer) ([]KeyCensusRow, error) {
	rows, err := q.Query(ctx, `select table_name, done_at from key_fills where done_at is not null`)
	if err != nil {
		return nil, fmt.Errorf("read the key fills: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	finished := map[string]time.Time{}
	var table string
	var doneAt time.Time
	if _, err := pgx.ForEachRow(rows, []any{&table, &doneAt}, func() error {
		finished[table] = doneAt
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the key fills: %w", err)
	}
	census := make([]KeyCensusRow, 0, len(keyFills))
	for _, fill := range keyFills {
		row := KeyCensusRow{Table: fill.Table, Checked: fill.Census != ""}
		if doneAt, ok := finished[fill.Table]; ok {
			row.DoneAt = &doneAt
		}
		if row.Checked {
			if err := q.QueryRow(ctx, fill.Census).Scan(&row.Rows); err != nil {
				return nil, fmt.Errorf("count the unkeyed rows of %s: %w", fill.Table, err)
			}
		}
		census = append(census, row)
	}
	return census, nil
}

// TableRowCounts answers the row count of each of tables, read in schema public. A name no table
// of schema public holds is an error that names it.
func TableRowCounts(ctx context.Context, q Queryer, tables []string) (map[string]int64, error) {
	counts := make(map[string]int64, len(tables))
	for _, table := range tables {
		var count int64
		if err := q.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&count); err != nil {
			return nil, fmt.Errorf("count the rows of %s: %w", table, err)
		}
		counts[table] = count
	}
	return counts, nil
}
