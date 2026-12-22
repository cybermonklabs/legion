package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// settleStep is what a settlement's stage leaves for the stage after it (settleRoomWithin).
type settleStep int

const (
	// settleDone ends the settlement, with the outcome the stage reports beside it: the stage
	// committed the document's version, stopped short, or left the document to whatever owns its
	// settlement now.
	settleDone settleStep = iota
	// settleOn is no ending: the stage left the settlement going on, and the outcome beside it is
	// nothing. Only settleRoomWithin reads it; a settlement never ends on it.
	settleOn
	// settleStampOnly is the one stage ending that names the stage after it: the document moved
	// under the settlement's read, so the block-id stamp applyStamp wrote into the room is all
	// this settlement commits, and settleRoomWithin goes on to commitStamp and to no stage after
	// it. Only applyStamp answers it, and the outcome beside it is nothing.
	settleStampOnly
)

// settlement is one document's settlement, as its stages run it (settleRoomWithin): the room it
// settles, that room's state and the live instance it holds for the whole settlement, the room
// generation it stands at, the transaction and ledger its stages write through, what they read of
// the document and whom its version credits, what they wrote into the room, and how the settlement
// reports a stop short. The stages hand each other everything here; what one stage alone uses
// stays a local of that stage.
type settlement struct {
	service    *Service
	room       string
	state      *roomState
	doc        *crdt.Doc
	generation uint64
	// stoppedShort is the outcome of a settlement that stopped short with err having written
	// nothing into the room (settleRoomWithin).
	stoppedShort func(error) settleOutcome
	// cursor is the cursor of the instance this settlement holds (doc), which gates the room
	// updates it stores and its repairs, and takes them in once they are stored
	// (commitSettlement).
	cursor *roomCursor
	ledger *Ledger
	tx     pgx.Tx
	// copies is the project whose copy lock each attempt of this settlement holds before its
	// transaction begins (settlementHold), "" for none. needsCopies ends an attempt whose try of
	// that lock found another transaction holding it, having written nothing (waitForCopies): the
	// next attempt holds the lock first, so no transaction of the settlement waits for it.
	copies      string
	needsCopies bool
	// needsCarry ends an attempt whose carry found the lock of the list of terms its approval is
	// judged against held by another transaction (ErrFormGateBusy), having written nothing into
	// the room (waitForCarry): claimRoom waits for that lock with no transaction open
	// (waitForCarryHold), and the next attempt reads it again and holds it last before its
	// transaction begins (settlementHold).
	needsCarry bool
	// lists is the comment lists whose watermark rows each attempt of this settlement holds before
	// its transaction begins (settlementHold, replyListsOf): the lists of the replies naming a part
	// of an ask whose index the settlement may write, whose mark takes those rows
	// (refs.ItemIndexing.Queue). needsLists ends an attempt whose transaction read a list the hold
	// did not cover (checkReplyLists), having written nothing into the room: the next attempt reads
	// the lists again and holds them.
	lists      []store.Owner
	needsLists bool
	// needsCatchUp ends the read-only attempt before waiting on the room's shared catch-up
	// mutex or applying any remote history. The next attempt rechecks owner and document state.
	// readCursor is what the room's cursor held when that attempt found it behind
	// (catchUpOutside).
	needsCatchUp bool
	readCursor   int64
	owner        artifactOwner
	latest       latestVersionRow
	// issueClosed is the document's issue row as this settlement's transaction read it under the
	// issue's owner lock (lockArtifactOwner): true for a closed issue, false for an open one and
	// for a document of no issue, so its zero value is open. A closed issue's document settles as
	// an open one's does, and every rule of the settlement that differs on a closed issue goes by
	// this row, never by the room's record of the issue (roomState.closed): a close this process
	// has not heard of yet leaves that record open.
	issueClosed bool
	// first is the settlement's read of the room before its repairs, read at an exact commit
	// position; read is that read's tree, and markdown, offsets and renderErr are what it renders
	// as, which the version reuses when it is rendered from this same tree unchanged
	// (commitVersion).
	first     settlementRead
	read      *pmdoc.Node
	markdown  string
	offsets   []pmdoc.BlockOffset
	renderErr error
	credit    settlementVersionCredit
	// slots holds a suppression slot for each update this settlement writes into the room, in the
	// order the room's persistence worker is handed them, and updates holds those updates. Every
	// path after a write finishes or discards all of them. stamp is the block-id stamp this
	// settlement wrote into the room, nil for none; it is stored with the settlement's other
	// appends, after the reconciliation (storeRepair).
	slots   []*suppressSlot
	updates [][]byte
	stamp   []byte
	// renamed are the ask blocks the stamp renamed, and carried is whom each of them carried as
	// the room's state held it before the stamp (recordStampedAskBlocks). Both are recorded
	// durably in the transaction that stores the stamp, whichever way it commits
	// (recordStampedAskAuthors).
	renamed []stampedAsk
	carried map[string]model.Actor
	// reconciled is the tree the ask blocks are reconciled on, the stamp's when it stamped ids;
	// versioned is the one the version is rendered from, read again after the repairs when the
	// settlement wrote any.
	reconciled     *pmdoc.Node
	versioned      *pmdoc.Node
	reconciliation settlementReconciliation
	// readHead is the head of the document's stored history this settlement read under the
	// document's lock, before it stored anything (readLocked). snapshotCursor is the head the
	// version records (doc_update_version), through which every one of the room's updates it holds
	// is stored; it equals readHead when the settlement stored no update (savedNothing).
	readHead       int64
	snapshotCursor int64
	// published are the events this settlement appended, published once its transaction commits.
	published []model.Event
}

// savedNothing reports whether this settlement wrote nothing that a later move of an approval
// request reads, given whether it writes a version (versioning): it writes no version, stores no
// update in the document's history - none of the room's updates, no block-id stamp and no ask- or
// check-block repair, so the head it leaves is the head it read (readHead) - and lists no author,
// neither a pending author nor an in-flight credit. A reopen's move reads the latest version and
// the editor kept for it (FollowClosedIssueVersions); what else such a settlement writes - block
// events in SettlementActor's name, the settled version's number in their payloads, the recorded
// author of an unindexed ask block - changes neither. A settlement armed while another one commits,
// as the resumption's pick of the row that one is about to delete arms it, finds nothing owed and
// is such a settlement.
func (st *settlement) savedNothing(versioning bool) bool {
	return !versioning && st.snapshotCursor == st.readHead && len(st.credit.authors) == 0
}

