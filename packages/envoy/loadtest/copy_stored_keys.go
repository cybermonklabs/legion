package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copyStepFillKeys  = "key fill"
	copyStepKeyVacuum = "key vacuum"
)

// The values of -stored-keys, and of the copy record's stored_keys. A record without the field is of a
// copy whose rows have none.
const (
	copyStoredKeysCarry = "carry"
	copyStoredKeysEmpty = "empty"
)

func copyStoredKeys(ctx context.Context, pool *store.Pool, asked string) (string, error) {
	var filled bool
	if err := pool.QueryRow(ctx, "select to_regclass('public.key_fills') is not null").Scan(&filled); err != nil {
		return "", fmt.Errorf("read whether the schema's server fills stored keys: %w", err)
	}
	if !filled {
		return copyStoredKeysEmpty, nil
	}
	return cmp.Or(asked, copyStoredKeysEmpty), nil
}

func (r *copyRecord) carriesKeys() bool { return r != nil && r.StoredKeys == copyStoredKeysCarry }

// copyStampedTables are the tables whose own key triggers stay on while the multiply writes replicas of
// rows that hold keys. The first eight have no primary key, so their replicas come from a list of rows
// that was made before the fill. The rows of the others come from another step or from a trigger, which
// names no key.
var copyStampedTables = []string{
	"comment_list_marks", "comment_watermarks", "doc_ask_block_authors", "item_person_mentions", "question_document_revisions",
	"question_owner_revisions", "question_version_revisions", "session_owners",
	"artifact_version_counts", "doc_snapshots", "doc_updates", "document_search", "issue_resolved", "issues_never_appended",
	"search_coverage_issues", "search_items",
}

// storedKeyExpr writes a replica's value of a column of copyEmptyColumns. A replica stays in its source's
// projects and has its source's people, so only what can name a session changes.
func storedKeyExpr(column, value string) string {
	switch column {
	case "owner", "owner_key":
		return fmt.Sprintf("case when starts_with(%[1]s, 'session:') then 'session:' || loadtest_copy.ses(substr(%[1]s, 9), $1) else %[1]s end", value)
	case "writer_actor", "error_author":
		return fmt.Sprintf("loadtest_copy.actor(%s, $1)", value)
	}
	return value
}

// copyWriteCountTriggersSQL lists the triggers that count the writes of embeddings. A server installs them
// once it serves (store.InstallEmbeddingsWriteCountsTriggers) and no migration does, so a source can have none.
const copyWriteCountTriggersSQL = `select c.relname::text as table_name, t.tgname::text as name, t.tgenabled::text as enabled
	from pg_trigger t join pg_class c on c.oid = t.tgrelid
	where c.relnamespace = 'public'::regnamespace and c.relname = 'embeddings' and not t.tgisinternal
	  and t.tgname in ('embeddings_write_counts_insert', 'embeddings_write_counts_update', 'embeddings_write_counts_delete')`

// setWriteCountTriggers turns those triggers off for the fill of the stored keys, or on in the normal mode,
// in which a source has each (keyTriggersAmiss). The server's fill refuses a batch of its own that adds a
// row to another table (store.ErrKeyFillStrayed), as each of them does.
func setWriteCountTriggers(ctx context.Context, tx pgx.Tx, on bool) error {
	action, set := "disable", "D"
	if on {
		action, set = "enable", "O"
	}
	if err := eachPausedTrigger(ctx, tx, "("+copyWriteCountTriggersSQL+") t where enabled <> '"+set+"'", func(pausedTrigger) string { return action }); err != nil {
		return fmt.Errorf("%s the triggers that count the writes of embeddings: %w", action, err)
	}
	return nil
}

