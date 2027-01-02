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

const (
	DecisionSupertag = decisionType
	ReadingSupertag  = readingType
)

const (
	ValueUncertainty       = "uncertainty"
	ValueUncertaintyReason = "uncertainty_reason"
	ValueReplaced          = "replaced"
)

var typedKinds = []string{graphstore.TupleDecidedBy, graphstore.TupleFromAsk, graphstore.TupleShaped}

var typedSupertags = []string{DecisionSupertag, ReadingSupertag}

var decisionValues = [...]string{ValueUncertainty, ValueUncertaintyReason, ValueReplaced}

type TypedFacts struct {
	read          bool
	bare          bool
	unread        []pmdoc.BlockOffset
	document      IndexedVersion
	nodes         versionNodes
	types         map[string]graphstore.NodeType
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

type TypedSources struct {
	Authors func(ids []string) (map[string]model.Actor, error)
	Shown   func(ids []string) (map[string]ShownAsk, error)
}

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
	block  string
	kind   graphstore.LinkKind
	target Target
}

type heldTie struct {
	toKind, toID string
	asserted     bool
}

func DecisionFacts(ctx context.Context, q store.Queryer, artifactID string, record IndexedVersion, blocks []pmdoc.BlockOffset, tree *pmdoc.Node, pointers []Pointer, sources TypedSources) (TypedFacts, error) {
	if tree == nil {
		return TypedFacts{}, nil
	}
	if !HoldsTypedBlocks(blocks) {
		return TypedFacts{bare: true, unread: blocks, document: record}, nil
	}
	nodes := versionNodes{blocks: blocks, refKey: record.RefKey, repeated: repeatedBlockIDs(blocks)}
	facts := TypedFacts{
		read: true, document: record, nodes: nodes,
		types: map[string]graphstore.NodeType{}, askBlocks: map[string]string{},
	}
	types := typedBlockTypes(nodes)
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
		if pointer.Kind != graphstore.LinkShaped || (pointer.BlockType != decisionType && !pmdoc.TypeWaitsOnPerson(pointer.BlockType)) {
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
		facts.types[decision.id] = graphstore.TypeDecision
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
		facts.types[reading.id] = graphstore.TypeReading
		facts.readings = append(facts.readings, reading.id)
	}
	for position, block := range nodes.blocks {
		if _, typed := facts.types[block.ID]; typed && nodes.node(position) {
			facts.typed = append(facts.typed, block.ID)
		}
	}
	facts.foreign = foreignTies(record.Issue, facts.shaped, facts.ties)
	if err := facts.readHeld(ctx, q, sources); err != nil {
		return TypedFacts{}, err
	}
	return facts, nil
}

func typedBlockTypes(nodes versionNodes) map[string]string {
	types := map[string]string{}
	for position, block := range nodes.blocks {
		if typedBlockType(block.Type) && nodes.node(position) {
			types[block.ID] = block.Type
		}
	}
	return types
}

func typedBlockType(typ string) bool {
	return typ == decisionType || typ == readingType || pmdoc.TypeWaitsOnPerson(typ)
}

func HoldsTypedBlocks(blocks []pmdoc.BlockOffset) bool {
	for _, block := range blocks {
		if typedBlockType(block.Type) {
			return true
		}
	}
	return false
}

func DecisionWords(decision *pmdoc.Node) (string, error) {
	content, _ := pmdoc.TypedContent(decision)
	own := *decision
	own.Children = content
	return pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{&own}})
}