// skipUnreadableSettlement reports whether err stops a settlement at a document whose tree it cannot
// read, and logs it: a tree outside the Proof schema, which a replacement from markdown repairs, or
// an element this build does not know (ErrDocNewerContent), which a newer build wrote while two
// builds serve one database - in the tree, or in the version a human approved, without which the
// version write cannot tell whether his approval carries (carryApproval). The settlement writes no
// version and records no failure, and the document stays unsettled for a later settlement - a
// repair's, or one on a build that reads the element, which the log names. The line goes to
// logger, the settling service's (logTo).
func skipUnreadableSettlement(logger *slog.Logger, room string, err error) bool {
	switch {
	case errors.Is(err, ErrDocNewerContent):
		var newer *NewerContentError
		var elements []string
		var heldIn slog.Attr
		if errors.As(err, &newer) {
			elements = newer.Elements
			if newer.Version > 0 {
				heldIn = slog.String("held_in", fmt.Sprintf("version %d", newer.Version))
			}
		}
		logTo(logger).Warn("dispatch: settle document holding an element this build cannot read; no version written; a build that reads the element writes it",
			"room", room, "error", LoggedError(err), "elements", elements, heldIn)
	case errors.Is(err, ErrDocSchema):
		logTo(logger).Error("dispatch: settle document outside Proof schema", "room", room, "error", LoggedError(err))
	default:
		return false
	}
	return true
}

// settleRoomWithin settles room under parent and reports how the settlement ended (settleOutcome),
// leaving what follows to its caller. A timer's settlement runs under no deadline; the one
// Shutdown runs gets its drain budget. When parent ends first the settlement's database work is
// cancelled and its transaction rolls back, and nothing retries it or counts it as a failure: the
// document's pending-settlement row leaves it to resume (onLoadDocument, RunSettlementResumption).
// So does a settlement that has to write into a room Shutdown has begun closing, which refuses the
// write (allowInject).
//
// Once Shutdown has begun closing room, a settlement loads no room of it - a room Shutdown closed
// stays closed, its settlement left to resume - unless mayLoad says this is Shutdown's own
// settlement of a document whose settlement this process had armed: the timer Shutdown stopped
// would have loaded the room, and a cold write (publishLiveWrite) arms one with no room resident.
//
// The settlement itself does only what no caller can do after it: a settlement that wrote into
// the room and cannot finish fails the room, whose reload arms the settlement again, and one whose
// room holds a replaced stored history closes the room for a reload (reloadReplacedRoom). The
// retries, the re-arming and the shutdown's log lines are its caller's: the timer's settlement and
// Shutdown's do them (followUpSettlement), and a caller that runs it synchronously and answers for
// its outcome itself reports the reason instead (settleOwedNow).
//
// A closed issue's document settles as an open one's does. Nothing that arms a settlement, or
// decides whether one goes on, reads whether the issue is closed. The settlement reads the issue's
// state only to decide what it writes, and only from the issue row its transaction locks
// (issueClosed). The issue's close ends a settlement it finds armed or running only as every move
// of the room's generation does (closeRecordLocked), and the document's pending-settlement row
// leaves that settlement to resume. The one settlement a closed issue ends besides is one whose
// room took an update the append gate refused because the issue closed more than closeMargin
// before the room took it: that room holds text the store never will, so the settlement saves
// nothing of it, fails no room and counts no failure, and the room's close and the resumption
// after it settle the document from the store (endOnRefusedUpdate).
//
// A removed document owes no settlement: the removal (api's removeArtifact) deletes its versions,
// its stored updates and its pending-settlement row with its artifacts row, and closes its room on
// every process once it has committed. A settlement already past its generation check when that
// commit lands - one that queued behind the removal for the document's owner lock, or that started
// before this process's eviction or another process's announcement reached its room - stops short
// on the row that has gone: the latest version, the owner row, or the room's load reads nothing.
// It ends there, saying nothing and retrying nothing, so no retry warms a room over the row
// (documentRemoved). An earlier build's delete removed no row: it kept the document's versions,
// its stored updates and its pending-settlement row, and marked the artifacts row; no route of
// this build writes that mark. A settlement of a marked document ends the same way, saying
// nothing, and keeps that row: one that has to load the room stops short on the load, and one that
// holds the room reads the mark once it holds the owner's lock, which that delete took too, and
// ends before it reads or writes the document.
//
// The settlement runs in stages, each of which answers settleOn where the settlement goes on and
// the step and outcome it ends on otherwise: it takes the room's live instance (take), tries the
// lock of the list of terms the carry of an approval is judged against before it reads or writes
// anything of the room (tryCarry), reads the document under the document's locks (readLocked),
// stamps the block ids the document lacks (applyStamp) and commits that stamp alone when the
// document moved under its read (commitStamp), reconciles the ask blocks (planRepairs), writes the
// repairs into the room and stores what it wrote (commitRepairs), and commits, with the document's
// version when the document reads differently from the latest one (commitVersion).
//
// No attempt waits inside its transaction for the lock of the list of terms: the hold takes it
// last before the transaction begins (settlementHold), the transaction tries it first (tryCarry),
// and the carry's own take only tries it too (WithCarryTry). An attempt that finds it held, having
// written nothing into the room, rolls back, waits for it holding nothing (waitForCarryHold) and is
// made again (waitForCarry); nothing counts that retry.
//
// A settlement is made for no run of the command bar (store.WithRun): it saves what the room's
// writers left in it, whoever they were, so it carries no run even when a request's context starts
// it - an issue's close settles its documents first on the closer's (api's
// settleIssueBeforeClose) - and none of its writes appends a changed_by_run tuple, as the room
// timer's settlement on a background context appends none: its write phase's batch is built for
// that context (store.NewWriteBatch), which carries no run.
func (s *Service) settleRoomWithin(parent context.Context, room string, generation uint64, mayLoad bool) settleOutcome {
	parent = store.WithRun(parent, "")
	// Under the test hooks the settlement is one invocation of its writer: every wait of every
	// attempt, and every attempt's transaction, shows the one name store.TestHookName gives it.
	if s.hooks != nil {
		parent = store.WithHoldApplicationName(parent, store.TestHookName(SettlementApplicationName, s.testBoot))
	}
	if s.beforeSettleStart != nil {
		s.beforeSettleStart(room)
	}
	return s.newSettlement(parent, room, generation).claimRoom(parent, mayLoad)
}

// newSettlement is a settlement of room at generation, as settleRoomWithin runs it under parent.
func (s *Service) newSettlement(parent context.Context, room string, generation uint64) *settlement {
	settle := &settlement{service: s, room: room, generation: generation}
	// stoppedShort is the outcome of a settlement that stopped short with err having written
	// nothing into the room: a retry, unless parent has ended, the document has been removed or
	// Shutdown refused the write. The generation it counts that retry's failure against is the one
	// the settlement stands at now, which its take reads again once the room is warm. An err that
	// is the append gate's refusal of an update the room took after its issue closed, or the
	// refusal of a flush of a room that holds an update the store never will, is no fault to
	// retry: it ends the settlement (endsOnRefusal, endOnRefusedUpdate). Nor is a carry's
	// lock of the list of terms another transaction holds (ErrFormGateBusy): the attempt, which
	// wrote nothing into the room, ends for claimRoom to wait for that lock and make it again
	// (waitForCarry).
	settle.stoppedShort = func(err error) settleOutcome {
		if endsOnRefusal(err) {
			return settle.endOnRefusedUpdate()
		}
		if errors.Is(err, ErrFormGateBusy) && parent.Err() == nil {
			return settle.waitForCarry(err)
		}
		next := settleRetry
		switch {
		case parent.Err() != nil:
			next = settleOutOfBudget
		case settle.documentRemoved(parent):
			return settleOutcome{}
		case s.shuttingDown(room) && errors.Is(err, ErrServiceUnavailable):
			next = settleRefusedInShutdown
		}
		return settleOutcome{next: next, err: err, generation: settle.generation}
	}
	return settle
}

