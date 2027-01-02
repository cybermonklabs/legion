package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const versionsForDecidedWording = 10

var errPlanOvertaken = errors.New("an edit changed a decided ask between the settlement's plan and its write")

type versionAsk struct {
	*versionBlocks
	node *pmdoc.Node
}

type versionBlocks struct {
	number         int
	tree           *pmdoc.Node
	sumsByParsedID map[string]string
	blocksWithSum  map[string]int
}

func (v *versionBlocks) sum() error {
	if v.sumsByParsedID != nil {
		return nil
	}
	markdown, offsets, err := documentMarkdownWithOffsets(v.tree)
	if err != nil {
		return err
	}
	v.sumsByParsedID, v.blocksWithSum = make(map[string]string, len(offsets)), make(map[string]int, len(offsets))
	for _, offset := range offsets {
		if !pmdoc.IsTypedBlock(offset.Type) {
			sum := refs.BlockTextSum(markdown[offset.From:offset.To])
			v.sumsByParsedID[offset.ID] = sum
			v.blocksWithSum[sum]++
		}
	}
	return nil
}

type versionsRead struct {
	codec      doctext.Codec
	artifactID string
	latest     latestVersionRow
	read       map[int]*versionBlocks
}

func (r *versionsRead) at(ctx context.Context, tx pgx.Tx, number int) (*versionBlocks, error) {
	if version, read := r.read[number]; read {
		return version, nil
	}
	stored := r.latest.stored()
	if number < r.latest.Number {
		var err error
		if stored, err = versions.Text(ctx, tx, r.artifactID, number); err != nil {
			return nil, fmt.Errorf("read version %d of %s for the wording of its decided asks: %w", number, r.artifactID, err)
		}
	}
	r.read[number] = nil
	tree, err := stored.TreeWith(ctx, r.codec)
	if err == nil {
		r.read[number] = &versionBlocks{number: number, tree: tree}
	}
	return r.read[number], doctext.Unanswered(ctx, err)
}

func (r *versionsRead) lastDecided(ctx context.Context, tx pgx.Tx, searched int, blockID string, decided model.AskEditPrevious) (*versionAsk, error) {
	for number := r.latest.Number; number > max(searched, r.latest.Number-versionsForDecidedWording); number-- {
		version, err := r.at(ctx, tx, number)
		if err != nil {
			return nil, err
		}
		if version == nil {
			continue
		}
		if block, err := askBlockOf(version.tree, blockID); err == nil && block.asks(decided) && version.sum() == nil {
			return &versionAsk{versionBlocks: version, node: pmdoc.StripAnchorMarks(block.node)}, nil
		}
	}
	return nil, nil
}

type decidedContent struct {
	source     *pmdoc.Node
	lineHeldAs map[string]int
	standing   []standingOption
	plannedOn  []plannedBlock
	written    *pmdoc.Node
	behind     []*pmdoc.Node
	version    int
}

func (c *decidedContent) blocks() []*pmdoc.Node {
	return append([]*pmdoc.Node{c.written}, c.behind...)
}

func (c *decidedContent) copied() *decidedContent {
	copied := *c
	copied.source = c.source.Clone()
	return &copied
}

type wordingRepair struct {
	blockID string
	ask     asks.Ask
	write   func(tree, ask *pmdoc.Node) (behind []*pmdoc.Node, err error)
}

func (r wordingRepair) writeUnder(tree, parent *pmdoc.Node) (found bool, err error) {
	for index, child := range parent.Children {
		if child.ID() == r.blockID {
			behind, err := r.write(tree, child)
			parent.Children = slices.Insert(parent.Children, index+1, behind...)
			return true, err
		}
		if found, err := r.writeUnder(tree, child); found {
			return true, err
		}
	}
	return false, nil
}

func asksOtherThanDecided(ctx context.Context, tx pgx.Tx, node *pmdoc.Node, rows map[string]asks.Ask, issueClosed bool) (block askBlock, other bool, err error) {
	ask, asked := rows[node.ID()]
	if !asked || ask.State == "open" || issueClosed && closeWithdrawn(ask) || readAskBlockStrictly(node) != nil {
		return askBlock{}, false, nil
	}
	if block, err = parseAskBlock(node); err != nil || block.asks(ask.Previous()) {
		return askBlock{}, false, err
	}
	if settlementRetracted(ask) && !issueClosed {
		if state, _, err := asks.BeforeRemovalUnchecked(ctx, tx, ask.ID); err != nil || state != asks.StateAnswered {
			return askBlock{}, false, err
		}
	}
	_, unanswered, err := flagReadingsWithoutAnswers(ctx, tx, []askBlock{block}, nil, rows, nil)
	return block, len(unanswered) == 0, err
}

