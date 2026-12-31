package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var errSettleJoined = errors.New("docs: an issue's documents settle outside every transaction")

const issueDocumentIDs = `select a.id::text from artifacts a where a.issue_key = $1 and a.kind = 'doc' and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null) and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) order by a.id`

const issueDocumentRooms = `select a.id::text from artifacts a where a.issue_key = $1 and a.kind = 'doc' and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null) order by a.id`

type lifecycleWriteContextKey struct{}

func withLifecycleWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, lifecycleWriteContextKey{}, true)
}

func isLifecycleWrite(ctx context.Context) bool {
	lifecycle, _ := ctx.Value(lifecycleWriteContextKey{}).(bool)
	return lifecycle
}

func (s *Service) WriteIssueAskStates(ctx context.Context, issueKey string, asks []asks.Ask, actor model.Actor, stripUnindexed bool) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	if len(asks) == 0 && !stripUnindexed {
		return nil
	}
	// kept for one release: stored-ask-state
	given := asksByID(asks)
	rows, err := tx.Query(ctx, issueDocumentIDs, issueKey)
	if err != nil {
		return fmt.Errorf("list the issue's documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the issue's documents: %w", err)
	}
	ctx = withLifecycleWrite(withOwnerVerified(ctx))
	owner := artifactOwner{IssueKey: &issueKey}
	for _, document := range documents {
		retired, err := retiredUnderOwnerLock(ctx, tx, document)
		if err != nil {
			return fmt.Errorf("read whether document %s is retired: %w", document, err)
		}
		if retired {
			continue
		}
		if err := s.writeDocumentAskStates(ctx, tx, document, owner, given, actor, stripUnindexed); err != nil {
			return fmt.Errorf("write the ask states of document %s: %w", document, err)
		}
	}
	return nil
}

func asksByID(listed []asks.Ask) map[string]asks.Ask {
	given := make(map[string]asks.Ask, len(listed))
	for _, ask := range listed {
		given[ask.ID] = ask
	}
	return given
}

func (s *Service) writeDocumentAskStates(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	moved map[string]asks.Ask,
	actor model.Actor,
	stripUnindexed bool,
) error {
	given := func(row asks.Ask) (asks.Ask, bool) {
		ask, wanted := moved[row.ID]
		return ask, wanted
	}
	reads := newAskReads(artifactID, &owner, true)
	err := readingAskSources(ctx, tx, func() error {
		return s.applyLive(ctx, artifactID, actor, func(txn *crdt.Transaction, current pmdoc.ValidDocument) error {
			if current.Node() == nil {
				s.log().Warn("dispatch: leave the ask blocks of a document outside Proof schema as they are", "artifact", artifactID)
				return nil
			}
			writes, err := issueAskStateWritesOf(current.Node(), reads, given, stripUnindexed)
			if err != nil || !writes.changedTree() {
				return err
			}
			return rewriteInTransaction(txn, writes.repairLive)
		})
	})
	switch {
	case err == nil, errors.Is(err, websocket.ErrNoChanges):
		return nil
	case errors.Is(err, ErrDocumentUnloadable) && !errors.Is(err, ErrServiceUnavailable):
		logged := []any{"project", owner.Project, "artifact", artifactID, "error", LoggedError(err)}
		if owner.IssueKey != nil {
			logged = []any{"issue", *owner.IssueKey, "artifact", artifactID, "error", LoggedError(err)}
		}
		s.log().Warn("dispatch: leave the ask blocks of a document whose history cannot load as they are", logged...)
		return nil
	case errors.Is(err, ErrDocumentTooLarge):
		s.log().Warn("dispatch: leave the ask blocks of a document at its size limit as they are", "artifact", artifactID, "error", LoggedError(err))
		return nil
	default:
		return err
	}
}

var reopenOwedAskDocuments = `
	select a.id::text from artifacts a
	where a.issue_key = $1 and a.kind = 'doc'
		and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		and (exists (select from doc_ask_block_authors b where b.artifact_id = a.id)
			or a.id = any($6::uuid[])
			or exists (
				select from ` + askrows.Unchecked(askrows.ID, askrows.BlockArtifactID, askrows.BlockID, askrows.RowOpen) + ` k
				where k.block_artifact_id = a.id and k.block_id is not null
					and (k.row_open or k.id = any($5::uuid[])))
			or exists (
				select from ` + askrows.Unchecked(askrows.BlockArtifactID, askrows.BlockID, askrows.RowState, askrows.RowResolution) + ` k
				where k.block_artifact_id = a.id and k.block_id is not null and k.row_state = 'resolved'
					and k.row_resolution->>'kind' = 'retracted'
					and ((k.row_resolution->'actor'->>'kind' = $2 and k.row_resolution->'actor'->>'id' = $3)
						or starts_with(k.row_resolution->>'reason', $4))))
	order by a.id`

