package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// ErrKeyFillStrayed is a transaction of the key fill that changed more than the keys it fills, or that could do so unseen.
// It is rolled back, and the fill stays paused until its stop is cleared (Store.ClearKeyFillStop).
//
// keyFillGuard.begin takes the batch's turn where it has one, and reads the counts of written rows before the batch. It
// then locks the table and the tables that take keys from it in ROW EXCLUSIVE, so no trigger can be added to them until the
// transaction ends. A save takes the same mode, so it never waits for this lock; a migration that changes one of these
// tables waits until the batch ends. It then reads the triggers that run before an update of the keys, since only those can
// change another column of the same row, and takes only its own and the ones with a reason in the class list
// (JudgedTriggers).
//
// keyFillGuard.end runs every deferred trigger and compares PostgreSQL's counts of written rows with its own: its table has
// as many as the batch gave keys, each table that takes keys has as many as the propagations report
// (dispatch.keys_passed_<table>), and every other table has none, but for one update of key_fills, in a batch that feeds
// agent_sessions the writes of session_tuple_marks, and, in a step that can write embeddings, itself or by passing keys
// on, the rows it adds to embeddings_write_counts (refuses). PostgreSQL keeps what a session's earlier transactions wrote
// in these counts until the session reports it, so the check compares two readings of one transaction. A running server
// installs triggers on embeddings that count each write in embeddings_write_counts. No migration makes those triggers, so
// the guard names them (serverTriggers). A NOTIFY and a step of a sequence are not counted. A trigger that logs each
// changed column of its table therefore has to leave the keys out before the table gets them, as those of delivery_runs
// and delivery_run_jobs do not do yet.
var ErrKeyFillStrayed = errors.New("the key fill would change more than keys")

type countedRows struct{ Inserted, Updated, Deleted, Passed, Strayed int64 }

func (rows countedRows) since(before countedRows) countedRows {
	return countedRows{
		rows.Inserted - before.Inserted, rows.Updated - before.Updated, rows.Deleted - before.Deleted,
		rows.Passed - before.Passed, rows.Strayed - before.Strayed,
	}
}

const countRowsOfSession = `
	select current_setting('track_counts')::boolean, coalesce(jsonb_object_agg(held.name, jsonb_build_object(
		'Inserted', held.inserted, 'Updated', held.updated, 'Deleted', held.deleted, 'Passed', held.passed, 'Strayed', held.strayed)), '{}')
	from (
		select root.relname as name, sum(pg_stat_get_xact_tuples_inserted(c.oid)) as inserted,
			sum(pg_stat_get_xact_tuples_updated(c.oid)) as updated, sum(pg_stat_get_xact_tuples_deleted(c.oid)) as deleted,
			coalesce(nullif(current_setting('` + keysPassed + `' || root.relname, true), ''), '0')::bigint as passed,
			coalesce(nullif(current_setting('` + keysStrayed + `' || root.relname, true), ''), '0')::bigint as strayed
		from pg_class c join pg_class root on root.oid = coalesce(pg_partition_root(c.oid), c.oid)
		where c.relkind = 'r' and c.relnamespace = 'public'::regnamespace
		group by root.relname
	) held
	where held.inserted + held.updated + held.deleted + held.passed + held.strayed > 0`

const triggersBeforeKeys = `
	select distinct root.relname::text, t.tgname::text, p.proname::text
	from pg_trigger t
	join pg_class c on c.oid = t.tgrelid
	join pg_class root on root.oid = coalesce(pg_partition_root(c.oid), c.oid)
	join pg_proc p on p.oid = t.tgfoid
	where not t.tgisinternal and t.tgtype & 19 = 19 and t.tgenabled in ('O', 'A')
		and root.relnamespace = 'public'::regnamespace and $1::jsonb ? root.relname
		and (t.tgattr = '' or exists (
			select from pg_attribute a
			where a.attrelid = t.tgrelid and a.attnum = any(t.tgattr) and $1::jsonb -> root.relname ? a.attname))
	order by 1, 2`

var keyTriggerFunctions = []string{"dispatch_stamp_search_opened_hit", "dispatch_stamp_search_record", "session_titles_writer_source"}

var serverTriggers = map[string]map[string]string{
	"embeddings": {
		"embeddings_write_counts_insert": "embeddings_write_counts",
		"embeddings_write_counts_update": "embeddings_write_counts",
		"embeddings_write_counts_delete": "embeddings_write_counts",
	},
}

type keyFillGuard struct {
	table, turn      string
	fed              map[string][]string
	judged           map[string]map[string]string
	lock             string
	settles          bool
	before           map[string]countedRows
	changed, strayed int64
	walked           walkedBlocks
}

