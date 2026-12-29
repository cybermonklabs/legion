package docs

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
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
	repairs          []blockRepair
	events           []settlementEvent
	retracted        []model.Ask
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
	// kept for one release: roll-window-attributes
	inStep []answerInStep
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

// kept for one release: roll-window-attributes
type answerInStep struct {
	node            *pmdoc.Node
	found           pmdoc.BlockValues
	write, withheld func(*pmdoc.Node) bool
	repair, event   int
}

func (r *settlementReconciliation) writeOpenedAskTies(ctx context.Context, tx pgx.Tx, artifactID string, version int, tree *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	if len(r.opened) == 0 {
		return nil
	}
	blocks := offsetBlocks(offsets)
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return err
	}
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, tree, blockPointers(blocks, tree),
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
		payload := opening.Event.Payload.(model.AskEventPayload)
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
			FromKind: refs.BlockNodeKind, FromID: node, Kind: graphstore.TupleCopiedFrom,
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

// kept for one release: decisions-step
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
				FromKind: graphstore.KindAsk, FromID: ask, Kind: graphstore.TupleRemovedBy,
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
	set       func(*pmdoc.Node) bool
}

func askRepair(blockID string, set func(*pmdoc.Node) bool) blockRepair {
	return blockRepair{blockID: blockID, waiting: true, set: set}
}

type copiedBlock struct {
	blockID string
	source  copiedSource
}

func (r *settlementReconciliation) logCopiedBlocks(logger *slog.Logger, artifactID string) {
	for _, block := range r.copied {
		logTo(logger).Info("dispatch: settled an ask block as a copy of another document's ask",
			"artifact", artifactID, "block", block.blockID, "source_ask", block.source.ask.ID,
			"source_document", block.source.document, "source_state", block.source.ask.State)
	}
}