// claimRoom is one settlement of settleRoomWithin's: once no retirement holds the room's record, it
// claims the record (roomState.settling) unless the service is stopping, the room has failed or its
// generation has moved, takes the room (take), and runs attempts (inTransaction) until one ends the
// settlement; it gives the claim back as it returns.
func (settle *settlement) claimRoom(parent context.Context, mayLoad bool) settleOutcome {
	s, room := settle.service, settle.room
	state := s.lockState(room)
	// A retirement that has reserved the record (roomState.retiring) is closing a room no one
	// holds: the settlement takes the room once that close has returned - the same room where ygo
	// refused the close, a fresh load of it where it closed.
	for retiring := state.retiring; retiring != nil; retiring = state.retiring {
		s.unlockState(room, state)
		if err := s.awaitRetirement(parent, room, retiring); err != nil {
			return settle.stoppedShort(err)
		}
		state = s.lockState(room)
	}
	if s.stopping.Load() || state.failed != nil || state.roomGeneration != settle.generation {
		s.unlockState(room, state)
		return settleOutcome{}
	}
	state.settling++
	s.unlockState(room, state)
	defer func() {
		state.mu.Lock()
		state.settling--
		s.unlockState(room, state)
	}()
	settle.state = state
	if step, outcome := settle.take(parent, mayLoad); step != settleOn {
		return outcome
	}
	for {
		settle.needsCatchUp, settle.needsCopies, settle.needsCarry, settle.needsLists = false, false, false, false
		outcome := settle.inTransaction(parent)
		if settle.needsCarry {
			// inTransaction's deferred rollback has released every database lock and connection
			// and discarded the ledger: the lock of the list of terms is waited for holding
			// nothing, and the next attempt holds it again, read afresh, before it begins.
			if err := s.waitForCarryHold(parent, room); err != nil {
				return settle.stoppedShort(err)
			}
			continue
		}
		if settle.needsCopies || settle.needsLists {
			// inTransaction's deferred rollback has released every database lock and connection;
			// the next attempt holds the project's copy lock, or the lists' watermark rows, before
			// it begins.
			continue
		}
		if !settle.needsCatchUp {
			return outcome
		}
		// inTransaction's deferred rollback has released every database lock and connection.
		if step, outcome := settle.catchUpOutside(parent); step != settleOn {
			return outcome
		}
	}
}

func (settle *settlement) inTransaction(parent context.Context) settleOutcome {
	s, room := settle.service, settle.room
	ledger := &Ledger{service: s, ownTx: true}
	defer ledger.Discard()
	defer func() { settle.tx, settle.ledger = nil, nil }()
	settle.cursor = s.cursorOf(settle.doc)
	// A take of the project's copy lock in this transaction tries it rather than wait for it
	// (withCopyTries): an attempt that finds it held ends, and the next holds it first. So does the
	// carry's take of the lock of the list of terms (WithCarryTry): an attempt whose carry finds it
	// held ends with ErrFormGateBusy, and claimRoom waits for it before the next (waitForCarry).
	ctx := WithCarryTry(withCopyTries(withRoomCursor(poolguard.WithTransactionTracking(withLedger(parent, ledger)), settle.cursor)))
	hold, lists, err := s.settlementHold(ctx, room, settle.copies)
	if err != nil {
		return settle.stoppedShort(err)
	}
	settle.lists = lists
	tx, err := s.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, hold...)
	if err != nil {
		return settle.stoppedShort(fmt.Errorf("begin document transaction: %w", err))
	}
	// Registered ahead of the rollback, so it runs once the transaction has ended: committed below
	// or rolled back by the deferred call that follows.
	if s.afterSettleTransaction != nil {
		defer s.afterSettleTransaction(room)
	}
	defer tx.Rollback(ctx)
	// Where the test hooks are on, the transaction names itself in pg_stat_activity for as long as
	// it runs (set_config's is_local: the pooled connection's own name, none, comes back when it
	// ends), so a test reading the database's sessions can tell a settlement from the other
	// document writes that wait on the same owner lock with the same statement: the block-index
	// pass, an edit, a rebuild. Production sends no such statement.
	if name := store.HoldApplicationName(ctx); s.hooks != nil && name != "" {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, name); err != nil {
			return settle.stoppedShort(fmt.Errorf("name the settlement transaction: %w", err))
		}
	}
	// Settlement decides everything before it writes anything: every write of the stages below
	// goes through write and queues on this ledger, and the queue runs back to back right before
	// the commit, so the transaction holds a transaction id only for those statements, not while
	// it renders the document, walks its anchors or carries an approval.
	ledger.writer = tx
	settle.ledger, settle.tx = ledger, tx
	owner, open, err := lockArtifactOwner(ctx, tx, room)
	if err != nil {
		return settle.stoppedShort(err)
	}
	// The issue's state is read under the owner's lock this transaction now holds, in the
	// statement after it (lockArtifactOwner), not the room's record of it: a close takes that lock
	// too, so a close this process has not heard of yet is read here, and no close commits until
	// this settlement's transaction ends.
	settle.owner, settle.issueClosed = owner, !open
	// A delete that committed while this waited for the owner's lock leaves nothing for it to
	// settle, and its pending row to the restore: the mark is read in the statement after the lock
	// (lockArtifactOwner's Removed), as documentRemoved reads it for a settlement that stopped short.
	if owner.Removed {
		return settleOutcome{}
	}
	if err := lockSettlementFence(ctx, tx, room); err != nil {
		return settle.stoppedShort(err)
	}
	// Before anything is read or written into the room: the lock of the list of terms the carry
	// of an approval is judged against, tried (tryCarry), and the comment lists the hold covered,
	// read again (checkReplyLists).
	if step, outcome := settle.tryCarry(ctx); step != settleOn {
		return outcome
	}
	if step, outcome := settle.checkReplyLists(ctx); step != settleOn {
		return outcome
	}
	// The owner is read under its lock in this transaction, so the repairs settlement injects
	// below do not read it again: that read would be a second pooled connection taken while
	// this transaction holds one, which is what deadlocks the pool.
	ctx = withOwnerVerified(ctx)
	if step, outcome := settle.readLocked(ctx); step != settleOn {
		return outcome
	}
	switch step, outcome := settle.applyStamp(ctx); step {
	case settleStampOnly:
		// The document moved under the settlement's read, so the stamp in the room is all it
		// commits. Committing it here rather than below keeps the reconciliation, and every pending
		// row it marks, out of the transaction that holds the stamp's pending row; a copy lock this
		// transaction holds it took before the stamp (lockCopiesBeforeStamp), ahead of that row.
		_, stamped := settle.commitStamp(ctx)
		return stamped
	case settleDone:
		return outcome
	}
	if step, outcome := settle.planRepairs(ctx); step != settleOn {
		return outcome
	}
	if step, outcome := settle.commitRepairs(ctx); step != settleOn {
		return outcome
	}
	_, outcome := settle.commitVersion(ctx)
	return outcome
}

