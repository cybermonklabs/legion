package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type askBlock struct {
	node     *pmdoc.Node
	id       string
	question string
	options  []model.AskOption
	multiple bool
	urgency  string
}

type settlementReconciliation struct {
	wordings         []wordingRepair
	repairs          []blockRepair
	events           []settlementEvent
	retracted        []asks.Ask
	answeredGone     bool
	owedCopies       []string
	copied           []copiedBlock
	indexedAskBlocks []string
	invalid          map[string]string
	readable         []string
	copiedFrom       map[string]string
	opened           map[string]string
	openings         map[string]*asks.Event
	sources          askBlockSources
	askAuthors       map[string]model.Actor
}

type settlementEvent struct {
	event model.Event
	facts []*graphstore.Uncaused
	ask   *asks.Event
}

func (e *settlementEvent) causes(facts *graphstore.Uncaused) {
	if e.ask != nil {
		e.ask.Causes(facts)
		return
	}
	e.facts = append(e.facts, facts)
}

func (r *settlementReconciliation) writeOpenedAskTies(ctx context.Context, tx pgx.Tx, artifactID string, version int, tree *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	if len(r.opened) == 0 {
		return nil
	}
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return err
	}
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, offsets, tree, blockPointers(offsets, tree),
		typedSources(ctx, tx, artifactID, tree, &r.sources))
	if err != nil {
		return err
	}
	index, err := heldBlockIndex(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	ties, err := refs.PlanOpenedAskTies(ctx, tx, index, artifactID, version, time.Now().UTC(), facts, r.opened)
	if err != nil {
		return fmt.Errorf("write the ties of the ask blocks settlement opened: %w", err)
	}
	recordBlockIndex(ctx, tx, artifactID, ties.Held())
	if err := write(ctx, tx, ties.Queue); err != nil {
		return fmt.Errorf("write the ties of the ask blocks settlement opened: %w", err)
	}
	stated := make(map[string]*graphstore.Uncaused, len(r.opened))
	for _, tie := range ties.Stated().Tuples {
		if stated[tie.FromID] == nil {
			stated[tie.FromID] = new(graphstore.Uncaused)
		}
		stated[tie.FromID].Tuples = append(stated[tie.FromID].Tuples, tie)
	}
	for _, ask := range slices.Sorted(maps.Keys(stated)) {
		opening, found := r.openings[ask]
		if !found {
			return fmt.Errorf("settlement opened ask %s and appended no ask.opened for it", ask)
		}
		opening.Causes(stated[ask])
	}
	moved := ties.Moved()
	var all []refs.Target
	for _, targets := range moved {
		all = append(all, targets...)
	}
	if len(all) == 0 {
		return nil
	}
	counted, err := refs.CountedChanges(ctx, tx, all)
	if err != nil {
		return fmt.Errorf("count the targets the ties of the ask blocks settlement opened moved: %w", err)
	}
	for block, targets := range moved {
		own := model.ReferenceChanges{TruncatedKinds: counted.TruncatedKinds}
		for _, changed := range counted.Targets {
			if slices.Contains(targets, refs.Target{Kind: changed.Kind, ID: changed.ID}) {
				own.Targets = append(own.Targets, changed)
			}
		}
		opening := r.openings[r.opened[block]]
		payload, err := model.AskOpened.Payload(opening.Event)
		if err != nil {
			return err
		}
		named := model.ReferenceChanges{Targets: payload.ReferencesChanged, TruncatedKinds: payload.ReferencesChangedTruncatedKinds}
		payload.ReferenceChangesPayload = model.NewReferenceChangesPayload(refs.MergeChanges(named, own))
		opening.Event.Payload = payload
	}
	return nil
}

