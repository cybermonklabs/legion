package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const versionsForDecidedWording = 10

type versionAsk struct {
	number         int
	node           *pmdoc.Node
	sumsByParsedID map[string]string
	blocksWithSum  map[string]int
}

func decidedAskIn(stored versions.Stored, blockID string, decided model.AskEditPrevious) *versionAsk {
	tree, err := stored.Tree()
	if err != nil {
		return nil
	}
	block, err := askBlockOf(tree, blockID)
	if err != nil || !block.asks(decided) {
		return nil
	}
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return nil
	}
	source := &versionAsk{
		number: stored.Number, node: block.node,
		sumsByParsedID: make(map[string]string, len(offsets)), blocksWithSum: make(map[string]int, len(offsets)),
	}
	for _, offset := range offsets {
		if !pmdoc.IsTypedBlock(offset.Type) {
			sum := refs.BlockTextSum(markdown[offset.From:offset.To])
			source.sumsByParsedID[offset.ID] = sum
			source.blocksWithSum[sum]++
		}
	}
	return source
}

func lastDecidedVersionAsk(ctx context.Context, tx pgx.Tx, artifactID string, latest latestVersionRow, searched int, blockID string, ask asks.Ask) (*versionAsk, error) {
	stored := latest.stored()
	for number := latest.Number; number > max(searched, latest.Number-versionsForDecidedWording); number-- {
		if number < latest.Number {
			var err error
			if stored, err = versions.Text(ctx, tx, artifactID, number); err != nil {
				return nil, fmt.Errorf("read version %d of %s for the wording of its decided ask %s: %w", number, artifactID, ask.ID, err)
			}
		}
		if source := decidedAskIn(stored, blockID, ask.Previous()); source != nil {
			return source, nil
		}
	}
	return nil, nil
}

type decidedContent struct {
	block        *pmdoc.Node
	version      int
	droppedLinks int
}

func wholeDecidedAsk(ctx context.Context, tx pgx.Tx, artifactID string, latest latestVersionRow, searched int, tree *pmdoc.Node, block askBlock, ask asks.Ask) (*decidedContent, error) {
	source, err := lastDecidedVersionAsk(ctx, tx, artifactID, latest, searched, block.id, ask)
	if err != nil || source == nil {
		return nil, err
	}
	written, err := withDecidedContent(block.node, source.node)
	if err != nil {
		return nil, err
	}
	inAsk := nodesUnder(block.node)
	staying := source.idsStaying(tree, written, inAsk)
	dropStanding(written, inAsk, staying)
	whole := &decidedContent{block: written, version: source.number, droppedLinks: pmdoc.DropNewImageLinks(written, tree)}
	if pmdoc.RefuseUncreatable(written, tree) != nil {
		return nil, nil
	}
	if err := source.nameBlocks(ctx, tx, artifactID, tree, block.node, written, staying); err != nil {
		return nil, err
	}
	nameItems(block.node, written)
	return whole, nil
}

func plainDecidedAsk(node *pmdoc.Node, ask asks.Ask) (*decidedContent, error) {
	plain := attributesOf(node)
	plain.Children = node.Children
	if _, err := writeDecidedWording(plain, ask); err != nil {
		return nil, err
	}
	written, err := withDecidedContent(node, plain)
	if err != nil {
		return nil, err
	}
	pmdoc.EnsureBlockIDs(written)
	return &decidedContent{block: written}, nil
}

func decidedWording(whole *pmdoc.Node, ask asks.Ask) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool {
		changed, err := putDecidedWordingBack(node, whole, ask)
		return err == nil && changed
	}
}

func putDecidedWordingBack(node, whole *pmdoc.Node, ask asks.Ask) (bool, error) {
	current, err := parseAskBlock(node)
	if err != nil {
		return false, err
	}
	decided := ask.Previous()
	if current.asks(decided) {
		return false, nil
	}
	written, err := withDecidedContent(node, whole)
	if err != nil {
		return false, err
	}
	return writeDecidedChildren(node, written.Children, decided)
}

func withDecidedContent(node, whole *pmdoc.Node) (*pmdoc.Node, error) {
	content, readings := pmdoc.TypedContent(node)
	wholeContent, _ := pmdoc.TypedContent(whole)
	children, err := heldOrWhole(askBlockParagraphs(content), askBlockParagraphs(wholeContent), questionWords)
	if err != nil {
		return nil, err
	}
	if wholeLists := askBlockLists(whole); len(wholeLists) > 0 {
		list, lists := wholeLists[0], askBlockLists(node)
		if len(lists) > 0 {
			list = lists[0]
		}
		items, err := heldOrWhole(listItems(lists), listItems(wholeLists), optionOfItem)
		if err != nil {
			return nil, err
		}
		children = append(children, withChildren(list, items))
	}
	written := attributesOf(node)
	written.Children = append(children, readings...)
	return written, nil
}