// settlementHold is the locks a settlement of room takes first, held before its transaction
// begins: the document owner's lock (artifactOwnerHold), then the document's room
// (lockSettlementCursor), then, where an earlier attempt found it held elsewhere, the copy lock of
// the document's project, copies (lockProjectCopies, waitForCopies), which the transaction takes
// right after the room, then the lock of the list of terms the carry of an approval of the
// document is judged against (Service.carryHold, read on the pool), which the transaction tries
// before it writes anything into the room (tryCarry), and last the watermark rows of the comment
// lists the settlement may mark (replyListsOf, read on the pool), which the transaction takes
// without waiting in its first round trip and holds to its mark in its write phase
// (store.HoldStep.AwaitingCommentWatermarks). Whether Shutdown has begun is read once the owner is
// held: a Shutdown that begins while the hold waits for the owner ends the hold there
// (store.ErrHoldEnds). The transaction then tries the room, copy and form locks without waiting.
// A document the read does not find takes no hold, and
// the transaction's own read of it stops the settlement short. A read that fails answers its
// error, and the settlement stops short before its transaction begins, with nothing written, for
// its retry (settlement.stoppedShort). It answers the lists it holds beside the steps.
func (s *Service) settlementHold(ctx context.Context, room, copies string) ([]store.HoldStep, []store.Owner, error) {
	owner, ok, err := s.artifactOwnerHold(ctx, room)
	if err != nil || !ok {
		return nil, nil, err
	}
	steps := []store.HoldStep{
		owner.Then(func(context.Context, store.Queryer) error {
			if s.shuttingDown(room) {
				return store.ErrHoldEnds
			}
			return nil
		}),
		store.HoldKeys(store.RoomKey(room)),
	}
	if copies != "" {
		steps = append(steps, store.HoldKeys(ProjectCopiesKey(copies)))
	}
	carry, err := s.carryHold(ctx, room)
	if err != nil {
		return nil, nil, err
	}
	steps = append(steps, carry...)
	lists, err := replyListsOf(ctx, s.store.Pool, room)
	if err != nil {
		return nil, nil, err
	}
	if len(lists) > 0 {
		steps = append(steps, store.HoldStep{}.AwaitingCommentWatermarks(lists...))
	}
	return steps, lists, nil
}

// replyListsRead is the comment lists of the replies naming a part of an ask whose index a
// settlement of the document ($1, and $2 its id as text) may write: an ask whose block the
// document holds, among them a copy's own and a decided ask whose wording it restores
// (restoreDocumentDecidedWordings), and the open approval ask naming the document, which its
// version moves or its carry answers (MoveApprovalAsk, answerApprovalAsk). Each list once, as an
// issue key or an artifact id.
const replyListsRead = `
	select distinct reply.issue_key, reply.artifact_id::text
	from (
		select a.id from asks a where a.block_artifact_id = $1::uuid
		union
		select a.id from asks a
		where a.kind = 'approval' and a.state = 'open' and ` + ApprovalDocumentsJSONPath + ` ? $2::text
	) owned
	join ask_blocks b on b.ask_id = owned.id
	join comments reply on reply.replies_to_block = b.node_id
	order by 1, 2`

// replyListsOf reads, through q, the comment lists a settlement of room may mark (replyListsRead).
func replyListsOf(ctx context.Context, q store.Queryer, room string) ([]store.Owner, error) {
	rows, err := q.Query(ctx, replyListsRead, room, room)
	if err != nil {
		return nil, fmt.Errorf("read the comment lists replying to the asks of document %s: %w", room, err)
	}
	lists, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Owner, error) {
		var issue, artifact *string
		if err := row.Scan(&issue, &artifact); err != nil {
			return store.Owner{}, err
		}
		return *store.OwnerOf(issue, artifact), nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the comment lists replying to the asks of document %s: %w", room, err)
	}
	return lists, nil
}

// artifactOwnerRead is the read of a document's issue that artifactOwnerHold makes on the pool.
const artifactOwnerRead = `select issue_key from artifacts where id = $1`

// artifactOwnerHold is the hold of the owner lock lockArtifactOwner takes for the document
// artifactID names - its issue's, or for a document of no issue its own - read from the artifact
// row on the pool (artifactOwnerRead), since a document never moves to another owner. A read that
// finds no row answers false and no error, and holds nothing: the transaction's own read finds the
// document gone. A read that fails answers its error.
func (s *Service) artifactOwnerHold(ctx context.Context, artifactID string) (store.HoldStep, bool, error) {
	var issue *string
	switch err := s.store.Pool.QueryRow(ctx, artifactOwnerRead, artifactID).Scan(&issue); {
	case errors.Is(err, pgx.ErrNoRows):
		return store.HoldStep{}, false, nil
	case err != nil:
		return store.HoldStep{}, false, fmt.Errorf("read the owner of document %s before its transaction: %w", artifactID, err)
	}
	return store.HoldOwners(*store.OwnerOf(issue, &artifactID)), true, nil
}

// lockSettlementFence queues the take of the document's document_block_versions row `for no key
// update`, the revision fence's row (R23 of this change), as the settlement's first write: right
// after its owner lock, and ahead of every statement the settlement queues, so the write phase
// takes the row before anything else it writes. Whether a settlement writes a version is decided
// only in commitVersion, after reconcileAskBlocks has opened the asks of new ask blocks and
// followed each one for a session author, which writes that session's node (asks.Follow); the
// version's own fence - the version row's trigger (document_block_versions_owe, migration 0122)
// and refs.BlockIndexing's own - comes after that node. The lock order written on
// api/inbox_read.go's markInboxReadThreads has a writer under the fence take its row before any
// node, tuple or projection row it writes, so every settlement takes it here, since any of them
// may write a version. Those later takes of the same row in this transaction wait on nothing.
// Every document holds the row from its first version on; a document with none has no row, and
// the insert of its first version makes it. The take is queued rather than run, as every write of
// the settlement is: a row lock assigns the transaction its id, which the read phase holds none
// of.
func lockSettlementFence(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return writeExec(ctx, tx, fmt.Sprintf("take the revision fence of document %s", artifactID), `
		select 1 from document_block_versions where artifact_id = $1 for no key update
	`, artifactID)
}

