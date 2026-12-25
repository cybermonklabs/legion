package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const storeStepWait = 30 * time.Second

// If this test fails because it is brittle, delete it.
func TestEveryDocsStoreWriterTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newDocsWriterRig(t)
	for _, writer := range []docsWriter{rig.tick(), rig.settledVersion(), rig.settledAsk(), rig.settledAskAndVersion(), rig.tickEvents()} {
		t.Run(writer.name, func(t *testing.T) {
			requireTheDocsOrderAdmits(t, writer)
			requireEachDocsStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
	t.Run("the roll tick's object pass", requireTheRollTicksObjectPassLockOrder)
}

type docsOrderStep int

const (
	docsOwnerStep docsOrderStep = iota
	docsCursorStep
	docsGraphStep
	docsFenceStep
	docsNodeStep
	docsProjectionStep
	docsEventStep
	docsTupleStep
)

const (
	docsRowShareMode     = "RowShareLock"
	docsRowExclusiveMode = "RowExclusiveLock"
)

type docsTableLock struct {
	table, mode string
}

func (l docsTableLock) String() string { return l.mode + " on " + l.table }

type docsRowLock struct {
	table, key string
}

func (l docsRowLock) String() string { return fmt.Sprintf("the %s row %q", l.table, l.key) }

type docsStep struct {
	name   string
	order  docsOrderStep
	names  string
	caused bool
	cause  string
	fenced bool
	fence  string
	hold   func(t *testing.T, ctx context.Context, holder pgx.Tx, run docsRun)
	at     string
	takes  []docsTableLock
	// rows are the rows the step locks, named from the run's fixture before the write starts.
	// A write held at the revision fence has locked no row but the ones the steps before the
	// fence name (requireNothingBetweenTheStepsAndTheFence).
	rows func(docsRun) []docsRowLock
}

type docsWriter struct {
	name  string
	steps []docsStep
	ready func(t *testing.T, ctx context.Context) docsRun
}

type docsRun struct {
	document string
	// graphRows are the graph open's existing lock targets in this run's fixture.
	graphRows []docsRowLock
	made      graphstore.Node
	block     graphstore.Node
	write     func() error
}

var (
	docsOwnerStatement = store.OwnerLockStatement
)

const (
	// docsGraphOpenStatement takes the batch's gates and node heads before its queued statements.
	docsGraphOpenStatement = "select public.graph_tx_open("
	// document's document_block_versions row (refs' queueStand), its first queued statement
	// after the graph open.
	docsStandStatement = "insert into document_block_versions (artifact_id, version, store_version, windows_owed_at)"
	// document_block_versions row, its first queued statement after the graph open (lockSettlementFence).
	docsSettlementFenceStatement = "select 1 from document_block_versions where artifact_id = $1 for no key update"
	docsNodeStatement            = "insert into graph_nodes ("
	docsBlockRowStatement        = "insert into document_blocks ("
	docsAskRowStatement          = "insert into asks ("
	docsEventStatement           = "with appended as ( insert into events ("
	docsTupleStatement           = "with written as ("
	docsPlainTupleStatement      = "insert into graph_tuples ("
	docsCursorStatement          = "insert into block_index_event_cursors (build_commit,"
	docsMarkingStatement         = "with held as ( select b.artifact_id from document_block_versions b"
	docsCommentRowStatement      = "update comments c set node_kind"
)

func (r *docsWriterRig) tick() docsWriter {
	return docsWriter{
		name: "indexOwedDocument",
		steps: []docsStep{
			r.ownerStep(),
			docsGraphOpenStep(true),
			{
				name: "the revision fence", order: docsFenceStep,
				hold: holdFenceRow, at: docsStandStatement,
				takes: []docsTableLock{{"document_block_versions", docsRowExclusiveMode}},
			},
			docsBlockNodesStep(),
			docsBlockRowsStep("the block nodes"),
			{
				name: "the block index's tuple append", order: docsTupleStep, fenced: true,
				hold: holdDocsTableWrites("graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			slug := r.fresh("lock-steps-owed")
			document := createOwedDocument(t, r.database, r.service, "CORE-1", "", slug, "# "+slug+"\n\nA paragraph the tick indexes.\n", "")
			settle(t, r.database, document)
			r.recordEvent(t, ctx, "artifact.created", map[string]any{"artifact": map[string]any{"id": document}})
			r.awaitDurable(t, document)
			return docsRun{document: document, graphRows: r.readyGraphOpen(t, ctx, document), write: func() error {
				indexed, liveAhead, err := r.service.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil)
				if err != nil {
					return err
				}
				if !indexed || liveAhead {
					return fmt.Errorf("the tick answered indexed=%v live-ahead=%v, want the document indexed", indexed, liveAhead)
				}
				return nil
			}}
		},
	}
}

func (r *docsWriterRig) tickEvents() docsWriter {
	awaitHorizon := func(t *testing.T, ctx context.Context) {
		t.Helper()
		awaited, cancel := context.WithTimeout(ctx, storeStepWait)
		defer cancel()
		if _, err := r.service.blockIndexHorizon().Await(awaited); err != nil {
			t.Fatalf("await the event log's safe horizon: %v", err)
		}
	}
	return docsWriter{
		name: "readEventsAfterCursor",
		steps: []docsStep{
			r.ownerStep(),
			docsGraphOpenStep(false),
			{
				name: "the event cursor", order: docsCursorStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
					holdDocsRow(t, ctx, holder, `select 1 from block_index_event_cursors where build_commit = $1 for update`, "")
				},
				at:    docsCursorStatement,
				takes: []docsTableLock{{"block_index_event_cursors", docsRowExclusiveMode}},
				rows:  func(docsRun) []docsRowLock { return []docsRowLock{{"block_index_event_cursors", ""}} },
			},
			{
				name: "the revision fence", order: docsFenceStep,
				hold: holdFenceRow, at: docsMarkingStatement,
				takes: []docsTableLock{{"document_block_versions", docsRowShareMode}, {"document_block_versions", docsRowExclusiveMode}},
			},
			{
				name: "the comment's node", order: docsNodeStep, fenced: true,
				hold: holdDocsNewNode, at: docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			},
			{
				name: "the comment's tuples", order: docsTupleStep, fenced: true,
				hold: holdDocsTableWrites("graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			},
			{
				name: "the comment's row", order: docsProjectionStep, names: "the comment's node", fenced: true,
				hold: holdDocsTableWrites("comments"), at: docsCommentRowStatement,
				takes: []docsTableLock{{"comments", docsRowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			awaitHorizon(t, ctx)
			if _, _, err := r.service.readEventsAfterCursor(ctx, &BlockIndexTick{}); err != nil {
				t.Fatalf("read the events before the run's: %v", err)
			}
			slug := r.fresh("lock-steps-unseen")
			document := createOwedDocument(t, r.database, r.service, "CORE-1", "", slug, "# "+slug+"\n\nA paragraph the release before wrote.\n", "")
			settle(t, r.database, document)
			r.recordEvent(t, ctx, "artifact.created", map[string]any{"artifact": map[string]any{"id": document}})
			author := model.Actor{Kind: "user", ID: r.fresh("lock-steps-commenter")}
			encoded, err := json.Marshal(author)
			if err != nil {
				t.Fatalf("encode the comment's author: %v", err)
			}
			var comment string
			var createdAt time.Time
			if err := r.database.Pool.QueryRow(ctx, `
				insert into comments (issue_key, author, body) values ('CORE-1', $1, 'A remark the release before wrote.')
				returning id::text, created_at
			`, encoded).Scan(&comment, &createdAt); err != nil {
				t.Fatalf("write a comment as the release before writes one: %v", err)
			}
			r.recordEvent(t, ctx, "comment.created", map[string]any{"id": comment, "issue_key": "CORE-1", "author": author})
			r.awaitDurable(t, document)
			awaitHorizon(t, ctx)
			return docsRun{
				document: document,
				made: graphstore.Node{
					Kind: graphstore.KindComment, ID: comment, Supertag: graphstore.KindComment,
					Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
					MadeAt: createdAt, MadeBy: author, SourceEvent: graphstore.NoEvent,
				},
				write: func() error {
					var tick BlockIndexTick
					if _, _, err := r.service.readEventsAfterCursor(ctx, &tick); err != nil {
						return err
					}
					if tick.Marked != 1 || tick.Comments != 1 {
						return fmt.Errorf("the tick marked %d document(s) and wrote %d comment(s), want the run's one of each", tick.Marked, tick.Comments)
					}
					return nil
				},
			}
		},
	}
}

func (r *docsWriterRig) settledVersion() docsWriter {
	return docsWriter{
		name: "commitVersion",
		steps: []docsStep{
			r.ownerStep(),
			docsGraphOpenStep(true),
			settlementFenceStep(),
			docsBlockNodesStep(),
			docsBlockRowsStep("the block nodes"),
			docsEventAppendStep(),
			{
				name: "the block index's tuple append", order: docsTupleStep, caused: true, fenced: true,
				hold: holdDocsTableWrites("graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			paragraph := r.fresh("A paragraph the settlement versions, number")
			if _, err := joinedApplyOps(r.service, r.versioned, []model.EditOp{{Op: "insert", After: "end", Markdown: paragraph + "."}},
				model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatalf("edit the versioned document: %v", err)
			}
			r.awaitDurable(t, r.versioned)
			versions := r.versionCount(t, r.versioned)
			return docsRun{document: r.versioned, graphRows: r.readyGraphOpen(t, ctx, r.versioned), write: func() error {
				if err := r.settle(ctx, r.versioned); err != nil {
					return err
				}
				if now, err := r.versionsOf(ctx, r.versioned); err != nil || now != versions+1 {
					return fmt.Errorf("the settlement left %d versions (%v), want the %d before it and its own", now, err, versions)
				}
				return nil
			}}
		},
	}
}

func (r *docsWriterRig) settledAsk() docsWriter {
	return docsWriter{
		name: "appendEvents",
		steps: []docsStep{
			r.ownerStep(),
			docsGraphOpenStep(true),
			settlementFenceStep(),
			askNodeStep(),
			askerNodeStep(),
			askRowStep(),
			docsEventAppendStep(),
			{
				name: "the tuple append", order: docsTupleStep, caused: true, fenced: true,
				hold: holdDocsTableWrites("graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			session := r.fresh("lock-steps-asker")
			block := r.fresh("lock-ask")
			asker := model.Actor{Kind: "session", ID: session}
			r.editAsVersion(t, ctx, r.asked, asker, askBlockMarkdown(block))
			r.awaitDurable(t, r.asked)
			versions := r.versionCount(t, r.asked)
			return docsRun{
				document:  r.asked,
				graphRows: r.readyGraphOpen(t, ctx, r.asked),
				made:      graphstore.SessionNode(session, asker, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					if err := r.settle(ctx, r.asked); err != nil {
						return err
					}
					if now, err := r.versionsOf(ctx, r.asked); err != nil || now != versions {
						return fmt.Errorf("the settlement left %d versions (%v), want the %d before it: it was to open the ask and write no version", now, err, versions)
					}
					return r.askOpenedAndCaused(ctx, r.asked, session, block)
				},
			}
		},
	}
}

func (r *docsWriterRig) settledAskAndVersion() docsWriter {
	return docsWriter{
		name: "appendEvents beside commitVersion",
		steps: []docsStep{
			r.ownerStep(),
			docsGraphOpenStep(true),
			settlementFenceStep(),
			askNodeStep(),
			askerNodeStep(),
			askRowStep(),
			{
				name: "the ask block's node", order: docsNodeStep, fenced: true,
				hold: holdDocsBlockNode, at: docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			},
			docsBlockRowsStep("the ask block's node"),
			docsEventAppendStep(),
			{
				name: "the block index's tuple append", order: docsTupleStep, caused: true, fenced: true,
				hold: holdDocsTableWrites("graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			session := r.fresh("lock-steps-asker")
			block := r.fresh("lock-ask")
			asker := model.Actor{Kind: "session", ID: session}
			if _, err := joinedApplyOps(r.service, r.askedLive, []model.EditOp{{Op: "insert", After: "end", Markdown: askBlockMarkdown(block)}},
				asker, nil); err != nil {
				t.Fatalf("write ask block %s as %s: %v", block, session, err)
			}
			r.awaitDurable(t, r.askedLive)
			versions := r.versionCount(t, r.askedLive)
			at := time.Now().UTC()
			return docsRun{
				document:  r.askedLive,
				graphRows: r.readyGraphOpen(t, ctx, r.askedLive),
				made:      graphstore.SessionNode(session, asker, at, graphstore.NoEvent),
				block: graphstore.Node{
					Kind: refs.BlockNodeKind, ID: r.askedLiveRefKey + "#" + block, Supertag: refs.BlockSupertag,
					Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
					MadeAt: at, MadeBy: asker, SourceEvent: graphstore.NoEvent,
				},
				write: func() error {
					if err := r.settle(ctx, r.askedLive); err != nil {
						return err
					}
					if now, err := r.versionsOf(ctx, r.askedLive); err != nil || now != versions+1 {
						return fmt.Errorf("the settlement left %d versions (%v), want the %d before it and its own", now, err, versions)
					}
					return r.askOpenedAndCaused(ctx, r.askedLive, session, block)
				},
			}
		},
	}
}

func askBlockMarkdown(block string) string {
	return ":::ask{#" + block + " urgency=\"high\" multiple=\"false\"}\n" +
		"Which transport does " + block + " take?\n\n- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n"
}

func (r *docsWriterRig) askOpenedAndCaused(ctx context.Context, document, session, block string) error {
	var caused int64
	if err := r.database.Pool.QueryRow(ctx, `
		select n.source_event from asks a
		join graph_nodes n on n.kind = $3 and n.id = $2
		where a.block_artifact_id = $1 and a.block_id = $4
	`, document, session, graphstore.KindSession, block).Scan(&caused); err != nil {
		return fmt.Errorf("read the ask of block %s and its asker's node: %w", block, err)
	}
	if caused == graphstore.NoEvent {
		return fmt.Errorf("the asker's node of block %s is still at the sentinel: appendEvents moved nothing", block)
	}
	return nil
}

func (r *docsWriterRig) ownerStep() docsStep {
	return docsStep{
		name: "the owner lock", order: docsOwnerStep,
		hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
			t.Helper()
			if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
				t.Fatalf("hold issue CORE-1's owner lock: %v", err)
			}
		},
		at: docsOwnerStatement,
	}
}

// docsGraphOpenStep is the graph protocol's preamble, after the owner lock and before the
// queued writes: gates, then heads, then the transaction identity. A document's gate is held
// as a row; the event read names only new, document-free nodes, so its heads table is held.
func docsGraphOpenStep(document bool) docsStep {
	step := docsStep{
		name: "the graph open", order: docsGraphStep,
		hold: holdDocsTableWrites("graph_node_heads"), at: docsGraphOpenStatement,
		takes: []docsTableLock{{"graph_node_heads", docsRowExclusiveMode}, {"graph_transactions", docsRowExclusiveMode}},
		rows:  func(run docsRun) []docsRowLock { return run.graphRows },
	}
	if document {
		step.hold = func(t *testing.T, ctx context.Context, holder pgx.Tx, run docsRun) {
			t.Helper()
			holdDocsRow(t, ctx, holder, `
				select 1 from graph_document_gates
				where document_id = (select ref_key from artifacts where id = $1::uuid)
				for update
			`, run.document)
		}
		step.takes = append(step.takes, docsTableLock{"graph_document_gates", docsRowShareMode})
	}
	return step
}

// readyGraphOpen names the existing rows this fixture's open takes. Each settlement claims
// copied_from for every indexed ask block, even a block that is no copy; nodes names the
// additional heads a writer takes, such as the blocks it changes or deletes and the ask whose
// state it writes. New heads are invisible to rowsLocked. The tick's fixture has no gate yet,
// so seed its lock target too: without it, the open's insert is invisible to that row check.
func (r *docsWriterRig) readyGraphOpen(t *testing.T, ctx context.Context, document string, nodes ...store.GraphNode) []docsRowLock {
	t.Helper()
	if _, err := r.database.Pool.Exec(ctx, `
		insert into graph_document_gates (document_id)
		select ref_key from artifacts where id = $1::uuid
		on conflict do nothing
	`, document); err != nil {
		t.Fatalf("ready the graph gate of %s: %v", document, err)
	}
	kinds, ids := make([]string, len(nodes)), make([]string, len(nodes))
	for index, node := range nodes {
		kinds[index], ids[index] = node.Kind, node.ID
	}
	rows, err := r.database.Pool.Query(ctx, `
		select 'graph_document_gates', ref_key from artifacts where id = $1::uuid
		union all
		select 'graph_node_heads', h.kind || ', ' || h.id
		from document_blocks b join graph_node_heads h on h.kind = b.node_kind and h.id = b.node_address
		where b.artifact_id = $1::uuid and b.type = 'ask'
		union
		select 'graph_node_heads', h.kind || ', ' || h.id
		from unnest($2::text[], $3::text[]) n(kind, id)
		join graph_node_heads h on h.kind = n.kind and h.id = n.id
		order by 1, 2
	`, document, kinds, ids)
	if err != nil {
		t.Fatalf("read the graph open's lock targets for %s: %v", document, err)
	}
	locked, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (docsRowLock, error) {
		var lock docsRowLock
		err := row.Scan(&lock.table, &lock.key)
		return lock, err
	})
	if err != nil {
		t.Fatalf("read the graph open's lock targets for %s: %v", document, err)
	}
	return locked
}

// blockGraphNodes names the block heads of the fixture subtree a writer changes or deletes.
// It walks only that subtree, not every block the document holds.
func (r *docsWriterRig) blockGraphNodes(t *testing.T, ctx context.Context, document string, root *pmdoc.Node) []store.GraphNode {
	t.Helper()
	var refKey string
	if err := r.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, document).Scan(&refKey); err != nil {
		t.Fatalf("read the graph address of document %s: %v", document, err)
	}
	var nodes []store.GraphNode
	pmdoc.Walk(root, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			nodes = append(nodes, store.GraphNode{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(refKey, id)})
		}
		return true
	})
	return nodes
}

// settlementFenceStep is the document's fence row, which a settlement takes after its graph
// open and before its queued writes (lockSettlementFence). Its first version left the row
// present, so it is held as a row.
func settlementFenceStep() docsStep {
	return docsStep{
		name: "the revision fence", order: docsFenceStep,
		hold: holdFenceRow, at: docsSettlementFenceStatement,
		takes: []docsTableLock{{"document_block_versions", docsRowShareMode}},
	}
}

func askNodeStep() docsStep {
	return docsStep{
		name: "the ask's node", order: docsNodeStep, fenced: true,
		hold: holdDocsTableWrites("graph_nodes"), at: docsNodeStatement,
		takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
	}
}

func askRowStep() docsStep {
	return docsStep{
		name: "the ask's row", order: docsProjectionStep, names: "the ask's node", fenced: true,
		hold: holdDocsTableWrites("asks"), at: docsAskRowStatement,
		takes: []docsTableLock{{"asks", docsRowExclusiveMode}},
	}
}

func askerNodeStep() docsStep {
	return docsStep{
		name: "the asker's node", order: docsNodeStep, fenced: true,
		hold: holdDocsNewNode, at: docsNodeStatement,
		takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
	}
}

func docsBlockNodesStep() docsStep {
	return docsStep{
		name: "the block nodes", order: docsNodeStep, fenced: true,
		hold: holdDocsTableWrites("graph_nodes"), at: docsNodeStatement,
		takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
	}
}

func docsBlockRowsStep(names string) docsStep {
	return docsStep{
		name: "the block rows", order: docsProjectionStep, names: names, fenced: true,
		hold: holdDocsTableWrites("document_blocks"), at: docsBlockRowStatement,
		takes: []docsTableLock{{"document_blocks", docsRowExclusiveMode}},
	}
}

func docsEventAppendStep() docsStep {
	return docsStep{
		name: "the event", order: docsEventStep,
		hold: holdDocsTableWrites("events"), at: docsEventStatement,
		takes: []docsTableLock{{"events", docsRowExclusiveMode}},
	}
}

func holdDocsRow(t *testing.T, ctx context.Context, holder pgx.Tx, statement, key string) {
	t.Helper()
	tag, err := holder.Exec(ctx, statement, key)
	if err != nil {
		t.Fatalf("hold the row %s with %q: %v", key, statement, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("hold the row %s with %q: it locked %d rows, want one", key, statement, tag.RowsAffected())
	}
}

func holdFenceRow(t *testing.T, ctx context.Context, holder pgx.Tx, run docsRun) {
	t.Helper()
	holdDocsRow(t, ctx, holder, `select 1 from document_block_versions where artifact_id = $1::uuid for no key update`, run.document)
}

func holdDocsTableWrites(table string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run docsRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
		t.Helper()
		if _, err := holder.Exec(ctx, "lock table "+table+" in share mode"); err != nil {
			t.Fatalf("hold the writes of %s: %v", table, err)
		}
	}
}

func holdDocsNewNode(t *testing.T, ctx context.Context, holder pgx.Tx, run docsRun) {
	t.Helper()
	if err := graphstore.Write(ctx, holder, []graphstore.Node{run.made}, nil); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", run.made.Kind, run.made.ID, err)
	}
}

func holdDocsBlockNode(t *testing.T, ctx context.Context, holder pgx.Tx, run docsRun) {
	t.Helper()
	if err := graphstore.Write(ctx, holder, []graphstore.Node{run.block}, nil); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", run.block.Kind, run.block.ID, err)
	}
}

func requireTheDocsOrderAdmits(t *testing.T, writer docsWriter) {
	t.Helper()
	position := make(map[string]int, len(writer.steps))
	event, fence := -1, -1
	for index, step := range writer.steps {
		position[step.name] = index
		switch step.order {
		case docsEventStep:
			event = index
		case docsFenceStep:
			fence = index
		}
	}
	named := func(step docsStep, name string, want docsOrderStep, fallback int) (int, bool) {
		if name == "" {
			return fallback, true
		}
		at, listed := position[name]
		if !listed || writer.steps[at].order != want {
			t.Errorf("%s's %s names %q, which is no step of its kind", writer.name, step.name, name)
			return 0, false
		}
		return at, true
	}
	for index, step := range writer.steps {
		if step.order == docsOwnerStep && index != 0 {
			t.Errorf("%s takes %s as its step %d: it comes first", writer.name, step.name, index+1)
		}
		if step.order == docsGraphStep && index != 0 && (index != 1 || writer.steps[0].order != docsOwnerStep) {
			t.Errorf("%s takes %s as its step %d: it comes first but for the owner lock", writer.name, step.name, index+1)
		}
		if step.order == docsCursorStep {
			for _, earlier := range writer.steps[:index] {
				if earlier.order != docsOwnerStep && earlier.order != docsGraphStep {
					t.Errorf("%s takes %s after %s: it comes first but for the owner lock and graph open", writer.name, step.name, earlier.name)
				}
			}
		}
		if step.order == docsProjectionStep && step.names != "" {
			if node, ok := named(step, step.names, docsNodeStep, -1); ok && node > index {
				t.Errorf("%s takes %s before %s, the node its foreign key names", writer.name, step.name, step.names)
			}
		}
		if step.caused {
			if cause, ok := named(step, step.cause, docsEventStep, event); ok && (cause < 0 || cause > index) {
				t.Errorf("%s takes %s, whose tuples carry its event, before it appends that event", writer.name, step.name)
			}
		}
		if step.fenced {
			if guard, ok := named(step, step.fence, docsFenceStep, fence); ok && (guard < 0 || guard > index) {
				t.Errorf("%s takes %s, which the revision fence guards, before it takes the fence's document_block_versions row", writer.name, step.name)
			}
		}
	}
}

func requireEachDocsStepIsWaitedAtInTurn(t *testing.T, ctx context.Context, rig *docsWriterRig, writer docsWriter) {
	t.Helper()
	first := map[docsTableLock]int{}
	for position, step := range writer.steps {
		for _, lock := range step.takes {
			if _, taken := first[lock]; !taken {
				first[lock] = position
			}
		}
	}
	for index, step := range writer.steps {
		run := writer.ready(t, ctx)
		holder, release := rig.beginHolder(t, ctx)
		step.hold(t, ctx, holder, run)
		done := make(chan error, 1)
		go func() { done <- run.write() }()
		backend := rig.queuedBackend(t, ctx, holder, done, writer.name+" held at "+step.name)

		running := rig.runningStatement(t, ctx, backend)
		held := rig.locksHeld(t, ctx, backend)
		t.Logf("held at %s, %s waits at: %s", step.name, writer.name, running)
		t.Logf("held at %s, %s holds: %v", step.name, writer.name, held)
		if !strings.HasPrefix(running, docsNormalizedStatement(step.at)) {
			t.Errorf("%s held at %s waits at %q, which is not the statement that takes %s (%q)",
				writer.name, step.name, running, step.name, step.at)
		}
		for position, other := range writer.steps {
			for _, lock := range other.takes {
				if first[lock] != position || position == index {
					continue
				}
				switch {
				case position < index && !slices.Contains(held, lock):
					t.Errorf("%s held at %s holds no %s, which %s takes, an earlier step: it reached %s before it took %s (it holds %v)",
						writer.name, step.name, lock, other.name, step.name, other.name, held)
				case position > index:
					if !docsParseTimeMode(lock.mode) && slices.Contains(held, lock) {
						t.Errorf("%s held at %s already holds %s, which %s takes, a later step: it took %s before %s (it holds %v)",
							writer.name, step.name, lock, other.name, other.name, step.name, held)
					}
					if locked := rig.rowsLocked(t, ctx, backend, []string{lock.table}); len(locked) > 0 {
						t.Errorf("%s held at %s has locked %v, which %s takes, a later step: it took %s before %s",
							writer.name, step.name, locked, other.name, other.name, step.name)
					}
				}
			}
		}
		if locked := rig.rowsLocked(t, ctx, backend, []string{"projects"}); len(locked) > 0 {
			t.Errorf("%s held at %s has locked %v: it took the project of its event, which an issue's event does not name",
				writer.name, step.name, locked)
		}
		if step.order == docsFenceStep {
			rig.requireNothingBetweenTheStepsAndTheFence(t, ctx, writer, run, index, backend, held)
		}
		release()
		if err := testwait.Receive(t, writer.name+" to finish after being let go at "+step.name, done); err != nil {
			t.Fatalf("%s, once let go at %s: %v", writer.name, step.name, err)
		}
		storetest.RequireNoMarkedCause(t, rig.database, writer.name+" let go at "+step.name)
	}
}

func docsParseTimeMode(mode string) bool {
	return mode == docsRowShareMode || mode == docsRowExclusiveMode
}

// it waits on the row, and to nothing more. A settlement and the tick's owed-document pass take
// the fence after their graph open; the tick's event read takes it after its event cursor row.
// A lock the write holds there that none of those steps takes is one it took between the step
// before the fence and the fence, and the failure names it. It reads both kinds of lock: the table
// locks the transaction holds of a mode a statement asks for when it runs (docsParseTimeMode),
// and the rows it has taken (rowsLocked), each of which has to be a row a step before the fence
// names (docsStep.rows),
func (r *docsWriterRig) requireNothingBetweenTheStepsAndTheFence(t *testing.T, ctx context.Context, writer docsWriter, run docsRun, index int, backend uint32, held []docsTableLock) {
	t.Helper()
	step := writer.steps[index]
	before := "the start of its transaction"
	if index > 0 {
		before = writer.steps[index-1].name
	}
	taken := map[docsTableLock]bool{}
	for _, earlier := range writer.steps[:index+1] {
		for _, lock := range earlier.takes {
			taken[lock] = true
		}
	}
	var named []docsRowLock
	for _, earlier := range writer.steps[:index] {
		if earlier.rows != nil {
			named = append(named, earlier.rows(run)...)
		}
	}
	declared := map[string]bool{}
	for previous := index - 1; previous >= 0; previous-- {
		if writer.steps[previous].order != docsFenceStep {
			continue
		}
		for _, earlier := range writer.steps[previous:index] {
			for _, lock := range earlier.takes {
				declared[lock.table] = true
			}
		}
		break
	}
	var tables []string
	for _, lock := range held {
		if !slices.Contains(tables, lock.table) {
			tables = append(tables, lock.table)
		}
		if !taken[lock] && !docsParseTimeMode(lock.mode) {
			t.Errorf("%s held at %s holds %s, which neither %s nor a step before it takes: it took that lock between %s and %s, which it takes right after %s (it holds %v)",
				writer.name, step.name, lock, step.name, before, step.name, before, held)
		}
	}
	locked := r.rowsLocked(t, ctx, backend, tables)
	t.Logf("held at %s, %s has locked: %v", step.name, writer.name, locked)
	for _, row := range locked {
		if !slices.Contains(named, row) && !declared[row.table] {
			t.Errorf("%s held at %s has locked %s, which no step before it locks: it took that lock between %s and %s, which it takes right after %s (it has locked %v)",
				writer.name, step.name, row, before, step.name, before, locked)
		}
	}
}

type docsWriterRig struct {
	database        *store.Store
	service         *Service
	versioned       string
	asked           string
	askedLive       string
	askedLiveRefKey string
	named           int
}

func newDocsWriterRig(t *testing.T) *docsWriterRig {
	t.Helper()
	database, service := blockIndexService(t)
	rig := &docsWriterRig{database: database, service: service}
	rig.versioned = writeDocumentThroughTheRequestPath(t, service, database, "lock-steps-versioned", "# Versioned\n\nThe first paragraph.\n")
	rig.asked = writeDocumentThroughTheRequestPath(t, service, database, "lock-steps-asked", "# Asked\n\nThe first paragraph.\n")
	rig.askedLive = writeDocumentThroughTheRequestPath(t, service, database, "lock-steps-asked-live", "# Asked live\n\nThe first paragraph.\n")
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, rig.askedLive).Scan(&rig.askedLiveRefKey); err != nil {
		t.Fatalf("read the ref_key of %s: %v", rig.askedLive, err)
	}
	for _, document := range []string{rig.versioned, rig.asked, rig.askedLive} {
		rig.awaitDurable(t, document)
		if err := rig.settle(ctx, document); err != nil {
			t.Fatalf("settle the seed of %s: %v", document, err)
		}
	}
	return rig
}

func (r *docsWriterRig) fresh(prefix string) string {
	r.named++
	return fmt.Sprintf("%s-%d", prefix, r.named)
}

func (r *docsWriterRig) awaitDurable(t *testing.T, document string) {
	t.Helper()
	awaitRoomAppends(t, r.service, document, "reach persistence", r.service.waitForPendingUpdates)
	awaitRoomAppends(t, r.service, document, "become durable", r.service.waitForDurableAppends)
}

func (r *docsWriterRig) settle(ctx context.Context, document string) error {
	state := r.service.room(document)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	return r.service.settleRoomWithin(ctx, document, generation, false).err
}

func (r *docsWriterRig) recordEvent(t *testing.T, ctx context.Context, kind string, payload map[string]any) int64 {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the %s event's payload: %v", kind, err)
	}
	var event int64
	if err := pgx.BeginFunc(ctx, r.database.Pool, func(tx pgx.Tx) error {
		event, err = documentEvent(ctx, tx, kind, encoded)
		return err
	}); err != nil {
		t.Fatalf("record the %s event: %v", kind, err)
	}
	return event
}

func (r *docsWriterRig) editAsVersion(t *testing.T, ctx context.Context, document string, actor model.Actor, markdown string) {
	t.Helper()
	tx, err := r.service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the edit: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := r.service.Join(ctx, tx)
	defer ledger.Discard()
	if edit, err := r.service.ApplyOps(joined, document, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, actor, nil); err != nil || !edit.Changed {
		t.Fatalf("edit %s as %s (changed %v): %v", document, actor.ID, edit.Changed, err)
	}
	written, err := r.service.SnapshotVersion(joined, document, actor)
	if err != nil || !written.Wrote {
		t.Fatalf("version the edit of %s (wrote %v): %v", document, written.Wrote, err)
	}
	payload, err := json.Marshal(map[string]any{"artifact_id": document, "version": map[string]any{"number": written.Version.Number}})
	if err != nil {
		t.Fatalf("encode the version event's payload: %v", err)
	}
	event := appendDocumentEvent(t, ctx, tx, "artifact.version", payload)
	if err := causeInWritePhase(joined, tx, written.Blocks, event); err != nil {
		t.Fatalf("append what the version's block index stated: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}
}

func (r *docsWriterRig) versionCount(t *testing.T, document string) int {
	t.Helper()
	versions, err := r.versionsOf(context.Background(), document)
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

func (r *docsWriterRig) versionsOf(ctx context.Context, document string) (int, error) {
	var versions int
	if err := r.database.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, document).Scan(&versions); err != nil {
		return 0, fmt.Errorf("count the versions of %s: %w", document, err)
	}
	return versions, nil
}

func (r *docsWriterRig) beginHolder(t *testing.T, ctx context.Context) (pgx.Tx, func()) {
	t.Helper()
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a holder: %v", err)
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = holder.Rollback(context.Background())
	}
	testcleanup.Add(t, release)
	return holder, release
}

func (r *docsWriterRig) queuedBackend(t *testing.T, ctx context.Context, holder pgx.Tx, done <-chan error, what string) uint32 {
	t.Helper()
	return testwait.Until(t, what+" to queue behind the holder", func() (uint32, bool) {
		select {
		case err := <-done:
			t.Fatalf("%s finished without waiting there: %v", what, err)
		default:
		}
		rows, err := holder.Query(ctx, `
			select distinct pid from pg_locks
			where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))`)
		if err != nil {
			t.Fatalf("%s: read who waits on the holder: %v", what, err)
		}
		waiting, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("%s: read who waits on the holder: %v", what, err)
		}
		switch len(waiting) {
		case 0:
			return 0, false
		case 1:
			return waiting[0], true
		}
		statements := make([]string, len(waiting))
		for index, pid := range waiting {
			statements[index] = fmt.Sprintf("%d: %s", pid, r.runningStatement(t, ctx, pid))
		}
		t.Fatalf("%s: %d backends wait on the holder, want the write's alone: %v", what, len(waiting), statements)
		return 0, false
	})
}

var docsStatementSpace = regexp.MustCompile(`\s+`)

func docsNormalizedStatement(statement string) string {
	return strings.TrimSpace(docsStatementSpace.ReplaceAllString(strings.ToLower(statement), " "))
}

func (r *docsWriterRig) runningStatement(t *testing.T, ctx context.Context, backend uint32) string {
	t.Helper()
	var query string
	if err := r.database.Pool.QueryRow(ctx,
		`select query from pg_stat_activity where pid = $1`, backend).Scan(&query); err != nil {
		t.Fatalf("read the statement backend %d runs: %v", backend, err)
	}
	return docsNormalizedStatement(query)
}

func (r *docsWriterRig) locksHeld(t *testing.T, ctx context.Context, backend uint32) []docsTableLock {
	t.Helper()
	rows, err := r.database.Pool.Query(ctx, `
		select distinct c.relname::text, l.mode from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.granted and l.locktype = 'relation' and c.relkind in ('r', 'p')
			and l.mode <> 'AccessShareLock'
		order by 1, 2`, backend)
	if err != nil {
		t.Fatalf("read the locks backend %d holds: %v", backend, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (docsTableLock, error) {
		var lock docsTableLock
		err := row.Scan(&lock.table, &lock.mode)
		return lock, err
	})
	if err != nil {
		t.Fatalf("read the locks backend %d holds: %v", backend, err)
	}
	return held
}

func (r *docsWriterRig) rowsLocked(t *testing.T, ctx context.Context, backend uint32, tables []string) []docsRowLock {
	t.Helper()
	var xid *string
	if err := r.database.Pool.QueryRow(ctx,
		`select backend_xid::text from pg_stat_activity where pid = $1`, backend).Scan(&xid); err != nil {
		t.Fatalf("read the transaction id of backend %d: %v", backend, err)
	}
	if xid == nil {
		return nil
	}
	var locked []docsRowLock
	for _, table := range tables {
		rows, err := r.database.Pool.Query(ctx, `
			select a.attname::text from pg_index i
			join pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey)
			where i.indrelid = $1::text::regclass and i.indisprimary
			order by array_position(i.indkey::int2[], a.attnum)`, table)
		if err != nil {
			t.Fatalf("read the primary key of %s: %v", table, err)
		}
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the primary key of %s: %v", table, err)
		}
		key := "locked.ctid::text"
		if len(columns) > 0 {
			for index, column := range columns {
				columns[index] = "locked." + pgx.Identifier{column}.Sanitize()
			}
			key = "concat_ws(', ', " + strings.Join(columns, ", ") + ")"
		}
		rows, err = r.database.Pool.Query(ctx, "select "+key+" from "+pgx.Identifier{table}.Sanitize()+
			" locked where locked.xmax::text = $1 order by 1", *xid)
		if err != nil {
			t.Fatalf("read the rows of %s backend %d has locked: %v", table, backend, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the rows of %s backend %d has locked: %v", table, backend, err)
		}
		if len(keys) == 0 {
			continue
		}
		shared := r.keySharedRows(t, ctx, table, key, *xid)
		for _, key := range keys {
			if !shared[key] {
				locked = append(locked, docsRowLock{table: table, key: key})
			}
		}
	}
	return locked
}

func (r *docsWriterRig) keySharedRows(t *testing.T, ctx context.Context, table, key, xid string) map[string]bool {
	t.Helper()
	probe, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe of the rows of %s: %v", table, err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	rows, err := probe.Query(ctx, "select "+key+" from "+pgx.Identifier{table}.Sanitize()+
		" locked where locked.xmax::text = $1 for no key update of locked skip locked", xid)
	if err != nil {
		t.Fatalf("probe the rows of %s for a key share alone: %v", table, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("probe the rows of %s for a key share alone: %v", table, err)
	}
	shared := make(map[string]bool, len(keys))
	for _, key := range keys {
		shared[key] = true
	}
	return shared
}
