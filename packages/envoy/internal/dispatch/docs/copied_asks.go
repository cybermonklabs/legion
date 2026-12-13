package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copiedAskSources finds the ask each block of blocks was copied from, keyed by block id, among the
// blocks no ask of this document indexes (unindexed). Block ids are unique per document only
// (asks_block_id_unique is on block_artifact_id and block_id), so a document copied from another
// carries its ask blocks' ids, and an id an author chose, such as `decision`, can name unrelated
// questions on two documents. A block is therefore a copy only of an ask on another document of
// the same owner - the same issue, or for a project document the same project's other documents -
// that indexes the same block id and asks exactly what the block asks (its question, options,
// multiple and urgency, which a copy carries unchanged). A decided ask's current wording is the one
// it was decided on, since settlement never takes a document's rewording of an answered or resolved
// ask into its row (reconcileAskBlocks), so a match on the current wording shows a decision on what
// the block asks. The one exception is an ask a task of an earlier release reworded, until its
// decided wording is restored at boot or at its document's settlement (RestoreDecidedWordings,
// restoreDocumentDecidedWordings): a copy settled before then matches the rewording and shows the
// decision on it, and the restoration settles that copy again (owedCopiesOf), which then opens the
// block's own ask. The block may also ask an earlier wording, since a copy can be taken before an
// edit (askHistories), but a match on an earlier wording counts only while the ask is open, or when
// its answer or resolution was given while it asked that wording (askHistory.shownBy), so a copy
// never shows a decision on a question it does not ask. A block whose text the copy changes, or
// whose earlier-wording match does not count, opens an ask as any new block does. An ask settlement
// retracted because its block left its document is no source: a block cut from one document and
// pasted into another is the only one left, and opens an ask as any new block does. Nor is an ask
// the delete of its document withdrew (deleteWithdrawn): a copy of it opens an ask of its own,
// which it keeps after the restore, while a decided ask of a deleted document is still a source.
// A process of the build before this one does not know that withdrawal: a settlement of the copy
// it runs while the release rolls shows the withdrawn source as resolved, and the copy's next
// settlement on this build opens the copy's own ask. Of several sources, the earliest asked is the
// original, whichever wording it matched on, since a copy that opened asks of its own before copies
// were recognised came after it; two unrelated asks of one owner under one id asking the same thing
// are therefore one question to a copy, the earlier. The copy shows its source's state as of its
// own last settlement, and an answer, a resolution or a restoration of the source settles it again.
// The rows are read, never locked or written:
// settlement holds this document's owner lock and room lock, and a source's answer route takes the
// source's owner lock before its own document's room. A project document's settlement also takes
// its project's copy lock first (lockProjectCopies), and then reads the sources
// (readCopiedAskSources). Settlement reads its blocks' sources through it (readBlockAsks).
func copiedAskSources(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	blocks []askBlock,
	unindexed []string,
) (map[string]copiedSource, error) {
	if err := lockProjectCopies(ctx, tx, owner); err != nil {
		return nil, err
	}
	return readCopiedAskSources(ctx, tx, artifactID, owner, blocks, unindexed)
}

// unindexedAskBlockIDs is the id of each block of blocks no ask of its document indexes (rows).
func unindexedAskBlockIDs(blocks []askBlock, rows map[string]model.Ask) []string {
	var unindexed []string
	for _, block := range blocks {
		if _, indexed := rows[block.id]; !indexed {
			unindexed = append(unindexed, block.id)
		}
	}
	return unindexed
}

