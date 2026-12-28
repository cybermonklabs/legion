package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// kept for one release: decisions-step
func (r *issueRestore) writeDecisionsDocument(ctx context.Context) (int64, error) {
	var drop map[string]bool
	dropped := func(node *pmdoc.Node) bool {
		return drop[node.ID()]
	}
	// kept for one release: stored-ask-state
	reads, err := readAskRows(ctx, r.tx, r.decisions.id, nil, false)
	if err != nil {
		return graphstore.NoEvent, err
	}
	facts, err := r.readSectionFacts(ctx)
	if err != nil {
		return graphstore.NoEvent, err
	}
	err = r.readingSectionFacts(ctx, facts, func() error {
		return readingAskSources(ctx, r.tx, func() error {
			return r.applyDecisionsStep(ctx, r.decisions.id, func(txn *crdt.Transaction, current pmdoc.ValidDocument) error {
				tree := current.Node()
				if tree == nil {
					return fmt.Errorf("the decisions document of %s is outside the Proof schema, so the decisions step cannot read its sections", r.issue)
				}
				// kept for one release: stored-ask-state
				withAsk, err := reads.withAsk(current.SchemaContext(), tree)
				if err != nil {
					return err
				}
				if drop, err = r.planSections(joinedLiveWrite(ctx, r.decisions.id), tree, facts); err != nil {
					return err
				}
				r.decisionsDropped = drop
				left, _ := withoutBlocks(tree, dropped)
				r.decisionsHoldAsks = r.schema.HoldsAskBlock(left)
				if len(drop) == 0 {
					return nil
				}
				_, err = rewriteInTransaction(joinedLiveWrite(ctx, r.decisions.id), txn, current.SchemaContext(), func(live *pmdoc.Node) bool {
					next, took := withoutBlocksFilled(live, dropped)
					if !took {
						return false
					}
					live.Children = next.Children
					withoutAsklessAskAttributes(current.SchemaContext(), live, withAsk)
					return true
				})
				return err
			})
		})
	})
	if errors.Is(err, websocket.ErrNoChanges) || err == nil && len(drop) == 0 {
		if len(r.roomRemovals) == 0 {
			return graphstore.NoEvent, nil
		}
	} else if err != nil {
		return graphstore.NoEvent, err
	}
	event, err := r.writeVersion(ctx, *r.decisions, &r.result.DecisionsVersion, false)
	if err != nil || len(r.roomRemovals) == 0 {
		return event, err
	}
	if event == graphstore.NoEvent {
		return graphstore.NoEvent, fmt.Errorf("the decisions step holds a person's removal of an answered ask from the decisions document of %s, and wrote no version of that document to state it", r.issue)
	}
	for _, ask := range slices.Sorted(maps.Keys(r.roomRemovals)) {
		r.result.Declined = append(r.result.Declined, DeclinedAsk{Ask: ask, Person: r.roomRemovals[ask], Version: r.result.DecisionsVersion})
	}
	return event, nil
}

