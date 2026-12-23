package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	decisionType = "decision"
	readingType  = "reading"
)

const askRefKind = "ask"

// DecisionSupertag and ReadingSupertag are the supertags of a decision's and a reading's block
// node, their types' own, where every other block's node carries BlockSupertag
// (TypedFacts.supertag).
const (
	DecisionSupertag = decisionType
	ReadingSupertag  = readingType
)

// The ties a decision's node holds and the values it carries, each under its attribute's store
// name (schemanodes.StoreName), beside graphstore.TupleDecidedBy: shaped points at each block of
// the issue the decision shaped, from_ask at the ask it settles, and uncertainty,
// uncertainty_reason and replaced are values no table projects. An ask block's shaped is the
// same kind, stated on the ask's node.
const (
	TupleShaped            = "shaped"
	TupleFromAsk           = "from_ask"
	ValueUncertainty       = "uncertainty"
	ValueUncertaintyReason = "uncertainty_reason"
	ValueReplaced          = "replaced"
)

// The two appends of a person's Keep on a decision's node, each under
// its attribute's store name: kept_by ties the decision to the person who kept it, and
// kept_text_sum holds the decision's text sum at the Keep, a value of its own because a tuple
// holds one far end and nothing beside it. decision_keeps is their projection.
const (
	TupleKeptBy      = "kept_by"
	ValueKeptTextSum = "kept_text_sum"
)

var typedKinds = []string{graphstore.TupleDecidedBy, TupleFromAsk, TupleShaped}

var decisionValues = [...]string{ValueUncertainty, ValueUncertaintyReason, ValueReplaced}

// TypedFacts is what the typed-node pass reads of one version of a document (DecisionFacts): its
// decision, reading and ask blocks, read off the tree the version was rendered from, and what the
// store and the asks rows hold of them. PlanBlocks takes it for the supertag of each node it
// writes, the part_of of each reading and the ties of each decision and ask block, and for the
// typed nodes, their values and their authors it states beside them (indexedFacts), and
// PlanDecisionNodes writes those from it on its own above the deferral bound, so the two passes
// read one version once and agree on what they write. The zero value is a version that holds no
// such block or whose tree did not read back, of which neither pass states a typed fact.
type TypedFacts struct {
	read          bool
	bare          bool
	unread        []model.ArtifactBlock
	document      IndexedVersion
	nodes         []model.ArtifactBlock
	fits          []bool
	supertags     map[string]string
	typed         []string
	decisions     []decisionFact
	readings      []string
	askParents    map[string]string
	askBlocks     map[string]string
	shaped        []Pointer
	ties          []Pointer
	foreign       map[tieKey]struct{}
	serverDecided bool
	decidedBy     map[string]Target
	authored      map[string]model.Actor
	held          map[string]map[string]heldTie
	heldNodes     map[string]heldNode
}

// TypedSources is what the typed-node pass reads of a version from the document service, which
// holds what no row of the store does: who introduced each block, and which ask an ask block shows.
type TypedSources struct {
	Authors func(ids []string) (map[string]model.Actor, error)
	Shown   func(ids []string) (map[string]ShownAsk, error)
}

// ShownAsk is the ask an ask block shows: its id, whether its row names its node, and whether
// that node holds an answer.
type ShownAsk struct {
	ID              string
	Named, Answered bool
}

type heldNode struct {
	supertag, state string
}

type decisionFact struct {
	id     string
	values [len(decisionValues)]*string
}

type tieKey struct {
	block, kind string
	target      Target
}

type heldTie struct {
	toKind, toID string
	asserted     bool
}

