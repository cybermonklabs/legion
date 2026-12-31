package main

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
)

// copySettledCursors move each cursor that production's server holds near its newest row to the
// copy's newest row. Left where the clone holds them, the consumers would read every replica's
// events as new ones during the window.
var copySettledCursors = []struct{ what, sql string }{
	{"the suggestion outcome sweep's cursor", `update suggestion_outcome_cursor set event_id = (select max(id) from events)`},
	{"the Legion facts consumer's cursors", `update issue_facts_cursor c
		set position = newest.position, at = case when c.at is null then null else now() end, updated_at = now()
		from (select 'events' as name, (select max(id) from events) as position
			union all select o.name, (select max(id) from legion_observations) from (values ('legion_observations'), ('legion_observations_ahead')) o (name)) newest
		where c.name = newest.name and newest.position is not null`},
}

var copyServerCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// copySettledBuild names the run's server as the build that computed the Legion facts: a server
// reads each project whole whose facts another build computed.
var copySettledBuild = []string{
	`update issue_facts_computed set computed_build = $1, computed_at = now()`,
	`alter table issue_facts disable trigger issue_facts_changed`,
	`update issue_facts set written_build = $1 where written_build <> $1`,
	`alter table issue_facts enable trigger issue_facts_changed`,
	`alter table issue_filings disable trigger issue_filings_changed`,
	`update issue_filings set written_build = $1 where written_build <> $1`,
	`alter table issue_filings enable trigger issue_filings_changed`,
}

func (mp *copyMultiplier) settleCursors(ctx context.Context, tx pgx.Tx) error {
	for _, cursor := range copySettledCursors {
		if _, err := tx.Exec(ctx, cursor.sql); err != nil {
			return fmt.Errorf("move %s: %w", cursor.what, err)
		}
	}
	if mp.serverCommit == "" {
		return nil
	}
	for _, statement := range copySettledBuild {
		var args []any
		if strings.Contains(statement, "$1") {
			args = append(args, mp.serverCommit)
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			return fmt.Errorf("name %s as the build of the Legion facts: %w", mp.serverCommit, err)
		}
	}
	return nil
}

// settleDocuments writes the rows that say what a document's versions and room updates come to,
// after the multiply wrote the last of both.
func settleDocuments(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `insert into artifact_version_counts (artifact_id, version_count)
		select a.id, count(v.artifact_id) from artifacts a left join artifact_versions v on v.artifact_id = a.id group by a.id`); err != nil {
		return fmt.Errorf("count each document's versions: %w", err)
	}
	if _, err := tx.Exec(ctx, `update artifact_retirements r set
		updates_through = greatest(
			coalesce((select max(u.version) from doc_updates u where u.artifact_id = r.artifact_id), 0),
			coalesce((select c.ceiling from doc_checkpoints c where c.artifact_id = r.artifact_id), 0)),
		versions_through = coalesce((select max(v.number) from artifact_versions v where v.artifact_id = r.artifact_id), 0)`); err != nil {
		return fmt.Errorf("say through which update and version each retired document is retired: %w", err)
	}
	if _, err := tx.Exec(ctx, `update search_text_versions_spec m set spec_vector_bytes = pg_column_size(av.search)
		from search_text_versions v join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
		where v.kind = 'issue' and v.id = m.id and v.event_seq = m.event_seq and m.spec_vector = 'version'
			and m.spec_vector_bytes is distinct from pg_column_size(av.search)`); err != nil {
		return fmt.Errorf("size the spec vector that each narrowed keyword row leaves out: %w", err)
	}
	return settleRoomHeads(ctx, tx)
}

// settleRoomHeads also takes each document from the server process that owned its history. A server
// asks a document's owner over the bus before it takes the document, and an owner of production's is
// no process of the copy. A supported older schema has no owner columns.
func settleRoomHeads(ctx context.Context, tx pgx.Tx) error {
	var held, owned bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.doc_room_state') is not null, exists (select from information_schema.columns
		where table_schema = 'public' and table_name = 'doc_room_state' and column_name = 'owner')`).Scan(&held, &owned); err != nil || !held {
		return err
	}
	if _, err := tx.Exec(ctx, `update doc_room_state s set head = coalesce(
			(select c.ceiling from doc_checkpoints c where c.artifact_id = s.artifact_id),
			(select max(u.version) from doc_updates u where u.artifact_id = s.artifact_id), 0)
		where not s.removed`); err != nil {
		return fmt.Errorf("name the version each document's room history stands at: %w", err)
	}
	if !owned {
		return nil
	}
	if _, err := tx.Exec(ctx, `update doc_room_state set owner = null, owner_fence = 0 where owner is not null or owner_fence <> 0`); err != nil {
		return fmt.Errorf("take each document from the server process that owned it: %w", err)
	}
	return nil
}

// settlePersonAnswers writes each person's answers and replies by the two functions that the
// table's triggers and the server's pass call. The source's own rows would not do: a dump older than
// the end of that pass lacks some.
func settlePersonAnswers(ctx context.Context, tx pgx.Tx) error {
	var kept bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.person_answers') is not null`).Scan(&kept); err != nil || !kept {
		return err
	}
	for _, statement := range []string{
		`select person_answers_keep_events(array(select id from events where type = 'ask.answered' and actor->>'kind' = 'user'))`,
		`select person_answers_keep_replies(array(select id from comments where ask_id is not null and author->>'kind' = 'user'))`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("keep each person's answers and replies: %w", err)
		}
	}
	return nil
}