// kept for one release: decisions-step
func (r *issueRestore) writeSpec(ctx context.Context) (int64, error) {
	// kept for one release: stored-ask-state
	var ids []string
	for _, restore := range r.restores {
		if !restore.joins && !restore.rowless {
			ids = append(ids, restore.row.ID)
		}
	}
	nodes, err := askNodeAnswers(ctx, r.tx, ids)
	if err != nil {
		return graphstore.NoEvent, err
	}
	var added []*pmdoc.Node
	for _, restore := range r.restores {
		if restore.joins {
			continue
		}
		var block *pmdoc.Node
		if restore.rowless {
			block, err = r.movedBlockOf(ctx, restore)
		} else {
			block, err = r.restoredAskBlock(ctx, restore, nodes)
		}
		if err != nil {
			return graphstore.NoEvent, err
		}
		added = append(added, block)
		r.result.Restored = append(r.result.Restored, RestoredAsk{
			Ask: restore.row.ID, Shape: restore.work.Shape, From: restore.from,
			To: restore.address(r.spec), Read: restore.read, NewID: restore.id != restore.work.BlockID,
		})
	}
	for _, converted := range r.sections {
		if converted.fate == fateDecision {
			added = append(added, converted.decision)
		}
	}
	pointers := map[string]bool{}
	if r.decisions != nil {
		pointers[r.decisions.refKey] = true
	}
	var refused error
	var pointerLine string
	var headingAdded bool
	// kept for one release: stored-ask-state
	reads, err := readAskRows(ctx, r.tx, r.spec.id, nil, false)
	if err != nil {
		return graphstore.NoEvent, err
	}
	err = readingAskSources(ctx, r.tx, func() error {
		return r.applyDecisionsStep(ctx, r.spec.id, func(txn *crdt.Transaction, current pmdoc.ValidDocument) error {
			if current.Node() == nil {
				return fmt.Errorf("the spec of %s is outside the Proof schema, so the decisions step cannot write into it", r.issue)
			}
			// kept for one release: stored-ask-state
			withAsk, err := reads.withAsk(current.SchemaContext(), current.Node())
			if err != nil {
				return err
			}
			_, err = rewriteInTransaction(joinedLiveWrite(ctx, r.spec.id), txn, current.SchemaContext(), func(live *pmdoc.Node) bool {
				for _, block := range added {
					id := block.ID()
					if blockIDHeld(live, id) {
						refused = fmt.Errorf("the spec of %s holds block %s already, which the decisions step writes a block under", r.issue, id)
						return false
					}
				}
				changed := r.writePresent(current.SchemaContext(), r.spec.id, live, r.present[r.spec.id], withAsk)
				pointerLine, headingAdded = "", false
				if len(added) > 0 {
					headingAdded = !hasDecisionsPart(live)
					var line *pmdoc.Node
					live.Children, line = withDecisionsPartBlocks(live.Children, added, func(node *pmdoc.Node) bool {
						return isPointerLine(current.SchemaContext(), node, pointers, r.service.origins, joinedLiveWrite(ctx, r.spec.id).wholeRenders())
					})
					if line != nil {
						joinedLiveWrite(ctx, r.spec.id).countWholeRender()
						markdown, err := blockMarkdown(current.SchemaContext(), line)
						if err != nil {
							refused = fmt.Errorf("render the pointer line the decisions step takes out of the spec of %s: %w", r.issue, err)
							return false
						}
						pointerLine = markdown
					}
					changed = true
				}
				return changed
			})
			return err
		})
	})
	if refused != nil {
		return graphstore.NoEvent, refused
	}
	if errors.Is(err, websocket.ErrNoChanges) {
		return graphstore.NoEvent, nil
	}
	if err != nil {
		return graphstore.NoEvent, err
	}
	r.pointerLine, r.headingAdded = pointerLine, headingAdded
	r.creditSectionAuthors(ctx, r.spec.id)
	return r.writeVersion(ctx, r.spec, &r.result.SpecVersion, false)
}

// kept for one release: decisions-step
func (r *issueRestore) creditSectionAuthors(ctx context.Context, document string) {
	write := ledgerFrom(ctx).liveWriteFor(document)
	if write == nil {
		return
	}
	authors := map[string]model.Actor{}
	for _, converted := range r.sections {
		if converted.author.Kind == "" && converted.author.ID == "" {
			continue
		}
		switch {
		case converted.fate == fateDecision && document == r.spec.id:
			if kind, _, proved := graphstore.AuthorOf(converted.author); proved && kind == graphstore.KindSession {
				authors[converted.decisionID] = converted.author
			}
		case converted.fate == fateReading && converted.askDocument.id == document:
			authors[converted.reading.ID()] = converted.author
		}
	}
	mergeInto(&write.carriedAskAuthors, authors)
}