func (s *Service) MarkReopenOwedAskDocuments(ctx context.Context, issueKey string, reopened []string) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	var authored []string
	if ledger := queueFor(ctx, tx); ledger != nil {
		for room, authors := range ledger.askAuthors {
			if len(authors) > 0 {
				authored = append(authored, room)
			}
		}
	}
	rows, err := tx.Query(ctx, reopenOwedAskDocuments, issueKey, SettlementActor.Kind, SettlementActor.ID, asks.SettlementRetractionReason,
		reopened, authored)
	if err != nil {
		return fmt.Errorf("list the issue's documents whose ask blocks wait for its reopen: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the issue's documents whose ask blocks wait for its reopen: %w", err)
	}
	if len(documents) == 0 {
		return nil
	}
	return markSettlementPending(ctx, tx, documents, nil, false, true, nil, false)
}

type ClosedIssueVersion struct {
	artifactID string
	version    model.Version
	stored     versions.Stored
	mover      model.Actor
}

func FollowedDocuments(documents []model.AskApprovalDocument, versions []ClosedIssueVersion) []model.AskApprovalDocument {
	followed := slices.Clone(documents)
	for index := range followed {
		for _, version := range versions {
			if version.artifactID == followed[index].ArtifactID {
				followed[index].Version = version.version.Number
			}
		}
	}
	return followed
}

func (s *Service) ClosedIssueVersions(ctx context.Context, issueKey string) ([]ClosedIssueVersion, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, errUnjoined
	}
	rows, err := tx.Query(ctx, issueDocumentEditSources, issueKey)
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closedEditSource, error) {
		var document closedEditSource
		err := row.Scan(&document.artifactID, &document.lastActor)
		return document, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	var versions []ClosedIssueVersion
	for _, document := range documents {
		retired, err := retiredUnderOwnerLock(ctx, tx, document.artifactID)
		if err != nil {
			return nil, fmt.Errorf("read whether document %s is retired: %w", document.artifactID, err)
		}
		if retired {
			continue
		}
		mover := SettlementActor
		if document.lastActor != nil {
			if err := json.Unmarshal(document.lastActor, &mover); err != nil {
				return nil, fmt.Errorf("decode the closed edit source of document %s: %w", document.artifactID, err)
			}
		}
		latest, err := latestVersion(ctx, tx, document.artifactID)
		if err != nil {
			return nil, fmt.Errorf("read the latest version of document %s: %w", document.artifactID, err)
		}
		owed, err := contentChangedSinceVersion(ctx, tx, document.artifactID, latest.docUpdateVersion)
		if err != nil {
			return nil, fmt.Errorf("read the updates of document %s after its latest version: %w", document.artifactID, err)
		}
		if !owed {
			versions = append(versions, ClosedIssueVersion{artifactID: document.artifactID, version: latest.Version, stored: latest.stored(), mover: mover})
		}
	}
	return versions, nil
}

func (s *Service) FollowClosedIssueVersions(ctx context.Context, issueKey string, versions []ClosedIssueVersion) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	for _, version := range versions {
		if err := s.followVersion(ctx, tx, version); err != nil {
			return fmt.Errorf("follow the latest version of document %s: %w", version.artifactID, err)
		}
	}
	return writeExec(ctx, tx, "delete the closed edit sources of the issue's settled documents", dropSettledClosedEditSources, issueKey)
}

// versionsAReopenReads is one row for each stored version that a reopen may read: the latest one of
// each live document that stands approved at an earlier version, by the rule of NewestReview, or
// that a restored request names, and the versions that the approval and the request name.
const versionsAReopenReads = `
	with followed as (
		select a.id, latest.number, case when review.state = 'approved' then review.version end as approved
		from artifacts a
		cross join lateral (select max(v.number) as number from artifact_versions v where v.artifact_id = a.id) latest
		left join lateral (
			select state, version from artifact_reviews
			where artifact_id = a.id and ` + CurrentReviewAuthoritySQL + `
			order by ` + ReviewOrder + `
			limit 1
		) review on true
		where a.issue_key = $1 and a.kind = 'doc'
			and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
			and (review.state = 'approved' and review.version < latest.number or a.id::text = any($2::text[]))
	), named as (
		select id, number from followed
		union select id, approved from followed
		union select f.id, r.version from followed f join unnest($2::text[], $3::integer[]) r(artifact_id, version) on r.artifact_id = f.id::text
	)
	select v.artifact_id::text, v.number
	from named n join artifact_versions v on v.artifact_id = n.id and v.number = n.number
	order by v.artifact_id, v.number desc`

