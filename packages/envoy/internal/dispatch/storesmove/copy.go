package storesmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// mover is one move's settings, as Options gives them with each zero taken to its default, and
// the attempts each batch of the copy makes, BatchAttempts, which a test of this package lowers.
type mover struct {
	batch, stopAfter, swapAttempts, batchAttempts int
}

func newMover(options Options) mover {
	m := mover{batch: options.Batch, stopAfter: options.StopAfter, swapAttempts: options.SwapAttempts, batchAttempts: BatchAttempts}
	if m.batch <= 0 {
		m.batch = DefaultBatch
	}
	if m.swapAttempts <= 0 {
		m.swapAttempts = SwapAttempts
	}
	return m
}

// copy is the move's copy, before its swap: for each store in turn, the tuples of its table that
// the record does not hold, in the order of their seq, m.batch at a time, each batch in a
// transaction of its own (copyBatch) that commits its tuples, their node rows and their record
// together, so a move that stops after any batch leaves no tuple a later move copies again. Each
// batch's transaction is a graph transaction of its own, which its one write opens with every node
// the batch writes and every from-end it appends from (writeBatch). It takes no table lock beyond
// its reads and its inserts. A tuple that commits below a seq the copy has passed is the swap's to
// move. It answers how many tuples it moved, in how many batches, and how many attempts of a batch
// gave up waiting for a lock (copyCommitted), and ErrStopped right after the commit of the
// m.stopAfter-th batch.
func (m mover) copy(ctx context.Context, conn *pgx.Conn) (copied, batches, gaveUp int, err error) {
	for _, old := range oldStores {
		var after int64
		for {
			moved, last, attemptsGaveUp, err := m.copyCommitted(ctx, conn, old, after)
			gaveUp += attemptsGaveUp
			if err != nil {
				return copied, batches, gaveUp, err
			}
			if moved == 0 {
				break
			}
			copied += moved
			batches++
			after = last
			if m.stopAfter > 0 && batches >= m.stopAfter {
				return copied, batches, gaveUp, fmt.Errorf("%w: %d batches of at most %d tuples, %d tuples", ErrStopped, batches, m.batch, copied)
			}
		}
	}
	return copied, batches, gaveUp, nil
}

// copyCommitted runs one batch of the copy (copyAttempt) and commits it, and answers how many it
// moved, the seq of the last, and how many of its attempts gave up. Each attempt bounds every lock
// wait of the batch, the wait for each head its open takes among them, by swapLockTimeout, as each
// attempt of the swap bounds its own, so a transaction that holds the head of a node the batch
// declares holds the batch up no longer than one request holds its row locks. An attempt that
// gives up (SQLSTATE 55P03) rolls back whole, so none of its tuples and none of their record
// commit, pauses SwapPause, holding nothing, and the batch runs again as a new transaction, which
// takes its heads in the same order, the open's (graph_tx_open sorts them). Once m.batchAttempts
// attempts have given up, it fails the move with a *HeadHeldError naming the heads the batch
// declared that another backend's running transaction holds, and that backend.
func (m mover) copyCommitted(ctx context.Context, conn *pgx.Conn, old oldStore, after int64) (int, int64, int, error) {
	for attempt := 1; ; attempt++ {
		moved, last, heads, err := m.copyAttempt(ctx, conn, old, after)
		if !gaveUpWaiting(err) {
			return moved, last, attempt - 1, err
		}
		if attempt >= m.batchAttempts {
			return 0, 0, attempt, headHeld(ctx, conn, old, attempt, heads, err)
		}
		slog.Warn("dispatch: an attempt of a batch of the stores' copy gave up waiting for a lock; the boot runs the batch again",
			"store", old.name, "after", after, "attempt", attempt, "attempts", m.batchAttempts, "pause", SwapPause.String(), "error", err)
		select {
		case <-ctx.Done():
			return 0, 0, attempt, fmt.Errorf("the stores' copy: a batch of %s after %d attempts: %w", old.tuples, attempt, ctx.Err())
		case <-time.After(SwapPause):
		}
	}
}