var copySettledNewerTables = []struct{ what, table, sql string }{
	{"order each task's runs", "workflow_step_order", `select workflow_sync_step(id) from workflow_nodes where kind = 'step'`},
	{"start the version pass's unfinished sweep again", "artifact_version_pass_sweep",
		`update artifact_version_pass_sweep set after_artifact = null, marked = 0 where finished_at is null`},
	{"have the server count the search upkeep again", "search_upkeep_state", `update search_upkeep_state set marking = true, holder = null, activated_at = null,
		older_seen_at = null, ages_filled_at = null, ages_cursor = null where id`},
	{"start the unfinished repair of the windows' membership again", "embedding_window_membership_repair",
		`update embedding_window_membership_repair set seed_kind = 0, after_id = null where completed_at is null`},
	{"start the unfinished fill of the attempts' keys again", "workflow_task_attempt_keys_fill",
		`update workflow_task_attempt_keys_fill set after_issue_key = null, after_id = null, ceiling_issue_key = null, ceiling_id = null where not done`},
}

func settleNewerTables(ctx context.Context, tx pgx.Tx) error {
	for _, settled := range copySettledNewerTables {
		var held bool
		if err := tx.QueryRow(ctx, `select to_regclass('public.' || $1::text) is not null`, settled.table).Scan(&held); err != nil {
			return fmt.Errorf("look for the table %s: %w", settled.table, err)
		}
		if !held {
			continue
		}
		if _, err := tx.Exec(ctx, settled.sql); err != nil {
			return fmt.Errorf("%s: %w", settled.what, err)
		}
	}
	return nil
}

// Each worker holds one connection that reads and one that writes.
const copyTreeWorkers = 24

type copyTreeShard struct {
	kind  texttreefill.Kind
	name  string
	where string
	args  []any
}

// writeTrees stores the display trees that the server's own fill would store, which it would
// otherwise parse on two cores at half its time, the window waiting for it.
func (mp *copyMultiplier) writeTrees(ctx context.Context, logger *log.Logger) error {
	if done, err := mp.progress.done(ctx, copyStepTrees, "", 0); err != nil || done || mp.rec.Multiple < 2 {
		return err
	}
	if err := texttreefill.PrepareRows(ctx, mp.db.Pool); err != nil {
		return err
	}
	shards := copyTreeShards()
	workers := min(runtime.GOMAXPROCS(0), copyTreeWorkers)
	began := time.Now()
	var texts atomic.Int64
	logger.Printf("%s: storing the display trees of %d shards with %d workers", copyStepTrees, len(shards), workers)
	if err := inParallel(ctx, workers, shards, func(ctx context.Context, shard copyTreeShard) error {
		if done, err := mp.progress.done(ctx, copyStepTrees+" shard", shard.name, 0); err != nil || done {
			return err
		}
		read, err := texttreefill.FillRows(ctx, mp.db.Pool, shard.kind.Name, shard.where, shard.args...)
		if err != nil {
			return fmt.Errorf("%s: %w", shard.name, err)
		}
		texts.Add(int64(read))
		_, err = mp.runStep(ctx, copyStepTrees+" shard", shard.name, 0, func(pgx.Tx) error { return nil })
		return err
	}); err != nil {
		return fmt.Errorf("store the display trees: %w", err)
	}
	version, err := texttreefill.FinishRows(ctx, mp.db.Pool)
	if err != nil {
		return err
	}
	logger.Printf("%s: stored the trees of %d texts at parser version %d in %s", copyStepTrees, texts.Load(), version, time.Since(began).Round(time.Millisecond))
	_, err = mp.runStep(ctx, copyStepTrees, "", 0, func(pgx.Tx) error { return nil })
	return err
}

func copyTreeShards() []copyTreeShard {
	var shards []copyTreeShard
	for _, kind := range texttreefill.Kinds() {
		if !kind.ByUUID {
			shards = append(shards, copyTreeShard{kind: kind, name: kind.Name, where: "true"})
			continue
		}
		for first := range 256 {
			shards = append(shards, copyTreeShard{kind: kind, name: fmt.Sprintf("%s#%02x", kind.Name, first), args: []any{fmt.Sprintf("%02x", first)},
				where: "stored.id between ($2::text || '000000-0000-0000-0000-000000000000')::uuid and ($2::text || 'ffffff-ffff-ffff-ffff-ffffffffffff')::uuid"})
		}
	}
	return shards
}

const copyVacuumWorkers = 8

// vacuumLarge gives the visibility map what the multiply left out, before the server's migrate step and
// first passes read the tables it filled.
func (mp *copyMultiplier) vacuumLarge(ctx context.Context, logger *log.Logger) error {
	if done, err := mp.progress.done(ctx, copyStepVacuum, "", 0); err != nil || done {
		return err
	}
	rows, err := mp.db.Pool.Query(ctx, `select c.relname::text from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and pg_total_relation_size(c.oid) >= $1
		order by pg_total_relation_size(c.oid) desc`, int64(copyWriteShardBytes))
	if err != nil {
		return err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	began := time.Now()
	if err := inParallel(ctx, copyVacuumWorkers, tables, func(ctx context.Context, table string) error {
		_, err := mp.runVacuum(ctx, table)
		return err
	}); err != nil {
		return err
	}
	logger.Printf("%s: %d tables in %s", copyStepVacuum, len(tables), time.Since(began).Round(time.Millisecond))
	_, err = mp.runStep(ctx, copyStepVacuum, "", 0, func(pgx.Tx) error { return nil })
	return err
}

func (mp *copyMultiplier) runVacuum(ctx context.Context, table string) (bool, error) {
	if done, err := mp.progress.done(ctx, copyStepVacuum, table, 0); err != nil || done {
		return false, err
	}
	if _, err := mp.db.Pool.Exec(ctx, "vacuum "+quoteIdent(table)); err != nil {
		return false, fmt.Errorf("vacuum %s: %w", table, err)
	}
	return mp.runStep(ctx, copyStepVacuum, table, 0, func(pgx.Tx) error { return nil })
}