// take is what the settlement takes of its room before it opens a transaction: the room warmed
// where no browser holds it, the live instance it settles, and the generation that instance stands
// at. mayLoad is its caller's answer for a document Shutdown has begun closing: a room of one
// stays closed unless this is Shutdown's own settlement of a document whose settlement this
// process had armed (settleRoomWithin).
func (st *settlement) take(parent context.Context, mayLoad bool) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	shuttingDown := s.shuttingDown(room)
	if shuttingDown && !mayLoad && s.srv.GetDoc(room) == nil {
		return settleDone, settleOutcome{}
	}
	if s.srv.GetDoc(room) == nil {
		state.mu.Lock()
		state.settleWarming = true
		s.unlockState(room, state)
		// The warm-up carries the service's own mark (withOwnerVerified), so allowInject does not
		// read the issue for it: it applies nothing, and a closed issue's document settles as an
		// open one's does, so the refusal a closed issue makes of a caller's injection is not
		// this load's to meet. A late departure's settlement hands it the settlement's mark too,
		// through parent (settleLastPeer, withSettlementLoad).
		warmCtx := withOwnerVerified(parent)
		if shuttingDown {
			warmCtx = withShutdownLoad(warmCtx)
		}
		err := s.srv.Apply(warmCtx, room, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
		state.mu.Lock()
		state.settleWarming = false
		s.unlockState(room, state)
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return settleDone, st.stoppedShort(fmt.Errorf("warm document for settlement: %w", err))
		}
	}
	// Hold the live document for the whole settlement: reading the room again later could return
	// nil, and every later stage would dereference it. A nil here is a close that retired the room
	// since the generation check in settleRoomWithin or the warm-up above, and the retry this
	// settlement stops short into decides by the room's generation (retrySettleLocked). A close
	// that moved it - an eviction, a room's failure, a close of a room whose stored history was
	// replaced, an issue's first close of the record - ended this arming: the retry counts nothing
	// and arms nothing, and the document is left to what that close arranged, a reload, the
	// document's next load or the resumption. A close that did not - ygo's idle sweep, the close
	// of the room at its issue's reopen, a repeated close of a record that already reads closed -
	// is followed by no load that arms the settlement, and this settlement took the arming it ran
	// on, so the retry arms it again, and that settlement warms the room.
	if s.afterSettleWarm != nil {
		s.afterSettleWarm(room)
	}
	doc := s.srv.GetDoc(room)
	if doc == nil {
		return settleDone, st.stoppedShort(fmt.Errorf("hold the room to settle: %w", errRoomReplaced))
	}
	st.doc = doc
	// The settlement waits for none of the room's updates to reach its persistence: it stores
	// every update of the room through the point it reads the room at itself, under the document's
	// advisory lock (readSettlementTree), and an update the room commits after that point is no
	// part of its version. A wait for the room's worker could only wait on that same lock.
	state.mu.Lock()
	st.generation = state.roomGeneration
	s.unlockState(room, state)
	return settleOn, settleOutcome{}
}

// keep records a suppression slot and the update it suppresses, in the order the room's
// persistence worker is handed them.
func (st *settlement) keep(slot *suppressSlot, update []byte) {
	if slot != nil {
		st.slots, st.updates = append(st.slots, slot), append(st.updates, update)
	}
}

// finishSlots hands the room's persistence every update this settlement wrote into the room, now
// that its transaction holds them.
func (st *settlement) finishSlots() {
	for index, slot := range st.slots {
		st.service.finishSuppressedPersistence(slot, st.updates[index])
	}
}

// abandon ends a settlement that cannot finish. What it wrote is in the room and its browsers
// and will never reach the store through this settlement, so its slots are discarded and the
// room fails, which reloads the document from the store and leaves its settlement to that load.
// A settlement that wrote nothing stops short as one that met any other fault does. Its
// transaction rolls back, so the authors it read stay where they were, it marked no in-flight
// credit, and the room updates it stored are left to the room's persistence.
//
// A store write the append gate refused because the document's issue closed (ErrIssueClosed) is
// the first order of a refused update, and fails no room whether or not the settlement wrote
// into it: the room closes for its issue instead (endOnRefusedUpdate). So is a flush refused
// because the room's instance holds an update the store never will (errRoomDroppedRefusal): the
// refusal that dropped it closes the room, and the room's failure closes it for a commit ygo
// logged unobserved (classifyDrained).
func (st *settlement) abandon(err error) settleOutcome {
	if endsOnRefusal(err) {
		return st.endOnRefusedUpdate()
	}
	if len(st.slots) > 0 {
		st.service.discardSuppressedPersistence(st.room, st.slots...)
		st.service.failRoom(st.room, err)
		return settleOutcome{next: settleRoomFailed, err: err}
	}
	return st.stoppedShort(err)
}

// endsOnRefusal is whether err, a settlement's failed store write, ends the settlement on an update
// of its room the store never takes (endOnRefusedUpdate) rather than as a fault: the closed
// issue's refusal of its own flush (ErrIssueClosed), or the refusal of a flush of an instance
// that holds an update the store never will (errRoomDroppedRefusal).
func endsOnRefusal(err error) bool {
	return errors.Is(err, ErrIssueClosed) || errors.Is(err, errRoomDroppedRefusal)
}

// endOnRefusedUpdate ends a settlement whose room took an update the append gate refused because
// the document's issue closed more than closeMargin before the room took it (ErrIssueClosed,
// observedBeforeClose). That update is in the room's tree and never in the store, so a version of
// that tree would save text the closed issue refused. The settlement therefore saves nothing of
// this room: it discards the updates it wrote into the room, fails no room, starts no retry and
// counts no failure, and its transaction rolls back, which keeps the document's
// pending-settlement row. The room closes for its issue (refuseClosedIssueAppend), so its
// browsers reconnect read-only to a room loaded from the store, and the resumption settles the
// document from there (resumeOwedSettlements).
//
// The refusal reaches a settlement in one of two orders. In the first, the settlement's own store
// write meets it: its flush of the room's updates (Ledger.flushThrough, storeRepair) answers
// ErrIssueClosed, and abandon or stoppedShort ends here. In the second, the room's persistence
// worker met it first, took the room instance's mark (roomInstance.issueCloseStarted) and dropped
// the update from the room's queue, so no flush of this settlement stores or refuses it, and the
// settlement ends here on the mark (roomRefusedUpdate). Whichever meets the refusal first takes
// that mark and starts the room's close; the call here starts nothing when the mark is taken.
//
// The same mark is taken when the gate refuses the room's parked bytes (storeParked, on the
// peer's apply path, not the persistence worker's). Those bytes carry no observed time, so the
// refusal can come at any time after the close, and they are in no tree. The settlement ends here
// on that mark too (roomRefusedUpdate): the room closes for its issue all the same, and the
// document settles from the store as above.
//
// It ends as well on a room whose instance holds an update the store never will
// (roomCursor.refusalDropped), which the second read finds too: the gate refused it, for the
// closed issue or for the document's delete, or ygo logged it unobserved (classifyDrained). That
// update is in the tree and the store never takes it, after a reopen or a restore as before. The
// call that dropped a refused update starts the room's close when it returns (StoreUpdateStored),
// and the mark is taken before that, under the document's lock; the drain that met an unobserved
// commit fails the room as it marks it (failRoom). A settlement that finds the mark with no close
// for an issue started starts none here, because the mark is for the delete, whose close is its
// own, for the closed issue, whose close that call is about to start, or for an unobserved
// commit, whose room's failure closes it.
func (st *settlement) endOnRefusedUpdate() settleOutcome {
	s := st.service
	s.discardSuppressedPersistence(st.room, st.slots...)
	instance := s.instanceOf(st.doc)
	if instance != nil && instance.cursor.droppedRefusal() && !instance.issueCloseStarted.Load() {
		s.log().Info("dispatch: document settlement ended on a room update the store will never hold: its document's delete or its issue's close refused it, or ygo logged it unobserved; the room closes and the document settles from the store",
			"room", st.room)
		return settleOutcome{}
	}
	s.refuseClosedIssueAppend(st.room, instance)
	s.log().Info("dispatch: document settlement ended on a room update its closed issue refused; the room closes and the document settles from the store",
		"room", st.room)
	return settleOutcome{}
}