func (s *Service) putDecidedWordingsBack(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, rows map[string]asks.Ask, latest latestVersionRow, credit settlementVersionCredit, issueClosed bool) (repairs []wordingRepair, err error) {
	read := &versionsRead{codec: s.codec, artifactID: artifactID, latest: latest, read: map[int]*versionBlocks{}}
	var under func(parent *pmdoc.Node) error
	under = func(parent *pmdoc.Node) error {
		for index := 0; index < len(parent.Children); index++ {
			node := parent.Children[index]
			if pmdoc.TypeWaitsOnPerson(node.Type) {
				block, other, err := asksOtherThanDecided(ctx, tx, node, rows, issueClosed)
				if err != nil {
					return err
				}
				if other {
					repair, behind, err := s.putDecidedWordingBack(ctx, tx, tree, block, rows[block.id], read, credit)
					if err != nil {
						return err
					}
					if repair != nil {
						repairs = append(repairs, *repair)
						parent.Children = slices.Insert(parent.Children, index+1, behind...)
					}
				}
			}
			if err := under(node); err != nil {
				return err
			}
		}
		return nil
	}
	return repairs, under(tree)
}

func (s *Service) putDecidedWordingBack(ctx context.Context, tx pgx.Tx, tree *pmdoc.Node, block askBlock, ask asks.Ask, read *versionsRead, credit settlementVersionCredit) (repair *wordingRepair, behind []*pmdoc.Node, err error) {
	through, _ := credit.state.wordingSearched.Load(ask.ID)
	searched, _ := through.(int)
	whole, err := wholeDecidedAsk(ctx, tx, read, searched, tree, block, ask)
	if err != nil {
		return nil, nil, err
	}
	var unwritable error
	if whole == nil {
		s.log().Info("dispatch: no earlier version holds a decided ask's words in a form that this build may write", "ask", ask.ID, "artifact", read.artifactID, "block", block.id)
		whole, unwritable = plainDecidedAsk(ctx, s.codec, tree, block.node, ask)
		if failed := doctext.Unanswered(ctx, unwritable); failed != nil {
			return nil, nil, failed
		}
		if unwritable != nil {
			credit.state.wordingSearched.Store(ask.ID, read.latest.Number)
		}
	}
	changed := false
	if unwritable == nil {
		if err := s.putAnchorsBack(ctx, tx, read.artifactID, tree, block.node, whole); err != nil {
			return nil, nil, err
		}
		behind, changed, unwritable = whole.writeInto(block.node, ask)
	}
	if unwritable != nil {
		s.log().Error("dispatch: cannot write a decided ask's wording back into its block",
			"ask", ask.ID, "artifact", read.artifactID, "block", block.id, "error", LoggedError(unwritable))
		return nil, nil, nil
	}
	if !changed {
		return nil, nil, nil
	}
	planned := whole.copied()
	return &wordingRepair{blockID: block.id, ask: ask, write: func(tree, node *pmdoc.Node) ([]*pmdoc.Node, error) {
		live := planned.copied()
		if !pmdoc.TypeWaitsOnPerson(node.Type) || !live.stillFits(tree, node) {
			return nil, errPlanOvertaken
		}
		behind, changed, err := live.writeInto(node, ask)
		if err != nil {
			return nil, fmt.Errorf("%w, whose decided words it cannot take: %v", errPlanOvertaken, err)
		}
		if !changed {
			return nil, errPlanOvertaken
		}
		return behind, nil
	}}, behind, nil
}

func wholeDecidedAsk(ctx context.Context, tx pgx.Tx, read *versionsRead, searched int, tree *pmdoc.Node, block askBlock, ask asks.Ask) (*decidedContent, error) {
	source, err := read.lastDecided(ctx, tx, searched, block.id, ask.Previous())
	if err != nil || source == nil {
		return nil, err
	}
	named, err := source.blockIDs(ctx, tx, read.artifactID)
	if err != nil {
		return nil, err
	}
	whole := &decidedContent{source: source.node, version: source.number, lineHeldAs: map[string]int{}}
	for at, item := range listItems(askBlockLists(source.node)) {
		for _, id := range named[source.sumsByParsedID[item.Children[0].ID()]] {
			whole.lineHeldAs[id] = at
		}
	}
	if err := whole.planFor(tree, block.node); err != nil {
		return nil, err
	}
	if pmdoc.RefuseUncreatable(whole.written, tree) != nil {
		return nil, nil
	}
	source.nameBlocks(tree, block.node, whole, named)
	return whole, nil
}