func (r *settlementReconciliation) repair(node *pmdoc.Node, blockID string, set func(*pmdoc.Node) bool) bool {
	if !set(node) {
		return false
	}
	r.repairs = append(r.repairs, blockRepair{blockID: blockID, blockType: node.Type, set: set})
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

func (r *settlementReconciliation) repairAskInStep(node *pmdoc.Node, blockID string, twoBuilds bool, ask model.Ask, copied string, event *model.Event) bool {
	// kept for one release: roll-window-attributes
	found := maps.Clone(node.Attrs.Block)
	// kept for one release: roll-window-attributes
	repair, eventAt := len(r.repairs), len(r.events)
	if event == nil {
		eventAt = -1
	}
	write := askReadableWrite(twoBuilds, ask, copied)
	if !r.repairAsk(node, blockID, write, event) {
		return false
	}
	// kept for one release: roll-window-attributes
	if twoBuilds && wroteAnswerWords(found, node) {
		r.inStep = append(r.inStep, answerInStep{
			node: node, found: found, write: write, withheld: askReadableWriteWithheld(ask, copied),
			repair: repair, event: eventAt,
		})
	}
	return true
}

// kept for one release: roll-window-attributes
func wroteAnswerWords(found pmdoc.BlockValues, node *pmdoc.Node) bool {
	before, after := pmdoc.AskOfValues(&found), pmdoc.AskOf(node)
	if selected, held := after.Selected(); held {
		if was, had := before.Selected(); !had || !slices.Equal(was, selected) {
			return true
		}
	}
	answer, held := after.Answer()
	was, had := before.Answer()
	return held && (!had || answer != was)
}

// kept for one release: roll-window-attributes
func (r *settlementReconciliation) withholdAnswersWithoutRoom(logger *slog.Logger, artifactID string, tree *pmdoc.Node, before string) {
	if len(r.inStep) == 0 {
		return
	}
	after, err := renderTree(tree)
	rendered := err == nil
	if rendered {
		if err = weighRendering(before, after); err == nil {
			return
		}
	}
	changes := make([]bool, len(r.inStep))
	for index, answer := range r.inStep {
		answer.node.Attrs.Block = maps.Clone(answer.found)
		changes[index] = answer.withheld(answer.node)
	}
	returned := make([]bool, len(r.inStep))
	if rendered {
		r.returnAnswersWithRoom(tree, before, returned)
	}
	withheld := 0
	droppedRepairs, droppedEvents := map[int]bool{}, map[int]bool{}
	for index, answer := range r.inStep {
		switch {
		case returned[index]:
			continue
		case changes[index]:
			r.repairs[answer.repair].set = answer.withheld
		default:
			droppedRepairs[answer.repair] = true
			if answer.event >= 0 {
				droppedEvents[answer.event] = true
			}
		}
		withheld++
	}
	logTo(logger).Warn("dispatch: settlement withholds restored answers from their blocks", "room", artifactID,
		"withheld", withheld, "answers", len(r.inStep), "reason", LoggedError(err))
	r.repairs = withoutIndexes(r.repairs, droppedRepairs)
	r.events = withoutIndexes(r.events, droppedEvents)
	r.inStep = nil
}

// kept for one release: roll-window-attributes
func (r *settlementReconciliation) returnAnswersWithRoom(tree *pmdoc.Node, before string, returned []bool) {
	left, err := renderTree(tree)
	if err != nil {
		return
	}
	document, was := renderingOf(left), renderingOf(before)
	for index, answer := range r.inStep {
		withheld := *answer.node
		withheld.Attrs.Block = maps.Clone(answer.node.Attrs.Block)
		answer.write(answer.node)
		grown, err := grownBy(document, &withheld, answer.node)
		if err == nil {
			err = weigh(was, grown)
		}
		if err != nil {
			answer.node.Attrs.Block = withheld.Attrs.Block
			continue
		}
		document, returned[index] = grown, true
	}
}

func (r *settlementReconciliation) changedTree() bool {
	return len(r.repairs) > 0
}

func (r *settlementReconciliation) repairLive(live *pmdoc.Node) bool {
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

func (r *settlementReconciliation) writeLive(doc *crdt.Doc, origin any) error {
	_, err := rewriteLive(doc, origin, r.repairLive)
	return err
}

func (r *settlementReconciliation) nameVersion(
	ctx context.Context,
	tx pgx.Tx,
	lock store.OwnerLock,
	version int,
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
			asks.Resolution("retracted", fmt.Sprintf("%s %d", SettlementRetractionReason, version), SettlementActor, time.Now()),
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

const SettlementRetractionReason = "removed from the document in version"

func settlementRetracted(ask model.Ask) bool {
	return ask.State == "resolved" && ask.Resolution != nil && settlementRetraction(*ask.Resolution)
}

func settlementRetraction(resolution model.AskResolution) bool {
	return resolution.Kind == "retracted" &&
		(resolution.Actor.SameAs(SettlementActor) || strings.HasPrefix(resolution.Reason, SettlementRetractionReason))
}

func closeWithdrawn(ask model.Ask) bool {
	return ask.State == "resolved" && ask.Resolution != nil && ask.Resolution.Kind == model.AskResolutionWithdrawn
}

func deleteWithdrawn(ask model.Ask) bool {
	return ask.State == "resolved" && ask.Resolution != nil && ask.Resolution.Kind == model.AskResolutionDocumentDeleted
}

func (s *Service) reconcileAskBlocks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	tree *pmdoc.Node,
	credit settlementVersionCredit,
	issueClosed bool,
) (settlementReconciliation, error) {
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
	unsent := unsentAsks(ctx, tx)
	rows, err := asks.OfBlocks(ctx, unsent, owner.lock, artifactID)
	if err != nil {
		return settlementReconciliation{}, err
	}
	read, err := blockAsksOf(ctx, tx, artifactID, rows, &owner, blocks, copiedAskSources)
	if err != nil {
		return settlementReconciliation{}, err
	}
	sources := read.sources
	credit.askSources.recorded, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
	if err != nil {
		return settlementReconciliation{}, err
	}
	blocks, invalidBlocks, err = flagReadingsWithoutAnswers(ctx, tx, blocks, invalidBlocks, rows, sources)
	if err != nil {
		return settlementReconciliation{}, err
	}

	actor := credit.actor
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	twoBuilds := false
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	if len(blocks)+len(invalidBlocks) > 0 {
		if twoBuilds, err = anotherBuildServes(ctx, tx); err != nil {
			return settlementReconciliation{}, err
		}
	}
	// kept for one release: stored-ask-state
	shown, err := shownAsks(ctx, tx, twoBuilds, read)
	if err != nil {
		return settlementReconciliation{}, err
	}
	reconciled := settlementReconciliation{sources: credit.askSources}
	var unindexed map[string]model.Actor
	for _, invalid := range invalidBlocks {
		reason := invalid.reason.Error()
		ask, indexed := rows[invalid.id]
		if indexed {
			if reconciled.invalid == nil {
				reconciled.invalid = map[string]string{}
			}
			reconciled.invalid[ask.ID] = reason
		}
		delete(rows, invalid.id)
		if reconciled.repair(invalid.node, invalid.id, askInvalidAttribute(reason)) {
			reconciled.events = append(reconciled.events, settlementEvent{event: documentOwnerEvent(owner, artifactID, "block.invalid", actor, model.BlockInvalidEventPayload{
				BlockID:     invalid.id,
				Reason:      reason,
				DisturbedBy: actor,
			})})
		}
		// kept for one release: roll-window-attributes
		if twoBuilds {
			continue
		}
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
				if reconciled.repairAskInStep(block.node, block.id, twoBuilds, shown(source.ask), source.document, nil) {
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
			if issueClosed || owner.Retired {
				reconciled.repair(block.node, block.id, unindexedAskWrite(twoBuilds))
				if _, stored := credit.askSources.recorded[block.id]; !stored {
					if unindexed == nil {
						unindexed = make(map[string]model.Actor)
					}
					unindexed[block.id] = blockActor
				}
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
			reconciled.repairAsk(block.node, block.id, askReadableWrite(twoBuilds, ask, ""), nil)
			continue
		}
		reconciled.indexedAskBlocks = append(reconciled.indexedAskBlocks, block.id)
		reconciled.readable = append(reconciled.readable, ask.ID)
		delete(rows, block.id)

		stated := false
		if settlementRetracted(ask) && !issueClosed {
			var restored *asks.Event
			if ask, restored, err = asks.Settle(ctx, unsent, owner.lock, ask.ID, asks.NowRestored(actor, time.Now().UTC())); err != nil {
				return settlementReconciliation{}, fmt.Errorf("restore the ask of block %s: %w", block.id, err)
			}
			stated = true
			reconciled.events = append(reconciled.events, settlementEvent{ask: restored})
		}

		reworded := false
		decided := ask.State != "open" && !(issueClosed && closeWithdrawn(ask))
		if previous := model.NewAskEditPrevious(ask); !block.asks(previous) && decided {
			changed, err := writeDecidedWording(block.node, ask)
			switch {
			case err != nil:
				s.log().Error("dispatch: cannot write a decided ask's wording back into its block",
					"ask", ask.ID, "artifact", artifactID, "block", block.id, "error", LoggedError(err))
			case changed:
				reconciled.repairs = append(reconciled.repairs, askRepair(block.id, decidedWording(ask)))
				reworded = true
				s.log().Info("dispatch: wrote a decided ask's wording back into its block",
					"ask", ask.ID, "artifact", artifactID, "block", block.id, "state", ask.State)
			}
		} else if !block.asks(previous) && !issueClosed {
			var edited *asks.Event
			if ask, edited, err = asks.Reword(ctx, unsent, owner.lock, ask.ID, asks.Wording{
				Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency, Settled: true,
			}, actor); err != nil {
				return settlementReconciliation{}, fmt.Errorf("reword the ask of block %s: %w", block.id, err)
			}
			reconciled.events = append(reconciled.events, settlementEvent{ask: edited})
		}
		repaired := documentOwnerEvent(owner, artifactID, "block.repaired", actor, model.BlockRepairedEventPayload{BlockID: block.id, DisturbedBy: actor})
		kept := ask
		// kept for one release: stored-ask-state
		if !stated {
			kept = shown(ask)
		}
		if reworded {
			reconciled.events = append(reconciled.events, settlementEvent{event: repaired})
			reconciled.repairAskInStep(block.node, block.id, twoBuilds, kept, "", nil)
		} else {
			reconciled.repairAskInStep(block.node, block.id, twoBuilds, kept, "", &repaired)
		}
	}
	if err := recordAskAuthors(ctx, tx, artifactID, unindexed); err != nil {
		return settlementReconciliation{}, err
	}

	for _, ask := range rows {
		reconciled.answeredGone = reconciled.answeredGone || ask.State == "answered"
		if ask.State != "open" || issueClosed {
			continue
		}
		reconciled.retracted = append(reconciled.retracted, ask)
	}
	reconciled.owedCopies, err = owedCopiesOf(ctx, tx, nil, documentAsks{
		artifactID: artifactID, owner: owner, asks: reconciled.retracted,
	})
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

func addedAskBlockIDs(before, after *pmdoc.Node) map[string]struct{} {
	held := readableAskBlockIDs(before)
	typed := map[string]string{}
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		if node.Type == "decision" || node.Type == "reading" {
			typed[node.ID()] = node.Type
		}
		return true
	})
	added := map[string]struct{}{}
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		id := node.ID()
		switch {
		case pmdoc.TypeWaitsOnPerson(node.Type):
			if _, err := parseAskBlock(node); err == nil {
				if _, kept := held[id]; !kept {
					added[id] = struct{}{}
				}
			}
		case node.Type == "decision" || node.Type == "reading":
			if id != "" && typed[id] != node.Type {
				added[id] = struct{}{}
			}
		}
		return true
	})
	return added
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
			questionParts = append(questionParts, strings.TrimSpace(lineending.ToLF(pmdoc.TextContent(child))))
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

func loadAskBlocks(ctx context.Context, tx pgx.Tx, artifactID string) (map[string]model.Ask, error) {
	source := asksOfDocuments(ctx, `d.id = $1`, `(select d.issue_key from public.artifacts d where d.id = $1)`)
	rows, err := tx.Query(ctx, `
		select `+asks.Columns+`
		from `+source+` where a.block_artifact_id = $1 and a.block_id is not null
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("load ask blocks: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Ask, error) { return asks.Scan(row) })
	if err != nil {
		return nil, fmt.Errorf("load ask blocks: %w", err)
	}
	blocks := make(map[string]model.Ask, len(read))
	for _, ask := range read {
		blocks[*ask.BlockID] = ask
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

func unindexedAskWrite(twoBuilds bool) func(*pmdoc.Node) bool {
	resolve := unindexedAskResolution(twoBuilds)
	return func(node *pmdoc.Node) bool {
		changed := clearAskInvalidAttribute(node)
		return resolve(node) || changed
	}
}

func documentOwnerEvent(owner artifactOwner, artifactID, eventType string, actor model.Actor, payload any) model.Event {
	event := model.Event{IssueKey: owner.IssueKey, Type: eventType, Actor: actor, Payload: payload}
	if owner.IssueKey == nil {
		event.ArtifactID = &artifactID
	}
	return event
}
