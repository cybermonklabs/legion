package docs

import (
	"context"
	"fmt"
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

// versionAsk is an ask block as a stored version holds it. A version holds no id of a block that is not
// typed, so sums has the text of each of the document's under the id that this parse minted.
type versionAsk struct {
	number int
	node   *pmdoc.Node
	sums   map[string]string
	count  map[string]int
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
		number: stored.Number, node: block.node, sums: make(map[string]string, len(offsets)), count: make(map[string]int, len(offsets)),
	}
	for _, offset := range offsets {
		if !pmdoc.IsTypedBlock(offset.Type) {
			sum := refs.BlockTextSum(markdown[offset.From:offset.To])
			source.sums[offset.ID] = sum
			source.count[sum]++
		}
	}
	return source
}

func lastDecidedVersionAsk(ctx context.Context, tx pgx.Tx, artifactID string, latest latestVersionRow, blockID string, ask asks.Ask) (*versionAsk, error) {
	stored := latest.stored()
	for read := 1; ; read++ {
		if source := decidedAskIn(stored, blockID, ask.Previous()); source != nil {
			return source, nil
		}
		number := stored.Number - 1
		if read == versionsForDecidedWording || number < 1 {
			return nil, nil
		}
		var err error
		if stored, err = versions.Text(ctx, tx, artifactID, number); err != nil {
			return nil, fmt.Errorf("read version %d of %s for the wording of its decided ask %s: %w", number, artifactID, ask.ID, err)
		}
	}
}

func wholeDecidedAsk(ctx context.Context, tx pgx.Tx, artifactID string, latest latestVersionRow, tree *pmdoc.Node, block askBlock, ask asks.Ask) (*pmdoc.Node, error) {
	source, err := lastDecidedVersionAsk(ctx, tx, artifactID, latest, block.id, ask)
	if err != nil || source == nil {
		return nil, err
	}
	whole := withDecidedContent(block.node, source.node)
	if err := source.nameBlocks(ctx, tx, artifactID, tree, block.node, whole); err != nil {
		return nil, err
	}
	nameItems(block.node, whole)
	return whole, nil
}

func plainDecidedAsk(node *pmdoc.Node, ask asks.Ask) (*pmdoc.Node, error) {
	plain := attributesOf(node)
	plain.Children = node.Children
	if _, err := writeDecidedWording(plain, ask); err != nil {
		return nil, err
	}
	whole := withDecidedContent(node, plain)
	pmdoc.EnsureBlockIDs(whole)
	return whole, nil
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
	if changed, err := writeDecidedChildren(node, withDecidedContent(node, whole).Children, decided); err == nil {
		return changed, nil
	}
	return writeDecidedWording(node, ask)
}

func withDecidedContent(node, whole *pmdoc.Node) *pmdoc.Node {
	content, readings := pmdoc.TypedContent(node)
	wholeContent, _ := pmdoc.TypedContent(whole)
	children := heldOrWhole(askBlockParagraphs(content), askBlockParagraphs(wholeContent), questionWords)
	if wholeLists := askBlockLists(whole); len(wholeLists) > 0 {
		list, lists := wholeLists[0], askBlockLists(node)
		if len(lists) > 0 {
			list = lists[0]
		}
		children = append(children, withChildren(list, heldOrWhole(listItems(lists), listItems(wholeLists), optionOfItem)))
	}
	written := attributesOf(node)
	written.Children = append(children, readings...)
	return written
}

func heldOrWhole[Words comparable](held, whole []*pmdoc.Node, words func(*pmdoc.Node) Words) []*pmdoc.Node {
	heldWords := make([]Words, len(held))
	for index, node := range held {
		heldWords[index] = words(node)
	}
	used := make([]bool, len(held))
	chosen := make([]*pmdoc.Node, len(whole))
	for _, sameFormatting := range []bool{true, false} {
		for at, node := range whole {
			if chosen[at] != nil {
				continue
			}
			want := words(node)
			for index, candidate := range held {
				if used[index] || heldWords[index] != want || sameFormatting && !pmdoc.StripAnchorMarks(candidate).Equal(pmdoc.StripAnchorMarks(node)) {
					continue
				}
				chosen[at], used[index] = candidate, true
				break
			}
		}
	}
	for at, node := range whole {
		if chosen[at] == nil {
			chosen[at] = node
		}
	}
	return chosen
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

// nameBlocks gives each block that whole takes from the version the id it had there. A block whose id
// is in doubt keeps its new one, since links and comments would follow a wrong id to other words.
func (source *versionAsk) nameBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree, replaced, whole *pmdoc.Node) error {
	var restored []*pmdoc.Node
	var sums []string
	kept := map[string]bool{}
	pmdoc.Walk(whole, func(node *pmdoc.Node) bool {
		if sum, fromVersion := source.sums[node.ID()]; fromVersion {
			restored, sums = append(restored, node), append(sums, sum)
		} else {
			kept[node.ID()] = true
		}
		return true
	})
	if len(restored) == 0 {
		return nil
	}
	named, err := blockIDsAtVersion(ctx, tx, artifactID, source.number, sums)
	if err != nil {
		return err
	}
	taken := blockIDsUnder(tree)
	var left []string
	pmdoc.Walk(replaced, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" && !kept[id] {
			left = append(left, id)
		}
		return true
	})
	for index, node := range restored {
		sum := sums[index]
		ids := named[sum]
		if at := slices.IndexFunc(left, func(id string) bool { return slices.Contains(ids, id) }); at >= 0 {
			node.Attrs.BlockID = pmdoc.Some(left[at])
			left = slices.Delete(left, at, at+1)
		} else if source.count[sum] == 1 && len(ids) == 1 && !taken[ids[0]] {
			node.Attrs.BlockID = pmdoc.Some(ids[0])
		}
	}
	return nil
}

// nameItems gives a list item that whole takes from the version the id of the item it replaces: the one
// that holds its paragraph, or the one replaced in its place. The block index holds no list item.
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

// replacedInPlace pairs a node that only held has with the one that only written has between the same
// two nodes of both. Where either has more than one there, the place does not tell which replaces which.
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
