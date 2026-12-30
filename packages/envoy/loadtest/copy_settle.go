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

func settleRoomHeads(ctx context.Context, tx pgx.Tx) error {
	var held bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.doc_room_state') is not null`).Scan(&held); err != nil || !held {
		return err
	}
	if _, err := tx.Exec(ctx, `update doc_room_state s set head = coalesce(
			(select c.ceiling from doc_checkpoints c where c.artifact_id = s.artifact_id),
			(select max(u.version) from doc_updates u where u.artifact_id = s.artifact_id), 0)
		where not s.removed`); err != nil {
		return fmt.Errorf("name the version each document's room history stands at: %w", err)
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

const (
	copyTreeShardBlocks   = 10
	copyTreeReplicaShards = 64
	// Each worker holds one connection that reads and one that writes.
	copyTreeWorkers = 24
)

type copyTreeShard struct {
	kind  texttreefill.Kind
	name  string
	r     int
	where string
	args  []any
}

// writeTrees stores the display tree of every text of the copy, which the server would otherwise
// parse on two cores at half its time, the window waiting for it. A tree is keyed by its text, so a
// document's version that a replica holds as its source does needs none of its own.
func (mp *copyMultiplier) writeTrees(ctx context.Context, logger *log.Logger) error {
	if done, err := mp.progress.done(ctx, copyStepTrees, "", 0); err != nil || done || mp.rec.Multiple < 2 {
		return err
	}
	if err := texttreefill.PrepareRows(ctx, mp.db.Pool); err != nil {
		return err
	}
	shards, err := mp.treeShards(ctx)
	if err != nil {
		return err
	}
	workers := min(runtime.GOMAXPROCS(0), copyTreeWorkers)
	began := time.Now()
	var texts atomic.Int64
	logger.Printf("%s: storing the display trees of %d shards with %d workers", copyStepTrees, len(shards), workers)
	if err := inParallel(ctx, workers, shards, func(ctx context.Context, shard copyTreeShard) error {
		if done, err := mp.progress.done(ctx, copyStepTrees+" shard", shard.name, shard.r); err != nil || done {
			return err
		}
		read, err := texttreefill.FillRows(ctx, mp.db.Pool, shard.kind.Name, shard.where, shard.args...)
		if err != nil {
			return fmt.Errorf("%s: %w", shard.name, err)
		}
		texts.Add(int64(read))
		_, err = mp.runStep(ctx, copyStepTrees+" shard", shard.name, shard.r, func(pgx.Tx) error { return nil })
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

func (mp *copyMultiplier) treeShards(ctx context.Context) ([]copyTreeShard, error) {
	var shards []copyTreeShard
	for _, kind := range texttreefill.Kinds() {
		switch {
		case kind.Name == texttreefill.VersionKind:
			cut, err := mp.versionTreeShards(ctx, kind)
			if err != nil {
				return nil, err
			}
			shards = append(shards, cut...)
		case kind.ByUUID:
			for first := range 256 {
				shards = append(shards, copyTreeShard{kind: kind, name: fmt.Sprintf("%s#%02x", kind.Name, first), args: []any{fmt.Sprintf("%02x", first)},
					where: "stored.id between ($2::text || '000000-0000-0000-0000-000000000000')::uuid and ($2::text || 'ffffff-ffff-ffff-ffff-ffffffffffff')::uuid"})
			}
		default:
			shards = append(shards, copyTreeShard{kind: kind, name: kind.Name, where: "true"})
		}
	}
	return shards, nil
}

// versionTreeShards are the source's versions and those of each replica that hold a text of their
// own.
func (mp *copyMultiplier) versionTreeShards(ctx context.Context, kind texttreefill.Kind) ([]copyTreeShard, error) {
	const table = "artifact_versions"
	if _, err := mp.runStep(ctx, copyStepTrees+" shards", table, 0, func(tx pgx.Tx) error {
		return mp.cutShards(ctx, tx, copyStepTrees, table, copyTreeShardBlocks)
	}); err != nil {
		return nil, err
	}
	cut, err := mp.shards(ctx, copyStepTrees, table)
	if err != nil {
		return nil, err
	}
	var shards []copyTreeShard
	for _, shard := range cut {
		shards = append(shards, copyTreeShard{kind: kind, name: fmt.Sprintf("%s#%d", kind.Name, shard.number),
			where: "stored.id in (select s.id from " + mp.meta[table].sourceList() + " s where " + shard.where("s") + ")"})
	}
	for r := 1; r < mp.rec.Multiple; r++ {
		for n := range copyTreeReplicaShards {
			shards = append(shards, copyTreeShard{kind: kind, name: fmt.Sprintf("%s#%d", kind.Name, n), r: r, args: []any{r, copyTreeReplicaShards, n},
				where: "stored.id in (select loadtest_copy.uid((rm.k::jsonb ->> 0)::uuid, $2) from " + copyTextsTable(table) +
					" rm where rm.r = $2 and abs(hashtext(rm.k)::bigint) % $3::bigint = $4::bigint)"})
		}
	}
	return shards, nil
}

const copyVacuumWorkers = 8

// vacuumLarge gives the planner and the visibility map what the multiply left out, before the
// server's migrate step and first passes read the tables it filled.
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
	if _, err := mp.db.Pool.Exec(ctx, "vacuum (analyze) "+quoteIdent(table)); err != nil {
		return false, fmt.Errorf("vacuum %s: %w", table, err)
	}
	return mp.runStep(ctx, copyStepVacuum, table, 0, func(pgx.Tx) error { return nil })
}
