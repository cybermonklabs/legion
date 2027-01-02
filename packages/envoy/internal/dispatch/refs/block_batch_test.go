package refs

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// batchPart is one block of a version: its own text, then the issues it cites, then its children.
type batchPart struct {
	id, typ, text string
	cites         []string
	children      []batchPart
}

const batchRefKey = "CORE-1/spec"

func batchVersion(refKey string, number int, parts ...batchPart) VersionBlocks {
	version := VersionBlocks{Record: IndexedVersion{RefKey: refKey}, Number: number, PublicationSeq: new(int64)}
	var markdown strings.Builder
	var write func(parts []batchPart)
	write = func(parts []batchPart) {
		for _, part := range parts {
			at := len(version.Blocks)
			version.Blocks = append(version.Blocks, pmdoc.BlockOffset{ID: part.id, Type: part.typ, From: markdown.Len()})
			markdown.WriteString(part.typ + ": " + part.text)
			for _, issue := range part.cites {
				markdown.WriteString(" ")
				version.Located = append(version.Located, text.Located{Ref: text.Ref{Kind: "issue", ID: issue}, Offset: markdown.Len()})
				markdown.WriteString(issue)
			}
			markdown.WriteString("\n\n")
			write(part.children)
			version.Blocks[at].To = markdown.Len()
		}
	}
	write(parts)
	version.Markdown = markdown.String()
	return version
}

func paragraph(id, body string, cites ...string) batchPart {
	return batchPart{id: id, typ: "paragraph", text: body, cites: cites}
}

func citedAt(issues ...string) map[Target]indexedLink {
	cited := map[Target]indexedLink{}
	for position, issue := range issues {
		seq := int64(position + 1)
		cited[issueTarget(issue)] = indexedLink{sourceSeq: &seq}
	}
	return cited
}

// afterBatch is what the index holds once a pass has written choice.
func afterBatch(index BlockIndex, version VersionBlocks, choice blockChoice) BlockIndex {
	refKey := version.Record.RefKey
	blocks := maps.Clone(index.blocks)
	if blocks == nil {
		blocks = map[string]storedBlock{}
	}
	parents := storedParents(choice.nodes)
	for position, node := range choice.nodes.blocks {
		if _, written := choice.rows[node.ID]; written && choice.nodes.node(position) {
			blocks[node.ID] = storedBlock{
				sum: BlockTextSum(version.Markdown[node.From:node.To]), typ: node.Type, parent: parents[position],
				node: namedNode(refKey, node.ID, choice.nodes.fits(position)),
			}
		}
	}
	maps.DeleteFunc(blocks, func(id string, _ storedBlock) bool { _, gone := choice.deleted[id]; return gone })
	written := map[blockPair]struct{}{}
	links := make([]indexedLink, 0, len(index.links)+len(choice.pairs))
	for _, pair := range choice.pairs {
		written[pair] = struct{}{}
		sequence := int64(100)
		links = append(links, indexedLink{blockPair: pair, sourceSeq: &sequence})
	}
	for _, link := range index.links {
		_, dropped := choice.dropped[link.blockPair]
		if _, again := written[link.blockPair]; !again && !dropped {
			links = append(links, link)
		}
	}
	return BlockIndex{blocks: blocks, links: links, stand: index.stand}
}

// indexedWhole is the index that a complete pass over version leaves.
func indexedWhole(version VersionBlocks) BlockIndex {
	nodes := version.nodes()
	choice := blockChoice{nodes: nodes, rows: map[string]struct{}{}, pairs: blockPairs(nodes, version.Located, nil)}
	for position, node := range nodes.blocks {
		if nodes.node(position) {
			choice.rows[node.ID] = struct{}{}
		}
	}
	index := afterBatch(BlockIndex{}, version, choice)
	number := version.Number
	index.stand = blockStand{held: true, version: &number, storeVersion: &number, latestIndexed: &number}
	return index
}

// owedWrites names each row that a complete pass over version still writes, deletes or changes.
func owedWrites(index BlockIndex, version VersionBlocks) map[string]string {
	whole, owed := indexedWhole(version), map[string]string{}
	for id, block := range whole.blocks {
		if index.blocks[id] != block {
			owed["block "+id] = id
		}
	}
	for id := range index.blocks {
		if _, held := whole.blocks[id]; !held {
			owed["block "+id] = id
		}
	}
	held := map[blockPair]bool{}
	for _, link := range index.links {
		held[link.blockPair] = true
	}
	for _, link := range whole.links {
		if !held[link.blockPair] {
			owed[fmt.Sprintf("link %v", link.blockPair)] = link.blockID
		}
		delete(held, link.blockPair)
	}
	for key := range held {
		owed[fmt.Sprintf("link %v", key)] = key.blockID
	}
	return owed
}