// roomRefusedUpdate is whether the room instance this settlement holds took a refusal of the
// append gate because the document's issue closed (roomInstance.issueCloseStarted), or holds an
// update the store never will (roomCursor.refusalDropped): one the gate refused, for that or for
// the document's delete, or one ygo logged unobserved (classifyDrained). It reads the second order
// of a refused update (endOnRefusedUpdate), in which the room's persistence worker met the refusal
// first, a refusal of the room's parked bytes (storeParked), and an unobserved commit the room's
// drain met.
//
// The settlement reads it twice: once it holds the document's advisory lock (readLocked, after
// lockSettlementCursor), and after its last store write, before its commit (commitVersion,
// commitStamp). The worker's append takes that same lock, and the settlement holds it from the
// first read to its commit, so no append of the room is refused between the two reads. A refusal
// the worker made before the settlement took the lock is the one the first read can miss: the
// worker takes the mark after its refused transaction has released the lock. But it takes the
// mark before it drops the update from the room's queue (StoreUpdateStored, finishUpdateClass).
// So when the settlement stores the room's updates, either that update is still queued, and the
// gate refuses the settlement's own write (the first order), or it has gone, and its mark was
// taken before, which the second read finds. A refusal of the room's parked bytes can take the
// mark at any time; those bytes are in no tree, so a version the settlement commits holds none of
// them, whether or not it found the mark. The drop's mark is taken under that lock itself, by the
// append that refused the update (appendRoomTx): the first read finds it whenever that append ran
// before the settlement took the lock, and no such append can run, or mark, while the settlement
// holds it. The room's drain marks an instance for an unobserved commit under the room's deliver
// and without that lock (classifyDrained): that commit is never queued, and the drain marks the
// instance before it queues any later class of it, so no writer finds a later class of the
// instance without the mark.
func (st *settlement) roomRefusedUpdate() bool {
	instance := st.service.instanceOf(st.doc)
	return instance != nil && (instance.issueCloseStarted.Load() || instance.cursor.droppedRefusal())
}

// commitFailed ends a settlement whose commit returned an error. Its outcome is unknown, and the
// room's cursor took in the versions it appended (commitSettlement), so a room it stored any
// update of fails too, and reloads the durable document whichever way the commit went.
func (st *settlement) commitFailed(advanced bool, err error) settleOutcome {
	if advanced && len(st.slots) == 0 {
		st.service.failRoom(st.room, err)
		return settleOutcome{next: settleRoomFailed, err: err}
	}
	return st.abandon(err)
}

// lockCopiesBeforeStamp takes the copy lock of a project document's project before the settlement
// writes its block-id stamp into the room, wherever its reconciliation may take it later
// (mayTakeProjectCopies). An attempt can end on a copy lock another transaction holds only while
// it has written nothing into the room (waitForCopies); one that met it after a stamp could only
// fail the room (abandon). A settlement that writes no stamp takes the lock where its
// reconciliation does, if at all (reconcileAskBlocks).
func (st *settlement) lockCopiesBeforeStamp(ctx context.Context) (settleStep, settleOutcome) {
	may, err := mayTakeProjectCopies(ctx, st.tx, st.room, st.owner, st.read)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if !may {
		return settleOn, settleOutcome{}
	}
	err = lockProjectCopies(ctx, st.tx, st.owner)
	if held := (*copiesHeldError)(nil); errors.As(err, &held) {
		return settleDone, st.waitForCopies(held.project)
	}
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	return settleOn, settleOutcome{}
}

// waitForCopies ends an attempt whose try of project's copy lock (withCopyTries) found another
// transaction holding it, having written nothing into the room: the attempt's deferred rollback
// lets go of everything its transaction took, and the next attempt waits for the lock before its
// transaction begins, after the owner and the room (settlementHold), as the transaction takes it.
// During Shutdown, which waits behind no writer, the settlement instead leaves the document to
// resume, as one whose room is held does (readLocked). An attempt whose hold already took the lock
// holds it in its transaction, where no other transaction can take it, so finding it held again
// stops the settlement short rather than try once more.
func (st *settlement) waitForCopies(project string) settleOutcome {
	if st.service.shuttingDown(st.room) {
		st.service.log().Warn("dispatch: skip shutdown document settlement while its project's copy lock is held",
			"room", st.room, "project", project)
		return settleOutcome{}
	}
	if st.copies == project {
		return st.stoppedShort(fmt.Errorf("the copy lock of project %s, held before the settlement's transaction began, is held by another transaction", project))
	}
	st.copies, st.needsCopies = project, true
	return settleOutcome{}
}

// tryCarry takes, without waiting, the lock of the list of terms the carry of an approval of the
// document is judged against (Service.tryCarryHold, FormGate.TryHold), resolved in this
// transaction under the document's owner lock: right after the revision fence, before the
// settlement reads or writes anything of the room. The commit's carry (commitVersion) judges the
// version under that lock, where a lock found held after a write into the room could end the
// settlement only by failing the room (abandon). The hold already holds the lock of the root it
// read on the pool (settlementHold), so the try finds the lock held elsewhere only where the
// document's root moved since that read, or where Shutdown ended the hold at the owner; such an
// attempt ends with nothing written (waitForCarry).
func (st *settlement) tryCarry(ctx context.Context) (settleStep, settleOutcome) {
	err := st.service.tryCarryHold(ctx, st.tx, st.room)
	if errors.Is(err, ErrFormGateBusy) {
		return settleDone, st.waitForCarry(err)
	}
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	return settleOn, settleOutcome{}
}

// waitForCarry ends an attempt whose carry found the lock of the list of terms held by another
// transaction (tryCarry, or the commit's carry under WithCarryTry), having written nothing into the
// room: the attempt's deferred rollback lets go of everything its transaction took, claimRoom then
// waits for the lock holding nothing (waitForCarryHold), and the next attempt reads the lock again
// and holds it as its hold's last step (settlementHold). That retry is no failure and counts toward
// nothing. During Shutdown, which waits behind no writer, the settlement instead leaves the
// document to resume, as one whose copy lock is held does (waitForCopies).
func (st *settlement) waitForCarry(err error) settleOutcome {
	if st.service.shuttingDown(st.room) {
		st.service.log().Warn("dispatch: skip shutdown document settlement while the form's lock is held",
			"room", st.room, "error", err)
		return settleOutcome{}
	}
	st.needsCarry = true
	return settleOutcome{}
}