// readCopiedAskSources is copiedAskSources for the blocks of blocks under the ids unindexed, which
// takes no copy lock: its caller has taken the one owner needs, or owner is an issue, whose
// documents need none (lockProjectCopies), or its caller opens no ask from what it reads
// (readBlockAsks for every reader but settlement).
func readCopiedAskSources(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	blocks []askBlock,
	unindexed []string,
) (map[string]copiedSource, error) {
	if len(unindexed) == 0 {
		return nil, nil
	}
	query, ownerKey := copiedAskSourcesQuery(owner)
	found, err := tx.Query(ctx, query, unindexed, artifactID, ownerKey)
	if err != nil {
		return nil, fmt.Errorf("load copied ask sources: %w", err)
	}
	defer found.Close()
	candidates := map[string][]copiedSource{}
	for found.Next() {
		var issueKey *string
		var project, slug, kind string
		var primary bool
		ask, err := ScanAsk(found, &issueKey, &project, &slug, &kind, &primary)
		if err != nil {
			return nil, fmt.Errorf("scan copied ask source: %w", err)
		}
		// A source whose row the transaction has queued a write of is read as the write leaves it
		// (recordAskBlock): a reopen's restored asks read open, as they would once written.
		if ledger := queueFor(ctx, tx); ledger != nil && ask.BlockArtifactID != nil {
			if pending, queued := ledger.askBlocks[*ask.BlockArtifactID][*ask.BlockID]; queued && pending.ID == ask.ID {
				ask = pending
			}
		}
		// An ask the delete of its document withdrew is no source either, as an ask settlement
		// retracted is none: the copy opens an ask of its own, which it keeps after the restore.
		// A decided ask of a deleted document is still a source, and the copy shows its decision.
		if settlementRetracted(ask) || deleteWithdrawn(ask) {
			continue
		}
		document := refs.ArtifactRef(issueKey, project, nil, slug, kind, primary)
		candidates[*ask.BlockID] = append(candidates[*ask.BlockID], copiedSource{ask: ask, document: document})
	}
	if err := found.Err(); err != nil {
		return nil, fmt.Errorf("iterate copied ask sources: %w", err)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	// The earliest asked match wins whichever wording it matched on, so an ask's history is read
	// only for the candidates older than a block's first match on its current wording.
	var earlier []string
	for _, block := range blocks {
		for _, candidate := range candidates[block.id] {
			if block.asks(model.NewAskEditPrevious(candidate.ask)) {
				break
			}
			earlier = append(earlier, candidate.ask.ID)
		}
	}
	var histories map[string]askHistory
	if len(earlier) > 0 {
		if histories, err = askHistories(ctx, tx, earlier); err != nil {
			return nil, err
		}
	}
	sources := map[string]copiedSource{}
	for _, block := range blocks {
		for _, candidate := range candidates[block.id] {
			if block.asks(model.NewAskEditPrevious(candidate.ask)) || histories[candidate.ask.ID].shownBy(block, candidate.ask) {
				sources[block.id] = candidate
				break
			}
		}
	}
	return sources, nil
}

// blockAsks is the ask each ask block of a document has, as readBlockAsks reads it: rows, each ask
// of the document that indexes a block (loadAskBlocks), by block id; sources, the ask on another
// document of its owner that each block no row indexes is a copy of, by block id; and owner, the
// document's owner where a block no row indexes made the read need it, nil otherwise.
type blockAsks struct {
	rows    map[string]model.Ask
	sources map[string]copiedSource
	owner   *artifactOwner
}

type copySourcesRead func(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	blocks []askBlock,
	unindexed []string,
) (map[string]copiedSource, error)

// readBlockAsks reads, in tx, the ask each of blocks, ask blocks of the document artifactID, has
// (blockAsks): the rows first, as the caller's transaction, which holds the document owner's lock,
// reads them; then the asks the blocks no row indexes are copies of, through copies:
// copiedAskSources for settlement, which opens an ask from what it reads, and readCopiedAskSources
// for every other reader, which opens none and so takes no copy lock. owner is the document's
// owner, nil where the caller does not hold it, and then read only where a block no row indexes
// is left to read the copies of (documentOwner). It is the one read of which ask a document's
// blocks have, so every reader finds a copy as settlement finds it.
func readBlockAsks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner *artifactOwner,
	blocks []askBlock,
	copies copySourcesRead,
) (blockAsks, error) {
	rows, err := loadAskBlocks(ctx, tx, artifactID)
	if err != nil {
		return blockAsks{}, err
	}
	read := blockAsks{rows: rows}
	unindexed := unindexedAskBlockIDs(blocks, rows)
	if len(unindexed) == 0 {
		return read, nil
	}
	if owner == nil {
		found, err := documentOwner(ctx, tx, artifactID)
		if err != nil {
			return blockAsks{}, err
		}
		owner = &found
	}
	read.owner = owner
	if read.sources, err = copies(ctx, tx, artifactID, *owner, blocks, unindexed); err != nil {
		return blockAsks{}, err
	}
	return read, nil
}

// askIDs is the id of each ask read holds, each row's and each source's: the asks whose nodes
// askNodeAnswers reads for the blocks.
func (read blockAsks) askIDs() []string {
	ids := make([]string, 0, len(read.rows)+len(read.sources))
	for _, ask := range read.rows {
		ids = append(ids, ask.ID)
	}
	for _, source := range read.sources {
		ids = append(ids, source.ask.ID)
	}
	return ids
}

// copiedSource is the ask a copied block was copied from and the address of the document it is
// part of (refs.ArtifactRef), which settlement writes into the copy as copied_from and
// copied_from_document, so a reader names the source and where it is answered without asking.
type copiedSource struct {
	ask      model.Ask
	document string
}

// The copy lock is spelled four ways (ProjectCopiesKey): projectCopiesLock takes it in a
// transaction, as every build takes it; projectCopiesHold waits for it at session level before a
// transaction begins, naming itself so a reader of pg_stat_activity tells that wait from another
// hold's; projectCopiesUnlock gives the session hold back; and projectCopiesTry takes it in a
// settlement's transaction without waiting (withCopyTries).
const (
	projectCopiesLock   = `select pg_advisory_xact_lock($1, hashtext($2))`
	projectCopiesHold   = `select pg_advisory_lock($1, hashtext($2)) as copy_lock_hold`
	projectCopiesUnlock = `select pg_advisory_unlock($1, hashtext($2))`
	projectCopiesTry    = `select pg_try_advisory_xact_lock($1, hashtext($2))`
)

// ProjectCopiesKey is project's copy lock (lockProjectCopies) as a hold takes it before its
// transaction begins (store.HoldKeys), so that the transaction's own take of it is granted at once
// and no transaction stays open while it waits. Each caller holds it in the place its transaction
// takes it: a settlement after its document's owner and room (settlementHold), the answer, the
// resolution or the decline of a block ask after the ask's owner (the api package's
// beginAskClosing), and the boot's restoration of decided wordings before anything else
// (RestoreDecidedWordings). A session-level hold and a transaction-level take of the same key
// exclude each other, so a holder of this build and a writer of an earlier build, which waits for
// the lock inside its transaction, still take it in turn.
func ProjectCopiesKey(project string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "copy lock of project " + project,
		Session: projectCopiesHold,
		Xact:    projectCopiesLock,
		Unlock:  projectCopiesUnlock,
		Args:    []any{copiedAsksLockNamespace, project},
	}
}

type copyTriesKey struct{}