// openServerKeyFill ends the pause that the scrub left (emptyStoredKeys), once each step of the fill has
// ended. A server takes the keys for whole only where its own fill is not paused (store.KeyFillsDone), and
// the pause also holds its worker that repairs a session's keys. A try of the fill that was refused leaves
// its reason in stopped_because, which holds the pause and says nothing more once every step has ended.
func openServerKeyFill(ctx context.Context, pool *store.Pool) error {
	var has bool
	err := pool.QueryRow(ctx, `select to_regclass('public.key_fill_control') is not null`).Scan(&has)
	if err == nil && has {
		_, err = pool.Exec(ctx, `update key_fill_control set paused = false, stopped_because = null where exists (select from key_fills) and not exists (select from key_fills where done_at is null)`)
	}
	if err != nil {
		return fmt.Errorf("end the pause of the server's key fill: %w", err)
	}
	amiss, err := keyFillAmiss(ctx, pool, true)
	if err != nil {
		return err
	}
	if amiss != "" {
		return fmt.Errorf("the copy's rows do not all have their stored keys: %s", amiss)
	}
	return nil
}

// keyFillAmiss says how the server's own fill stands otherwise than the copy's stored keys need: ended and
// not paused where the copy carries them, and paused where it has none, so that no server begins a fill
// during a run.
func keyFillAmiss(ctx context.Context, pool *store.Pool, carries bool) (string, error) {
	var controlled, paused bool
	if err := pool.QueryRow(ctx, "select to_regclass('public.key_fill_control') is not null").Scan(&controlled); err != nil {
		return "", fmt.Errorf("read whether the server's key fill can be paused: %w", err)
	}
	if controlled {
		if err := pool.QueryRow(ctx, "select exists (select from key_fill_control where paused)").Scan(&paused); err != nil {
			return "", fmt.Errorf("read whether the server's key fill is paused: %w", err)
		}
	}
	if !carries {
		if controlled && !paused {
			return "its rows have no stored keys, and the server's own fill of them is not paused (key_fill_control)", nil
		}
		return "", nil
	}
	var steps int64
	var left []string
	if err := pool.QueryRow(ctx, "select count(*), coalesce(array_agg(table_name order by table_name) filter (where done_at is null), '{}') from key_fills").Scan(&steps, &left); err != nil {
		return "", fmt.Errorf("read which steps of the key fill have ended: %w", err)
	}
	switch {
	case steps == 0:
		return "the fill of its stored keys has no step (key_fills)", nil
	case len(left) > 0:
		return "the fill of its stored keys has not ended in " + strings.Join(left, ", "), nil
	case paused:
		return "the server's own fill of its stored keys is paused (key_fill_control), so no server takes them for whole", nil
	}
	return "", nil
}

// copyKeyFillStep is what one step of the key fill took. LogBytes is the write-ahead log of the whole
// server in that time. A step that a stop of the copy cut in two counts from the start that ended it.
type copyKeyFillStep struct {
	Step     string  `json:"step"`
	Rows     int64   `json:"rows"`
	Seconds  float64 `json:"seconds"`
	LogBytes int64   `json:"log_bytes"`
}

// copyKeyFillMarksSQL notes the time and the place in the write-ahead log at which each step of the fill
// ends. The steps run one after another, so a step's share is what lies between its mark and the mark
// before it. A mark without a step is a start of the fill.
const copyKeyFillMarksSQL = `
create schema if not exists loadtest_copy;
create table if not exists loadtest_copy.key_fill_marks (place bigint generated always as identity primary key, step text, at timestamptz not null, lsn pg_lsn not null);
create or replace function loadtest_copy.mark_key_fill() returns trigger language plpgsql as $f$
begin
	insert into loadtest_copy.key_fill_marks (step, at, lsn) values (new.table_name, clock_timestamp(), pg_current_wal_insert_lsn());
	return null;
end
$f$;
create or replace trigger loadtest_copy_key_fill_marks after insert or update of done_at on public.key_fills
	for each row when (new.done_at is not null) execute function loadtest_copy.mark_key_fill();
insert into loadtest_copy.key_fill_marks (step, at, lsn) values (null, clock_timestamp(), pg_current_wal_insert_lsn());`

const copyKeyFillStepsSQL = `select m.step, f.filled, sum(m.seconds)::float8, sum(m.bytes)::bigint
	from (select step, place, extract(epoch from at - lag(at) over passed) as seconds, lsn - lag(lsn) over passed as bytes
		from loadtest_copy.key_fill_marks window passed as (order by place)) m
	join public.key_fills f on f.table_name = m.step
	group by m.step, f.filled order by min(m.place)`