func (r *settlementReconciliation) claimCopies(ctx context.Context, tx pgx.Tx, artifactID string, who model.Actor, at time.Time) (func(b *store.WriteBatch, cause int64) error, error) {
	standing, err := refs.DocumentCopiedFrom(ctx, tx, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the copies the blocks of %s hold: %w", artifactID, err)
	}
	if len(r.copiedFrom) == 0 && len(standing) == 0 {
		return nil, nil
	}
	var index refs.BlockIndex
	if len(r.copiedFrom) > 0 {
		if index, err = heldBlockIndex(ctx, tx, artifactID); err != nil {
			return nil, fmt.Errorf("read the nodes of the ask blocks of %s: %w", artifactID, err)
		}
	}
	blocks := make([]string, 0, len(r.copiedFrom)+len(standing))
	for blockID := range r.copiedFrom {
		blocks = append(blocks, blockID)
	}
	for blockID := range standing {
		if _, asked := r.copiedFrom[blockID]; !asked {
			blocks = append(blocks, blockID)
		}
	}
	slices.Sort(blocks)
	var claims []graphstore.Claim
	for _, blockID := range blocks {
		node := standing[blockID].Node
		source, asked := r.copiedFrom[blockID]
		if asked {
			held, named := index.NodeOf(blockID)
			if !named {
				continue
			}
			node = held
		}
		claims = append(claims, graphstore.Claim{
			FromKind: refs.BlockNodeKind, FromID: node, Kind: graphstore.LinkCopiedFrom,
			ToKind: graphstore.KindAsk, ToID: source,
			At: at, Who: who,
		})
	}
	if len(claims) == 0 {
		return nil, nil
	}
	return func(b *store.WriteBatch, cause int64) error {
		for index := range claims {
			claims[index].SourceEvent = cause
		}
		arms, params, err := graphstore.WriteArms(1, nil, nil, claims)
		if err != nil {
			return err
		}
		b.Queue(fmt.Sprintf("state the copies of %s", artifactID), "with "+arms+"\nselect 1", params...)
		return nil
	}, nil
}

func (r *settlementReconciliation) planRemovalRetractions(ctx context.Context, tx pgx.Tx, who model.Actor, at time.Time) (func(b *store.WriteBatch, cause int64) error, error) {
	var tuples []graphstore.Tuple
	if len(r.readable) > 0 {
		removals, err := tx.Query(ctx, `
			select held.from_id, held.to_id from (
				`+graphstore.CurrentTupleRead(`t.from_id, t.to_id`, `t.from_id, t.to_id, t.asserted`,
			`t.from_kind = $2 and t.from_id = any($1::text[]) and t.kind = $3 and t.to_kind = $4`)+`
			) held where held.asserted
			order by held.from_id, held.to_id
		`, r.readable, graphstore.KindAsk, graphstore.TupleRemovedBy, graphstore.KindPerson)
		if err != nil {
			return nil, fmt.Errorf("read the removals the ask nodes hold: %w", err)
		}
		for removals.Next() {
			var ask, person string
			if err := removals.Scan(&ask, &person); err != nil {
				removals.Close()
				return nil, fmt.Errorf("read a removal an ask node holds: %w", err)
			}
			tuples = append(tuples, graphstore.Tuple{
				FromKind: graphstore.KindAsk, FromID: ask, Kind: graphstore.LinkRemovedBy,
				ToKind: graphstore.KindPerson, ToID: person, At: at, Who: who,
			})
		}
		removals.Close()
		if err := removals.Err(); err != nil {
			return nil, fmt.Errorf("read the removals the ask nodes hold: %w", err)
		}
	}
	if len(tuples) == 0 {
		return nil, nil
	}
	return func(b *store.WriteBatch, cause int64) error {
		for index := range tuples {
			tuples[index].SourceEvent = cause
		}
		graphstore.QueueWrite(b, nil, tuples)
		return nil
	}, nil
}

type blockRepair struct {
	blockID   string
	blockType string
	waiting   bool
	words     *pmdoc.Node
	set       func(*pmdoc.Node) bool
}

func askRepair(blockID string, set func(*pmdoc.Node) bool) blockRepair {
	return blockRepair{blockID: blockID, waiting: true, set: set}
}

type copiedBlock struct {
	blockID string
	source  copiedSource
}

func (r *settlementReconciliation) logWritten(s *Service, artifactID string) {
	for _, wording := range r.wordings {
		s.log().Info("dispatch: wrote a decided ask's wording back into its block",
			"ask", wording.ask.ID, "artifact", artifactID, "block", wording.blockID, "state", wording.ask.State)
	}
	r.logCopiedBlocks(s.logger, artifactID)
}

func (r *settlementReconciliation) logCopiedBlocks(logger *slog.Logger, artifactID string) {
	for _, block := range r.copied {
		logTo(logger).Info("dispatch: settled an ask block as a copy of another document's ask",
			"artifact", artifactID, "block", block.blockID, "source_ask", block.source.ask.ID,
			"source_state", block.source.ask.State)
	}
}

func (r *settlementReconciliation) repair(node *pmdoc.Node, blockID string, set func(*pmdoc.Node) bool) bool {
	if !set(node) {
		return false
	}
	r.repairs = append(r.repairs, blockRepair{blockID: blockID, blockType: node.Type, set: set})
	return true
}