func (l RowSecurityList) guardKeyFill(table string, compares bool, writes ...string) *keyFillGuard {
	guard := &keyFillGuard{table: table, fed: l.fedBy(table), judged: map[string]map[string]string{}}
	guard.fed[table] = slices.Concat(guard.fed[table], writes)
	for name := range guard.fed {
		if name != table || compares {
			guard.judged[name] = l[name].JudgedTriggers
		}
	}
	guard.lock = lockFedTables(guard.fed)
	return guard
}

func lockFedTables(fed map[string][]string) string {
	names := slices.Sorted(maps.Keys(fed))
	for index, name := range names {
		names[index] = pgx.Identifier{"public", name}.Sanitize()
	}
	return "lock table " + strings.Join(names, ", ") + " in row exclusive mode"
}

var settledClaimTables = slices.Concat(pullRequestClaimRoots, itemClaimTables, []string{"pull_request_item_claim_marks"})

func (guard *keyFillGuard) allowItemClaims(l RowSecurityList) {
	guard.settles = true
	for _, name := range itemClaimTables {
		for table, columns := range l.fedBy(name) {
			if _, found := guard.fed[table]; !found {
				guard.fed[table] = columns
			}
		}
	}
	for _, name := range itemClaimTables {
		delete(guard.fed, name)
	}
	for _, name := range pullRequestClaimRoots {
		guard.judged[name] = l[name].JudgedTriggers
	}
	guard.lock = lockFedTables(guard.fed)
}

var sessionPlacesGuard = sync.OnceValue(func() keyFillGuard { return *RowSecurityClasses.guardKeyFill("agent_sessions", false) })

func (l RowSecurityList) fedBy(table string) map[string][]string {
	var installed []string
	for name, entry := range l {
		if entry.installed() {
			installed = append(installed, name)
		}
	}
	fed := map[string][]string{table: l.protectionColumns(table)}
	if table == "search_records" {
		fed["search_opened_hits"] = l.protectionColumns("search_opened_hits")
	}
	for waiting := []string{table}; len(waiting) != 0; waiting = waiting[1:] {
		parent := waiting[0]
		if !l[parent].passesKeys() {
			continue
		}
		for _, step := range l.propagationSteps(parent, installed) {
			if _, found := fed[step.table]; !found && (step.above || l[parent].FixedKeys == "") {
				fed[step.table] = l.protectionColumns(step.table)
				waiting = append(waiting, step.table)
			}
		}
	}
	return fed
}

func (l RowSecurityList) comparedRow(name string) (aliases, strayed string) {
	if len(l[name].JudgedTriggers) == 0 {
		return "", "false"
	}
	others := " - '{" + strings.Join(l.protectionColumns(name), ",") + "}'::text[]"
	return "with (old as row_before, new as row_after) ", "to_jsonb(row_before)" + others + " is distinct from to_jsonb(row_after)" + others
}

func (guard *keyFillGuard) count(ctx context.Context, tx pgx.Tx) (map[string]countedRows, error) {
	var counted bool
	var rows map[string]countedRows
	if err := tx.QueryRow(ctx, countRowsOfSession).Scan(&counted, &rows); err != nil {
		return nil, fmt.Errorf("count the rows that a transaction of the key fill writes: %w", err)
	}
	if !counted {
		return nil, fmt.Errorf("%w: track_counts is off, so PostgreSQL does not count what a batch of %s writes", ErrKeyFillStrayed, guard.table)
	}
	return rows, nil
}

func (guard *keyFillGuard) begin(ctx context.Context, tx pgx.Tx) (err error) {
	if guard == nil {
		return nil
	}
	guard.changed, guard.strayed, guard.walked = 0, 0, walkedBlocks{}
	if guard.turn != "" {
		if err := takeBatchTurn(ctx, tx, guard.turn); err != nil {
			return err
		}
	}
	if guard.before, err = guard.count(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, guard.lock); err != nil {
		return fmt.Errorf("lock %s and the tables that take keys from it: %w", guard.table, err)
	}
	rows, err := tx.Query(ctx, triggersBeforeKeys, guard.fed)
	if err != nil {
		return fmt.Errorf("read the triggers that a key fill runs: %w", err)
	}
	var unknown []string
	var table, trigger, function string
	if _, err := pgx.ForEachRow(rows, []any{&table, &trigger, &function}, func() error {
		if function != table+"_row_security_stamp" && function != table+"_"+directStamp+"_row_security_stamp" && !slices.Contains(keyTriggerFunctions, function) && guard.judged[table][trigger] == "" {
			unknown = append(unknown, trigger+" of "+table)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the triggers that a key fill runs: %w", err)
	}
	if len(unknown) != 0 {
		return fmt.Errorf("%w: with the keys of %s it would run a trigger that can change another column and that nobody has judged (JudgedTriggers; a WHEN is not read): %s",
			ErrKeyFillStrayed, guard.table, strings.Join(unknown, ", "))
	}
	return nil
}

func (guard *keyFillGuard) end(ctx context.Context, tx pgx.Tx) error {
	if guard == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
		return err
	}
	after, err := guard.count(ctx, tx)
	if err != nil {
		return err
	}
	own := after[guard.table]
	own.Strayed += guard.strayed
	after[guard.table] = own
	var strayed []string
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if reason := guard.refuses(name, after[name].since(guard.before[name])); reason != "" {
			strayed = append(strayed, reason)
		}
	}
	if len(strayed) != 0 {
		return fmt.Errorf("%w: with the keys of %s it would also change %s", ErrKeyFillStrayed, guard.table, strings.Join(strayed, "; "))
	}
	if guard.turn != "" {
		return endBatchTurn(ctx, tx, guard.turn, guard.walked)
	}
	return nil
}