// DecisionFacts reads version record of document artifactID for the typed-node pass, through q,
// in the read phase of the write that holds the document's owner lock: record is what the
// version's row says of the pass (IndexedVersion), handed over as the block index takes it, so a
// version whose row is only queued has its writer and its issue all the same; blocks are the
// version's rendered blocks, tree the tree they were rendered from, pointers the version's
// `block[]` values (pmdoc.BlockPointers), of which it keeps the decisions' and the ask blocks'
// shaped, and sources what the document service says of the version's blocks. A version holding
// no decision, reading or ask block, and one with no tree, reads nothing and answers the zero
// facts, bare ones beside the record for the first.
//
// It reads the ask row of each ask block, the ask each ask block holding a reading shows
// (TypedSources.Shown), and, of each decision and reading node, its supertag and state and the
// newest tuple of each value it holds and of its decided_by and its authored_by.
//
// A reading in an ask block stands under the ask the block shows, a person's decision once that
// ask holds an answer: its node is a reading's, its part_of that ask's node. A reading in an ask
// block that shows no ask, or one whose ask holds no answer, which settlement flags (docs'
// flagReadingsWithoutAnswers), is a block like any other until the ask holds an answer.
//
// Whose a decision's tie is, the schema says (pmdoc.BlockTypeAttributes): a relation attribute
// its writer writes - from_ask, of kind `ask` - is read off the tree, and decided_by, an `actor`
// the schema marks `server`, is the server's and never a value from the tree, which a browser
// can put anything in. Its author is read off its node, because markdown never carries it (the
// attribute is never rendered, `markdown: false`): the stored tuple is the one record of who
// decided. A node that holds none takes the author of the write that introduced its block
// (TypedSources.Authors), and only that one, so a later write by another writer, the browser's
// included, moves nothing of it, and a version several people wrote names nobody it cannot tell
// introduced the block. A reading's authored_by follows the same rule.
func DecisionFacts(ctx context.Context, q store.Queryer, artifactID string, record IndexedVersion, blocks []model.ArtifactBlock, tree *pmdoc.Node, pointers []Pointer, sources TypedSources) (TypedFacts, error) {
	if tree == nil {
		return TypedFacts{}, nil
	}
	if !HoldsTypedBlocks(blocks) {
		return TypedFacts{bare: true, unread: blocks, document: record}, nil
	}
	nodes, _, _ := uniqueBlocks(blocks)
	fits, _ := blockFits(record.RefKey, nodes)
	facts := TypedFacts{
		read: true, document: record, nodes: nodes, fits: fits,
		supertags: map[string]string{}, askBlocks: map[string]string{},
	}
	types := make(map[string]string, len(nodes))
	for _, node := range nodes {
		types[node.ID] = node.Type
	}
	decisionAttributes, _ := pmdoc.BlockTypeAttributes(decisionType)
	facts.serverDecided = decisionAttributes.Get(graphstore.TupleDecidedBy).Server
	type heldReading struct{ id, holder, holderType string }
	var readings []heldReading
	var readingAsks []string
	seen := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != decisionType && !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		id := TypedBlockID(node)
		if _, repeated := seen[id]; repeated || id == "" || types[id] != node.Type {
			return true
		}
		seen[id] = struct{}{}
		if node.Type == decisionType {
			facts.decisions = append(facts.decisions, decisionOf(id, node))
			facts.ties = append(facts.ties, writtenTies(id, node, decisionAttributes)...)
		} else {
			facts.askBlocks[id] = ""
		}
		_, admitted := pmdoc.TypedContent(node)
		holds := false
		for _, child := range admitted {
			reading := TypedBlockID(child)
			if _, repeated := seen[reading]; child.Type != readingType || repeated || reading == "" || types[reading] != readingType {
				continue
			}
			seen[reading] = struct{}{}
			readings = append(readings, heldReading{id: reading, holder: id, holderType: node.Type})
			holds = true
		}
		if holds && pmdoc.TypeWaitsOnPerson(node.Type) {
			readingAsks = append(readingAsks, id)
		}
		return true
	})
	for _, pointer := range pointers {
		if pointer.Kind != TupleShaped || (pointer.BlockType != decisionType && !pmdoc.TypeWaitsOnPerson(pointer.BlockType)) {
			continue
		}
		facts.shaped = append(facts.shaped, pointer)
	}
	named, err := namedAskRows(ctx, q, artifactID, facts.askBlocks)
	if err != nil {
		return TypedFacts{}, err
	}
	maps.Copy(facts.askBlocks, named)
	var shown map[string]ShownAsk
	if len(readingAsks) > 0 && sources.Shown != nil {
		if shown, err = sources.Shown(readingAsks); err != nil {
			return TypedFacts{}, err
		}
	}
	for _, decision := range facts.decisions {
		facts.supertags[decision.id] = decisionType
	}
	for _, reading := range readings {
		if pmdoc.TypeWaitsOnPerson(reading.holderType) {
			ask, shows := shown[reading.holder]
			if !shows || !ask.Answered {
				continue
			}
			if ask.Named {
				if facts.askParents == nil {
					facts.askParents = map[string]string{}
				}
				facts.askParents[reading.id] = ask.ID
			}
		}
		facts.supertags[reading.id] = readingType
		facts.readings = append(facts.readings, reading.id)
	}
	for _, node := range nodes {
		if _, typed := facts.supertags[node.ID]; typed {
			facts.typed = append(facts.typed, node.ID)
		}
	}
	facts.foreign = foreignTies(record.Issue, facts.shaped, facts.ties)
	if err := facts.readHeld(ctx, q, sources); err != nil {
		return TypedFacts{}, err
	}
	return facts, nil
}