// withCopyTries marks ctx as a settlement's, whose takes of its project's copy lock
// (lockProjectCopies) try it rather than wait for it: a lock another transaction holds ends the
// take with copiesHeldError, the settlement's attempt ends with nothing written, and its next
// attempt holds the lock before its transaction begins (settlementHold).
func withCopyTries(ctx context.Context) context.Context {
	return context.WithValue(ctx, copyTriesKey{}, true)
}

// triesCopies reports whether ctx is marked withCopyTries.
func triesCopies(ctx context.Context) bool {
	tries, _ := ctx.Value(copyTriesKey{}).(bool)
	return tries
}

// copiesHeldError is a try of project's copy lock (withCopyTries) that found another transaction
// holding it.
type copiesHeldError struct{ project string }

func (e *copiesHeldError) Error() string {
	return "the copy lock of project " + e.project + " is held by another transaction"
}

// copiedAsksLockNamespace is the first key of every copy lock ("COPY"). The two-key form is taken
// with a namespace of its own by each family of locks that uses it: the copy locks, the owner
// locks (store.LockOwner, "OWNR"), the owner lock gate (store.OwnerLockGateNamespace, "OWNG"),
// duty's leases (duty.leaseNamespace, "LOOP"), a conditional edit's admission
// (conditionalEditQueueLockNamespace), the test hooks (the api package's
// testHookLockNamespace, "HOOK", taken only under DISPATCH_TEST_HOOKS) and a person's marks (the
// api package's personMarksLockNamespace, "MARK"), and with the hashtext of a name by the
// issue-dependency locks (api's lockProjectIssueDependencies and the deployment's own,
// lockDeploymentIssueDependencies); no two of those first keys are equal.
const copiedAsksLockNamespace int32 = 0x434F5059

// lockProjectCopies serialises, for a project document, its project's copy bookkeeping: a
// settlement's copy-source read (copiedAskSources), and the owed copies a settlement's retraction
// or restoration, a source's answer or resolution, or the boot's restoration marks (owedCopiesOf).
// A caller holding several projects' documents takes their locks in ascending lock id order and
// then by key (ProjectsInLockOrder), all through owedCopiesOf, as the boot's restoration does
// (RestoreDecidedWordings): Postgres waits on the id, and key order breaks under a hash collision,
// where two project sets can take the same two ids in opposite orders. Without the lock two copies
// of one retracted ask settling at once would each find no source and each open an ask.
// An issue's documents need no lock of their own, since every one of those transactions already
// holds their issue's owner lock (lockArtifactOwner, requireOpenOwner); a project document's owner
// is the document itself, which no sibling's settlement takes. The lock is a transaction advisory
// lock keyed on the project, so read marks, event appends and issue creation, which take the
// project's owner lock, never wait on a settlement.
//
// It takes the two-key form, whose key space Postgres keeps apart from the single-key one, so a
// copy lock never waits on a single-key advisory lock - a document's room (lockDocumentRoom), a
// project's rank allocation, an agent's artifacts, the migration runner's - whatever the project's
// name hashes to. Within the two-key space only the copy locks take copiedAsksLockNamespace: the
// server's other namespaces of it are the owner locks' (store.OwnerLockNamespace), which every
// writer of an owner's rows takes, the owner lock gate's (store.OwnerLockGateNamespace), which a
// writer takes shared before its owner lock while no earlier build is in the fleet,
// internal/dispatch/duty's (duty.leaseNamespace), under which a
// background loop holds the lease that keeps one process at a time running its periodic pass, the
// test hooks' (the api package's testHookLockNamespace, under DISPATCH_TEST_HOOKS alone), under
// which each process marks itself as one a hook call must reach, a person's marks' (the api
// package's personMarksLockNamespace), under which one person's writes of several mark rows take
// turns, a conditional edit's admission's (conditionalEditQueueLockNamespace), the issue
// dependencies' (api's
// lockProjectIssueDependencies, hashtext('dispatch-issue-dependencies')) and the one dependency
// lock that is no project's, which every dependency write takes last (api's
// lockDeploymentIssueDependencies, hashtext('dispatch-issue-dependencies-deployment')), so a copy
// lock cannot collide with any of those. hashtext is 32 bits wide, so two projects can still share
// the second key.
// They then take turns on their copy bookkeeping and on nothing else, and
// cannot deadlock: a holder takes the copy lock before any doc_settlements_pending row and before
// any event append (TestCopyLockComesBeforeEveryPendingRowAndEvent), and an append takes only its
// event owner's lock and row, which for the holder's appends are the owner lock it took before the
// copy lock and that owner's row, which no writer takes without that lock, so the transaction
// waiting on it holds nothing the holder goes on to take. A settlement takes it right after its
// owner lock and room lock, an answer or a resolution after its owner lock and its read of the ask
// row. The copy-source read is the next statement, so under READ COMMITTED its snapshot holds
// every ask a sibling's settlement committed while this one waited, and the ask createAskBlock
// opens commits in this transaction, which holds the lock until then. A settlement whose blocks
// all have asks of their own and that retracts none takes none, unless it writes a block-id stamp
// into a document whose tree or rows hold an ask block: it then takes the lock before the stamp
// (settlement.lockCopiesBeforeStamp).
//
// No transaction waits for it. Every caller holds it before its transaction begins
// (ProjectCopiesKey), where the transaction's own take of it is granted at once, except a
// settlement before it knows it needs the lock: a settlement's context is marked withCopyTries,
// and its take tries the lock (projectCopiesTry), answering copiesHeldError where another
// transaction holds it.
func lockProjectCopies(ctx context.Context, tx pgx.Tx, owner artifactOwner) error {
	if owner.IssueKey != nil || owner.Project == "" {
		return nil
	}
	key := ProjectCopiesKey(owner.Project)
	if triesCopies(ctx) {
		var taken bool
		if err := tx.QueryRow(ctx, projectCopiesTry, key.Args...).Scan(&taken); err != nil {
			return fmt.Errorf("try the project's copied asks lock: %w", err)
		}
		if !taken {
			return &copiesHeldError{project: owner.Project}
		}
		return nil
	}
	if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
		return fmt.Errorf("lock the project's copied asks: %w", err)
	}
	return nil
}

