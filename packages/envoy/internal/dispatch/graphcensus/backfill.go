package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const backfillBatch = 200

var backfillActor = model.Actor{Kind: "system", ID: "dispatch-backfill-graph-store"}

type KindBackfill struct {
	Kind                         string
	Rows, Nodes, Tuples, Skipped int64
	Owed                         int64
	Complete                     bool
	Remaining                    int64
}

type BackfillReport struct {
	Kinds []KindBackfill
}

func Backfill(ctx context.Context, database *store.Store, out io.Writer) (BackfillReport, error) {
	return backfillAt(ctx, database, out, refs.BlockIndexMarkingRule)
}

func backfillAt(ctx context.Context, database *store.Store, out io.Writer, rule int) (BackfillReport, error) {
	report, moved := backfillBeforeAskNodesAt(ctx, database, out, rule)
	if moved != nil && !onlyProjectMoved(moved) {
		return report, moved
	}
	for _, write := range askPasses {
		done, err := write(ctx, database)
		report.Kinds = append(report.Kinds, done)
		writeKindBackfill(out, done)
		if err != nil {
			return report, errors.Join(moved, err)
		}
	}
	return report, moved
}

func BackfillBeforeAskNodes(ctx context.Context, database *store.Store, out io.Writer) (BackfillReport, error) {
	return backfillBeforeAskNodesAt(ctx, database, out, refs.BlockIndexMarkingRule)
}

func backfillBeforeAskNodesAt(ctx context.Context, database *store.Store, out io.Writer, rule int) (BackfillReport, error) {
	report := BackfillReport{}
	if err := requireBackfillIndexes(ctx, database); err != nil {
		return report, err
	}
	fmt.Fprintf(out, "backfill-graph-store: event=%d\n", graphstore.NoEvent)
	horizon, err := recordBackfillHorizon(ctx, database, rule)
	if err != nil {
		return report, err
	}
	fmt.Fprintf(out, "backfill-graph-store: horizon=%d\n", horizon)
	if err := analyzeWalkedColumns(ctx, database); err != nil {
		return report, err
	}
	blocks := func(ctx context.Context, database *store.Store) (KindBackfill, error) {
		return backfillBlocks(ctx, database, rule)
	}
	for _, write := range []func(context.Context, *store.Store) (KindBackfill, error){
		blocks, backfillBlockRefs, backfillComments, backfillRuns, backfillRunFrames, backfillGoneRuns,
		backfillEndedPreventions, backfillRoles, backfillSessions,
	} {
		done, err := write(ctx, database)
		if err != nil {
			return report, err
		}
		report.Kinds = append(report.Kinds, done)
		writeKindBackfill(out, done)
	}
	var moved error
	for _, write := range []func(context.Context, *store.Store) ([]KindBackfill, error){
		backfillObjectNodes, backfillScopes,
	} {
		done, err := write(ctx, database)
		report.Kinds = append(report.Kinds, done...)
		for _, kind := range done {
			writeKindBackfill(out, kind)
		}
		switch {
		case onlyProjectMoved(err):
			moved = err
		case err != nil:
			return report, errors.Join(moved, err)
		}
	}
	return report, moved
}

func onlyProjectMoved(err error) bool {
	if err == nil {
		return false
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return errors.Is(err, graphstore.ErrProjectMoved)
	}
	for _, one := range joined.Unwrap() {
		if !errors.Is(one, graphstore.ErrProjectMoved) {
			return false
		}
	}
	return true
}

func writeKindBackfill(out io.Writer, done KindBackfill) {
	fmt.Fprintf(out, "backfill-graph-store: kind=%s rows=%d nodes=%d tuples=%d skipped=%d owed=%d remaining=%d complete=%t\n",
		done.Kind, done.Rows, done.Nodes, done.Tuples, done.Skipped, done.Owed, done.Remaining, done.Complete)
}

const (
	backfillHorizonWaitMin = 10 * time.Millisecond
	backfillHorizonWaitMax = 250 * time.Millisecond
)

var backfillHorizonBackoff = retry.Backoff{Base: backfillHorizonWaitMin, Cap: backfillHorizonWaitMax}

func recordBackfillHorizon(ctx context.Context, database *store.Store, rule int) (int64, error) {
	horizon := events.NewHorizon(database.Pool)
	mark, err := horizon.Mark(ctx)
	if err != nil {
		return 0, err
	}
	for wait := backfillHorizonBackoff.Next(0); ; wait = backfillHorizonBackoff.Next(wait) {
		floor, final, err := horizon.WriterFloor(ctx, mark)
		if err != nil {
			return 0, err
		}
		if final {
			if _, err := database.Pool.Exec(ctx, `
				insert into graph_backfill_horizon (marking_rule, event_id) values ($1, $2)
				on conflict (marking_rule) do update set event_id = excluded.event_id, recorded_at = now()
			`, rule, floor); err != nil {
				return 0, fmt.Errorf("record the event log's horizon the backfill began at: %w", err)
			}
			return floor, nil
		}
		if err := clock.Real().Sleep(ctx, wait); err != nil {
			return 0, fmt.Errorf("wait for the event log's writers open when the backfill began: %w", err)
		}
	}
}

