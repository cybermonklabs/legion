package refs

import (
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CarriedRows is where a block index's rows stand at Version, a version of the document that the
// index does not hold and whose write recorded no listing of its blocks (an earlier build's
// version): each block of Blocks names a row the block-index reconciliation carried through that
// version (CarryRows), at its place in Markdown, the version's stored text. The rows of one group
// of identical siblings share the group's first place. A row that Blocks does not name read
// otherwise there, or could not be placed, and takes the version that next indexes the document.
type CarriedRows struct {
	Version  int
	Markdown string
	Blocks   []model.ArtifactBlock
}

// CarryRows carries index's rows through version, whose stored text is markdown, from where they
// stand at version-1: the version the index holds, or earlier, where a previous CarryRows carried
// them through version-1. A row is carried only where its parent row is carried too (a top-level
// row stands under the document), and only where the children of its parent's place that read as
// the row does (SameReading) are as many at version as at version-1: identical siblings stand for
// one another as a group, and none is placed by its order. Readings alone decide, never bytes, so a
// version that only respells a block carries it. Rows with no earlier place carry nothing, and
// neither does a version the parser refuses.
func CarryRows(ctx context.Context, q store.Queryer, index BlockIndex, artifactID string, version int, markdown string, earlier *CarriedRows) (CarriedRows, error) {
	carried := CarriedRows{Version: version, Markdown: markdown}
	var source *indexedSource
	var placeEarlierRow func(id string) int
	switch {
	case index.stand.latestIndexed != nil && *index.stand.latestIndexed == version-1:
		source = index.source
		if source == nil || source.version != version-1 {
			stored, err := versionMarkdown(ctx, q, artifactID, version-1)
			if err != nil {
				return CarriedRows{}, err
			}
			source = &indexedSource{version: version - 1, markdown: stored}
		}
		if read, _ := source.whole(); read == nil {
			return carried, nil
		}
		claims := rowClaims(index.blocks)
		placeEarlierRow = func(id string) int {
			chain, ok := rowChain(index.blocks, id)
			if !ok {
				return -1
			}
			at, _ := placeEarlier(source, index.blocks, claims, chain)
			return at
		}
	case earlier != nil && earlier.Version == version-1:
		places := earlier.places()
		if places == nil {
			return carried, nil
		}
		source = places.source
		placeEarlierRow = func(id string) int {
			if at, held := places.at[id]; held {
				return at
			}
			return -1
		}
	default:
		return carried, nil
	}
	now, err := pmdoc.ReadVersion(markdown)
	if err != nil || now == nil {
		return carried, nil
	}
	then := source.read
	thenGroups, nowGroups := newReadingGroups(then), newReadingGroups(now)
	placedThen := make(map[string]int, len(index.blocks))
	earlierAt := func(id string) int {
		at, done := placedThen[id]
		if !done {
			at = placeEarlierRow(id)
			placedThen[id] = at
		}
		return at
	}
	placedNow := make(map[string]int, len(index.blocks))
	var carry func(id string) int
	carry = func(id string) int {
		if at, done := placedNow[id]; done {
			return at
		}
		placedNow[id] = -1
		at := earlierAt(id)
		if at < 0 {
			return -1
		}
		thenParent, nowParent := -1, -1
		if parent := index.blocks[id].parent; parent != "" {
			if thenParent, nowParent = earlierAt(parent), carry(parent); thenParent < 0 || nowParent < 0 {
				return -1
			}
		}
		if thenGroups.parents[at] != thenParent {
			return -1
		}
		digest := thenGroups.digests[at]
		count, _ := thenGroups.readingAs(thenParent, digest, then, at)
		nowCount, first := nowGroups.readingAs(nowParent, digest, then, at)
		if count == 0 || count != nowCount {
			return -1
		}
		placedNow[id] = first
		return first
	}
	for _, id := range slices.Sorted(maps.Keys(index.blocks)) {
		if at := carry(id); at >= 0 {
			block := now.Blocks[at]
			carried.Blocks = append(carried.Blocks, model.ArtifactBlock{ID: id, Type: block.Type, From: block.From, To: block.To})
		}
	}
	return carried, nil
}

// readingGroups is a version's read with its blocks grouped by parent, as a row's parent column
// names it (readParents), and reading digest (pmdoc.VersionRead.ReadingDigests), and each group
// split, on first use, into the classes of blocks that read the same (SameReading), so a lookup
// compares a block with one block of each class under the parent, not with every sibling.
type readingGroups struct {
	read    *pmdoc.VersionRead
	parents []int
	digests []uint64
	members map[readingGroup][]int
	classes map[readingGroup][]readingClass
}

type readingGroup struct {
	parent int
	digest uint64
}

type readingClass struct {
	first, count int
}

func newReadingGroups(read *pmdoc.VersionRead) readingGroups {
	groups := readingGroups{read: read, parents: readParents(read), digests: read.ReadingDigests(),
		members: make(map[readingGroup][]int, len(read.Blocks)), classes: map[readingGroup][]readingClass{}}
	for index, block := range read.Blocks {
		if block.From < 0 {
			continue
		}
		group := readingGroup{parent: groups.parents[index], digest: groups.digests[index]}
		groups.members[group] = append(groups.members[group], index)
	}
	return groups
}

// readingAs is how many children of parent in g's read read as block at of other, whose digest is
// digest, and the first of them, -1 where none does.
func (g readingGroups) readingAs(parent int, digest uint64, other *pmdoc.VersionRead, at int) (int, int) {
	group := readingGroup{parent: parent, digest: digest}
	classes, built := g.classes[group]
	if !built {
		for _, member := range g.members[group] {
			class := slices.IndexFunc(classes, func(c readingClass) bool { return g.read.SameReading(c.first, g.read, member) })
			if class < 0 {
				classes = append(classes, readingClass{first: member})
				class = len(classes) - 1
			}
			classes[class].count++
		}
		g.classes[group] = classes
	}
	for _, class := range classes {
		if other.SameReading(at, g.read, class.first) {
			return class.count, class.first
		}
	}
	return 0, -1
}

// carriedPlaces is CarriedRows read for a comparison: its version's read, once, and the block of
// that read each carried row stands at.
type carriedPlaces struct {
	source *indexedSource
	at     map[string]int
}

// held is the block of the carried version's read that row id stands at, and whether it was
// carried there.
func (c *carriedPlaces) held(id string) (int, bool) {
	if c == nil {
		return -1, false
	}
	at, held := c.at[id]
	return at, held
}

// places reads c's markdown and finds each carried row's block in it, nil where the parser
// refuses the markdown. A row whose place the read does not list is left out, as not carried.
func (c *CarriedRows) places() *carriedPlaces {
	source := &indexedSource{version: c.Version, markdown: c.Markdown}
	read, _ := source.whole()
	if read == nil {
		return nil
	}
	byPlace := blocksByPlace(read)
	places := &carriedPlaces{source: source, at: make(map[string]int, len(c.Blocks))}
	for _, block := range c.Blocks {
		if at, placed := byPlace[readPlace{typ: block.Type, from: block.From, to: block.To}]; placed && at >= 0 {
			places.at[block.ID] = at
		}
	}
	return places
}

// carriedBefore is carried read for the indexing of version: its places where carried stands at
// version-1 and the index does not hold version-1, nil otherwise, as also where the parser refuses
// carried's markdown, which leaves every row uncarried.
func carriedBefore(carried *CarriedRows, index BlockIndex, version int) (*carriedPlaces, bool) {
	if carried == nil || carried.Version != version-1 || index.IndexedThrough(version) {
		return nil, false
	}
	places := carried.places()
	if places == nil {
		return &carriedPlaces{at: map[string]int{}}, true
	}
	return places, true
}

// carriedReadings answers, for the block at each position of moved among nodes, whether it reads
// the same in its place now as at the place its row was carried to (movedReadings, over a version
// the index does not hold).
func (b *BlockIndexing) carriedReadings(carried *carriedPlaces, source *indexedSource, nodes []model.ArtifactBlock, moved []int, answers []blockReading) {
	var then, now *pmdoc.VersionRead
	if carried.source != nil {
		then, now = b.read(carried.source), b.read(source)
	}
	if then == nil || now == nil {
		b.readings.Unknown += len(moved)
		return
	}
	placedNow := blocksByPlace(now)
	for _, position := range moved {
		node := nodes[position]
		current, placed := placedNow[readPlace{typ: node.Type, from: node.From, to: node.To}]
		previous, held := carried.at[node.ID]
		switch {
		case !placed || current < 0 || !held:
			b.readings.Unknown++
		case then.SameReading(previous, now, current):
			answers[position] = readingSame
			b.readings.Same++
		default:
			answers[position] = readingDifferent
			b.readings.Different++
		}
	}
}
