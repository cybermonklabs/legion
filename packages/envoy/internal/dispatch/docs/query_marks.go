package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The queries a write left owed (R7 of the issue-tree spec). A write that moves the record of a
// query of a converted issue writes no version of that query in its own transaction: in its batch
// it marks the issue's queries owed (QueueQueryMark, migration 20261125090000_issue_tree_query_marks),
// and the drain writes the versions once the write has committed (DrainOwedQueries), in a
// transaction of its own whose window is its reads, then one batch and its COMMIT. The block-index
// tick drains each mark a request left (drainOwedQueryMarks).

// QueryDrainActor is the writer the versions the block-index tick's drain writes name, and their
// artifact.version (tickDrain), whichever writers marked the issue, and the writer a request's
// drain names where neither a tuple at the mark's greatest_seq nor the event at its greatest_event
// names the writer that marked it (queryMarkReadStatement): a system actor of the drain's own, as
// SettlementActor is a settlement's.
var QueryDrainActor = model.Actor{Kind: "system", ID: "query-drain"}

// queryDrain is which drain runs a mark (drainMark), and so which writer the versions it writes
// name, and their artifact.version (R7 of the issue-tree spec).
type queryDrain int

const (
	// requestDrain is the drain a request runs once the write that marked the issue has committed
	// (DrainOwedQueries): its versions name the writer that marked the issue, the writer of the
	// tuple at the mark's greatest_seq, else the actor of the event at its greatest_event
	// (queryMarkReadStatement), and QueryDrainActor where neither stands.
	requestDrain queryDrain = iota
	// tickDrain is the block-index tick's drain of a mark a request left (drainOwedQueryMarks): its
	// versions name QueryDrainActor, never a writer that marked the issue.
	tickDrain
)

// queryMarkBatch is the most marks one tick of the block-index reconciliation drains.
const queryMarkBatch = 100

// queryMarkStatementOf is the statement that marks the queries of the issue $1 owed where the issue
// has converted - an issue_trees row holds its tree - and marks nothing for any other issue. The
// mark's causes are the greatest of each the marks of the issue hold: the event cause, an SQL
// expression, null for a write no event records, and the newest tuple sequence this session drew
// (latestTupleSeq), which is the sequence of the last tuple the write appended, since the write
// queues the mark after its own appends in the same batch. That tuple's writer (graph_tuples.who)
// is the writer a request's drain names (requestDrain).
func queryMarkStatementOf(cause string) string {
	return queryMarkUpsertOf(cause, latestTupleSeq, `issue_trees t where t.issue_key = $1`)
}

// latestTupleSeq is the newest tuple sequence this session drew, the graph_tuples seq sequence's
// currval, as store.LatestEventID is the newest event id.
const latestTupleSeq = `(select currval(pg_get_serial_sequence('graph_tuples', 'seq')))`

// queryMarkUpsertOf marks owed the queries of the converted issue whose issue_trees row, aliased
// t, from finds, with the causes cause and sequence, two SQL expressions, each kept as the greatest
// of the marks of the issue.
func queryMarkUpsertOf(cause, sequence, from string) string {
	return `
	insert into issue_query_marks (issue_key, greatest_event, greatest_seq)
	select t.issue_key, ` + cause + `, ` + sequence + `
	from ` + from + `
	on conflict (issue_key) do update set
		greatest_event = greatest(issue_query_marks.greatest_event, excluded.greatest_event),
		greatest_seq = greatest(issue_query_marks.greatest_seq, excluded.greatest_seq)`
}

// The two forms of the mark (queryMarkStatementOf): with its event named as $2, null for none, and
// with the latest event this session appended, the id sequence's currval (store.LatestEventID), for
// a write that queues the mark after its own events in the same batch, whose ids it does not know
// while it builds that batch.
var (
	queryMarkStatement            = queryMarkStatementOf("$2::bigint")
	queryMarkLatestEventStatement = queryMarkStatementOf(store.LatestEventID)
)

// queryMarkReadStatement reads the mark of the issue $1: its two causes, and the writer that marked
// it - the writer of the tuple at its greatest_seq (graph_tuples.who, read through the tuple's
// primary key), and where no tuple stands there, the actor of the event at its greatest_event (read
// through its primary key), which a mark that names no tuple of its own writer names instead
// (askQueryMarkStatement) - null where neither stands.
const queryMarkReadStatement = `
	select m.greatest_event, m.greatest_seq, g.who
	from issue_query_marks m
	left join lateral (
		select coalesce(
			(select t.who from graph_tuples t where t.seq = m.greatest_seq),
			(select e.actor from events e where e.id = m.greatest_event)) as who
	) g on true
	where m.issue_key = $1`

// queryMarkClearStatement clears the mark of the issue $1 only where it still holds the causes the
// drain read, $2 and $3, so a mark a later write raised stays for the next drain.
const queryMarkClearStatement = `
	delete from issue_query_marks
	where issue_key = $1 and greatest_event is not distinct from $2::bigint and greatest_seq = $3`

// queryMarksStatement lists the issues whose queries a mark holds owed, the oldest mark first by
// the tuple sequence that marked it, at most $1 of them.
const queryMarksStatement = `select issue_key from issue_query_marks order by greatest_seq, issue_key limit $1`

// QueueQueryMark queues on b the mark of the queries of the issue issueKey owed a version
// (queryMarkStatementOf), by a write that moved the record of one of them and writes no version of
// it: event is the event the write appended, graphstore.NoEvent for a write no event records, and
// graphstore.LatestEvent for the latest one this session appended, which a settlement's write phase
// names. The write queues it after the tuples it appends, in the same batch, so it adds no
// statement to the write's window, and only where it appended one: the mark's sequence is the last
// one this session drew, whose tuple names the write's writer. Once the batch has run, marked says
// whether the issue has converted and so took the mark, and the write's caller runs the drain after
// its COMMIT (DrainOwedQueries) only then.
func QueueQueryMark(b *store.WriteBatch, issueKey string, event int64, marked *bool) {
	what := "mark the queries of " + issueKey + " owed"
	var queued store.Queued
	switch event {
	case graphstore.LatestEvent:
		queued = b.Queue(what, queryMarkLatestEventStatement, issueKey)
	case graphstore.NoEvent:
		queued = b.Queue(what, queryMarkStatement, issueKey, nil)
	default:
		queued = b.Queue(what, queryMarkStatement, issueKey, event)
	}
	queued.Exec(func(tag pgconn.CommandTag) error {
		*marked = tag.RowsAffected() > 0
		return nil
	})
}

