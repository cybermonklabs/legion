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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const backfillBatch = 200

var backfillActor = model.Actor{Kind: "system", ID: "dispatch-backfill-graph-store"}

// KindBackfill is what the run did for one kind.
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

// Backfill writes the nodes and tuples of the comments, document blocks and block references
// written before the node and tuple store existed: every row of the three projected tables
// that names no node (migration 20261109022248 added the columns and filled none of them). It
// then mends what a process of the release before writes of a run of the command bar during a
// roll or after a rollback (backfillRuns, backfillRunFrames, backfillGoneRuns): a run it recorded
// with no interaction node, a frame it appended with no frame value, and a run whose row it
// deleted an hour old, whose node it states gone; and the prevented_by it leaves asserted at a
// check it drops or at a check of a document it retires, which it retracts
// (backfillEndedPreventions). It then gives every role the store census holds to a node and that
// has none its node and its page (backfillRoles), since the publisher writes those only for the
// events it publishes from then on, and every session the census holds to a node and that has none
// its node (backfillSessions): a session that only asked, followed or was reached before the store
// existed was recorded by no write of the store, and the followed_by edge to it would otherwise
// answer no node.
//
// It walks each kind in batches, writing a batch's nodes, its tuples and the projection
// columns that name them in one transaction, so a row and its node commit together or not at
// all, exactly as a live write does. It appends no event of its own, and the cause of a fact
// whose row's own event cannot be found is the store's sentinel: a comment's own event is the
// comment.created that stored it, a block's the event that recorded the version its row was
// written at, and a block reference's is its own source_seq, which is that event's id already.
//
// Each tuple takes its row's own created_at as its time and its row's own source_seq as its
// legacy_source_seq, so a backfilled edge is dated and sequenced exactly as the graph_edges arm
// it replaces dates and sequences it.
//
// A block's parent is the one fact it does not write. The parent is the nesting of the
// rendered version, which no column of document_blocks holds, and the version's stored markdown
// cannot give it either, since a paragraph's id is no part of that text (sizing's
// replayParents): only the server renders the document whose blocks the ids name. So the run
// marks the document instead, and the reconciliation's index pass states every block's node,
// part_of tuple and parent_block_id, which is the one writer of that column, and clears the mark
// (refs.IndexBlocks). The mark is this release's own, document_block_versions.store_owed_at
// (migration 20261116221539), and not the null version the release before this one reads too: a
// pod of that release, during a roll or after a rollback, would drain a null version as a debt of
// its own, write the rows and state no part_of, and the document would be owed nothing again. The
// mark is written by the batch that names the document's block nodes, in its transaction, so a
// run stopped anywhere leaves every document whose batch committed marked, and a second run,
// which reads no row a batch marked, need not find them again. Every mark the run writes is of
// this build's marking rule (refs.BlockIndexMarkingRule), which store_owed_rule records beside it
// (writeBlockBatch, markStaleBatch).
//
// A row the release before this one deleted - the row of a block its version dropped, or of a
// link a block no longer holds - is nothing the run reads: no row of it is left to read, and a
// node stated gone because its row is missing would be a repair. That release deleted it while it
// indexed a version after the store had stated the document, so the version the store last stated
// the document's blocks at (store_version, which only this release's index pass writes) is below
// the version the document's rows stand at. The run marks each such document too
// (markStaleDocuments), by those two versions and by no row of either side, and the
// reconciliation's index pass over the latest version then states each such block gone and
// retracts each such link, from the version's render (refs.IndexBlocks). No release deletes a
// comment's row (writeCommentBatch): no route of any deletes one, a build before the deleted mark
// removes a document only while no comment is on it, and this build's delete of a document keeps
// every row of it, so a comment leaves nothing to state gone.
//
// Each pass walks only the rows its marker does not mark, which for the three projected tables is
// the node column pair the view's old arms test (migration 20261109215947), names their nodes on
// them in the transaction that writes their tuples, and reads no marked row, its guards included
// (blockNodeStands). So it can run again at any time over what is still unmarked - after a
// rollback, when pods of the release before this one wrote rows with no node - and each run does
// only the rows still owed: a second run over tables every row of which is marked writes no node,
// no tuple and no marker (TestASecondBackfillWritesNothingOverMarkedRows).
//
// Every node it writes through graphstore.Write restates its node (graphstore.Node's Restates):
// the run owns a row's facts, not the state or the visibility of the node that row names, so a
// node another write made and then marked - proposed, settled, overtaken, or reserved for its
// author - keeps what that write gave it, and one stored gone comes back live, as the writer
// whose row it is would bring it back. The roles and the sessions go through
// graphstore.WriteArms, whose upsert moves nothing on a node already there.
//
// Before it reads any row it records where it began reading the event log (recordBackfillHorizon):
// an id at or below which every event was final by then, so every event the run cannot have seen
// is above it, recorded as the horizon of this build's marking rule. A process of the release
// before this one goes on writing rows that name no node, and versions of documents this build's
// store has stated, after the run, and a build of this code of the same marking rule with no
// event cursor of its rule to start from starts reading the log at that id (docs'
// readEventsAfterCursor), so nothing that release writes between the run and that build's first
// block-index tick is passed over.
//
// It is no repair. Its input is each row's own content: it never reads one side of a
// projection to write the other, so a row whose node is already written is left alone and a
// kind whose rows disagree with the store is for the census to report, not for this to paper
// over.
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