// mayTakeProjectCopies reports whether a settlement of the document artifactID, which owner owns
// and whose tree is tree, may take its project's copy lock as it reconciles its ask blocks
// (reconcileAskBlocks): only a project's document does, to read the sources of the ask blocks no
// row indexes (copiedAskSources), which tree then holds, or to mark the copies of asks its rows hold
// (owedCopiesOf), which then name a block of it. It reads tree as the reconciliation's collector
// does (collectAskBlocksForSettlement), and the rows as loadAskBlocks does, so it answers true
// wherever the reconciliation can take the lock.
func mayTakeProjectCopies(ctx context.Context, tx pgx.Tx, artifactID string, owner artifactOwner, tree *pmdoc.Node) (bool, error) {
	if owner.IssueKey != nil || owner.Project == "" {
		return false, nil
	}
	holds := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		holds = pmdoc.TypeWaitsOnPerson(node.Type)
		return !holds
	})
	if holds {
		return true, nil
	}
	var named bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from asks a where a.block_artifact_id = $1 and a.block_id is not null)
	`, artifactID).Scan(&named); err != nil {
		return false, fmt.Errorf("read whether the document's asks name its blocks: %w", err)
	}
	return named, nil
}

// ownerDocuments is the predicate on artifacts d that selects owner's documents, and the value it
// binds as $3: the issue's documents (artifacts_issue_key), or for a project document the
// project's other unlinked documents (artifacts_project_documents, migration 0091); an agent
// conversation's artifacts belong to neither.
func ownerDocuments(owner artifactOwner) (string, string) {
	if owner.IssueKey != nil {
		return `d.issue_key = $3`, *owner.IssueKey
	}
	return `d.issue_key is null and d.session_id is null and d.project_key = $3`, owner.Project
}

// copiedAskSourcesQuery reads the asks of owner's other documents under the block ids $1, the
// document settled being $2, oldest first, and returns the value it binds as $3: the owner's
// documents through their index, then each one's asks through asks_block_id_unique, whose second
// column is block_id_key(block_id) (migration 0127), so the ids' keys are matched beside the ids.
// Each ask is followed by the issue key, project, slug and kind of the document it is part of, and
// whether that is the issue's spec: the far end of the current part_of of the ask's node
// (graphstore.TuplePartOf, the record of where the ask is), read through graph_tuples_as_of_out,
// which keys every tuple out of a node by kind, and the document's ref_key, or, for a row that
// names no node yet, which the boot step's backfill marks, the document its block_artifact_id
// names. A node holding no part_of names no document, and its columns are empty. The far end's
// kind is held to a document outside the tuples' read, behind an offset 0 that keeps the planner
// from pushing it in: bound inside it, it fits graph_tuples_as_of_in too, keyed on the far end's
// kind and the tuple's kind alone, which reads every part_of into every document, and over an
// analyzed fixture's few tuples the planner takes it.
func copiedAskSourcesQuery(owner artifactOwner) (string, string) {
	documents, ownerKey := ownerDocuments(owner)
	return `
		select ` + AskColumns + `, place.issue_key, coalesce(place.project_key, ''), coalesce(place.slug, ''),
		       coalesce(place.kind, ''), coalesce(place.is_primary, false)
		from artifacts d
		join asks a on a.block_artifact_id = d.id
			and block_id_key(a.block_id) = any(array(select block_id_key(id) from unnest($1::text[]) id))
			and a.block_id = any($1)
		left join artifacts place on place.id = case when a.node_kind is null then d.id else (
			select part_of.id from artifacts part_of
			where part_of.ref_key = (
				select part.to_id from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted, t.seq`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = a.id::text and t.kind = '`+graphstore.TuplePartOf+`'`) + ` offset 0) part
				where part.asserted and part.to_kind = '` + graphstore.KindArtifact + `' order by part.seq desc limit 1)) end
		where ` + documents + ` and d.id <> $2
		order by a.created_at, a.id
	`, ownerKey
}

// owedCopiesQuery reads owner's other documents, the document settled being $2, whose latest
// version holds an ask block opener of the pairs ($1 block id, $4 LIKE pattern for its opener)
// with no ask of its own under that id, read through asks_block_id_unique as copiedAskSourcesQuery
// reads it, and returns the value it binds as $3. A deleted document is left out (its row of
// artifact_deletions), so no settlement of copies is owed of one and none writes it: its restore
// settles it (SettleRestoredDocument). The ask is looked for by a scalar subquery,
// `(select … limit 1) is null`, not by NOT EXISTS: Postgres may run a NOT EXISTS as a hashed
// subplan, whose hash table it builds from a full scan of asks (Postgres 18 does even with
// sequential scans disabled), while it runs a scalar subquery once per candidate document and
// block, each run one probe of the index.
func owedCopiesQuery(owner artifactOwner) (string, string) {
	documents, ownerKey := ownerDocuments(owner)
	return `
		select d.id::text
		from artifacts d
		join lateral (
			select v.markdown from artifact_versions v
			where v.artifact_id = d.id order by v.number desc limit 1
		) latest on true
		where ` + documents + ` and d.id <> $2
			and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
			and exists (
				select 1 from unnest($1::text[], $4::text[]) as copied(block_id, pattern)
				where latest.markdown like copied.pattern and (
					select 1 from asks a
					where a.block_artifact_id = d.id and block_id_key(a.block_id) = block_id_key(copied.block_id)
						and a.block_id = copied.block_id
					limit 1
				) is null
			)
		order by d.id
	`, ownerKey
}