type plannedBlock struct {
	kind, id, content string
}

func plannedBlocks(node *pmdoc.Node) (blocks []plannedBlock, err error) {
	add := func(block *pmdoc.Node, content *pmdoc.Node) {
		planned := plannedBlock{kind: block.Type, id: block.ID()}
		if content != nil && err == nil {
			planned.content, err = nodeToken(content)
		}
		blocks = append(blocks, planned)
	}
	content, readings := pmdoc.TypedContent(node)
	for _, paragraph := range askBlockParagraphs(content) {
		add(paragraph, paragraph)
	}
	for _, item := range listItems(askBlockLists(node)) {
		add(item, nil)
		add(item.Children[0], item.Children[0])
	}
	for _, reading := range readings {
		add(reading, nil)
	}
	return blocks, err
}

func (c *decidedContent) planFor(tree, node *pmdoc.Node) (err error) {
	if c.plannedOn, err = plannedBlocks(node); err != nil {
		return err
	}
	c.standing, _ = c.standingOptions(listItems(askBlockLists(node)), listItems(askBlockLists(c.source)))
	if err := c.keepOnlyWhatIsGone(tree); err != nil {
		return err
	}
	c.written, c.behind, err = c.in(node)
	return err
}

func (c *decidedContent) stillFits(tree, node *pmdoc.Node) bool {
	if stands, err := plannedBlocks(node); err != nil || !slices.Equal(stands, c.plannedOn) {
		return false
	}
	back := map[string]bool{}
	for _, child := range c.source.Children {
		pmdoc.Walk(child, func(block *pmdoc.Node) bool {
			if pmdoc.IsTypedBlock(block.Type) {
				back[block.ID()] = true
			}
			return true
		})
	}
	if len(back) == 0 {
		return true
	}
	for id := range blockIDsUnder(tree) {
		if back[id] {
			return false
		}
	}
	return true
}

func plainDecidedAsk(ctx context.Context, codec doctext.Codec, tree, node *pmdoc.Node, ask asks.Ask) (*decidedContent, error) {
	plain := attributesOf(node)
	plain.Children = node.Children
	if _, err := writeDecidedWording(ctx, codec, plain, ask); err != nil {
		return nil, err
	}
	for index, child := range plain.Children {
		if child.Type != "bullet_list" {
			continue
		}
		lines := make([]*pmdoc.Node, len(child.Children))
		for at, item := range child.Children {
			lines[at] = withChildren(item, item.Children[:1:1])
			lines[at].Attrs.BlockID = pmdoc.Attr[string]{}
		}
		plain.Children[index] = withChildren(child, lines)
	}
	pmdoc.EnsureBlockIDs(plain)
	whole := &decidedContent{source: plain}
	return whole, whole.planFor(tree, node)
}

func (c *decidedContent) writeInto(node *pmdoc.Node, ask asks.Ask) (behind []*pmdoc.Node, changed bool, err error) {
	if err := readAskBlockStrictly(node); err != nil {
		return nil, false, err
	}
	current, err := parseAskBlock(node)
	if err != nil {
		return nil, false, err
	}
	decided := ask.Previous()
	if current.asks(decided) {
		return nil, false, nil
	}
	written, behind, err := c.in(node)
	if err != nil {
		return nil, false, err
	}
	if changed, err = writeDecidedChildren(node, written.Children, decided); err != nil {
		return nil, false, err
	}
	return behind, changed, nil
}

func (c *decidedContent) in(node *pmdoc.Node) (written *pmdoc.Node, behind []*pmdoc.Node, err error) {
	content, readings := pmdoc.TypedContent(node)
	decided, _ := pmdoc.TypedContent(c.source)
	children, err := heldOrWhole(askBlockParagraphs(content), askBlockParagraphs(decided))
	if err != nil {
		return nil, nil, err
	}
	lists, decidedLists := askBlockLists(node), askBlockLists(c.source)
	options, behind := c.options(listItems(lists), listItems(decidedLists))
	if len(decidedLists) > 0 {
		list := decidedLists[0]
		if len(lists) > 0 {
			list = lists[0]
		}
		children = append(children, withChildren(list, options))
	}
	written = attributesOf(node)
	written.Children = append(children, readings...)
	return written, behind, nil
}

