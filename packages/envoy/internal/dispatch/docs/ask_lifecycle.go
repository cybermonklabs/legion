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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var errSettleJoined = errors.New("docs: an issue's documents settle outside every transaction")

const (
	liveIssueDocuments = `from artifacts a where a.issue_key = $1 and a.kind = 'doc' and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)`
	notRetired         = ` and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)`
	owesSettlement     = `exists (select from doc_settlements_pending p where p.artifact_id = a.id)`
	namedOrOwing       = ` and (a.id = any($2::uuid[]) or ` + owesSettlement + `)`

	issueDocumentIDs     = `select a.id::text ` + liveIssueDocuments + notRetired + ` order by a.id`
	issueDocumentRooms   = `select a.id::text ` + liveIssueDocuments + ` order by a.id`
	owingIssueDocuments  = `select a.id::text ` + liveIssueDocuments + notRetired + namedOrOwing + ` order by a.id`
	owingIssueRooms      = `select a.id::text ` + liveIssueDocuments + namedOrOwing + ` order by a.id`
	issueOwesASettlement = `select exists (select ` + liveIssueDocuments + ` and ` + owesSettlement + `)`
)

var issueDocumentsToShow = `select a.id::text ` + liveIssueDocuments + notRetired + `
		and (a.id = any($2::uuid[])
			or (select 1 from doc_settlements_pending p where p.artifact_id = a.id) is not null
			or (select 1 from document_blocks b
				where b.artifact_id = a.id and (b.block_id in (select unnest($3::text[]))) is true limit 1) is not null
			or ` + refs.BlockIndexOwedSQL("a", newestDocumentVersion("v.number")) + `
			or (select 1 from document_blocks b where b.artifact_id = a.id limit 1) is null
				and coalesce(` + newestDocumentVersion(versions.DocumentSizeOf("v")) + `, 1) > 0)
		order by a.id`

func newestDocumentVersion(column string) string {
	return `(select ` + column + ` from artifact_versions v
		where v.artifact_id = a.id and ` + versions.IsDocument("v") + ` order by v.number desc limit 1)`
}

// ClaimIssueDocuments claims each document that WriteIssueAskStates can change, in the opening of the
// write (store.ClaimDocument).
func ClaimIssueDocuments(ctx context.Context, tx pgx.Tx, issueKey string) error {
	documents, err := listDocuments(ctx, tx, issueDocumentIDs, issueKey)
	if err != nil {
		return err
	}
	return store.ClaimDocument(tx, store.IssueOwner(issueKey), documents...)
}

func listDocuments(ctx context.Context, q store.Queryer, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the issue's documents: %w", err)
	}
	return documents, nil
}

// IssueDocumentLive reports whether artifact is a document of issue that is neither retired nor deleted.
func IssueDocumentLive(ctx context.Context, q store.Queryer, issue, artifact string) (live bool, err error) {
	err = q.QueryRow(ctx, `select exists (select `+liveIssueDocuments+notRetired+` and a.id::text = $2)`, issue, artifact).Scan(&live)
	return live, err
}

type lifecycleWriteContextKey struct{}

func withLifecycleWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, lifecycleWriteContextKey{}, true)
}

func isLifecycleWrite(ctx context.Context) bool {
	lifecycle, _ := ctx.Value(lifecycleWriteContextKey{}).(bool)
	return lifecycle
}

// LateStates is what a repair of a closed issue also writes into the documents that it opens anyway:
// the questions that ended before it, and the blocks that have no question, which lose their stored
// state.
type LateStates struct{ Ended []asks.Ask }

// CopyWrite says when a document that only copies an issue's questions gets the states of a write.
type CopyWrite int

const (
	// CopiesNow writes the states into every document that can show one of the questions.
	CopiesNow CopyWrite = iota
	// CopiesAtSettlement writes them into the documents that ask the questions, and into those that
	// the same transaction changed or settled. Each other document owes its settlement instead.
	CopiesAtSettlement
)

func documentsToShow(ctx context.Context, tx pgx.Tx, issueKey string, shown []asks.Ask) ([]string, error) {
	var blocks []string
	for _, ask := range shown {
		if ask.BlockID == nil {
			continue
		}
		if len(*ask.BlockID) > text.MaxBlockIDBytes {
			return listDocuments(ctx, tx, issueDocumentIDs, issueKey)
		}
		blocks = append(blocks, *ask.BlockID)
	}
	return listDocuments(ctx, tx, issueDocumentsToShow, issueKey, queueFor(ctx, tx).changedDocuments(), blocks)
}