// treeQueryMarkStatementOf is the statement that marks owed the queries of the converted issue
// whose issue_trees row, aliased t, from finds, with the causes cause and sequence, two SQL
// expressions, each the greatest of the marks of the issue (queryMarkUpsertOf), and answers the
// issue's key. from finds one row at most, so the insert never meets one issue twice.
func treeQueryMarkStatementOf(cause, sequence, from string) string {
	return queryMarkUpsertOf(cause, sequence, from) + `
	returning issue_key`
}

var (
	// roomQueryMarkStatement marks the queries of the issue whose tree is the room $1, for a pass
	// that stated nodes and no tuple. Its causes are none for the event - the write that queues it
	// in a document's operation does not know whether its caller appends one, as a node route's
	// mark names none (QueueQueryMark with graphstore.NoEvent) - and, for the sequence, the newest
	// tuple the transaction sees as the statement runs, read off the log's primary key. A sequence
	// this session never drew is no error here, as currval's would be.
	roomQueryMarkStatement = treeQueryMarkStatementOf(`null::bigint`,
		`coalesce((select seq from graph_tuples order by seq desc limit 1), 0)`, `issue_trees t where t.artifact_id = $1`)
	// roomTupleQueryMarkStatement is roomQueryMarkStatement for a pass that stated tuples, which its
	// writer appends under its own event in this batch before the mark (writeLast): the sequence
	// is the newest one this session drew (queryMarkStatementOf's), the write's own last tuple,
	// whose writer a request's drain names its versions after (requestDrain). The newest tuple the
	// transaction sees would be another writer's where that writer committed a later tuple between
	// this write's append and its mark.
	roomTupleQueryMarkStatement = treeQueryMarkStatementOf(`null::bigint`, latestTupleSeq,
		`issue_trees t where t.artifact_id = $1`)
	// askQueryMarkStatement marks the queries of the issue of the ask $1 where it is a question
	// (questionAsk) of a converted issue: the decisions query takes such an ask by its node
	// (decisionsTakes), and a request of a document's approval, an ask on a project document and
	// an ask of an issue that has not converted mark nothing. Every write that queues it appends an
	// event of its own before it in the same batch - the ask's event, or the follow's - but not
	// always a tuple: a reword states nothing on the ask's node. So its event is the latest one
	// this session appended (store.LatestEventID), and it names no tuple (sequence 0): a request's
	// drain names its versions after that event's actor, the write's own writer
	// (queryMarkReadStatement), where no later write's tuple raised the mark, and never after
	// whoever wrote the newest tuple of the store before this write.
	askQueryMarkStatement = treeQueryMarkStatementOf(store.LatestEventID, `0`, `asks k join issue_trees t on t.issue_key = k.issue_key
	where k.id = $1::uuid and k.kind = '`+questionAsk+`'`)
)

// markRoomQueries marks owed, at the end of the write phase of the transaction ctx joined
// (writeLast), the queries of the issue whose room is room, where a write of one of the room's
// documents ran the room's pass outside the room's settlement (indexDocumentInRoom) and that pass
// stated a node or a tuple (stated): R14 has each accepted write of the room append a version of
// each query whose answer changed, and such a pass can move the record of a query whose document
// the write writes no version of - a requirement written into the plan moves the spec's. The
// issue's queries are drained once the transaction has committed (Ledger.Commit, drainOwed), as a
// settlement's are (queueSettledQueryMark), so the drain writes those versions, R7's fill of an
// owed digest first. It marks once a transaction for a room, and nothing for a room the
// transaction creates, whose issue holds no approval yet, nor where no ledger the caller joined
// queues tx's writes: a background pass's ledger commits with no drain after it, and the
// decisions step's ledger writes at once.
func markRoomQueries(ctx context.Context, tx pgx.Tx, room string, stated graphstore.Uncaused) error {
	ledger := queueFor(ctx, tx)
	if ledger == nil || ledger.tx == nil || len(stated.Nodes)+stated.Len() == 0 || slices.Contains(ledger.markedRooms, room) {
		return nil
	}
	if _, created := pendingArtifact(ctx, room); created {
		return nil
	}
	ledger.markedRooms = append(ledger.markedRooms, room)
	statement := roomQueryMarkStatement
	if stated.Len() > 0 {
		statement = roomTupleQueryMarkStatement
	}
	return writeLast(ctx, tx, ledger.markStep("mark the queries of the issue of room "+room+" owed", statement, room))
}

// MarkAskQueries marks owed, at the end of the write phase (the ledger's closing steps, as
// writeLast queues them), the queries of the issue of ask, a question of a converted issue whose
// row or node this transaction writes: its create, a change of its words, which the decisions
// query's rendering prints, and every change of its answer state, which PlanSettle marks for it.
// The decisions query takes the ask by its node (decisionsTakes), and its record holds every value
// and every relation out of that node, so R14 owes that query a version, which the drain writes
// once the transaction has committed (Ledger.Commit, drainOwed). It marks once a transaction for an
// issue, and nothing for a request of a document's approval, which no query takes, for an ask on no
// issue, nor where no ledger the caller joined queues the writes: a settlement's own mark covers
// the asks it settles (queueSettledQueryMark), and the statement itself marks nothing for an issue
// that has not converted (askQueryMarkStatement). The step is not one the write phase drops with a
// carry (droppable): a mark the write did not need costs a drain that finds no query moved.
func (l *Ledger) MarkAskQueries(ask model.Ask) {
	if l == nil || l.tx == nil || l.sealed || ask.Kind != questionAsk || ask.IssueKey == nil || slices.Contains(l.markedIssues, *ask.IssueKey) {
		return
	}
	l.markedIssues = append(l.markedIssues, *ask.IssueKey)
	l.closing = append(l.closing, l.markStep("mark the queries of the issue of ask "+ask.ID+" owed", askQueryMarkStatement, ask.ID))
}