func (r *settlementReconciliation) repairJudgedWords(node *pmdoc.Node, blockID string, set func(*pmdoc.Node) bool) bool {
	words := node.Clone()
	if !r.repair(node, blockID, set) {
		return false
	}
	r.repairs[len(r.repairs)-1].words = words
	return true
}

func (r *settlementReconciliation) repairAsk(node *pmdoc.Node, blockID string, set func(*pmdoc.Node) bool, event *model.Event) bool {
	if !r.repair(node, blockID, set) {
		return false
	}
	if event != nil {
		r.events = append(r.events, settlementEvent{event: *event})
	}
	return true
}

func (r *settlementReconciliation) changedTree() bool {
	return len(r.wordings) > 0 || len(r.repairs) > 0
}

func (r *settlementReconciliation) writeLive(live *pmdoc.Node) (bool, error) {
	for _, wording := range r.wordings {
		if written, err := wording.writeUnder(live, live); err != nil {
			return false, err
		} else if !written {
			return false, errPlanOvertaken
		}
	}
	holders := r.repairHolders(live)
	for _, repair := range r.repairs {
		if repair.words != nil && !sameWordsButBranches(repair.words, holders[repair.blockID]) {
			return false, errPlanOvertaken
		}
	}
	return r.repairHeld(holders) || len(r.wordings) > 0, nil
}

func (r *settlementReconciliation) repairLive(live *pmdoc.Node) bool {
	return r.repairHeld(r.repairHolders(live))
}

func (r *settlementReconciliation) repairHolders(live *pmdoc.Node) map[string]*pmdoc.Node {
	holders := make(map[string]*pmdoc.Node, len(r.repairs))
	for _, repair := range r.repairs {
		holders[repair.blockID] = nil
	}
	unfound := len(holders)
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		id := node.ID()
		if holder, wanted := holders[id]; id != "" && wanted && holder == nil {
			holders[id] = node
			unfound--
		}
		return unfound > 0
	})
	return holders
}

func (r *settlementReconciliation) repairHeld(holders map[string]*pmdoc.Node) bool {
	changed := false
	for _, repair := range r.repairs {
		holder := holders[repair.blockID]
		if holder == nil {
			continue
		}
		matches := holder.Type == repair.blockType
		if repair.waiting {
			matches = pmdoc.TypeWaitsOnPerson(holder.Type)
		}
		if matches && repair.set(holder) {
			changed = true
		}
	}
	return changed
}

func sameWordsButBranches(judged, live *pmdoc.Node) bool {
	return live != nil && withoutBranches(judged).Equal(withoutBranches(live))
}

func sameWrittenWordsButBranches(before, after *pmdoc.Node) bool {
	beforeText, beforeErr := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{withoutBranches(before)}})
	afterText, afterErr := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{withoutBranches(after)}})
	return beforeErr == nil && afterErr == nil && beforeText == afterText
}

func withoutBranches(node *pmdoc.Node) *pmdoc.Node {
	copied := *node
	copied.Attrs.Block = maps.Clone(node.Attrs.Block)
	delete(copied.Attrs.Block, "branches")
	return &copied
}

func (r *settlementReconciliation) nameVersion(
	ctx context.Context,
	tx pgx.Tx,
	lock store.OwnerLock,
	version int,
	who model.Actor,
) error {
	for index, planned := range r.events {
		switch payload := planned.event.Payload.(type) {
		case model.BlockRepairedEventPayload:
			payload.Version = version
			r.events[index].event.Payload = payload
		case model.BlockInvalidEventPayload:
			payload.Version = version
			r.events[index].event.Payload = payload
		}
	}
	for _, ask := range r.retracted {
		_, removed, err := asks.Settle(ctx, unsentAsks(ctx, tx), lock, ask.ID, asks.NowRemoved(
			asks.Resolution("retracted", fmt.Sprintf("%s %d", asks.SettlementRetractionReason, version), who, time.Now()),
		))
		if err != nil {
			return fmt.Errorf("retract deleted ask block: %w", err)
		}
		r.events = append(r.events, settlementEvent{ask: removed})
	}
	return nil
}

type ErrInvalidAskBlock struct {
	Reason error
}

func (e *ErrInvalidAskBlock) Error() string { return e.Reason.Error() }