func oweCopiesTheirSettlement(ctx context.Context, tx pgx.Tx, documents []string, shown []asks.Ask) (opened []string, err error) {
	ledger := ledgerFrom(ctx)
	asking := make(map[string]struct{}, len(shown))
	for _, ask := range shown {
		if ask.BlockID != nil && ask.BlockArtifactID != nil {
			asking[*ask.BlockArtifactID] = struct{}{}
		}
	}
	var owing []string
	for _, document := range documents {
		_, asks := asking[document]
		if _, changed := ledger.live[document]; asks || changed {
			opened = append(opened, document)
		} else {
			owing = append(owing, document)
		}
	}
	if len(owing) == 0 {
		return opened, nil
	}
	if err := markSettlementPending(ctx, tx, owing, nil, false, true, nil, false); err != nil {
		return nil, err
	}
	ledger.owedSettlements = append(ledger.owedSettlements, owing...)
	return opened, nil
}

func (s *Service) WriteIssueAskStates(ctx context.Context, issueKey string, shown []asks.Ask, actor model.Actor, late *LateStates, copies CopyWrite) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	if late == nil && !slices.ContainsFunc(shown, func(ask asks.Ask) bool { return ask.BlockID != nil }) {
		return nil
	}
	documents, err := documentsToShow(ctx, tx, issueKey, shown)
	if err != nil {
		return err
	}
	if copies == CopiesAtSettlement {
		if documents, err = oweCopiesTheirSettlement(ctx, tx, documents, shown); err != nil {
			return err
		}
	}
	// kept for one release: stored-ask-state
	given := asksByID(shown)
	if late != nil {
		maps.Copy(given, asksByID(late.Ended))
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
		if err := s.writeDocumentAskStates(ctx, tx, document, owner, given, actor, late != nil); err != nil {
			return fmt.Errorf("write the ask states of document %s: %w", document, err)
		}
	}
	return nil
}