type standingOption struct {
	item        *pmdoc.Node
	certain     bool
	certainLine bool
	beside      []*pmdoc.Node
}

func (c *decidedContent) standingOptions(live, decided []*pmdoc.Node) (standing []standingOption, behind []*pmdoc.Node) {
	if len(decided) == 0 {
		for _, item := range live {
			behind = append(behind, itemContent(item)...)
		}
		return nil, behind
	}
	standing = make([]standingOption, len(decided))
	optionOf := make([]int, len(live))
	for index := range optionOf {
		optionOf[index] = -1
	}
	words, labels := make(map[model.AskOption]int, len(decided)), make(map[string]int, len(decided))
	for at, item := range slices.Backward(decided) {
		option := optionOfItem(item)
		words[option], labels[option.Label] = at, at
	}
	ofWords := func(item *pmdoc.Node) (int, bool) { at, found := words[optionOfItem(item)]; return at, found }
	ofBlockID := func(item *pmdoc.Node) (int, bool) {
		at, found := c.lineHeldAs[item.Children[0].ID()]
		return at, found
	}
	ofLabel := func(item *pmdoc.Node) (int, bool) { at, found := labels[optionOfItem(item).Label]; return at, found }
	ofWordsAndBlockID := func(item *pmdoc.Node) (int, bool) {
		at, found := ofBlockID(item)
		return at, found && optionOfItem(item) == optionOfItem(decided[at])
	}
	sharesWording := func(item *pmdoc.Node, at int) bool {
		is, was := optionOfItem(item), optionOfItem(decided[at])
		return is.Label == was.Label || is.Description == was.Description && was.Description != ""
	}
	ofWordingAndBlockID := func(item *pmdoc.Node) (int, bool) {
		at, found := ofBlockID(item)
		return at, found && sharesWording(item, at)
	}
	take := func(find func(item *pmdoc.Node) (int, bool)) {
		for index, item := range live {
			if at, found := find(item); found && optionOf[index] < 0 && standing[at].item == nil {
				standing[at], optionOf[index] = standingOption{item: item, certain: sharesWording(item, at), certainLine: true}, at
			}
		}
	}
	take(ofWordsAndBlockID)
	take(ofWords)
	take(ofWordingAndBlockID)
	take(ofLabel)
	optionsDescribed, itemsDescribed := map[string][]int{}, map[string][]int{}
	for at, item := range decided {
		if description := optionOfItem(item).Description; standing[at].item == nil && description != "" {
			optionsDescribed[description] = append(optionsDescribed[description], at)
		}
	}
	for index, item := range live {
		if description := optionOfItem(item).Description; optionOf[index] < 0 && description != "" {
			itemsDescribed[description] = append(itemsDescribed[description], index)
		}
	}
	for description, options := range optionsDescribed {
		if items := itemsDescribed[description]; len(options) == 1 && len(items) == 1 {
			standing[options[0]], optionOf[items[0]] = standingOption{item: live[items[0]], certain: true, certainLine: true}, options[0]
		}
	}
	take(ofBlockID)
	before := -1
	for index, item := range live {
		if optionOf[index] >= 0 {
			before = optionOf[index]
			continue
		}
		if next := before + 1; next < len(decided) && standing[next].item == nil {
			standing[next].item, optionOf[index], before = item, next, next
			continue
		}
		beside := before
		for later := index + 1; beside < 0; later++ {
			beside = optionOf[later]
		}
		standing[beside].beside = append(standing[beside].beside, itemContent(item)...)
	}
	return standing, nil
}

func (c *decidedContent) options(live, decided []*pmdoc.Node) (written, behind []*pmdoc.Node) {
	standing, behind := c.standingOptions(live, decided)
	written = slices.Clone(decided)
	for at, option := range standing {
		if option.item == nil {
			continue
		}
		line, under := decided[at].Children[0], itemContent(option.item)
		if optionOfItem(option.item) == optionOfItem(decided[at]) {
			line = option.item.Children[0]
		}
		if !option.certain {
			under = slices.Concat(itemContent(decided[at]), under)
		}
		written[at] = withChildren(option.item, slices.Concat([]*pmdoc.Node{line}, under, option.beside))
	}
	return written, behind
}