// copyAttempt is one attempt of a batch of the copy (copyBatch), in a transaction of its own, begun
// on the move's own connection (store.BeginOn) under `set local lock_timeout`, in the form the
// swap's attempts take it, before any head is taken. It commits the batch, which seals the graph
// transaction the batch opened, or rolls back one that moved nothing, which opened none, or one
// that failed. It answers the heads the batch declared, for the error that names who holds them.
func (m mover) copyAttempt(ctx context.Context, conn *pgx.Conn, old oldStore, after int64) (int, int64, []store.GraphNode, error) {
	tx, err := store.BeginOn(ctx, conn, pgx.TxOptions{})
	if err != nil {
		return 0, 0, nil, fmt.Errorf("the stores' copy: begin a batch of %s: %w", old.tuples, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '`+strconv.FormatInt(swapLockTimeout.Milliseconds(), 10)+`ms'`); err != nil {
		return 0, 0, nil, fmt.Errorf("the stores' copy: bound the lock waits of a batch of %s: %w", old.tuples, err)
	}
	moved, last, heads, err := m.copyBatch(ctx, tx, old, after, nil)
	if err != nil || moved == 0 {
		return 0, 0, heads, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, heads, fmt.Errorf("the stores' copy: commit a batch of %s: %w", old.tuples, err)
	}
	return moved, last, heads, nil
}

// gaveUpWaiting is whether err is Postgres giving up a lock wait at its lock_timeout, as waited
// reads it for the swap.
func gaveUpWaiting(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable
}

// HeadHeldError is a batch of the copy whose every attempt gave up waiting for a lock, which fails
// the move and the boot. Held names each head the batch declared that a running transaction of
// another backend holds, and that backend; Err is the last attempt's give-up.
type HeadHeldError struct {
	// Tuples is the old table the batch copies from.
	Tuples   string
	Attempts int
	Held     []HeldHead
	Err      error
}

// HeldHead is one head of graph_node_heads, by its node's kind and id, that the backend PID holds
// in a running transaction, with that backend's application_name where pg_stat_activity gives one.
type HeldHead struct {
	Kind, ID        string
	PID             uint32
	ApplicationName string
}

func (e *HeadHeldError) Error() string {
	if len(e.Held) == 0 {
		return fmt.Sprintf("the stores' copy: a batch of %s gave up waiting for a lock on each of its %d attempts, and no head it declares "+
			"is held by a running transaction a read of graph_node_heads names (a head row its holder inserted stays unseen until it commits, "+
			"and a row more than one transaction locks names a multixact): %v", e.Tuples, e.Attempts, e.Err)
	}
	held := make([]string, len(e.Held))
	for index, head := range e.Held {
		held[index] = fmt.Sprintf("the head %s/%s is held by backend %d (application_name %q)", head.Kind, head.ID, head.PID, head.ApplicationName)
	}
	return fmt.Sprintf("the stores' copy: a batch of %s gave up waiting for a lock on each of its %d attempts: %s: %v",
		e.Tuples, e.Attempts, strings.Join(held, "; "), e.Err)
}

func (e *HeadHeldError) Unwrap() error { return e.Err }

// headHeld is the *HeadHeldError of a batch of old whose attempts all gave up, the last with
// gaveUp: in a fresh statement on conn, once the attempt has rolled back, it reads the xmax of
// the row of each head in heads, which names the transaction that updated or locked the row and has
// not ended, and the backend that holds that transaction's own lock in pg_locks. A head row that
// transaction inserted itself is unseen until it commits, and a row more than one transaction
// locks carries a multixact in xmax, which no transaction lock matches: neither is named. A read
// that fails leaves the error the give-up and the failed read.
func headHeld(ctx context.Context, conn *pgx.Conn, old oldStore, attempts int, heads []store.GraphNode, gaveUp error) error {
	kinds, ids := make([]string, len(heads)), make([]string, len(heads))
	for index, head := range heads {
		kinds[index], ids[index] = head.Kind, head.ID
	}
	rows, err := conn.Query(ctx, `
		select distinct h.kind, h.id, l.pid, coalesce(a.application_name, '')
		from unnest($1::text[], $2::text[]) declared (kind, id)
		join graph_node_heads h on h.kind = declared.kind and h.id = declared.id
		join pg_locks l on l.locktype = 'transactionid' and l.granted and l.transactionid = h.xmax
		left join pg_stat_activity a on a.pid = l.pid
		where l.pid <> pg_backend_pid()
		order by 1, 2, 3
	`, kinds, ids)
	var held []HeldHead
	if err == nil {
		held, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (HeldHead, error) {
			var head HeldHead
			err := row.Scan(&head.Kind, &head.ID, &head.PID, &head.ApplicationName)
			return head, err
		})
	}
	if err != nil {
		return fmt.Errorf("the stores' copy: a batch of %s gave up waiting for a lock on each of its %d attempts (%w), and the read of who holds its heads failed: %v",
			old.tuples, attempts, gaveUp, err)
	}
	return &HeadHeldError{Tuples: old.tuples, Attempts: attempts, Held: held, Err: gaveUp}
}

// copyAll moves, in tx, every tuple of both stores that the record does not hold, m.batch at a
// time, as the swap does inside its one transaction. Its batches share that transaction's one graph
// transaction: the first batch that writes registers plan, the whole plan of every batch
// (swapPlan), so the open it sends holds every node a later batch writes. It answers how many it
// moved.
func (m mover) copyAll(ctx context.Context, tx pgx.Tx, plan []store.GraphNode) (int, error) {
	copied := 0
	for _, old := range oldStores {
		var after int64
		for {
			moved, last, _, err := m.copyBatch(ctx, tx, old, after, plan)
			if err != nil {
				return copied, err
			}
			if moved == 0 {
				break
			}
			copied += moved
			after = last
			plan = nil
		}
	}
	return copied, nil
}

// copyBatch moves, in tx, the next m.batch tuples of old's table above the seq after that the
// record does not hold, in the order of their seq, and answers how many it moved, the seq of the
// last, and the heads it declared (batchHeads). A batch that moves a tuple makes tx a graph
// transaction written by the move (store.EnableGraphTransaction, moverWriter), which its write
// opens (writeBatch), registering plan beside what it writes; a batch that finds no tuple sends
// nothing and opens nothing. One batch writes:
//
//   - before a batch of the priority store, draws from the graph's sequence until it passes the
//     greatest seq of priority_tuples (drawPast), so each tuple it moves takes a seq above every
//     revision the release before answered of an issue's advances set;
//   - each tuple through graphstore with its from, kind, to, at, who, source_event and asserted,
//     under a new seq, in the order of its old seq (writeBatch);
//   - again, from its old row, the node row of each node of old's kinds that those tuples come from
//     or point at, as a projection alone (graphstore.Node.Projection), since each fact of the row
//     arrives as a moved tuple, in this batch, an earlier one or a later one;
//   - for each run and plan that enters the store in this batch, its visibility and state, which
//     the old row holds as columns and no tuple, as value tuples dated at its made_at, by its
//     made_by, under its cause; and, for one whose row holds no project attribute, its issue's
//     project as that attribute, dated the same. Its project_key is its project;
//   - the record of the store and the old seq of each tuple it moved.
func (m mover) copyBatch(ctx context.Context, tx pgx.Tx, old oldStore, after int64, plan []store.GraphNode) (int, int64, []store.GraphNode, error) {
	tuples, seqs, err := readTupleBatch(ctx, tx, old, after, m.batch)
	if err != nil || len(tuples) == 0 {
		return 0, 0, nil, err
	}
	if old.name == priorityStore.name {
		if err := drawPast(ctx, tx); err != nil {
			return 0, 0, nil, err
		}
	}
	nodes, stated, err := readNodes(ctx, tx, old, tuples)
	if err != nil {
		return 0, 0, nil, err
	}
	heads := batchHeads(nodes, stated, tuples)
	if err := store.EnableGraphTransaction(tx, moverWriter); err != nil {
		return 0, 0, heads, fmt.Errorf("the stores' copy: make a batch of %s a graph transaction: %w", old.tuples, err)
	}
	if err := writeBatch(ctx, tx, old, nodes, stated, tuples, seqs, plan); err != nil {
		return 0, 0, heads, err
	}
	return len(tuples), seqs[len(seqs)-1], heads, nil
}

// batchHeads are the heads a batch's open takes of its own write, as graphstore registers them:
// each node whose row it writes, and the from-end of each tuple it appends, stated or moved. The
// plan the swap registers beside them is not among them.
func batchHeads(nodes []graphstore.Node, stated, tuples []graphstore.Tuple) []store.GraphNode {
	heads := make([]store.GraphNode, 0, len(nodes)+len(stated)+len(tuples))
	for _, node := range nodes {
		heads = append(heads, store.GraphNode{Kind: node.Kind, ID: node.ID})
	}
	for _, written := range [...][]graphstore.Tuple{stated, tuples} {
		for _, tuple := range written {
			heads = append(heads, store.GraphNode{Kind: tuple.FromKind, ID: tuple.FromID})
		}
	}
	return heads
}

// readTupleBatch reads the next limit tuples of old's table above the seq after that the record
// does not hold, in the order of their seq, with their old seqs. It reads the table through its
// primary key from after on, and probes the record through its own, stores_moved_seqs_pkey.
func readTupleBatch(ctx context.Context, tx pgx.Tx, old oldStore, after int64, limit int) ([]graphstore.Tuple, []int64, error) {
	rows, err := tx.Query(ctx, `
		select t.seq, t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.who, t.source_event, t.asserted
		from `+old.tuples+` t
		where t.seq > $1
		  and not exists (
			select 1 from stores_moved_seqs moved where moved.store = $2 and moved.seq = t.seq)
		order by t.seq
		limit $3
	`, after, old.name, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("the stores' copy: read a batch of %s: %w", old.tuples, err)
	}
	defer rows.Close()
	var tuples []graphstore.Tuple
	var seqs []int64
	for rows.Next() {
		var seq int64
		var who []byte
		var tuple graphstore.Tuple
		if err := rows.Scan(&seq, &tuple.FromKind, &tuple.FromID, &tuple.Kind, &tuple.ToKind, &tuple.ToID,
			&tuple.At, &who, &tuple.SourceEvent, &tuple.Asserted); err != nil {
			return nil, nil, fmt.Errorf("the stores' copy: read a tuple of %s: %w", old.tuples, err)
		}
		if err := json.Unmarshal(who, &tuple.Who); err != nil {
			return nil, nil, fmt.Errorf("the stores' copy: decode the writer of %s seq %d: %w", old.tuples, seq, err)
		}
		tuples = append(tuples, tuple)
		seqs = append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("the stores' copy: read a batch of %s: %w", old.tuples, err)
	}
	return tuples, seqs, nil
}

// drawPast draws from the graph's sequence with nextval until it passes the greatest seq of
// priority_tuples, the max of that table's primary key. A revision the release before answered of
// an issue's advances set is the old seq of a tuple of that table, and is tested by equality
// (api's refuseAdvancesRevision): so every tuple the move appends after this draw, the newest
// tuple of each issue's set among them, takes a seq above every such revision, and no revision the
// store answers after the move equals one the release before answered. Where the sequence has
// passed it already, as in a store the backfill filled, it draws one value.
func drawPast(ctx context.Context, tx pgx.Tx) error {
	var greatest int64
	if err := tx.QueryRow(ctx, `select coalesce(max(seq), 0) from priority_tuples`).Scan(&greatest); err != nil {
		return fmt.Errorf("the stores' copy: read the greatest seq of priority_tuples: %w", err)
	}
	var drawn int64
	if err := tx.QueryRow(ctx, `select nextval(pg_get_serial_sequence('graph_tuples', 'seq'))`).Scan(&drawn); err != nil {
		return fmt.Errorf("the stores' copy: draw from the graph's sequence: %w", err)
	}
	for drawn <= greatest {
		if err := tx.QueryRow(ctx, `
			select max(nextval(pg_get_serial_sequence('graph_tuples', 'seq'))) from generate_series(1, $1::bigint)
		`, greatest-drawn+1).Scan(&drawn); err != nil {
			return fmt.Errorf("the stores' copy: draw the graph's sequence past %d: %w", greatest, err)
		}
	}
	return nil
}

// readNodes reads, from old's node table, the row of each node of old's kinds that tuples come
// from or point at, as the projection node the batch writes again (graphstore.Node.Projection),
// and the base attributes the batch states for each run and plan that enters the store with it.
func readNodes(ctx context.Context, tx pgx.Tx, old oldStore, tuples []graphstore.Tuple) ([]graphstore.Node, []graphstore.Tuple, error) {
	type key struct{ kind, id string }
	var keys []key
	for _, tuple := range tuples {
		for _, end := range [...]key{{tuple.FromKind, tuple.FromID}, {tuple.ToKind, tuple.ToID}} {
			if slices.Contains(old.kinds, end.kind) && !slices.Contains(keys, end) {
				keys = append(keys, end)
			}
		}
	}
	if len(keys) == 0 {
		return nil, nil, nil
	}
	kinds, ids := make([]string, len(keys)), make([]string, len(keys))
	for index, named := range keys {
		kinds[index], ids[index] = named.kind, named.id
	}
	// The node table's primary key reads each row, and graph_nodes_pkey each node the store holds.
	rows, err := tx.Query(ctx, `
		select o.kind, o.id, o.supertag, o.visibility, o.state, o.attributes, o.made_at, o.made_by, o.source_event,
		       exists (select 1 from graph_nodes held where held.kind = o.kind and held.id = o.id)
		from `+old.nodes+` o
		where (o.kind, o.id) in (select * from unnest($1::text[], $2::text[]))
		order by o.kind, o.id
	`, kinds, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("the stores' copy: read the node rows of %s: %w", old.nodes, err)
	}
	type read struct {
		node       graphstore.Node
		held       bool
		hasProject bool
		issue      string
	}
	var nodes []read
	for rows.Next() {
		var row read
		var attributes, madeBy []byte
		node := &row.node
		if err := rows.Scan(&node.Kind, &node.ID, &node.Supertag, &node.Visibility, &node.State, &attributes,
			&node.MadeAt, &madeBy, &node.SourceEvent, &row.held); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("the stores' copy: read a node row of %s: %w", old.nodes, err)
		}
		if node.Attributes, err = decodeAttributes(node.Kind, attributes); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("the stores' copy: decode the attributes of %s/%s: %w", node.Kind, node.ID, err)
		}
		if err := json.Unmarshal(madeBy, &node.MadeBy); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("the stores' copy: decode the writer of %s/%s: %w", node.Kind, node.ID, err)
		}
		node.Projection = true
		if old.name == workflowStore.name {
			switch values := node.Attributes.(type) {
			case graphstore.StepAttributes:
				if values.Issue != nil {
					row.issue = *values.Issue
				}
				row.hasProject = values.Project != nil
				if values.Project != nil {
					node.Project = *values.Project
				}
			case graphstore.PlanAttributes:
				if values.Issue != nil {
					row.issue = *values.Issue
				}
				row.hasProject = values.Project != nil
				if values.Project != nil {
					node.Project = *values.Project
				}
			}
		}
		nodes = append(nodes, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("the stores' copy: read the node rows of %s: %w", old.nodes, err)
	}

	// A run or a plan that holds no project attribute takes its issue's, read through
	// issues_pkey.
	var issues []string
	for _, row := range nodes {
		if old.name == workflowStore.name && !row.hasProject && row.issue != "" && !slices.Contains(issues, row.issue) {
			issues = append(issues, row.issue)
		}
	}
	projects := map[string]string{}
	if len(issues) > 0 {
		rows, err := tx.Query(ctx, `select key, project_key from issues where key = any($1)`, issues)
		if err != nil {
			return nil, nil, fmt.Errorf("the stores' copy: read the projects of the runs' and plans' issues: %w", err)
		}
		for rows.Next() {
			var issue, project string
			if err := rows.Scan(&issue, &project); err != nil {
				rows.Close()
				return nil, nil, fmt.Errorf("the stores' copy: read the project of an issue: %w", err)
			}
			projects[issue] = project
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, fmt.Errorf("the stores' copy: read the projects of the runs' and plans' issues: %w", err)
		}
	}

	written := make([]graphstore.Node, len(nodes))
	var stated []graphstore.Tuple
	for index, row := range nodes {
		node := row.node
		if old.name == workflowStore.name && !row.hasProject {
			node.Project = projects[row.issue]
		}
		written[index] = node
		if old.name != workflowStore.name || row.held {
			continue
		}
		stated = append(stated,
			statedValue(node, graphstore.AttributeVisibility, node.Visibility),
			statedValue(node, graphstore.AttributeState, node.State))
		if !row.hasProject && node.Project != "" {
			stated = append(stated, statedValue(node, graphstore.AttributeProject, node.Project))
		}
	}
	return written, stated, nil
}

// statedValue is one base attribute the copy states of a run or a plan as it enters the store:
// dated at the node's made_at, by its made_by, under its cause.
func statedValue(node graphstore.Node, attribute, value string) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: node.Kind, FromID: node.ID, Kind: attribute,
		ToKind: graphstore.KindValue, ToID: value,
		At: node.MadeAt, Who: node.MadeBy, SourceEvent: node.SourceEvent, Asserted: true,
	}
}

// decodeAttributes preserves the presence of each old row's declared, typed attributes.
func decodeAttributes(kind string, raw []byte) (graphstore.Attributes, error) {
	switch kind {
	case prioritystore.KindPriority:
		var values prioritystore.AttributesPatch
		err := graphstore.DecodeAttributes(raw, &values)
		return values, err
	case workflowstore.KindStep:
		var values graphstore.StepAttributes
		err := graphstore.DecodeAttributes(raw, &values)
		return values, err
	default:
		var values graphstore.PlanAttributes
		err := graphstore.DecodeAttributes(raw, &values)
		return values, err
	}
}

// writeBatch writes one batch in tx, as one write phase (store.RunWrite): the node rows and the
// stated values first (graphstore.QueueWrite), then the moved tuples in the order of their old
// seq, then the record of their old seqs. graphstore appends a write's relations ahead of its value
// tuples, so the moved tuples go in as runs of one class each, relations or values, one write a
// run, and each node's tuples keep the order of their old seq.
//
// The write phase's first statement is the graph transaction's open where this batch is its first
// write (graph_tx_open, store.WriteBatch.Send): graphstore registers each node row the batch writes
// and the from-end of each tuple it appends, an `advances` tuple's issue among them, and never a
// far end it only names. plan, registered beside them, is what the later batches of the same
// transaction write (swapPlan), nil for a batch that commits alone.
func writeBatch(ctx context.Context, tx pgx.Tx, old oldStore, nodes []graphstore.Node, stated, tuples []graphstore.Tuple, seqs []int64, plan []store.GraphNode) error {
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, node := range plan {
			b.RegisterGraphNode(node.Kind, node.ID)
		}
		if len(nodes) > 0 || len(stated) > 0 {
			graphstore.QueueWrite(b, nodes, stated)
		}
		for start := 0; start < len(tuples); {
			end := start + 1
			for end < len(tuples) && isValue(tuples[end]) == isValue(tuples[start]) {
				end++
			}
			graphstore.QueueWrite(b, nil, tuples[start:end])
			start = end
		}
		b.Queue("record the tuples the stores' move copied", `
			insert into stores_moved_seqs (store, seq) select $1, unnest($2::bigint[])
		`, old.name, seqs)
		return nil
	})
	if err != nil {
		return fmt.Errorf("the stores' copy: write a batch of %s (seqs %d to %d): %w", old.tuples, seqs[0], seqs[len(seqs)-1], err)
	}
	return nil
}

// isValue is whether tuple is an attribute's value tuple rather than a relation.
func isValue(tuple graphstore.Tuple) bool { return tuple.ToKind == graphstore.KindValue }
