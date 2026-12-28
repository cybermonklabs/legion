package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	reads, err := readAskRows(ctx, tx, artifactID, &owner, !twoBuilds)
	if err != nil {
		return nil, err
	}
	var writes *issueAskStateWrites
	err = readingAskSources(ctx, tx, func() error {
		return s.applyLiveWriting(ctx, artifactID, actor, func(txn *crdt.Transaction, current pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
			if current.Node() == nil {
				s.log().Warn("dispatch: leave the ask blocks of a document outside Proof schema as they are", "artifact", artifactID)
				return pmdoc.ValidDocument{}, nil
			}
			var err error
			writes, err = issueAskStateWritesOf(current.SchemaContext(), artifactID, current.Node(), reads, given, markUnindexed, twoBuilds)
			if err != nil || writes.empty() {
				return current, err
			}
			left, err := rewriteInTransaction(joinedLiveWrite(ctx, artifactID), txn, writes.schema, writes.apply)
			if err != nil {
				return pmdoc.ValidDocument{}, err
			}
			return writtenDocumentSchema(current.SchemaContext(), left)
		})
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

const reopenOwedAskDocuments = `
	select a.id::text from artifacts a
	where a.issue_key = $1 and a.kind = 'doc'
		and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		and (exists (select from doc_ask_block_authors b where b.artifact_id = a.id)
			or a.id = any($6::uuid[])
			or exists (
				select from asks k
				where k.block_artifact_id = a.id and k.block_id is not null
					and (k.state = 'open' or k.id = any($5::uuid[])))
			or exists (
				select from asks k
				where k.block_artifact_id = a.id and k.block_id is not null and k.state = 'resolved'
					and k.resolution->>'kind' = 'retracted'
					and ((k.resolution->'actor'->>'kind' = $2 and k.resolution->'actor'->>'id' = $3)
						or starts_with(k.resolution->>'reason', $4))))
	order by a.id`

func (s *Service) MarkReopenOwedAskDocuments(ctx context.Context, issueKey string) error {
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
	rows, err := tx.Query(ctx, reopenOwedAskDocuments, issueKey, SettlementActor.Kind, SettlementActor.ID, SettlementRetractionReason,
		restoredAsksOf(ctx, tx), authored)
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
	schema := operationSchema(ctx)
	for _, version := range versions {
		if err := s.followVersion(withSchemaContext(ctx, schema), tx, version, schema); err != nil {
			return fmt.Errorf("follow the latest version of document %s: %w", version.artifactID, err)
		}
	}
	return writeExec(ctx, tx, "delete the closed edit sources of the issue's settled documents", dropSettledClosedEditSources, issueKey)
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

func (s *Service) followVersion(ctx context.Context, tx pgx.Tx, latest ClosedIssueVersion, schema pmdoc.SchemaContext) error {
	if err := moveApprovalAsk(ctx, tx, s.events, latest.artifactID, latest.version, renderedTree{markdown: latest.stored.Text, declared: latest.stored.SchemaVersion, schema: schema}, nil, latest.mover, nil, true, s.origins); err != nil {
		return err
	}
	if err := refuseSecondCarry(ctx, tx, latest.artifactID); err != nil {
		return err
	}
	newest, err := NewestReview(ctx, tx, latest.artifactID)
	if err != nil || newest == nil || newest.State != "approved" || newest.Version >= latest.version.Number {
		return err
	}
	tree, err := storedTreeForSchema(schema, latest.stored)
	if err != nil {
		return skipUnreadableVersion(s.logger, latest.artifactID, latest.version.Number, err)
	}
	return s.carryStandingApproval(ctx, tx, latest.artifactID, latest.version.Number, renderedTree{tree: pmdoc.WholeDocument(tree), markdown: latest.stored.Text, schema: schema}, *newest, decisionStepCases{}, eventSink(ctx))
}

type issueAskStateWrites struct {
	artifactID string
	schema     pmdoc.SchemaContext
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
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return nil, err
	}
	reads := newAskReads(artifactID, &owner, !twoBuilds)
	var writes *issueAskStateWrites
	err = readingAskSources(ctx, tx, func() error {
		var err error
		writes, err = issueAskStateWritesOf(schema, artifactID, tree, reads, wanted, markUnindexed, twoBuilds)
		return err
	})
	return writes, err
}

func issueAskStateWritesOf(
	schema pmdoc.SchemaContext,
	artifactID string,
	tree *pmdoc.Node,
	reads *askReads,
	wanted func(row model.Ask) (model.Ask, bool),
	markUnindexed, twoBuilds bool,
) (*issueAskStateWrites, error) {
	found := &issueAskStateWrites{artifactID: artifactID, schema: schema}
	blocks, repeats := readableAskBlocks(schema, tree)
	// kept for one release: roll-window-attributes
	if markUnindexed && twoBuilds {
		found.repeats = repeats
	}
	if len(blocks) == 0 {
		return found, nil
	}
	read, err := reads.blockAsks(blocks)
	if err != nil {
		return nil, err
	}
	rows, sources := read.rows, read.sources
	// kept for one release: stored-ask-state
	kept := reads.shown(twoBuilds)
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
				found.writes.repairs = append(found.writes.repairs, askRepair(block.id, askReadableWrite(schema, twoBuilds, shown(ask, row), "")))
			}
			continue
		}
		if source, copied := sources[block.id]; copied {
			if ask, write := wanted(source.ask); write {
				copyWrite := askReadableWrite(schema, twoBuilds, shown(ask, source.ask), source.document)
				// kept for one release: roll-window-attributes
				if twoBuilds && ask.State == "answered" {
					copyWrite = answeredCopyWrite(schema, ask, source.document)
				}
				found.writes.repairs = append(found.writes.repairs, askRepair(block.id, copyWrite))
			}
			continue
		}
		if markUnindexed {
			ref := BlockRef{ArtifactID: artifactID, BlockID: block.id}
			resolve := unindexedAskResolution(schema, twoBuilds)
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

type askReads struct {
	artifactID string
	owner      *artifactOwner
	answers    bool
	read       bool
	rows       map[string]model.Ask
	sources    map[string]copiedSource
	sought     map[string]struct{}
	nodes      map[string]askNodeAnswer
}

func newAskReads(artifactID string, owner *artifactOwner, answers bool) *askReads {
	return &askReads{artifactID: artifactID, owner: owner, answers: answers}
}

func readAskRows(ctx context.Context, tx pgx.Tx, artifactID string, owner *artifactOwner, answers bool) (*askReads, error) {
	reads := newAskReads(artifactID, owner, answers)
	if err := reads.readRows(ctx, tx); err != nil {
		return nil, err
	}
	return reads, nil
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

func (r *askReads) withAsk(schema pmdoc.SchemaContext, tree *pmdoc.Node) (map[string]bool, error) {
	blocks, _ := readableAskBlocks(schema, tree)
	read, err := r.blockAsks(blocks)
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
func (r *askReads) shown(twoBuilds bool) func(model.Ask) model.Ask {
	// kept for one release: roll-window-attributes
	if twoBuilds {
		return func(ask model.Ask) model.Ask { return ask }
	}
	return func(ask model.Ask) model.Ask { return keptFromItsNode(ask, r.nodes) }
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
	var asks []string
	for id, source := range sources {
		r.sources[id] = source
		if _, held := r.nodes[source.ask.ID]; !held {
			asks = append(asks, source.ask.ID)
		}
	}
	if !r.answers || len(asks) == 0 {
		return nil
	}
	nodes, err := askNodeAnswers(ctx, tx, asks)
	if err != nil {
		return err
	}
	if r.nodes == nil {
		r.nodes = make(map[string]askNodeAnswer, len(nodes))
	}
	maps.Copy(r.nodes, nodes)
	return nil
}

func (w *issueAskStateWrites) empty() bool {
	// kept for one release: roll-window-attributes
	if len(w.repeats) > 0 {
		return false
	}
	return len(w.writes.repairs) == 0
}

func (w *issueAskStateWrites) apply(live *pmdoc.Node) bool {
	repaired := w.writes.repairLive(w.schema, live)
	// kept for one release: roll-window-attributes
	repeated := markRepeatedAskBlocks(w.schema, live, w.artifactID, w.repeats)
	// kept for one release: roll-window-attributes
	w.marked = append(w.marked, repeated...)
	return repaired || len(repeated) > 0
}

func closedIssueAskState(row model.Ask) (model.Ask, bool) {
	return row, row.State == "resolved" || row.State == "answered"
}

// kept for one release: roll-window-attributes
func answeredCopyWrite(schema pmdoc.SchemaContext, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	whole := askReadableWith(rollWindowAskAttributes(schema, true, ask, copied))
	withheld := askReadableWriteWithheld(schema, ask, copied)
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

func unindexedAskResolution(schema pmdoc.SchemaContext, twoBuilds bool) func(*pmdoc.Node) bool {
	// kept for one release: roll-window-attributes
	if twoBuilds {
		return resolveUnindexedAskBlock
	}
	return withoutStoredAskAttributes(schema)
}

func readableAskBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node) ([]askBlock, []repeatedAskBlock) {
	var blocks []askBlock
	// kept for one release: roll-window-attributes
	var repeats []repeatedAskBlock
	seen := map[string]struct{}{}
	index := -1
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !schema.TypeWaitsOnPerson(node.Type) {
			return true
		}
		index++
		id := node.ID()
		if _, repeated := seen[id]; repeated {
			// kept for one release: roll-window-attributes
			if state, _ := pmdoc.AskOf(node).State(); id != "" && state != pmdoc.AskStateResolved {
				if _, err := parseAskBlockForSchema(schema, node); err == nil {
					repeats = append(repeats, repeatedAskBlock{index: index, id: id})
				}
			}
			return true
		}
		seen[id] = struct{}{}
		if block, err := parseAskBlockForSchema(schema, node); err == nil {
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
func markRepeatedAskBlocks(schema pmdoc.SchemaContext, live *pmdoc.Node, artifactID string, repeats []repeatedAskBlock) []BlockRef {
	if len(repeats) == 0 {
		return nil
	}
	var marked []BlockRef
	next, index := 0, -1
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if !schema.TypeWaitsOnPerson(node.Type) {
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

func (s *Service) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	if ledgerFrom(ctx).inTransaction() {
		return errSettleJoined
	}
	rooms, err := s.documentRooms(ctx, "the issue's documents", issueDocumentRooms, issueKey)
	if err != nil {
		return err
	}
	deadline := s.clock.Now().Add(issueSettleBudget)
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