func (c *decidedContent) keepOnlyWhatIsGone(tree *pmdoc.Node) error {
	standing := blockIDsUnder(tree)
	dropTyped(c.source, func(block *pmdoc.Node) bool { return standing[block.ID()] })
	decided := listItems(askBlockLists(c.source))
	for at, option := range c.standing {
		if option.item == nil || option.certain {
			continue
		}
		stands := map[string]bool{}
		for _, block := range itemContent(option.item) {
			words := pmdoc.StripAnchorMarks(block)
			if pmdoc.IsTypedBlock(block.Type) || dropTyped(words, func(*pmdoc.Node) bool { return true }) {
				continue
			}
			read, err := formattingOf(words)
			if err != nil {
				return err
			}
			stands[read] = true
		}
		kept := decided[at].Children[:1:1]
		for _, block := range itemContent(decided[at]) {
			if !holdsTyped(block) {
				read, err := formattingOf(block)
				if err != nil {
					return err
				}
				if stands[read] {
					continue
				}
			}
			kept = append(kept, block)
		}
		decided[at].Children = kept
	}
	return nil
}

func holdsTyped(node *pmdoc.Node) (typed bool) {
	pmdoc.Walk(node, func(block *pmdoc.Node) bool {
		typed = typed || pmdoc.IsTypedBlock(block.Type)
		return !typed
	})
	return typed
}

func heldOrWhole(held, whole []*pmdoc.Node) ([]*pmdoc.Node, error) {
	type reading struct{ words, formatting string }
	alike := make(map[reading][]*pmdoc.Node, len(held))
	sameWords := make(map[string][]*pmdoc.Node, len(held))
	for _, node := range held {
		formatting, err := formattingOf(node)
		if err != nil {
			return nil, err
		}
		read := reading{words: questionWords(node), formatting: formatting}
		alike[read] = append(alike[read], node)
		sameWords[read.words] = append(sameWords[read.words], node)
	}
	chosen := make([]*pmdoc.Node, len(whole))
	wanted := make([]string, len(whole))
	used := make(map[*pmdoc.Node]bool, len(held))
	for at, node := range whole {
		wanted[at] = questionWords(node)
		if len(sameWords[wanted[at]]) == 0 {
			continue
		}
		formatting, err := formattingOf(node)
		if err != nil {
			return nil, err
		}
		read := reading{words: wanted[at], formatting: formatting}
		if left := alike[read]; len(left) > 0 {
			chosen[at], alike[read], used[left[0]] = left[0], left[1:], true
		}
	}
	for at, node := range whole {
		if chosen[at] != nil {
			continue
		}
		left := sameWords[wanted[at]]
		for len(left) > 0 && used[left[0]] {
			left = left[1:]
		}
		if chosen[at] = node; len(left) > 0 {
			chosen[at], left = left[0], left[1:]
		}
		sameWords[wanted[at]] = left
	}
	return chosen, nil
}

func formattingOf(node *pmdoc.Node) (string, error) {
	return nodeToken(pmdoc.StripAnchorMarks(node))
}

func questionWords(paragraph *pmdoc.Node) string {
	return strings.TrimSpace(lineending.ToLF(pmdoc.TextContent(paragraph)))
}

func listItems(lists []*pmdoc.Node) []*pmdoc.Node {
	var items []*pmdoc.Node
	for _, list := range lists {
		items = append(items, list.Children...)
	}
	return items
}

func blockIDsUnder(node *pmdoc.Node) map[string]bool {
	ids := map[string]bool{}
	pmdoc.Walk(node, func(block *pmdoc.Node) bool {
		if id := block.ID(); id != "" {
			ids[id] = true
		}
		return true
	})
	return ids
}

func dropTyped(node *pmdoc.Node, drop func(block *pmdoc.Node) bool) (emptied bool) {
	kept := make([]*pmdoc.Node, 0, len(node.Children))
	for _, child := range node.Children {
		if pmdoc.IsTypedBlock(child.Type) && drop(child) || dropTyped(child, drop) {
			continue
		}
		kept = append(kept, child)
	}
	if len(kept) == len(node.Children) {
		return false
	}
	node.Children = kept
	switch node.Type {
	case "bullet_list", "ordered_list", "list_item", "blockquote":
		return !slices.ContainsFunc(kept, func(child *pmdoc.Node) bool { return child.Type != "paragraph" || len(child.Children) > 0 })
	}
	if len(kept) == 0 {
		node.Children = []*pmdoc.Node{{Type: "paragraph"}}
		pmdoc.EnsureBlockIDs(node)
	}
	return false
}