// markStep is the write step of one of the marks above: statement over arg, each issue it marks
// recorded once among the ledger's marks, which Commit drains.
func (l *Ledger) markStep(what, statement, arg string) WriteStep {
	return func(b *store.WriteBatch) error {
		b.Queue(what, statement, arg).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var issue string
				if err := rows.Scan(&issue); err != nil {
					return err
				}
				if !slices.Contains(l.marks, issue) {
					l.marks = append(l.marks, issue)
				}
			}
			return rows.Err()
		})
		return nil
	}
}

// QueueAskQueryMark queues on b the mark of the queries of the issue of the ask askID owed, where
// it is a question of a converted issue (askQueryMarkStatement), for a write that changes the ask's
// node in a transaction no ledger queues: the follow and the unfollow of an ask, whose followed_by
// is a relation of the node the decisions query's record holds. The write queues it after the
// tuples it appends, in the same batch, so it adds no statement to its window. Once the batch has
// run, marked holds the issue it marked, "" for none, and the write's caller drains that issue's
// queries after its COMMIT (DrainOwedQueries).
func QueueAskQueryMark(b *store.WriteBatch, askID string, marked *string) {
	b.Queue("mark the queries of the issue of ask "+askID+" owed", askQueryMarkStatement, askID).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			if err := rows.Scan(marked); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

// takeMarks is each issue whose queries the ledger's committed write phase marked owed
// (markRoomQueries, MarkAskQueries), once: the caller that drains them takes them.
func (l *Ledger) takeMarks() []string {
	marks := l.marks
	l.marks = nil
	return marks
}

// drainOwed drains the queries of each of issues (DrainOwedQueries), each issue's fill and drain in
// transactions of their own, once the write that marked them has committed, and answers the events
// they appended, in order, for the write's caller to publish after its own. A caller still holding
// a pooled connection drains nothing, as it fills nothing (fillOwed), and the block-index tick
// drains those marks (drainOwedQueryMarks).
func (s *Service) drainOwed(ctx context.Context, issues []string) []model.Event {
	if len(issues) == 0 || store.HoldsPooledConnection(ctx) {
		return nil
	}
	var appended []model.Event
	for _, issue := range issues {
		appended = append(appended, s.DrainOwedQueries(ctx, issue)...)
	}
	return appended
}

// queryMark is one issue's mark as the drain reads it (queryMarkReadStatement): its two causes and
// the writer that marked it, nil where neither a tuple nor an event names one.
type queryMark struct {
	event  *int64
	seq    int64
	writer *model.Actor
}

// DrainOwedQueries is the drain a request runs once the write that marked the queries of the issue
// issueKey owed has committed, and before the server publishes that write's events (api's publish):
// it fills each record digest a version of the issue owes, then writes a version of each query
// whose record moved and clears the mark (drainQueryMark, requestDrain), named after the writer
// that marked it: the writer of the newest tuple a marking write appended, else its event's actor,
// and QueryDrainActor where neither names one. It answers the events the fill and the drain
// appended, for the caller to publish after its own, which they follow in the event log. A drain
// that fails is logged (drainLogLevel) and leaves the mark, which the block-index tick drains
// (drainOwedQueryMarks); the write it follows stands committed either way, and so does a fill that
// committed before the drain failed.
//
// Its fill and its drain each wait for a lock at most afterCommitWait (boundLockWaits): the write
// has committed, so a longer wait for the issue's owner lock, behind a settlement or a stuck
// transaction, gains its caller nothing and holds the caller's answer. A drain that meets the
// bound rolls back whatever its transaction took, leaves the mark (and a fill that met it leaves
// the digests owed), and is logged at Warn naming the issue and the bound; the tick drains it.
func (s *Service) DrainOwedQueries(ctx context.Context, issueKey string) []model.Event {
	wait := s.afterCommitWait()
	appended, _, err := s.drainQueryMark(ctx, issueKey, requestDrain, wait)
	switch {
	case err == nil:
	case lockWaitRanOut(err):
		slog.Warn("dispatch: the drain of an issue's queries waited past its bound for a lock and left them owed to the block-index tick",
			"issue", issueKey, "bound", wait, "error", err)
	default:
		slog.Log(ctx, drainLogLevel(err), "dispatch: drain the queries an issue owes", "issue", issueKey, "error", err)
	}
	return appended
}

// drainLogLevel is the level a drain that failed with err is logged at. A drain refused while a
// query version of the issue owes its record digest (errQueryDigestOwed) is no failure: another
// write of the issue committed that version between this drain's fill and its read, as the room's
// settlement an answer schedules does beside the answer's own drain, and that write's own fill,
// then its drain where it marked the issue, else the block-index tick's, takes the mark that
// stays. It is logged at Info, and every other failure at Error.
func drainLogLevel(err error) slog.Level {
	if errors.Is(err, errQueryDigestOwed) {
		return slog.LevelInfo
	}
	return slog.LevelError
}

// afterCommitLockWait bounds each lock wait of the fill and the drain a write's caller runs after
// the write's COMMIT (fillOwed, DrainOwedQueries), the issue's owner lock first among them. The
// write has committed, so the wait gains its caller nothing, and the block-index tick drains a mark
// a drain leaves (drainOwedQueryMarks), as it fills the digests a fill leaves (fillLostDigests).
// Without a bound the caller's answer waits as long as whatever holds the owner lock - a
// settlement, a stuck transaction - with only the request's context to end it.
//
// It is set above the hold of the owner lock a settlement makes, the holder an edit's drain meets
// most, so a drain behind a settlement waits it out and writes its versions before the answer, as
// R7 has it: above the hold of a settlement of a document of any size a room holds, a 1 MiB
// document's under load among them (TestShutdownThatCutsASettlementShortLeavesItToTheNextLoad). It
// is the bound the store already gives a statement that waits on a lock a request holds
// (artifactRemovalLockTimeout, pgmigrate.LockTimeout). Past it, the holder is no settlement, and
// the tick takes the work.
const afterCommitLockWait = 5 * time.Second

// afterCommitWait is the bound of each lock wait of the fill and the drain a write's caller runs
// after its COMMIT: afterCommitLockWait, or the value a test set (SetAfterCommitLockWaitForTest),
// where a negative one is no bound (0).
func (s *Service) afterCommitWait() time.Duration {
	switch set := time.Duration(s.afterCommitLockWaitForTest.Load()); {
	case set < 0:
		return 0
	case set > 0:
		return set
	}
	return afterCommitLockWait
}

// boundLockWaits sets lock_timeout to wait for the rest of tx, local to it (set_config's local
// flag, as SET LOCAL), so the transaction's every lock wait past wait fails its statement with
// lock_not_available (55P03, lockWaitRanOut), and the transaction rolls back; the setting ends
// with the transaction, so nothing of it reaches the pooled connection's next holder. A wait of
// zero, the tick's, sets nothing. It runs before the owner lock, in the read phase, and is a read:
// it gives tx no transaction id, so no transaction window grows by it.
func boundLockWaits(ctx context.Context, tx pgx.Tx, wait time.Duration) error {
	if wait <= 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", wait.Milliseconds())); err != nil {
		return fmt.Errorf("bound the lock waits of the transaction at %s: %w", wait, err)
	}
	return nil
}