func (e *ErrInvalidAskBlock) Unwrap() error { return e.Reason }

var SettlementActor = model.Actor{Kind: "system", ID: "document-settlement"}

func settlementRetracted(ask asks.Ask) bool {
	return ask.State == "resolved" && ask.Resolution != nil && settlementRetraction(*ask.Resolution)
}

func settlementRetraction(resolution model.AskResolution) bool {
	return resolution.Kind == "retracted" &&
		(resolution.Actor.SameAs(SettlementActor) || strings.HasPrefix(resolution.Reason, asks.SettlementRetractionReason))
}

func closeWithdrawn(ask asks.Ask) bool {
	return ask.State == "resolved" && ask.Resolution != nil && ask.Resolution.Kind == model.AskResolutionWithdrawn
}

func deleteWithdrawn(ask asks.Ask) bool {
	return ask.State == "resolved" && ask.Resolution != nil && ask.Resolution.Kind == model.AskResolutionDocumentDeleted
}

func (s *Service) reconcileAskBlocks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	tree *pmdoc.Node,
	latest latestVersionRow,
	credit settlementVersionCredit,
	issueClosed bool,
) (settlementReconciliation, error) {
	return s.reconcileAskBlocksWith(ctx, tx, artifactID, owner, tree, latest, credit, issueClosed, copiedAskSources, owedCopiesOf)
}

func (s *Service) reconcileIssueCloseBlocks(ctx context.Context, tx pgx.Tx, artifactID string, owner artifactOwner, tree *pmdoc.Node, latest latestVersionRow, credit settlementVersionCredit) (settlementReconciliation, error) {
	if owner.IssueKey == nil {
		return settlementReconciliation{}, fmt.Errorf("prepare close blocks of %s: the document has no issue owner", artifactID)
	}
	return s.reconcileAskBlocksWith(ctx, tx, artifactID, owner, tree, latest, credit, false, readCopiedAskSources, oweIssueCopies)
}

type oweCopySources func(context.Context, pgx.Tx, ...documentAsks) ([]string, error)