// ReopenReadsNewerContent says whether a reopen of issueKey, which restores requests that name the
// documents of requested, may read a version that holds what this build does not know, and so be
// refused (followVersion).
func ReopenReadsNewerContent(ctx context.Context, q store.Queryer, issueKey string, requested []model.AskApprovalDocument) (bool, error) {
	ids, numbers := make([]string, len(requested)), make([]int, len(requested))
	for index, document := range requested {
		ids[index], numbers[index] = document.ArtifactID, document.Version
	}
	rows, err := q.Query(ctx, versionsAReopenReads, issueKey, ids, numbers)
	if err != nil {
		return false, fmt.Errorf("list the document versions a reopen reads: %w", err)
	}
	type storedVersion struct {
		ArtifactID string
		Number     int
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedVersion])
	if err != nil {
		return false, fmt.Errorf("list the document versions a reopen reads: %w", err)
	}
	for _, version := range read {
		stored, err := versions.Text(ctx, q, version.ArtifactID, version.Number)
		if err != nil {
			return false, fmt.Errorf("read version %d of document %s: %w", version.Number, version.ArtifactID, err)
		}
		if stored.File {
			continue
		}
		if _, err := stored.Tree(); holdsNewerContent(err) {
			return true, nil
		} else if err != nil && !errors.Is(err, pmdoc.ErrSchema) {
			return false, fmt.Errorf("read version %d of document %s: %w", version.Number, version.ArtifactID, err)
		}
	}
	return false, nil
}

type closedEditSource struct {
	artifactID string
	lastActor  []byte
}

const issueDocumentEditSources = `
	select a.id::text, kept.last_actor
	from artifacts a left join doc_closed_edit_sources kept on kept.artifact_id = a.id
	where a.issue_key = $1 and a.kind = 'doc'
		and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
	order by a.id`

const dropSettledClosedEditSources = `
	delete from doc_closed_edit_sources kept
	using artifacts a
	where a.id = kept.artifact_id and a.issue_key = $1 and a.kind = 'doc'
		and not exists (select from doc_settlements_pending p where p.artifact_id = kept.artifact_id)`

func (s *Service) followVersion(ctx context.Context, tx pgx.Tx, latest ClosedIssueVersion) error {
	if err := moveApprovalAsk(ctx, tx, s.events, latest.artifactID, latest.version, latest.stored, nil, latest.mover, nil, true); err != nil {
		return err
	}
	if err := refuseSecondCarry(ctx, tx, latest.artifactID); err != nil {
		return err
	}
	newest, err := NewestReview(ctx, tx, latest.artifactID)
	if err != nil || newest == nil || newest.State != "approved" || newest.Version >= latest.version.Number {
		return err
	}
	if err := latest.stored.Admit(); err != nil {
		return skipUnreadableVersion(s.logger, latest.artifactID, latest.version.Number, err)
	}
	return s.carryStandingApproval(ctx, tx, latest.artifactID, latest.version.Number, renderedTree{markdown: latest.stored.Text}, *newest, decisionStepCases{}, eventSink(ctx))
}

func readIssueAskStateWrites(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	tree *pmdoc.Node,
	wanted func(row asks.Ask) (asks.Ask, bool),
	stripUnindexed bool,
) (settlementReconciliation, error) {
	reads := newAskReads(artifactID, &owner, true)
	var writes settlementReconciliation
	err := readingAskSources(ctx, tx, func() error {
		var err error
		writes, err = issueAskStateWritesOf(tree, reads, wanted, stripUnindexed)
		return err
	})
	return writes, err
}