func (source *versionAsk) blockIDs(ctx context.Context, tx pgx.Tx, artifactID string) (map[string][]string, error) {
	sums := map[string]bool{}
	pmdoc.Walk(source.node, func(node *pmdoc.Node) bool {
		if sum, summed := source.sumsByParsedID[node.ID()]; summed {
			sums[sum] = true
		}
		return true
	})
	return blockIDsAtVersion(ctx, tx, artifactID, source.number, slices.Collect(maps.Keys(sums)))
}

func (source *versionAsk) nameBlocks(tree, replaced *pmdoc.Node, whole *decidedContent, named map[string][]string) {
	restored := map[string][]*pmdoc.Node{}
	pmdoc.Walk(whole.written, func(node *pmdoc.Node) bool {
		if sum, fromVersion := source.sumsByParsedID[node.ID()]; fromVersion {
			restored[sum] = append(restored[sum], node)
		}
		return true
	})
	sumOf := map[string]string{}
	for sum, ids := range named {
		for _, id := range ids {
			sumOf[id] = sum
		}
	}
	taken, staying := blockIDsUnder(tree), blockIDsUnder(&pmdoc.Node{Children: whole.blocks()})
	left, given := map[string][]string{}, map[string]string{}
	pmdoc.Walk(replaced, func(node *pmdoc.Node) bool {
		if sum, known := sumOf[node.ID()]; known && !staying[node.ID()] {
			left[sum] = append(left[sum], node.ID())
		}
		return true
	})
	for sum, nodes := range restored {
		ids := left[sum]
		if len(ids) == 0 && source.blocksWithSum[sum] == 1 && len(named[sum]) == 1 && !taken[named[sum][0]] {
			ids = named[sum]
		}
		if len(ids) != len(nodes) {
			continue
		}
		for index, node := range nodes {
			given[node.ID()] = ids[index]
			node.Attrs.BlockID = pmdoc.Some(ids[index])
		}
	}
	pmdoc.Walk(whole.source, func(node *pmdoc.Node) bool {
		if id, renamed := given[node.ID()]; renamed {
			node.Attrs.BlockID = pmdoc.Some(id)
		}
		return true
	})
}

func replacedInPlace(held, written []*pmdoc.Node) map[*pmdoc.Node]*pmdoc.Node {
	type gap struct{ after, before *pmdoc.Node }
	gaps := func(nodes, others []*pmdoc.Node) map[gap][]*pmdoc.Node {
		between := map[gap][]*pmdoc.Node{}
		var run []*pmdoc.Node
		var after *pmdoc.Node
		for _, node := range append(slices.Clone(nodes), nil) {
			if node != nil && !slices.Contains(others, node) {
				run = append(run, node)
				continue
			}
			between[gap{after, node}] = run
			run, after = nil, node
		}
		return between
	}
	pairs := map[*pmdoc.Node]*pmdoc.Node{}
	writtenBetween := gaps(written, held)
	for place, left := range gaps(held, written) {
		if now := writtenBetween[place]; len(left) == 1 && len(now) == 1 {
			pairs[left[0]] = now[0]
		}
	}
	return pairs
}

func blockIDsAtVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, sums []string) (map[string][]string, error) {
	rows, err := tx.Query(ctx, `
		select held.text_sha256, stood.block_id from (
			select distinct on (b.block_id) b.block_id, b.version, b.present
			from document_block_history b
			where b.artifact_id = $1 and b.version <= $2
			order by b.block_id, b.version desc
		) stood
		cross join lateral (
			select h.text_sha256 from document_block_history h
			where h.artifact_id = $1 and h.block_id = stood.block_id and h.version = stood.version
			offset 0
		) held
		where stood.present and held.text_sha256 = any($3)
		order by stood.block_id
	`, artifactID, version, sums)
	if err != nil {
		return nil, fmt.Errorf("read the block ids of version %d of %s: %w", version, artifactID, err)
	}
	named := map[string][]string{}
	var sum, id string
	if _, err := pgx.ForEachRow(rows, []any{&sum, &id}, func() error {
		named[sum] = append(named[sum], id)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the block ids of version %d of %s: %w", version, artifactID, err)
	}
	return named, nil
}