func chosenWrites(choice blockChoice) int {
	return len(choice.rows) + len(choice.pairs) + len(choice.deleted) + len(choice.dropped)
}

func hasKey[K comparable, V any](set map[K]V, key K) bool {
	_, held := set[key]
	return held
}

// anyBatch makes each write that may go early due.
func anyBatch(newest int) BlockBatch { return BlockBatch{Size: 0, Most: 0, Newest: newest} }

func bigBatch(newest int) BlockBatch { return BlockBatch{Size: 0, Most: 1 << 20, Newest: newest} }

// allEarly gives every early write of version to one choice, though all writes fit in it.
func allEarly(t *testing.T, index BlockIndex, version VersionBlocks, cited map[Target]indexedLink) (blockChoice, BlockIndex) {
	t.Helper()
	choice, _ := chooseBatch(index, version, cited, nil, bigBatch(version.Number))
	return choice, afterBatch(index, version, choice)
}

func TestAnEarlyBatchLeavesListedBlocks(t *testing.T) {
	t.Parallel()
	for _, typ := range IssueTreeBlockTypes {
		listed := batchPart{id: "listed", typ: typ, text: "One of the lists.", cites: []string{"CORE-2"}}
		plain := paragraph("listed", "One of the lists.", "CORE-2")
		for name, versions := range map[string][2][]batchPart{
			"new":                 {nil, {listed}},
			"changed":             {{listed}, {{id: "listed", typ: typ, text: "Another text.", cites: []string{"CORE-3"}}}},
			"once a paragraph":    {{plain}, {listed}},
			"becomes a paragraph": {{listed}, {plain}},
			"deleted":             {{listed}, nil},
		} {
			before := batchVersion(batchRefKey, 1, append(slices.Clone(versions[0]), paragraph("goes", "It goes.", "CORE-3"))...)
			after := batchVersion(batchRefKey, 2, append(slices.Clone(versions[1]), paragraph("comes", "It comes.", "CORE-3"))...)
			choice, _ := allEarly(t, indexedWhole(before), after, citedAt("CORE-2", "CORE-3"))
			if !hasKey(choice.rows, "comes") || !hasKey(choice.deleted, "goes") {
				t.Errorf("%s, %s: the batch writes %v and deletes %v, want the paragraphs beside the listed block", typ, name, choice.rows, choice.deleted)
			}
			if hasKey(choice.rows, "listed") || hasKey(choice.deleted, "listed") {
				t.Errorf("%s, %s: an early batch writes or deletes the row of a block that the issue tree lists", typ, name)
			}
			for _, pair := range choice.pairs {
				if pair.blockID == "listed" {
					t.Errorf("%s, %s: an early batch writes the listed block's link %v", typ, name, pair)
				}
			}
			for key := range choice.dropped {
				if key.blockID == "listed" {
					t.Errorf("%s, %s: an early batch deletes the listed block's link %v", typ, name, key)
				}
			}
		}
	}
}

func randomParts(random *rand.Rand, blocks int) []batchPart {
	types := []string{"paragraph", "paragraph", "paragraph", "heading", "bullet_list", "plan_task", "requirement"}
	var parts []batchPart
	for block := range blocks {
		if random.IntN(4) == 0 {
			continue
		}
		id := fmt.Sprintf("b%d", block)
		if block%7 == 6 {
			id = fmt.Sprintf("an-id-whose-address-does-not-fit-%d", block)
		}
		part := batchPart{id: id, typ: types[random.IntN(len(types))], text: fmt.Sprintf("Text %d.", random.IntN(4))}
		for range random.IntN(4) {
			part.cites = append(part.cites, fmt.Sprintf("CORE-%d", 2+random.IntN(6)))
		}
		if len(parts) > 0 && parts[len(parts)-1].typ == "bullet_list" && random.IntN(2) == 0 {
			parts[len(parts)-1].children = append(parts[len(parts)-1].children, part)
			continue
		}
		parts = append(parts, part)
	}
	for range random.IntN(4) {
		if len(parts) > 1 {
			from, to := random.IntN(len(parts)), random.IntN(len(parts))
			parts[from], parts[to] = parts[to], parts[from]
		}
	}
	return parts
}