func issueAskStateWritesOf(
	tree *pmdoc.Node,
	reads *askReads,
	wanted func(row asks.Ask) (asks.Ask, bool),
	stripUnindexed bool,
) (settlementReconciliation, error) {
	var writes settlementReconciliation
	blocks := readableAskBlocks(tree)
	if len(blocks) == 0 {
		return writes, nil
	}
	read, err := reads.blockAsks(blocks)
	if err != nil {
		return settlementReconciliation{}, err
	}
	rows, sources := read.rows, read.sources
	// kept for one release: stored-ask-state
	kept := reads.shown()
	// kept for one release: stored-ask-state
	shown := func(ask, row asks.Ask) asks.Ask {
		if ask.State != row.State {
			return ask
		}
		return kept(ask)
	}
	for _, block := range blocks {
		if row, indexed := rows[block.id]; indexed {
			if ask, write := wanted(row); write && ask.State != "answered" {
				writes.repairs = append(writes.repairs, askRepair(block.id, askReadableWrite(shown(ask, row), "")))
			}
			continue
		}
		if source, copied := sources[block.id]; copied {
			if ask, write := wanted(source.ask); write {
				writes.repairs = append(writes.repairs, askRepair(block.id, askReadableWrite(shown(ask, source.ask), source.document)))
			}
			continue
		}
		if stripUnindexed {
			writes.repairs = append(writes.repairs, askRepair(block.id, withoutStoredAskAttributes))
		}
	}
	return writes, nil
}

type askReads struct {
	artifactID string
	owner      *artifactOwner
	answers    bool
	read       bool
	rows       map[string]asks.Ask
	sources    map[string]copiedSource
	sought     map[string]struct{}
	nodes      map[string]askNodeAnswer
}

func newAskReads(artifactID string, owner *artifactOwner, answers bool) *askReads {
	return &askReads{artifactID: artifactID, owner: owner, answers: answers}
}

func (r *askReads) readRows(ctx context.Context, tx pgx.Tx) error {
	rows, err := loadAskBlocks(ctx, tx, r.artifactID)
	if err != nil {
		return err
	}
	r.rows, r.read = rows, true
	if !r.answers {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, ask := range rows {
		ids = append(ids, ask.ID)
	}
	r.nodes, err = askNodeAnswers(ctx, tx, ids)
	return err
}

func (r *askReads) blockAsks(blocks []askBlock) (blockAsks, error) {
	if !r.read {
		return blockAsks{}, &unreadAskSources{reads: r}
	}
	unindexed := unindexedAskBlockIDs(blocks, r.rows)
	for _, id := range unindexed {
		if _, sought := r.sought[id]; !sought {
			return blockAsks{}, &unreadAskSources{reads: r, blocks: blocks, unindexed: unindexed}
		}
	}
	read := blockAsks{rows: r.rows}
	if len(unindexed) == 0 {
		return read, nil
	}
	read.owner, read.sources = r.owner, make(map[string]copiedSource, len(unindexed))
	for _, id := range unindexed {
		if source, copied := r.sources[id]; copied {
			read.sources[id] = source
		}
	}
	return read, nil
}

// kept for one release: stored-ask-state
func (r *askReads) withAsk(tree *pmdoc.Node) (map[string]bool, error) {
	read, err := r.blockAsks(readableAskBlocks(tree))
	if err != nil {
		return nil, err
	}
	withAsk := make(map[string]bool, len(read.rows)+len(read.sources))
	for id := range read.rows {
		withAsk[id] = true
	}
	for id := range read.sources {
		withAsk[id] = true
	}
	return withAsk, nil
}

// kept for one release: stored-ask-state
func (r *askReads) shown() func(asks.Ask) asks.Ask {
	return func(ask asks.Ask) asks.Ask { return keptFromItsNode(ask, r.nodes) }
}

type unreadAskSources struct {
	reads     *askReads
	blocks    []askBlock
	unindexed []string
}

func (e *unreadAskSources) Error() string {
	return fmt.Sprintf("the asks of %d ask blocks of document %s are unread", len(e.unindexed), e.reads.artifactID)
}

func readingAskSources(ctx context.Context, tx pgx.Tx, run func() error) error {
	for {
		err := run()
		var unread *unreadAskSources
		if !errors.As(err, &unread) {
			return err
		}
		if err := unread.read(ctx, tx); err != nil {
			return err
		}
	}
}

func (e *unreadAskSources) read(ctx context.Context, tx pgx.Tx) error {
	r := e.reads
	if !r.read {
		return r.readRows(ctx, tx)
	}
	if r.owner == nil {
		owner, err := documentOwner(ctx, tx, r.artifactID)
		if err != nil {
			return err
		}
		r.owner = &owner
	}
	sources, err := readCopiedAskSources(ctx, tx, r.artifactID, *r.owner, e.blocks, e.unindexed)
	if err != nil {
		return err
	}
	if r.sought == nil {
		r.sought = make(map[string]struct{}, len(e.unindexed))
	}
	for _, id := range e.unindexed {
		r.sought[id] = struct{}{}
	}
	if r.sources == nil {
		r.sources = make(map[string]copiedSource, len(sources))
	}
	var unread []string
	for id, source := range sources {
		r.sources[id] = source
		if _, held := r.nodes[source.ask.ID]; !held {
			unread = append(unread, source.ask.ID)
		}
	}
	if !r.answers || len(unread) == 0 {
		return nil
	}
	nodes, err := askNodeAnswers(ctx, tx, unread)
	if err != nil {
		return err
	}
	if r.nodes == nil {
		r.nodes = make(map[string]askNodeAnswer, len(nodes))
	}
	maps.Copy(r.nodes, nodes)
	return nil
}

func closedIssueAskState(row asks.Ask) (asks.Ask, bool) {
	return row, row.State == "resolved" || row.State == "answered"
}

func readableAskBlocks(tree *pmdoc.Node) []askBlock {
	var blocks []askBlock
	seen := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		id := node.ID()
		if _, repeated := seen[id]; repeated {
			return true
		}
		seen[id] = struct{}{}
		if block, err := parseAskBlock(node); err == nil {
			blocks = append(blocks, block)
		}
		return true
	})
	return blocks
}