// fillStoredKeys gives the source's rows their keys, so that each replica takes them over with its row, and
// makes the source ready for the replicas.
func (mp *copyMultiplier) fillStoredKeys(ctx context.Context, logger *log.Logger) error {
	begun, err := mp.progress.done(ctx, copyStepKeyFill, "", 0)
	if err != nil {
		return err
	}
	if begun {
		err = mp.takeFilledKeys(ctx, logger)
	} else {
		err = mp.writeStoredKeys(ctx, logger, copyStepFillKeys)
	}
	if err != nil {
		return err
	}
	if mp.rec.Multiple > 1 {
		if err := mp.vacuumFilledTables(ctx, logger); err != nil {
			return err
		}
	}
	return mp.stampReplicas(ctx)
}

// writeStoredKeys has the server's own fill write the keys, which has one walker, and records its end as a step.
func (mp *copyMultiplier) writeStoredKeys(ctx context.Context, logger *log.Logger, step string) error {
	done, err := mp.progress.done(ctx, step, "", 0)
	if err != nil || done {
		return err
	}
	if err := setKeyTriggers(ctx, mp.db.Pool, true); err != nil {
		return err
	}
	if _, err := mp.db.Pool.Exec(ctx, copyKeyFillMarksSQL, pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("prepare to time the fill of the stored keys: %w", err)
	}
	if err := pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error { return setWriteCountTriggers(ctx, tx, false) }); err != nil {
		return err
	}
	began := time.Now()
	if err := mp.db.FillKeys(ctx, slog.New(slog.NewTextHandler(logger.Writer(), nil))); err != nil {
		return fmt.Errorf("fill the stored keys: %w", err)
	}
	if _, err := mp.runStep(ctx, step, "", 0, func(tx pgx.Tx) error { return mp.endKeyFill(ctx, tx) }); err != nil {
		return fmt.Errorf("end the fill of the stored keys: %w", err)
	}
	logger.Printf("%s: %d steps in %s; copy.json holds the rows, the time and the log of each", step, len(mp.rec.KeyFill), time.Since(began).Round(time.Millisecond))
	return nil
}

func (mp *copyMultiplier) endKeyFill(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, copyKeyFillStepsSQL)
	if err != nil {
		return err
	}
	steps, err := pgx.CollectRows(rows, pgx.RowToStructByPos[copyKeyFillStep])
	if err != nil {
		return err
	}
	mp.rec.KeyFill = append(mp.rec.KeyFill, steps...)
	mapped, err := mp.progress.done(ctx, copyStepMaps, "", 0)
	if err != nil {
		return err
	}
	statements := []string{
		`drop trigger loadtest_copy_key_fill_marks on public.key_fills`,
		`drop function loadtest_copy.mark_key_fill()`,
		`drop table loadtest_copy.key_fill_marks`,
	}
	if mapped {
		statements = append(statements, `create table if not exists loadtest_copy.source_sessions as select id from public.agent_sessions`)
	} else {
		statements = append(statements, `drop schema loadtest_copy`)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	if err := setWriteCountTriggers(ctx, tx, true); err != nil {
		return err
	}
	if !mapped {
		// The multiply moves the times of rows that have their keys, which no trigger is to compute again.
		if err := setKeyTriggers(ctx, tx, false); err != nil {
			return err
		}
	}
	return mp.progress.mark(ctx, tx, copyStepCensus, "", 0, mp.rec)
}

