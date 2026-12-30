package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

type BlockRef struct {
	ArtifactID string
	BlockID    string
}

// kept for one release: roll-window-attributes
func logUnindexedAskBlocks(logger *slog.Logger, issueKey string, blocks []BlockRef) {
	for _, block := range blocks {
		logTo(logger).Warn("dispatch: mark resolved an ask block no settlement indexed before its issue closed",
			"issue", issueKey, "artifact", block.ArtifactID, "block", block.BlockID)
	}
}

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

func (s *Service) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]BlockRef, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, errUnjoined
	}
	if len(asks) == 0 && !markUnindexed {
		return nil, nil
	}
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	twoBuilds, err := anotherBuildServes(ctx, tx)
	if err != nil {
		return nil, err
	}
	given := asksByID(asks)
	rows, err := tx.Query(ctx, issueDocumentIDs, issueKey)
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	ctx = withLifecycleWrite(withOwnerVerified(ctx))
	owner := artifactOwner{IssueKey: &issueKey}
	var unindexed []BlockRef
	for _, document := range documents {
		retired, err := retiredUnderOwnerLock(ctx, tx, document)
		if err != nil {
			return nil, fmt.Errorf("read whether document %s is retired: %w", document, err)
		}
		if retired {
			continue
		}
		marked, err := s.writeDocumentAskStates(ctx, tx, document, owner, given, actor, markUnindexed, twoBuilds)
		if err != nil {
			return nil, fmt.Errorf("write the ask states of document %s: %w", document, err)
		}
		unindexed = append(unindexed, marked...)
	}
	// kept for one release: roll-window-attributes
	logUnindexedAskBlocks(s.logger, issueKey, unindexed)
	return unindexed, nil
}

func asksByID(asks []model.Ask) map[string]model.Ask {
	given := make(map[string]model.Ask, len(asks))
	for _, ask := range asks {
		given[ask.ID] = ask
	}
	return given
}

func (s *Service) writeDocumentAskStates(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	asks map[string]model.Ask,
	actor model.Actor,
	markUnindexed, twoBuilds bool,
) ([]BlockRef, error) {
	given := func(row model.Ask) (model.Ask, bool) {
		ask, wanted := asks[row.ID]
		return ask, wanted
	}
	var writes *issueAskStateWrites
	err := s.applyLive(ctx, artifactID, actor, func(doc *crdt.Doc, current pmdoc.ValidDocument, _ func(func(*crdt.Transaction))) error {
		if current.Node() == nil {
			s.log().Warn("dispatch: leave the ask blocks of a document outside Proof schema as they are", "artifact", artifactID)
			return nil
		}
		var err error
		writes, err = readIssueAskStateWrites(ctx, tx, artifactID, owner, current.Node(), given, markUnindexed, twoBuilds)
		if err != nil || writes.empty() {
			return err
		}
		_, err = rewriteLive(doc, nil, writes.apply)
		return err
	})
	switch {
	case err == nil, errors.Is(err, websocket.ErrNoChanges):
	case errors.Is(err, ErrDocumentUnloadable) && !errors.Is(err, ErrServiceUnavailable):
		logged := []any{"project", owner.Project, "artifact", artifactID, "error", LoggedError(err)}
		if owner.IssueKey != nil {
			logged = []any{"issue", *owner.IssueKey, "artifact", artifactID, "error", LoggedError(err)}
		}
		s.log().Warn("dispatch: leave the ask blocks of a document whose history cannot load as they are", logged...)
		return nil, nil
	default:
		return nil, err
	}
	if writes == nil {
		return nil, nil
	}
	// kept for one release: roll-window-attributes
	return writes.marked, nil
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
	tree, err := latest.stored.Tree()
	if err != nil {
		return skipUnreadableVersion(s.logger, latest.artifactID, latest.version.Number, err)
	}
	return s.carryStandingApproval(ctx, tx, latest.artifactID, latest.version.Number, renderedTree{tree: tree, markdown: latest.stored.Text}, *newest, decisionStepCases{}, eventSink(ctx))
}

type issueAskStateWrites struct {
	artifactID string
	writes     settlementReconciliation
	// kept for one release: roll-window-attributes
	repeats []repeatedAskBlock
	// kept for one release: roll-window-attributes
	marked []BlockRef
}