func (s *Service) WriteDocumentAskStates(ctx context.Context, artifactID string, listed []asks.Ask, actor model.Actor) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	if len(listed) == 0 {
		return nil
	}
	retired, err := retiredUnderOwnerLock(ctx, tx, artifactID)
	if err != nil {
		return fmt.Errorf("read whether document %s is retired: %w", artifactID, err)
	}
	if retired {
		return nil
	}
	owner, err := documentOwner(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	// kept for one release: stored-ask-state
	given := asksByID(listed)
	if err := s.writeDocumentAskStates(withLifecycleWrite(withOwnerVerified(ctx)), tx, artifactID, owner, given, actor, false); err != nil {
		return fmt.Errorf("write the ask states of document %s: %w", artifactID, err)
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

// Even without an ask-state write, the document may hold stored edits that have not been settled.
func (s *Service) SettleRestoredDocument(ctx context.Context, artifactID string) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	if err := markSettlementPending(ctx, tx, []string{artifactID}, nil, false, true, nil, false); err != nil {
		return err
	}
	ledger := ledgerFrom(ctx)
	ledger.owedSettlements = append(ledger.owedSettlements, artifactID)
	return nil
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
	err := s.applyLive(ctx, artifactID, actor, func(doc *crdt.Doc, current pmdoc.ValidDocument, _ func(func(*crdt.Transaction))) error {
		if current.Node() == nil {
			s.log().Warn("dispatch: leave the ask blocks of a document outside Proof schema as they are", "artifact", artifactID)
			return nil
		}
		writes, err := readIssueAskStateWrites(ctx, tx, artifactID, owner, current.Node(), given, stripUnindexed)
		if err != nil || !writes.changedTree() {
			return err
		}
		_, err = rewriteLive(doc, writes.repairLive)
		return err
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

// ClosedIssueVersions returns the latest version of each document of issueKey that a reopen can move
// an approval or an approval request to. The caller passes in restored the documents that the
// requests it opens again name, since the store does not hold those requests as open yet.
func (s *Service) ClosedIssueVersions(ctx context.Context, issueKey string, restored []model.AskApprovalDocument) ([]ClosedIssueVersion, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, errUnjoined
	}
	named := queueFor(ctx, tx).versionedDocuments()
	for _, document := range restored {
		named = append(named, document.ArtifactID)
	}
	rows, err := tx.Query(ctx, versionsAReopenFollows, issueKey, named)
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
		changed, err := contentChangedSinceVersion(ctx, tx, document.artifactID, latest.docUpdateVersion)
		if err != nil {
			return nil, fmt.Errorf("read the updates of document %s after its latest version: %w", document.artifactID, err)
		}
		pending := pendingRoomOf(ctx, tx, document.artifactID)
		owed := pending != nil && pending.changed
		if changed && !owed {
			if owed, err = settlementPending(ctx, tx, document.artifactID); err != nil {
				return nil, fmt.Errorf("read whether document %s owes a settlement: %w", document.artifactID, err)
			}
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

const followedDocuments = `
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
			and (review.state = 'approved' and review.version < latest.number or a.id::text = any($2::text[]))`

var versionsAReopenFollows = `
	with moved as (
		select id from (` + followedDocuments + `) followed
		union
		select a.id ` + liveIssueDocuments + ` and a.id::text in (` + asks.DocumentsOfOpenRequests + `)
	)
	select moved.id::text, kept.last_actor
	from moved left join doc_closed_edit_sources kept on kept.artifact_id = moved.id
	order by moved.id`

// versionsAReopenReads is one row for each stored version that a reopen may read: the latest one of
// each live document that stands approved at an earlier version, by the rule of NewestReview, or
// that a restored request names, and the versions that the approval and the request name.
const versionsAReopenReads = `
	with followed as (` + followedDocuments + `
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
	return s.carryStandingApproval(ctx, tx, latest.artifactID, latest.version.Number, renderedTree{markdown: latest.stored.Text}, *newest, eventSink(ctx))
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
	var writes settlementReconciliation
	blocks := readableAskBlocks(tree)
	if len(blocks) == 0 {
		return writes, nil
	}
	read, err := readBlockAsks(ctx, tx, artifactID, &owner, blocks, readCopiedAskSources)
	if err != nil {
		return settlementReconciliation{}, err
	}
	rows, sources := read.rows, read.sources
	// kept for one release: stored-ask-state
	kept, err := shownAsks(ctx, tx, read)
	if err != nil {
		return settlementReconciliation{}, err
	}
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
	var owes bool
	if err := q.QueryRow(ctx, issueOwesASettlement, issueKey).Scan(&owes); err != nil {
		return false, fmt.Errorf("read whether the issue owes a settlement: %w", err)
	}
	return owes, nil
}

// SettleIssueDocuments settles each document of the issue that owes a settlement, trying one that
// stopped short again. The Legion fence's refusal ends it: the fence only rises, so the caller's next
// settlement would be refused too, and each one reloads a room.
func (s *Service) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	if ledgerFrom(ctx).inTransaction() {
		return errSettleJoined
	}
	rooms, err := listDocuments(ctx, s.store.Pool, issueDocumentRooms, issueKey)
	if err != nil {
		return err
	}
	deadline := s.clock.Now().Add(s.issueSettleBudget)
	var failures []error
	for room := s.nextOwingRoom(ctx, issueKey, rooms, ""); room != ""; room = s.nextOwingRoom(ctx, issueKey, rooms, room) {
		var err error
		for attempt := 1; attempt <= issueSettleAttempts && (attempt == 1 || s.clock.Now().Before(deadline)); attempt++ {
			if attempt > 1 && (ctx.Err() != nil || s.stopping.Load()) {
				break
			}
			if err = s.settleOwedNow(ctx, room, deadline); err == nil || attempt == issueSettleAttempts || errors.Is(err, store.ErrFenceRefused) {
				break
			}
			_ = s.clock.Sleep(ctx, min(issueSettleRetryPause, deadline.Sub(s.clock.Now())))
		}
		if err != nil {
			s.log().Warn("dispatch: settle a document of an issue", "issue", issueKey, "room", room, "error", LoggedError(err))
			failures = append(failures, fmt.Errorf("settle document %s: %w", room, err))
		}
		if errors.Is(err, store.ErrFenceRefused) {
			break
		}
	}
	return errors.Join(failures...)
}

func (s *Service) nextOwingRoom(ctx context.Context, issueKey string, rooms []string, last string) string {
	owing, err := listDocuments(ctx, s.store.Pool, owingIssueRooms, issueKey, s.appendingRooms(rooms))
	if err != nil {
		s.log().Warn("dispatch: find the next document of an issue that owes work", "issue", issueKey, "after", last, "error", LoggedError(err))
		owing = rooms
	}
	if next := slices.IndexFunc(owing, func(room string) bool { return room > last && slices.Contains(rooms, room) }); next >= 0 {
		return owing[next]
	}
	return ""
}

func (s *Service) appendingRooms(rooms []string) []string {
	return slices.DeleteFunc(slices.Clone(rooms), func(room string) bool { return !s.hasDurableAppend(room) })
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