// kept for one release: decisions-step
func (r *issueRestore) writePresent(schema pmdoc.SchemaContext, document string, live *pmdoc.Node, edits *presentEdits, withAsk map[string]bool) bool {
	changed := false
	added := map[string][]string{}
	written := map[string]bool{}
	stored := withoutStoredAskAttributes(schema)
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if !schema.TypeWaitsOnPerson(node.Type) {
			return true
		}
		id := node.ID()
		if edits != nil {
			if shaped := edits.shaped[id]; len(shaped) > 0 {
				held := shapedPointersOf(node)
				var given []string
				for _, pointer := range r.specPointers(shaped) {
					if !slices.Contains(held, pointer) {
						given = append(given, pointer)
					}
				}
				if len(given) > 0 {
					pmdoc.AskOf(node).SetShaped(append(held, given...))
					added[id] = given
					changed = true
				}
			}
			if readings := edits.readings[id]; len(readings) > 0 {
				node.Children = append(node.Children, readings...)
				for _, reading := range readings {
					written[reading.ID()] = true
				}
				changed = true
			}
		}
		strip := stored
		// kept for one release: stored-ask-state
		if withAsk[id] {
			strip = withoutUnkeptAskAttributes
		}
		if strip(node) {
			changed = true
		}
		return true
	})
	r.shapedAdded[document] = added
	r.readingsWritten[document] = written
	return changed
}

// kept for one release: decisions-step
func withoutAsklessAskAttributes(schema pmdoc.SchemaContext, tree *pmdoc.Node, withAsk map[string]bool) bool {
	changed := false
	stored := withoutStoredAskAttributes(schema)
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !schema.TypeWaitsOnPerson(node.Type) {
			return true
		}
		// kept for one release: stored-ask-state
		if withAsk[node.ID()] {
			return true
		}
		if stored(node) {
			changed = true
		}
		return true
	})
	return changed
}

// kept for one release: decisions-step
func (r *issueRestore) refuseUnwrittenReadings() error {
	for _, converted := range r.sections {
		if converted.fate != fateReading || r.restoreOf(converted.ask) != nil {
			continue
		}
		id := converted.reading.ID()
		if !r.readingsWritten[converted.askDocument.id][id] {
			return fmt.Errorf("the decisions step wrote the reading of the section %q of %s into no block: %s holds no ask block %s to take it, so it converts nothing of %s this pass",
				converted.section.title, r.decisions.address, converted.askDocument.address, converted.askBlock, r.issue)
		}
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) writePresentDocuments(ctx context.Context) error {
	for _, id := range slices.Sorted(maps.Keys(r.present)) {
		if id == r.spec.id {
			continue
		}
		document := r.documents[id]
		edits := r.present[id]
		// kept for one release: stored-ask-state
		reads, err := readAskRows(ctx, r.tx, id, nil, false)
		if err != nil {
			return err
		}
		err = readingAskSources(ctx, r.tx, func() error {
			return r.applyDecisionsStep(ctx, id, func(txn *crdt.Transaction, current pmdoc.ValidDocument) error {
				if current.Node() == nil {
					return fmt.Errorf("%s is outside the Proof schema, so the decisions step cannot write into it", document.address)
				}
				// kept for one release: stored-ask-state
				withAsk, err := reads.withAsk(current.SchemaContext(), current.Node())
				if err != nil {
					return err
				}
				_, err = rewriteInTransaction(joinedLiveWrite(ctx, id), txn, current.SchemaContext(), func(live *pmdoc.Node) bool {
					return r.writePresent(current.SchemaContext(), id, live, edits, withAsk)
				})
				return err
			})
		})
		if errors.Is(err, websocket.ErrNoChanges) {
			continue
		}
		if err != nil {
			return err
		}
		var number int
		r.creditSectionAuthors(ctx, id)
		if _, err := r.writeVersion(ctx, document, &number, false); err != nil {
			return err
		}
		if number > 0 {
			r.result.OtherVersions++
		}
	}
	return nil
}

// kept for one release: decisions-step
func blockIDHeld(tree *pmdoc.Node, id string) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == id {
			held = true
		}
		return !held
	})
	return held
}