type documentAsks struct {
	artifactID string
	owner      artifactOwner
	asks       []model.Ask
}

// owedCopiesOf marks a settlement owed, in tx, for every other document of each document's owner
// whose latest version holds the block of one of that document's asks with no ask of its own under
// that block's id (lockedCopiesOf), and returns them for the caller to arm once tx commits. Such a
// block is a copy of the ask, or one its document has not settled yet, and shows the ask as of its
// own last settlement. Settlement calls this for the asks it retracts, whose copies then open the
// block's own ask, and for the decided asks whose wording it restores; an answer or a resolution
// for the ask it closes (SettleCopiesOf), whose copies then show it. The boot's restoration finds
// the copies of every ask it restores the same way and marks them with the asks' own documents
// (restoredSettlements). The pending rows (markSettlementPending, one statement however many
// copies there are) keep the debt across a restart, for the resumption to arm. ahead, where it is
// set, is the reads an answer's or a resolution's write of its block makes next, which the copies
// read takes with it (lockedCopiesOf, blockWriteReads).
func owedCopiesOf(ctx context.Context, tx pgx.Tx, ahead *blockWriteReads, documents ...documentAsks) ([]string, error) {
	copies, err := lockedCopiesOf(ctx, tx, ahead, documents...)
	if err != nil || len(copies) == 0 {
		return nil, err
	}
	if err := markSettlementPending(ctx, tx, copies, nil, false, true, nil, false); err != nil {
		return nil, err
	}
	return copies, nil
}

// lockedCopiesOf takes the copy lock of every project among documents' owners (lockProjectCopies),
// first and in ProjectsInLockOrder's order - ascending hashtext of the key, the id the lock
// waits on, then the key - so two holders of several never wait on each other in a cycle, even
// when keys collide in hashtext (key order would then take the same two ids in opposite orders;
// colliding keys take the same id twice in a row, harmless because an advisory lock is re-entrant
// within one session), and returns, sorted and once each, every other document of each document's
// owner whose latest version holds the block of one of that document's asks with no ask of its own
// under that block's id (copiesOf). A document's latest version is read for the block's opener as
// copyOpenerArgs spells it, from askOpenerMark on. One that quotes the opener elsewhere, in
// code, is settled for nothing.
// The caller has taken no pending row and appended no event. A copy's settlement waits on the row
// this marks holding its own owner lock and room lock, which the caller never takes, and deletes
// its own row before it appends an event, so the two can wait on each other in only one direction.
//
// Where ahead is set, the copies reads go out after the copy locks in one batch with the reads
// ahead queues (blockWriteReads), one round trip, and ahead keeps what those found once it has run;
// the batch's results are read in order, and the first that fails is the error answered. Where
// it is nil, each document's copies are read in a statement of their own (copiesOf).
func lockedCopiesOf(ctx context.Context, tx pgx.Tx, ahead *blockWriteReads, documents ...documentAsks) ([]string, error) {
	ordered, err := ProjectsInLockOrder(ctx, tx, copyProjects(documents))
	if err != nil {
		return nil, err
	}
	for _, project := range ordered {
		if err := lockProjectCopies(ctx, tx, artifactOwner{Project: project}); err != nil {
			return nil, err
		}
	}
	var copies []string
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	if ahead != nil {
		b := &pgx.Batch{}
		for _, document := range documents {
			queueCopiesOf(b, document, &copies)
		}
		ahead.queue(b)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return nil, err
		}
		ahead.keep()
	} else {
		for _, document := range documents {
			found, err := copiesOf(ctx, tx, document)
			if err != nil {
				return nil, err
			}
			copies = append(copies, found...)
		}
	}
	slices.Sort(copies)
	return slices.Compact(copies), nil
}

// copyProjects is the project of each of documents whose copy lock lockedCopiesOf takes: a project
// document holding the block of one of its asks, "" for a document of no project, which
// lockProjectCopies skips.
func copyProjects(documents []documentAsks) []string {
	var projects []string
	for _, document := range documents {
		if document.owner.IssueKey == nil && slices.ContainsFunc(document.asks, func(ask model.Ask) bool { return ask.BlockID != nil }) {
			projects = append(projects, document.owner.Project)
		}
	}
	return projects
}