// checkReplyLists reads again, in the transaction and before it reads or writes anything of the
// room, the comment lists the settlement may mark (replyListsOf), which its hold read on the pool
// and holds the watermark rows of (settlementHold). The mark of a list the hold does not cover
// would take that list's row in the write phase, after the settlement may have written into the
// room, where a row another transaction holds could end it only by failing the room (abandon): a
// reply written between the two reads ends the attempt here instead, having written nothing
// (needsLists), and the next attempt holds the lists read afresh. Once Shutdown has begun the hold
// ends at the owner (settlementHold), so the transaction tries the lists' rows itself, as it tries
// the room's, the copy's and the form's locks; a list not held or a row another transaction holds
// leaves the document to resume, as a form's lock held does (waitForCarry).
func (st *settlement) checkReplyLists(ctx context.Context) (settleStep, settleOutcome) {
	lists, err := replyListsOf(ctx, st.tx, st.room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	shuttingDown := st.service.shuttingDown(st.room)
	for _, list := range lists {
		if slices.Contains(st.lists, list) {
			continue
		}
		if shuttingDown {
			st.service.log().Warn("dispatch: skip shutdown document settlement while a comment list it marks is not held",
				"room", st.room, "list", list.Key)
			return settleDone, settleOutcome{}
		}
		st.needsLists = true
		return settleDone, settleOutcome{}
	}
	if shuttingDown && len(lists) > 0 {
		_, err := st.tx.Exec(ctx, store.CommentWatermarkRows, listKeys(lists, store.OwnerIssue), listKeys(lists, store.OwnerArtifact))
		if store.IsLockNotAvailable(err) {
			st.service.log().Warn("dispatch: skip shutdown document settlement while a comment list it marks is held",
				"room", st.room, "error", err)
			return settleDone, settleOutcome{}
		}
		if err != nil {
			return settleDone, st.stoppedShort(fmt.Errorf("take the watermark rows of the comment lists document %s marks: %w", st.room, err))
		}
	}
	return settleOn, settleOutcome{}
}

// listKeys is the keys of the lists of kind among lists.
func listKeys(lists []store.Owner, kind store.OwnerKind) []string {
	keys := []string{}
	for _, list := range lists {
		if list.Kind == kind {
			keys = append(keys, list.Key)
		}
	}
	return keys
}

// applyStamp stamps the block ids the settlement's read lacks into the room; a settlement whose
// read lacks none writes nothing here. It is also where the settlement meets a room gone or a
// document moved under its read, under the one hold of the room's state that records the ask
// blocks the stamp renamed. A settlement that holds a stamp in the room and meets a document
// that moved under its read ends here with settleStampOnly, which goes on to commitStamp and to
// nothing after it; any other goes on holding the ask blocks' sources read under that state.
func (st *settlement) applyStamp(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	st.reconciled = st.read
	if pmdoc.BlockIDRepairCount(st.read) > 0 {
		if step, outcome := st.lockCopiesBeforeStamp(ctx); step != settleOn {
			return step, outcome
		}
		slot, update, err := s.applySuppressed(ctx, room, st.doc, func(doc *crdt.Doc, origin any) error {
			var stampErr error
			st.reconciled, _, st.renamed, stampErr = stampBlockIDs(doc, origin)
			return stampErr
		})
		st.keep(slot, update)
		if err != nil {
			if len(st.slots) == 0 && skipUnreadableSettlement(s.logger, room, err) {
				return settleDone, settleOutcome{}
			}
			return settleDone, st.abandon(err)
		}
		if slot != nil {
			st.stamp = update
		}
	}

	state.mu.Lock()
	// The authors the stamp carried are recorded durably in this transaction, the one that stores
	// the stamp, whichever way it commits below (recordStampedAskAuthors).
	st.carried = state.recordStampedAskBlocks(st.renamed)
	if s.stopping.Load() || state.failed != nil {
		s.unlockState(room, state)
		s.discardSuppressedPersistence(room, st.slots...)
		return settleDone, settleOutcome{}
	}
	// An open live write is not in the room yet, and since this settlement holds the owner's lock,
	// the write's transaction has already committed: the cursor this settlement versions against
	// includes its row. Write no version; finishLiveWrite arms a settlement once it is published.
	superseded := state.roomGeneration != st.generation
	if state.liveWriter != nil {
		state.settleDeferred = true
		superseded = true
	}
	if superseded {
		s.unlockState(room, state)
		if len(st.slots) == 0 {
			return settleDone, settleOutcome{}
		}
		return settleStampOnly, settleOutcome{}
	}
	// The ask blocks' sources are read now, after the tree they are reconciled on: an update in that
	// tree whose observer has already run has recorded who introduced its blocks, and one whose
	// observer has not left its blocks unseen, for the settlement that observer arms (askBlockSources).
	st.credit.askSources = state.askSources()
	state.mu.Unlock()
	// Queued before reconcileAskBlocks reads the durable authors, so a block the stamp renamed
	// is found under its minted id there too: the write phase has not run, so that read takes the
	// rows this queued from the ledger (transactionRecordedAskAuthors).
	if err := recordStampedAskAuthors(ctx, st.tx, room, st.renamed, st.carried); err != nil {
		return settleDone, st.abandon(err)
	}
	return settleOn, settleOutcome{}
}

// commitStamp commits the block-id stamp of a settlement the document moved under
// (settleStampOnly): that stamp is in the room and its browsers, so it is stored and broadcast and
// its transaction committed with no version, and the settlement ends with it.
func (st *settlement) commitStamp(ctx context.Context) (settleStep, settleOutcome) {
	s, room, tx := st.service, st.room, st.tx
	if err := st.ledger.storeRepair(ctx, tx, room, st.cursor, st.stamp); err != nil {
		return settleDone, st.abandon(fmt.Errorf("store superseded document identity update: %w", err))
	}
	// The second read of a refused update's second order (roomRefusedUpdate), after the last
	// store write of this settlement and before its commit: the stamp was made on a tree that
	// holds an update the room's closed issue refused, so none of it is committed or broadcast.
	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	identityUpdate, err := mergeUpdates(st.updates)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	if err := s.srv.BroadcastUpdate(ctx, room, identityUpdate); err != nil {
		return settleDone, st.abandon(fmt.Errorf("broadcast superseded document identity update: %w", err))
	}
	if err := recordStampedAskAuthors(ctx, tx, room, st.renamed, st.carried); err != nil {
		return settleDone, st.abandon(err)
	}
	// The write phase: every statement this settlement decided on, in the order it made them.
	if err := st.ledger.runQueue(ctx, nil); err != nil {
		return settleDone, st.abandon(err)
	}
	if advanced, err := s.commitSettlement(ctx, tx, st.ledger, room, authorCapture{}, nil); err != nil {
		return settleDone, st.commitFailed(advanced, fmt.Errorf("commit superseded document identity update: %w", err))
	}
	st.finishSlots()
	return settleDone, settleOutcome{}
}

// planRepairs reconciles the document's ask blocks on the tree the settlement read, which says
// what each block's row and the document owe each other, holds its check blocks to the rules of
// `ci_check` and `ci_repo` (reconcileCICheckBlocks) and its decisions' server-owned attributes to
// what the store holds (reconcileDecisionBlocks): the repairs to write into the room, the events
// to append, and the copies to arm. On a closed issue the reconciliation changes no ask
// (reconcileAskBlocks), and each event it appends - a block.repaired or a block.invalid, of an
// ask block or a check block - is the settlement's own (SettlementActor), not the person whose
// edit the version saves: a system actor's event notifies nobody (events.Broker.Notify), and a
// closed issue's settlement wakes nobody. The person is still named in the event's payload
// (DisturbedBy) and in the version's authors.
func (st *settlement) planRepairs(ctx context.Context) (settleStep, settleOutcome) {
	s := st.service
	reconciliation, err := s.reconcileAskBlocks(ctx, st.tx, st.room, st.owner, st.reconciled, st.credit, st.issueClosed)
	if held := (*copiesHeldError)(nil); errors.As(err, &held) && len(st.slots) == 0 {
		return settleDone, st.waitForCopies(held.project)
	}
	if err != nil {
		return settleDone, st.abandon(err)
	}
	// What settlement writes of the answers it keeps in step while another build serves is weighed
	// against the document as settlement read it, before any other repair is planned on it.
	// kept for one release: roll-window-attributes
	reconciliation.withholdAnswersWithoutRoom(s.logger, st.room, st.reconciled, st.markdown)
	if err := reconciliation.reconcileCICheckBlocks(ctx, st.tx, s.log(), s.ciOKBaselineReadOf(), st.room, st.owner, st.reconciled, st.credit.actor); err != nil {
		return settleDone, st.abandon(err)
	}
	if err := reconciliation.reconcileDecisionBlocks(ctx, st.tx, st.room, st.reconciled); err != nil {
		return settleDone, st.abandon(err)
	}
	if st.issueClosed {
		for index := range reconciliation.events {
			reconciliation.events[index].Actor = SettlementActor
		}
	}
	st.reconciliation = reconciliation
	if s.afterSettleReconcile != nil {
		s.afterSettleReconcile(st.room)
	}
	return settleOn, settleOutcome{}
}

// commitRepairs writes the reconciled repairs into the room and stores what the settlement holds,
// in the room's commit order, and reads the document again when it wrote any: that read is what
// its version is rendered from, and whom that version credits is taken over it.
func (st *settlement) commitRepairs(ctx context.Context) (settleStep, settleOutcome) {
	s, room, tx, ledger := st.service, st.room, st.tx, st.ledger
	// What the settlement stores, it stores from here on, in the room's commit order: the room's
	// updates through its read, then each repair it wrote into the room after the room's updates
	// before it (storeRepair), then, for a settlement that wrote any, the room's updates through the
	// read its version is rendered from.
	if err := ledger.flushThrough(ctx, tx, room, st.first.point); err != nil {
		return settleDone, st.abandon(fmt.Errorf("store the room's updates through the settlement's read: %w", err))
	}
	if st.stamp != nil {
		if err := ledger.storeRepair(ctx, tx, room, st.cursor, st.stamp); err != nil {
			return settleDone, st.abandon(fmt.Errorf("store document identity update: %w", err))
		}
	}
	if len(st.reconciliation.repairs) > 0 {
		// The repairs are made on the document as it stands (writeLive): the tree they were
		// reconciled on was read before settlement's database work.
		slot, update, err := s.applySuppressed(ctx, room, st.doc, st.reconciliation.writeLive)
		st.keep(slot, update)
		if err != nil {
			return settleDone, st.abandon(fmt.Errorf("write reconciled typed blocks: %w", err))
		}
		if slot != nil {
			if err := ledger.storeRepair(ctx, tx, room, st.cursor, update); err != nil {
				return settleDone, st.abandon(fmt.Errorf("store reconciled typed blocks: %w", err))
			}
		}
	}

	st.versioned = st.reconciled
	versionRead := st.first
	if len(st.slots) > 0 {
		update, err := mergeUpdates(st.updates)
		if err != nil {
			return settleDone, st.abandon(err)
		}
		if err := s.srv.BroadcastUpdate(ctx, room, update); err != nil {
			return settleDone, st.abandon(fmt.Errorf("broadcast document closure update: %w", err))
		}
		// The version is the document as it stands after the repairs, read at an exact commit
		// position with every update through it stored first, not the tree settlement reconciled
		// before them: a peer's edit made since is in the room, its browsers and, stored here, its
		// stored updates, and a version rendered from the earlier tree would leave it out. An edit
		// made after this read is in neither the version nor its authors.
		if versionRead, err = s.readSettlementTree(st.state, st.doc, room, s.afterSettleAuthorsTake, true); err != nil {
			return settleDone, st.abandon(err)
		}
		if err := ledger.flushThrough(ctx, tx, room, versionRead.point); err != nil {
			return settleDone, st.abandon(fmt.Errorf("store the room's updates through the settlement's version read: %w", err))
		}
		st.versioned = versionRead.tree
	}
	// The version's authors, taken once the room's updates it holds are stored, and the head it
	// records (doc_update_version), through which every one of them is stored. The head counts
	// what this transaction has queued and not yet written (transactionHead): the settlement's
	// appends are among them.
	credit, err := settlementCredit(ctx, tx, st.state, room, versionRead)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	st.credit = credit
	snapshotCursor, err := transactionHead(ctx, tx, room)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	st.snapshotCursor = snapshotCursor
	if len(st.slots) > 0 && s.afterSettleVersionRead != nil {
		s.afterSettleVersionRead(room)
	}
	return settleOn, settleOutcome{}
}

// appendEvents queues events in this settlement's transaction, as one step of its write phase.
// Each event that carries a reconciled source's text stamps that source's new mention edges with
// the event that introduced them: the version event for the document itself, and each ask's own
// opened/edited event. writeVersionTx reconciled the edges earlier in this transaction, so
// stamping runs after the append, naming the event's id as the id sequence left it
// (refs.QueueStamp), and never touches sequence allocation. What it appends joins the ledger's
// events, after those the version write appended, which the settlement publishes once it commits.
// An ask event that names thread_logins has its insert read them (settlementEventLogins), after
// the ask writes queued before it.
//
// caused holds, by an event's place in events, the writes of the node and tuple store that event
// is the cause of (graphstore.Uncaused), in the order they are stated: the version's block index,
// or the node of an ask the settlement opened and its author's follow. Their appends are queued
// right after the event's and its stamp, naming the event's id as the id sequence left it
// (graphstore.LatestEvent), so nothing between the two appends another event. A held write is
// read when the step runs, in the write phase, so one an earlier step fills then (createAskBlock)
// is read as that step left it.
func (st *settlement) appendEvents(ctx context.Context, events []model.Event, caused map[int][]*graphstore.Uncaused) error {
	if len(events) == 0 {
		return nil
	}
	sink := eventSink(ctx)
	return write(ctx, st.tx, func(b *store.WriteBatch) error {
		for index, planned := range events {
			if err := st.service.events.QueueAppendWithLogins(b, planned, settlementEventLogins(planned), sink); err != nil {
				return err
			}
			if sourceKind, sourceID, ok := referenceSource(planned, st.room); ok {
				refs.QueueStamp(b, sourceKind, sourceID)
			}
			for _, stated := range caused[index] {
				graphstore.QueueCaused(b, *stated, graphstore.LatestEvent)
			}
		}
		return nil
	})
}