func TestEachBatchLeavesLessToWrite(t *testing.T) {
	t.Parallel()
	refKey := strings.Repeat("r", MaxBlockNodeBytes-10)
	cited := citedAt("CORE-2", "CORE-3", "CORE-4", "CORE-5")
	cited[issueTarget("CORE-6")] = indexedLink{}
	batches, waited, linked, dropped := 0, 0, 0, 0
	for seed := range uint64(300) {
		random := rand.New(rand.NewPCG(seed, 7364))
		blocks := 1 + random.IntN(60)
		index := indexedWhole(batchVersion(refKey, 1, randomParts(random, blocks)...))
		if random.IntN(4) == 0 {
			index = BlockIndex{}
		}
		for id, block := range index.blocks {
			if random.IntN(10) == 0 {
				block.node = ""
				index.blocks[id] = block
			}
		}
		for position := range index.links {
			if random.IntN(10) == 0 {
				index.links[position].sourceSeq = nil
			}
		}
		version := batchVersion(refKey, 2, randomParts(random, blocks)...)
		batch := BlockBatch{Size: 1 + random.IntN(40), Newest: 2}
		batch.Most = max(1, batch.Size/(1+random.IntN(4)))
		for {
			owed := owedWrites(index, version)
			choice, due := chooseBatch(index, version, cited, nil, batch)
			if !due {
				if len(owed) > batch.Most {
					waited++
				}
				break
			}
			batches, linked, dropped = batches+1, linked+len(choice.pairs), dropped+len(choice.dropped)
			if len(owed) <= batch.Most {
				t.Fatalf("seed %d: a batch is due though all %d writes fit in %d", seed, len(owed), batch.Most)
			}
			index = afterBatch(index, version, choice)
			if left, wrote := len(owedWrites(index, version)), chosenWrites(choice); wrote == 0 || wrote > batch.Most || left != len(owed)-wrote {
				t.Fatalf("seed %d: a batch of %d writes, of at most %d, leaves %d of %d", seed, wrote, batch.Most, left, len(owed))
			}
		}
		if len(owedWrites(index, version)) <= batch.Most {
			continue
		}
		early := 0
		for {
			choice, due := chooseBatch(index, version, cited, nil, anyBatch(2))
			if !due {
				break
			}
			early += chosenWrites(choice)
			index = afterBatch(index, version, choice)
		}
		if early > batch.Size/10 {
			t.Errorf("seed %d: no batch of %d is due, though early batches could make %d more writes", seed, batch.Size, early)
		}
		assertOnlyLastWritesWait(t, fmt.Sprintf("seed %d", seed), index, version, cited)
	}
	if batches < 300 || waited < 30 || linked < 300 || dropped < 300 {
		t.Fatalf("the runs wrote %d batches with %d links and %d deleted links, and left something to the last one %d times, want more of each",
			batches, linked, dropped, waited)
	}

	parts := make([]batchPart, 1500)
	for block := range parts {
		parts[block] = paragraph(fmt.Sprintf("b%d", block), "Some text.")
	}
	version := batchVersion(batchRefKey, 1, parts...)
	if choice, due := chooseBatch(BlockIndex{}, version, nil, nil, BlockBatch{Size: 2000, Most: 500, Newest: 1}); !due || len(choice.rows) != 500 {
		t.Fatalf("of 1,500 writes with room for 500, a batch is due: %t, of %d blocks; want one of 500", due, len(choice.rows))
	}
}