// BackfillBeforeAskNodes runs the passes of backfill-graph-store that precede the ask node
// migration. The type-migration tests use it to reproduce a store already filled by the earlier
// release, before they apply the migrations still pending on that store.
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

func writeOwedRun(ctx context.Context, database *store.Store, id string) (graphstore.RunWritten, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return graphstore.RunWritten{}, fmt.Errorf("begin the node of run %s: %w", id, err)
	}
	defer tx.Rollback(ctx)
	written, err := graphstore.WriteRun(ctx, tx, id)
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
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, graphstore.RunWritten{}, fmt.Errorf("begin the frames of run %s: %w", run, err)
	}
	defer tx.Rollback(ctx)
	locked, err := graphstore.LockInteraction(ctx, tx, run)
	if err != nil {
		return 0, graphstore.RunWritten{}, err
	}
	if !locked {
		written, err := graphstore.WriteRun(ctx, tx, run)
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
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin the end of run %s: %w", id, err)
	}
	defer tx.Rollback(ctx)
	if _, err := graphstore.LockInteraction(ctx, tx, id); err != nil {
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
	if err := graphstore.Write(ctx, tx, nil, retracted); err != nil {
		return 0, fmt.Errorf("retract the prevented_by tuples at checks nobody runs: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit the retraction of the prevented_by tuples at checks nobody runs: %w", err)
	}
	return int64(len(retracted)), nil
}

const walkedColumnsAnalysis = `analyze document_blocks (node_kind), block_refs (node_kind), comments (node_kind)`

func analyzeWalkedColumns(ctx context.Context, database *store.Store) error {
	if _, err := database.Pool.Exec(ctx, walkedColumnsAnalysis); err != nil {
		return fmt.Errorf("analyze the columns the walks read their rows by: %w", err)
	}
	return nil
}

type BackfillIndex struct {
	Name    string
	Version int
}

// BackfillIndexes are the indexes the backfill's reads stand on (migrations 20261119020700 to
// 20261119021000): the two its batches probe events through for each row's event
// (BlockRowsStatement, CommentRowsStatement), and the two its walks read one batch through in
// their order (BlockRowsStatement, BlockRefRowsStatement). Without any one of them, each batch of
// that read reads a whole table, and the run takes time growing with the square of the data: on a
// seeded database of 270,539 blocks and 28,338 comments the block and comment passes took 31
// minutes without them.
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