// lockWaitRanOut reports whether err is a lock wait that ran past the bound boundLockWaits set:
// Postgres's lock_not_available (SQLSTATE 55P03). Every other error is a failure of its own.
func lockWaitRanOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

// HoldDrains sets hold to run at the start of every drain of an issue's query mark (drainMark),
// once the fill before it has committed and before the drain's transaction begins, and nil takes
// it off again. A test takes the issue's owner lock there, to hold the drain past its bound.
func (s *Service) HoldDrains(hold func(issueKey string)) {
	if hold == nil {
		s.drainHold.Store(nil)
		return
	}
	s.drainHold.Store(&hold)
}

// SetAfterCommitLockWaitForTest sets the bound of each lock wait of the fill and the drain a
// write's caller runs after its COMMIT (afterCommitWait) to wait: a test shortens it to meet it
// quickly, and a negative wait takes the bound out, as a control does.
func (s *Service) SetAfterCommitLockWaitForTest(wait time.Duration) {
	s.afterCommitLockWaitForTest.Store(int64(wait))
}

// drainQueryMark runs, for the issue issueKey, two transactions in order and never one inside the
// other (R7): the fill of each record digest a version of the issue's queries owes
// (fillOwedDigests), which commits first, and then the drain of the issue's mark, where one stands
// (drainMark), run as drain, which decides the writer the versions it writes name (requestDrain,
// tickDrain). It answers the events both appended, the fill's first, and whether it found a mark
// to drain. A fill that fails runs no drain, so no mark is cleared while a digest is owed; a fill
// that committed is answered whatever the drain does. Each of the two waits for a lock at most
// wait (boundLockWaits): a request's drain is bounded (DrainOwedQueries), the tick's is not (0).
func (s *Service) drainQueryMark(ctx context.Context, issueKey string, drain queryDrain, wait time.Duration) ([]model.Event, bool, error) {
	filled, err := s.fillOwedDigests(ctx, issueKey, wait)
	if err != nil {
		return nil, false, err
	}
	drained, found, err := s.drainMark(ctx, issueKey, drain, wait)
	return append(filled, drained...), found, err
}

// drainMark drains the mark of the issue issueKey, where one stands, in a transaction of its own,
// and answers the events it appended and whether it found a mark to drain. It takes the issue's
// owner lock (store.LockOwner), then the lock of the issue's query rooms (LockQueryRooms), and
// reads the mark under them, with the writer that marked it (queryMarkReadStatement); none of the
// three gives the transaction an id. drain decides the writer the versions it writes name, and
// their artifact.version: for a request's drain (requestDrain) the writer that marked the issue,
// and QueryDrainActor where neither a tuple nor an event names one; for the block-index tick's
// (tickDrain) QueryDrainActor, whoever marked the issue. Under the drain's own ledger
// (queueWrites) it reads what each version is decided on (planRevisions), which refuses while a
// query version of the issue still owes its record digest, so the mark is never cleared then, and
// queues each version (writeRevisions): its row, its node and its version_renders row holding its
// record's digest, read before the batch, and the stand of its block index where no block pass is
// owed it - a version of the decisions query, or one whose bytes are the version before it's
// (queueRevisionStand) - with the delete of the rows of the re-index queue its insert made for the
// document (restoreReindexQueue). For each version it then queues what an edit route's version
// writes beside it (finishRevision): the move of the document's open approval request, the
// version's artifact.version and, after it, its artifact.digest, which writes no carried review
// (R14's hash gate). Last it queues the clear of the mark, only where it still holds the causes
// read, and then what the versions state, caused by the mark's greatest_event or at the sentinel
// where it holds none, with their head rows, the last rows the write takes. The write phase is one
// batch, and the COMMIT follows it: the transaction's window is that batch and its COMMIT. A
// failure rolls back everything, the clear of the mark with it. Each lock wait of the transaction
// lasts at most wait, where wait is not zero (boundLockWaits), set before the owner lock.
func (s *Service) drainMark(ctx context.Context, issueKey string, drain queryDrain, wait time.Duration) ([]model.Event, bool, error) {
	if hold := s.drainHold.Load(); hold != nil {
		(*hold)(issueKey)
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("begin the drain of %s: %w", issueKey, err)
	}
	defer tx.Rollback(ctx)
	if err := boundLockWaits(ctx, tx, wait); err != nil {
		return nil, false, err
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return nil, false, err
	}
	if err := LockQueryRooms(ctx, tx, issueKey); err != nil {
		return nil, false, err
	}
	var mark queryMark
	if err := tx.QueryRow(ctx, queryMarkReadStatement, issueKey).Scan(&mark.event, &mark.seq, &mark.writer); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read the query mark of %s: %w", issueKey, err)
	}
	who := QueryDrainActor
	if drain == requestDrain && mark.writer != nil {
		who = *mark.writer
	}
	ctx, ledger := queueWrites(ctx, tx)
	revisions, err := planRevisions(ctx, tx, issueKey)
	if err != nil {
		return nil, false, err
	}
	if err := s.writeRevisions(ctx, tx, revisions, who); err != nil {
		return nil, false, err
	}
	nodes := make([]graphstore.Uncaused, 0, len(revisions))
	for _, revised := range revisions {
		if err := s.finishRevision(ctx, tx, issueKey, revised, who); err != nil {
			return nil, false, err
		}
		nodes = append(nodes, revised.node)
	}
	cause := graphstore.NoEvent
	if mark.event != nil {
		cause = *mark.event
	}
	stated := graphstore.Joined(nodes...)
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("clear the query mark of "+issueKey, queryMarkClearStatement, issueKey, mark.event, mark.seq)
		graphstore.QueueCaused(b, stated, cause)
		graphstore.QueueHeads(b, graphstore.HeldHeads(stated))
		return nil
	}); err != nil {
		return nil, false, err
	}
	if err := ledger.runQueue(ctx, nil); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("commit the drain of %s: %w", issueKey, err)
	}
	return ledger.events, true, nil
}