// HoldsTypedBlocks reports whether blocks hold a block the typed-node pass reads: a decision, a
// reading or an ask.
func HoldsTypedBlocks(blocks []model.ArtifactBlock) bool {
	for _, block := range blocks {
		if block.Type == decisionType || block.Type == readingType || pmdoc.TypeWaitsOnPerson(block.Type) {
			return true
		}
	}
	return false
}

// DecisionWords is a decision's own words, the text its text sum covers: decision, a decision
// block node, rendered alone with the readings it closes with left out
// (pmdoc.TypedContent). A reading never changes the decision it reads, so the decision's words,
// and the sum a Keep records over them, are the same whether readings hang under it or not. The
// attributes a markdown rendering never carries - decided_by, kept_by, kept_text_sum - are none
// of its words.
func DecisionWords(decision *pmdoc.Node) (string, error) {
	content, _ := pmdoc.TypedContent(decision)
	own := *decision
	own.Children = content
	return pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{&own}})
}

// TypedBlockID is a typed block's id as the block index keys it (storedBlockID).
func TypedBlockID(node *pmdoc.Node) string {
	return storedBlockID(node.ID())
}

func decisionOf(id string, node *pmdoc.Node) decisionFact {
	fact := decisionFact{id: id}
	for index, name := range decisionValues {
		switch value := node.Attrs.Block[name].(type) {
		case string:
			if value != "" {
				fact.values[index] = &value
			}
		case bool:
			if value {
				held := "true"
				fact.values[index] = &held
			}
		}
	}
	return fact
}

func writtenTies(id string, node *pmdoc.Node, attributes pmdoc.BlockAttributes) []Pointer {
	var ties []Pointer
	for _, attribute := range attributes {
		written, _ := node.Attrs.Block[attribute.Name].(string)
		if attribute.Server || written == "" {
			continue
		}
		switch attribute.Kind {
		case pmdoc.BlockAttributeAsk:
			if ref, ok := text.ParseRef(written, text.Origins{}); ok && ref.Kind == askRefKind {
				ties = append(ties, Pointer{Block: id, BlockType: decisionType, Kind: attribute.Name, Target: ref})
			}
		case pmdoc.BlockAttributeActor:
			ties = append(ties, Pointer{Block: id, BlockType: decisionType, Kind: attribute.Name,
				Target: text.Ref{Kind: graphstore.KindPerson, ID: model.CanonicalLogin(written)}})
		}
	}
	return ties
}

func foreignTies(issue string, ties ...[]Pointer) map[tieKey]struct{} {
	if issue == "" {
		return nil
	}
	var foreign map[tieKey]struct{}
	for _, held := range ties {
		for _, tie := range held {
			named := tie.Target.IssueKey
			if named == "" {
				named = tie.Target.Project
			}
			if named == "" || named == issue {
				continue
			}
			target, _ := TargetOf(tie.Target)
			if foreign == nil {
				foreign = map[tieKey]struct{}{}
			}
			foreign[tieKey{block: tie.Block, kind: tie.Kind, target: target}] = struct{}{}
		}
	}
	return foreign
}