// ProjectsInLockOrder returns each of projects once, ordered by hashtext of the key and then by
// key. It is the one order every caller holding several projects' locks takes them in: the copy
// lock (lockProjectCopies, whose second key is that hashtext) and the API's dependency lock
// (lockProjectIssueDependencies in package api, whose id is the same hashtext). Postgres computes
// the order so it is hashtext's own; ties break by key so two colliding keys sit next to each
// other.
func ProjectsInLockOrder(ctx context.Context, q store.Queryer, projects []string) ([]string, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select p from unnest($1::text[]) as p group by p order by hashtext(p), p`, projects)
	if err != nil {
		return nil, fmt.Errorf("read project lock order: %w", err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read project lock order: %w", err)
	}
	return ordered, nil
}

// copiesOf reads the other documents of document's owner holding the block of one of its asks with
// no ask of their own under that block's id (copiesStatement).
func copiesOf(ctx context.Context, tx pgx.Tx, document documentAsks) ([]string, error) {
	query, args, blocks := copiesStatement(document)
	if !blocks {
		return nil, nil
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("find copies of asks: %w", err)
	}
	copies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read copies of asks: %w", err)
	}
	return copies, nil
}

// queueCopiesOf queues copiesOf's read of document in b, which adds what it finds to copies once
// b has run.
func queueCopiesOf(b *pgx.Batch, document documentAsks, copies *[]string) {
	query, args, blocks := copiesStatement(document)
	if !blocks {
		return
	}
	b.Queue(query, args...).Query(func(rows pgx.Rows) error {
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read copies of asks: %w", err)
		}
		*copies = append(*copies, found...)
		return nil
	})
}

// copiesStatement is the read of the copies of document's asks (owedCopiesQuery) and what it
// binds, the block ids and their opener's patterns paired as copyOpenerArgs pairs them; false
// where no ask of document has a block, which has no copy to read.
func copiesStatement(document documentAsks) (string, []any, bool) {
	var blockIDs []string
	for _, ask := range document.asks {
		if ask.BlockID != nil {
			blockIDs = append(blockIDs, *ask.BlockID)
		}
	}
	if len(blockIDs) == 0 {
		return "", nil, false
	}
	ids, patterns := copyOpenerArgs(blockIDs...)
	query, ownerKey := owedCopiesQuery(document.owner)
	return query, []any{ids, document.artifactID, ownerKey, patterns}, true
}

// copyOpenerArgs is what owedCopiesQuery binds for the openers of the ask blocks under blockIDs,
// as the two lists it pairs by position: the LIKE patterns of each block's opener, and the block's
// id once for each pattern. A waiting type's opener matches one of its two patterns: the opener
// mark, the id as pmdoc.TypedBlockIDAttribute writes it, then a space before the next attribute
// or the closing brace. The last character keeps a longer id from matching.
func copyOpenerArgs(blockIDs ...string) (ids, patterns []string) {
	ends := [...]string{` %`, `}%`}
	waiting := pmdoc.WaitingTypes()
	prefixes := make([]string, len(waiting))
	for i, typeName := range waiting {
		prefixes[i] = "%" + likeLiteral(askOpenerMark(typeName))
	}
	count := len(ends) * len(blockIDs) * len(prefixes)
	ids = make([]string, 0, count)
	patterns = make([]string, 0, count)
	for _, blockID := range blockIDs {
		id := likeLiteral(pmdoc.TypedBlockIDAttribute(blockID))
		for _, prefix := range prefixes {
			for _, end := range ends {
				ids = append(ids, blockID)
				patterns = append(patterns, prefix+id+end)
			}
		}
	}
	return ids, patterns
}

// documentOwner reads the owner of the document artifactID without locking it: the owner this
// transaction recorded for an artifacts row it is creating (Ledger.RegisterPendingArtifact), whose
// insert is queued and which no read of the transaction finds before its write phase, else the
// stored row's: as the read phase read it beside the document's ask (Ledger.RegisterArtifactOwner),
// on a ledger that queues tx's writes, or read here. A read of which ask a new document's blocks
// have (readBlockAsks) can run before that insert, and reads the owner whose documents a copy's
// source is looked for among, as addressOfDocument answers for its address.
func documentOwner(ctx context.Context, tx pgx.Tx, artifactID string) (artifactOwner, error) {
	if address, pending := pendingArtifact(ctx, artifactID); pending {
		owner := artifactOwner{Project: address.Project}
		if address.IssueKey != "" {
			owner.IssueKey = &address.IssueKey
		}
		return owner, nil
	}
	if registered, read := queueFor(ctx, tx).registeredOwner(artifactID); read {
		return artifactOwner{IssueKey: registered.IssueKey, Project: registered.Project}, nil
	}
	var owner artifactOwner
	if err := tx.QueryRow(ctx, `
		select issue_key, coalesce(project_key, '') from artifacts where id = $1
	`, artifactID).Scan(&owner.IssueKey, &owner.Project); err != nil {
		return artifactOwner{}, fmt.Errorf("load the document's owner: %w", err)
	}
	return owner, nil
}

// SettleCopiesOf marks owed, in the transaction ctx joined, the settlement of every other document
// of ask's owner showing a copy of it (owedCopiesOf), and arms each once that transaction commits
// (Ledger.Commit), so a copy shows an answer or a resolution of its source a settlement delay after
// it, rather than at its own next edit. ask is a block ask, its BlockID and BlockArtifactID set.
// The caller holds ask's owner lock, under which it read the ask, and calls this before it writes
// the source's block or appends an event: the copy lock and the copies' pending rows come before
// the source's room lock, its own pending row and its events. Every caller writes ask's block
// right after it (KeepAskBlockInStep), so on a ledger that queues its writes this first takes the
// document owner's lock with the read of the issue's state and the retirement beside it, which
// that write's retire check takes from the ledger, and sends the reads that write makes next with
// the copies read, in one batch after the copy lock (readAheadOfBlockWrite).
func (s *Service) SettleCopiesOf(ctx context.Context, ask model.Ask) error {
	tx, document, err := blockAskDocument(ctx, ask)
	if err != nil {
		return err
	}
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	ahead, err := readAheadOfBlockWrite(ctx, tx, document.artifactID)
	if err != nil {
		return err
	}
	copies, err := owedCopiesOf(ctx, tx, ahead, document)
	if err != nil {
		return err
	}
	ledger := ledgerFrom(ctx)
	ledger.owedSettlements = append(ledger.owedSettlements, copies...)
	return nil
}

// SettleCopiesOfWithdrawn marks owed, as SettleCopiesOf does for one ask, the settlement of every
// other document of each ask's owner showing a copy of one of asks, for the delete of a document,
// which withdraws its open block asks and writes no block of them (api.withdrawDocumentAsks): it
// reads nothing ahead of a block write. Every ask's copies are marked in this one call, so every
// copy lock comes before the first pending row (lockedCopiesOf); asks of one document are read
// together (blockAskDocuments). Each of asks is a block ask, its BlockID and BlockArtifactID set,
// and the caller holds each one's owner lock, under which it read it.
func (s *Service) SettleCopiesOfWithdrawn(ctx context.Context, asks ...model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	tx, documents, err := blockAskDocuments(ctx, asks)
	if err != nil {
		return err
	}
	copies, err := owedCopiesOf(ctx, tx, nil, documents...)
	if err != nil {
		return err
	}
	ledger := ledgerFrom(ctx)
	ledger.owedSettlements = append(ledger.owedSettlements, copies...)
	return nil
}

// blockAskDocument is the transaction ctx joined and the document of ask, a block ask, with the
// owner read in that transaction without locking it (documentOwner): what SettleCopiesOf reads
// the copies of ask over.
func blockAskDocument(ctx context.Context, ask model.Ask) (pgx.Tx, documentAsks, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, documentAsks{}, errUnjoined
	}
	if ask.BlockID == nil || ask.BlockArtifactID == nil {
		return nil, documentAsks{}, fmt.Errorf("ask %q is not a block ask", ask.ID)
	}
	owner, err := documentOwner(ctx, tx, *ask.BlockArtifactID)
	if err != nil {
		return nil, documentAsks{}, err
	}
	return tx, documentAsks{artifactID: *ask.BlockArtifactID, owner: owner, asks: []model.Ask{ask}}, nil
}

// blockAskDocuments is the transaction ctx joined and the documents of asks, each a block ask,
// once each in the order asks first names them, each with its asks and its owner read once in
// that transaction without locking it (documentOwner): what SettleCopiesOfWithdrawn reads the
// copies of asks over.
func blockAskDocuments(ctx context.Context, asks []model.Ask) (pgx.Tx, []documentAsks, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, nil, errUnjoined
	}
	documents := make([]documentAsks, 0, 1)
	for _, ask := range asks {
		if ask.BlockID == nil || ask.BlockArtifactID == nil {
			return nil, nil, fmt.Errorf("ask %q is not a block ask", ask.ID)
		}
		i := slices.IndexFunc(documents, func(document documentAsks) bool { return document.artifactID == *ask.BlockArtifactID })
		if i < 0 {
			owner, err := documentOwner(ctx, tx, *ask.BlockArtifactID)
			if err != nil {
				return nil, nil, err
			}
			i = len(documents)
			documents = append(documents, documentAsks{artifactID: *ask.BlockArtifactID, owner: owner})
		}
		documents[i].asks = append(documents[i].asks, ask)
	}
	return tx, documents, nil
}

// likeLiteral escapes text for a LIKE pattern, under its default escape character.
func likeLiteral(text string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text)
}

// asks reports whether block asks content, an ask row's wording: the same question, options,
// multiple and urgency. Both sides are read with line feeds. The block's text reads each carriage
// return as a line feed where it is read out of the tree (parseAskBlockLeniently, optionOfItem),
// and a row written before that read can hold the raw CR that a character reference such as
// `&#13;` in its block decodes to, so the row's question and each option's label and description
// are read through pmdoc.LineFeeds too. Read raw, such a row would never match its own block
// again: settlement would take the block's text into an open row as an edit nobody made, fail to
// write a decided row's wording back (writeDecidedWording), and the carry would read the block as
// disagreeing with its row (askAgreesWithItsNode). Text that holds no CR is compared as it stands.
func (block askBlock) asks(content model.AskEditPrevious) bool {
	return block.question == pmdoc.LineFeeds(content.Question) &&
		slices.EqualFunc(block.options, content.Options, func(read, stored model.AskOption) bool {
			return read.ID == stored.ID && read.Label == pmdoc.LineFeeds(stored.Label) &&
				read.Description == pmdoc.LineFeeds(stored.Description)
		}) &&
		block.multiple == content.Multiple && block.urgency == content.Urgency
}