// finishRevision queues, in the drain's transaction, what an edit route's version writes beside
// the version revised: the move of the document's open approval request to it, in writer's name,
// as a route's version moves one (moveApprovalAsk, versionWrite.settlement unset), so a person's
// approval of the version before reads changed since where its record moved; the version's
// artifact.version, in writer's name, which every version the drain writes appends, with the
// record's digest the drain read, which is no longer owed; and then the version's artifact.digest
// (queueDigestEvent), which says whether the document's newest approval stands at that digest.
// The drain carries no approval (R14's hash gate): a version whose record did not move keeps the
// approval standing by its digest, and one whose record moved leaves it stale.
func (s *Service) finishRevision(ctx context.Context, tx pgx.Tx, issueKey string, revised queryRevision, writer model.Actor) error {
	id, version := revised.document.id, revised.version
	if err := moveApprovalAsk(ctx, tx, s.events, id, version, revised.markdown, nil, writer, nil, false, s.serverURL); err != nil {
		return err
	}
	sink := eventSink(ctx)
	event := model.Event{
		IssueKey: &issueKey, Type: "artifact.version", Actor: writer,
		Payload: ArtifactVersionEventPayload(id, revised.document.name, version, nil, model.ReferenceChanges{},
			VersionDigest{ContentSHA256: revised.record.Digest}),
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		return s.events.QueueAppend(b, event, sink)
	}); err != nil {
		return err
	}
	return s.queueDigestEvent(ctx, tx, issueKey, id, revised.document.name, version.Number, revised.record.Digest, nil)
}

// revisedDocumentsStatement is each query document of the issue $1 - each document of the issue
// whose node is a query node (graphstore.QueryNode): its spec, Verification document and plan,
// which its room's fragments hold, and its decisions query node, which no room holds - where the
// issue has converted, an issue_trees row holding its tree, and nothing for any other issue: each
// one's id, the query of its node, its name, its newest version's number and markdown with the
// digest and render time that version's version_renders row records, null where it holds no row or
// holds none yet, whether that row owes its digest, whether the document's block index stands at
// that version: its document_block_versions row at that number, holding no mark of this build's
// (store_owed_at), which of its two rows of the whole-grammar re-index queue stand
// (refs_grammar_owed, by their primary key): its own text's, kind artifact, and its scope's, and
// whether its artifact rows of the live reference forms queues stand. They come in id order.
var revisedDocumentsStatement = `
	select d.id::text, n.attributes->>'` + graphstore.AttributeQuery + `', d.name, v.number, coalesce(v.markdown, ''), r.record_sha256, r.at,
	       coalesce(r.digest_owed, false), coalesce(b.version = v.number and b.store_owed_at is null, false),
	       exists (select 1 from refs_grammar_owed o where o.kind = 'artifact' and o.id = d.id),
	       exists (select 1 from refs_grammar_owed o where o.kind = 'scope' and o.id = d.id),
	       exists (select 1 from refs_forms_owed o where o.kind = 'artifact' and o.id = d.id),
	       exists (select 1 from refs_decisions_forms_owed o where o.kind = 'artifact' and o.id = d.id)
	from issue_trees t
	join artifacts d on d.issue_key = t.issue_key and d.kind = 'doc' and d.retired_at is null
	join graph_nodes n on ` + refs.QueryNodeSQL("n", "d") + `
	join lateral (
		select number, markdown from artifact_versions where artifact_id = d.id order by number desc limit 1
	) v on true
	left join version_renders r on r.artifact_id = d.id and r.number = v.number
	left join document_block_versions b on b.artifact_id = d.id
	where t.issue_key = $1
	order by d.id`

// errQueryDigestOwed refuses the drain of an issue one of whose query versions still owes its
// record digest (R7): the drain's fill runs first and did not fill it, and a drain past it would
// clear the mark over a version whose record no row holds yet. The mark stays for the tick, whose
// repair of lost fills runs before its drain (drainOwedQueryMarks).
var errQueryDigestOwed = errors.New("docs: a query version of the issue still owes its record digest, so its query mark stays")

// lockQueryRoomsStatement takes the lock of the room of the issue $1, its tree's (issue_trees),
// as lockDocumentRoom takes it, and takes nothing for an issue with no tree.
const lockQueryRoomsStatement = `select pg_advisory_xact_lock(hashtext(t.artifact_id::text)) from issue_trees t where t.issue_key = $1`

// LockQueryRooms takes, in tx, the lock of every room a version of issueKey's query documents is
// written in (writeRevisions): the issue's own room, its tree's, whose stored history's head each
// version records (versionRoomHead), and nothing for an issue that has not converted. The drain
// takes it right after the issue's owner lock and before its first write (drainQueryMark), the
// order docs/persistence.go sets for a transaction that takes both an owner's lock and a room's:
// the owner's advisory lock, then the room's, then the owner row its writes take (an event's).
func LockQueryRooms(ctx context.Context, tx pgx.Tx, issueKey string) error {
	if _, err := tx.Exec(ctx, lockQueryRoomsStatement, issueKey); err != nil {
		return fmt.Errorf("lock the room of %s: %w", issueKey, err)
	}
	return nil
}