// assertOnlyLastWritesWait fails for a write that an early batch could still make.
func assertOnlyLastWritesWait(t *testing.T, what string, index BlockIndex, version VersionBlocks, cited map[Target]indexedLink) {
	t.Helper()
	whole := indexedWhole(version)
	listed := func(id string) bool {
		return slices.Contains(IssueTreeBlockTypes, index.blocks[id].typ) || slices.Contains(IssueTreeBlockTypes, whole.blocks[id].typ)
	}
	linked := func(index BlockIndex) map[blockPair]indexedLink {
		links := map[blockPair]indexedLink{}
		for _, link := range index.links {
			links[link.blockPair] = link
		}
		return links
	}
	stored, wanted := linked(index), linked(whole)
	keepsPosition := map[string]bool{}
	for key := range stored {
		if hasKey(wanted, key) {
			continue
		}
		others := 0
		waits := false
		for other := range stored {
			if other.target == key.target && other != key {
				others++
			}
		}
		for other := range wanted {
			waits = waits || other.target == key.target && !hasKey(stored, other)
		}
		if others == 0 && waits {
			keepsPosition[key.blockID] = true
		} else if !listed(key.blockID) {
			t.Errorf("%s: the dropped link %v still stands", what, key)
		}
	}
	placed := map[Target]bool{}
	for target, link := range cited {
		placed[target] = link.sourceSeq != nil
	}
	for _, link := range stored {
		placed[link.target] = placed[link.target] || link.sourceSeq != nil
	}
	for key := range wanted {
		if !hasKey(stored, key) && !listed(key.blockID) && placed[key.target] {
			t.Errorf("%s: the link %v still waits", what, key)
		}
	}
	for id, block := range index.blocks {
		if want, held := whole.blocks[id]; block != want && !listed(id) && (held || !keepsPosition[id]) {
			t.Errorf("%s: the block %s still waits: %+v, want %+v", what, id, block, want)
		}
	}
	for id := range whole.blocks {
		if !hasKey(index.blocks, id) && !listed(id) {
			t.Errorf("%s: the new block %s still waits", what, id)
		}
	}
}

func TestABatchNeverPassesItsSize(t *testing.T) {
	t.Parallel()
	const links = 5000
	issues := make([]string, links)
	for issue := range issues {
		issues[issue] = fmt.Sprintf("CORE-%d", issue+2)
	}
	cited := citedAt(issues...)
	for _, size := range []int{1000, 2000} {
		for _, most := range []int{size, size / 4} {
			for name, versions := range map[string][2]VersionBlocks{
				"added":   {batchVersion(batchRefKey, 1), batchVersion(batchRefKey, 2, paragraph("a", "Many links.", issues...))},
				"dropped": {batchVersion(batchRefKey, 1, paragraph("a", "Many links.", issues...)), batchVersion(batchRefKey, 2)},
			} {
				index, version := indexedWhole(versions[0]), versions[1]
				batches := 0
				for {
					choice, due := chooseBatch(index, version, cited, nil, BlockBatch{Size: size, Most: most, Newest: 2})
					if !due {
						break
					}
					batches++
					if wrote := chosenWrites(choice); wrote > most {
						t.Fatalf("%s: a batch makes %d writes, want at most %d", name, wrote, most)
					}
					index = afterBatch(index, version, choice)
				}
				left := len(owedWrites(index, version))
				if left > most && left > size/10 {
					t.Errorf("%s: the last batch is left %d writes of a batch of %d, at most %d", name, left, size, most)
				}
				if want := (links + 1 - max(most, size/10)) / most; batches < want {
					t.Errorf("%s: %d links took %d batches of %d, want at least %d", name, links, batches, most, want)
				}
			}
		}
	}
}

func TestAnOlderBatchOnlyAddsMissingBlocks(t *testing.T) {
	t.Parallel()
	cited := citedAt("CORE-2", "CORE-3")
	before := batchVersion(batchRefKey, 1,
		paragraph("kept", "It stands.", "CORE-2"), paragraph("changed", "The old text."), paragraph("dropped", "It goes.", "CORE-3"))
	version := batchVersion(batchRefKey, 2,
		paragraph("kept", "It stands.", "CORE-2", "CORE-3"), paragraph("changed", "The new text."),
		paragraph("new", "It is new.", "CORE-2", "CORE-9"), paragraph("deleted later", "Another pass deleted it."),
		batchPart{id: "task", typ: "plan_task", text: "It waits."})
	index := indexedWhole(before)
	recorded := map[string]int{"deleted later": 3}
	choice, due := chooseBatch(index, version, cited, recorded, bigBatch(4))
	if !due || len(choice.rows) != 1 || !hasKey(choice.rows, "new") {
		t.Fatalf("an older batch is due: %t, and writes %v; want the one new block", due, choice.rows)
	}
	if len(choice.pairs) != 1 || choice.pairs[0].blockID != "new" || choice.pairs[0].target != issueTarget("CORE-2") {
		t.Errorf("an older batch writes the links %v, want the new block's to CORE-2", choice.pairs)
	}
	if len(choice.deleted)+len(choice.dropped) != 0 {
		t.Errorf("an older batch deletes %v and %v, want nothing", choice.deleted, choice.dropped)
	}
	if _, due := chooseBatch(afterBatch(index, version, choice), version, cited, recorded, bigBatch(4)); due {
		t.Error("another older batch is due once no block is missing")
	}

	later := 3
	index.stand = blockStand{held: true, latestIndexed: &later}
	if _, due, err := PlanBlockBatch(t.Context(), nil, versions.HeadForm, index, BlockIndexMarkingRule, time.Now(), version, bigBatch(4)); due || err != nil {
		t.Errorf("a batch of version 2 is due (%t, %v) though version 3 was indexed", due, err)
	}
	index.stand = blockStand{held: true, version: &later, storeVersion: &later, latestIndexed: &later}
	if _, due, err := PlanBlockBatch(t.Context(), nil, versions.HeadForm, index, BlockIndexMarkingRule, time.Now(), version, bigBatch(4)); due || err != nil {
		t.Errorf("a batch of version 2 is due (%t, %v) though the blocks stand at version 3", due, err)
	}
}