const runOwed = `
		from going_requests r
		where not exists (select 1 from graph_nodes n where n.kind = '` + graphstore.KindInteraction + `' and n.id = r.id::text)`

var runRowless = `
		from graph_nodes n
		where ` + graphstore.RowlessRunSQL

func owedBatches(ctx context.Context, database *store.Store, read, what, after string, write func(owed []string) error) error {
	for {
		rows, err := database.Pool.Query(ctx, read, after, backfillBatch)
		if err != nil {
			return fmt.Errorf("read %s: %w", what, err)
		}
		owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read %s: %w", what, err)
		}
		if len(owed) > 0 {
			if err := write(owed); err != nil {
				return err
			}
		}
		if len(owed) < backfillBatch {
			return nil
		}
		after = owed[len(owed)-1]
	}
}

func backfillRuns(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: graphstore.KindInteraction}
	err := owedBatches(ctx, database, owedRunsRead, "the runs the store holds no node of", uuid.Nil.String(), func(owed []string) error {
		for _, id := range owed {
			written, err := writeOwedRun(ctx, database, id)
			if err != nil {
				return err
			}
			if written.Nodes > 0 {
				done.Rows++
				done.Nodes += written.Nodes
				done.Tuples += written.Tuples
			}
		}
		return nil
	})
	if err != nil {
		return done, err
	}
	if err := database.Pool.QueryRow(ctx, `select count(*)`+runOwed).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the runs the store holds no node of: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

const owedRunsRead = `
		select r.id::text` + runOwed + ` and r.id > $1::uuid
		order by r.id
		limit $2`

// beginRunWrite discovers the complete plan without locking before it begins.
// Its caller's first registered row-lock batch opens the tracked transaction.
// A changed author aborts this pass; a later pass reads and plans afresh.
func beginRunWrite(ctx context.Context, database *store.Store, id, what string, gone bool) (pgx.Tx, graphstore.RunPlan, error) {
	var plan graphstore.RunPlan
	var err error
	if gone {
		// writeGoneRun's id is a node rowlessRunsRead read committed, and graph nodes are never
		// deleted, so ReadRunPlan would answer HeldRunPlan for it.
		plan, err = graphstore.HeldRunPlan(id).DeclaringGone(ctx, database.Pool)
	} else {
		plan, err = graphstore.ReadRunPlan(ctx, database.Pool, id)
	}
	if err != nil {
		return nil, graphstore.RunPlan{}, err
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, graphstore.RunPlan{}, fmt.Errorf("begin %s of run %s: %w", what, id, err)
	}
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(backfillActor)); err != nil {
		_ = tx.Rollback(ctx)
		return nil, graphstore.RunPlan{}, err
	}
	return tx, plan, nil
}