// queryDocument is one query document of a converted issue as revisedDocumentsStatement reads it:
// its id, the query whose record covers it, its name, its newest version's number and markdown
// with the digest and render time that version's version_renders row records, whether that row
// owes it, whether its block index stands at that version, and whether the re-index queues hold
// its own text's row (textQueued), its scope's (scopeQueued), and each live forms row before the
// drain writes anything.
type queryDocument struct {
	id, query, name, markdown            string
	number                               int
	digest                               *string
	renderedAt                           *time.Time
	owed                                 bool
	indexed                              bool
	textQueued, scopeQueued, formsQueued bool
	decisionsFormsQueued                 bool
}

// queryRevision is a version a query document is owed (planRevisions): the document as its newest
// version leaves it, the markdown the new version stores - the document's render at the cut, which
// for a record moved alone is the bytes of the version before it - and the query's record read at
// that cut; and, once the version is written (writeRevisions), its row and its node's facts.
type queryRevision struct {
	document queryDocument
	markdown string
	record   QueryRecord
	version  model.Version
	node     graphstore.Uncaused
}

// planRevisions reads, through tx, the version each query document of the converted issue
// issueKey is owed, and nothing for an issue that has not converted: the drain's read
// (drainMark), for a write that moved a query's record and wrote no version of it - a recorded
// result, its retraction, a move or a delete of a node, an issue room's settlement that moved a
// query whose document's fragment it did not change. It refuses while a query version of the issue
// owes its record digest (errQueryDigestOwed). It reads the store as the transaction holds it, at
// one cut of tx (refs.HeadCut): each query document's record (IssueTree.QueryRecord, the issue's
// tree walked once) and its render as of the cut's time (RenderAt; for the decisions query, the
// rendering of its answer, renderDecisions). A document whose newest version holds no
// version_renders row is left as it is: either no pass has stated that version yet, so the tree
// may not hold it (a deferred pass), and the pass that states it records its digest, or it is no
// query version this build's version write made (madeQueryVersion), which no row ever covers and
// which answers its stored bytes for good. A document whose record digests to its newest version's
// digest and whose rendering did not move since that version is left too: where the cut's render
// differs from that version's stored markdown, it compares the cut's render with the render as of
// that version's own row's time (document.renderedAt), so a version whose render already differed
// from its stored bytes - a document holding a top-level block whose id is past
// text.MaxBlockIDBytes, which is no node of the store and prints in no member's text (R1, R15) -
// is not rewritten as a lossy version when nothing in the tree moved; and when its record alone
// moved, the version the drain writes of a room document keeps the stored bytes of the version
// before it so its block index stands. Each other one is owed a version whose markdown is the
// render. It writes nothing.
func planRevisions(ctx context.Context, tx pgx.Tx, issueKey string) ([]queryRevision, error) {
	rows, err := tx.Query(ctx, revisedDocumentsStatement, issueKey)
	if err != nil {
		return nil, fmt.Errorf("read the query documents of %s: %w", issueKey, err)
	}
	var documents []queryDocument
	owed := false
	for rows.Next() {
		var document queryDocument
		if err := rows.Scan(&document.id, &document.query, &document.name, &document.number, &document.markdown, &document.digest, &document.renderedAt, &document.owed, &document.indexed,
			&document.textQueued, &document.scopeQueued, &document.formsQueued, &document.decisionsFormsQueued); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the query documents of %s: %w", issueKey, err)
		}
		owed = owed || document.owed
		if document.digest != nil {
			documents = append(documents, document)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the query documents of %s: %w", issueKey, err)
	}
	if owed {
		return nil, fmt.Errorf("drain the queries of %s: %w", issueKey, errQueryDigestOwed)
	}
	if len(documents) == 0 {
		return nil, nil
	}
	cut, err := refs.HeadCut(ctx, tx)
	if err != nil {
		return nil, err
	}
	records := cutRecords{cut: cut, head: true}
	var revisions []queryRevision
	for _, document := range documents {
		record, err := records.record(ctx, tx, queryOf{issue: issueKey, query: document.query})
		if err != nil {
			return nil, err
		}
		rendering, err := RenderAt(ctx, tx, model.ServerReader, document.id, cut.At)
		if err != nil {
			return nil, err
		}
		recordMoved := record.Digest != *document.digest
		renderMoved := rendering.Markdown != document.markdown
		if renderMoved && document.renderedAt != nil {
			previous, err := RenderAt(ctx, tx, model.ServerReader, document.id, *document.renderedAt)
			if err != nil {
				return nil, err
			}
			renderMoved = rendering.Markdown != previous.Markdown
		}
		if !recordMoved && !renderMoved {
			continue
		}
		markdown := rendering.Markdown
		if !renderMoved && document.query != graphstore.QueryDecisions {
			markdown = document.markdown
		}
		revisions = append(revisions, queryRevision{document: document, markdown: markdown, record: record})
	}
	return revisions, nil
}

// writeRevisions writes, in tx, each of revisions (planRevisions) as a version by writer: its row,
// whose markdown is the render (queueVersionInsert), its version node (WriteVersionNode, whose owner
// names the query and its definition_version, ReadVersionOwner) and its version_renders row holding
// the record's digest and the cut's time and seq, as a pass records them (QueueVersionRender), so
// the census reads it as every rendered version, and never as deferred. A version no block pass is
// owed stands the index at the new version in the same write (queueRevisionStand): a version of the
// issue's decisions query node, whatever its bytes, and a version of any other query document that
// stores the bytes of the version before it, where the document's block index stood at that
// version. The same write puts the document's rows of the re-index queue back as they stood before
// the version's insert (restoreReindexQueue). Each write is queued on the drain's ledger
// (drainQueryMark, write), which sends them all in its write phase. It records each version's row
// and its node's facts on its revision, for the drain to cause.
func (s *Service) writeRevisions(ctx context.Context, tx pgx.Tx, revisions []queryRevision, writer model.Actor) error {
	for index := range revisions {
		revised := &revisions[index]
		id := revised.document.id
		version, err := queueVersionInsert(ctx, tx, id, revised.markdown, []model.Actor{writer}, false, nil, nil, RenderStamp{})
		if err != nil {
			return err
		}
		owner, err := ReadVersionOwner(ctx, tx, id)
		if err != nil {
			return err
		}
		node, err := WriteVersionNode(ctx, tx, owner, version.Number, writer, version.CreatedAt)
		if err != nil {
			return err
		}
		record := revised.record
		stands := revised.document.query == graphstore.QueryDecisions ||
			revised.document.indexed && revised.markdown == revised.document.markdown
		if err := write(ctx, tx, func(b *store.WriteBatch) error {
			if err := QueueVersionRender(b, id, version.Number, record); err != nil {
				return err
			}
			if stands {
				queueRevisionStand(b, id, version.Number, s.markingRule)
				restoreReindexQueue(b, revised.document)
			}
			return nil
		}); err != nil {
			return err
		}
		revised.version, revised.node = version, node
	}
	return nil
}