// ReadingWords is a reading's own words. whole is the stored text of the reading's block, with the
// prefix of the containers it stands in taken off each line after its first; its words are the lines
// between its opening fence and the fence that closes it, without the blank lines at either end,
// joined by line feeds alone. A line of colons closes the fence as the parser reads one: indented
// fewer than four columns (pmdoc's typed directive). A text whose first line opens no typed block is
// its own words, and one whose last line closes no fence keeps each line after its opening fence.
func ReadingWords(whole string) string {
	opening, rest, found := strings.Cut(whole, "\n")
	opening = strings.TrimLeft(strings.TrimSuffix(opening, "\r"), " ")
	if _, _, typed := pmdoc.ParseTypedDirectiveOpen(opening); !typed {
		return whole
	}
	if !found {
		return ""
	}
	lines := strings.Split(rest, "\n")
	for at, line := range lines {
		lines[at] = strings.TrimSuffix(line, "\r")
	}
	lines = withoutBlankLast(lines)
	if last := len(lines) - 1; last >= 0 && closesFence(lines[last], text.ColonRun(opening)) {
		lines = withoutBlankLast(lines[:last])
	}
	for len(lines) > 0 && blankLine(lines[0]) {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}

func closesFence(line string, fence int) bool {
	return indentColumns(line) < 4 && text.ClosingColons(line) >= fence
}

func indentColumns(line string) int {
	columns := 0
	for _, char := range []byte(line) {
		switch char {
		case ' ':
			columns++
		case '\t':
			columns += 4 - columns%4
		default:
			return columns
		}
	}
	return columns
}

func withoutBlankLast(lines []string) []string {
	for len(lines) > 0 && blankLine(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func blankLine(line string) bool {
	return strings.Trim(line, " \t") == ""
}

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

var tieTargets = map[pmdoc.BlockAttributeKind]func(written string) (text.Ref, bool){
	pmdoc.BlockAttributeAsk: func(written string) (text.Ref, bool) {
		ref, ok := text.ParseRef(written, text.Origins{})
		return ref, ok && ref.Kind == askRefKind
	},
	pmdoc.BlockAttributeActor: func(written string) (text.Ref, bool) {
		return text.Ref{Kind: graphstore.KindPerson, ID: model.CanonicalLogin(written)}, true
	},
}

// TieFields are the fields of a decision, whose attributes these are, that name an ask or a person
// and that its writer fills. Each makes a link of the decision's node, whose kind is the field's name.
func TieFields(attributes pmdoc.BlockAttributes) pmdoc.BlockAttributes {
	return slices.DeleteFunc(slices.Clone(attributes), func(attribute pmdoc.BlockAttribute) bool {
		return attribute.Server || tieTargets[attribute.Kind] == nil
	})
}

func writtenTies(id string, node *pmdoc.Node, attributes pmdoc.BlockAttributes) []Pointer {
	var ties []Pointer
	for _, attribute := range TieFields(attributes) {
		written, _ := node.Attrs.Block[attribute.Name].(string)
		if written == "" {
			continue
		}
		if target, ok := tieTargets[attribute.Kind](written); ok {
			ties = append(ties, Pointer{Block: id, BlockType: decisionType, Kind: graphstore.SchemaLink(attribute.Name), Target: target})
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

type DecisionIndexing struct {
	artifactID string
	version    int
	blocks     BlockIndexing
	held       BlockIndex
	stated     graphstore.Uncaused
}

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
			if held, holds := facts.heldNodes[address]; holds && held.supertag == facts.types[id].Supertag() && held.state != graphstore.StateGone {
				continue
			}
			nodes = append(nodes, blockNode(address, document, versionAt, graphstore.StateLive, facts.types[id], false))
		}
		unheld, err := unheldTypedNodes(ctx, q, artifactID, document, versionAt, facts.nodes, facts.types)
		if err != nil {
			return DecisionIndexing{}, err
		}
		authors, values := facts.typedValues(versionAt)
		nodes, tuples = slices.Concat(nodes, unheld, authors), values
	case facts.bare:
		blocks := versionNodes{blocks: facts.unread, refKey: facts.document.RefKey, repeated: repeatedBlockIDs(facts.unread)}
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
	parents, placed, err := d.blocks.planBlockParents(ctx, q, index, facts.nodes, facts.askParents, only, writer)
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
		if blocks == nil {
			blocks = make(map[string]storedBlock, len(d.blocks.placedIDs))
		}
		for _, id := range d.blocks.placedIDs {
			if row, stored := blocks[id]; stored || index.partial {
				row.node = blockNodeAddress(d.blocks.refKey, id)
				blocks[id] = row
			}
		}
		d.blocks.numberHeld(blocks)
	}
	d.held = BlockIndex{blocks: blocks, respellable: index.respellable, links: held, stand: index.stand, placed: placed, partial: index.partial}
	return nil
}

func (d DecisionIndexing) Moved() []Target {
	return d.blocks.moved
}

func (d DecisionIndexing) Stated() graphstore.Uncaused {
	return d.stated
}

func (d DecisionIndexing) Held() BlockIndex {
	return d.held
}

func (d DecisionIndexing) Queue(batch *store.WriteBatch) error {
	graphstore.QueueNodes(batch, d.stated)
	if d.blocks.scope == nil {
		return nil
	}
	d.blocks.queueBlockParents(batch)
	d.blocks.queueBlockRefs(batch)
	return nil
}

func unheldTypedNodes(ctx context.Context, q store.Queryer, artifactID string, document IndexedVersion, versionAt time.Time, version versionNodes, types map[string]graphstore.NodeType) ([]graphstore.Node, error) {
	refKey := document.RefKey
	prefix := refKey + "#"
	typed := store.QuoteLiterals(typedSupertags)
	rows, err := q.Query(ctx, `
		with typed as materialized (
			select node.id, node.supertag from graph_nodes node
			where node.kind = '`+BlockNodeKind+`' and node.supertag in (`+typed+`) and node.state <> '`+graphstore.StateGone+`'
			and node.id ~>=~ ($2::text || '#') and node.id ~<~ ($2::text || '$')
			and exists (
				select 1 from document_blocks d
				where d.node_kind = '`+BlockNodeKind+`' and d.node_address = node.id and d.artifact_id = $1::uuid and d.type in (`+typed+`)
				union all
				select 1 from block_refs r
				where r.node_kind = '`+BlockNodeKind+`' and r.node_address = node.id and r.artifact_id = $1::uuid
				union all
				select 1 from (`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = node.id and t.to_kind = 'artifact' and t.to_id = $2 and t.kind = '`+graphstore.TuplePartOf+`'`)+`) part
				where part.asserted
			)
		),
		holders as (
			select '`+BlockNodeKind+`' as kind, id from typed where supertag = '`+DecisionSupertag+`'
			union all
			select '`+graphstore.KindAsk+`', q.id::text from asks q where q.block_artifact_id = $1::uuid
		)
		select id, supertag from typed
		union
		select node.id, node.supertag from holders h
		cross join lateral (`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = h.kind and t.to_id = h.id and t.kind = '`+graphstore.TuplePartOf+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`) part
		cross join lateral (
			select g.id, g.supertag from graph_nodes g
			where g.kind = '`+BlockNodeKind+`' and g.id = part.from_id and g.state <> '`+graphstore.StateGone+`' and g.supertag = '`+ReadingSupertag+`'
			offset 0
		) node
		where part.asserted and part.from_kind = '`+BlockNodeKind+`'
	`, artifactID, refKey)
	if err != nil {
		return nil, fmt.Errorf("read the decisions and readings the store places in %s: %w", refKey, err)
	}
	held := map[string]graphstore.NodeType{}
	for rows.Next() {
		var address, supertag string
		if err := rows.Scan(&address, &supertag); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a decision or a reading the store places in %s: %w", refKey, err)
		}
		if !strings.HasPrefix(address, prefix) {
			continue
		}
		nodeType, declared := graphstore.DeclaredType(BlockNodeKind, supertag)
		if !declared {
			rows.Close()
			return nil, fmt.Errorf("the store places %s in %s with the undeclared type %q", address, refKey, supertag)
		}
		held[address] = nodeType
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions and readings the store places in %s: %w", refKey, err)
	}
	if len(held) == 0 {
		return nil, nil
	}
	present := make(map[string]string, len(version.blocks))
	for position, block := range version.blocks {
		if version.node(position) && blockIDFits(refKey, block.ID) {
			present[blockNodeAddress(refKey, block.ID)] = block.ID
		}
	}
	var nodes []graphstore.Node
	for _, address := range slices.Sorted(maps.Keys(held)) {
		id, holds := present[address]
		switch {
		case !holds:
			nodes = append(nodes, blockNode(address, document, versionAt, graphstore.StateGone, held[address], false))
		default:
			if _, typed := types[id]; !typed {
				nodes = append(nodes, blockNode(address, document, versionAt, graphstore.StateLive, graphstore.TypeBlock, false))
			}
		}
	}
	return nodes, nil
}

