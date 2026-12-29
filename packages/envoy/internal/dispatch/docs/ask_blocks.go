package docs

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/events"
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
	events           []model.Event
	retracted        []model.Ask
	answeredGone     bool
	owedCopies       []string
	copied           []copiedBlock
	indexedAskBlocks []string
	invalid          map[string]string
	readable         []string
	follows          []openedFollow
	answers          []settledAnswer
	copiedFrom       map[string]string
	opened           map[string]string
	openedTies       map[string]graphstore.Uncaused
	sources          askBlockSources
	// kept for one release: roll-window-attributes
	inStep []answerInStep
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
	r.openedTies = make(map[string]graphstore.Uncaused, len(r.opened))
	for _, tie := range ties.Stated().Tuples {
		held := r.openedTies[tie.FromID]
		held.Tuples = append(held.Tuples, tie)
		r.openedTies[tie.FromID] = held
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
		ask := r.opened[block]
		own := model.ReferenceChanges{TruncatedKinds: counted.TruncatedKinds}
		for _, changed := range counted.Targets {
			if slices.Contains(targets, refs.Target{Kind: changed.Kind, ID: changed.ID}) {
				own.Targets = append(own.Targets, changed)
			}
		}
		for index, event := range r.events {
			payload, isAsk := event.Payload.(model.AskEventPayload)
			if !isAsk || event.Type != "ask.opened" || payload.ID != ask {
				continue
			}
			named := model.ReferenceChanges{Targets: payload.ReferencesChanged, TruncatedKinds: payload.ReferencesChangedTruncatedKinds}
			payload.ReferenceChangesPayload = model.NewReferenceChangesPayload(refs.MergeChanges(named, own))
			r.events[index].Payload = payload
		}
	}
	return nil
}

type settledAnswer struct {
	ask       string
	eventType string
	held      graphstore.Uncaused
}

type openedFollow struct {
	ask      string
	node     *graphstore.Uncaused
	followed *graphstore.Uncaused
}