func (s *Service) reconcileAskBlocksWith(ctx context.Context, tx pgx.Tx, artifactID string, owner artifactOwner, tree *pmdoc.Node, latest latestVersionRow, credit settlementVersionCredit, issueClosed bool, readCopies copySourcesRead, oweCopies oweCopySources) (settlementReconciliation, error) {
	unsent := unsentAsks(ctx, tx)
	rows, err := asks.OfBlocks(ctx, unsent, owner.lock, artifactID)
	if err != nil {
		return settlementReconciliation{}, err
	}
	wordings, err := s.putDecidedWordingsBack(ctx, tx, artifactID, tree, rows, latest, credit, issueClosed)
	if err != nil {
		return settlementReconciliation{}, err
	}
	blocks, invalidBlocks, err := collectAskBlocksForSettlement(tree)
	if err != nil {
		return settlementReconciliation{}, err
	}
	readable := blocks[:0]
	for _, block := range blocks {
		if err := readAskBlockStrictly(block.node); err != nil {
			invalidBlocks = append(invalidBlocks, invalidAskBlock{node: block.node, id: block.id, reason: err})
			continue
		}
		readable = append(readable, block)
	}
	blocks = readable
	read, err := blockAsksOf(ctx, tx, artifactID, rows, &owner, blocks, readCopies)
	if err != nil {
		return settlementReconciliation{}, err
	}
	sources := read.sources
	credit.askSources.recorded, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
	if err != nil {
		return settlementReconciliation{}, err
	}
	gone := goneAsks(rows, blocks, invalidBlocks)
	retracted := retractedAsks(gone, issueClosed)
	owed := documentAsks{artifactID: artifactID, owner: owner, asks: retracted}
	if owed.locksProjectCopies() {
		if err := lockProjectCopies(ctx, tx, owner); err != nil {
			return settlementReconciliation{}, err
		}
	}
	blocks, invalidBlocks, err = flagReadingsWithoutAnswers(ctx, tx, blocks, invalidBlocks, rows, sources)
	if err != nil {
		return settlementReconciliation{}, err
	}

	opensAsks := !issueClosed && !owner.Retired && slices.ContainsFunc(blocks, func(block askBlock) bool {
		_, stored := rows[block.id]
		_, copied := sources[block.id]
		return !stored && !copied
	})
	var unasked error
	if opensAsks {
		if unasked, err = reasonToAskNobody(ctx, tx, owner, artifactID); err != nil {
			return settlementReconciliation{}, err
		}
	}

	actor := credit.writer()
	// kept for one release: stored-ask-state
	shown, err := shownAsks(ctx, tx, read)
	if err != nil {
		return settlementReconciliation{}, err
	}
	reconciled := settlementReconciliation{wordings: wordings, sources: credit.askSources, askAuthors: map[string]model.Actor{}}
	for _, invalid := range invalidBlocks {
		reason := invalid.reason.Error()
		ask, indexed := rows[invalid.id]
		if indexed {
			if reconciled.invalid == nil {
				reconciled.invalid = map[string]string{}
			}
			reconciled.invalid[ask.ID] = reason
		}
		reconciled.markInvalid(invalid, owner, artifactID, actor)
		unread := withoutStoredAskAttributes
		// kept for one release: stored-ask-state
		switch source, copied := sources[invalid.id]; {
		case indexed:
			unread = keptAskState(shown(ask), "")
		case copied:
			unread = keptAskState(shown(source.ask), source.document)
		}
		reconciled.repair(invalid.node, invalid.id, unread)
	}
	reconciled.copiedFrom = make(map[string]string, len(blocks)+len(invalidBlocks))
	for _, invalid := range invalidBlocks {
		reconciled.copiedFrom[invalid.id] = ""
		if source, copied := sources[invalid.id]; copied {
			reconciled.copiedFrom[invalid.id] = source.ask.ID
		}
	}
	for _, block := range blocks {
		reconciled.copiedFrom[block.id] = ""
		if source, copied := sources[block.id]; copied {
			reconciled.copiedFrom[block.id] = source.ask.ID
		}
	}
	for _, block := range blocks {
		ask, exists := rows[block.id]
		if !exists {
			if source, copied := sources[block.id]; copied {
				if reconciled.repairAsk(block.node, block.id, askReadableWrite(shown(source.ask), source.document), nil) {
					reconciled.copied = append(reconciled.copied, copiedBlock{blockID: block.id, source: source})
				}
				continue
			}
		}
		if !exists {
			blockActor, known := credit.askSources.author(block.id, actor)
			if !known {
				continue
			}
			if blockActor.SameAs(SettlementActor) {
				blockActor = credit.settlementActor()
			}
			if author, stored := credit.askSources.recorded[block.id]; !stored || !author.SameAs(blockActor) {
				reconciled.askAuthors[block.id] = blockActor
			}
			if issueClosed || owner.Retired {
				reconciled.repair(block.node, block.id, unindexedAskWrite)
				continue
			}
			if unasked != nil {
				reconciled.markInvalid(invalidAskBlock{node: block.node, id: block.id, reason: fmt.Errorf("ask block %q %w", block.id, unasked)}, owner, artifactID, actor)
				reconciled.repair(block.node, block.id, withoutStoredAskAttributes)
				continue
			}
			opened := asks.New{
				IssueKey: owner.IssueKey, Author: blockActor, Kind: "question",
				Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency,
				Block:   &asks.Block{ID: block.id, Document: model.AskBlockArtifact{ID: artifactID, Slug: owner.Slug, Primary: owner.Primary}},
				Project: owner.Project,
			}
			if owner.IssueKey == nil {
				opened.ArtifactID = &artifactID
			}
			ask, opening, err := asks.Open(ctx, unsent, owner.lock, opened)
			if err != nil {
				return settlementReconciliation{}, fmt.Errorf("open the ask of block %s: %w", block.id, err)
			}
			reconciled.indexedAskBlocks = append(reconciled.indexedAskBlocks, block.id)
			if reconciled.opened == nil {
				reconciled.opened, reconciled.openings = map[string]string{}, map[string]*asks.Event{}
			}
			reconciled.opened[block.id], reconciled.openings[ask.ID] = ask.ID, opening
			reconciled.events = append(reconciled.events, settlementEvent{ask: opening})
			reconciled.repairAsk(block.node, block.id, askReadableWrite(ask, ""), nil)
			continue
		}
		reconciled.indexedAskBlocks = append(reconciled.indexedAskBlocks, block.id)
		reconciled.readable = append(reconciled.readable, ask.ID)

		stated := false
		if settlementRetracted(ask) && !issueClosed {
			var restored *asks.Event
			if ask, restored, err = asks.Settle(ctx, unsent, owner.lock, ask.ID, asks.NowRestored(actor, time.Now().UTC())); err != nil {
				return settlementReconciliation{}, fmt.Errorf("restore the ask of block %s: %w", block.id, err)
			}
			stated = true
			reconciled.events = append(reconciled.events, settlementEvent{ask: restored})
		}

		if block.asks(ask.Previous()) {
			credit.state.wordingSearched.Delete(ask.ID)
		} else if !issueClosed && ask.State == "open" {
			var edited *asks.Event
			if ask, edited, err = asks.Reword(ctx, unsent, owner.lock, ask.ID, asks.Wording{
				Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency, Settled: true,
			}, actor); err != nil {
				return settlementReconciliation{}, fmt.Errorf("reword the ask of block %s: %w", block.id, err)
			}
			reconciled.events = append(reconciled.events, settlementEvent{ask: edited})
		}
		repaired := documentOwnerEvent(model.BlockRepaired, owner, artifactID, actor, model.BlockRepairedEventPayload{BlockID: block.id, DisturbedBy: actor})
		kept := ask
		// kept for one release: stored-ask-state
		if !stated {
			kept = shown(ask)
		}
		if slices.ContainsFunc(wordings, func(wording wordingRepair) bool { return wording.blockID == block.id }) {
			reconciled.events = append(reconciled.events, settlementEvent{event: repaired})
			reconciled.repairAsk(block.node, block.id, askReadableWrite(kept, ""), nil)
		} else {
			reconciled.repairAsk(block.node, block.id, askReadableWrite(kept, ""), &repaired)
		}
	}
	if issueClosed || owner.Retired || unasked != nil {
		if err := recordChosenAskAuthors(ctx, tx, artifactID, reconciled.askAuthors); err != nil {
			return settlementReconciliation{}, err
		}
	}

	reconciled.answeredGone = slices.ContainsFunc(gone, func(ask asks.Ask) bool { return ask.State == "answered" })
	reconciled.retracted = retracted
	reconciled.owedCopies, err = oweCopies(ctx, tx, owed)
	if err != nil {
		return settlementReconciliation{}, err
	}
	if len(credit.askSources.recorded) > 0 {
		if err := deleteSettledAskAuthors(ctx, tx, artifactID, reconciled.indexedAskBlocks, askBlockIDs(tree)); err != nil {
			return settlementReconciliation{}, err
		}
	}
	return reconciled, nil
}