func TestABlockThatOnlyMovedWaits(t *testing.T) {
	t.Parallel()
	first, second := paragraph("first", "One.", "CORE-2"), paragraph("second", "Two.")
	index := indexedWhole(batchVersion(batchRefKey, 1, first, second))
	choice, _ := allEarly(t, index, batchVersion(batchRefKey, 2, second, paragraph("new", "It is new."), first), citedAt("CORE-2"))
	if len(choice.rows) != 1 || !hasKey(choice.rows, "new") || len(choice.pairs) != 0 {
		t.Fatalf("the batch writes the blocks %v and the links %v, want the new block alone", choice.rows, choice.pairs)
	}
}

func TestAnOldLinkStaysWhileANewOneToItsTargetWaits(t *testing.T) {
	t.Parallel()
	cited := citedAt("CORE-2", "CORE-3")
	index := indexedWhole(batchVersion(batchRefKey, 1,
		paragraph("a", "It goes.", "CORE-2", "CORE-3"), paragraph("b", "It goes too.", "CORE-2")))
	version := batchVersion(batchRefKey, 2, batchPart{id: "task", typ: "plan_task", text: "It takes the link over.", cites: []string{"CORE-2"}})
	for range 3 {
		_, index = allEarly(t, index, version, cited)
	}
	if len(index.blocks) != 1 || !hasKey(index.blocks, "a") {
		t.Errorf("the early batches leave the blocks %v, want the one that holds the link which stays", index.blocks)
	}
	if len(index.links) != 1 || index.links[0].target != issueTarget("CORE-2") {
		t.Errorf("the early batches leave the links %v, want one to CORE-2", index.links)
	}

	// The paragraph that comes holds the target, so the old link need not stay.
	index = indexedWhole(batchVersion(batchRefKey, 1, paragraph("a", "It goes.", "CORE-2")))
	version = batchVersion(batchRefKey, 2, paragraph("comes", "It comes.", "CORE-2"),
		batchPart{id: "task", typ: "plan_task", text: "It cites it too.", cites: []string{"CORE-2"}})
	if _, index = allEarly(t, index, version, cited); len(index.blocks) != 1 || !hasKey(index.blocks, "comes") {
		t.Errorf("the early batch leaves the blocks %v, want the new paragraph alone", index.blocks)
	}
}

func TestALinkToATargetThatRefsDoesNotHoldWaits(t *testing.T) {
	t.Parallel()
	cited := citedAt("CORE-2")
	cited[issueTarget("CORE-3")] = indexedLink{}
	version := batchVersion(batchRefKey, 1, paragraph("a", "Three links.", "CORE-2", "CORE-3", "CORE-4"))
	choice, _ := allEarly(t, BlockIndex{}, version, cited)
	if !hasKey(choice.rows, "a") || len(choice.pairs) != 1 || choice.pairs[0].target != issueTarget("CORE-2") {
		t.Fatalf("the batch writes the blocks %v and the links %v, want the block with its link to CORE-2", choice.rows, choice.pairs)
	}
}

func issueTarget(key string) Target {
	return Target{Kind: "issue", ID: key}
}