// kept for one release: decisions-step
func withDecisionsPartBlocks(children, blocks []*pmdoc.Node, pointer func(*pmdoc.Node) bool) ([]*pmdoc.Node, *pmdoc.Node) {
	start, end := decisionsPart(&pmdoc.Node{Type: "doc", Children: children})
	if start < 0 {
		heading := &pmdoc.Node{Type: "heading", Attrs: pmdoc.Attrs{Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(float64(decisionsPartLevel))}},
			Children: []*pmdoc.Node{{Type: "text", Text: decisionsPartTitle}}}
		return append(append(slices.Clone(children), heading), blocks...), nil
	}
	next := slices.Clone(children[:start+1])
	var replaced *pmdoc.Node
	for _, child := range children[start+1 : end] {
		if replaced == nil && pointer(child) {
			replaced = child
			next = append(next, blocks...)
			continue
		}
		next = append(next, child)
	}
	if replaced == nil {
		next = append(next, blocks...)
	}
	return append(next, children[end:]...), replaced
}

// kept for one release: decisions-step
func (r *issueRestore) restoredAskBlock(ctx context.Context, restore *restoredBlock, nodes map[string]askNodeAnswer) (*pmdoc.Node, error) {
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return nil, err
	}
	decided := model.NewAskEditPrevious(restore.row)
	attrs := pmdoc.Attrs{BlockID: pmdoc.Some(restore.id)}
	values := pmdoc.AskOfValues(&attrs.Block)
	values.SetUrgency(pmdoc.AskUrgency(decided.Urgency))
	values.SetMultiple(decided.Multiple)
	shaped, shape, err := r.restoredPointers(ctx, restore)
	if err != nil {
		return nil, err
	}
	restore.shape = shape
	if len(shaped) > 0 {
		values.SetShaped(shaped)
	}
	var readings []*pmdoc.Node
	if restore.moved != nil {
		_, readings = schema.TypedContent(restore.moved)
	}
	readings = append(slices.Clone(readings), restore.readings...)
	kept := func(block *pmdoc.Node) *pmdoc.Node {
		// kept for one release: stored-ask-state
		keptAskState(schema, onItsNode(restore.row, nodes), "")(block)
		return block
	}
	source := restore.held
	if restore.work.Shape == graphcensus.RestoreMoves || source == nil {
		source = restore.moved
	}
	typ, err := restoredBlockType(schema, restore.row.ID, source, restore.indexed)
	if err != nil {
		return nil, err
	}
	if source != nil {
		content, _ := schema.TypedContent(source)
		if block, asks, err := askBlockFrom(schema, typ, attrs, content, readings, decided); err == nil && asks {
			return kept(block), nil
		}
	}
	budget := pmdoc.NewWriteBudget()
	content, err := questionBlocks(schema, normalizeAskQuestion(decided.Question), budget, inlineWithHardBreaks)
	if err != nil {
		return nil, fmt.Errorf("write the question of ask %s: %w", restore.row.ID, err)
	}
	if list, err := editedOptionList(schema, nil, normalizeAskOptions(decided.Options), budget, inlineWithHardBreaks); err != nil {
		return nil, fmt.Errorf("write the options of ask %s: %w", restore.row.ID, err)
	} else if list != nil {
		content = append(content, list)
	}
	block, asks, err := askBlockFrom(schema, typ, attrs, content, readings, decided)
	if err != nil {
		return nil, fmt.Errorf("write the block of ask %s: %w", restore.row.ID, err)
	}
	if !asks {
		return nil, fmt.Errorf("the restored block of ask %s does not read back as the wording its row holds", restore.row.ID)
	}
	return kept(block), nil
}

// kept for one release: decisions-step
func restoredBlockType(schema pmdoc.SchemaContext, ask string, source *pmdoc.Node, indexed string) (string, error) {
	if source != nil {
		return source.Type, nil
	}
	if indexed != "" {
		return indexed, nil
	}
	if !schema.TypeWaitsOnPerson("ask") {
		return "", fmt.Errorf("the restore of ask %s holds no block of it to take its type from, and ask, the type a block built from its row alone takes, does not wait on a person under the installed manifest: the type of its block is unresolved", ask)
	}
	return "ask", nil
}

// kept for one release: decisions-step
func askBlockFrom(schema pmdoc.SchemaContext, typ string, attrs pmdoc.Attrs, content, readings []*pmdoc.Node, decided model.AskEditPrevious) (*pmdoc.Node, bool, error) {
	children := append(slices.Clone(content), readings...)
	attrs.Block = maps.Clone(attrs.Block)
	block, err := parsedTypedBlock(schema, &pmdoc.Node{Type: typ, Attrs: attrs, Children: children})
	if err != nil {
		return nil, false, err
	}
	read, err := parseAskBlockForSchema(schema, block)
	return block, err == nil && read.asks(decided), nil
}