const (
	issueSettleAttempts   = 3
	issueSettleBudget     = 3 * time.Second
	issueSettleRetryPause = 20 * time.Millisecond
)

// IssueOwesSettlement reports whether a stored row holds a settlement that SettleIssueDocuments would
// run for the issue. An edit that its room has not yet appended has no row.
func IssueOwesSettlement(ctx context.Context, q store.Queryer, issueKey string) (bool, error) {
	rows, err := q.Query(ctx, issueDocumentRooms, issueKey)
	if err != nil {
		return false, fmt.Errorf("list the issue's documents: %w", err)
	}
	rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("list the issue's documents: %w", err)
	}
	for _, room := range rooms {
		if owes, err := settlementPending(ctx, q, room); err != nil || owes {
			return owes, err
		}
	}
	return false, nil
}

func (s *Service) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	if ledgerFrom(ctx).inTransaction() {
		return errSettleJoined
	}
	rooms, err := s.documentRooms(ctx, "the issue's documents", issueDocumentRooms, issueKey)
	if err != nil {
		return err
	}
	deadline := s.clock.Now().Add(s.issueSettleBudget)
	var failures []error
	for _, room := range rooms {
		var err error
		for attempt := 1; attempt <= issueSettleAttempts && (attempt == 1 || s.clock.Now().Before(deadline)); attempt++ {
			if attempt > 1 && (ctx.Err() != nil || s.stopping.Load()) {
				break
			}
			if err = s.settleOwedNow(ctx, room, deadline); err == nil || attempt == issueSettleAttempts {
				break
			}
			_ = s.clock.Sleep(ctx, min(issueSettleRetryPause, deadline.Sub(s.clock.Now())))
		}
		if err != nil {
			s.log().Warn("dispatch: settle a document of an issue", "issue", issueKey, "room", room, "error", LoggedError(err))
			failures = append(failures, fmt.Errorf("settle document %s: %w", room, err))
		}
	}
	return errors.Join(failures...)
}

func (s *Service) settleOwedNow(ctx context.Context, room string, deadline time.Time) error {
	waitCtx, cancel := s.clock.WithDeadline(ctx, deadline)
	err := s.waitForDurableAppends(waitCtx, room)
	cancel()
	if err != nil {
		return fmt.Errorf("wait for the room's appends to become durable: %w", err)
	}
	owes, err := settlementPending(ctx, s.store.Pool, room)
	if err != nil || !owes {
		return err
	}
	state := s.lockState(room)
	if !s.takeSettleTimer(state.settle) && !s.admit(&s.settles) {
		s.unlockState(room, state)
		return ErrServiceUnavailable
	}
	generation := state.roomGeneration
	state.settling++
	s.unlockState(room, state)
	outcome := s.settleRoomWithin(ctx, room, generation, false)
	state.mu.Lock()
	state.settling--
	s.unlockState(room, state)
	s.retireSettlementRoom(room)
	s.settles.Done()
	if outcome.next == settleEnded && errors.Is(outcome.err, ErrDocumentTooLarge) {
		return nil
	}
	if outcome.err != nil {
		return outcome.err
	}
	if owes, err = settlementPending(ctx, s.store.Pool, room); err != nil {
		return err
	}
	if owes {
		return errors.New("the document still owes a settlement")
	}
	return nil
}