// queueRevisionStand queues on b the stand of the block index of the document artifactID at
// version number, a version the drain wrote that no block pass is owed (writeRevisions): the
// revision fence's own statement (refs.RevisionFenceStatement) at the marking rule rule, as the
// index pass of one document stands its row (refs' BlockIndexing.queueStand). The version's insert,
// queued before it, owes the document its index (document_block_versions_owe, migration 0122), and
// the fence admits a stand over that owed row. Two kinds of version are owed no pass. One stores
// the bytes of the version before it, whose block index stood at that version: its blocks are that
// version's, byte for byte. The other is any version of an issue's decisions query node: the node
// holds no fragment of a room and no block, no block pass states its versions and the tree holds no
// member of it (R15), and its version 1 is indexed as the empty document in the create's own write
// (api's queueDecisionsFirstVersion). Its bytes move with every ask, decision and reading the query
// takes, and a write that moves them and marks no query owed, as an ask's create does, leaves them
// to the issue's next drain, a recorded result's say, whose version of the query then stores other
// bytes than the version before it, which may itself still owe its index. Either way the coverage
// read lists no document owed for it (api's owedDocumentsStatement) and still draws each missing
// check, and, once the re-index queue stands as it did before the insert (restoreReindexQueue), the
// block-index tick has nothing of it to do. A version of a document of an issue room whose
// rendering moved, or whose block index did not stand at the version before, stays owed for the
// reconciliation, which indexes the room. A stand the fence refuses fails the write, as the pass's
// does.
func queueRevisionStand(b *store.WriteBatch, artifactID string, number, rule int) {
	b.Queue(fmt.Sprintf("stand the blocks of %s indexed at version %d", artifactID, number),
		refs.RevisionFenceStatement, artifactID, number, rule).QueryRow(func(row pgx.Row) error {
		// The one column says the row was written; nothing reads its value.
		if err := row.Scan(nil); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return fmt.Errorf("the revision fence refused the stand of the blocks of %s at version %d, which the drain wrote and no block pass is owed",
			artifactID, number)
	})
}

// restoreReindexQueue queues on b, after the stand of a version the drain wrote that no block pass
// is owed (queueRevisionStand), the delete of the re-index queue rows that the version's insert
// made for document.
//
// A decisions query node holds no fragment of a room and no block, and no source's text belongs
// to it (R15). queueSettleDecisionsQueryQueues clears all its re-index debt, even if it stood
// before the version insert.
//
// For every other query document, only the rows of refs_grammar_owed and refs_forms_owed that the
// version's insert made and that did not stand before it are deleted: of the two rows every
// version insert owes refs_grammar_owed (trigger artifact_versions_refs_grammar_owed, function
// refs_grammar_owe_version, migrations 20261103205037 and 20261103205041), its own text's, kind
// artifact, and its scope's, and the one row it owes refs_forms_owed (trigger
// artifact_versions_refs_forms_owed, function refs_forms_owe_version, migrations 20261117025900
// and 20261117025904), kind artifact. revisedDocumentsStatement read which of them stood, in the
// drain's read phase (queryDocument's textQueued, scopeQueued and formsQueued). A row that stood
// is left: the insert's trigger only moved its enqueued_at, and it is still owed for the reason it
// was owed (for refs_forms_owed, a real debt of an older build's write).
// Deleting an insert-only forms row fires the Decisions relay (migration 20261126040100).
// In a separate statement, remove the live row it made only if no live row already stood. The
// relay does not update a standing row. Nothing here owes or settles the Decisions seed queue.
//
// Left in either queue, a row the insert made owes the document its block index again at the next
// tick, after the stand: the block-index tick's text pass drains refs_grammar_owed's artifact row
// by owing the document an index (reindexOwedText, drainOwedDocument, oweDocumentIndex), and the
// scope row does the same where the document's own text writes a `#id` (reindexScope); the forms
// drain (RunRefsFormsReconciliation, drainFormsRoomDocument) drains refs_forms_owed's artifact row
// by owing the document a block index (oweDocumentIndex) and running its room's pass. The coverage
// read then lists the document owed and draws no gap until that pass commits. None of those rows is
// owed any work here. A version that stores the bytes of the version before it, whose index stood,
// holds the text this build already read with the whole grammar and its reference forms at that
// version - or, where an older build wrote that version, still holds its own standing row in the
// queue - and the same question blocks, so its scope's `#id`s resolve as they did. A version of
// the decisions query holds no block, no member and no reference the index reads (R15; api's
// queueDecisionsFirstVersion indexes its version 1 handed no text), and no source's text belongs
// to it; left in refs_forms_owed, its artifact row would likewise draw a forms pass that reads no
// text of it.
//
// The read is still true when the batch runs, because every writer that can add a row of one of
// these documents holds the issue's owner lock, which the drain holds from its read phase to its
// COMMIT (drainMark). The rows of a document are inserted by four trigger families alone. The two
// version-insert triggers (refs_grammar_owe_version and refs_forms_owe_version) fire in a version
// write, and every version write of an issue's document holds that issue's owner lock first
// (lockArtifactOwner; the conversion takes it with store.LockOwner, and so does the drain). The
// delete triggers on refs and block_refs that owe refs_forms_owed (migrations 20261117025906 and
// 20261117025907) fire only in an index pass or document removal under the document owner's lock
// (or in refs.RebuildAll's orphan sweep, which deletes only rows of gone documents). The asks'
// scope triggers (refs_grammar_owe_ask_scope, migration 20261103205039) name the document an ask's
// block is on, new or old: an ask block of a converted issue names the issue's room, its tree
// artifact (createAskBlock, the conversion's moveAsks), which is no query document, so no new block
// names one of these documents; the old block names one in the conversion's moveAsks, under the
// issue's owner lock, and the decisions step points an ask at the spec (issueRestore.moveRows)
// under the spec's owner lock, which is the issue's. No ask names the decisions query, which holds
// no block. The ticks' passes and refs.RebuildAll delete rows with no owner lock; a row one of them
// deletes between the read and the batch is inserted again by the version's own trigger and left
// standing, which costs the document one pass and loses nothing, and a settle of theirs guarded by
// the enqueued_at it listed finds the time the trigger moved and deletes nothing.
func restoreReindexQueue(b *store.WriteBatch, document queryDocument) {
	if document.query == graphstore.QueryDecisions {
		queueSettleDecisionsQueryQueues(b, document.id)
		return
	}
	kinds := make([]string, 0, 2)
	if !document.textQueued {
		kinds = append(kinds, "artifact")
	}
	if !document.scopeQueued {
		kinds = append(kinds, "scope")
	}
	switch {
	case len(kinds) > 0 && !document.formsQueued:
		b.Queue(fmt.Sprintf("put the re-index queues of %s back as they stood before its version", document.id), `
			with grammar as (delete from refs_grammar_owed where id = $1::uuid and kind = any($2::text[]))
			delete from refs_forms_owed where id = $1::uuid and kind = 'artifact'`, document.id, kinds)
	case len(kinds) > 0:
		b.Queue(fmt.Sprintf("put the re-index queue of %s back as it stood before its version", document.id),
			`delete from refs_grammar_owed where id = $1::uuid and kind = any($2::text[])`, document.id, kinds)
	case !document.formsQueued:
		b.Queue(fmt.Sprintf("put the forms re-index queue of %s back as it stood before its version", document.id),
			`delete from refs_forms_owed where id = $1::uuid and kind = 'artifact'`, document.id)
	}
	if !document.formsQueued && !document.decisionsFormsQueued {
		b.Queue(fmt.Sprintf("clear the Decisions forms debt relayed by restoring %s's queue", document.id),
			`delete from refs_decisions_forms_owed where id = $1::uuid and kind = 'artifact'`, document.id)
	}
}