func (r *settlementReconciliation) markInvalid(invalid invalidAskBlock, owner artifactOwner, artifactID string, actor model.Actor) {
	reason := invalid.reason.Error()
	if r.repair(invalid.node, invalid.id, askInvalidAttribute(reason)) {
		r.events = append(r.events, settlementEvent{event: documentOwnerEvent(model.BlockInvalid, owner, artifactID, actor, model.BlockInvalidEventPayload{
			BlockID:     invalid.id,
			Reason:      reason,
			DisturbedBy: actor,
		})})
	}
}

func reasonToAskNobody(ctx context.Context, tx pgx.Tx, owner artifactOwner, artifactID string) (reason, err error) {
	var everyoneReads bool
	if err := tx.QueryRow(ctx, `select `+asks.EveryoneReadsSQL).Scan(&everyoneReads); err != nil {
		return nil, fmt.Errorf("read whether everyone reads every project: %w", err)
	}
	if everyoneReads {
		return nil, nil
	}
	asked, who := asks.Ask{IssueKey: owner.IssueKey}, "assign the issue to somebody who can"
	if owner.IssueKey == nil {
		asked.ArtifactID, who = &artifactID, "make somebody who can the project's default assignee"
	}
	if err := asks.RefuseUnread(ctx, tx, asked); !errors.As(err, new(asks.Unread)) {
		return nil, err
	}
	return fmt.Errorf("asks nobody yet, because the person it would wait on can't read this project: %s, then edit this document again", who), nil
}

func goneAsks(rows map[string]asks.Ask, blocks []askBlock, invalid []invalidAskBlock) []asks.Ask {
	held := make(map[string]bool, len(blocks)+len(invalid))
	for _, block := range blocks {
		held[block.id] = true
	}
	for _, block := range invalid {
		held[block.id] = true
	}
	var gone []asks.Ask
	for id, ask := range rows {
		if !held[id] {
			gone = append(gone, ask)
		}
	}
	return gone
}

func retractedAsks(gone []asks.Ask, issueClosed bool) []asks.Ask {
	if issueClosed {
		return nil
	}
	var retracted []asks.Ask
	for _, ask := range gone {
		if ask.State == "open" {
			retracted = append(retracted, ask)
		}
	}
	return retracted
}