func writeOwedRun(ctx context.Context, database *store.Store, id string) (graphstore.RunWritten, error) {
	tx, plan, err := beginRunWrite(ctx, database, id, "the node", false)
	if err != nil {
		return graphstore.RunWritten{}, err
	}
	defer tx.Rollback(ctx)
	written, err := graphstore.WriteRun(ctx, tx, plan)
	if err != nil {
		return graphstore.RunWritten{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return graphstore.RunWritten{}, fmt.Errorf("commit the node of run %s: %w", id, err)
	}
	return written, nil
}

func backfillRunFrames(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: graphstore.AttributeFrame}
	err := owedBatches(ctx, database, owedFrameRunsRead, "the runs holding a frame the store holds no value of", uuid.Nil.String(),
		func(owed []string) error {
			for _, run := range owed {
				frames, written, err := writeRunFrames(ctx, database, run)
				if err != nil {
					return err
				}
				done.Rows += frames
				done.Tuples += frames + written.Tuples
				done.Nodes += written.Nodes
			}
			return nil
		})
	if err != nil {
		return done, err
	}
	var left int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from going_events e where not `+graphstore.FrameHeldSQL).Scan(&left); err != nil {
		return done, fmt.Errorf("count the frames the store holds no value of: %w", err)
	}
	done.Remaining = left
	done.Complete = left == 0
	return done, nil
}

const owedFrameRunsRead = `
		select e.request_id::text from going_events e
		where e.request_id > $1::uuid and not ` + graphstore.FrameHeldSQL + `
		group by e.request_id
		order by e.request_id
		limit $2`

func writeRunFrames(ctx context.Context, database *store.Store, run string) (int64, graphstore.RunWritten, error) {
	tx, plan, err := beginRunWrite(ctx, database, run, "the frames", false)
	if err != nil {
		return 0, graphstore.RunWritten{}, err
	}
	defer tx.Rollback(ctx)
	locked, err := graphstore.LockInteraction(ctx, tx, plan)
	if err != nil {
		return 0, graphstore.RunWritten{}, err
	}
	if !locked {
		written, err := graphstore.WriteRun(ctx, tx, plan)
		if err != nil {
			return 0, graphstore.RunWritten{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, graphstore.RunWritten{}, fmt.Errorf("commit the node of run %s: %w", run, err)
		}
		return 0, written, nil
	}
	frames, err := graphstore.ReadRunFrames(ctx, tx, run, true)
	if err != nil {
		return 0, graphstore.RunWritten{}, err
	}
	if len(frames) == 0 {
		return 0, graphstore.RunWritten{}, nil
	}
	if err := graphstore.Write(ctx, tx, nil, frames); err != nil {
		return 0, graphstore.RunWritten{}, fmt.Errorf("state the frames of run %s: %w", run, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, graphstore.RunWritten{}, fmt.Errorf("commit the frames of run %s: %w", run, err)
	}
	return int64(len(frames)), graphstore.RunWritten{}, nil
}

func backfillGoneRuns(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: "interaction_gone"}
	err := owedBatches(ctx, database, rowlessRunsRead, "the runs whose row is gone", "", func(owed []string) error {
		for _, id := range owed {
			stated, err := writeGoneRun(ctx, database, id)
			if err != nil {
				return err
			}
			if stated {
				done.Rows++
				done.Tuples++
			}
		}
		return nil
	})
	if err != nil {
		return done, err
	}
	if err := database.Pool.QueryRow(ctx, `select count(*)`+runRowless).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the runs whose row is gone: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

var rowlessRunsRead = `
		select n.id` + runRowless + ` and n.id > $1
		order by n.id
		limit $2`

func writeGoneRun(ctx context.Context, database *store.Store, id string) (bool, error) {
	tx, plan, err := beginRunWrite(ctx, database, id, "the end", true)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := graphstore.LockInteraction(ctx, tx, plan); err != nil {
		return false, err
	}
	node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, tx, graphstore.KindInteraction, id)
	if err != nil || !held {
		return false, err
	}
	var rowless bool
	if err := tx.QueryRow(ctx, `select `+graphstore.RowlessRunSQL+` from graph_nodes n where n.kind = $1 and n.id = $2`,
		graphstore.KindInteraction, id).Scan(&rowless); err != nil {
		return false, fmt.Errorf("read whether run %s is still a run whose row is gone: %w", id, err)
	}
	if !rowless {
		return false, nil
	}
	if _, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, graphstore.StateGone, time.Now().UTC(), backfillActor); err != nil {
		return false, fmt.Errorf("state run %s gone: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the end of run %s: %w", id, err)
	}
	return true, nil
}

func endedChecks(narrow string) string {
	return `array(
		select distinct p.to_id from graph_tuples p
		left join graph_nodes b on b.kind = p.to_kind and b.id = p.to_id
		left join artifacts a on a.ref_key = split_part(p.to_id, '#', 1)
		where p.from_kind = '` + graphstore.KindRisk + `' and p.kind = '` + graphstore.TuplePreventedBy + `'
		  and p.to_kind = '` + refs.BlockNodeKind + `' and p.asserted
		  and (b.state = '` + graphstore.StateGone + `' or exists (select 1 from artifact_retirements r where r.artifact_id = a.id))
		  and ` + narrow + `)`
}

func backfillEndedPreventions(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: "prevented_by_retracted"}
	err := owedBatches(ctx, database, endedPreventionDocumentsRead, "the documents holding a check nobody runs that a risk is prevented by", "",
		func(owed []string) error {
			retracted, err := writeEndedPreventions(ctx, database, owed)
			if err != nil {
				return err
			}
			done.Rows += retracted
			done.Tuples += retracted
			return nil
		})
	if err != nil {
		return done, err
	}
	if err := database.Pool.QueryRow(ctx, refs.CurrentPreventionsSQL(`count(*)`, endedChecks(`true`))).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the prevented_by tuples at checks nobody runs: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

var endedPreventionDocumentsRead = `
		` + refs.CurrentPreventionsSQL(`distinct split_part(checked.to_id, '#', 1)`, endedChecks(`split_part(p.to_id, '#', 1) > $1`)) + `
		order by 1
		limit $2`

func writeEndedPreventions(ctx context.Context, database *store.Store, documents []string) (int64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin the retraction of the prevented_by tuples at checks nobody runs: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentOwners(ctx, tx, `ref_key = any($1)`, documents); err != nil {
		return 0, err
	}
	retracted, err := refs.PreventionRetractions(ctx, tx, endedChecks(`split_part(p.to_id, '#', 1) = any($1)`),
		[]any{documents}, time.Now().UTC(), backfillActor)
	if err != nil {
		return 0, fmt.Errorf("read the prevented_by tuples at checks nobody runs: %w", err)
	}
	if len(retracted) == 0 {
		return 0, nil
	}
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(backfillActor)); err != nil {
		return 0, err
	}
	if err := graphstore.Write(ctx, tx, nil, retracted); err != nil {
		return 0, fmt.Errorf("retract the prevented_by tuples at checks nobody runs: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit the retraction of the prevented_by tuples at checks nobody runs: %w", err)
	}
	return int64(len(retracted)), nil
}

const walkedColumnsAnalysis = `analyze document_blocks (node_kind), block_refs (node_kind), comments (node_kind)`

const walkedColumnsAnalysisTimeout = pgmigrate.MigrationStatementTimeout

func analyzeWalkedColumns(ctx context.Context, database *store.Store) error {
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(walkedColumnsAnalysisTimeout)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, walkedColumnsAnalysis)
		return err
	}); err != nil {
		return fmt.Errorf("analyze the columns the walks read their rows by: %w", err)
	}
	return nil
}

type BackfillIndex struct {
	Name    string
	Version int
}

var BackfillIndexes = []BackfillIndex{
	{Name: "events_artifact_version_number", Version: 20261119020700},
	{Name: "events_comment_created_id", Version: 20261119020800},
	{Name: "document_blocks_naming_no_node", Version: 20261119020900},
	{Name: "block_refs_naming_no_node", Version: 20261119021000},
}

const backfillIndexesNotUsable = `
	select wanted.place::int, i.indexrelid is not null, current_schema()
	from unnest($1::text[]) with ordinality as wanted (name, place)
	left join pg_index i
		on i.indexrelid = to_regclass(quote_ident(current_schema()) || '.' || quote_ident(wanted.name))
	where i.indisvalid is not true
	order by wanted.place`

func requireBackfillIndexes(ctx context.Context, database *store.Store) error {
	names := make([]string, len(BackfillIndexes))
	for i, index := range BackfillIndexes {
		names[i] = index.Name
	}
	rows, err := database.Pool.Query(ctx, backfillIndexesNotUsable, names)
	if err != nil {
		return fmt.Errorf("read whether the indexes the backfill reads through are valid: %w", err)
	}
	type unusable struct {
		place    int
		invalid  bool
		inSchema string
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (unusable, error) {
		var u unusable
		err := row.Scan(&u.place, &u.invalid, &u.inSchema)
		return u, err
	})
	if err != nil {
		return fmt.Errorf("read whether the indexes the backfill reads through are valid: %w", err)
	}
	if len(found) == 0 {
		return nil
	}
	missing := make([]string, 0, len(found))
	for _, u := range found {
		missing = append(missing, BackfillIndexes[u.place-1].Name)
	}
	statements := []string{"set search_path to " + pgx.Identifier{found[0].inSchema}.Sanitize() + ";"}
	for _, u := range found {
		build, err := backfillIndexRemedy(BackfillIndexes[u.place-1], u.invalid)
		if err != nil {
			return fmt.Errorf("refused: the index(es) %s are absent or invalid, and the statements that build them again cannot be read: %w", strings.Join(missing, ", "), err)
		}
		statements = append(statements, build...)
	}
	return fmt.Errorf("refused: the index(es) %s are absent or invalid, and without them each batch reads a whole table. "+
		"Their migrations' versions are recorded, so no boot builds them again: build them by hand with the statements below, "+
		"each run on its own outside a transaction (as psql runs them, one per line, in its default autocommit), then run this again:\n  %s",
		strings.Join(missing, ", "), strings.Join(statements, "\n  "))
}

func backfillIndexRemedy(index BackfillIndex, invalid bool) ([]string, error) {
	text, err := store.MigrationText(index.Version)
	if err != nil {
		return nil, err
	}
	var code []string
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			code = append(code, trimmed)
		}
	}
	build := strings.Join(strings.Fields(strings.Join(code, " ")), " ")
	if !strings.HasPrefix(build, "create index concurrently if not exists "+index.Name+" ") || !strings.HasSuffix(build, ";") ||
		strings.Count(build, ";") != 1 {
		return nil, fmt.Errorf("migration %d is not one statement building %s: %q", index.Version, index.Name, build)
	}
	if invalid {
		return []string{"drop index concurrently if exists " + pgx.Identifier{index.Name}.Sanitize() + ";", build}, nil
	}
	return []string{build}, nil
}