func namedAskRows(ctx context.Context, q store.Queryer, artifactID string, blocks map[string]string) (map[string]string, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(blocks))
	for id := range blocks {
		ids = append(ids, id)
	}
	rows, err := q.Query(ctx, `
		select k.block_id, k.id::text from asks k
		where k.block_artifact_id = $1 and k.block_id = any($2::text[])
		  and k.node_kind is not null and k.node_address is not null
	`, artifactID, ids)
	if err != nil {
		return nil, fmt.Errorf("read the asks of the ask blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	found := make(map[string]string, len(ids))
	for rows.Next() {
		var block, ask string
		if err := rows.Scan(&block, &ask); err != nil {
			return nil, fmt.Errorf("scan the ask of an ask block of %s: %w", artifactID, err)
		}
		found[block] = ask
	}
	return found, rows.Err()
}

// DecisionIndexing is the typed-node pass over a version whose blocks its write leaves to the
// block-index reconciliation (PlanDecisionNodes): planned in the write's read phase, against what
// the document's block index holds, and written by Queue in its write phase.
type DecisionIndexing struct {
	artifactID string
	version    int
	blocks     BlockIndexing
	held       BlockIndex
	stated     graphstore.Uncaused
}

// PlanDecisionNodes plans the typed-node pass over version `version` of document artifactID,
// written at versionAt, above the deferral bound (docs.IndexDocumentReferences), where no block
// index runs in the request: facts are what DecisionFacts read of the version, and index what the
// document's block index holds, one ReadBlockIndex read or the Held of the transaction's own
// earlier indexing of the document that is not written yet. The plan reads through q, in the read
// phase of the write that holds the document's owner lock, and Queue writes it in that write's
// write phase. beside is what the caller states under the same event (PlanBlocks' beside): its
// nodes go in the pass's own node write and its tuples among the pass's facts.
//
// It writes the node of a decision or a reading wherever the store does not hold it as the
// version leaves it - under another supertag, gone, or not at all - with its type's supertag, the
// same node PlanBlocks writes (blockNode), its values and its author (typedValues), and does for
// its own blocks alone what the block index would: it states the part_of of each decision and
// reading where the store places it elsewhere (planBlockParents), reconciles the rows of its own
// kinds held by its own blocks and by every block whose rows of those kinds the index holds
// (typedScope, pairScope.holding), so the ties of a decision or an ask block the version removed
// or retyped leave with their rows, the shaped of an ask block out of the ask's node, and deletes
// no row of another kind, and it states each decision and reading node the store places in the
// document that the version no longer holds as one (unheldTypedNodes): gone where the version
// holds no such block, and a node of the supertag block where it holds the block under another
// type. So a decision a deferred version removes leaves the Decisions read in that version's
// transaction. The block-index reconciliation indexes the document later with the same facts, and
// its pairs hold these same ties, so it moves none of them
// (TestTheReconcilerMovesNoRowTheTypedPassWrote). Bare facts, of a version holding no typed block,
// state the nodes it no longer holds as one and drop the rows of those kinds the index holds.
func PlanDecisionNodes(ctx context.Context, q store.Queryer, index BlockIndex, artifactID string, version int, versionAt time.Time, facts TypedFacts, beside graphstore.Uncaused) (DecisionIndexing, error) {
	plan := DecisionIndexing{artifactID: artifactID, version: version, held: index}
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	switch {
	case facts.read:
		document := facts.document
		refKey := document.RefKey
		for _, id := range facts.typed {
			if !blockIDFits(refKey, id) {
				continue
			}
			address := blockNodeAddress(refKey, id)
			if held, holds := facts.heldNodes[address]; holds && held.supertag == facts.supertags[id] && held.state != graphstore.StateGone {
				continue
			}
			nodes = append(nodes, blockNode(address, document, versionAt, graphstore.StateLive, facts.supertags[id], false))
		}
		unheld, err := unheldTypedNodes(ctx, q, artifactID, document, versionAt, facts.nodes, facts.supertags)
		if err != nil {
			return DecisionIndexing{}, err
		}
		authors, values := facts.typedValues(versionAt)
		nodes, tuples = slices.Concat(nodes, unheld, authors), values
	case facts.bare:
		blocks, _, _ := uniqueBlocks(facts.unread)
		unheld, err := unheldTypedNodes(ctx, q, artifactID, facts.document, versionAt, blocks, nil)
		if err != nil {
			return DecisionIndexing{}, err
		}
		nodes = unheld
	}
	plan.stated = graphstore.PlanUncaused(append(nodes, unwritten(beside.Nodes, nodes)...), tuples)
	if facts.read || facts.bare {
		if err := plan.planTies(ctx, q, index, facts, versionAt); err != nil {
			return DecisionIndexing{}, err
		}
	}
	plan.stated.Tuples = append(plan.stated.Tuples, beside.Tuples...)
	return plan, nil
}

func (d *DecisionIndexing) planTies(ctx context.Context, q store.Queryer, index BlockIndex, facts TypedFacts, versionAt time.Time) error {
	scope := facts.typedScope().holding(index)
	if !facts.read && len(scope.blocks) == 0 {
		return nil
	}
	writer := facts.document.Writer
	d.blocks = BlockIndexing{
		artifactID: d.artifactID, refKey: facts.document.RefKey, version: d.version, versionAt: versionAt,
		form: versions.HeadForm, pairs: facts.typedPairs(), scope: scope,
	}
	only := make(map[string]struct{}, len(facts.typed))
	for _, id := range facts.typed {
		only[id] = struct{}{}
	}
	parents, placed, err := d.blocks.planBlockParents(ctx, q, index, facts.nodes, facts.fits, facts.askParents, only, writer)
	if err != nil {
		return err
	}
	d.stated.Tuples = append(d.stated.Tuples, parents...)
	links, held, err := d.blocks.planBlockRefs(ctx, q, index, writer)
	if err != nil {
		return err
	}
	d.stated.Tuples = append(d.stated.Tuples, links...)
	blocks := index.blocks
	if len(d.blocks.placedIDs) > 0 {
		blocks = maps.Clone(index.blocks)
		for _, id := range d.blocks.placedIDs {
			if row, stored := blocks[id]; stored {
				row.node = blockNodeAddress(d.blocks.refKey, id)
				blocks[id] = row
			}
		}
	}
	d.held = BlockIndex{blocks: blocks, respellable: index.respellable, links: held, stand: index.stand, placed: placed}
	return nil
}

// Moved is the targets whose counts the ties the pass reconciles move: those of the rows it
// inserts or deletes, of those whose block types it changes and of those whose node it moves.
func (d DecisionIndexing) Moved() []Target {
	return d.blocks.moved
}

// Stated is what the pass states in the node and tuple store, held for the event that records the
// version: the caller hands it to graphstore.QueueCaused right after that event, in the same write
// phase.
func (d DecisionIndexing) Stated() graphstore.Uncaused {
	return d.stated
}

// Held is what the document's block index holds once the pass is written.
func (d DecisionIndexing) Held() BlockIndex {
	return d.held
}

// Queue queues the pass's writes on a write phase's batch, which its caller runs in the
// transaction holding the document's owner lock: the nodes it states (graphstore.QueueNodes),
// then the projection of its blocks' parents and the reconcile of its ties' rows, each of which
// names a node that write wrote or the store holds.
func (d DecisionIndexing) Queue(batch *store.WriteBatch) error {
	graphstore.QueueNodes(batch, d.stated)
	if d.blocks.scope == nil {
		return nil
	}
	d.blocks.queueBlockParents(batch)
	d.blocks.queueBlockRefs(batch)
	return nil
}

func unheldTypedNodes(ctx context.Context, q store.Queryer, artifactID string, document IndexedVersion, versionAt time.Time, blocks []model.ArtifactBlock, supertags map[string]string) ([]graphstore.Node, error) {
	refKey := document.RefKey
	rows, err := q.Query(ctx, `
		with candidates as (
			select d.node_address as id from document_blocks d
			where d.artifact_id = $1::uuid and d.node_kind = $3 and d.type = any($4::text[])
			union
			select part.from_id from (`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = 'artifact' and t.to_id = $2 and t.kind = '`+graphstore.TuplePartOf+`'`)+`) part
			where part.asserted and part.from_kind = $3
			union
			select r.node_address from block_refs r where r.artifact_id = $1::uuid and r.node_kind = $3
		),
		typed as (
			select node.id, node.supertag from candidates c
			cross join lateral (
				select g.id, g.supertag from graph_nodes g
				where g.kind = $3 and g.id = c.id and g.state <> $5 and g.supertag = any($4::text[])
				offset 0
			) node
		),
		holders as (
			select $3::text as kind, id from typed where supertag = $6
			union all
			select $7::text, q.id::text from asks q where q.block_artifact_id = $1::uuid
		)
		select id, supertag from typed
		union
		select node.id, node.supertag from holders h
		cross join lateral (`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = h.kind and t.to_id = h.id and t.kind = '`+graphstore.TuplePartOf+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`) part
		cross join lateral (
			select g.id, g.supertag from graph_nodes g
			where g.kind = $3 and g.id = part.from_id and g.state <> $5 and g.supertag = $8
			offset 0
		) node
		where part.asserted and part.from_kind = $3
	`, artifactID, refKey, BlockNodeKind, []string{DecisionSupertag, ReadingSupertag}, graphstore.StateGone,
		DecisionSupertag, graphstore.KindAsk, ReadingSupertag)
	if err != nil {
		return nil, fmt.Errorf("read the decisions and readings the store places in %s: %w", refKey, err)
	}
	held := map[string]string{}
	for rows.Next() {
		var address, supertag string
		if err := rows.Scan(&address, &supertag); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a decision or a reading the store places in %s: %w", refKey, err)
		}
		if strings.HasPrefix(address, refKey+"#") {
			held[address] = supertag
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions and readings the store places in %s: %w", refKey, err)
	}
	if len(held) == 0 {
		return nil, nil
	}
	present := make(map[string]string, len(blocks))
	for _, block := range blocks {
		if blockIDFits(refKey, block.ID) {
			present[blockNodeAddress(refKey, block.ID)] = block.ID
		}
	}
	var nodes []graphstore.Node
	for _, address := range slices.Sorted(maps.Keys(held)) {
		id, holds := present[address]
		switch {
		case !holds:
			nodes = append(nodes, blockNode(address, document, versionAt, graphstore.StateGone, held[address], false))
		case supertags[id] == "":
			nodes = append(nodes, blockNode(address, document, versionAt, graphstore.StateLive, BlockSupertag, false))
		}
	}
	return nodes, nil
}