// kept for one release: decisions-step
func (r *issueRestore) restoredPointers(ctx context.Context, restore *restoredBlock) ([]string, restoredShape, error) {
	var pointers []string
	var shape restoredShape
	if restore.held != nil {
		for _, pointer := range shapedPointersOf(restore.held) {
			to, stands, err := r.movedPointer(ctx, pointer)
			if err != nil {
				return nil, restoredShape{}, err
			}
			if !stands {
				to = ""
			}
			if to != pointer {
				if shape.moved == nil {
					shape.moved = map[string]string{}
				}
				shape.moved[pointer] = to
			}
			if to != "" {
				pointers = appendUnique(pointers, to)
			}
		}
	}
	own := len(pointers)
	if restore.moved != nil {
		moved, err := r.movedPointers(ctx, shapedPointersOf(restore.moved))
		if err != nil {
			return nil, restoredShape{}, err
		}
		pointers = appendUnique(pointers, moved...)
	}
	pointers = appendUnique(pointers, r.specPointers(restore.shaped)...)
	shape.added = pointers[own:len(pointers):len(pointers)]
	return pointers, shape, nil
}

// kept for one release: decisions-step
func (r *issueRestore) movedPointers(ctx context.Context, pointers []string) ([]string, error) {
	moved := make([]string, 0, len(pointers))
	for _, pointer := range pointers {
		to, stands, err := r.movedPointer(ctx, pointer)
		if err != nil {
			return nil, err
		}
		if stands {
			moved = appendUnique(moved, to)
		}
	}
	return moved, nil
}

// kept for one release: decisions-step
func (r *issueRestore) movedPointer(ctx context.Context, pointer string) (string, bool, error) {
	if r.decisions == nil {
		return pointer, true, nil
	}
	cited := text.Extract(pointer, r.service.origins)
	if len(cited) != 1 || cited[0].Kind != "block" {
		return pointer, true, nil
	}
	address := text.TargetID(cited[0])
	id, ofDecisions := strings.CutPrefix(address, r.decisions.refKey+"#")
	if !ofDecisions {
		return pointer, true, nil
	}
	if to, taken := r.passMove(address, id); taken {
		return to, to != "", nil
	}
	reached, ok, err := graphstore.MovedTo(ctx, r.tx, address)
	if err != nil || !ok || reached.Ask != "" {
		return "", false, err
	}
	if reached.Address == address {
		return pointer, true, nil
	}
	to, stands := r.blockPointer(reached.Address)
	return to, stands, nil
}

// kept for one release: decisions-step
func (r *issueRestore) passMove(address, id string) (string, bool) {
	for _, restore := range r.restores {
		if restore.from == address {
			return refs.BlockRef(r.spec.address, restore.id), true
		}
	}
	for _, converted := range r.sections {
		if refs.BlockAddress(r.decisions.refKey, converted.section.headingID()) != address {
			continue
		}
		switch converted.fate {
		case fateDecision:
			return refs.BlockRef(r.spec.address, converted.decisionID), true
		case fateReading, fateDropped:
			return refs.BlockRef(converted.askDocument.address, converted.askBlock), true
		}
	}
	return "", r.decisionsDropped[id]
}

// kept for one release: decisions-step
func (r *issueRestore) blockPointer(address string) (string, bool) {
	refKey, id, found := strings.Cut(address, "#")
	if !found {
		return "", false
	}
	for _, document := range r.documents {
		if document.refKey == refKey {
			return refs.BlockRef(document.address, id), true
		}
	}
	return "", false
}