func readIssueAskStateWrites(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	tree *pmdoc.Node,
	wanted func(row model.Ask) (model.Ask, bool),
	markUnindexed, twoBuilds bool,
) (*issueAskStateWrites, error) {
	found := &issueAskStateWrites{artifactID: artifactID}
	blocks, repeats := readableAskBlocks(tree)
	// kept for one release: roll-window-attributes
	if markUnindexed && twoBuilds {
		found.repeats = repeats
	}
	if len(blocks) == 0 {
		return found, nil
	}
	read, err := readBlockAsks(ctx, tx, artifactID, &owner, blocks, readCopiedAskSources)
	if err != nil {
		return nil, err
	}
	rows, sources := read.rows, read.sources
	// kept for one release: stored-ask-state
	kept, err := shownAsks(ctx, tx, twoBuilds, read)
	if err != nil {
		return nil, err
	}
	// kept for one release: stored-ask-state
	shown := func(ask, row model.Ask) model.Ask {
		if ask.State != row.State {
			return ask
		}
		return kept(ask)
	}
	for _, block := range blocks {
		if row, indexed := rows[block.id]; indexed {
			if ask, write := wanted(row); write && ask.State != "answered" {
				found.writes.repairs = append(found.writes.repairs, askRepair(block.id, askReadableWrite(twoBuilds, shown(ask, row), "")))
			}
			continue
		}
		if source, copied := sources[block.id]; copied {
			if ask, write := wanted(source.ask); write {
				copyWrite := askReadableWrite(twoBuilds, shown(ask, source.ask), source.document)
				// kept for one release: roll-window-attributes
				if twoBuilds && ask.State == "answered" {
					copyWrite = answeredCopyWrite(ask, source.document)
				}
				found.writes.repairs = append(found.writes.repairs, askRepair(block.id, copyWrite))
			}
			continue
		}
		if markUnindexed {
			ref := BlockRef{ArtifactID: artifactID, BlockID: block.id}
			resolve := unindexedAskResolution(twoBuilds)
			found.writes.repairs = append(found.writes.repairs, askRepair(block.id, func(node *pmdoc.Node) bool {
				if !resolve(node) {
					return false
				}
				// kept for one release: roll-window-attributes
				if twoBuilds {
					found.marked = append(found.marked, ref)
				}
				return true
			}))
		}
	}
	return found, nil
}

func (w *issueAskStateWrites) empty() bool {
	// kept for one release: roll-window-attributes
	if len(w.repeats) > 0 {
		return false
	}
	return len(w.writes.repairs) == 0
}

func (w *issueAskStateWrites) apply(live *pmdoc.Node) bool {
	repaired := w.writes.repairLive(live)
	// kept for one release: roll-window-attributes
	repeated := markRepeatedAskBlocks(live, w.artifactID, w.repeats)
	// kept for one release: roll-window-attributes
	w.marked = append(w.marked, repeated...)
	return repaired || len(repeated) > 0
}

func closedIssueAskState(row model.Ask) (model.Ask, bool) {
	return row, row.State == "resolved" || row.State == "answered"
}

// kept for one release: roll-window-attributes
func answeredCopyWrite(ask model.Ask, copied string) func(*pmdoc.Node) bool {
	whole := askReadableWith(rollWindowAskAttributes(true, ask, copied))
	withheld := askReadableWriteWithheld(ask, copied)
	return func(node *pmdoc.Node) bool {
		if !whole(attributesOf(node)) {
			return false
		}
		return withheld(node)
	}
}

// kept for one release: roll-window-attributes
func resolveUnindexedAskBlock(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	if state, _ := view.State(); state == pmdoc.AskStateResolved {
		return false
	}
	view.SetState(pmdoc.AskStateResolved)
	return true
}

func unindexedAskResolution(twoBuilds bool) func(*pmdoc.Node) bool {
	// kept for one release: roll-window-attributes
	if twoBuilds {
		return resolveUnindexedAskBlock
	}
	return withoutStoredAskAttributes
}

func readableAskBlocks(tree *pmdoc.Node) ([]askBlock, []repeatedAskBlock) {
	var blocks []askBlock
	// kept for one release: roll-window-attributes
	var repeats []repeatedAskBlock
	seen := map[string]struct{}{}
	index := -1
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		index++
		id := node.ID()
		if _, repeated := seen[id]; repeated {
			// kept for one release: roll-window-attributes
			if state, _ := pmdoc.AskOf(node).State(); id != "" && state != pmdoc.AskStateResolved {
				if _, err := parseAskBlock(node); err == nil {
					repeats = append(repeats, repeatedAskBlock{index: index, id: id})
				}
			}
			return true
		}
		seen[id] = struct{}{}
		if block, err := parseAskBlock(node); err == nil {
			blocks = append(blocks, block)
		}
		return true
	})
	return blocks, repeats
}

// kept for one release: roll-window-attributes
type repeatedAskBlock struct {
	index int
	id    string
}

// kept for one release: roll-window-attributes
func markRepeatedAskBlocks(live *pmdoc.Node, artifactID string, repeats []repeatedAskBlock) []BlockRef {
	if len(repeats) == 0 {
		return nil
	}
	var marked []BlockRef
	next, index := 0, -1
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		index++
		if index < repeats[next].index {
			return true
		}
		repeat := repeats[next]
		next++
		if id := node.ID(); id == repeat.id && resolveUnindexedAskBlock(node) {
			marked = append(marked, BlockRef{ArtifactID: artifactID, BlockID: repeat.id})
		}
		return next < len(repeats)
	})
	return marked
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