// settleDecisionsQueryQueuesStatement clears the grammar and older forms queue rows of a
// Decisions query node: its refs_grammar_owed rows and its refs_forms_owed row. The query node
// holds no indexable text.
const settleDecisionsQueryQueuesStatement = `
	with grammar as (delete from refs_grammar_owed where id = $1::uuid and kind in ('artifact', 'scope'))
	delete from refs_forms_owed where id = $1::uuid and kind = 'artifact'`

// settleDecisionsQueryFormsStatement removes the live and seed Decisions forms rows of a Decisions
// query node. It runs after settleDecisionsQueryQueuesStatement, so it removes any row that
// statement relayed too.
const settleDecisionsQueryFormsStatement = `
	with seed as (delete from refs_decisions_forms_seed_owed where id = $1::uuid and kind = 'artifact')
	delete from refs_decisions_forms_owed where id = $1::uuid and kind = 'artifact'`

// queueSettleDecisionsQueryQueues queues on b the delete of every re-index queue row naming the
// decisions query node artifactID (settleDecisionsQueryQueuesStatement), after its version insert
// (restoreReindexQueue, SettleDecisionsQueryQueues).
func queueSettleDecisionsQueryQueues(b *store.WriteBatch, artifactID string) {
	b.Queue(fmt.Sprintf("clear the re-index queues of the decisions query %s", artifactID),
		settleDecisionsQueryQueuesStatement, artifactID)
	b.Queue(fmt.Sprintf("clear the Decisions forms queues of the decisions query %s", artifactID),
		settleDecisionsQueryFormsStatement, artifactID)
}

// SettleDecisionsQueryQueues clears all re-index rows naming the Decisions query node. Its first
// version's writers (queueDecisionsFirstVersion and writeDecisionsQuery) call it after indexing
// version 1, which leaves the scope row the version insert's trigger made.
func SettleDecisionsQueryQueues(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		queueSettleDecisionsQueryQueues(b, artifactID)
		return nil
	})
}

// drainOwedQueryMarks is the block-index tick's pass over what requests left owed: first the fills
// a request lost (fillLostDigests), then the marks (issue_query_marks). It drains up to
// queryMarkBatch marks, oldest first by the tuple sequence that marked each, each issue's fill and
// drain in transactions of their own (drainQueryMark), as the tick's drain (tickDrain): the
// versions it writes, and their artifact.version, name QueryDrainActor, not any writer that marked
// the issue. It publishes what each appended once it has committed, a fill that committed before
// its drain failed included, and counts the issues it drained in tick.Queries. A mark it cannot
// drain is logged (drainLogLevel) and left for the next tick. It reports whether the batch was
// full. Its fills and drains wait for their locks with no bound of their own (wait 0): no caller's
// answer waits on them, and they are what a request's drain that met its bound leaves its work to
// (DrainOwedQueries).
func (s *Service) drainOwedQueryMarks(ctx context.Context, tick *BlockIndexTick) (bool, error) {
	if err := s.fillLostDigests(ctx); err != nil {
		return false, err
	}
	rows, err := s.store.Pool.Query(ctx, queryMarksStatement, queryMarkBatch)
	if err != nil {
		return false, fmt.Errorf("list the issues whose queries are owed: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("list the issues whose queries are owed: %w", err)
	}
	for _, issue := range issues {
		appended, drained, err := s.drainQueryMark(ctx, issue, tickDrain, 0)
		for _, event := range appended {
			s.events.Publish(event)
		}
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			slog.Log(ctx, drainLogLevel(err), "dispatch: block index could not drain the queries an issue owes", "issue", issue, "error", err)
			continue
		}
		if drained {
			tick.Queries++
		}
	}
	return len(issues) == queryMarkBatch, nil
}