func (guard *keyFillGuard) refuses(name string, rows countedRows) string {
	if guard.settles && slices.Contains(settledClaimTables, name) {
		return ""
	}
	_, fed := guard.fed[name]
	written, given := rows.Updated, rows.Passed
	for table, triggers := range serverTriggers {
		if _, writes := guard.fed[table]; writes && slices.Contains(slices.Collect(maps.Values(triggers)), name) {
			rows.Inserted = 0
		}
	}
	switch name {
	case "key_fills":
		if rows.Updated <= 1 {
			written = 0
		}
	case "session_tuple_marks":
		if _, sessions := guard.fed["agent_sessions"]; sessions {
			rows.Inserted, written = 0, 0
		}
	case guard.table:
		given += guard.changed
		if name == "agent_sessions" {
			rows.Inserted, written = 0, rows.Inserted+rows.Updated
		}
	}
	switch {
	case rows.Inserted != 0 || rows.Deleted != 0 || written != given || given != 0 && !fed:
		return fmt.Sprintf("%s (%d rows inserted, %d updated, %d deleted, where the fill itself gave %d their keys)", name, rows.Inserted, written, rows.Deleted, given)
	case rows.Strayed != 0:
		return fmt.Sprintf("%s (another column of at least %d rows)", name, rows.Strayed)
	}
	return ""
}

const keyFillFaultTries = 3

func (fill keyFill) faulted(err error) string {
	state := ReadSQLState(err)
	fault := state.PgError()
	if fault == nil || errors.Is(err, ErrKeyFillsGone) || state.Is(pgerrcode.IdleInTransactionSessionTimeout, TransactionTimeout) || state.TransactionRollback() || state.ObjectNotInPrerequisiteState() ||
		state.ConnectionException() || state.InsufficientResources() || state.OperatorIntervention() || state.SystemError() {
		return ""
	}
	reason := "the key fill cannot run its step " + cmp.Or(fill.progress, fill.table) + ": SQLSTATE " + fault.Code
	if state.SyntaxErrorOrAccessRuleViolation() {
		return reason + ": " + fault.Message
	}
	if fault.ConstraintName != "" {
		reason += ", the constraint " + fault.ConstraintName + " of " + fault.TableName
	}
	return reason
}

func (s *Store) stopKeyFill(ctx context.Context, reason string) error {
	if _, err := s.Pool.Exec(context.WithoutCancel(ctx), `
		update key_fill_control set paused = true, stopped_because = $1 where stopped_because is null`, reason); err != nil {
		return fmt.Errorf("pause the key fill that stopped itself: %w", err)
	}
	return nil
}

// ClearKeyFillStop clears the stop that the key fill wrote when it refused one of its own transactions or could not run a
// step, and keeps what was repaired in key_fill_control.last_repair. The fill stays paused. A stop that is not the one that
// stands is refused, so nobody clears one that they have not seen.
//
// keyFill.faulted answers the reason with which a step whose statement fails at keyFillFaultTries tries stops the fill: the
// step and its SQLSTATE. It answers none where the error can pass: a lock, a deadlock, a limit of time, memory or disk, a
// server that stops, or a broken connection. Such an error leaves the step for the next round, five minutes later. The
// reason has the server's message only for an error about names in the schema (class 42), because another message can quote
// the words of a row; the log has the whole error.
func (s *Store) ClearKeyFillStop(ctx context.Context, stop, repair string) error {
	cleared, err := s.Pool.Exec(ctx, `
		update key_fill_control set stopped_because = null, last_repair = $1::text || E'\nRepaired: ' || $2::text where stopped_because = $1::text`, stop, repair)
	if err != nil {
		return fmt.Errorf("clear the key fill's stop: %w", err)
	}
	if cleared.RowsAffected() != 0 {
		return nil
	}
	var stands string
	if err := s.Pool.QueryRow(ctx, `select coalesce(stopped_because, '') from key_fill_control`).Scan(&stands); err != nil {
		return fmt.Errorf("read the key fill's stop: %w", ProgressRowGone(ErrKeyFillsGone, err))
	}
	if stands == "" {
		return errors.New("the key fill has no stop")
	}
	return fmt.Errorf("the key fill has another stop: %s", stands)
}
