package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var errSettleJoined = errors.New("docs: an issue's documents settle outside every transaction")

var errStillOwesSettlement = errors.New("the document still owes a settlement")

const (
	liveIssueDocuments = `from artifacts a where a.issue_key = $1 and a.kind = 'doc' and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)`
	notRetired         = ` and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)`
	owesSettlement     = `exists (select from doc_settlements_pending p where p.artifact_id = a.id)`
	namedOrOwing       = ` and (a.id = any($2::uuid[]) or ` + owesSettlement + `)`

	issueDocumentIDs    = `select a.id::text ` + liveIssueDocuments + notRetired + ` order by a.id`
	issueDocumentRooms  = `select a.id::text ` + liveIssueDocuments + ` order by a.id`
	owingIssueDocuments = `select a.id::text ` + liveIssueDocuments + notRetired + namedOrOwing + ` order by a.id`
	owingIssueRooms     = `select a.id::text ` + liveIssueDocuments + namedOrOwing + ` order by a.id`
)

// ClaimIssueDocuments claims each document that a close or a reopening of one of the issues can change, in
// the opening of the write (store.ClaimDocument).
func ClaimIssueDocuments(ctx context.Context, tx pgx.Tx, issueKeys ...string) error {
	claims := make([]store.OwnerDocuments, len(issueKeys))
	for index, issueKey := range issueKeys {
		documents, err := listDocuments(ctx, tx, issueDocumentIDs, issueKey)
		if err != nil {
			return err
		}
		claims[index] = store.OwnerDocuments{Owner: store.IssueOwner(issueKey), Documents: documents}
	}
	return store.ClaimDocumentsOf(tx, claims...)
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
	ledger := queueFor(ctx, tx)
	if ledger != nil {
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
	if err := markSettlementPending(ctx, tx, documents, nil, false, true, nil, false); err != nil {
		return err
	}
	if ledger != nil {
		ledger.owedSettlements = append(ledger.owedSettlements, documents...)
	}
	return nil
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
	return s.carryToSavedVersion(ctx, tx, latest.artifactID, latest.version, latest.stored)
}

func (s *Service) carryToSavedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version model.Version, stored versions.Stored) error {
	newest, err := NewestReview(ctx, tx, artifactID)
	if err != nil || newest == nil || newest.State != "approved" || newest.Version >= version.Number {
		return err
	}
	if err := stored.Admit(); err != nil {
		return skipUnreadableVersion(s.logger, artifactID, version.Number, err)
	}
	return s.carryStandingApproval(ctx, tx, artifactID, version, renderedTree{markdown: stored.Text}, *newest, eventSink(ctx))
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

// SettleDocument runs the settlement that the document owes now, one time, before a write takes
// text out of it. What it still owes afterwards, because of a failure or an edit made meanwhile,
// waits for the document's timer. A failure is an error, and so is a stop at the time limit.
func (s *Service) SettleDocument(ctx context.Context, artifactID string) error {
	if ledgerFrom(ctx).inTransaction() {
		return errSettleJoined
	}
	err := s.settleOwedNow(ctx, artifactID, s.clock.Now().Add(s.issueSettleBudget))
	if err == nil {
		return nil
	}
	s.scheduleSettle(artifactID)
	if errors.Is(err, errStillOwesSettlement) {
		return nil
	}
	return err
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
	outcome := s.settleRoomWithin(withSettlementNow(ctx), room, generation, false)
	if outcome.next == settleStopped {
		s.followUpSettlement(room, outcome)
	}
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
		return errStillOwesSettlement
	}
	return nil
}