// copiedAskHistoryTypes are the events copiedAskHistoryQuery reads of each ask, as a SQL list: an
// ask.opened event its wording when it opened, an ask.edited event its wording after the edit and
// before it (previous), an ask.answered event an answer, an ask.resolved event a resolution.
const copiedAskHistoryTypes = `('ask.opened', 'ask.edited', 'ask.answered', 'ask.resolved')`

// copiedAskHistoryQuery reads what each ask asked and decided at the present, from its events of
// copiedAskHistoryTypes. Its type list is a subset of events_ask_payload_id's, which the planner
// needs to use that index (migration 0030). askHistories puts the rows in id order itself, which
// for one ask's events is commit order (askHistory): an order by id here would offer the planner a
// walk of the events' primary key in place of that index.
const copiedAskHistoryQuery = `
	select id, payload->>'id', type, payload
	from events
	where type in ` + copiedAskHistoryTypes + ` and payload->>'id' = any($1)
`

// copiedAskHistoryStatement is the read of what each ask asked and decided under ctx, $1 the ask
// ids: copiedAskHistoryQuery at the present. At the cut that ctx carries (textAsks opens its
// transaction under it), it reads the asks' events from asof.AskEventsAtCut and tests the types
// outside it; the present keeps copiedAskHistoryQuery, since only a read at a cut may take
// events_ask_state (migration 20261120004316).
func copiedAskHistoryStatement(ctx context.Context) string {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return copiedAskHistoryQuery
	}
	return `
	select e.id, e.payload->>'id', e.type, e.payload
	from ` + asof.AskEventsAtCut("$1::text[]", cut.Literal()) + `
	where e.type in ` + copiedAskHistoryTypes + `
`
}