func (r *settlementReconciliation) causedByEvent(events []model.Event) (map[int][]*graphstore.Uncaused, error) {
	if len(r.follows) == 0 && len(r.openedTies) == 0 && len(r.answers) == 0 {
		return nil, nil
	}
	type recorded struct{ ask, eventType string }
	places := make(map[recorded]int, len(events))
	for index, event := range events {
		if payload, ok := event.Payload.(model.AskEventPayload); ok {
			places[recorded{payload.ID, event.Type}] = index
		}
	}
	caused := make(map[int][]*graphstore.Uncaused, len(r.follows)+len(r.answers))
	for _, follow := range r.follows {
		index, found := places[recorded{follow.ask, "ask.opened"}]
		if !found {
			return nil, fmt.Errorf("settlement opened ask %s and appended no ask.opened for it", follow.ask)
		}
		caused[index] = append(caused[index], follow.node, follow.followed)
	}
	for _, ask := range slices.Sorted(maps.Keys(r.openedTies)) {
		index, found := places[recorded{ask, "ask.opened"}]
		if !found {
			return nil, fmt.Errorf("settlement opened ask %s and appended no ask.opened for it", ask)
		}
		ties := r.openedTies[ask]
		caused[index] = append(caused[index], &ties)
	}
	for position := range r.answers {
		answer := &r.answers[position]
		index, found := places[recorded{answer.ask, answer.eventType}]
		if !found {
			return nil, fmt.Errorf("settlement wrote the answer state of ask %s and appended no %s for it", answer.ask, answer.eventType)
		}
		caused[index] = append(caused[index], &answer.held)
	}
	return caused, nil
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
		r.events = append(r.events, *event)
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
	artifactID string,
	owner artifactOwner,
	version int,
) error {
	for index, event := range r.events {
		switch payload := event.Payload.(type) {
		case model.BlockRepairedEventPayload:
			payload.Version = version
			r.events[index].Payload = payload
		case model.BlockInvalidEventPayload:
			payload.Version = version
			r.events[index].Payload = payload
		}
	}
	for _, ask := range r.retracted {
		var held graphstore.Uncaused
		retracted, err := WriteAskResolution(ctx, tx, ask, "retracted", fmt.Sprintf("%s %d", SettlementRetractionReason, version), SettlementActor, &held)
		if err != nil {
			return fmt.Errorf("retract deleted ask block: %w", err)
		}
		recordAskBlock(ctx, tx, artifactID, retracted)
		r.answers = append(r.answers, settledAnswer{ask: ask.ID, eventType: "ask.resolved", held: held})
		r.events = append(r.events, documentAskEvent(
			owner, artifactID, "ask.resolved", SettlementActor, model.NewAskEventPayload(retracted, model.ReferenceChanges{}, artifactID),
		))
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
	read, err := readBlockAsks(ctx, tx, artifactID, &owner, blocks, copiedAskSources)
	if err != nil {
		return settlementReconciliation{}, err
	}
	rows, sources := read.rows, read.sources
	credit.askSources.recorded, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
	if err != nil {
		return settlementReconciliation{}, err
	}
	restoredDecided, err := s.restoreDocumentDecidedWordings(ctx, tx, rows)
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
			reconciled.events = append(reconciled.events, documentAskEvent(
				owner,
				artifactID,
				"block.invalid",
				actor,
				model.BlockInvalidEventPayload{
					BlockID:     invalid.id,
					Reason:      reason,
					DisturbedBy: actor,
				},
			))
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
			var opening openedFollow
			ask, opening, err = createAskBlock(ctx, tx, artifactID, owner, block, blockActor)
			if err != nil {
				return settlementReconciliation{}, err
			}
			reconciled.indexedAskBlocks = append(reconciled.indexedAskBlocks, block.id)
			reader := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, s.origins, refs.PendingAskDocument(ask))
			// The tree this settles holds the new ask's block, which the version's block index
			// may write after this, so the ask's own block_id is what that index will record
			// (refs.AskIndexedText).
			indexed := refs.AskIndexedText(ask, ask.BlockID != nil)
			changes, index, err := planAskReferences(ctx, tx, reader, ask, indexed)
			if err != nil {
				return settlementReconciliation{}, fmt.Errorf("index new ask block: %w", err)
			}
			if err := write(ctx, tx, index); err != nil {
				return settlementReconciliation{}, fmt.Errorf("index new ask block: %w", err)
			}
			changes, parts, err := planAskPartsCounted(ctx, tx, reader, ask, indexed, ask.CreatedAt, true, changes)
			if err != nil {
				return settlementReconciliation{}, fmt.Errorf("index the parts of new ask block %s: %w", ask.ID, err)
			}
			if err := write(ctx, tx, parts); err != nil {
				return settlementReconciliation{}, fmt.Errorf("index the parts of new ask block %s: %w", ask.ID, err)
			}
			reconciled.follows = append(reconciled.follows, opening)
			if reconciled.opened == nil {
				reconciled.opened = map[string]string{}
			}
			reconciled.opened[block.id] = ask.ID
			reconciled.events = append(reconciled.events, documentAskEvent(
				owner, artifactID, "ask.opened", blockActor, model.NewAskEventPayload(ask, changes, artifactID),
			))
			reconciled.repairAsk(block.node, block.id, askReadableWrite(twoBuilds, ask, ""), nil)
			continue
		}
		reconciled.indexedAskBlocks = append(reconciled.indexedAskBlocks, block.id)
		reconciled.readable = append(reconciled.readable, ask.ID)
		delete(rows, block.id)

		stated := false
		if settlementRetracted(ask) && !issueClosed {
			var held graphstore.Uncaused
			restored, err := restoreRetractedAsk(ctx, tx, ask, actor, &held)
			if err != nil {
				return settlementReconciliation{}, err
			}
			ask, stated = restored, true
			recordAskBlock(ctx, tx, artifactID, ask)
			eventType := "ask.opened"
			if ask.State == "answered" {
				eventType = "ask.answered"
			}
			reconciled.answers = append(reconciled.answers, settledAnswer{ask: ask.ID, eventType: eventType, held: held})
			restoredAt := refs.AskPartsAt(ask)
			changes, parts, err := planAskPartsCounted(ctx, tx, refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, s.origins),
				ask, refs.AskIndexedText(ask, ask.BlockID != nil), restoredAt, false, model.ReferenceChanges{})
			if err != nil {
				return settlementReconciliation{}, fmt.Errorf("index the parts of restored ask %s: %w", ask.ID, err)
			}
			if err := write(ctx, tx, parts); err != nil {
				return settlementReconciliation{}, fmt.Errorf("index the parts of restored ask %s: %w", ask.ID, err)
			}
			payload := model.NewAskEventPayload(ask, changes, artifactID)
			payload.Restored = true
			reconciled.events = append(reconciled.events, documentAskEvent(owner, artifactID, eventType, actor, payload))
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
			options, err := json.Marshal(block.options)
			if err != nil {
				return settlementReconciliation{}, fmt.Errorf("encode reconciled ask options: %w", err)
			}
			editedAt, err := transactionNow(ctx, tx)
			if err != nil {
				return settlementReconciliation{}, err
			}
			if err := writeExec(ctx, tx, "update reconciled ask", `
				update asks
				set question = $2, options = $3, multiple = $4, urgency = $5, edited_at = $6
				where id = $1
			`, ask.ID, block.question, options, block.multiple, block.urgency, editedAt); err != nil {
				return settlementReconciliation{}, err
			}
			ask.Question = block.question
			ask.Options = block.options
			ask.Multiple = block.multiple
			ask.Urgency = block.urgency
			ask.EditedAt = askTimestamp(&editedAt)
			recordAskBlock(ctx, tx, artifactID, ask)
			reader := refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, s.origins)
			indexed := refs.AskIndexedText(ask, ask.BlockID != nil)
			changes, index, err := planEditedAskReferences(ctx, tx, reader, ask, indexed, previous.Question)
			if err != nil {
				return settlementReconciliation{}, fmt.Errorf("index reconciled ask: %w", err)
			}
			if err := write(ctx, tx, index); err != nil {
				return settlementReconciliation{}, fmt.Errorf("index reconciled ask: %w", err)
			}
			changes, parts, err := planAskPartsCounted(ctx, tx, reader, ask, indexed, editedAt, true, changes)
			if err != nil {
				return settlementReconciliation{}, fmt.Errorf("index the parts of reconciled ask %s: %w", ask.ID, err)
			}
			if err := write(ctx, tx, parts); err != nil {
				return settlementReconciliation{}, fmt.Errorf("index the parts of reconciled ask %s: %w", ask.ID, err)
			}
			reconciled.events = append(reconciled.events, documentAskEvent(
				owner,
				artifactID,
				"ask.edited",
				actor,
				model.NewAskEditEventPayload(ask, previous, actor, changes, artifactID),
			))
		}
		repaired := documentAskEvent(
			owner,
			artifactID,
			"block.repaired",
			actor,
			model.BlockRepairedEventPayload{BlockID: block.id, DisturbedBy: actor},
		)
		kept := ask
		// kept for one release: stored-ask-state
		if !stated {
			kept = shown(ask)
		}
		if reworded {
			reconciled.events = append(reconciled.events, repaired)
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
		artifactID: artifactID, owner: owner, asks: slices.Concat(reconciled.retracted, restoredDecided),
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

func validateEditedAskBlocksSparse(before, after *pmdoc.SparseDocument) error {
	return refuseChangedAsksSparse(before, after, readAskBlockStrictly, nodeToken)
}

func refuseChangedAsks(before, after *pmdoc.Node, check func(*pmdoc.Node) error, fingerprint func(*pmdoc.Node) (string, error)) error {
	return refuseChangedAsksSparse(pmdoc.WholeDocument(before), pmdoc.WholeDocument(after), check, fingerprint)
}

func refuseChangedAsksSparse(before, after *pmdoc.SparseDocument, check func(*pmdoc.Node) error, fingerprint func(*pmdoc.Node) (string, error)) error {
	var held map[string]string
	var refusal, walkErr error
	after.WalkRead(func(node *pmdoc.Node) bool {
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

func askFingerprints(doc *pmdoc.SparseDocument, fingerprint func(*pmdoc.Node) (string, error)) (map[string]string, error) {
	held := make(map[string]string)
	var err error
	doc.WalkRead(func(node *pmdoc.Node) bool {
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
	return addedAskBlockIDsSparse(pmdoc.WholeDocument(before), pmdoc.WholeDocument(after))
}

func addedAskBlockIDsSparse(before, after *pmdoc.SparseDocument) map[string]struct{} {
	held := readableAskBlockIDs(before)
	typed := map[string]string{}
	before.WalkRead(func(node *pmdoc.Node) bool {
		if node.Type == "decision" || node.Type == "reading" {
			typed[node.ID()] = node.Type
		}
		return true
	})
	added := map[string]struct{}{}
	after.WalkRead(func(node *pmdoc.Node) bool {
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

func readableAskBlockIDs(doc *pmdoc.SparseDocument) map[string]struct{} {
	ids := map[string]struct{}{}
	doc.WalkRead(func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			if _, err := parseAskBlock(node); err == nil {
				ids[node.ID()] = struct{}{}
			}
		}
		return true
	})
	return ids
}

func addedAskBlocksSparse(before, after *pmdoc.SparseDocument) []AddedAskBlock {
	held := readableAskBlockIDs(before)
	added := []AddedAskBlock{}
	after.WalkRead(func(node *pmdoc.Node) bool {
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

func droppedAskBlocksSparse(before, after *pmdoc.SparseDocument) map[string]struct{} {
	kept := map[string]struct{}{}
	walkReadBlocks(after, func(block *pmdoc.Node) {
		pmdoc.WalkAskBlocks(block, func(id string) {
			if id != "" {
				kept[id] = struct{}{}
			}
		})
	})
	var dropped map[string]struct{}
	walkReadBlocks(before, func(block *pmdoc.Node) {
		pmdoc.WalkAskBlocks(block, func(id string) {
			if id == "" {
				return
			}
			if _, held := kept[id]; held {
				return
			}
			if dropped == nil {
				dropped = map[string]struct{}{}
			}
			dropped[id] = struct{}{}
		})
	})
	return dropped
}

func walkReadBlocks(doc *pmdoc.SparseDocument, visit func(*pmdoc.Node)) {
	for index := range doc.Blocks() {
		if block, read := doc.Block(index); read {
			visit(block)
		}
	}
}

func sparseAskBlockOrder(doc *pmdoc.SparseDocument) []string {
	var ids []string
	walkReadBlocks(doc, func(block *pmdoc.Node) {
		pmdoc.WalkCreditedBlocks(block, func(id string) { ids = append(ids, id) })
	})
	return ids
}

func stampSparseAskBlockIDs(sparse *sparseBatch) ([]stampedAsk, bool, bool, error) {
	schema := pmdoc.ServedSchema()
	for _, index := range sparse.census.RepairBlocks() {
		if err := sparse.fill(index); err != nil {
			return nil, false, false, err
		}
	}
	if err := fillFirstCreditedHolders(sparse); err != nil {
		return nil, false, false, err
	}
	outsideSchema := false
	sparse.doc.WalkRead(func(node *pmdoc.Node) bool {
		outsideSchema = node.ID() == "" && pmdoc.IsTypedBlock(node.Type)
		return !outsideSchema
	})
	before := sparseAskBlockOrder(sparse.doc)
	next, repairs, err := pmdoc.EnsureBlockIDsSparse(sparse.doc, sparse.census)
	if err != nil {
		return nil, false, false, err
	}
	sparse.doc = next
	repaired := repairs > 0
	if len(before) == 0 {
		return nil, repaired, outsideSchema, nil
	}
	after := sparseAskBlockOrder(next)
	if pmdoc.ServedSchema() != schema {
		return nil, repaired, outsideSchema, nil
	}
	return stampedAskBlocks(before, after), repaired, outsideSchema, nil
}

func fillFirstCreditedHolders(sparse *sparseBatch) error {
	var repeated []string
	walkReadBlocks(sparse.doc, func(block *pmdoc.Node) {
		pmdoc.WalkCreditedBlocks(block, func(id string) {
			if id != "" && sparse.census.Count(id) > 1 {
				repeated = append(repeated, id)
			}
		})
	})
	if len(repeated) == 0 {
		return nil
	}
	finder := sparse.finder(sparse.doc)
	for _, id := range repeated {
		index, held, err := finder.BlockIndex(id, false)
		if err != nil {
			return err
		}
		live, stands := sparse.doc.LiveIndex(index)
		if !held || !stands {
			return fmt.Errorf("%w: the census counts %d carriers of block id %q, and the document places none of them", pmdoc.ErrStandIn, sparse.census.Count(id), id)
		}
		if err := sparse.fill(live); err != nil {
			return err
		}
	}
	return nil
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
		select `+AskColumns+`
		from `+source+` where a.block_artifact_id = $1 and a.block_id is not null
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("load ask blocks: %w", err)
	}
	defer rows.Close()
	asks := map[string]model.Ask{}
	for rows.Next() {
		ask, err := ScanAsk(rows)
		if err != nil {
			return nil, fmt.Errorf("scan ask block: %w", err)
		}
		if ask.BlockID == nil {
			return nil, fmt.Errorf("loaded ask block without a block id")
		}
		asks[*ask.BlockID] = ask
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ask blocks: %w", err)
	}
	maps.Copy(asks, unsentAsks(ctx, tx).Blocks(artifactID))
	return asks, nil
}

func recordAskBlock(ctx context.Context, tx pgx.Tx, artifactID string, ask model.Ask) {
	unsentAsks(ctx, tx).KeepBlock(artifactID, ask)
}

func createAskBlock(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	block askBlock,
	author model.Actor,
) (model.Ask, openedFollow, error) {
	options, err := json.Marshal(block.options)
	if err != nil {
		return model.Ask{}, openedFollow{}, fmt.Errorf("encode new ask block options: %w", err)
	}
	authorJSON, err := json.Marshal(author)
	if err != nil {
		return model.Ask{}, openedFollow{}, fmt.Errorf("encode new ask block author: %w", err)
	}
	var ownerArtifactID *string
	if owner.IssueKey == nil {
		ownerArtifactID = new(artifactID)
	}
	var ask model.Ask
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&ask.ID); err != nil {
		return model.Ask{}, openedFollow{}, fmt.Errorf("mint ask block id: %w", err)
	}
	if ask.CreatedAt, err = transactionNow(ctx, tx); err != nil {
		return model.Ask{}, openedFollow{}, err
	}
	id, createdAt := ask.ID, ask.CreatedAt
	project, parties := owner.Project, []string(nil)
	if project == "" {
		if project, parties, err = graphstore.ScopeOf(ctx, tx, owner.IssueKey, &artifactID); err != nil {
			return model.Ask{}, openedFollow{}, err
		}
	}
	places, err := graphstore.ReadAskPlaces(ctx, tx, &artifactID, ownerArtifactID, &artifactID)
	if err != nil {
		return model.Ask{}, openedFollow{}, err
	}
	nodes, facts, marked := graphstore.AskFacts(id, project, parties, author, createdAt, graphstore.NoEvent, places)
	nodes[0] = graphstore.Created(nodes[0])
	nodeKind, nodeAddress := graphstore.AskRowNode(id, marked)
	follow := asks.PlanFollowNewAsk(id, author, createdAt)
	opening := openedFollow{ask: id, followed: new(graphstore.Uncaused)}
	node := graphstore.PlanUncaused(nodes, facts)
	opening.node = &node
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, node)
		b.Queue("create ask block row", `
			insert into asks (id, issue_key, artifact_id, block_id, block_artifact_id, author, question, options, multiple, urgency, kind, created_at, node_kind, node_address)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'question', $11, $12, $13)
		`, id, owner.IssueKey, ownerArtifactID, block.id, artifactID, authorJSON, block.question, options, block.multiple, block.urgency, createdAt, nodeKind, nodeAddress)
		var err error
		*opening.followed, err = follow.Queue(b, graphstore.NoEvent)
		return err
	}); err != nil {
		return model.Ask{}, openedFollow{}, err
	}
	ask.IssueKey = owner.IssueKey
	ask.ArtifactID = ownerArtifactID
	ask.BlockID = new(block.id)
	ask.BlockArtifactID = new(artifactID)
	ask.Author = author
	ask.Question = block.question
	ask.Options = block.options
	ask.Multiple = block.multiple
	ask.Urgency = block.urgency
	ask.State = "open"
	ask.Kind = "question"
	recordAskBlock(ctx, tx, artifactID, ask)
	return ask, opening, nil
}

func restoreRetractedAsk(ctx context.Context, tx pgx.Tx, ask model.Ask, who model.Actor, held *graphstore.Uncaused) (model.Ask, error) {
	prior, err := stateBeforeRetraction(ctx, tx, ask.ID)
	if err != nil {
		return model.Ask{}, err
	}
	change := asks.Restored(prior.State, prior.Answer)
	change.Who, change.At, change.Held = who, time.Now().UTC(), held
	settled, err := planSettle(ctx, tx, ask.ID, change)
	if err != nil {
		return model.Ask{}, fmt.Errorf("restore retracted ask: %w", err)
	}
	if err := write(ctx, tx, settled.Queue); err != nil {
		return model.Ask{}, fmt.Errorf("restore retracted ask: %w", err)
	}
	ask.State, ask.Answer, ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
	return ask, nil
}

func stateBeforeRetraction(ctx context.Context, tx pgx.Tx, askID string) (model.Ask, error) {
	var payload []byte
	if err := tx.QueryRow(ctx, `
		select payload from events
		where type in ('ask.opened', 'ask.edited', 'ask.answered') and payload->>'id' = $1
		order by id desc limit 1
	`, askID).Scan(&payload); err != nil {
		return model.Ask{}, fmt.Errorf("load ask state before retraction: %w", err)
	}
	var prior model.Ask
	if err := json.Unmarshal(payload, &prior); err != nil {
		return model.Ask{}, fmt.Errorf("decode ask state before retraction: %w", err)
	}
	if prior.State != asks.StateOpen && prior.State != asks.StateAnswered {
		return model.Ask{}, fmt.Errorf("ask %q state before retraction is %q", askID, prior.State)
	}
	return prior, nil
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

func documentAskEvent(owner artifactOwner, artifactID, eventType string, actor model.Actor, payload any) model.Event {
	switch ask := payload.(type) {
	case model.AskEventPayload:
		ask.BlockArtifact = blockArtifactOf(owner, artifactID, ask.Ask)
		payload = ask
	case model.AskEditEventPayload:
		ask.BlockArtifact = blockArtifactOf(owner, artifactID, ask.Ask)
		payload = ask
	}
	event := model.Event{IssueKey: owner.IssueKey, Type: eventType, Actor: actor, Payload: payload}
	if owner.IssueKey == nil {
		event.ArtifactID = &artifactID
	}
	return event
}

func blockArtifactOf(owner artifactOwner, artifactID string, ask model.Ask) *model.AskBlockArtifact {
	if ask.BlockArtifact != nil || ask.BlockID == nil || owner.Slug == "" ||
		(ask.BlockArtifactID != nil && *ask.BlockArtifactID != artifactID) {
		return ask.BlockArtifact
	}
	return &model.AskBlockArtifact{ID: artifactID, Slug: owner.Slug, Primary: owner.Primary}
}

func settlementEventLogins(event model.Event) *events.Logins {
	switch event.Type {
	case "ask.opened", "ask.answered", "ask.resolved":
		if payload, ok := event.Payload.(model.AskEventPayload); ok {
			return events.ThreadLoginsOf(payload.ID)
		}
	}
	return nil
}