// OpenedAskTies is the shaped ties of the ask blocks whose asks a settlement opened, which no
// index of their version states (PlanOpenedAskTies): planned in the settlement's read phase and
// written by Queue in its write phase.
type OpenedAskTies struct {
	blocks BlockIndexing
	held   BlockIndex
	moved  map[string][]Target
	stated graphstore.Uncaused
}

// PlanOpenedAskTies plans the shaped ties of the ask blocks of version `version` of document
// artifactID whose asks the calling transaction opened, in the read phase of the write that holds
// the document's owner lock: facts are what DecisionFacts read of the version, index what the
// document's block index holds (one ReadBlockIndex read, or the Held of the transaction's own
// earlier indexing of it), and opened each such block with the id of the ask opened for it, whose
// node the transaction writes before these rows. An ask block's shaped hangs on the ask's node
// (TypedFacts.pairs), so a block whose ask no row held when its version was indexed had none of
// its ties written then, and neither has the version the settlement that opens the ask writes:
// that version's index reads the asks table (namedAskRows) before the write phase has written the
// row the settlement queued. The settlement writes them here, beside their rows, whether or not it
// writes a version (docs' writeOpenedAskTies). The ask a block's ties hang on is the one opened
// names, since the row that names it may be one this transaction has queued and not written, which
// no read of the asks answers yet. It reconciles the shaped rows of those blocks alone, in one
// reconcile, from the same pairs the block index reconciles, so the document's next index moves
// none of them.
//
// Moved answers, by block, the targets whose counts that block's rows moved, which the
// ask.opened that records its ask names: an opened block held no shaped row before, since its
// pairs had no ask's node to hang on, so each moved target is one its own pairs reach. Stated
// answers what it states, held for those events. The reconcile takes the head schema's form
// (versions.HeadForm), which any read of a stored version it makes goes through, as docs'
// planBlockIndex does: only the server's settlement plans it (docs' writeOpenedAskTies), and the
// server serves a migrated database.
func PlanOpenedAskTies(ctx context.Context, q store.Queryer, index BlockIndex, artifactID string, version int, at time.Time, facts TypedFacts, opened map[string]string) (OpenedAskTies, error) {
	plan := OpenedAskTies{held: index}
	if !facts.read || len(opened) == 0 {
		return plan, nil
	}
	facts.askBlocks = maps.Clone(facts.askBlocks)
	own := make(map[string]struct{}, len(opened))
	for block, ask := range opened {
		if _, onAsk := facts.askBlocks[block]; onAsk {
			facts.askBlocks[block] = ask
			own[block] = struct{}{}
		}
	}
	if len(own) == 0 {
		return plan, nil
	}
	var pairs []blockPair
	for _, pair := range facts.typedPairs() {
		if _, mine := own[pair.blockID]; mine && pair.kind == TupleShaped {
			pairs = append(pairs, pair)
		}
	}
	plan.blocks = BlockIndexing{
		artifactID: artifactID, refKey: facts.document.RefKey, version: version, versionAt: at, form: versions.HeadForm,
		pairs: pairs, scope: &pairScope{kinds: []string{TupleShaped}, blocks: slices.Sorted(maps.Keys(own))},
	}
	tuples, held, err := plan.blocks.planBlockRefs(ctx, q, index, facts.document.Writer)
	if err != nil {
		return OpenedAskTies{}, err
	}
	plan.stated = graphstore.Uncaused{Tuples: tuples}
	plan.held = BlockIndex{blocks: index.blocks, respellable: index.respellable, links: held, stand: index.stand, placed: index.placed}
	reached := make(map[Target]struct{}, len(plan.blocks.moved))
	for _, target := range plan.blocks.moved {
		reached[target] = struct{}{}
	}
	plan.moved = map[string][]Target{}
	for _, pair := range pairs {
		if _, movedIt := reached[pair.target]; movedIt && !slices.Contains(plan.moved[pair.blockID], pair.target) {
			plan.moved[pair.blockID] = append(plan.moved[pair.blockID], pair.target)
		}
	}
	return plan, nil
}

// Moved is, by opened block, the targets whose counts that block's rows moved.
func (o OpenedAskTies) Moved() map[string][]Target {
	return o.moved
}

// Stated is what the ties state in the node and tuple store, tuples alone, each on its ask's node
// and held for the ask.opened that records that ask.
func (o OpenedAskTies) Stated() graphstore.Uncaused {
	return o.stated
}

// Held is what the document's block index holds once the ties are written.
func (o OpenedAskTies) Held() BlockIndex {
	return o.held
}

// Queue queues the reconcile of the opened blocks' shaped rows on a write phase's batch, after
// the statements that write the asks' nodes, which those rows name.
func (o OpenedAskTies) Queue(batch *store.WriteBatch) error {
	if o.blocks.scope == nil {
		return nil
	}
	o.blocks.queueBlockRefs(batch)
	return nil
}

func valueTuple(address, kind, value string, at time.Time, writer model.Actor, asserted bool) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: BlockNodeKind, FromID: address, Kind: kind,
		ToKind: graphstore.KindValue, ToID: value,
		At: at, Who: writer, Asserted: asserted,
	}
}