func heldOrWhole[Words comparable](held, whole []*pmdoc.Node, words func(*pmdoc.Node) Words) ([]*pmdoc.Node, error) {
	type reading struct {
		words      Words
		formatting string
	}
	alike := make(map[reading][]*pmdoc.Node, len(held))
	sameWords := make(map[Words][]*pmdoc.Node, len(held))
	for _, node := range held {
		formatting, err := formattingOf(node)
		if err != nil {
			return nil, err
		}
		read := reading{words: words(node), formatting: formatting}
		alike[read] = append(alike[read], node)
		sameWords[read.words] = append(sameWords[read.words], node)
	}
	chosen := make([]*pmdoc.Node, len(whole))
	wanted := make([]Words, len(whole))
	used := make(map[*pmdoc.Node]bool, len(held))
	for at, node := range whole {
		wanted[at] = words(node)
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

func nodesUnder(node *pmdoc.Node) map[*pmdoc.Node]bool {
	nodes := map[*pmdoc.Node]bool{}
	pmdoc.Walk(node, func(under *pmdoc.Node) bool {
		nodes[under] = true
		return true
	})
	return nodes
}

func (source *versionAsk) idsStaying(tree, whole *pmdoc.Node, inAsk map[*pmdoc.Node]bool) map[string]bool {
	staying := map[string]bool{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" && !inAsk[node] {
			staying[id] = true
		}
		return true
	})
	pmdoc.Walk(whole, func(node *pmdoc.Node) bool {
		id := node.ID()
		if _, fromVersion := source.sumsByParsedID[id]; id != "" && !fromVersion && (inAsk[node] || !pmdoc.IsTypedBlock(node.Type)) {
			staying[id] = true
		}
		return true
	})
	return staying
}

func dropStanding(node *pmdoc.Node, inAsk map[*pmdoc.Node]bool, staying map[string]bool) (emptied bool) {
	kept := make([]*pmdoc.Node, 0, len(node.Children))
	for _, child := range node.Children {
		if !inAsk[child] && (pmdoc.IsTypedBlock(child.Type) && staying[child.ID()] || dropStanding(child, inAsk, staying)) {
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

func (source *versionAsk) nameBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree, replaced, whole *pmdoc.Node, staying map[string]bool) error {
	restored := map[string][]*pmdoc.Node{}
	pmdoc.Walk(whole, func(node *pmdoc.Node) bool {
		if sum, fromVersion := source.sumsByParsedID[node.ID()]; fromVersion {
			restored[sum] = append(restored[sum], node)
		}
		return true
	})
	if len(restored) == 0 {
		return nil
	}
	named, err := blockIDsAtVersion(ctx, tx, artifactID, source.number, slices.Collect(maps.Keys(restored)))
	if err != nil {
		return err
	}
	sumOf := map[string]string{}
	for sum, ids := range named {
		for _, id := range ids {
			sumOf[id] = sum
		}
	}
	taken := blockIDsUnder(tree)
	left := map[string][]string{}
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
			node.Attrs.BlockID = pmdoc.Some(ids[index])
		}
	}
	return nil
}

func nameItems(replaced, whole *pmdoc.Node) {
	held, written := listItems(askBlockLists(replaced)), listItems(askBlockLists(whole))
	eachItem := func(items []*pmdoc.Node, visit func(item *pmdoc.Node, paragraph string)) {
		for _, item := range items {
			pmdoc.Walk(item, func(node *pmdoc.Node) bool {
				if node.Type == "list_item" && len(node.Children) > 0 {
					visit(node, node.Children[0].ID())
				}
				return true
			})
		}
	}
	itemOf := map[string]*pmdoc.Node{}
	eachItem(nodesWithout(held, written), func(item *pmdoc.Node, paragraph string) { itemOf[paragraph] = item })
	named := map[*pmdoc.Node]bool{}
	eachItem(nodesWithout(written, held), func(item *pmdoc.Node, paragraph string) {
		if was := itemOf[paragraph]; was != nil {
			item.Attrs.BlockID = was.Attrs.BlockID
			named[was], named[item] = true, true
		}
	})
	for was, now := range replacedInPlace(held, written) {
		if !named[was] && !named[now] {
			now.Attrs.BlockID = was.Attrs.BlockID
		}
	}
}

func nodesWithout(nodes, others []*pmdoc.Node) []*pmdoc.Node {
	return slices.DeleteFunc(slices.Clone(nodes), func(node *pmdoc.Node) bool { return slices.Contains(others, node) })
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
		  and exists (select 1 from document_indexed_versions i where i.artifact_id = $1 and i.version = $2)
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