// askHistory is what one ask asked and decided, from its events in commit order: events.id. One
// ask's events all belong to the ask's owner (its issue, or the unlinked document it is on), and the
// broker draws an owner's event ids under that owner's row lock (events.Broker.Append), so an edit
// and an answer committed a moment apart keep the order they committed in, whatever their clocks
// say. Ids of different owners' events carry no such order, and no history compares two asks'.
type askHistory struct {
	// wordings are each wording the ask asked, with the event that made it current (from) and the
	// ask.edited event that retired it (until, 0 for the wording it still asks).
	wordings []askWording
	// answers and resolutions are the ask's ask.answered and ask.resolved events, in commit order,
	// less settlement's retractions, which record a block leaving its document rather than a
	// decision (settlementRetraction).
	answers     []askDecision
	resolutions []askDecision
}

type askWording struct {
	content     model.AskEditPrevious
	from, until int64
}

type askDecision struct {
	event int64
	at    time.Time
}

// shownBy reports whether block, which asks one of ask's earlier wordings, is a copy of ask: while
// ask is open, or when its answer or resolution was given while that wording was current, after
// the event that made it current and before the ask.edited event that retired it. An answer or a
// resolution given after the rewording decides a question the block does not ask, and showing it
// on the block would put a decision on a question nobody answered into a copy kept as the record.
func (history askHistory) shownBy(block askBlock, ask model.Ask) bool {
	decided, known := history.decidedAt(ask)
	for _, wording := range history.wordings {
		if wording.until == 0 || !block.asks(wording.content) {
			continue
		}
		if ask.State == "open" || known && decided >= wording.from && decided < wording.until {
			return true
		}
	}
	return false
}

// decidedAt is the event that gave ask's current answer or resolution: the first ask.answered or
// ask.resolved event recording its at. The first, because settlement's restoration of a retracted
// ask appends another ask.answered carrying the same answer. known is false for an open ask and for
// a decision no event records, which no earlier wording can then be shown with.
func (history askHistory) decidedAt(ask model.Ask) (event int64, known bool) {
	decisions, at := history.answers, time.Time{}
	switch {
	case ask.State == "answered" && ask.Answer != nil:
		at = ask.Answer.At
	case ask.State == "resolved" && ask.Resolution != nil:
		decisions, at = history.resolutions, ask.Resolution.At
	default:
		return 0, false
	}
	for _, decision := range decisions {
		if decision.at.Equal(at) {
			return decision.event, true
		}
	}
	return 0, false
}

func askHistories(ctx context.Context, tx pgx.Tx, ids []string) (map[string]askHistory, error) {
	rows, err := tx.Query(ctx, copiedAskHistoryStatement(ctx), ids)
	if err != nil {
		return nil, fmt.Errorf("load copied asks' histories: %w", err)
	}
	defer rows.Close()
	type askEvent struct {
		id      int64
		ask     string
		kind    string
		payload []byte
	}
	var events []askEvent
	for rows.Next() {
		var event askEvent
		if err := rows.Scan(&event.id, &event.ask, &event.kind, &event.payload); err != nil {
			return nil, fmt.Errorf("scan a copied ask's event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate copied asks' events: %w", err)
	}
	slices.SortFunc(events, func(a, b askEvent) int { return cmp.Compare(a.id, b.id) })
	histories := map[string]askHistory{}
	for _, event := range events {
		var payload struct {
			model.AskEditPrevious
			Previous   *model.AskEditPrevious `json:"previous"`
			Answer     *model.AskAnswer       `json:"answer"`
			Resolution *model.AskResolution   `json:"resolution"`
		}
		if err := json.Unmarshal(event.payload, &payload); err != nil {
			return nil, fmt.Errorf("decode copied ask %s's %s event: %w", event.ask, event.kind, err)
		}
		history := histories[event.ask]
		switch event.kind {
		case "ask.opened", "ask.edited":
			// Each makes its wording current and retires the one before it. An ask.opened after the
			// first is settlement's restoration of a retracted ask (reconcileAskBlocks), which asks
			// what it asked before it was retracted.
			if last := len(history.wordings) - 1; last >= 0 && history.wordings[last].until == 0 {
				history.wordings[last].until = event.id
			} else if payload.Previous != nil {
				history.wordings = append(history.wordings, askWording{content: *payload.Previous, until: event.id})
			}
			history.wordings = append(history.wordings, askWording{content: payload.AskEditPrevious, from: event.id})
		case "ask.answered":
			if payload.Answer != nil {
				history.answers = append(history.answers, askDecision{event: event.id, at: payload.Answer.At})
			}
		case "ask.resolved":
			if payload.Resolution != nil && !settlementRetraction(*payload.Resolution) {
				history.resolutions = append(history.resolutions, askDecision{event: event.id, at: payload.Resolution.At})
			}
		}
		histories[event.ask] = history
	}
	return histories, nil
}