type invalidAskBlock struct {
	node   *pmdoc.Node
	id     string
	reason error
}

func validateEditedAskBlocks(before, after *pmdoc.Node) error {
	return refuseChangedAsks(before, after, readAskBlockStrictly, nodeToken)
}

func refuseChangedAsks(before, after *pmdoc.Node, check func(*pmdoc.Node) error, fingerprint func(*pmdoc.Node) (string, error)) error {
	var held map[string]string
	var refusal, walkErr error
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		if refusal != nil || walkErr != nil {
			return false
		}
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		reason := check(node)
		if reason == nil {
			return true
		}
		if held == nil {
			if held, walkErr = askFingerprints(before, fingerprint); walkErr != nil {
				return false
			}
		}
		value, err := fingerprint(node)
		if err != nil {
			walkErr = err
			return false
		}
		if held[node.ID()] == value {
			return true
		}
		refusal = reason
		return false
	})
	if walkErr != nil {
		return walkErr
	}
	return refusal
}

func askFingerprints(tree *pmdoc.Node, fingerprint func(*pmdoc.Node) (string, error)) (map[string]string, error) {
	held := make(map[string]string)
	var err error
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if err != nil {
			return false
		}
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		held[node.ID()], err = fingerprint(node)
		return true
	})
	return held, err
}

func addedAskBlockIDs(before, after *pmdoc.Node) (added, anew map[string]struct{}) {
	type identity struct{ id, nodeType string }
	held, readable := map[identity]struct{}{}, map[string]struct{}{}
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		waits := pmdoc.TypeWaitsOnPerson(node.Type)
		if waits || node.Type == "decision" || node.Type == "reading" {
			held[identity{node.ID(), node.Type}] = struct{}{}
		}
		if waits {
			if _, err := parseAskBlock(node); err == nil {
				readable[node.ID()] = struct{}{}
			}
		}
		return true
	})
	added, anew = map[string]struct{}{}, map[string]struct{}{}
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		id := node.ID()
		_, kept := held[identity{id, node.Type}]
		switch {
		case pmdoc.TypeWaitsOnPerson(node.Type):
			if _, read := readable[id]; read {
				return true
			}
			if _, err := parseAskBlock(node); err != nil {
				return true
			}
		case node.Type == "decision" || node.Type == "reading":
			if kept || id == "" {
				return true
			}
		default:
			return true
		}
		added[id] = struct{}{}
		if !kept && before != nil {
			anew[id] = struct{}{}
		}
		return true
	})
	return added, anew
}

func readableAskBlockIDs(tree *pmdoc.Node) map[string]struct{} {
	ids := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			if _, err := parseAskBlock(node); err == nil {
				ids[node.ID()] = struct{}{}
			}
		}
		return true
	})
	return ids
}

func addedAskBlocks(before, after *pmdoc.Node) []AddedAskBlock {
	held := readableAskBlockIDs(before)
	added := []AddedAskBlock{}
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		block, err := parseAskBlock(node)
		if err != nil {
			return true
		}
		if _, kept := held[block.id]; !kept {
			added = append(added, AddedAskBlock{ID: block.id, Question: block.question})
			held[block.id] = struct{}{}
		}
		return true
	})
	return added
}

func rewordedAskBlocks(before, after *pmdoc.Node) []askBlock {
	held := map[string]*model.AskEditPrevious{}
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			held[node.ID()] = nil
			if block, err := parseAskBlock(node); err == nil {
				held[block.id] = &model.AskEditPrevious{
					Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency,
				}
			}
		}
		return true
	})
	return slices.DeleteFunc(readableAskBlocks(after), func(block askBlock) bool {
		asked, stood := held[block.id]
		return !stood || asked != nil && block.asks(*asked)
	})
}

func newAskMarkdown() func(ask *pmdoc.Node) (string, error) {
	budget := pmdoc.NewSpanBudget()
	return func(ask *pmdoc.Node) (string, error) {
		return budget.Render(asUploaded(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{ask}}))
	}
}