type OpenedAskTies struct {
	blocks BlockIndexing
	held   BlockIndex
	moved  map[string][]Target
	stated graphstore.Uncaused
}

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
		if _, mine := own[pair.blockID]; mine && pair.kind == graphstore.LinkShaped {
			pairs = append(pairs, pair)
		}
	}
	plan.blocks = BlockIndexing{
		artifactID: artifactID, refKey: facts.document.RefKey, version: version, versionAt: at, form: versions.HeadForm,
		pairs: pairs, scope: &pairScope{kinds: []string{graphstore.TupleShaped}, blocks: slices.Sorted(maps.Keys(own))},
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

func (o OpenedAskTies) Moved() map[string][]Target {
	return o.moved
}

func (o OpenedAskTies) Stated() graphstore.Uncaused {
	return o.stated
}

func (o OpenedAskTies) Held() BlockIndex {
	return o.held
}

func (o OpenedAskTies) Queue(batch *store.WriteBatch) error {
	if o.blocks.scope == nil {
		return nil
	}
	o.blocks.queueBlockRefs(batch)
	return nil
}

type QuestionCitations struct {
	blocks BlockIndexing
	held   BlockIndex
	stated graphstore.Uncaused
}

func PlanQuestionCitations(ctx context.Context, q store.Queryer, index BlockIndex, artifactID string, record IndexedVersion, version int, at, now time.Time, markdown string, origins text.Origins, blocks []pmdoc.BlockOffset, located []text.Located, typed TypedFacts, asks []string) (QuestionCitations, error) {
	plan := QuestionCitations{held: index}
	opened := make(map[Target]struct{}, len(asks))
	for _, ask := range asks {
		opened[Target{Kind: graphstore.KindAsk, ID: ask}] = struct{}{}
	}
	nodes := versionNodes{blocks: blocks, refKey: record.RefKey, repeated: repeatedBlockIDs(blocks)}
	written := blockPairs(nodes, located, nil)
	cited := map[string]struct{}{}
	for _, pair := range written {
		if _, cites := opened[pair.target]; cites && pair.kind == graphstore.LinkMentions {
			cited[pair.blockID] = struct{}{}
		}
	}
	if len(cited) == 0 {
		return plan, nil
	}
	refKey := record.RefKey
	above := blockParents(nodes)
	positions := make(map[string]int, len(nodes.blocks))
	for position, block := range nodes.blocks {
		if nodes.node(position) {
			positions[block.ID] = position
		}
	}
	added := map[string]struct{}{}
	for id := range cited {
		for position := positions[id]; position >= 0; position = above[position] {
			block := nodes.blocks[position]
			_, stored := index.blocks[block.ID]
			_, walked := added[block.ID]
			if stored || walked {
				break
			}
			added[block.ID] = struct{}{}
			if _, underAsk := typed.askParents[block.ID]; underAsk {
				break
			}
		}
	}
	var pairs []blockPair
	for _, pair := range written {
		if _, own := cited[pair.blockID]; own && pair.kind == graphstore.LinkMentions {
			pairs = append(pairs, pair)
		}
	}
	plan.blocks = BlockIndexing{
		artifactID: artifactID, refKey: refKey, version: version, versionAt: at, form: versions.HeadForm,
		firstIndexing: index.unindexed(), won: true, part: true,
		pairs: pairs, scope: &pairScope{kinds: []string{"mentions"}, blocks: slices.Sorted(maps.Keys(cited))},
	}
	b := &plan.blocks
	held := maps.Clone(index.blocks)
	if held == nil {
		held = map[string]storedBlock{}
	}
	var placed []graphstore.Node
	var members []graphstore.UncausedTuple
	for position, block := range nodes.blocks {
		if _, adds := added[block.ID]; !adds || !nodes.node(position) {
			continue
		}
		body := markdown[block.From:block.To]
		sum := BlockTextSum(body)
		b.ids, b.types, b.sums = append(b.ids, block.ID), append(b.types, block.Type), append(b.sums, sum)
		b.excerpts = append(b.excerpts, BlockExcerpt(body, origins))
		b.textIDs, b.texts = append(b.textIDs, block.ID), append(b.texts, &body)
		held[block.ID] = storedBlock{sum: sum, typ: block.Type, joined: now, node: namedNode(refKey, block.ID, nodes.fits(position))}
		if !nodes.fits(position) {
			continue
		}
		address := blockNodeAddress(refKey, block.ID)
		placed = append(placed, blockNode(address, record, at, graphstore.StateLive, typed.nodeType(block.ID, block.Type), true))
		members = append(members, membership(address, refKey, now, record.Writer))
	}
	if err := b.planTextSince(ctx, q, index, nil); err != nil {
		return QuestionCitations{}, err
	}
	parents, placement, err := b.planBlockParents(ctx, q, index, nodes, typed.askParents, added, record.Writer)
	if err != nil {
		return QuestionCitations{}, err
	}
	b.numberHeld(held)
	links, heldLinks, err := b.planBlockRefs(ctx, q, index, record.Writer)
	if err != nil {
		return QuestionCitations{}, fmt.Errorf("plan the links of the blocks of %s citing a question its settlement opened: %w", artifactID, err)
	}
	plan.stated = graphstore.PlanUncaused(placed, nil)
	plan.stated.Tuples = slices.Concat(members, parents, links)
	b.stated = plan.stated
	plan.held = BlockIndex{blocks: held, respellable: index.respellable, links: heldLinks, stand: index.stand, placed: placement}
	return plan, nil
}

func (c QuestionCitations) Stated() graphstore.Uncaused {
	return c.stated
}

func (c QuestionCitations) Held() BlockIndex {
	return c.held
}

func (c QuestionCitations) Queue(batch *store.WriteBatch) error {
	if c.blocks.scope == nil {
		return nil
	}
	c.blocks.Queue(batch)
	return nil
}

func valueTuple(address, attribute, value string, at time.Time, writer model.Actor, asserted bool) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: BlockNodeKind, FromID: address, Attribute: attribute,
		ToKind: graphstore.KindValue, ToID: value,
		At: at, Who: writer, Asserted: asserted,
	}
}