// kept for one release: decisions-step
func (r *issueRestore) movedBlockOf(ctx context.Context, restore *restoredBlock) (*pmdoc.Node, error) {
	schema, err := schemaContextOf(ctx)
	if err != nil {
		return nil, err
	}
	attrs := restore.moved.Attrs
	attrs.Block = maps.Clone(attrs.Block)
	attrs.BlockID = pmdoc.Some(restore.id)
	node := &pmdoc.Node{Type: restore.moved.Type, Attrs: attrs, Children: restore.moved.Children}
	if held := shapedPointersOf(restore.moved); len(held) > 0 {
		pointers, err := r.movedPointers(ctx, held)
		if err != nil {
			return nil, err
		}
		view := pmdoc.AskOf(node)
		view.ClearShaped()
		if len(pointers) > 0 {
			view.SetShaped(pointers)
		}
		restore.shape = restoredShape{added: pointers}
	}
	// kept for one release: stored-ask-state
	blocks, _ := readableAskBlocks(schema, &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{node}})
	read, err := readBlockAsks(ctx, r.tx, r.spec.id, nil, blocks, readCopiedAskSources)
	if err != nil {
		return nil, err
	}
	_, indexed := read.rows[restore.id]
	source, copied := read.sources[restore.id]
	switch {
	// kept for one release: stored-ask-state
	case copied:
		nodes, err := askNodeAnswers(ctx, r.tx, []string{source.ask.ID})
		if err != nil {
			return nil, err
		}
		keptAskState(schema, keptFromItsNode(source.ask, nodes), source.document)(node)
	// kept for one release: stored-ask-state
	case indexed:
		withoutUnkeptAskAttributes(node)
	default:
		withoutStoredAskAttributes(schema)(node)
	}
	return movedAskBlock(schema, node, restore)
}

// kept for one release: decisions-step
func movedAskBlock(schema pmdoc.SchemaContext, node *pmdoc.Node, restore *restoredBlock) (*pmdoc.Node, error) {
	block, err := parsedTypedBlock(schema, node)
	if err != nil {
		return nil, fmt.Errorf("write the ask block %s of the decisions document, which no row names, into the spec: %w", restore.work.BlockID, err)
	}
	return block, nil
}

func newestApproval(ctx context.Context, tx pgx.Tx, artifactID string) (*model.SupersededApproval, error) {
	review, err := NewestReview(ctx, tx, artifactID)
	if err != nil || review == nil || review.State != "approved" {
		return nil, err
	}
	return &model.SupersededApproval{
		ReviewID: review.ID, ApprovedVersion: review.Version, CarriesVersion: review.CarriesVersion,
		ApprovedBy: review.Actor, Kind: review.Kind,
	}, nil
}

// kept for one release: decisions-step
func (r *issueRestore) reportApprovals(ctx context.Context, spec, decisions *model.SupersededApproval) error {
	askRefs := make([]string, 0, len(r.restores))
	nodes := make([]string, 0, len(r.restores))
	var movedRefs, movedNodes []string
	for _, restore := range r.restores {
		if restore.rowless {
			continue
		}
		ask := refs.AskRef(text.Ref{IssueKey: r.issue, ID: restore.row.ID})
		askRefs = append(askRefs, ask)
		nodes = append(nodes, refs.BlockRef(r.spec.address, restore.id))
		if restore.from != "" {
			movedRefs = append(movedRefs, ask)
			movedNodes = append(movedNodes, refs.BlockRef(r.decisions.address, restore.work.BlockID))
		}
	}
	if r.result.SpecVersion > 0 {
		newest, err := NewestReview(ctx, r.tx, r.spec.id)
		if err != nil {
			return err
		}
		switch {
		case newest != nil && newest.State == "approved" && newest.Version == r.result.SpecVersion:
			r.result.SpecApproval = "carried"
		case spec != nil:
			r.result.SpecApproval = "superseded"
			r.result.Superseded = append(r.result.Superseded, DecisionSupersededApproval{
				Document: r.spec.address, Approval: *spec, Asks: askRefs, Nodes: nodes,
			})
		}
	}
	if r.result.DecisionsVersion > 0 && decisions != nil {
		r.result.Superseded = append(r.result.Superseded, DecisionSupersededApproval{
			Document: r.decisions.address, Approval: *decisions, Asks: movedRefs, Nodes: movedNodes,
		})
	}
	return nil
}