func collectAskBlocksForSettlement(tree *pmdoc.Node) ([]askBlock, []invalidAskBlock, error) {
	blocks := []askBlock{}
	invalidBlocks := []invalidAskBlock{}
	seen := map[string]struct{}{}
	var collectErr error
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		id := node.ID()
		if _, duplicate := seen[id]; duplicate {
			collectErr = fmt.Errorf("duplicate ask block id %q", id)
			return false
		}
		seen[id] = struct{}{}
		block, err := parseAskBlock(node)
		if err != nil {
			invalidBlocks = append(invalidBlocks, invalidAskBlock{node: node, id: id, reason: err})
			return true
		}
		blocks = append(blocks, block)
		return true
	})
	if collectErr != nil {
		return nil, nil, collectErr
	}
	return blocks, invalidBlocks, nil
}

func askReadability(tree *pmdoc.Node, visit func(id string, reason error) bool) {
	seen := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		id := node.ID()
		var reason error
		if _, duplicate := seen[id]; duplicate {
			reason = fmt.Errorf("duplicate ask block id %q", id)
		} else {
			reason = readAskBlockStrictly(node)
		}
		seen[id] = struct{}{}
		return visit(id, reason)
	})
}

func readAskBlockStrictly(node *pmdoc.Node) error {
	block, err := parseAskBlock(node)
	if err != nil {
		return err
	}
	if err := pmdoc.AskContentError(node); err != nil {
		return err
	}
	return askWordingTooLong(block)
}

func readWrittenAskBlockStrictly(node *pmdoc.Node) error {
	if err := pmdoc.AskWrittenContentError(node); err != nil {
		return err
	}
	block, err := parseAskBlock(node)
	if err != nil {
		return err
	}
	return askWordingTooLong(block)
}

func parseAskBlock(node *pmdoc.Node) (askBlock, error) {
	block, err := parseAskBlockLeniently(node)
	if err != nil {
		return askBlock{}, err
	}
	if block.question == "" {
		return askBlock{}, fmt.Errorf("ask block %q has an empty question", block.id)
	}
	return block, nil
}

func parseAskBlockLeniently(node *pmdoc.Node) (askBlock, error) {
	blockID := node.ID()
	view := pmdoc.AskOf(node)
	urgency, _ := view.Urgency()
	multiple, _ := view.Multiple()
	if blockID == "" || urgency == "" {
		return askBlock{}, fmt.Errorf("ask block is missing required attributes")
	}
	questionParts := []string{}
	options := []model.AskOption{}
	content, _ := pmdoc.TypedContent(node)
	for _, child := range content {
		switch child.Type {
		case "paragraph":
			questionParts = append(questionParts, questionWords(child))
		case "bullet_list":
			for _, item := range child.Children {
				if len(item.Children) == 0 {
					return askBlock{}, fmt.Errorf("ask block %q has an empty option", blockID)
				}
				option := optionOfItem(item)
				if option.Label == "" {
					return askBlock{}, fmt.Errorf("ask block %q has an option without a label", blockID)
				}
				options = append(options, option)
			}
		default:
			return askBlock{}, fmt.Errorf("ask block %q has unsupported body node %q", blockID, child.Type)
		}
	}
	question := strings.TrimSpace(strings.Join(questionParts, "\n\n"))
	return askBlock{node: node, id: blockID, question: question, options: options, multiple: multiple, urgency: string(urgency)}, nil
}

func loadAskBlocks(ctx context.Context, tx pgx.Tx, artifactID string) (map[string]asks.Ask, error) {
	blocks, err := asks.InBlocksUnchecked(ctx, tx, artifactID, nil)
	if err != nil {
		return nil, err
	}
	maps.Copy(blocks, unsentAsks(ctx, tx).Blocks(artifactID))
	return blocks, nil
}

func setAskInvalidAttribute(node *pmdoc.Node, reason string) bool {
	view := pmdoc.AskOf(node)
	if current, present := view.Invalid(); present && current == reason {
		return false
	}
	view.SetInvalid(reason)
	return true
}

func askInvalidAttribute(reason string) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool { return setAskInvalidAttribute(node, reason) }
}

func clearAskInvalidAttribute(node *pmdoc.Node) bool {
	return pmdoc.AskOf(node).ClearInvalid()
}

func unindexedAskWrite(node *pmdoc.Node) bool {
	changed := clearAskInvalidAttribute(node)
	return withoutStoredAskAttributes(node) || changed
}

func documentOwnerEvent[T any](kind model.EventPayload[T], owner artifactOwner, artifactID string, actor model.Actor, payload T) model.Event {
	on := model.Event{IssueKey: owner.IssueKey}
	if owner.IssueKey == nil {
		on.ArtifactID = &artifactID
	}
	return kind.New(on, actor, payload)
}