// takeFilledKeys goes on with keys that were written before the maps. The fill gives a session the time at which it
// runs as that of its first use, and the events have moved past that time since. So it moves to the start of
// this multiply, behind every event, where a fill in this run would have put it. A later build can have steps
// that the fill lacked, and a server takes the keys for whole only once each step has ended.
func (mp *copyMultiplier) takeFilledKeys(ctx context.Context, logger *log.Logger) error {
	if _, err := mp.runStep(ctx, copyStepSourceSessions, "", 0, func(tx pgx.Tx) error {
		if sets, args := mp.timeSets("agent_sessions", true); len(args) > 0 {
			if err := updateWithoutTriggers(ctx, tx, "agent_sessions", sets, "", args...); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `create table loadtest_copy.source_sessions as select id from public.agent_sessions`)
		return err
	}); err != nil {
		return fmt.Errorf("list the source's sessions: %w", err)
	}
	if err := mp.db.NameKeyFillSteps(ctx); err != nil {
		return err
	}
	var whole bool
	if err := mp.db.Pool.QueryRow(ctx, `select not exists (select from public.key_fills where done_at is null)`).Scan(&whole); err != nil {
		return fmt.Errorf("read whether each step of the key fill has ended: %w", err)
	}
	if whole {
		return nil
	}
	return mp.writeStoredKeys(ctx, logger, copyStepFillLaterKeys)
}

// vacuumFilledTables frees the room of the rows that the fill rewrote, so that the first replica takes it.
func (mp *copyMultiplier) vacuumFilledTables(ctx context.Context, logger *log.Logger) error {
	tables, err := keyTriggerTables(ctx, mp.db.Pool)
	if err != nil {
		return err
	}
	began := time.Now()
	if err := inParallel(ctx, copyVacuumWorkers, tables, func(ctx context.Context, table string) error {
		if done, err := mp.progress.done(ctx, copyStepKeyVacuum, table, 0); err != nil || done {
			return err
		}
		if _, err := mp.db.Pool.Exec(ctx, "vacuum "+quoteIdent(table)); err != nil {
			return fmt.Errorf("vacuum %s after the fill of its keys: %w", table, err)
		}
		_, err := mp.runStep(ctx, copyStepKeyVacuum, table, 0, func(pgx.Tx) error { return nil })
		return err
	}); err != nil {
		return err
	}
	logger.Printf("%s: %d tables in %s", copyStepKeyVacuum, len(tables), time.Since(began).Round(time.Millisecond))
	return nil
}

// stampReplicas leaves on only the triggers that fill the keys of copyStampedTables. The other key
// triggers would compute again what a replica takes from its source, one row at a time.
func (mp *copyMultiplier) stampReplicas(ctx context.Context) error {
	stamps := "(fills and table_name in (" + store.QuoteLiterals(copyStampedTables) + "))"
	return pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error {
		for _, set := range []struct{ action, where string }{
			{"disable", "not " + stamps + " and enabled <> 'D'"},
			{"enable", stamps + " and enabled <> 'O'"},
		} {
			if err := eachPausedTrigger(ctx, tx, "("+copyKeyTriggersSQL+") t where "+set.where, func(pausedTrigger) string { return set.action }); err != nil {
				return fmt.Errorf("%s the triggers that fill stored keys, for the replicas: %w", set.action, err)
			}
		}
		return nil
	})
}

// replicateSessions gives a replica its agent sessions, which the keys of its rows name. A daemon's one id
// stands in every replica, so its row stays once. The table's triggers are off for the insert: one takes
// an advisory lock for each new session until the transaction ends, more than a server has room for.
func (mp *copyMultiplier) replicateSessions(ctx context.Context, r int) error {
	const table = "agent_sessions"
	var columns, values []string
	for _, c := range mp.meta[table].Columns {
		value, stored := columnExpr(table, copyRules[table], c)
		if !stored {
			continue
		}
		if c.Name == "id" {
			value = "loadtest_copy.ses(t.id, $1)"
		}
		columns, values = append(columns, quoteIdent(c.Name)), append(values, value)
	}
	_, err := mp.runStep(ctx, copyStepReplicate, table, r, func(tx pgx.Tx) error {
		resume, err := pauseTriggers(ctx, tx, nil, []string{table})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into public.agent_sessions (%s) select %s from public.agent_sessions t
			join loadtest_copy.source_sessions s on s.id = t.id where loadtest_copy.ses(t.id, $1) <> t.id`,
			strings.Join(columns, ", "), strings.Join(values, ", ")), r); err != nil {
			return err
		}
		return resume()
	})
	return err
}
